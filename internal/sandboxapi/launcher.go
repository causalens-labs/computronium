package sandboxapi

import (
	"context"
	"io"
	"maps"
	"time"

	"github.com/causalens-labs/computronium/internal/sandboxagent"
)

// ImageSpec is what a launcher needs to build an image's pack.
type ImageSpec struct {
	ID        string
	BaseImage string
	// BuildArgv runs as root in the build VM after the agent and the worker user are installed.
	BuildArgv []string
	BuildEnv  map[string]string
	// Layers are extracted in order (root/ over /, the rest into their Dir) after the agent and worker are installed, before BuildArgv; never stored.
	Layers       []sandboxagent.Layer
	BuildTimeout time.Duration
	CPU          int64
	MemoryBytes  int64
	DiskBytes    int64
	// EgressHosts limits the build VM's egress, as SandboxSpec's; never stored.
	EgressHosts []string
	// FromPrevious starts the build VM from the image's current pack instead of BaseImage; a missing pack fails the build.
	FromPrevious bool
}

// SandboxSpec is a sandbox: a VM booted from its image's pack, in which the agent runs jobs.
type SandboxSpec struct {
	// ID names the sandbox, i.e. the VM, not a command: its command's id, or its own id when kept.
	ID          string
	ImageID     string
	CPU         int64
	MemoryBytes int64
	DiskBytes   int64
	// LogDir is the host dir that receives the agent's log files.
	LogDir string
	// EgressHosts limits egress to these hosts, wildcards, IPs and CIDRs; empty allows all.
	EgressHosts []string
	// Credentials are substituted by the host on HTTPS to their hosts; the guest sees a placeholder. Never stored.
	Credentials []Credential
	// EscalationHosts widen a restricted EgressHosts, and EscalationCredentials add to Credentials, while an escalation lasts.
	EscalationHosts       []string
	EscalationCredentials []Credential
}

// Credential is a secret the guest holds as a placeholder in Env, swapped for Value on HTTPS requests to Hosts.
type Credential struct {
	Env   string   `json:"env"`
	Value string   `json:"value"`
	Hosts []string `json:"hosts"`
}

// withCredentialValues gives the job the credentials' real values as env, for launchers that are not a boundary.
func withCredentialValues(job sandboxagent.Job, creds []Credential) sandboxagent.Job {
	if len(creds) == 0 {
		return job
	}
	job.Env = maps.Clone(job.Env)
	if job.Env == nil {
		job.Env = map[string]string{}
	}
	for _, c := range creds {
		job.Env[c.Env] = c.Value
	}
	return job
}

// Launcher builds packs and runs sandboxes from them; the service's queue and records are the same for every launcher.
type Launcher interface {
	// Build makes the image's pack from its base image, the agent and the build command, writing its output to log, and
	// returns the pack's size. A failed build leaves nothing behind.
	Build(ctx context.Context, spec ImageSpec, log io.Writer) (int64, error)
	// RemoveImage deletes the image's pack; an unknown image is a no-op.
	RemoveImage(ctx context.Context, id string) error
	// Boot makes sandbox spec.ID run from its image's pack: it creates it if missing and starts it when stopped. A failed
	// Boot may leave a sandbox for Remove.
	Boot(ctx context.Context, spec SandboxSpec) error
	// Rebind restarts an existing sandbox, running or stopped, bound to spec's escalation instead of its own, keeping its
	// disk; the rest of its binding is spec's already. A failed Rebind leaves the sandbox fit only for Remove.
	Rebind(ctx context.Context, spec SandboxSpec) error
	// Exec has a booted sandbox's agent run job, then copies the agent's logs into spec.LogDir, also when it failed. Once
	// cancel closes, the agent cancels (teardown still runs), including when it closed before the agent started.
	// Cancelling ctx aborts the job without teardown. A failed or aborted Exec leaves the sandbox fit only for Remove.
	Exec(ctx context.Context, spec SandboxSpec, job sandboxagent.Job, cancel <-chan struct{}) (sandboxagent.Status, error)
	// Stop stops a booted sandbox, keeping its disk; its RAM, processes, /run and /tmp are lost, and Boot starts it again.
	// A stopped one is a no-op and an unknown one an error. It outlives ctx's cancellation.
	Stop(ctx context.Context, id string) error
	// Remove deletes the sandbox with its disk; an unknown one is a no-op. It outlives ctx's cancellation.
	Remove(ctx context.Context, id string) error
	// ReadLog reads the last tail bytes of a running sandbox's log as it is now.
	ReadLog(ctx context.Context, id, name string, tail int64) ([]byte, error)
	// Connect starts a session of kind (one of sandboxagent.ConnectKinds) in a sandbox's running command phase and returns
	// the agent's framed stdio (sandboxagent frames). A failure to start, e.g. sandboxagent.ErrNoCommandPhase, comes from
	// Read. Close ends the session; the agent also ends it when heartbeats stop.
	Connect(ctx context.Context, sandboxID, kind string) (io.ReadWriteCloser, error)
	// Cleanup removes every sandbox and build machine an earlier run of the service left.
	Cleanup(ctx context.Context) error
}
