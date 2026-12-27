package workspace

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const posixACL = "system.posix_acl_access"

// newReplacement makes the empty file that will take old's place in its folder,
// with old's own attributes and access list, and not the one that the folder
// hands down.
func newReplacement(old string) (*os.File, error) {
	f, err := os.CreateTemp(filepath.Dir(old), ".nova-write-*")
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(old); err == nil && info.Mode().IsRegular() {
		_ = unix.Removexattr(f.Name(), posixACL)
		copyAttributes(old, f.Name(), func(name string) bool { return strings.HasPrefix(name, "user.") || name == posixACL })
	}
	return f, nil
}
