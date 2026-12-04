//go:build !linux

package sandboxagent

import "syscall"

// cgroup is a session's cgroup; there are none outside linux, so a nil one does nothing.
type cgroup struct{}

func newCgroup(string) *cgroup              { return nil }
func serviceCgroup(string, string) *cgroup  { return nil }
func (*cgroup) attach(*syscall.SysProcAttr) {}
func (*cgroup) closeFD()                    {}
func (*cgroup) kill()                       {}
func (*cgroup) remove()                     {}
func killCgroups(string)                    {}
func reapOrphanCgroups(string)              {}
