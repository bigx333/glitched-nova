//go:build unix

package workspace

import (
	"os"
	"syscall"
)

// openRegularReadOnly opens path with O_NOFOLLOW | O_NONBLOCK so symlinks are
// never followed on open and FIFOs/named pipes never block the daemon.
func openRegularReadOnly(path string) (*os.File, os.FileInfo, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		_ = syscall.Close(fd)
		return nil, nil, os.ErrInvalid
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNotRegularFile
	}
	return f, info, nil
}
