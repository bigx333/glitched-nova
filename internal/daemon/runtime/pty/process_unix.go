//go:build unix

package pty

import (
	"syscall"
	"time"
)

func terminateProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	// creack/pty starts child with Setsid: true, so pgid == pid.
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pid, 0); err != nil {
			return nil
		}
		time.Sleep(15 * time.Millisecond)
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}
