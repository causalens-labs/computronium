package sandboxapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/causalens-labs/computronium/internal/sandboxagent"
	"github.com/causalens-labs/computronium/internal/sandboxjail"
)

// MockConfig configures the mock launcher.
type MockConfig struct {
	Helper *sandboxjail.Helper
	// AgentBin is the sandbox_agent binary, statically linked, that every image gets.
	AgentBin string
	// Dir holds packs/ (one root dir per image) and sandboxes/ (one copy per sandbox).
	Dir    string
	Logger *slog.Logger
}

// MockLauncher stands in for smolvm where VMs cannot nest (the dev sandbox, CI): a pack is the base image's root dir
// after the same setup, layers and build as smolvm's, and each sandbox is a copy of it, on which jobs run the agent in a jail.
// Jails share the host's kernel and network, ignore cpu, memory, disk and egress hosts, and get credentials' real
// values; root in a jail is root on its files.
type MockLauncher struct{ cfg MockConfig }

// NewMockLauncher checks cfg and returns a launcher.
func NewMockLauncher(cfg MockConfig) (*MockLauncher, error) {
	if cfg.Helper == nil || cfg.AgentBin == "" || cfg.Dir == "" || cfg.Logger == nil {
		return nil, errors.New("helper, agent bin, dir and logger are required")
	}
	if _, err := os.Stat(cfg.AgentBin); err != nil {
		return nil, fmt.Errorf("agent binary: %w", err)
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("resolve dir: %w", err)
	}
	cfg.Dir = dir
	for _, d := range []string{"packs", "sandboxes"} {
		if err = os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, fmt.Errorf("create %s dir: %w", d, err)
		}
	}
	return &MockLauncher{cfg: cfg}, nil
}

func (l *MockLauncher) pack(id string) string    { return filepath.Join(l.cfg.Dir, "packs", id) }
func (l *MockLauncher) sandbox(id string) string { return filepath.Join(l.cfg.Dir, "sandboxes", id) }

// jail runs argv as root in root, output to log, with input written root-only at inputPath first.
func (l *MockLauncher) jail(ctx context.Context, root string, log io.Writer, inputPath string, input []byte, argv ...string) error {
	if _, err := fmt.Fprintf(log, "$ %s\n", strings.Join(argv, " ")); err != nil {
		return fmt.Errorf("write build log: %w", err)
	}
	return l.cfg.Helper.Jail(ctx, sandboxjail.Run{
		Root: root, Argv: argv, Input: input, InputPath: inputPath, OnCancel: nil, Cancel: nil, Stdout: log, Stderr: log,
	})
}

// Build extracts the base image, or copies the image's pack when spec.FromPrevious, then runs smolvm's setup, layers and build command in it as root.
func (l *MockLauncher) Build(ctx context.Context, spec ImageSpec, log io.Writer) (size int64, err error) {
	// Not a boundary: egress hosts are not enforced.
	h, tmp := l.cfg.Helper, l.pack(spec.ID)+".tmp"
	defer func() {
		if err != nil {
			err = errors.Join(err, l.RemoveImage(context.WithoutCancel(ctx), spec.ID))
		}
	}()
	if err = h.Remove(ctx, tmp); err != nil {
		return 0, err
	}
	if spec.FromPrevious {
		if _, err = os.Stat(l.pack(spec.ID)); err != nil {
			return 0, fmt.Errorf("find the previous pack: %w", err)
		}
		err = h.Copy(ctx, l.pack(spec.ID), tmp)
	} else {
		err = h.Fetch(ctx, spec.BaseImage, tmp, log)
	}
	if err != nil {
		return 0, err
	}
	// The agent's copy goes where setupScript installs it from.
	if err = h.Copy(ctx, l.cfg.AgentBin, filepath.Join(tmp, "tmp", "sandbox-agent")); err != nil {
		return 0, err
	}
	if err = l.jail(ctx, tmp, log, "", nil, "sh", "-c", setupScript); err != nil {
		return 0, err
	}
	if len(spec.Layers) > 0 {
		data, jerr := json.Marshal(spec.Layers)
		if jerr != nil {
			return 0, fmt.Errorf("encode layers: %w", jerr)
		}
		if err = l.jail(ctx, tmp, log, sandboxagent.DefaultLayersPath, data, sandboxagent.AgentPath, "unpack", "--layers", sandboxagent.DefaultLayersPath); err != nil {
			return 0, fmt.Errorf("unpack layers: %w", err)
		}
	}
	bctx, cancel := context.WithTimeout(ctx, spec.BuildTimeout)
	err = l.jail(bctx, tmp, log, buildEnvPath, envScript(spec.BuildEnv), buildCommand(spec.BuildArgv)...)
	cancel()
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrBuildCommand, err)
	}
	if err = l.jail(ctx, tmp, log, "", nil, sandboxagent.AgentPath, "services", "check"); err != nil {
		return 0, fmt.Errorf("%w: services check: %w", ErrBuildCommand, err)
	}
	if err = h.Remove(ctx, l.pack(spec.ID)); err != nil {
		return 0, err
	}
	if err = os.Rename(tmp, l.pack(spec.ID)); err != nil {
		return 0, fmt.Errorf("move pack: %w", err)
	}
	return h.Size(ctx, l.pack(spec.ID))
}

// RemoveImage deletes the image's pack and any unfinished build of it.
func (l *MockLauncher) RemoveImage(ctx context.Context, id string) error {
	return errors.Join(l.cfg.Helper.Remove(ctx, l.pack(id)), l.cfg.Helper.Remove(ctx, l.pack(id)+".tmp"))
}

