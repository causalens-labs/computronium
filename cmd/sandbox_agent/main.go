// Command sandbox_agent is the supervisor inside a sandbox VM, installed as /usr/local/bin/sandbox-agent; see `sandbox-agent --help`.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/causalens-labs/computronium/internal/buildinfo"
	"github.com/causalens-labs/computronium/internal/sandboxagent"
)

//go:embed CHANGELOG.md
var changelog []byte

const long = `Supervise one job inside a sandbox VM. It has no listener: the host (sandbox_service) drives it with smolvm.

Host contract:
  1. delete the cancel file, pid file and log dir an earlier job may have left, then copy the job JSON
     (sandboxagent.Job, root-only: it holds secrets) to the job path
  2. exec "sandbox-agent run", which deletes the job file on read, runs setup (root), command (worker) and
     teardown (root), and prints the final status JSON (sandboxagent.Status) on stdout; a setup or teardown part
     runs as the worker with "$SANDBOX_AGENT" as-worker -- CMD
  3. to cancel, exec "sandbox-agent cancel" while run is going; teardown still runs
  4. logs are <log dir>/<phase>.<stdout|stderr>, created empty for every phase when run starts
  5. to reach the running command phase, exec "sandbox-agent connect --kind terminal" as root and speak frames on
     its stdin and stdout (see connect --help); the session ends when the command phase does

Image builds: after installing the agent, the host copies the layers JSON ([{url, headers, dir}], root-only: headers
hold secrets) to the layers path and execs "sandbox-agent unpack", which deletes the file on read and extracts each
tar.gz in order, its root/ over / and the rest into its dir, before the build command runs. After the build command it
execs "sandbox-agent services check", whose failure fails the build.

Services: the VM's workload is "sandbox-agent services run" as root, which keeps the image's services running across
runs (see services --help); runs never wait for them. Where nothing outlives an exec (the mock launcher), the host
passes "run --services" instead.`

func main() {
	if err := newRoot().Execute(); err != nil {
		if code := exitCodeError(0); errors.As(err, &code) {
			os.Exit(int(code))
		}
		if _, printErr := fmt.Fprintln(os.Stderr, "sandbox-agent:", err); printErr != nil {
			os.Exit(2)
		}
		if errors.Is(err, sandboxagent.ErrNoCommandPhase) {
			os.Exit(sandboxagent.ExitNoCommandPhase)
		}
		if errors.Is(err, sandboxagent.ErrNoDisplay) {
			os.Exit(sandboxagent.ExitNoDisplay)
		}
		if errors.Is(err, sandboxagent.ErrNoDisplayCapability) {
			os.Exit(sandboxagent.ExitNoDisplayCapability)
		}
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use: "sandbox-agent", Short: "Supervise a sandbox job's setup, command and teardown, and the image's services.", Long: long,
		Version: buildinfo.String("sandbox_agent", changelog), SilenceErrors: true, SilenceUsage: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetVersionTemplate("{{.Version}}\n")
	root.AddCommand(newRun(), newAsWorker(), newCancel(), newLog(), newUnpack(), newConnect(), newServices())
	return root
}

type paths struct {
	cancel, pid string
}

func (p *paths) flags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&p.cancel, "cancel-file", sandboxagent.DefaultCancelPath, "File whose presence cancels the job")
	cmd.Flags().StringVar(&p.pid, "pid-file", sandboxagent.DefaultPIDPath, "File holding the pid of the running supervisor")
}

