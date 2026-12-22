package sandboxapi

import "syscall"

// ownGroup is nil: smolvm does not run on Windows, where only the process launcher works.
func ownGroup() *syscall.SysProcAttr { return nil }
