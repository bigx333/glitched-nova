//go:build windows

package lifecycle

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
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
	if sig == syscall.SIGTERM {
		event, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, shutdownEventName(pid))
		// Older daemons only have HTTP shutdown. Retain the grace period
		// before escalating if they have no local shutdown event.
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return nil
		}
		if err != nil {
			return err
		}
		defer windows.CloseHandle(event)
		return windows.SetEvent(event)
	}
	return nil
}

func shutdownEventName(pid int) *uint16 {
	return windows.StringToUTF16Ptr(fmt.Sprintf("Local\\NovaShutdown-%d", pid))
}

// WatchShutdown handles graceful stop requests for detached daemons that
// cannot receive console signals. Call the returned function on exit.
func WatchShutdown(stop func()) (func(), error) {
	event, err := windows.CreateEvent(nil, 1, 0, shutdownEventName(os.Getpid()))
	if err != nil {
		if event != 0 {
			windows.CloseHandle(event)
		}
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if state, err := windows.WaitForSingleObject(event, windows.INFINITE); err == nil && state == windows.WAIT_OBJECT_0 {
			stop()
		}
	}()
	return func() { windows.SetEvent(event); <-done; windows.CloseHandle(event) }, nil
}
