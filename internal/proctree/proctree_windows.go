package proctree

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// jobs maps the pid of a child started by Start, while it runs, to its job object. Its lock is held while a job is
// used or closed, so Kill never uses a closed handle that may name something else by then.
var jobs = struct { //nolint:gochecknoglobals // pids are process-wide.
	sync.Mutex
	m map[int]windows.Handle
}{m: map[int]windows.Handle{}}

// Start starts cmd suspended, puts it in a job object of its own and only then resumes it, so nothing it starts escapes
// the job. Kill ends the job with every process in it; so does the child's exit, as Unix callers kill the group once
// its leader exits, so nothing it left behind outlives it.
func Start(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{} //nolint:exhaustruct_v5 // only the flags below.
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err := cmd.Start(); err != nil {
		return err //nolint:wrapcheck // the caller names what it starts.
	}
	pid := cmd.Process.Pid
	if err := track(pid); err != nil {
		terminate(pid)
		_ = cmd.Wait() //nolint:errcheck // releases its handle and pipes; the job error is the one to report.
		return fmt.Errorf("put process %d in a job: %w", pid, err)
	}
	return nil
}

// track puts the suspended pid in a new job, resumes it and closes the job once pid exits.
func track(pid int) error {
	proc, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false,
		uint32(pid)) //nolint:gosec // a pid.
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return errors.Join(fmt.Errorf("create job: %w", err), windows.CloseHandle(proc))
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{ //nolint:exhaustruct_v5 // only the kill-on-close limit.
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE}, //nolint:exhaustruct_v5 // as above.
	}
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, proc)
	}
	if err == nil {
		err = resume(pid)
	}
	if err != nil {
		return errors.Join(err, windows.CloseHandle(job), windows.CloseHandle(proc))
	}
	jobs.Lock()
	jobs.m[pid] = job
	jobs.Unlock()
	go func() {
		_, _ = windows.WaitForSingleObject(proc, windows.INFINITE) //nolint:errcheck // a failed wait releases it as well.
		jobs.Lock()
		delete(jobs.m, pid)
		_ = windows.CloseHandle(job) //nolint:errcheck // closing kills what the child left in it.
		jobs.Unlock()
		_ = windows.CloseHandle(proc) //nolint:errcheck // a wait handle.
	}()
	return nil
}

// resume resumes the threads of the suspended pid: Go closes the thread handle CreateProcess returns, so they are found
// by a snapshot. A new process has its main thread alone.
func resume(pid int) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot threads: %w", err)
	}
	defer windows.CloseHandle(snap)                                                      //nolint:errcheck // a snapshot.
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))} //nolint:exhaustruct_v5 // filled by Thread32First.
	resumed := 0
	for err = windows.Thread32First(snap, &entry); err == nil; err = windows.Thread32Next(snap, &entry) {
		if entry.OwnerProcessID != uint32(pid) { //nolint:gosec // a pid.
			continue
		}
		thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if openErr != nil {
			return fmt.Errorf("open thread %d of %d: %w", entry.ThreadID, pid, openErr)
		}
		_, resumeErr := windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread) //nolint:errcheck // a thread handle.
		if resumeErr != nil {
			return fmt.Errorf("resume thread %d of %d: %w", entry.ThreadID, pid, resumeErr)
		}
		resumed++
	}
	if resumed == 0 {
		return fmt.Errorf("no thread of process %d to resume", pid)
	}
	return nil
}

// Kill ends pid's job, so pid and every process it started. A pid Start did not start, such as a stale child of an
// earlier run, is killed alone.
func Kill(pid int) {
	jobs.Lock()
	defer jobs.Unlock()
	if job, ok := jobs.m[pid]; ok {
		_ = windows.TerminateJobObject(job, 1) //nolint:errcheck // gone already is fine.
		return
	}
	terminate(pid)
}

func terminate(pid int) {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)) //nolint:gosec // a pid.
	if err != nil {
		return
	}
	_ = windows.TerminateProcess(h, 1) //nolint:errcheck // gone already is fine.
	_ = windows.CloseHandle(h)         //nolint:errcheck // a terminate handle.
}