func newRun() *cobra.Command {
	var p paths
	var jobPath string
	var cfg sandboxagent.Config
	var svc sandboxagent.ServicesConfig
	var withServices bool
	cmd := &cobra.Command{
		Use: "run", Short: "Run the job file's phases and print the status JSON on stdout", Args: cobra.NoArgs,
		Long: "Run the job at --job, deleting the file once read. SIGTERM, SIGINT or the cancel file cancel it:\n" +
			"the running setup or command gets TERM, then KILL after the job's kill grace, and teardown still runs.\n" +
			"Every phase's env is its base env, then the exports of the valid specs in --services-dir, then the job's env.\n" +
			"With a --worker-user, setup and teardown also get $SANDBOX_AGENT, this binary, to run a part as the worker with\n" +
			"\"$SANDBOX_AGENT\" as-worker -- CMD. Teardown also gets SANDBOX_COMMAND_STATE, the command's result state, and\n" +
			"SANDBOX_COMMAND_EXIT_CODE when it has one.\n" +
			"Exits 0 whenever a status is printed, whatever the phases did; non-zero means no job ran.",
		Example: "  sandbox-agent run\n  sandbox-agent run --job ./job.json --log-dir ./logs --worker-user ''",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg.ServicesDir = svc.Dir
			if !withServices {
				return run(cmd, p, jobPath, cfg)
			}
			services, err := sandboxagent.StartServices(cmd.Context(), svc)
			if err != nil {
				return err
			}
			return errors.Join(run(cmd, p, jobPath, cfg), services.Stop())
		},
	}
	servicesFlags(cmd, &svc)
	cmd.Flags().BoolVar(&withServices, "services", false, "Supervise the services from before setup until after teardown, for hosts where nothing outlives an exec")
	p.flags(cmd)
	cmd.Flags().StringVar(&jobPath, "job", sandboxagent.DefaultJobPath, "Job JSON file, deleted once read")
	cmd.Flags().StringVar(&cfg.LogDir, "log-dir", sandboxagent.DefaultLogDir, "Directory of the per-phase log files")
	cmd.Flags().StringVar(&cfg.WorkerUser, "worker-user", sandboxagent.DefaultWorkerUser, "User the command phase runs as; empty runs it as the agent's user")
	connectFlags(cmd, &cfg)
	return cmd
}

// connectFlags are the flags run and connect share: where connect finds the command phase and parents its sessions.
func connectFlags(cmd *cobra.Command, cfg *sandboxagent.Config) {
	cmd.Flags().StringVar(&cfg.CommandPIDPath, "command-pid-file", sandboxagent.DefaultCommandPIDPath, "File holding the command phase's pid while it runs")
	cmd.Flags().StringVar(&cfg.CgroupDir, "cgroup-dir", sandboxagent.DefaultCgroupDir, "Cgroup v2 dir parenting connect sessions' cgroups")
}

func newConnect() *cobra.Command {
	// Sessions take the command's user; a set WorkerUser makes connect refuse one running as root.
	cfg := sandboxagent.Config{LogDir: "", WorkerUser: sandboxagent.DefaultWorkerUser, CommandPIDPath: "", CgroupDir: "", ServicesDir: sandboxagent.DefaultServicesDir, AgentPath: ""}
	var kind string
	cmd := &cobra.Command{
		Use: "connect", Short: "Serve a session in the running command phase over framed stdin and stdout", Args: cobra.NoArgs,
		Long: "Run as root. Fails, before any frame, when no command phase runs, with exit code " + strconv.Itoa(sandboxagent.ExitNoCommandPhase) + ".\n" +
			"Kind terminal starts, as the command process's uid, gid and groups, that uid's shell from /etc/passwd\n" +
			"(else /bin/sh) on a PTY, with the command process's env and cwd plus TERM=xterm-256color. Fails, before any frame,\n" +
			"when the command runs as root.\n" +
			"Kind vnc relays raw RFB between data frames and the VNC server at " + sandboxagent.VNCAddr + ", ignoring resize\n" +
			"frames; it fails, before any frame, when nothing listens there: with exit code " + strconv.Itoa(sandboxagent.ExitNoDisplayCapability) + " when " + sandboxagent.DefaultServicesDir + "\n" +
			"has no vnc.json (no display capability), else with " + strconv.Itoa(sandboxagent.ExitNoDisplay) + " after waiting up to " + sandboxagent.VNCStartWait.String() + " for its service. It ends when\n" +
			"the server closes.\n\n" +
			"Frames: 1 type byte, a 4-byte big-endian length, the payload. 1 data (both ways), 2 resize (in: rows, cols as\n" +
			"big-endian uint16), 3 heartbeat (in, empty), 4 exit (out, last: exit code as big-endian int32).\n\n" +
			"The session ends when stdin ends, no frame arrives for 15s (for a terminal, input waiting on a program that\n" +
			"does not read it holds that off), the shell exits or the VNC server closes, the command phase ends or on SIGTERM. Ending a terminal\n" +
			"kills everything it started: its cgroup under --cgroup-dir, or only its shell's process group where cgroup v2 is missing.\n" +
			"While the command phase runs, run reaps the cgroup of a connect that was killed, and kills every session as it ends.",
		Example: "  sandbox-agent connect --kind terminal\n  sandbox-agent connect --kind vnc",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
			defer stop()
			// A host gone mid-write must not kill connect before it cleans up: writes fail with EPIPE instead.
			signal.Ignore(syscall.SIGPIPE)
			return sandboxagent.Connect(ctx, cfg, kind, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	connectFlags(cmd, &cfg)
	cmd.Flags().StringVar(&kind, "kind", sandboxagent.KindTerminal, "Session kind: "+strings.Join(sandboxagent.ConnectKinds, ", "))
	return cmd
}

func run(cmd *cobra.Command, p paths, jobPath string, cfg sandboxagent.Config) (err error) {
	cancel := make(chan struct{})
	var once sync.Once
	stop := func() { once.Do(func() { close(cancel) }) }
	// The handler is in place before the pid is published, so a cancel never kills the supervisor itself.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	go func() {
		if _, ok := <-signals; ok {
			stop()
		}
	}()
	if err = os.WriteFile(p.pid, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return fmt.Errorf("write pid file: %w", err)
	}
	defer func() {
		if rmErr := os.Remove(p.pid); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove pid file: %w", rmErr))
		}
	}()
	// Checked after the pid is published: a cancel creates the file first, then signals the pid it reads.
	if _, statErr := os.Stat(p.cancel); statErr == nil {
		stop()
	}
	job, err := readJob(jobPath)
	if err != nil {
		return err
	}
	if cfg.WorkerUser != "" {
		if cfg.AgentPath, err = os.Executable(); err != nil {
			return fmt.Errorf("find the agent's own binary: %w", err)
		}
	}
	status := sandboxagent.Run(context.Background(), cfg, job, cancel)
	out, err := json.Marshal(status)
	if err != nil {
		return fmt.Errorf("encode status: %w", err)
	}
	if _, err = fmt.Fprintln(cmd.OutOrStdout(), string(out)); err != nil {
		return fmt.Errorf("print status: %w", err)
	}
	return nil
}

