package sandboxapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/causalens-labs/computronium/internal/sandboxagent"
)

// smolvmRunning is smolvm's state of a booted machine.
const smolvmRunning = "running"

// packFileExt is what smolvm writes for a pack; the image id is the file's name.
const packFileExt = ".smolmachine"

// removeTimeout bounds deleting a machine or pack, which also runs after the caller's context ended.
const removeTimeout = 2 * time.Minute

// cancelTimeout bounds delivering a cancel to the agent.
const cancelTimeout = 30 * time.Second

// exportHelperEnv keeps smolvm's pack export helper VM small enough for small hosts; it asks for 3.3 GiB RAM and 64 GiB by default.
var exportHelperEnv = []string{"SMOLVM_EXPORT_HELPER_MEMORY_MIB=1024", "SMOLVM_EXPORT_HELPER_STORAGE_GIB=20"}

// credentialCAEnv are the vars smolvm 1.37 sets in a machine with credentials, pointing at the CA of its substituting proxy,
// which is not in the system trust store.
var credentialCAEnv = []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_EXTRA_CA_CERTS", "DENO_CERT"}

// SmolvmConfig configures the smolvm launcher.
type SmolvmConfig struct {
	// Bin is the smolvm CLI.
	Bin string
	// AgentBin is the host's sandbox_agent binary, built for the guest, that every image gets.
	AgentBin string
	// PacksDir holds the .smolmachine files, one per image.
	PacksDir string
	// Prefix starts every machine name the service owns, so others on the host are never touched.
	Prefix string
	// NetBackend is every machine's smolvm --net-backend; empty is smolvm's choice.
	NetBackend string
	Logger     *slog.Logger
}

// SmolvmLauncher runs one smolvm machine per sandbox from its image's pack, driving the smolvm CLI, which needs no
// host-wide lock (1.32.4+). A machine boots, runs the agent through exec and is deleted with its disks.
type SmolvmLauncher struct {
	cfg SmolvmConfig
	// packLocks holds one lock per pack, so its first extraction happens once, and one per base image, held by whoever
	// downloads, reads, marks or prunes its packs.
	packLocks   map[string]chan struct{}
	packLocksMu sync.Mutex
	// baseFailed is when making a base image's pack last failed, by its key; packLocksMu guards it.
	baseFailed map[string]time.Time
	// baseBackoff and baseTimeout are basePackBackoff and basePackTimeout, shorter in tests.
	baseBackoff, baseTimeout time.Duration
}

// NewSmolvmLauncher checks cfg and returns a launcher.
func NewSmolvmLauncher(cfg SmolvmConfig) (*SmolvmLauncher, error) {
	if cfg.Bin == "" || cfg.AgentBin == "" || cfg.PacksDir == "" || cfg.Prefix == "" || cfg.Logger == nil {
		return nil, errors.New("smolvm bin, agent bin, packs dir, prefix and logger are required")
	}
	if _, err := os.Stat(cfg.AgentBin); err != nil {
		return nil, fmt.Errorf("agent binary: %w", err)
	}
	if err := checkSmolvmDisks(cfg.Bin); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.PacksDir, 0o700); err != nil {
		return nil, fmt.Errorf("create packs dir: %w", err)
	}
	// Absolute, so the pack paths given to smolvm do not depend on its working dir.
	packsDir, err := filepath.Abs(cfg.PacksDir)
	if err != nil {
		return nil, fmt.Errorf("resolve packs dir: %w", err)
	}
	cfg.PacksDir = packsDir
	return &SmolvmLauncher{
		cfg: cfg, packLocks: map[string]chan struct{}{}, packLocksMu: sync.Mutex{},
		baseFailed: map[string]time.Time{}, baseBackoff: basePackBackoff, baseTimeout: basePackTimeout,
	}, nil
}

// checkSmolvmDisks fails when smolvm can format no disk: it copies new disks from the release's templates, next to
// smolvm-bin or in ~/.smolvm, else runs mkfs.ext4, and with neither only warns and boots machines that lose every write.
func checkSmolvmDisks(bin string) error {
	dirs := []string{}
	if path, err := exec.LookPath(bin); err == nil {
		if target, err := filepath.EvalSymlinks(path); err == nil {
			dirs = append(dirs, filepath.Dir(target))
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".smolvm"))
	}
	for _, dir := range dirs {
		if found, err := filepath.Glob(filepath.Join(dir, "storage-template.ext4*")); err == nil && len(found) > 0 {
			return nil
		}
	}
	if _, err := exec.LookPath("mkfs.ext4"); err != nil {
		return errors.New("smolvm has no disk templates next to smolvm-bin or in ~/.smolvm and mkfs.ext4 is not on PATH; keep the smolvm release bundle's layout intact")
	}
	return nil
}

