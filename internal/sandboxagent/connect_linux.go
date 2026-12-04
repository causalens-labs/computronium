//go:build linux

package sandboxagent

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// cgroup is one connect session's cgroup v2 group, which cgroup.kill empties also of processes that left its session.
type cgroup struct {
	dir string
	fd  int
}

// newCgroup makes a session's cgroup under parent, nil when parent is empty or not on cgroup v2 (process and mock
// launchers), where killing the shell's process group alone cleans up.
func newCgroup(parent string) *cgroup {
	if !makeCgroupParent(parent) {
		return nil
	}
	// Named after this agent, so run can reap the group of an agent killed before it cleaned up.
	dir, err := os.MkdirTemp(parent, strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return nil
	}
	return openCgroup(dir)
}

// serviceCgroup makes the service's cgroup under parent, killing what an earlier start left in it; nil as for newCgroup.
func serviceCgroup(parent, name string) *cgroup {
	if !makeCgroupParent(parent) {
		return nil
	}
	dir := filepath.Join(parent, name)
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) { // #nosec G301 -- a cgroup dir.
		return nil
	}
	killCgroup(dir)
	return openCgroup(dir)
}

// makeCgroupParent creates parent and reports whether it is on cgroup v2.
func makeCgroupParent(parent string) bool {
	var fs unix.Statfs_t
	if parent == "" || unix.Statfs(filepath.Dir(parent), &fs) != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return false
	}
	err := os.Mkdir(parent, 0o755) // #nosec G301 -- a cgroup dir.
	return err == nil || errors.Is(err, os.ErrExist)
}

func openCgroup(dir string) *cgroup {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = os.Remove(dir) //nolint:errcheck // an empty cgroup left is harmless.
		return nil
	}
	return &cgroup{dir: dir, fd: fd}
}

// attach makes a process started with attrs begin in the cgroup, so nothing it forks escapes it.
func (c *cgroup) attach(attrs *syscall.SysProcAttr) {
	if c != nil {
		attrs.UseCgroupFD, attrs.CgroupFD = true, c.fd
	}
}

func (c *cgroup) closeFD() {
	if c != nil && c.fd >= 0 {
		_ = unix.Close(c.fd) //nolint:errcheck // a read-only dir fd.
		c.fd = -1
	}
}

func (c *cgroup) kill() {
	if c != nil {
		killCgroup(c.dir)
	}
}

// remove deletes the cgroup once its killed processes are gone.
func (c *cgroup) remove() {
	if c == nil {
		return
	}
	c.closeFD()
	for range 40 {
		if err := os.Remove(c.dir); err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func killCgroup(dir string) {
	_ = os.WriteFile(filepath.Join(dir, "cgroup.kill"), []byte("1"), 0) //nolint:errcheck // a group already gone is fine.
}

// killCgroups kills every session's cgroup under parent.
func killCgroups(parent string) {
	if parent == "" {
		return
	}
	dirs, err := filepath.Glob(filepath.Join(parent, "*", "cgroup.kill"))
	if err != nil {
		return
	}
	for _, f := range dirs {
		killCgroup(filepath.Dir(f))
	}
}

// reapOrphanCgroups kills and removes the sessions' cgroups under parent whose connect agent is gone, e.g. killed with
// the host's exec.
func reapOrphanCgroups(parent string) {
	if parent == "" {
		return
	}
	dirs, err := filepath.Glob(filepath.Join(parent, "*-*"))
	if err != nil {
		return
	}
	for _, dir := range dirs {
		owner, _, _ := strings.Cut(filepath.Base(dir), "-")
		if _, statErr := os.Stat("/proc/" + owner); statErr == nil {
			continue
		}
		killCgroup(dir)
		(&cgroup{dir: dir, fd: -1}).remove()
	}
}
