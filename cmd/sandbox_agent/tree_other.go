//go:build !linux

package main

import "syscall"

// adoptOrphans does nothing: only Linux has child subreapers.
func adoptOrphans() {}

// signalTree reaches nothing past CMD itself here.
func signalTree(int, syscall.Signal) bool { return false }
