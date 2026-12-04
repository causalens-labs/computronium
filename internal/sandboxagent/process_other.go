//go:build !linux

package sandboxagent

// waitExited cannot wait without reaping here, so stragglers are left to the phase's WaitDelay.
func waitExited(int) bool { return false }

// procPID is child: only linux has /proc.
func procPID(child int) int { return child }
