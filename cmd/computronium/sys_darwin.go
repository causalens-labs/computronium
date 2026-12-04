package main

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// childAttr puts a child in its own process group; macOS has no Pdeathsig, so a run kills stale children from pid files.
func childAttr() *syscall.SysProcAttr {
	//nolint:exhaustruct_v5 // dozens of process attributes meant to stay zero.
	return &syscall.SysProcAttr{Setpgid: true}
}

// memoryBytes is the host's total memory.
func memoryBytes() (uint64, error) {
	n, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return 0, fmt.Errorf("sysctl hw.memsize: %w", err)
	}
	return n, nil
}

// checkHypervisor is a no-op: Hypervisor.framework needs no device access, only smolvm's signed entitlement.
func checkHypervisor() error { return nil }
