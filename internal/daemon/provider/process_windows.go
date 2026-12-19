//go:build windows

package provider

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// ConfigureProcessGroup creates a separate Windows process group without a console window.
func ConfigureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
}

func processGroupID(pid int) (int, error) {
	return pid, nil
}

// KillProcessGroup stops the tracked process tree on Windows.
// Windows has no SIGTERM equivalent here, so taskkill is forceful.
func (tc *TurnControl) KillProcessGroup() error {
	tc.mu.Lock()
	pid := tc.pid
	exited := tc.exited
	tc.mu.Unlock()
	if pid <= 0 || exited {
		return nil
	}
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	output, err := exec.Command(exe, "/PID", strconv.Itoa(pid), "/T", "/F").CombinedOutput()
	if err != nil && isProcessAlive(pid) {
		return fmt.Errorf("taskkill: %w: %s", err, output)
	}
	return nil
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	state, err := windows.WaitForSingleObject(h, 0)
	return err != nil || state == uint32(windows.WAIT_TIMEOUT)
}

func isProcessGroupAlive(pid int) bool {
	return isProcessAlive(pid)
}