func (l *SmolvmLauncher) sandboxMachine(id string) string { return l.cfg.Prefix + "c-" + id }
func (l *SmolvmLauncher) buildMachine(id string) string   { return l.cfg.Prefix + "b-" + id }
func (l *SmolvmLauncher) warmMachine(id string) string    { return l.cfg.Prefix + "w-" + id }
func (l *SmolvmLauncher) packFile(id string) string {
	return filepath.Join(l.cfg.PacksDir, id+packFileExt)
}

// previousPackFile holds the previous pack while a FromPrevious build runs from it.
func (l *SmolvmLauncher) previousPackFile(id string) string {
	return filepath.Join(l.cfg.PacksDir, id+".base"+packFileExt)
}

// smolvm runs the CLI and returns its stdout; log, when set, gets the command line (logLine) and its output.
func (l *SmolvmLauncher) smolvm(ctx context.Context, log io.Writer, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, l.cfg.Bin, args...) // #nosec G204 -- the configured smolvm, with arguments the service builds and no shell.
	cmd.SysProcAttr = ownGroup()
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if log != nil {
		cmd.Stdout, cmd.Stderr = io.MultiWriter(&stdout, log), io.MultiWriter(&stderr, log)
		if _, err := fmt.Fprintln(log, logLine(args)); err != nil {
			return nil, fmt.Errorf("write smolvm log: %w", err)
		}
	}
	if err := cmd.Run(); err != nil {
		what := strings.Join(args[:min(2, len(args))], " ")
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			msg := strings.TrimSpace(stderr.String())
			return nil, fmt.Errorf("smolvm %s: %s (exit %d): %w", what, msg[max(0, len(msg)-2000):], exitErr.ExitCode(), err)
		}
		return nil, fmt.Errorf("smolvm %s: %w", what, err)
	}
	return stdout.Bytes(), nil
}

// lockPack takes the lock of pack id and returns its release.
func (l *SmolvmLauncher) lockPack(ctx context.Context, id string) (unlock func(), err error) {
	lock := l.packLock(id)
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for pack %s lock: %w", id, ctx.Err())
	}
}

// tryLockPack is lockPack without waiting; ok is false when the lock is taken.
func (l *SmolvmLauncher) tryLockPack(id string) (unlock func(), ok bool) {
	lock := l.packLock(id)
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, true
	default:
		return nil, false
	}
}

func (l *SmolvmLauncher) packLock(id string) chan struct{} {
	l.packLocksMu.Lock()
	defer l.packLocksMu.Unlock()
	lock, ok := l.packLocks[id]
	if !ok {
		lock = make(chan struct{}, 1)
		l.packLocks[id] = lock
	}
	return lock
}

// createFromPack runs a machine create from an image's pack under that pack's lock, so its first extraction happens once.
func (l *SmolvmLauncher) createFromPack(ctx context.Context, imageID string, env []string, args ...string) error {
	unlock, err := l.lockPack(ctx, imageID)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = l.smolvm(ctx, nil, env, args...)
	return err
}

// machines maps name to smolvm state for every machine; a failed ls is an error, never an empty fleet.
func (l *SmolvmLauncher) machines(ctx context.Context) (map[string]string, error) {
	out, err := l.smolvm(ctx, nil, nil, "machine", "ls", "--json")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	}
	if len(bytes.TrimSpace(out)) > 0 {
		if err := json.Unmarshal(out, &rows); err != nil {
			return nil, fmt.Errorf("parse smolvm machine ls: %w", err)
		}
	}
	states := make(map[string]string, len(rows))
	for _, r := range rows {
		states[r.Name] = r.State
	}
	return states, nil
}

