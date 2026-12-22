package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/causalens-labs/computronium/internal/proctree"
)

// checkNotAdmin refuses an elevated process: PostgreSQL will not start with administrator rights.
func checkNotAdmin() error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("refusing to run as administrator: PostgreSQL runs as a normal user, " +
			"so run it from a terminal not started with \"Run as administrator\"")
	}
	return nil
}

// productionNote ends personalUse: the package's compose.yaml is for Linux hosts, so Windows has none.
const productionNote = ""

// passedEnv reports whether children get k from this process's environment; Windows programs need its system
// variables, whose names are case-insensitive.
func passedEnv(k string) bool {
	return slices.ContainsFunc([]string{
		"PATH", "PATHEXT", "SYSTEMROOT", "WINDIR", "COMSPEC", "TEMP", "TMP", "USERPROFILE", "USERNAME", "USERDOMAIN",
		"HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "PROGRAMFILES", "PROGRAMFILES(X86)",
		"COMMONPROGRAMFILES", "SYSTEMDRIVE", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE", "OS", "TZ",
	}, func(p string) bool { return strings.EqualFold(p, k) })
}

// childAttr puts a child in its own process group, so a console Ctrl-C reaches only computronium, which stops it.
func childAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP} //nolint:exhaustruct_v5 // only the group matters.
}

// checkHypervisor is a no-op: smolvm reports a missing Windows Hypervisor Platform itself.
func checkHypervisor() error { return nil }

// killChildrenOnExit puts computronium in a kill-on-close job, which every child it starts then joins: Windows kills
// them when computronium exits, as Pdeathsig does on Linux. Without a job, children outlive a crash until killStale.
func killChildrenOnExit() {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	//nolint:exhaustruct_v5 // only the kill-on-close limit matters.
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE},
	}
	//nolint:gosec // the documented way to pass the limit struct.
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job) //nolint:errcheck // no job, as above.
		return
	}
	// The handle stays open until computronium exits, which closes the job.
	if err = windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		_ = windows.CloseHandle(job) //nolint:errcheck // no job, as above.
	}
}

// pathKey is p as paths compare: Windows paths ignore case.
func pathKey(p string) string { return strings.ToLower(p) }

// interruptGroup sends Ctrl-Break to the process group pid leads, which Go services and PostgreSQL take as SIGINT.
// Only to a live process: Windows sends it to the whole console, computronium included, for a pid that leads no group.
func interruptGroup(pid int) {
	if processAlive(pid) {
		_ = windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid)) //nolint:errcheck,gosec // the group may be gone already.
	}
}

// killGroup kills pid's process tree.
func killGroup(pid int) { proctree.Kill(pid) }

// stopStale kills an earlier run's child at once: it is on another console, which Ctrl-Break cannot reach.
func stopStale(pid int, gone <-chan struct{}, _ time.Duration) {
	killGroup(pid)
	<-gone
}

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)) //nolint:gosec // a pid.
	if err != nil {
		// Another user's process exists but cannot be opened.
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h) //nolint:errcheck // a query handle.
	event, err := windows.WaitForSingleObject(h, 0)
	return err == nil && event == uint32(windows.WAIT_TIMEOUT)
}

// processCommand is pid's executable path, which names the child and its package.
func processCommand(_ context.Context, pid int) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)) //nolint:gosec // a pid.
	if err != nil {
		return "", fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h) //nolint:errcheck // a query handle.
	n := uint32(windows.MAX_LONG_PATH)
	buf := make([]uint16, n)
	if err = windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", fmt.Errorf("process %d image: %w", pid, err)
	}
	return windows.UTF16ToString(buf[:n]), nil
}
