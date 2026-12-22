//go:build !windows

package sandboxagent

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"syscall"
)

// credential is the user a process runs as.
type credential = syscall.Credential

// userCredential is u's credential, nil when u is the agent's own user; switching to another user needs root.
func userCredential(u *user.User) (*credential, error) {
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("uid of %s: %w", u.Username, err)
	}
	if int(uid) == os.Getuid() {
		return nil, nil //nolint:nilnil // nil is the agent's own user.
	}
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("running as %s needs root", u.Username)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("gid of %s: %w", u.Username, err)
	}
	groupIDs, err := u.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("groups of %s: %w", u.Username, err)
	}
	groups := make([]uint32, 0, len(groupIDs))
	for _, id := range groupIDs {
		group, parseErr := strconv.ParseUint(id, 10, 32)
		if parseErr != nil {
			return nil, fmt.Errorf("group %s of %s: %w", id, u.Username, parseErr)
		}
		groups = append(groups, uint32(group))
	}
	return &credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups, NoSetGroups: false}, nil
}

// groupAttr starts a process in its own process group as cred, nil meaning the agent's own user.
func groupAttr(cred *credential) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Credential: cred} //nolint:exhaustruct_v5 // only the group and user matter.
}

// userAttr starts a process as cred in the caller's process group.
func userAttr(cred *credential) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Credential: cred} //nolint:exhaustruct_v5 // only the user matters.
}

// sessionAttr starts a shell in a new session on its stdin's terminal as cred.
func sessionAttr(cred *credential) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Setctty: true, Credential: cred} //nolint:exhaustruct_v5 // only session, tty and user matter.
}

func signalGroup(pgid int, sig syscall.Signal) {
	_ = syscall.Kill(-pgid, sig) //nolint:errcheck // ESRCH when the group is gone is the expected outcome.
}

func signalProcess(pid int, sig syscall.Signal) {
	_ = syscall.Kill(pid, sig) //nolint:errcheck // ESRCH when it just exited is fine.
}