// remove stops and deletes a machine with its disks; an unknown machine is a no-op. It outlives ctx's cancellation.
func (l *SmolvmLauncher) remove(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	all, err := l.machines(ctx)
	if err != nil {
		return err
	}
	state, exists := all[name]
	if !exists {
		return nil
	}
	if state == smolvmRunning {
		// The disks are deleted, so the guest gets no time to shut down.
		if _, err = l.smolvm(ctx, nil, nil, "machine", "stop", "--name", name, "--timeout", "0"); err != nil {
			return err
		}
	}
	// Without --force, smolvm prompts and, with no tty, fails.
	_, err = l.smolvm(ctx, nil, nil, "machine", "delete", "--name", name, "--force")
	return err
}

// resourceArgs sizes a machine; the API takes whole MiB and GiB, so the divisions are exact.
func resourceArgs(cpu, memoryBytes, diskBytes int64) []string {
	return []string{
		"--cpus", strconv.FormatInt(cpu, 10),
		"--mem", strconv.FormatInt(memoryBytes/mib, 10),
		"--storage", strconv.FormatInt(diskBytes/gib, 10),
	}
}

// exec runs argv in a running machine as root. With a log it passes --stream, so log gets the output as it comes: without it
// smolvm holds the guest's output until the command exits and loses it when the exec is killed (a build's timeout).
// 1.37.7's CLI lifts the 11 MiB output cap for --stream.
func (l *SmolvmLauncher) exec(ctx context.Context, log io.Writer, machine string, argv ...string) ([]byte, error) {
	args := []string{"machine", "exec", "--name", machine, "--user", "root"}
	if log != nil {
		args = append(args, "--stream")
	}
	return l.smolvm(ctx, log, nil, append(append(args, "--"), argv...)...)
}

// logLineArg bounds each argument logLine echoes.
const logLineArg = 60

// logLine echoes a smolvm command line for a log, each argument cut to its first line and logLineArg runes, so long
// scripts (the build command) don't bury their output.
func logLine(args []string) string {
	short := make([]string, len(args))
	for i, a := range args {
		first, _, multi := strings.Cut(a, "\n")
		if r := []rune(first); len(r) > logLineArg {
			first, multi = string(r[:logLineArg]), true
		}
		if multi {
			first += "…"
		}
		short[i] = first
	}
	return "$ smolvm " + strings.Join(short, " ")
}

// copyIn copies data into the machine as a root-only file at guest, through a 0600 host temp file removed right after.
func (l *SmolvmLauncher) copyIn(ctx context.Context, machine, guest string, data []byte) (err error) {
	f, err := os.CreateTemp("", "sandbox-cp-")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer func() {
		if rmErr := os.Remove(f.Name()); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove temp file: %w", rmErr))
		}
	}()
	if _, err = f.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write temp file: %w", err), f.Close())
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	// --mode, since the guest file would otherwise take smolvm's default mode, not the host file's.
	_, err = l.smolvm(ctx, nil, nil, "machine", "cp", "--mode", "600", f.Name(), machine+":"+guest)
	return err
}

// setupScript installs the agent and the worker user (1001:1001) that commands run as.
var setupScript = `set -eu
install -m 0755 /tmp/sandbox-agent ` + sandboxagent.AgentPath + ` && rm -f /tmp/sandbox-agent
if ! getent passwd ` + sandboxagent.DefaultWorkerUser + ` >/dev/null; then
  if command -v useradd >/dev/null; then
    (getent group 1001 >/dev/null || groupadd --gid 1001 ` + sandboxagent.DefaultWorkerUser + `) && useradd --uid 1001 --gid 1001 --create-home --shell /bin/sh ` + sandboxagent.DefaultWorkerUser + `
  else
    addgroup -g 1001 ` + sandboxagent.DefaultWorkerUser + ` && adduser -D -u 1001 -G ` + sandboxagent.DefaultWorkerUser + ` -s /bin/sh ` + sandboxagent.DefaultWorkerUser + `
  fi
fi
mkdir -p ` + sandboxagent.DefaultLogDir

// envScript is a sh script exporting env, single-quoted so values are never expanded.
func envScript(env map[string]string) []byte {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		b.WriteString("export " + k + "='" + strings.ReplaceAll(env[k], "'", `'\''`) + "'\n")
	}
	return []byte(b.String())
}

// buildEnvPath holds the build command's env in the build VM, removed as it is read.
const buildEnvPath = "/tmp/sandbox-build-env"

