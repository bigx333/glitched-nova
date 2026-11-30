//go:build !unix

package cliupdate

import "os"

// writable returns true on platforms without unix.Access W_OK; the updater
// itself will report any permission error.
func writable(string) bool { return true }

// executable reports whether path is an existing regular file.
func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
