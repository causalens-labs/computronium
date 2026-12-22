// Package sandboxagent is the supervisor that runs inside a sandbox VM: it runs a job's setup, command and teardown phases
// with timeouts, cancels by TERM then KILL, always runs teardown, and writes each phase's output to capped log files.
// Connect serves a shell in the running command phase over framed stdio. Services keeps the image's background services up.
// It has no listener: the host hands it a job file and drives it through `smolvm machine exec`.
package sandboxagent

import (
	"time"
)

// Phase names, in run order; they also name the log files.
const (
	PhaseSetup    = "setup"
	PhaseCommand  = "command"
	PhaseTeardown = "teardown"
)

// Phases lists the phases in run order.
var Phases = []string{PhaseSetup, PhaseCommand, PhaseTeardown}

// Streams of a phase, the suffixes of its log files.
const (
	StreamStdout = "stdout"
	StreamStderr = "stderr"
)

// LogName is the file name, in the log dir, of a phase's stream.
func LogName(phase, stream string) string { return phase + "." + stream }

// Guest paths and defaults; the process launcher overrides them to run the agent outside a VM.
const (
	DefaultJobPath    = "/run/sandbox-job.json"
	DefaultCancelPath = "/run/sandbox-cancel"
	DefaultPIDPath    = "/run/sandbox-agent.pid"
	DefaultLogDir     = "/var/log/sandbox"
	DefaultWorkerUser = "worker"
	// DefaultCommandPIDPath holds the command phase's pid while it runs, root-only, for connect.
	DefaultCommandPIDPath = "/run/sandbox-command.pid"
	// DefaultCgroupDir parents connect sessions' cgroups.
	DefaultCgroupDir = "/sys/fs/cgroup/sandbox-connect"
	// AgentPath is where an image build installs the agent binary.
	AgentPath = "/usr/local/bin/sandbox-agent"
)

// Step is one phase's process; a nil step is skipped.
type Step struct {
	Argv    []string      `json:"argv"`
	Timeout time.Duration `json:"timeout"`
}

// Job is what the host hands the agent; it holds secrets in Env, so it lives only in a root-only file deleted on read.
type Job struct {
	// Setup and Teardown run as root, Command as the worker user; a root step runs a part as the worker with
	// "$SANDBOX_AGENT" as-worker. Teardown runs whatever happened before it, with SANDBOX_COMMAND_STATE and
	// SANDBOX_COMMAND_EXIT_CODE saying how the command ended.
	Setup    *Step `json:"setup,omitempty"`
	Command  *Step `json:"command,omitempty"`
	Teardown *Step `json:"teardown,omitempty"`
	// Env is added to every phase's environment, over the agent's base env (PATH, HOME, USER, LOGNAME).
	Env map[string]string `json:"env,omitempty"`
	// PassEnv names variables of the agent's own environment every phase gets, under Env, e.g. the credential
	// placeholders and CA paths smolvm sets in the machine's env.
	PassEnv []string `json:"pass_env,omitempty"`
	// KillGrace is how long a cancelled or timed out phase has between SIGTERM to its process group and SIGKILL.
	KillGrace time.Duration `json:"kill_grace"`
	// LogLimitBytes caps each log file: past it only the first and last halves are kept, in quarters, with a marker
	// between; the phase is marked truncated. Zero or less keeps everything.
	LogLimitBytes int64 `json:"log_limit_bytes"`
}

// Step returns the job's step for phase, nil when the phase is skipped.
func (j Job) Step(phase string) *Step {
	switch phase {
	case PhaseSetup:
		return j.Setup
	case PhaseCommand:
		return j.Command
	case PhaseTeardown:
		return j.Teardown
	}
	return nil
}

// Result states of a phase.
const (
	// StateSkipped: no step, or an earlier phase failed or was cancelled (teardown is never skipped when it has a step).
	StateSkipped = "skipped"
	// StateExited: the process exited on its own; ExitCode says how.
	StateExited = "exited"
	// StateTimedOut: killed for running past its timeout.
	StateTimedOut = "timed_out"
	// StateCancelled: killed by a cancel.
	StateCancelled = "cancelled"
	// StateFailedToStart: the process could not be started (bad argv, unknown user); Error says why.
	StateFailedToStart = "failed_to_start"
)

// Result is how one phase ended.
type Result struct {
	State string `json:"state"`
	// ExitCode is set for StateExited, and for timed out or cancelled processes that exited after TERM before KILL.
	ExitCode  *int       `json:"exit_code,omitempty"`
	Error     string     `json:"error,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	// Truncated means the middle of a log file of the phase was dropped to stay within LogLimitBytes.
	Truncated bool `json:"truncated,omitempty"`
}

// Succeeded reports whether the phase exited 0.
func (r Result) Succeeded() bool {
	return r.State == StateExited && r.ExitCode != nil && *r.ExitCode == 0
}

// Status is what the agent reports, on stdout of `sandbox-agent run`, once every phase has ended.
type Status struct {
	Cancelled bool   `json:"cancelled"`
	Setup     Result `json:"setup"`
	Command   Result `json:"command"`
	Teardown  Result `json:"teardown"`
}

// Result returns the status's result for phase.
func (s *Status) Result(phase string) *Result {
	switch phase {
	case PhaseSetup:
		return &s.Setup
	case PhaseCommand:
		return &s.Command
	case PhaseTeardown:
		return &s.Teardown
	}
	return nil
}

// Config is where the agent writes its logs, who runs the command phase and connect sessions, and how connect finds them.
type Config struct {
	LogDir string
	// WorkerUser runs the command phase; empty runs it as the agent's own user (process launcher, tests), and only then may
	// a connect session run as root.
	WorkerUser string
	// AgentPath is the agent's binary, which setup and teardown get as $SANDBOX_AGENT to run a part as the worker with
	// "$SANDBOX_AGENT" as-worker -- CMD; empty, where the agent runs in-process or has no worker user, sets none.
	AgentPath string
	// CommandPIDPath holds the command phase's pid while it runs; empty keeps no file, so connect finds nothing.
	CommandPIDPath string
	// CgroupDir parents connect sessions' cgroups; empty or not on cgroup v2 kills a session's process group instead.
	CgroupDir string
	// ServicesDir holds the service specs: their exports every phase gets, and vnc.json tells connect the display capability
	// is installed; empty means neither.
	ServicesDir string
}
