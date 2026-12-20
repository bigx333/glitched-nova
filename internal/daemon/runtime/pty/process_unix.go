//go:build unix

package pty

import (
	"os"
	"os/exec"
	"syscall"
	"time"

	creackpty "github.com/creack/pty"
)

type terminal struct {
	*os.File
	cmd *exec.Cmd
	pid int
}

func startTerminal(cmd *exec.Cmd, cols, rows int) (*terminal, error) {
	f, err := creackpty.StartWithSize(cmd, &creackpty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		return nil, err
	}
	return &terminal{f, cmd, cmd.Process.Pid}, nil
}

func (t *terminal) resize(cols, rows int) error {
	return creackpty.Setsize(t.File, &creackpty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
}

func (t *terminal) wait() error { return t.cmd.Wait() }

func (t *terminal) kill() error {
	pid := t.pid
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
