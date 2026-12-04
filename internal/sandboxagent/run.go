package sandboxagent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// basePath is every phase's PATH unless the job's env replaces it.
const basePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// waitDelay bounds how long children that left the process group may hold a finished phase's stdout or stderr open.
const waitDelay = 2 * time.Second

// Run runs the job's phases in order and returns how each ended. Closing cancel stops setup or command (TERM, then KILL
// after the job's KillGrace) and skips what follows except teardown, which a cancel never cuts. Cancelling ctx is a hard
// abort: the running phase is killed at once and nothing more runs.
func Run(ctx context.Context, cfg Config, job Job, cancel <-chan struct{}) Status {
	var st Status
	// A session that started as the previous command phase ended, with its agent killed since, ends here.
	killCgroups(cfg.CgroupDir)
	exports := ServiceExports(cfg.ServicesDir)
	logs, err := openLogs(cfg.LogDir, job.LogLimitBytes)
	defer logs.close()
	if err != nil {
		for _, phase := range Phases {
			res := st.Result(phase)
			res.State = StateSkipped
			if job.Step(phase) != nil {
				res.State, res.Error = StateFailedToStart, err.Error()
			}
		}
		return st
	}
	setupFailed := false
	for _, phase := range Phases {
		step, res := job.Step(phase), st.Result(phase)
		switch {
		case step == nil, ctx.Err() != nil:
			res.State = StateSkipped
		case phase == PhaseTeardown:
			// A nil channel never fires: only teardown's timeout and a hard abort stop it.
			*res = runPhase(ctx, cfg, job, phase, nil, logs, exports)
		case setupFailed || closed(cancel):
			res.State = StateSkipped
		default:
			*res = runPhase(ctx, cfg, job, phase, cancel, logs, exports)
			setupFailed = phase == PhaseSetup && !res.Succeeded()
		}
	}
	st.Cancelled = closed(cancel) || ctx.Err() != nil
	return st
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// runPhase starts the phase as its user and waits for it, stopping it on timeout, cancel or abort.
func runPhase(ctx context.Context, cfg Config, job Job, phase string, cancel <-chan struct{}, logs logFiles, exports map[string]string) (res Result) {
	step := job.Step(phase)
	stdout, stderr := logs[LogName(phase, StreamStdout)], logs[LogName(phase, StreamStderr)]
	started := time.Now().UTC()
	res = Result{State: StateFailedToStart, ExitCode: nil, Error: "", StartedAt: &started, EndedAt: nil, Truncated: false}
	// Named result, so the deferred end time and truncation reach the caller.
	defer func() {
		ended := time.Now().UTC()
		res.EndedAt, res.Truncated = &ended, stdout.truncated || stderr.truncated
	}()
	who := ""
	if phase == PhaseCommand {
		who = cfg.WorkerUser
	}
	cmd, err := prepare(ctx, step, who, job.PassEnv, exports, job.Env)
	if err == nil {
		cmd.Stdout, cmd.Stderr = stdout, stderr
		err = cmd.Start()
	}
	if err != nil {
		res.Error = err.Error()
		stderr.note("sandbox-agent: start " + phase + ": " + err.Error())
		return res
	}
	pgid := cmd.Process.Pid
	if phase == PhaseCommand && cfg.CommandPIDPath != "" {
		if err = os.WriteFile(cfg.CommandPIDPath, []byte(strconv.Itoa(procPID(pgid))+"\n"), 0o600); err != nil {
			stderr.note("sandbox-agent: write command pid file: " + err.Error())
		}
		defer func() {
			if endErr := endCommandPhase(cfg); endErr != nil {
				stderr.note("sandbox-agent: " + endErr.Error())
			}
		}()
		stopReap := make(chan struct{})
		defer close(stopReap)
		go reapSessions(cfg.CgroupDir, stopReap)
	}
	done := make(chan error, 1)
	go func() {
		// Killing the group before the leader is reaped keeps its id reserved, so stragglers die and nothing else is hit.
		if waitExited(pgid) {
			signalGroup(pgid, syscall.SIGKILL)
		}
		done <- cmd.Wait()
	}()
	stopped, waitErr := wait(ctx, step.Timeout, job.KillGrace, cancel, pgid, done)
	res.State = StateExited
	if stopped != "" {
		res.State = stopped
	}
	if code, ok := exitCode(cmd.ProcessState, stopped == ""); ok {
		res.ExitCode = &code
	}
	if exitErr := (*exec.ExitError)(nil); waitErr != nil && !errors.As(waitErr, &exitErr) {
		res.Error = waitErr.Error()
	}
	return res
}

// wait returns the stop reason (empty when the process exited on its own) and the error of cmd.Wait.
func wait(ctx context.Context, timeout, grace time.Duration, cancel <-chan struct{}, pgid int, done <-chan error) (string, error) {
	var expired <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		expired = timer.C
	}
	stopped := ""
	select {
	case err := <-done:
		return "", err
	case <-expired:
		stopped = StateTimedOut
	case <-cancel:
		stopped = StateCancelled
	case <-ctx.Done():
		signalGroup(pgid, syscall.SIGKILL)
		return StateCancelled, <-done
	}
	// A process that ended as the stop fired exited on its own.
	select {
	case err := <-done:
		return "", err
	default:
	}
	signalGroup(pgid, syscall.SIGTERM)
	graceTimer := time.NewTimer(grace)
	defer graceTimer.Stop()
	select {
	case err := <-done:
		return stopped, err
	case <-graceTimer.C:
	case <-ctx.Done():
	}
	signalGroup(pgid, syscall.SIGKILL)
	return stopped, <-done
}

