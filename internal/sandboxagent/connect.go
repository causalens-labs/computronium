package sandboxagent

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// Connect kinds: the caller picks one and the agent maps it to a fixed action, never to caller argv.
const (
	// KindTerminal is an interactive shell as the command's user, with the command's env and cwd, under a PTY.
	KindTerminal = "terminal"
	// KindVNC relays raw RFB to the VNC server at VNCAddr.
	KindVNC = "vnc"
)

// ConnectKinds lists the kinds Connect serves.
var ConnectKinds = []string{KindTerminal, KindVNC}

// VNCAddr is where the display capability's vnc service (x11vnc on DISPLAY :99) listens for KindVNC sessions.
const VNCAddr = "127.0.0.1:5900"

// vncAddr is VNCAddr, replaced by tests.
var vncAddr = VNCAddr

// HeartbeatTimeout ends a session that received no frame for this long, unless its input waits on a program that does
// not read it: a guest process never learns that the host's exec died.
const HeartbeatTimeout = 15 * time.Second

// heartbeatTimeout is HeartbeatTimeout, shortened by tests.
var heartbeatTimeout = HeartbeatTimeout

// inputQueue bounds the data frames waiting for the PTY, so queued input stays under inputQueue*MaxFramePayload.
const inputQueue = 8

// HeartbeatInterval is how often the host sends FrameHeartbeat.
const HeartbeatInterval = 5 * time.Second

// ErrNoCommandPhase is a connect while no command phase runs.
var ErrNoCommandPhase = errors.New("no command phase is running")

// ExitNoCommandPhase is sandbox-agent connect's exit code for ErrNoCommandPhase, which launchers map back to it.
const ExitNoCommandPhase = 3

// ErrNoDisplay is a vnc connect while nothing listens at VNCAddr, after a wait while its service is installed, or at once when ServicesDir is unknown.
var ErrNoDisplay = errors.New("no display is running")

// ExitNoDisplay is sandbox-agent connect's exit code for ErrNoDisplay, which launchers map back to it.
const ExitNoDisplay = 4

// ErrNoDisplayCapability is a vnc connect while nothing listens at VNCAddr and no vnc service is installed: the image
// lacks the display capability.
var ErrNoDisplayCapability = errors.New("the sandbox has no display capability")

// ExitNoDisplayCapability is sandbox-agent connect's exit code for ErrNoDisplayCapability, which launchers map back to it.
const ExitNoDisplayCapability = 5

// commandPollInterval is how often a session checks that the command phase still runs.
const commandPollInterval = time.Second

// Connect runs a session of kind in the running command phase, framed over in and out, until in ends, no frame arrives
// for HeartbeatTimeout, the session exits, the command phase ends or ctx ends; then it kills everything the session
// started and sends FrameCommandEnded when the command phase ended, else FrameExit. It fails without a frame when no
// command phase runs, or for KindVNC when nothing listens at VNCAddr: with ErrNoDisplayCapability when cfg.ServicesDir
// has no vnc service, else with ErrNoDisplay (after waiting up to VNCStartWait while the service is installed).
func Connect(ctx context.Context, cfg Config, kind string, in io.Reader, out io.Writer) error {
	switch kind {
	case KindTerminal:
		return terminal(ctx, cfg, in, out)
	case KindVNC:
		return vnc(ctx, cfg, in, out)
	}
	return fmt.Errorf("unknown connect kind %q", kind)
}

