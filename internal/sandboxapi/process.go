package sandboxapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/causalens-labs/computronium/internal/sandboxagent"
)

// errNoLiveLog means a launcher has no live read; the service reads the host copy instead.
var errNoLiveLog = errors.New("launcher reads logs from the host copy")

// ProcessLauncher runs the agent in-process on the host with no VM and no isolation, for tests and local dev only.
// Builds run their command on the host; every phase runs as the service's own user; packs and resources do not exist.
type ProcessLauncher struct{}

// LayersRootEnv names, in the build command's env, the host dir the process launcher extracts layers over in place of /.
const LayersRootEnv = "SANDBOX_LAYERS_ROOT"

// Build extracts the layers into a temp root with the agent's code, then runs the build command on the host in a temp
// dir, with that root in LayersRootEnv. Without packs, FromPrevious changes nothing.
func (ProcessLauncher) Build(ctx context.Context, spec ImageSpec, log io.Writer) (size int64, err error) {
	// Not a boundary: egress hosts are not enforced.
	dir, err := os.MkdirTemp("", "sandbox-build-")
	if err != nil {
		return 0, fmt.Errorf("create build dir: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("remove build dir: %w", rmErr))
		}
	}()
	root := filepath.Join(dir, "root")
	if err = os.Mkdir(root, 0o700); err != nil {
		return 0, fmt.Errorf("create layers root: %w", err)
	}
	if err = sandboxagent.Unpack(ctx, spec.Layers, root); err != nil {
		return 0, fmt.Errorf("unpack layers: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, spec.BuildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, spec.BuildArgv[0], spec.BuildArgv[1:]...) // #nosec G204 -- the admin's build command, on a test host.
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	cmd.Env = append(os.Environ(), "HOME="+dir, LayersRootEnv+"="+root)
	for _, k := range slices.Sorted(maps.Keys(spec.BuildEnv)) {
		cmd.Env = append(cmd.Env, k+"="+spec.BuildEnv[k])
	}
	if err = cmd.Run(); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrBuildCommand, err)
	}
	return 0, nil
}

// RemoveImage has nothing to remove.
func (ProcessLauncher) RemoveImage(context.Context, string) error { return nil }

// Boot has nothing to boot: jobs run on the host.
func (ProcessLauncher) Boot(context.Context, SandboxSpec) error { return nil }

// Rebind has nothing to rebind: credentials arrive with each job.
func (ProcessLauncher) Rebind(context.Context, SandboxSpec) error { return nil }

// Exec runs the job with the agent's logic in this process, writing logs straight into spec.LogDir.
func (ProcessLauncher) Exec(ctx context.Context, spec SandboxSpec, job sandboxagent.Job, cancel <-chan struct{}) (sandboxagent.Status, error) {
	// Not a boundary: egress hosts are not enforced and credentials arrive as their real values.
	job = withCredentialValues(job, slices.Concat(spec.Credentials, spec.EscalationCredentials))
	// ctx's error, as smolvm's exec would fail, so a deadline or shutdown is not recorded as a cancel.
	return sandboxagent.Run(ctx, processConfig(spec.ID, spec.LogDir), job, cancel), ctx.Err()
}

// processConfig runs phases and sessions as the service's user, with no cgroups, and a command pid file per sandbox.
func processConfig(id, logDir string) sandboxagent.Config {
	pidPath := filepath.Join(os.TempDir(), "sandbox-command-"+id+".pid")
	return sandboxagent.Config{LogDir: logDir, WorkerUser: "", CommandPIDPath: pidPath, CgroupDir: "", ServicesDir: "", AgentPath: ""}
}

// Connect runs the agent's connect logic in this process over pipes.
func (ProcessLauncher) Connect(ctx context.Context, id, kind string) (io.ReadWriteCloser, error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_ = outW.CloseWithError(sandboxagent.Connect(context.WithoutCancel(ctx), processConfig(id, ""), kind, inR, outW)) //nolint:errcheck // never fails.
	}()
	return pipeConn{PipeReader: outR, in: inW}, nil
}

// pipeConn is an in-process session's stdio; Close ends its input and drops its output.
type pipeConn struct {
	*io.PipeReader
	in *io.PipeWriter
}

func (c pipeConn) Write(p []byte) (int, error) { return c.in.Write(p) } //nolint:wrapcheck // a pipe's io errors as is.

func (c pipeConn) Close() error { return errors.Join(c.in.Close(), c.PipeReader.Close()) }

// Stop has nothing to stop.
func (ProcessLauncher) Stop(context.Context, string) error { return nil }

// Remove has nothing to remove.
func (ProcessLauncher) Remove(context.Context, string) error { return nil }

// ReadLog defers to the host copy, which the agent writes live here.
func (ProcessLauncher) ReadLog(context.Context, string, string, int64) ([]byte, error) {
	return nil, errNoLiveLog
}

// Cleanup has nothing to clean: in-process agents die with the service.
func (ProcessLauncher) Cleanup(context.Context) error { return nil }
