package sandboxjail

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// guestPath is the jail's PATH, also for finding argv[0]: the host's may lack /bin, where alpine keeps sh.
const guestPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// devices are bound from the host into the jail's /dev, a fresh tmpfs, so no disk or other device is reachable; fuse
// lets root mount satchelfs buckets.
var devices = []string{"null", "zero", "full", "random", "urandom", "tty", "fuse"}

func parseSpec(arg string) (spec, error) {
	var s spec
	if err := json.Unmarshal([]byte(arg), &s); err != nil {
		return s, fmt.Errorf("parse spec: %w", err)
	}
	if s.Root == "" || len(s.Argv) == 0 {
		return s, errors.New("spec needs root and argv")
	}
	return s, nil
}

// jail runs as root in the host's namespaces, or rootless as root of asRoot's. Stdin carries the input as one base64 line, then a byte per cancel; its
// EOF kills the jail. The child unshares rather than clones, as podman's seccomp refuses clone with namespace flags.
func jail(arg string) int {
	if _, err := parseSpec(arg); err != nil {
		return fail(modeJail, err)
	}
	// Dies with its caller (sudo, asRoot, or sandbox_service), taking the jail with it.
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_PDEATHSIG, uintptr(syscall.SIGKILL), 0); errno != 0 {
		return fail(modeJail, errno)
	}
	in := bufio.NewReader(os.Stdin)
	line, err := in.ReadString('\n')
	if err != nil {
		return fail(modeJail, fmt.Errorf("read input: %w", err))
	}
	input, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
	if err != nil {
		return fail(modeJail, fmt.Errorf("decode input: %w", err))
	}
	mapR, mapW, err := os.Pipe()
	if err != nil {
		return fail(modeJail, err)
	}
	// util-linux unshare --fork ignores TERM, so a cancel travels to jail-init as a byte on fd 4.
	cancelR, cancelW, err := os.Pipe()
	if err != nil {
		return fail(modeJail, err)
	}
	// Via /proc/self/exe: before the map, the child may not traverse dirs only the host's uids can.
	cmd := exec.Command("/proc/self/exe", modeWait, arg) //nolint:noctx,gosec // this binary; stdin's EOF is the cancel
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = bytes.NewReader(input), os.Stdout, os.Stderr, []*os.File{mapR, cancelR}
	cmd.SysProcAttr = &syscall.SysProcAttr{ //nolint:exhaustruct_v5 // only namespaces and the death signal matter.
		// No CLONE_NEWPID: Go cannot start threads after unshare(NEWPID) until it forks; util-linux unshare does that next.
		Unshareflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		Pdeathsig:    syscall.SIGKILL,
	}
	if err = cmd.Start(); err != nil {
		return fail(modeJail, err)
	}
	mapR.Close()    //nolint:errcheck,gosec // the child holds it
	cancelR.Close() //nolint:errcheck,gosec // the child holds it
	// Only a writer privileged in the parent userns may map a range; the child cannot map itself.
	for _, f := range []string{"gid_map", "uid_map"} {
		if err = writeIdentityMap(cmd.Process.Pid, f); err != nil {
			return fail(modeJail, errors.Join(err, cmd.Process.Kill(), cmd.Wait()))
		}
	}
	mapW.Close() //nolint:errcheck,gosec // EOF tells the child the map is written
	go func() {
		for {
			if _, readErr := in.ReadByte(); readErr != nil {
				if killErr := cmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
					fail(modeJail, killErr)
				}
				return
			}
			if _, writeErr := cancelW.Write([]byte{1}); writeErr != nil {
				fail(modeJail, writeErr)
			}
		}
	}()
	return exitCode(cmd.Wait())
}

// writeIdentityMap maps every id of the parent userns to itself in pid's, one line per parent extent, as an extent may
// not span two (a rootless container maps 0 and 1..65536 apart).
func writeIdentityMap(pid int, file string) error {
	parent, err := os.ReadFile("/proc/self/" + file) // #nosec G304 -- a fixed proc file.
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	var b strings.Builder
	for line := range strings.Lines(strings.TrimSpace(string(parent))) {
		f := strings.Fields(line)
		b.WriteString(f[0] + " " + f[0] + " " + f[2] + "\n")
	}
	if err = os.WriteFile(fmt.Sprintf("/proc/%d/%s", pid, file), []byte(b.String()), 0); err != nil {
		return fmt.Errorf("write %s %q: %w", file, b.String(), err)
	}
	return nil
}

// jailWait waits, capless, until the parent maps the new userns, then becomes unshare, which forks jail-init as pid 1
// of a new pid namespace, root with full caps in the userns.
func jailWait(arg string) int {
	if _, err := io.Copy(io.Discard, os.NewFile(3, "map-ready")); err != nil {
		return fail(modeWait, err)
	}
	self, err := os.Executable()
	if err != nil {
		return fail(modeWait, err)
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		return fail(modeWait, err)
	}
	err = syscall.Exec(unshare, []string{"unshare", "--pid", "--fork", "--kill-child", self, modeInit, arg}, os.Environ()) // #nosec G204 -- this binary.
	return fail(modeWait, err)
}