// buildCommand runs argv after sourcing and deleting the env file, so its secrets stay out of argv and the pack.
func buildCommand(argv []string) []string {
	return append([]string{"sh", "-c", `. ` + buildEnvPath + ` && rm -f ` + buildEnvPath + ` && exec "$@"`, "sh"}, argv...)
}

// unpackLayers has the agent extract the layers; the file goes in root-only, since headers hold secrets.
func (l *SmolvmLauncher) unpackLayers(ctx context.Context, log io.Writer, machine string, layers []sandboxagent.Layer) error {
	if len(layers) == 0 {
		return nil
	}
	data, err := json.Marshal(layers)
	if err != nil {
		return fmt.Errorf("encode layers: %w", err)
	}
	if err = l.copyIn(ctx, machine, sandboxagent.DefaultLayersPath, data); err != nil {
		return err
	}
	if _, err = l.exec(ctx, log, machine, sandboxagent.AgentPath, "unpack", "--layers", sandboxagent.DefaultLayersPath); err != nil {
		return fmt.Errorf("unpack layers: %w", err)
	}
	return nil
}

// servicesWorkload is a sandbox machine's workload, run again on every boot: the services supervisor.
var servicesWorkload = []string{sandboxagent.AgentPath, "services", "run"}

// buildCreateArgs creates spec's build machine from its base image, or from the pack file base when set, with its egress and resources.
func buildCreateArgs(machine string, spec ImageSpec, base, netBackend string) []string {
	from := []string{"--image", spec.BaseImage}
	if base != "" {
		from = []string{"--from", base}
	}
	args := append(append([]string{"machine", "create", "--name", machine}, from...), egressArgs(spec.EgressHosts, netBackend)...)
	return append(append(args, resourceArgs(spec.CPU, spec.MemoryBytes, spec.DiskBytes)...), "--", "sleep", "infinity")
}

// Build creates a machine from the base image's pack, or from the image's own when spec.FromPrevious, installs the agent and worker, extracts the layers, runs the build command
// as root, then packs it.
// The storage disk is not packed: each command gets a fresh one, which also holds the root filesystem's writes.
func (l *SmolvmLauncher) Build(ctx context.Context, spec ImageSpec, log io.Writer) (size int64, err error) {
	machine := l.buildMachine(spec.ID)
	defer func() {
		if err != nil {
			err = errors.Join(err, l.RemoveImage(ctx, spec.ID))
		}
	}()
	smol := func(args ...string) error {
		_, serr := l.smolvm(ctx, log, nil, args...)
		return serr
	}
	previous := ""
	switch {
	case spec.FromPrevious:
		// The previous pack moves aside, so the new one takes its path.
		previous = l.previousPackFile(spec.ID)
		if err = os.Rename(l.packFile(spec.ID), previous); err != nil {
			return 0, fmt.Errorf("move the previous pack aside: %w", err)
		}
		err = smol(buildCreateArgs(machine, spec, previous, l.cfg.NetBackend)...)
	case localImage(spec.BaseImage):
		err = smol(buildCreateArgs(machine, spec, "", l.cfg.NetBackend)...)
	default:
		err = l.createOnBase(ctx, machine, spec, log)
	}
	if err != nil {
		return 0, err
	}
	if err = smol("machine", "start", "--name", machine); err != nil {
		return 0, err
	}
	if err = smol("machine", "cp", l.cfg.AgentBin, machine+":/tmp/sandbox-agent"); err != nil {
		return 0, err
	}
	if _, err = l.exec(ctx, log, machine, "sh", "-c", setupScript); err != nil {
		return 0, err
	}
	if err = l.unpackLayers(ctx, log, machine, spec.Layers); err != nil {
		return 0, err
	}
	// The env goes through a file removed on read, so secrets are neither in smolvm's argv nor in the pack.
	if err = l.copyIn(ctx, machine, buildEnvPath, envScript(spec.BuildEnv)); err != nil {
		return 0, err
	}
	bctx, cancel := context.WithTimeout(ctx, spec.BuildTimeout)
	_, err = l.exec(bctx, log, machine, buildCommand(spec.BuildArgv)...)
	cancel()
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrBuildCommand, err)
	}
	if _, err = l.exec(ctx, log, machine, sandboxagent.AgentPath, "services", "check"); err != nil {
		return 0, fmt.Errorf("%w: services check: %w", ErrBuildCommand, err)
	}
	if err = smol("machine", "stop", "--name", machine); err != nil {
		return 0, err
	}
	// -o names a stub that smolvm writes next to <stub>.smolmachine; only the pack is kept.
	stub := filepath.Join(l.cfg.PacksDir, spec.ID)
	if _, err = l.smolvm(ctx, log, exportHelperEnv, "pack", "create", "--from-vm", machine, "-o", stub); err != nil {
		return 0, err
	}
	if err = os.Remove(stub); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("delete pack stub: %w", err)
	}
	if err = l.remove(ctx, machine); err != nil {
		return 0, err
	}
	if previous != "" {
		// The previous pack and its extraction go before the new pack's is made.
		if err = l.removePack(ctx, previous); err != nil {
			return 0, err
		}
	}
	// A throwaway create extracts the pack (~10x its size) now, not in the first command.
	warm := l.warmMachine(spec.ID)
	err = errors.Join(l.createFromPack(ctx, spec.ID, nil, "machine", "create", "--name", warm, "--from", l.packFile(spec.ID)), l.remove(ctx, warm))
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(l.packFile(spec.ID))
	if err != nil {
		return 0, fmt.Errorf("stat pack: %w", err)
	}
	return info.Size(), nil
}

