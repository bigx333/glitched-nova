//go:build unix

package cliupdate

import (
	"os"

	"golang.org/x/sys/unix"
)

// writable reports whether the current user may write inside dir.
func writable(dir string) bool { return unix.Access(dir, unix.W_OK) == nil }

// executable reports whether path is a regular file the current user may execute.
func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && unix.Access(path, unix.X_OK) == nil
}
