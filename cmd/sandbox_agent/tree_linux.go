package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// adoptOrphans makes this process the reaper of its descendants' orphans, so what CMD started stays in its tree for
// signalTree even after the process that started it exits.
func adoptOrphans() {
	_ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) //nolint:errcheck // without it, only CMD's live subtree is reached.
}

// signalTree sends sig (0: none) to every live descendant of this process, reaps the dead orphans among them (not
// cmd, which exec.Cmd waits on) and reports whether any still runs.
func signalTree(cmd int, sig syscall.Signal) bool {
	self := os.Getpid()
	parents := map[int][]int{} // ppid -> pids
	zombie := map[int]bool{}
	dirs, _ := os.ReadDir("/proc") //nolint:errcheck // no /proc: nothing to reach.
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", d.Name(), "stat")) // #nosec G304 -- a /proc entry.
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...; comm may hold spaces and parentheses.
		fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
		if len(fields) < 2 {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1]) //nolint:errcheck // a bad ppid matches no parent.
		parents[ppid] = append(parents[ppid], pid)
		zombie[pid] = fields[0] == "Z"
	}
	live := false
	for queue := parents[self]; len(queue) > 0; queue = queue[1:] {
		pid := queue[0]
		queue = append(queue, parents[pid]...)
		switch {
		case !zombie[pid]:
			live = true
			_ = syscall.Kill(pid, sig) //nolint:errcheck // gone already is fine.
		case pid != cmd && slices.Contains(parents[self], pid):
			_, _ = syscall.Wait4(pid, nil, syscall.WNOHANG, nil) //nolint:errcheck // an adopted orphan; nothing to report.
		}
	}
	return live
}