// RemoveImage deletes the image's build and warm machines, its pack and smolvm's extraction of it.
func (l *SmolvmLauncher) RemoveImage(ctx context.Context, id string) error {
	l.packLocksMu.Lock()
	delete(l.packLocks, id)
	l.packLocksMu.Unlock()
	err := errors.Join(l.remove(ctx, l.buildMachine(id)), l.remove(ctx, l.warmMachine(id)))
	for _, path := range []string{l.packFile(id), l.previousPackFile(id)} {
		err = errors.Join(err, l.removePack(ctx, path))
	}
	if rmErr := os.Remove(filepath.Join(l.cfg.PacksDir, id)); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		err = errors.Join(err, fmt.Errorf("delete pack stub: %w", rmErr))
	}
	return err
}

// removePack deletes smolvm's extraction of a pack (~10x its size), then the pack; a missing pack is a no-op. The prune
// needs the file, as it names the extraction by the pack's checksum, and skips an extraction a machine still uses;
// smolvm's own trim on machine delete frees that one later. Like remove, it outlives the caller's context.
func (l *SmolvmLauncher) removePack(ctx context.Context, path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	if _, err := l.smolvm(ctx, nil, nil, "pack", "prune", "--artifact", path); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("delete pack: %w", err)
	}
	return nil
}

// Boot creates the sandbox's machine from the image's pack unless it exists, and starts it unless it runs.
// An existing sandbox keeps its create-time egress and resources and its start's credentials: a reuser must key on them.
func (l *SmolvmLauncher) Boot(ctx context.Context, spec SandboxSpec) error {
	machine := l.sandboxMachine(spec.ID)
	all, err := l.machines(ctx)
	if err != nil {
		return err
	}
	state, exists := all[machine]
	if !exists {
		credArgs, _ := credentialArgs(spec.Credentials)
		escArgs, _ := escalationArgs(spec.EscalationCredentials)
		create := append([]string{"machine", "create", "--name", machine, "--from", l.packFile(spec.ImageID)},
			egressArgs(escalatedEgress(spec.EgressHosts, spec.EscalationHosts), l.cfg.NetBackend)...)
		create = append(slices.Concat(create, credArgs, escArgs), resourceArgs(spec.CPU, spec.MemoryBytes, spec.DiskBytes)...)
		// create stores bindings, not values, so like the base credentials the escalation's get theirs only at start.
		if err = l.createFromPack(ctx, spec.ImageID, nil, append(append(create, "--"), servicesWorkload...)...); err != nil {
			return err
		}
	}
	if state == smolvmRunning {
		return nil
	}
	return l.start(ctx, machine, spec)
}

// start starts a stopped machine. Credential values reach only its env, from which the host proxy substitutes them; the
// guest gets placeholders.
func (l *SmolvmLauncher) start(ctx context.Context, machine string, spec SandboxSpec) error {
	_, credEnv := credentialArgs(spec.Credentials)
	_, escEnv := escalationArgs(spec.EscalationCredentials)
	_, err := l.smolvm(ctx, nil, slices.Concat(credEnv, escEnv), "machine", "start", "--name", machine)
	return err
}