func signalGroup(pgid int, sig syscall.Signal) {
	_ = syscall.Kill(-pgid, sig) //nolint:errcheck // ESRCH when the group is gone is the expected outcome.
}

// exitCode is the process's exit status, 128 plus the signal for one killed by a signal; ownExit drops a stopped
// process's signal death, which only says how it was stopped.
func exitCode(state *os.ProcessState, ownExit bool) (int, bool) {
	if state == nil {
		return 0, false
	}
	if state.Exited() {
		return state.ExitCode(), true
	}
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ownExit {
		return 128 + int(ws.Signal()), true
	}
	return 0, false
}

// prepare builds the phase's process as who (empty: the agent's own user), in its own process group, with a clean env
// plus, each over the last, the services' exports, the agent's own passEnv variables and jobEnv.
func prepare(ctx context.Context, step *Step, who string, passEnv []string, exports, jobEnv map[string]string) (*exec.Cmd, error) {
	if len(step.Argv) == 0 || step.Argv[0] == "" {
		return nil, errors.New("empty argv")
	}
	u, err := lookupUser(who)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	maps.Copy(env, exports)
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok { //nolint:forbidigo // passing the guest's env on to phases, not configuration.
			env[k] = v
		}
	}
	maps.Copy(env, jobEnv)
	// A hard abort kills the leader through ctx and the group through wait.
	return u.command(ctx, step.Argv, env), nil
}

// command builds argv as u, in its own process group, in u's home (else /), with u's base env plus env over it.
func (u runAs) command(ctx context.Context, argv []string, env map[string]string) *exec.Cmd {
	full := map[string]string{"PATH": basePath, "HOME": u.home, "USER": u.name, "LOGNAME": u.name}
	maps.Copy(full, env)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- running the host's jobs and the image's services is the agent's purpose.
	for _, k := range slices.Sorted(maps.Keys(full)) {
		cmd.Env = append(cmd.Env, k+"="+full[k])
	}
	cmd.Dir = "/"
	if info, err := os.Stat(u.home); err == nil && info.IsDir() {
		cmd.Dir = u.home
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: u.credential} //nolint:exhaustruct_v5 // only the group and user matter.
	cmd.WaitDelay = waitDelay
	return cmd
}

// runAs is a phase's user; credential is nil when that is the agent's own user, so nothing is switched.
type runAs struct {
	name, home string
	credential *syscall.Credential
}

// lookupUser resolves name, empty meaning the agent's own user; switching to another user needs root.
func lookupUser(name string) (runAs, error) {
	var found *user.User
	var err error
	if name == "" {
		found, err = user.Current()
	} else {
		found, err = user.Lookup(name)
	}
	if err != nil {
		return runAs{}, fmt.Errorf("look up user %q: %w", name, err)
	}
	result := runAs{name: found.Username, home: found.HomeDir, credential: nil}
	uid, err := strconv.ParseUint(found.Uid, 10, 32)
	if err != nil {
		return runAs{}, fmt.Errorf("uid of %s: %w", found.Username, err)
	}
	if int(uid) == os.Getuid() {
		return result, nil
	}
	if os.Geteuid() != 0 {
		return runAs{}, fmt.Errorf("running as %s needs root", found.Username)
	}
	gid, err := strconv.ParseUint(found.Gid, 10, 32)
	if err != nil {
		return runAs{}, fmt.Errorf("gid of %s: %w", found.Username, err)
	}
	groupIDs, err := found.GroupIds()
	if err != nil {
		return runAs{}, fmt.Errorf("groups of %s: %w", found.Username, err)
	}
	groups := make([]uint32, 0, len(groupIDs))
	for _, id := range groupIDs {
		group, parseErr := strconv.ParseUint(id, 10, 32)
		if parseErr != nil {
			return runAs{}, fmt.Errorf("group %s of %s: %w", id, found.Username, parseErr)
		}
		groups = append(groups, uint32(group))
	}
	result.credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups, NoSetGroups: false}
	return result, nil
}