// jailInit, pid 1 of the jail, mounts /dev, /proc and resolv.conf, pivots into the root, writes the input, then runs argv. A byte
// on fd 4 runs OnCancel in the jail, as smolvm's exec of a cancel would.
func jailInit(arg string) int {
	s, err := parseSpec(arg)
	if err != nil {
		return fail(modeInit, err)
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return fail(modeInit, err)
	}
	if err = mounts(s.Root); err != nil {
		return fail(modeInit, err)
	}
	if err = pivot(s.Root); err != nil {
		return fail(modeInit, err)
	}
	if s.Input != "" {
		if err = writeInput(s.Input, input); err != nil {
			return fail(modeInit, err)
		}
	}
	env := []string{"PATH=" + guestPath, "HOME=/root"}
	if err = os.Setenv("PATH", guestPath); err != nil {
		return fail(modeInit, err)
	}
	cmd := exec.Command(s.Argv[0], s.Argv[1:]...) //nolint:noctx,gosec // the launcher's argv; the jail's death ends it
	cmd.Stdout, cmd.Stderr, cmd.Env = os.Stdout, os.Stderr, env
	if err = cmd.Start(); err != nil {
		return fail(modeInit, err)
	}
	go func() {
		cancel := os.NewFile(4, "cancel")
		for b := make([]byte, 1); ; {
			if n, readErr := cancel.Read(b); n == 0 || readErr != nil {
				return
			}
			var cancelErr error
			if len(s.OnCancel) == 0 {
				cancelErr = cmd.Process.Signal(syscall.SIGTERM)
			} else {
				c := exec.Command(s.OnCancel[0], s.OnCancel[1:]...) //nolint:noctx,gosec // the launcher's argv; the jail's death ends it
				c.Env, c.Stdout, c.Stderr = env, os.Stderr, os.Stderr
				cancelErr = c.Run()
			}
			if cancelErr != nil {
				fail(modeInit, fmt.Errorf("cancel: %w", cancelErr))
			}
		}
	}()
	return exitCode(cmd.Wait())
}

// enter, as root in the host's namespaces (rootless: as the user owning the jail's), finds the jail-init whose root is the spec's and becomes nsenter running the
// spec's argv in its user, mount and pid namespaces and its root.
func enter(arg string) int {
	s, err := parseSpec(arg)
	if err != nil {
		return fail(modeEnter, err)
	}
	pid, err := findJail(s.Root)
	if err != nil {
		return fail(modeEnter, err)
	}
	nsenter, err := exec.LookPath("nsenter")
	if err != nil {
		return fail(modeEnter, err)
	}
	argv := append([]string{"nsenter", "--target", strconv.Itoa(pid), "--user", "--mount", "--pid", "--root", "--wd", "--"}, s.Argv...)
	err = syscall.Exec(nsenter, argv, []string{"PATH=" + guestPath}) // #nosec G204 -- util-linux nsenter with the launcher's argv.
	return fail(modeEnter, err)
}

// findJail is the host pid of the jail-init running on root.
func findJail(root string) (int, error) {
	procs, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		return 0, fmt.Errorf("list processes: %w", err)
	}
	for _, p := range procs {
		data, readErr := os.ReadFile(p) // #nosec G304 -- a proc file.
		args := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
		if readErr != nil || len(args) != 3 || args[1] != modeInit {
			continue
		}
		if s, parseErr := parseSpec(args[2]); parseErr == nil && s.Root == root {
			pid, convErr := strconv.Atoi(filepath.Base(filepath.Dir(p)))
			if convErr != nil {
				return 0, fmt.Errorf("parse pid of %s: %w", p, convErr)
			}
			return pid, nil
		}
	}
	return 0, fmt.Errorf("no jail runs on %s", root)
}

