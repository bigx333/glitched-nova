//go:build windows

package pty

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// terminateProcessGroup forcefully stops the process tree on Windows.
func terminateProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	return exec.Command(exe, "/PID", strconv.Itoa(pid), "/T", "/F").Run()
}