// commandPID is the running command phase's pid, from the file run keeps while it runs.
func commandPID(path string) (int, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the host chooses the pid path.
	if errors.Is(err, os.ErrNotExist) {
		return 0, ErrNoCommandPhase
	}
	if err != nil {
		return 0, fmt.Errorf("read command pid file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, ErrNoCommandPhase
	}
	if _, err = os.Stat("/proc/" + strconv.Itoa(pid)); err != nil {
		return 0, ErrNoCommandPhase
	}
	return pid, nil
}

// commandEnv is the command process's environment and cwd.
func commandEnv(pid int) ([]string, string, error) {
	proc := "/proc/" + strconv.Itoa(pid)
	data, err := os.ReadFile(proc + "/environ") // #nosec G304 -- a proc file.
	if err != nil {
		return nil, "", fmt.Errorf("read command env: %w", err)
	}
	var env []string
	for kv := range bytes.SplitSeq(data, []byte{0}) {
		if len(kv) > 0 && !bytes.HasPrefix(kv, []byte("TERM=")) {
			env = append(env, string(kv))
		}
	}
	cwd, err := os.Readlink(proc + "/cwd")
	if err != nil {
		return nil, "", fmt.Errorf("read command cwd: %w", err)
	}
	return append(env, "TERM=xterm-256color"), cwd, nil
}

// commandUser is the command process's effective uid and gid and its supplementary groups.
func commandUser(pid int) (*syscall.Credential, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status") // #nosec G304 -- a proc file.
	if err != nil {
		return nil, fmt.Errorf("read command status: %w", err)
	}
	cred := &syscall.Credential{Uid: 0, Gid: 0, Groups: []uint32{}, NoSetGroups: false}
	found := 0
	for line := range strings.Lines(string(data)) {
		key, value, _ := strings.Cut(line, ":")
		if key != "Uid" && key != "Gid" && key != "Groups" {
			continue
		}
		ids := make([]uint32, 0, 4)
		for field := range strings.FieldsSeq(value) {
			id, parseErr := strconv.ParseUint(field, 10, 32)
			if parseErr != nil {
				return nil, fmt.Errorf("parse command %s: %w", key, parseErr)
			}
			ids = append(ids, uint32(id))
		}
		// Uid and Gid list the real, effective, saved and filesystem ids.
		switch {
		case key == "Uid" && len(ids) > 1:
			cred.Uid, found = ids[1], found+1
		case key == "Gid" && len(ids) > 1:
			cred.Gid, found = ids[1], found+1
		case key == "Groups":
			cred.Groups = ids
		}
	}
	if found != 2 {
		return nil, errors.New("command status lacks Uid or Gid")
	}
	return cred, nil
}

// loginShell is uid's shell from /etc/passwd, /bin/sh when it has none that runs.
func loginShell(uid uint32) string {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return "/bin/sh"
	}
	defer f.Close() //nolint:errcheck // read only
	for sc := bufio.NewScanner(f); sc.Scan(); {
		fields := strings.Split(sc.Text(), ":")
		if len(fields) != 7 || fields[2] != strconv.FormatUint(uint64(uid), 10) {
			continue
		}
		shell := fields[6]
		if info, statErr := os.Stat(shell); statErr != nil || info.Mode()&0o111 == 0 || strings.HasSuffix(shell, "nologin") || filepath.Base(shell) == "false" {
			return "/bin/sh"
		}
		return shell
	}
	return "/bin/sh"
}

// startShell starts cred's shell as cred on a new PTY, in a session cgroup under cfg.CgroupDir when it can make one.
func startShell(cfg Config, cred *syscall.Credential, env []string, cwd string) (*exec.Cmd, *os.File, *cgroup, error) {
	shell := loginShell(cred.Uid)
	if cred.Uid == uint32(os.Getuid()) { // #nosec G115 -- uids fit in uint32.
		// The agent's own user (process launcher, tests): nothing to switch.
		cred = nil
	}
	start := func(cg *cgroup) (*exec.Cmd, *os.File, error) {
		ptmx, tty, openErr := pty.Open()
		if openErr != nil {
			return nil, nil, fmt.Errorf("open pty: %w", openErr)
		}
		defer tty.Close() //nolint:errcheck // the shell holds its own copy.
		if openErr = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80, X: 0, Y: 0}); openErr != nil {
			return nil, nil, errors.Join(fmt.Errorf("size pty: %w", openErr), ptmx.Close())
		}
		if cred != nil {
			// The user owns its terminal, as after a login.
			if openErr = tty.Chown(int(cred.Uid), int(cred.Gid)); openErr != nil {
				return nil, nil, errors.Join(fmt.Errorf("chown pty: %w", openErr), ptmx.Close())
			}
		}
		cmd := exec.Command(shell) //nolint:noctx // killed with its session, not by a context.
		cmd.Env, cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, cwd, tty, tty, tty
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Credential: cred} //nolint:exhaustruct_v5 // only session, tty and user matter.
		cg.attach(cmd.SysProcAttr)
		if openErr = cmd.Start(); openErr != nil {
			return nil, nil, errors.Join(openErr, ptmx.Close())
		}
		return cmd, ptmx, nil
	}
	cg := newCgroup(cfg.CgroupDir)
	cmd, ptmx, err := start(cg)
	cg.closeFD()
	if err != nil {
		cg.remove()
		return nil, nil, nil, fmt.Errorf("start %s: %w", shell, err)
	}
	return cmd, ptmx, cg, nil
}

func terminal(ctx context.Context, cfg Config, in io.Reader, out io.Writer) error {
	pid, err := commandPID(cfg.CommandPIDPath)
	if err != nil {
		return err
	}
	env, cwd, err := commandEnv(pid)
	if err != nil {
		return err
	}
	cred, err := commandUser(pid)
	if err != nil {
		return err
	}
	if cred.Uid == 0 && cfg.WorkerUser != "" {
		return errors.New("the command runs as root, which a session never does")
	}
	cmd, ptmx, cg, err := startShell(cfg, cred, env, cwd)
	if err != nil {
		return err
	}
	fw := NewFrameWriter(out)
	exited := make(chan int, 1)
	go func() {
		//nolint:errcheck // the exit code is the outcome.
		_ = cmd.Wait()
		code, ok := exitCode(cmd.ProcessState, true)
		if !ok {
			code = -1
		}
		exited <- code
	}()
	pumped := make(chan struct{})
	go func() {
		defer close(pumped)
		buf := make([]byte, 32<<10)
		for {
			n, readErr := ptmx.Read(buf)
			// A host gone mid-session stops getting output; the heartbeat ends the session.
			if n > 0 && fw.Write(FrameData, buf[:n]) != nil {
				_, _ = io.Copy(io.Discard, ptmx) //nolint:errcheck // drains until the session dies.
				return
			}
			if readErr != nil {
				return
			}
		}
	}()
	beat, inputDone := make(chan struct{}, 1), make(chan error, 1)
	var stalled atomic.Bool
	go func() { inputDone <- terminalInput(in, ptmx, beat, &stalled) }()
	code, shellExited := watch(ctx, cfg, pid, exited, inputDone, beat, &stalled)
	cg.kill()
	// Without a cgroup only the shell's process group dies: setsid, nohup and a job-control shell's jobs can escape.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck // a group already gone is fine.
	if !shellExited {
		code = <-exited
	}
	select {
	case <-pumped:
	case <-time.After(time.Second):
	}
	err = ptmx.Close()
	cg.remove()
	writeEnd(fw, cfg, pid, code)
	if err != nil {
		return fmt.Errorf("close pty: %w", err)
	}
	return nil
}

