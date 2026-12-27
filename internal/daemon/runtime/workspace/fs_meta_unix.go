//go:build darwin || linux

package workspace

import (
	"strings"

	"golang.org/x/sys/unix"
)

// copyAttributes gives to the extended attributes of from that want names.
// What can't be copied is left out: the text is saved all the same.
func copyAttributes(from, to string, want func(name string) bool) {
	size, err := unix.Llistxattr(from, nil)
	if err != nil || size <= 0 {
		return
	}
	names := make([]byte, size)
	if size, err = unix.Llistxattr(from, names); err != nil {
		return
	}
	for _, name := range strings.Split(strings.TrimRight(string(names[:size]), "\x00"), "\x00") {
		if name == "" || !want(name) {
			continue
		}
		n, err := unix.Lgetxattr(from, name, nil)
		if err != nil {
			continue
		}
		value := make([]byte, n)
		if n, err = unix.Lgetxattr(from, name, value); err == nil {
			_ = unix.Lsetxattr(to, name, value[:n], 0)
		}
	}
}
