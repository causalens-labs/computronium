// Package sandboxjail is the mock launcher's privileged helper: it extracts OCI images into root dirs and runs commands
// pivoted into them in fresh user, mount and pid namespaces, and Enter runs a command in a running jail, as smolvm's exec
// does in a VM. It stands in for a VM in tests; it is no security boundary.
// The helper is the calling binary itself, re-executed as root in a hidden mode: directly when root, else as root of a
// user namespace mapping this user and its /etc/subuid range (newuidmap, the rootless_jails capability), else sudo -n.
package sandboxjail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Hidden modes of the helper binary; Main handles them.
const (
	modeFetch = "_sandboxjail-fetch"
	modeJail  = "_sandboxjail-jail"
	modeWait  = "_sandboxjail-wait"
	modeInit  = "_sandboxjail-init"
	modeEnter = "_sandboxjail-enter"
	// modeRoot runs the rest of its arguments as root of a fresh user namespace over this user's subordinate ids.
	modeRoot   = "_sandboxjail-root"
	modeMapped = "_sandboxjail-mapped"
)

// exitSetup is the helper's exit code when the jail itself failed, as opposed to its command.
const exitSetup = 125

// spec is one jail run, passed as a JSON argument through every re-exec; it holds no secrets.
type spec struct {
	Root string `json:"root"`
	// Input is where jail-init writes the input, root-only, after pivoting into the root.
	Input    string   `json:"input,omitempty"`
	OnCancel []string `json:"on_cancel,omitempty"`
	Argv     []string `json:"argv"`
}

// fail reports a helper failure on stderr, the only channel the launcher reads, and returns exitSetup.
func fail(mode string, err error) int {
	fmt.Fprintf(os.Stderr, "%s: %v\n", strings.TrimPrefix(mode, "_sandboxjail-"), err) //nolint:errcheck // stderr is the only report
	return exitSetup
}

// Main runs the helper mode args name and reports whether they named one; binaries (and test mains) that serve as the
// helper call it first.
func Main(args []string) (int, bool) {
	if len(args) >= 2 && args[0] == modeRoot {
		return asRoot(args[1:]), true
	}
	if len(args) >= 2 && args[0] == modeMapped {
		return mapped(args[1:]), true
	}
	if len(args) != 2 && (len(args) != 4 || args[0] != modeFetch) {
		return 0, false
	}
	switch args[0] {
	case modeFetch:
		if err := Fetch(context.Background(), args[1], args[2], args[3]); err != nil {
			return fail(modeFetch, err), true
		}
		return 0, true
	case modeJail:
		return jail(args[1]), true
	case modeWait:
		return jailWait(args[1]), true
	case modeInit:
		return jailInit(args[1]), true
	case modeEnter:
		return enter(args[1]), true
	}
	return 0, false
}

// Helper runs the helper binary and the file tools it needs as root.
type Helper struct {
	bin    string
	prefix []string
	// enterPrefix runs Enter: rootless, this user owns the jail's namespaces already, and a fresh one could not join them.
	enterPrefix []string
	// Rootless is whether root is a user namespace's over this user's subordinate ids rather than the host's.
	Rootless bool
	// ImageCache, when set, is the dir Fetch keeps base image layers and manifests in (see sandboxjail.Fetch).
	ImageCache string
}

// NewHelper checks that bin can run as root (being root, rootless through newuidmap, or through sudo -n) and that
// util-linux unshare is there.
func NewHelper(ctx context.Context, bin string) (*Helper, error) {
	h := &Helper{bin: bin, prefix: nil, enterPrefix: nil, Rootless: false, ImageCache: ""}
	if os.Geteuid() != 0 {
		rootlessErr := CanRootless()
		if rootlessErr == nil {
			h.prefix, h.Rootless = []string{bin, modeRoot}, true
		} else {
			h.prefix, h.enterPrefix = []string{"sudo", "-n"}, []string{"sudo", "-n"}
			if out, err := exec.CommandContext(ctx, "sudo", "-n", "true").CombinedOutput(); err != nil {
				return nil, fmt.Errorf("the mock launcher needs root, the rootless_jails capability (%w) or passwordless sudo: %s: %w",
					rootlessErr, bytes.TrimSpace(out), err)
			}
		}
	}
	if _, err := exec.LookPath("unshare"); err != nil {
		return nil, fmt.Errorf("the mock launcher needs util-linux unshare: %w", err)
	}
	return h, nil
}

// command runs argv as root.
func (h *Helper) command(ctx context.Context, argv ...string) *exec.Cmd {
	return h.commandWith(ctx, h.prefix, argv...)
}