// writeEnd sends the session's last frame: FrameCommandEnded once the command phase of pid is gone, whose end killed
// the session, else FrameExit with code.
func writeEnd(fw *FrameWriter, cfg Config, pid, code int) {
	if !sameCommand(cfg.CommandPIDPath, pid) {
		_ = fw.Write(FrameCommandEnded, nil) //nolint:errcheck // a host that is gone gets no last frame.
		return
	}
	_ = fw.Write(FrameExit, ExitPayload(code)) //nolint:errcheck // a host that is gone gets no last frame.
}

// watch waits until the session exits, returning its code and true, or its input ends, no frame beats for
// heartbeatTimeout while input is not stalled, the command phase of pid ends or ctx ends.
func watch(ctx context.Context, cfg Config, pid int, exited <-chan int, inputDone <-chan error, beat <-chan struct{}, stalled *atomic.Bool) (int, bool) {
	watchdog := time.NewTimer(heartbeatTimeout)
	defer watchdog.Stop()
	poll := time.NewTicker(commandPollInterval)
	defer poll.Stop()
	for {
		select {
		case code := <-exited:
			return code, true
		case <-inputDone:
			return 0, false
		case <-beat:
			watchdog.Reset(heartbeatTimeout)
		case <-watchdog.C:
			// Input held by a full queue means a program not reading it, not a host gone quiet.
			if !stalled.Load() {
				return 0, false
			}
			watchdog.Reset(heartbeatTimeout)
		case <-poll.C:
			if !sameCommand(cfg.CommandPIDPath, pid) {
				return 0, false
			}
		case <-ctx.Done():
			return 0, false
		}
	}
}

// terminalInput feeds data frames to the PTY and applies resizes, signalling beat on every frame, until in ends; stalled
// is set while a full queue holds it.
func terminalInput(in io.Reader, ptmx *os.File, beat chan<- struct{}, stalled *atomic.Bool) error {
	// A writer goroutine owns PTY writes, so a program not reading stdin blocks only it until the bounded queue fills.
	queue, failed := make(chan []byte, inputQueue), make(chan error, 1)
	defer close(queue)
	go func() {
		var err error
		for p := range queue {
			if err == nil {
				if _, err = ptmx.Write(p); err != nil {
					failed <- fmt.Errorf("write to pty: %w", err)
				}
			}
		}
	}()
	for {
		typ, payload, err := ReadFrame(in)
		if err != nil {
			return err
		}
		select {
		case beat <- struct{}{}:
		default:
		}
		switch typ {
		case FrameData:
			select {
			case err = <-failed:
				return err
			case queue <- payload:
			default:
				stalled.Store(true)
				queue <- payload
				stalled.Store(false)
			}
		case FrameResize:
			rows, cols, parseErr := ParseResize(payload)
			if parseErr != nil {
				return parseErr
			}
			if err = pty.Setsize(ptmx, &pty.Winsize{Rows: rows, Cols: cols, X: 0, Y: 0}); err != nil {
				return fmt.Errorf("resize pty: %w", err)
			}
		case FrameHeartbeat:
		default:
			return fmt.Errorf("unexpected frame type %d", typ)
		}
	}
}

// sameCommand reports whether the command phase of pid still runs.
func sameCommand(path string, pid int) bool {
	now, err := commandPID(path)
	return err == nil && now == pid
}

// reapInterval is how often run reaps the cgroups of connect agents that died before cleaning up.
const reapInterval = 2 * time.Second

// reapSessions reaps orphaned session cgroups until stop closes.
func reapSessions(parent string, stop <-chan struct{}) {
	tick := time.NewTicker(reapInterval)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			reapOrphanCgroups(parent)
		}
	}
}

// endCommandPhase removes the command pid file and kills every connect session's cgroup; sessions without one see the
// file go and end themselves.
func endCommandPhase(cfg Config) error {
	err := os.Remove(cfg.CommandPIDPath)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	killCgroups(cfg.CgroupDir)
	if err != nil {
		return fmt.Errorf("remove command pid file: %w", err)
	}
	return nil
}
