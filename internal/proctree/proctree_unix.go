//go:build !windows

package proctree

import (
	"os/exec"
	"syscall"
)

// Start starts cmd. Its SysProcAttr's process group is what Kill signals.
func Start(cmd *exec.Cmd) error {
	return cmd.Start() //nolint:wrapcheck // the caller names what it starts.
}

// Kill kills the process group led by pid; a group that is gone already is fine.
func Kill(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGKILL) //nolint:errcheck // the group may be gone already.
}