// readJob reads and deletes the job file before parsing it, so its secrets leave the disk even when it is invalid.
func readJob(path string) (sandboxagent.Job, error) {
	var job sandboxagent.Job
	data, err := os.ReadFile(path) // #nosec G304 -- the host chooses the job path.
	if err != nil {
		return job, fmt.Errorf("read job: %w", err)
	}
	if err = os.Remove(path); err != nil {
		return job, fmt.Errorf("delete job file: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&job); err != nil {
		return job, fmt.Errorf("parse job: %w", err)
	}
	return job, nil
}

// asWorkerGrace is how long as-worker's CMD has between SIGTERM and SIGKILL once past --timeout.
const asWorkerGrace = 10 * time.Second

// exitTimedOut is as-worker's exit code when CMD ran past --timeout, as timeout(1)'s.
const exitTimedOut = 124

func newAsWorker() *cobra.Command {
	var who string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use: "as-worker -- CMD [ARG...]", Short: "Run CMD as the worker user, in the caller's process group: a part of a root setup or teardown",
		Long: "Run CMD as --user, with that user's HOME, USER and LOGNAME over the current env, in its home and in the caller's\n" +
			"process group, so a stop of the phase reaches it, and exit with its code. Empty --user runs CMD as the current user.\n" +
			"SIGTERM and SIGINT reach CMD through the group; this process outlives them to report CMD's exit. Past --timeout\n" +
			"CMD and every process it started get SIGTERM, then SIGKILL 10s later, and this exits 124 once they are gone (or\n" +
			"10s after the SIGKILL), so the rest of the phase's step still runs.",
		Example: `  sh -c 'compc lanes mount && "$SANDBOX_AGENT" as-worker --timeout 30m -- compc sop exec --setup'`,
		Args:    cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			env := map[string]string{}
			for _, kv := range os.Environ() {
				if k, v, ok := strings.Cut(kv, "="); ok {
					env[k] = v
				}
			}
			child, err := sandboxagent.WorkerCommand(who, args, env)
			if err != nil {
				return err
			}
			child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
			if timeout > 0 {
				adoptOrphans() // so a timeout reaches what CMD started, too
			}
			// Caught, not ignored, so CMD gets the default handlers back; the group's signal reaches it directly.
			signals := make(chan os.Signal, 1)
			signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
			defer signal.Stop(signals)
			if err = child.Start(); err != nil {
				return fmt.Errorf("start %s: %w", args[0], err)
			}
			done := make(chan error, 1)
			go func() { done <- child.Wait() }()
			if timedOut := waitOrStop(child.Process, done, timeout); timedOut {
				_, _ = fmt.Fprintf(os.Stderr, "sandbox-agent: %s ran past %s: stopped\n", args[0], timeout) //nolint:errcheck // stderr is all it has.
				return exitCodeError(exitTimedOut)
			}
			if !child.ProcessState.Success() {
				return exitCodeError(exitCode(child.ProcessState))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&who, "user", sandboxagent.DefaultWorkerUser, "User CMD runs as; empty: the current user")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "Stop CMD past this long; 0: never")
	return cmd
}

