//go:build !windows

package lifecycle

import (
	"os/exec"
	"syscall"
)

func signalProcess(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}

func configureDetached(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// WatchShutdown needs no additional listener on Unix, where SIGTERM is available.
func WatchShutdown(stop func()) (func(), error) { return func() {}, nil }