// writeInput writes data root-only at path, as smolvm's copy-in of a secret would.
func writeInput(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- a guest system dir.
		return fmt.Errorf("create input dir: %w", err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("replace input: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- the launcher's path.
	if err != nil {
		return fmt.Errorf("create input: %w", err)
	}
	if _, err = f.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write input: %w", err), f.Close())
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close input: %w", err)
	}
	return nil
}

// pivot makes root the jail's / and detaches the host's, so no chroot trick climbs back out to it.
func pivot(root string) error {
	if err := os.Chdir(root); err != nil {
		return fmt.Errorf("enter root: %w", err)
	}
	// The old root lands on top of the new one, and detaching it leaves the new one.
	if err := syscall.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := syscall.Unmount(".", syscall.MNT_DETACH); err != nil {
		return fmt.Errorf("detach the host's root: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("enter /: %w", err)
	}
	return nil
}

func mounts(root string) error {
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make / private: %w", err)
	}
	// pivot_root needs root to be a mount point.
	if err := syscall.Mount(root, root, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return fmt.Errorf("bind the root: %w", err)
	}
	for _, d := range []string{"dev", "proc", "etc"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil { // #nosec G301 -- guest system dirs.
			return fmt.Errorf("create /%s: %w", d, err)
		}
	}
	dev := filepath.Join(root, "dev")
	if err := syscall.Mount("tmpfs", dev, "tmpfs", syscall.MS_NOSUID|syscall.MS_NOEXEC, "mode=755"); err != nil {
		return fmt.Errorf("mount /dev: %w", err)
	}
	for _, d := range devices {
		if _, err := os.Stat("/dev/" + d); err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(dev, d), nil, 0o666); err != nil { // #nosec G306 -- a mount point.
			return fmt.Errorf("create /dev/%s: %w", d, err)
		}
		if err := syscall.Mount("/dev/"+d, filepath.Join(dev, d), "", syscall.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind /dev/%s: %w", d, err)
		}
	}
	// A fresh devpts, else the host's, lets connect sessions open PTYs; only they need it, so the jail works without.
	pts := filepath.Join(dev, "pts")
	if err := os.Mkdir(pts, 0o755); err != nil { // #nosec G301 -- a mount point.
		return fmt.Errorf("create /dev/pts: %w", err)
	}
	if syscall.Mount("devpts", pts, "devpts", syscall.MS_NOSUID|syscall.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=0620") == nil ||
		syscall.Mount("/dev/pts", pts, "", syscall.MS_BIND|syscall.MS_REC, "") == nil {
		if err := os.Symlink("pts/ptmx", filepath.Join(dev, "ptmx")); err != nil {
			return fmt.Errorf("link /dev/ptmx: %w", err)
		}
	}
	for name, target := range map[string]string{"fd": "/proc/self/fd", "stdin": "/proc/self/fd/0", "stdout": "/proc/self/fd/1", "stderr": "/proc/self/fd/2"} {
		if err := os.Symlink(target, filepath.Join(dev, name)); err != nil {
			return fmt.Errorf("link /dev/%s: %w", name, err)
		}
	}
	// A fresh proc shows only the jail; a container with masked /proc paths refuses it, so fall back to the host's.
	proc := filepath.Join(root, "proc")
	if err := syscall.Mount("proc", proc, "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		if err = syscall.Mount("/proc", proc, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
			return fmt.Errorf("bind /proc: %w", err)
		}
	}
	resolv := filepath.Join(root, "etc", "resolv.conf")
	if err := os.Remove(resolv); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("replace resolv.conf: %w", err)
	}
	if data, err := os.ReadFile("/etc/resolv.conf"); err == nil {
		if err = os.WriteFile(resolv, data, 0o644); err != nil { // #nosec G306 G703 -- the launcher's root; read by every guest user.
			return fmt.Errorf("write resolv.conf: %w", err)
		}
	}
	return nil
}

// exitCode is a waited process's exit code, 128+signal when killed as shells report it; a failed wait is exitSetup.
func exitCode(err error) int {
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return exitErr.ExitCode()
	}
	if err != nil {
		return exitSetup
	}
	return 0
}

// asRoot runs argv as root of a fresh user namespace mapping this user to root and its subordinate range from 1 up,
// which only setuid newuidmap and newgidmap may write. SIGTERM passes on; the child dies with it.
func asRoot(argv []string) int {
	uidMap, gidMap, err := rootlessMaps()
	if err != nil {
		return fail(modeRoot, err)
	}
	mapR, mapW, err := os.Pipe()
	if err != nil {
		return fail(modeRoot, err)
	}
	cmd := exec.Command("/proc/self/exe", append([]string{modeMapped}, argv...)...) //nolint:noctx,gosec // this binary; SIGTERM passes on
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = os.Stdin, os.Stdout, os.Stderr, []*os.File{mapR}
	cmd.SysProcAttr = &syscall.SysProcAttr{ //nolint:exhaustruct_v5 // only the namespace and the death signal matter.
		Unshareflags: syscall.CLONE_NEWUSER,
		Pdeathsig:    syscall.SIGKILL,
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	if err = cmd.Start(); err != nil {
		return fail(modeRoot, err)
	}
	mapR.Close() //nolint:errcheck,gosec // the child holds it
	for tool, m := range map[string][]string{"newuidmap": uidMap, "newgidmap": gidMap} {
		out, mapErr := exec.Command(tool, append([]string{strconv.Itoa(cmd.Process.Pid)}, m...)...).CombinedOutput() //nolint:noctx,gosec // shadow's setuid mapper; the child waits on it
		if mapErr != nil {
			return fail(modeRoot, errors.Join(fmt.Errorf("%s: %s: %w", tool, bytes.TrimSpace(out), mapErr), cmd.Process.Kill(), cmd.Wait()))
		}
	}
	mapW.Close() //nolint:errcheck,gosec // EOF tells the child the map is written
	go func() {
		for s := range sigs {
			cmd.Process.Signal(s) //nolint:errcheck,gosec // the child may be gone already
		}
	}()
	return exitCode(cmd.Wait())
}

// mapped waits until asRoot maps its user namespace, then becomes argv, root with full caps there.
func mapped(argv []string) int {
	if _, err := io.Copy(io.Discard, os.NewFile(3, "map-ready")); err != nil {
		return fail(modeMapped, err)
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return fail(modeMapped, err)
	}
	return fail(modeMapped, syscall.Exec(path, argv, os.Environ())) // #nosec G204 -- the helper's own argv.
}
