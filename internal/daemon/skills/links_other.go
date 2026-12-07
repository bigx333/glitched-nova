//go:build !unix

package skills

import "os"

func fileLinkCount(_ *os.File, _ os.FileInfo) (uint64, error) {
	return 1, nil
}

func openSkillFileNonBlock(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY, 0)
}