// waitOrStop waits for done, stopping p (TERM, then KILL after asWorkerGrace) past timeout (0: never); it reports
// whether it stopped p.
func waitOrStop(p *os.Process, done <-chan error, timeout time.Duration) bool {
	if timeout <= 0 {
		<-done
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return false
	case <-timer.C:
	}
	stopTree(p, syscall.SIGTERM)
	// CMD and what it started, such as teardown.sh's compc cache save, get asWorkerGrace, then SIGKILL, and as long
	// again to go before this returns: the caller unmounts what they write to.
	kill := time.NewTimer(asWorkerGrace)
	defer kill.Stop()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	var giveUp <-chan time.Time
	probe := syscall.Signal(0)
	for exited := false; ; {
		select {
		case <-done:
			exited, done = true, nil
		case <-kill.C:
			stopTree(p, syscall.SIGKILL)
			probe, giveUp = syscall.SIGKILL, time.After(asWorkerGrace) // each poll then kills what forked since
		case <-giveUp:
			if exited {
				return true
			}
		case <-poll.C:
		}
		if exited && !signalTree(p.Pid, probe) {
			return true
		}
	}
}

// stopTree sends sig to p and every other descendant of this process: in as-worker, what p started.
func stopTree(p *os.Process, sig syscall.Signal) {
	_ = p.Signal(sig) //nolint:errcheck // an exited p needs no signal.
	signalTree(p.Pid, sig)
}

// exitCodeError makes the agent exit with its code, printing nothing: as-worker's CMD's exit.
type exitCodeError int

func (e exitCodeError) Error() string { return "exit status " + strconv.Itoa(int(e)) }

// exitCode is how a process exited, 128 plus the signal for one killed by a signal.
func exitCode(state *os.ProcessState) int {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return state.ExitCode()
}

func newCancel() *cobra.Command {
	var p paths
	cmd := &cobra.Command{
		Use: "cancel", Short: "Cancel the running job; its teardown still runs", Args: cobra.NoArgs,
		Long: "Create the cancel file, then SIGTERM the supervisor named by the pid file, if any.\n" +
			"Before run starts, the cancel file makes it skip setup and command. Returns at once; run prints the outcome.",
		RunE: func(*cobra.Command, []string) error { return cancelJob(p) },
	}
	p.flags(cmd)
	return cmd
}

func cancelJob(p paths) error {
	f, err := os.OpenFile(p.cancel, os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- the host chooses the cancel path.
	if err != nil {
		return fmt.Errorf("create cancel file: %w", err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close cancel file: %w", err)
	}
	data, err := os.ReadFile(p.pid) // #nosec G304 -- the host chooses the pid path.
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read pid file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return fmt.Errorf("pid file holds %q", strings.TrimSpace(string(data)))
	}
	if err = syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal supervisor %d: %w", pid, err)
	}
	return nil
}

