//go:build linux

package sandboxagent

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// waitExited blocks until pid exits without reaping it, so its pid and process group id stay reserved until it is reaped.
func waitExited(pid int) bool {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err == nil
		}
	}
}

// procPID is child's pid as /proc shows it, which is not ours when /proc belongs to an outer pid namespace (the mock
// jail in a container); child itself when not found.
func procPID(child int) int {
	tasks, err := filepath.Glob("/proc/self/task/*/children")
	if err != nil {
		return child
	}
	want := strconv.Itoa(child)
	for _, f := range tasks {
		data, readErr := os.ReadFile(f) // #nosec G304 -- a proc file.
		if readErr != nil {
			continue
		}
		for pid := range strings.FieldsSeq(string(data)) {
			status, statusErr := os.ReadFile("/proc/" + pid + "/status") // #nosec G304 G703 -- a proc file.
			if statusErr != nil {
				continue
			}
			for line := range strings.Lines(string(status)) {
				// NSpid lists the pid in each namespace from /proc's down to the process's own.
				if ns := strings.Fields(line); len(ns) > 1 && ns[0] == "NSpid:" && ns[len(ns)-1] == want {
					if n, convErr := strconv.Atoi(pid); convErr == nil {
						return n
					}
				}
			}
		}
	}
	return child
}
