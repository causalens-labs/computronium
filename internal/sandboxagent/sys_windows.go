package sandboxagent

import (
	"errors"
	"fmt"
	"os/user"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/causalens-labs/computronium/internal/proctree"
)

// credential is the user a process runs as; Windows runs everything as the agent's own user, so it is never set.
type credential struct {
	Uid, Gid    uint32 //nolint:revive // syscall.Credential's names, which the shared code uses.
	Groups      []uint32
	NoSetGroups bool
}

// userCredential is nil for the agent's own user: only the process launcher runs here, and it cannot switch users.
func userCredential(u *user.User) (*credential, error) {
	self, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("look up the current user: %w", err)
	}
	if u.Uid != self.Uid {
		return nil, errors.New("running as " + u.Username + " is not supported on Windows")
	}
	return nil, nil //nolint:nilnil // nil is the agent's own user.
}

// groupAttr starts a process in its own process group, which Ctrl-Break reaches.
func groupAttr(*credential) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP} //nolint:exhaustruct_v5 // only the group matters.
}

// userAttr is nil: the caller's own user and process group.
func userAttr(*credential) *syscall.SysProcAttr { return nil }

// sessionAttr is groupAttr: Windows has no sessions or controlling terminals.
func sessionAttr(cred *credential) *syscall.SysProcAttr { return groupAttr(cred) }

// signalGroup sends Ctrl-Break, which Go takes as SIGINT, for SIGINT and SIGTERM, and kills the tree for anything else.
func signalGroup(pgid int, sig syscall.Signal) {
	// Only to a live process: Windows sends it to the whole console, the agent included, for a pid that leads no group.
	if (sig == syscall.SIGINT || sig == syscall.SIGTERM) && alive(pgid) {
		_ = windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pgid)) //nolint:errcheck,gosec // gone already is fine.
		return
	}
	proctree.Kill(pgid)
}

// signalProcess is signalGroup: each service leads its own group.
func signalProcess(pid int, sig syscall.Signal) { signalGroup(pid, sig) }

func alive(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)) //nolint:gosec // a pid.
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h) //nolint:errcheck // a query handle.
	event, err := windows.WaitForSingleObject(h, 0)
	return err == nil && event == uint32(windows.WAIT_TIMEOUT)
}
