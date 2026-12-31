//go:build !unix

package git

import (
	"errors"
	"os"
)

func linkInto(string, *os.File, string) error { return errors.ErrUnsupported }

func openRegularFileNoFollow(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, os.ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return f, info, nil
}
