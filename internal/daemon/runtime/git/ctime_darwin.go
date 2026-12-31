package git

import (
	"io/fs"
	"syscall"
)

// changedAt is when the file or its data was last changed. Programs can set the
// time of the last modification back, but not this one.
func changedAt(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctimespec.Nano()
	}
	return 0
}