func (h *Helper) commandWith(ctx context.Context, prefix []string, argv ...string) *exec.Cmd {
	argv = append(append([]string(nil), prefix...), argv...)
	return exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- the helper and file tools, with the launcher's paths.
}

// run runs argv as root, its output to log (nil discards it), and returns stdout; errors name it what.
func (h *Helper) run(ctx context.Context, log io.Writer, what string, argv ...string) ([]byte, error) {
	cmd := h.command(ctx, argv...)
	// sudo and modeRoot relay SIGTERM but not SIGKILL; WaitDelay bounds Wait if the tool ignores it.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if log != nil {
		cmd.Stdout, cmd.Stderr = io.MultiWriter(&stdout, log), io.MultiWriter(&stderr, log)
	}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s: %s: %w", what, bytes.TrimSpace(stderr.Bytes()), err)
	}
	return stdout.Bytes(), nil
}

// Fetch extracts the linux/amd64 image ref into dir, through h.ImageCache when set.
func (h *Helper) Fetch(ctx context.Context, ref, dir string, log io.Writer) error {
	_, err := h.run(ctx, log, "fetch "+ref, h.bin, modeFetch, ref, dir, h.ImageCache)
	return err
}

// Copy copies src to dst as root, keeping owners and modes.
func (h *Helper) Copy(ctx context.Context, src, dst string) error {
	_, err := h.run(ctx, nil, "copy "+src, "cp", "-a", "--", src, dst)
	return err
}

// Remove deletes path and everything under it as root; a missing path is a no-op.
func (h *Helper) Remove(ctx context.Context, path string) error {
	_, err := h.run(ctx, nil, "remove "+path, "rm", "-rf", "--one-file-system", "--", path)
	return err
}

// Size is the bytes under dir.
func (h *Helper) Size(ctx context.Context, dir string) (int64, error) {
	out, err := h.run(ctx, nil, "size "+dir, "du", "-sb", "--", dir)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(strings.Fields(string(out) + " ")[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse du: %w", err)
	}
	return n, nil
}

// Run is one command in a jail.
type Run struct {
	Root string
	Argv []string
	// Input, when InputPath is set, becomes a root-only file there before Argv starts; it never is an argument.
	Input     []byte
	InputPath string
	// OnCancel runs in the jail once Cancel closes; without it Argv gets SIGTERM.
	OnCancel       []string
	Cancel         <-chan struct{}
	Stdout, Stderr io.Writer
}

// Jail runs r.Argv as root pivoted into r.Root; ctx ending kills everything in the jail. The error is an
// *exec.ExitError when the command, or the jail's setup (exit 125), failed.
func (h *Helper) Jail(ctx context.Context, r Run) error {
	arg, err := json.Marshal(spec{Root: r.Root, Input: r.InputPath, OnCancel: r.OnCancel, Argv: r.Argv})
	if err != nil {
		return fmt.Errorf("encode jail spec: %w", err)
	}
	// Not CommandContext: closing stdin is the kill, and passes through sudo where a signal may not.
	cmd := h.command(context.WithoutCancel(ctx), h.bin, modeJail, string(arg))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("jail stdin: %w", err)
	}
	cmd.Stdout, cmd.Stderr = r.Stdout, r.Stderr
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("start jail: %w", err)
	}
	done := make(chan struct{})
	go func() {
		defer stdin.Close() //nolint:errcheck // EOF kills the jail
		if _, werr := stdin.Write([]byte(base64.StdEncoding.EncodeToString(r.Input) + "\n")); werr != nil {
			return
		}
		select {
		case <-r.Cancel:
			if _, werr := stdin.Write([]byte{1}); werr != nil {
				return
			}
		case <-ctx.Done():
			return
		case <-done:
			return
		}
		select {
		case <-ctx.Done():
		case <-done:
		}
	}()
	err = cmd.Wait()
	close(done)
	if err != nil {
		return fmt.Errorf("jail %s: %w", r.Argv[0], errors.Join(err, ctx.Err()))
	}
	return nil
}

// Enter returns, unstarted, a command running argv as root in the namespaces and root of the jail running on root, as
// smolvm's exec would in a VM; it fails once started when no jail runs there. Its stdio passes through as is.
func (h *Helper) Enter(ctx context.Context, root string, argv ...string) (*exec.Cmd, error) {
	arg, err := json.Marshal(spec{Root: root, Input: "", OnCancel: nil, Argv: argv})
	if err != nil {
		return nil, fmt.Errorf("encode enter spec: %w", err)
	}
	return h.commandWith(ctx, h.enterPrefix, h.bin, modeEnter, string(arg)), nil
}
