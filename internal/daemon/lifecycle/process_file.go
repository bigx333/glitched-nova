package lifecycle

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// processHasFile says whether process pid has the file at path open. The lock
// file's PID can be an old one, and an old PID can be another program's.
func processHasFile(pid int, path string) bool {
	if pid <= 1 {
		return false
	}
	if runtime.GOOS == "linux" {
		want, err := os.Stat(path)
		if err != nil {
			return false
		}
		dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if got, err := os.Stat(filepath.Join(dir, e.Name())); err == nil && os.SameFile(want, got) {
				return true
			}
		}
		return false
	}
	lsof := "/usr/sbin/lsof"
	if _, err := os.Stat(lsof); err != nil {
		if lsof, err = exec.LookPath("lsof"); err != nil {
			return processAlive(pid) // can't be asked
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := exec.CommandContext(ctx, lsof, "-a", "-p", strconv.Itoa(pid), "-t", "--", path).Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return false
	}
	return err == nil
}
