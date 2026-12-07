package main

import (
	"fmt"
	"os"
	"syscall"
)

// childAttr puts a child in its own process group and kills it when computronium dies.
func childAttr() *syscall.SysProcAttr {
	//nolint:exhaustruct_v5 // dozens of process attributes meant to stay zero.
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// checkHypervisor fails unless this user may open /dev/kvm, which smolvm needs.
func checkHypervisor() error {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("smolvm needs /dev/kvm (%w); if it exists, add yourself to its group with "+
			"`sudo usermod -aG kvm $USER` and log in again", err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close /dev/kvm: %w", err)
	}
	return nil
}
