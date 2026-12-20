//go:build windows

package provider

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"glitched-nova/internal/daemon/winjob"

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

type processJob struct{ handle windows.Handle }

func (j *processJob) close() {
	if j.handle != 0 {
		windows.CloseHandle(j.handle)
		j.handle = 0
	}
}

// Start suspended so even a fast launcher cannot spawn untracked children.
func (tc *TurnControl) startProcess(cmd *exec.Cmd) error {
	job, err := winjob.New()
	if err != nil {
		return err
	}
	ConfigureProcessGroup(cmd)
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err = cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return err
	}
	pid := uint32(cmd.Process.Pid)
	if err = assignAndResume(job, pid); err != nil {
		windows.CloseHandle(job)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("start provider in job: %w", err)
	}
	tc.TrackProcess(int(pid))
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.job.handle = job
	if tc.Context().Err() != nil {
		tc.job.close()
	}
	return nil
}

func assignAndResume(job windows.Handle, pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err = windows.AssignProcessToJobObject(job, h); err != nil {
		return err
	}
	// os/exec closes the primary thread handle. The suspended process
	// has not run user code yet, so locate its initial thread by owner.
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, e := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if e != nil {
			return e
		}
		defer windows.CloseHandle(thread)
		_, e = windows.ResumeThread(thread)
		return e
	}
	return err
}

func (tc *TurnControl) KillProcessGroup() error {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.job.close()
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
