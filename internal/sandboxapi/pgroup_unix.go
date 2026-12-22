//go:build !windows

package sandboxapi

import "syscall"

// ownGroup puts a smolvm CLI process (a running command's machine exec, a connect, a create or start) in a process
// group of its own; smolvm already puts its VMs in theirs. A signal to the service's group (the computronium
// launcher's stop, a container init that signals the group, Ctrl-C in a terminal) then reaches only the service, whose
// drain cancels the runs and waits for their teardown before it deletes their VMs.
func ownGroup() *syscall.SysProcAttr {
	//nolint:exhaustruct_v5 // dozens of process attributes meant to stay zero.
	return &syscall.SysProcAttr{Setpgid: true}
}