// Rebind stops the machine, swaps its escalation for spec's (rebindArgs) and starts it again: values live only in a
// start's env, so a restart is what takes them away.
func (l *SmolvmLauncher) Rebind(ctx context.Context, spec SandboxSpec) error {
	machine := l.sandboxMachine(spec.ID)
	if err := l.Stop(ctx, spec.ID); err != nil {
		return err
	}
	out, err := l.smolvm(ctx, nil, nil, "machine", "status", "--name", machine, "--json")
	if err != nil {
		return err
	}
	var status struct {
		Credentials []struct {
			Name string `json:"name"`
		} `json:"credentials"`
	}
	if err = json.Unmarshal(out, &status); err != nil {
		return fmt.Errorf("parse smolvm machine status: %w", err)
	}
	var bound []string
	for _, c := range status.Credentials {
		if strings.HasPrefix(c.Name, "e") {
			bound = append(bound, c.Name)
		}
	}
	_, escEnv := escalationArgs(spec.EscalationCredentials)
	for _, args := range rebindArgs(machine, bound, spec) {
		// credentials add refuses a binding whose var is unset, even on a stopped machine (smolvm 1.37.0); no other call
		// gets the values.
		var env []string
		if args[1] == "credentials" && args[2] == "add" {
			env = escEnv
		}
		if _, err = l.smolvm(ctx, nil, env, args...); err != nil {
			return err
		}
	}
	return l.start(ctx, machine, spec)
}

// rebindArgs swap a stopped machine's escalation: they remove its bound escalation credentials, then reset a restricted
// allow list to spec's, then add spec's escalation credentials, as smolvm refuses removing a host a credential still uses.
func rebindArgs(machine string, bound []string, spec SandboxSpec) [][]string {
	var calls [][]string
	if len(bound) > 0 {
		calls = append(calls, append([]string{"machine", "credentials", "remove", "--name", machine}, bound...))
	}
	if len(spec.EgressHosts) > 0 {
		calls = append(calls, append([]string{"machine", "update", "--name", machine, "--reset-allow-list"},
			egressArgs(escalatedEgress(spec.EgressHosts, spec.EscalationHosts), "")...))
	}
	args, _ := escalationArgs(spec.EscalationCredentials)
	for i := 0; i < len(args); i += 2 {
		calls = append(calls, []string{"machine", "credentials", "add", "--name", machine, args[i], args[i+1]})
	}
	return calls
}

// Exec hands the agent its job and runs it through exec, then copies the logs out.
func (l *SmolvmLauncher) Exec(ctx context.Context, spec SandboxSpec, job sandboxagent.Job, cancel <-chan struct{}) (status sandboxagent.Status, err error) {
	machine := l.sandboxMachine(spec.ID)
	defer func() {
		// Logs are copied also after a deadline or a failed exec.
		if cerr := l.copyLogs(ctx, machine, spec.LogDir); cerr != nil {
			l.cfg.Logger.WarnContext(ctx, "copy sandbox logs", "sandbox", spec.ID, "error", cerr)
		}
	}()
	if creds := slices.Concat(spec.Credentials, spec.EscalationCredentials); len(creds) > 0 {
		// Phases get a clean env, so the agent passes on the placeholders and the CA of smolvm's proxy.
		job.PassEnv = append(job.PassEnv, credentialCAEnv...)
		for _, c := range creds {
			job.PassEnv = append(job.PassEnv, c.Env)
		}
	}
	data, err := json.Marshal(job)
	if err != nil {
		return status, fmt.Errorf("encode job: %w", err)
	}
	// An earlier job's cancel file, pid file and logs must not reach this one; its cancel exec ended before its Exec
	// returned.
	if _, err = l.exec(ctx, nil, machine, "rm", "-rf", sandboxagent.DefaultCancelPath, sandboxagent.DefaultPIDPath, sandboxagent.DefaultCommandPIDPath, sandboxagent.DefaultLogDir); err != nil {
		return status, fmt.Errorf("clear an earlier job's cancel file, pid file and logs: %w", err)
	}
	if err = l.copyIn(ctx, machine, sandboxagent.DefaultJobPath, data); err != nil {
		return status, err
	}
	// A cancel before the agent runs leaves its cancel file, which the agent checks as it starts.
	running, delivered := make(chan struct{}), make(chan struct{})
	defer func() {
		close(running)
		<-delivered
	}()
	go func() {
		defer close(delivered)
		select {
		case <-cancel:
			cctx, stop := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
			defer stop()
			if _, cerr := l.exec(cctx, nil, machine, sandboxagent.AgentPath, "cancel"); cerr != nil {
				l.cfg.Logger.WarnContext(cctx, "deliver cancel to agent", "sandbox", spec.ID, "error", cerr)
			}
		case <-running:
		}
	}()
	out, err := l.exec(ctx, nil, machine, sandboxagent.AgentPath, "run")
	if err != nil {
		return status, err
	}
	if err = json.Unmarshal(lastLine(out), &status); err != nil {
		return status, fmt.Errorf("parse agent status: %w", err)
	}
	return status, nil
}

