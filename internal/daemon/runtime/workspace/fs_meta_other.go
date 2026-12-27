//go:build !darwin && !linux

package workspace

import (
	"os"
	"path/filepath"
)

// newReplacement makes the empty file that will take old's place in its folder.
func newReplacement(old string) (*os.File, error) {
	return os.CreateTemp(filepath.Dir(old), ".nova-write-*")
}
