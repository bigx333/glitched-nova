//go:build unix

package provider

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// ConfigureProcessGroup configures cmd to run in its own Unix process group so
// teardown terminates all descendants (subshells, MCP servers, test runners).
func ConfigureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func processGroupID(pid int) (int, error) {
	return syscall.Getpgid(pid)
}

// KillProcessGroup terminates the tracked subprocess group via SIGTERM, waits
// up to killGrace (default 5s) for the group to exit, and escalates to SIGKILL.
func (tc *TurnControl) KillProcessGroup() error {
	tc.mu.Lock()
	pgid := tc.pgid
	exited := tc.exited
	grace := tc.killGrace
	tc.mu.Unlock()

	if pgid <= 0 || exited {
		return nil
	}
	if grace <= 0 {
		grace = DefaultKillGrace
	}

	if err := syscall.Kill(-pgid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		// Fallback to direct SIGKILL if SIGTERM failed unexpectedly.
		if kerr := syscall.Kill(-pgid, syscall.SIGKILL); kerr != nil && !errors.Is(kerr, syscall.ESRCH) {
			return kerr
		}
		return nil
	}

	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		tc.mu.Lock()
		done := tc.exited
		tc.mu.Unlock()
		if done || !isProcessGroupAlive(pgid) {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}

	if isProcessGroupAlive(pgid) {
		if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
	}
	return nil
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func isProcessGroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

type processJob struct{}

func (processJob) close() {}
func (tc *TurnControl) startProcess(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	tc.TrackProcess(cmd.Process.Pid)
	return nil
}
