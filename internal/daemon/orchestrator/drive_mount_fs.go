package orchestrator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
)

const (
	driveFileLimit   = 10 << 20
	driveVolumeLimit = 50 << 20
	driveStateFile   = git.DriveStateFile
)

var unsafeDriveID = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

func driveMountID(id string) string {
	return unsafeDriveID.ReplaceAllString(id, "_")
}

func mountDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Paths in both SQLite and the agent-writable state file are untrusted.
// fs.ValidPath also rejects empty segments and "." or ".." components.
func validDriveFile(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\x00\\:") || strings.TrimSpace(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		switch strings.ToLower(part) {
		case ".git", ".gitignore", driveStateFile, ".ds_store":
			return false
		}
		if strings.HasPrefix(part, ".") && (strings.HasPrefix(part, ".#") ||
			strings.HasPrefix(part, ".~") || strings.HasPrefix(part, ".tmp") ||
			strings.HasSuffix(part, ".lock") || strings.HasSuffix(part, ".tmp") ||
			strings.HasSuffix(part, ".swp") || strings.HasSuffix(part, "~")) {
			return false
		}
	}
	return true
}

// Open each boundary separately. Root confines operations even if a link is
// swapped in between the explicit symlink checks and the actual file access.
func driveSubdir(parent *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("refusing non-directory or symlink %q", name)
	}
	return parent.OpenRoot(name)
}

func openDriveMount(cwd, id string, create, ensureIgnored bool) (*os.Root, error) {
	worktree, err := os.OpenRoot(cwd)
	if err != nil {
		return nil, err
	}
	defer worktree.Close()
	nova, err := driveSubdir(worktree, ".nova", create)
	if err != nil {
		return nil, err
	}
	defer nova.Close()
	drive, err := driveSubdir(nova, "drive", create)
	if err != nil {
		return nil, err
	}
	defer drive.Close()
	if ensureIgnored {
		data, err := readDriveFile(drive, ".gitignore")
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if !bytes.Equal(data, []byte("*\n")) {
			if err := store.WriteIgnoreRule(drive); err != nil {
				return nil, err
			}
		}
	}
	return driveSubdir(drive, id, create)
}

// Never follow links, including links to another scope in the same mount.
// A blocked or unreadable path must not be mistaken for a deletion.
func driveFileInfo(root *os.Root, name string) (fs.FileInfo, error) {
	for i := range name {
		if name[i] != '/' {
			continue
		}
		info, err := root.Lstat(name[:i])
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("refusing non-directory or symlink %q", name[:i])
		}
	}
	info, err := root.Lstat(name)
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing symlink or special file %q", name)
	}
	return info, err
}

func readDriveFile(root *os.Root, name string) ([]byte, error) {
	info, err := driveFileInfo(root, name)
	if err != nil {
		return nil, err
	}
	if info.Size() > driveFileLimit {
		return nil, fmt.Errorf("%s exceeds 10 MiB file limit", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, driveFileLimit+1))
	if len(data) > driveFileLimit {
		return nil, fmt.Errorf("%s exceeds 10 MiB file limit", name)
	}
	return data, err
}

func writeDriveFile(root *os.Root, name string, data []byte) error {
	if _, err := driveFileInfo(root, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(name), ".tmp-"+uuid.NewString())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return root.Rename(tmp, name)
}

func pruneEmptyDriveDirs(root *os.Root, name string) {
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if root.Remove(dir) != nil {
			break
		}
	}
}

func removeDriveFile(root *os.Root, name string) error {
	if _, err := driveFileInfo(root, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	pruneEmptyDriveDirs(root, name)
	return nil
}