func newLog() *cobra.Command {
	var (
		dir, to string
		tail    int64
	)
	cmd := &cobra.Command{
		Use: "log NAME", Short: "Print the tail of a log, e.g. command.stdout, also while its phase runs", Args: cobra.ExactArgs(1),
		Long: "Print the last --tail bytes of a phase's log (<phase>.<stream>) as it is now: its file once the phase ended,\n" +
			"else its kept chunks in order.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !slices.ContainsFunc(sandboxagent.Phases, func(ph string) bool {
				return args[0] == sandboxagent.LogName(ph, sandboxagent.StreamStdout) || args[0] == sandboxagent.LogName(ph, sandboxagent.StreamStderr)
			}) {
				return fmt.Errorf("unknown log %q, want <setup|command|teardown>.<stdout|stderr>", args[0])
			}
			b, err := sandboxagent.ReadLog(dir, args[0], tail)
			if err != nil {
				return err
			}
			if to != "" {
				if err = os.WriteFile(to, b, 0o600); err != nil {
					return fmt.Errorf("write log copy: %w", err)
				}
				return nil
			}
			if _, err = cmd.OutOrStdout().Write(b); err != nil {
				return fmt.Errorf("write log: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "log-dir", sandboxagent.DefaultLogDir, "Directory of the logs")
	cmd.Flags().Int64Var(&tail, "tail", 1<<20, "Bytes from the end to print")
	cmd.Flags().StringVar(&to, "to", "", "Write to this file instead of stdout, for copies past smolvm exec's 11 MiB output cap")
	return cmd
}

func newUnpack() *cobra.Command {
	var layersPath, root string
	cmd := &cobra.Command{
		Use: "unpack", Short: "Fetch a build's layers and extract them over the root, in order", Args: cobra.NoArgs,
		Long: "Read the layers JSON ([{url, headers, dir}]) at --layers, deleting the file once read, then GET each URL with\n" +
			"its headers and extract the tar.gz: entries under root/ over --root, later layers overwriting earlier ones, the rest\n" +
			"into dir (under --root), which must not exist yet or be an empty dir. Files, dirs, symlinks and hard links keep\n" +
			"their modes, owned by the caller. An existing dir keeps its mode, and a redirect fails. A non-2xx answer or a bad\n" +
			"archive fails, naming the layer's index and URL.",
		Example: "  sandbox-agent unpack\n  sandbox-agent unpack --layers ./layers.json --root ./root",
		RunE: func(cmd *cobra.Command, _ []string) error {
			layers, err := sandboxagent.ReadLayers(layersPath)
			if err != nil {
				return err
			}
			return sandboxagent.Unpack(cmd.Context(), layers, root)
		},
	}
	cmd.Flags().StringVar(&layersPath, "layers", sandboxagent.DefaultLayersPath, "Layers JSON file, deleted once read")
	cmd.Flags().StringVar(&root, "root", "/", "Directory the layers are extracted over")
	return cmd
}

// servicesFlags are the paths of services, shared by run and the services commands.
func servicesFlags(cmd *cobra.Command, cfg *sandboxagent.ServicesConfig) {
	cmd.Flags().StringVar(&cfg.Dir, "services-dir", sandboxagent.DefaultServicesDir, "Directory of the service specs, <name>.json")
	cmd.Flags().StringVar(&cfg.StatePath, "services-state", sandboxagent.DefaultServicesStatePath, "Services state file")
	cmd.Flags().StringVar(&cfg.LogDir, "services-log-dir", sandboxagent.DefaultServicesLogDir, "Directory of the services' logs, <name>.log")
	cmd.Flags().StringVar(&cfg.CgroupDir, "services-cgroup-dir", sandboxagent.DefaultServicesCgroupDir, "Cgroup v2 dir parenting each service's group")
	cmd.Flags().StringVar(&cfg.RunDir, "services-run-dir", sandboxagent.DefaultServicesRunDir, "Directory parenting the services' runtime_dir")
}

func newServices() *cobra.Command {
	cmd := &cobra.Command{
		Use: "services", Short: "Supervise the image's background services", Args: cobra.NoArgs,
		Long: "A service is a spec at <services-dir>/<name>.json, name matching ^[a-z0-9][a-z0-9._-]{0,63}$, in strict JSON:\n" +
			`  {"user": "postgres", "command": ["/usr/local/lib/postgres/service"], "env": {"K": "v"},` + "\n" +
			`   "ready": ["pg_isready", "-q"], "export": {"DATABASE_URL": "..."}, "runtime_dir": "postgresql"}` + "\n" +
			"user and command (argv, no shell) are required. command runs as user with PATH, HOME, USER, LOGNAME plus env, never\n" +
			"a job's env. ready, run as user, must exit 0 before the service counts as running. export goes into every phase's\n" +
			"env, under the job's env. runtime_dir, relative to <services-run-dir> (/run, wiped on boot), is created owned by\n" +
			"user, mode 0755, before every start. SIGTERM goes to the command's process, so it must exec its daemon or forward the signal;\n" +
			"what it leaves behind is killed as it exits.\n\n" +
			"Each valid service runs as its user in its own cgroup (else process group), output to <services-log-dir>/<name>.log,\n" +
			"moved to <name>.log.1 past 1 MiB. One that exits restarts after 1s, doubling to 30s, back to 1s once a start lived\n" +
			"60s. Stopping TERMs every service and KILLs what is left after 8s. A service is ready once its ready check passes,\n" +
			"or once it is still up after 3s without one; check waits at most 120s for that.",
	}
	cmd.AddCommand(newServicesRun(), newServicesCheck(), newServicesStatus())
	return cmd
}

func newServicesRun() *cobra.Command {
	var cfg sandboxagent.ServicesConfig
	cmd := &cobra.Command{
		Use: "run", Short: "Keep every service running until SIGTERM; the VM's workload", Args: cobra.NoArgs,
		Long: "Run as root. Starts every valid service and restarts it whenever it exits (see services --help). Every state\n" +
			"change rewrites the state file (see status). SIGTERM or SIGINT stops the services and exits; never returns otherwise.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM, syscall.SIGINT)
			defer stop()
			services, err := sandboxagent.StartServices(ctx, cfg)
			if err != nil {
				// The workload stays up, so the VM keeps running its jobs without services.
				if _, printErr := fmt.Fprintln(cmd.ErrOrStderr(), "sandbox-agent: services:", err); printErr != nil {
					return errors.Join(err, printErr)
				}
				<-ctx.Done()
				return nil
			}
			<-ctx.Done()
			return services.Stop()
		},
	}
	servicesFlags(cmd, &cfg)
	return cmd
}

