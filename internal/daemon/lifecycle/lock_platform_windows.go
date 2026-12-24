//go:build windows

package lifecycle

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// Lock beyond the PID bytes so another process can still read the holder PID.
func tryLockFile(f *os.File) error {
	o := windows.Overlapped{Offset: 4096}
	return windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &o,
	)
}
func unlockFile(f *os.File) error {
	o := windows.Overlapped{Offset: 4096}
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &o)
}
func isLockBusy(err error) bool {
	return errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
