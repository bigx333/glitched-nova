// Package atomicfile replaces a file as a whole. The hub and both apps use it.
package atomicfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// Write writes data to a unique O_CREATE|O_EXCL temporary file in the
// same directory, fsyncs it, ensures perm, and atomically renames it over path.
func Write(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}

	base := filepath.Base(path)
	var tmpPath string
	var f *os.File
	var openErr error
	for i := 0; i < 8; i++ {
		suffixBytes := make([]byte, 8)
		if _, err := rand.Read(suffixBytes); err != nil {
			return fmt.Errorf("generate temp suffix: %w", err)
		}
		tmpPath = filepath.Join(dir, fmt.Sprintf(".%s.tmp-%s", base, hex.EncodeToString(suffixBytes)))
		f, openErr = os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if openErr == nil {
			break
		}
		if !errors.Is(openErr, os.ErrExist) {
			return fmt.Errorf("create temp file %s: %w", tmpPath, openErr)
		}
	}
	if openErr != nil {
		return fmt.Errorf("create unique temp file for %s: %w", path, openErr)
	}

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temp file %s: %w", tmpPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp file %s: %w", tmpPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, path, err)
	}
	cleanup = false
	return syncDir(dir)
}

// syncDir makes a rename in dir survive a power loss. Windows can't do that, nor
// some file systems (EINVAL): there, the file from before can come back.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open directory %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errors.ErrUnsupported) {
		return fmt.Errorf("sync directory %s: %w", dir, err)
	}
	return nil
}