func newServicesCheck() *cobra.Command {
	var cfg sandboxagent.ServicesConfig
	cmd := &cobra.Command{
		Use: "check", Short: "Start every service, wait until each is ready, then stop them; for image builds", Args: cobra.NoArgs,
		Long: "Start the services as run does, wait until each is ready (see services --help), then stop them. Fails naming\n" +
			"each service that is invalid, exited or never got ready, with its log's last lines. No services passes.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return sandboxagent.CheckServices(cmd.Context(), cfg, cmd.ErrOrStderr())
		},
	}
	servicesFlags(cmd, &cfg)
	return cmd
}

func newServicesStatus() *cobra.Command {
	var statePath string
	var asJSON bool
	cmd := &cobra.Command{
		Use: "status", Short: "Print the services' states", Args: cobra.NoArgs,
		Long: "Print the state file, which any user may read. --json prints\n" +
			`  {"services":[{"name","state","pid"?,"restarts","since","exit_code"?,"error"?,"log_tail"?}]}` + "\n" +
			"sorted by name; no state file lists none. States: starting (up, not ready yet), running (up and ready, or up with no\n" +
			"ready check), restarting (exited, waiting its backoff; exit_code and log_tail, its last 3 non-empty lines, say how),\n" +
			"invalid (bad spec or unknown user, never started; error says why). since is the last change, RFC 3339 UTC.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := sandboxagent.ReadServicesState(statePath)
			if err != nil {
				return err
			}
			if asJSON {
				out, jerr := json.Marshal(st)
				if jerr != nil {
					return fmt.Errorf("encode services state: %w", jerr)
				}
				_, err = fmt.Fprintln(cmd.OutOrStdout(), string(out))
			} else {
				err = printServices(cmd.OutOrStdout(), st.Services)
			}
			if err != nil {
				return fmt.Errorf("print services: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&statePath, "services-state", sandboxagent.DefaultServicesStatePath, "Services state file")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return cmd
}

func printServices(out io.Writer, services []sandboxagent.ServiceStatus) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "NAME\tSTATE\tPID\tRESTARTS\tSINCE\tDETAIL"); err != nil {
		return fmt.Errorf("write table: %w", err)
	}
	for _, s := range services {
		pid, detail := "-", s.Error
		if s.PID > 0 {
			pid = strconv.Itoa(s.PID)
		}
		if s.ExitCode != nil {
			detail = strings.TrimSpace("exit " + strconv.Itoa(*s.ExitCode) + " " + detail)
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n", s.Name, s.State, pid, s.Restarts, s.Since.Format(time.RFC3339), detail); err != nil {
			return fmt.Errorf("write table: %w", err)
		}
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("write table: %w", err)
	}
	return nil
}
