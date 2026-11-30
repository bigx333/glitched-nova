//go:build unix

package cliupdate

import (
	"os/exec"
	"syscall"
)

// ownGroup starts cmd in its own process group so cancel kills the whole group,
// and returns a cleanup callback that kills any surviving children after exit.
func ownGroup(cmd *exec.Cmd) (end func()) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
}

func signalZero(pid int) error { return syscall.Kill(pid, 0) }
