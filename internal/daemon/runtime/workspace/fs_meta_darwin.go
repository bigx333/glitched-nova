package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// cloneACL has clonefile(2) copy the access list too (macOS 13).
const cloneACL = 0x4

// newReplacement makes the empty file that will take old's place in its folder.
// As a clone of old it has old's Finder tags and comments, access list, dates
// and other attributes. Where files can't be cloned, what can be copied is.
func newReplacement(old string) (*os.File, error) {
	const pattern = ".nova-write-*"
	dir := filepath.Dir(old)
	info, err := os.Lstat(old)
	if err != nil || !info.Mode().IsRegular() || locked(info) {
		return os.CreateTemp(dir, pattern) // new: it gets the folder's access list
	}
	// Made in a folder without an access list, or it would get what this one
	// hands down on top: a private file would be readable for others.
	private, err := os.MkdirTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(private)
	_ = exec.Command("/bin/chmod", "-N", private).Run()

	path := filepath.Join(private, "file")
	if unix.Clonefile(old, path, unix.CLONE_NOFOLLOW|cloneACL) != nil {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		_ = f.Close()
		copyAttributes(old, path, func(string) bool { return true })
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	out := private + ".file"
	if err := os.Rename(path, out); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(out, os.O_RDWR|os.O_TRUNC, 0)
	if err != nil {
		_ = os.Remove(out)
	}
	return f, err
}

// locked says that a clone of the file could neither be written nor removed.
func locked(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	const flags = unix.UF_IMMUTABLE | unix.UF_APPEND | unix.SF_IMMUTABLE | unix.SF_APPEND
	return !ok || st.Flags&flags != 0
}
