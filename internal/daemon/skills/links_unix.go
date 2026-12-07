//go:build unix

package skills

import (
	"errors"
	"os"
	"syscall"
)

func fileLinkCount(f *os.File, fi os.FileInfo) (uint64, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("skills: no link count for " + f.Name())
	}
	return uint64(st.Nlink), nil
}

func openSkillFileNonBlock(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
