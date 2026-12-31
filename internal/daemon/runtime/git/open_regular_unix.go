//go:build unix

package git

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// linkInto gives the file from a second name in an opened folder.
func linkInto(from string, dir *os.File, name string) error {
	return unix.Linkat(unix.AT_FDCWD, from, int(dir.Fd()), name, 0)
}

func openRegularFileNoFollow(path string) (*os.File, os.FileInfo, error) {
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
		return nil, nil, os.ErrInvalid
	}
	return f, info, nil
}
