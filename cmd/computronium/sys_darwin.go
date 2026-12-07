package main

import "syscall"

// childAttr puts a child in its own process group; macOS has no Pdeathsig, so a run kills stale children from pid files.
func childAttr() *syscall.SysProcAttr {
	//nolint:exhaustruct_v5 // dozens of process attributes meant to stay zero.
	return &syscall.SysProcAttr{Setpgid: true}
}

// checkHypervisor is a no-op: Hypervisor.framework needs no device access, only smolvm's signed entitlement.
func checkHypervisor() error { return nil }