// Boot copies the image's pack to the sandbox's dir, unless it is there already.
func (l *MockLauncher) Boot(ctx context.Context, spec SandboxSpec) error {
	dir := l.sandbox(spec.ID)
	if _, err := os.Stat(dir); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("find sandbox: %w", err)
	}
	return l.cfg.Helper.Copy(ctx, l.pack(spec.ImageID), dir)
}

// Exec has the agent run job in a jail on the sandbox's dir, with the services up around it, then copies the logs out.
func (l *MockLauncher) Exec(ctx context.Context, spec SandboxSpec, job sandboxagent.Job, cancel <-chan struct{}) (status sandboxagent.Status, err error) {
	dir := l.sandbox(spec.ID)
	defer func() {
		if cerr := copyHostLogs(filepath.Join(dir, sandboxagent.DefaultLogDir), spec.LogDir); cerr != nil {
			l.cfg.Logger.WarnContext(ctx, "copy sandbox logs", "sandbox", spec.ID, "error", cerr)
		}
	}()
	// An earlier job's cancel file, pid files and logs must not reach this one; jails die with their agent, so no cancel
	// lands later.
	if err = l.jail(ctx, dir, io.Discard, "", nil, "rm", "-rf", sandboxagent.DefaultCancelPath, sandboxagent.DefaultPIDPath, sandboxagent.DefaultCommandPIDPath, sandboxagent.DefaultLogDir); err != nil {
		return status, fmt.Errorf("clear an earlier job's cancel file, pid file and logs: %w", err)
	}
	// Not a boundary: egress hosts are not enforced and credentials arrive as their real values.
	data, err := json.Marshal(withCredentialValues(job, slices.Concat(spec.Credentials, spec.EscalationCredentials)))
	if err != nil {
		return status, fmt.Errorf("encode job: %w", err)
	}
	// A cancel before the agent runs reaches it as its cancel file, which it checks as it starts.
	var stdout strings.Builder
	stderr := newTailBuffer(2000)
	err = l.cfg.Helper.Jail(ctx, sandboxjail.Run{
		Root: dir, Argv: []string{sandboxagent.AgentPath, "run", "--services"}, Input: data, InputPath: sandboxagent.DefaultJobPath,
		OnCancel: []string{sandboxagent.AgentPath, "cancel"}, Cancel: cancel, Stdout: &stdout, Stderr: stderr,
	})
	if err != nil {
		return status, fmt.Errorf("%s: %w", strings.TrimSpace(stderr.String()), err)
	}
	if err = json.Unmarshal(lastLine([]byte(stdout.String())), &status); err != nil {
		return status, fmt.Errorf("parse agent status: %w", err)
	}
	return status, nil
}

// Connect runs the agent's connect as root in the sandbox's running jail; the jail's death ends it with the job.
func (l *MockLauncher) Connect(ctx context.Context, id, kind string) (io.ReadWriteCloser, error) {
	cmd, err := l.cfg.Helper.Enter(context.WithoutCancel(ctx), l.sandbox(id), sandboxagent.AgentPath, "connect", "--kind", kind)
	if err != nil {
		return nil, err
	}
	return startConn(cmd)
}

// Stop empties the sandbox's /run and /tmp, as a VM's stop and start do; no process outlives Exec's jail (pid namespace).
// An unknown sandbox is an error.
func (l *MockLauncher) Stop(ctx context.Context, id string) error {
	dir := l.sandbox(id)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("stop sandbox %s: %w", id, err)
	}
	const empty = "rm -rf /run/* /run/.[!.]* /run/..?* /tmp/* /tmp/.[!.]* /tmp/..?*"
	return l.jail(context.WithoutCancel(ctx), dir, io.Discard, "", nil, "sh", "-c", empty)
}

// Rebind restarts the sandbox as Stop does: credentials arrive with each job, and egress is not enforced.
func (l *MockLauncher) Rebind(ctx context.Context, spec SandboxSpec) error {
	return l.Stop(ctx, spec.ID)
}

// Remove deletes the sandbox's dir.
func (l *MockLauncher) Remove(ctx context.Context, id string) error {
	return l.cfg.Helper.Remove(context.WithoutCancel(ctx), l.sandbox(id))
}

// copyHostLogs copies every log the agent wrote in src (missing ones empty) into dst.
func copyHostLogs(src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("find logs: %w", err)
	}
	var err error
	for _, phase := range sandboxagent.Phases {
		for _, stream := range []string{sandboxagent.StreamStdout, sandboxagent.StreamStderr} {
			name := sandboxagent.LogName(phase, stream)
			b, rerr := sandboxagent.ReadLog(src, name, math.MaxInt64)
			if rerr == nil {
				rerr = os.WriteFile(filepath.Join(dst, name), b, 0o600)
			}
			err = errors.Join(err, rerr)
		}
	}
	return err
}

// ReadLog reads the tail of a running sandbox's log from its dir on the host.
func (l *MockLauncher) ReadLog(_ context.Context, id, name string, tail int64) ([]byte, error) {
	dir := filepath.Join(l.sandbox(id), sandboxagent.DefaultLogDir)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("find logs: %w", err)
	}
	return sandboxagent.ReadLog(dir, name, tail)
}

// Cleanup removes every sandbox and unfinished build an earlier run left; packs stay.
func (l *MockLauncher) Cleanup(ctx context.Context) error {
	left, err := filepath.Glob(filepath.Join(l.cfg.Dir, "sandboxes", "*"))
	if err != nil {
		return fmt.Errorf("list sandboxes: %w", err)
	}
	builds, err := filepath.Glob(l.pack("*.tmp"))
	if err != nil {
		return fmt.Errorf("list builds: %w", err)
	}
	for _, dir := range append(left, builds...) {
		err = errors.Join(err, l.cfg.Helper.Remove(ctx, dir))
	}
	return err
}
