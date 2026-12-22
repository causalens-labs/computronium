//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// checkNotAdmin refuses root: PostgreSQL and smolvm run as a normal user.
func checkNotAdmin() error {
	if os.Geteuid() == 0 {
		return errors.New("refusing to run as root: PostgreSQL and smolvm run as a normal user, so run it without sudo")
	}
	return nil
}

// productionNote ends personalUse: production runs on Linux hosts.
const productionNote = "\nFor production, see ~/computronium/app/compose.yaml."

// passedEnv reports whether children get k from this process's environment.
func passedEnv(k string) bool {
	return slices.Contains([]string{"PATH", "HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "TZ"}, k)
}

// killChildrenOnExit does nothing: childAttr's Pdeathsig, or killStale on macOS, ends children computronium leaves.
func killChildrenOnExit() {}

// pathKey is p as paths compare: exactly.
func pathKey(p string) string { return p }

// interruptGroup sends SIGINT to the process group pid leads.
func interruptGroup(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGINT) //nolint:errcheck // the group may be gone already.
}

// killGroup sends SIGKILL to the process group pid leads.
func killGroup(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGKILL) //nolint:errcheck // the group may be gone already.
}

// stopStale stops an earlier run's child like one of this run's.
func stopStale(pid int, gone <-chan struct{}, grace time.Duration) { stopGroup(pid, gone, grace) }

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// processCommand is pid's command line.
func processCommand(ctx context.Context, pid int) (string, error) {
	out, err := exec.CommandContext(ctx, "ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output() // #nosec G204 -- a pid.
	if err != nil {
		return "", fmt.Errorf("ps %d: %w", pid, err)
	}
	return string(out), nil
}