// Stop stops the sandbox's machine, which keeps its disk; a stopped machine is a no-op and an unknown one an error. It
// outlives ctx's cancellation.
func (l *SmolvmLauncher) Stop(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	name := l.sandboxMachine(id)
	all, err := l.machines(ctx)
	if err != nil {
		return err
	}
	state, exists := all[name]
	if !exists {
		return fmt.Errorf("stop machine %s: not found", name)
	}
	if state != smolvmRunning {
		return nil
	}
	_, err = l.smolvm(ctx, nil, nil, "machine", "stop", "--name", name)
	return err
}

// Remove deletes the sandbox's machine with its disks.
func (l *SmolvmLauncher) Remove(ctx context.Context, id string) error {
	return l.remove(ctx, l.sandboxMachine(id))
}

// lastLine is the last non-empty line of out, where the agent prints its status.
func lastLine(out []byte) []byte {
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	return lines[len(lines)-1]
}

// copyLog has the agent write one log to a guest file and copies it out: smolvm exec drops output past 11 MiB, still exiting 0.
func (l *SmolvmLauncher) copyLog(ctx context.Context, machine, dir, name string) error {
	guest := "/tmp/sandbox-log-copy"
	if _, err := l.exec(ctx, nil, machine, sandboxagent.AgentPath, "log", name, "--tail", strconv.FormatInt(math.MaxInt64, 10), "--to", guest); err != nil {
		return err
	}
	_, err := l.smolvm(ctx, nil, nil, "machine", "cp", machine+":"+guest, filepath.Join(dir, name))
	return err
}

// copyLogs fetches every log through the agent, which reads a finished log or the kept chunks of one cut short.
func (l *SmolvmLauncher) copyLogs(ctx context.Context, machine, dir string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	var err error
	for _, phase := range sandboxagent.Phases {
		for _, stream := range []string{sandboxagent.StreamStdout, sandboxagent.StreamStderr} {
			err = errors.Join(err, l.copyLog(ctx, machine, dir, sandboxagent.LogName(phase, stream)))
		}
	}
	return err
}

// ReadLog reads the tail of a running machine's log through the agent; the API keeps tail under exec's 11 MiB output cap.
func (l *SmolvmLauncher) ReadLog(ctx context.Context, id, name string, tail int64) ([]byte, error) {
	return l.exec(ctx, nil, l.sandboxMachine(id), sandboxagent.AgentPath, "log", name, "--tail", strconv.FormatInt(tail, 10))
}

// Connect runs the agent's connect as root through an interactive exec, whose stdin and stdout stream both ways.
// Killing that exec SIGKILLs the guest process (1.37), so the agent reaps a dead connect's cgroup.
func (l *SmolvmLauncher) Connect(ctx context.Context, id, kind string) (io.ReadWriteCloser, error) {
	// #nosec G204 -- the configured smolvm, with arguments the service builds and a kind the API validated.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), l.cfg.Bin, "machine", "exec", "--name", l.sandboxMachine(id), "--user", "root", "-i", "--",
		sandboxagent.AgentPath, "connect", "--kind", kind)
	cmd.SysProcAttr = ownGroup()
	return startConn(cmd)
}

// Cleanup deletes every machine with the service's prefix and unfinished base packs: an earlier run's commands and
// builds never resume.
func (l *SmolvmLauncher) Cleanup(ctx context.Context) error {
	all, err := l.machines(ctx)
	if err != nil {
		return err
	}
	for name := range all {
		if strings.HasPrefix(name, l.cfg.Prefix) {
			err = errors.Join(err, l.remove(ctx, name))
		}
	}
	return errors.Join(err, l.removeUnfinishedBases("*"))
}
