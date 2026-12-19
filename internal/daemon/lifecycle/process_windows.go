//go:build windows

package lifecycle

import (
	"errors"
	"golang.org/x/sys/windows"
	"os/exec"
	"syscall"
)

func configureDetached(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | 0x00000008, // DETACHED_PROCESS
	}
}

func signalProcess(pid int, sig syscall.Signal) error {
	access := uint32(windows.SYNCHRONIZE)
	if sig == syscall.SIGKILL {
		access |= windows.PROCESS_TERMINATE
	}
	h, err := windows.OpenProcess(access, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return syscall.ESRCH
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return syscall.EPERM
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	state, err := windows.WaitForSingleObject(h, 0)
	if err != nil {
		return err
	}
	if state != uint32(windows.WAIT_TIMEOUT) {
		return syscall.ESRCH
	}
	if sig == syscall.SIGKILL {
		return windows.TerminateProcess(h, 1)
	}
	// Windows has no SIGTERM; let the prior shutdown request use its grace period.
	return nil
}
