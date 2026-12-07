package sandboxjail

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
)

// CanRootless is nil when this user can be root of a user namespace over its subordinate ids, which the rootless_jails
// capability sets up: newuidmap and newgidmap, and a range in /etc/subuid and /etc/subgid.
func CanRootless() error {
	for _, tool := range []string{"newuidmap", "newgidmap"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("find %s: %w", tool, err)
		}
	}
	_, _, err := rootlessMaps()
	return err
}

// rootlessMaps are the newuidmap and newgidmap arguments after the pid: this user is root, its first subordinate range
// the ids from 1 up, as rootless podman maps them.
func rootlessMaps() (uidMap, gidMap []string, err error) {
	u, err := user.Current()
	if err != nil {
		return nil, nil, fmt.Errorf("look up this user: %w", err)
	}
	if uidMap, err = subIDMap("/etc/subuid", u.Uid, u.Username); err != nil {
		return nil, nil, err
	}
	if gidMap, err = subIDMap("/etc/subgid", strconv.Itoa(os.Getgid()), u.Username); err != nil {
		return nil, nil, err
	}
	return uidMap, gidMap, nil
}

// subIDMap maps 0 to id and 1.. to the first range file gives id or name.
func subIDMap(file, id, name string) ([]string, error) {
	data, err := os.ReadFile(file) // #nosec G304 -- /etc/subuid or /etc/subgid.
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	for line := range strings.Lines(string(data)) {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) != 3 || (f[0] != name && f[0] != id) {
			continue
		}
		if _, err = strconv.ParseUint(f[1], 10, 32); err != nil {
			return nil, fmt.Errorf("parse %s range %q: %w", file, line, err)
		}
		if _, err = strconv.ParseUint(f[2], 10, 32); err != nil {
			return nil, fmt.Errorf("parse %s range %q: %w", file, line, err)
		}
		return []string{"0", id, "1", "1", f[1], f[2]}, nil
	}
	return nil, errors.New(file + " has no range for " + name)
}
