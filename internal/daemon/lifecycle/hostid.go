package lifecycle

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"glitched-nova/internal/atomicfile"
)

// errInvalidHostID is a host-id file that can be read but holds no ID.
var errInvalidHostID = errors.New("invalid host-id file")

// ReadHostID reads and validates the persistent host UUID from {dataDir}/host-id.
func ReadHostID(dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", errors.New("empty dataDir")
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, HostIDFileName))
	if err != nil {
		return "", err
	}
	parsed, err := uuid.Parse(strings.TrimSpace(string(raw)))
	if err != nil {
		return "", fmt.Errorf("%w: %v", errInvalidHostID, err)
	}
	return parsed.String(), nil
}

// EnsureHostID reads {dataDir}/host-id if present and valid, or creates a new
// persistent UUIDv4 with 0600 permissions using an atomic link-if-not-exists
// strategy so concurrent daemon startups converge on the exact same host ID. A
// file that can't be read is an error, not a reason for a new ID.
func EnsureHostID(dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", errors.New("empty dataDir")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", fmt.Errorf("create dataDir %s: %w", dataDir, err)
	}

	if existing, err := ReadHostID(dataDir); err == nil {
		return existing, nil
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errInvalidHostID) {
		// It may be there and only unreadable for now. With a new ID this
		// machine would be a stranger to every host it is paired with.
		return "", fmt.Errorf("read host-id: %w", err)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		// Corrupted/invalid host-id file: replace atomically.
		id := uuid.NewString()
		if writeErr := atomicfile.Write(filepath.Join(dataDir, HostIDFileName), []byte(id+"\n"), 0o600); writeErr != nil {
			return "", fmt.Errorf("repair host-id: %w", writeErr)
		}
		return id, nil
	}

	id := uuid.NewString()
	target := filepath.Join(dataDir, HostIDFileName)
	data := []byte(id + "\n")

	// Write candidate to an exclusive 0600 temp file and attempt os.Link so
	// concurrent initializers never overwrite each other's winning host-id.
	var tmpPath string
	var f *os.File
	var openErr error
	for i := 0; i < 8; i++ {
		suffix := make([]byte, 8)
		if _, err := rand.Read(suffix); err != nil {
			return "", fmt.Errorf("generate host-id temp suffix: %w", err)
		}
		tmpPath = filepath.Join(dataDir, fmt.Sprintf(".%s.tmp-%s", HostIDFileName, hex.EncodeToString(suffix)))
		f, openErr = os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if openErr == nil {
			break
		}
		if !errors.Is(openErr, os.ErrExist) {
			return "", fmt.Errorf("create host-id temp file: %w", openErr)
		}
	}
	if openErr != nil {
		return "", fmt.Errorf("create unique host-id temp file: %w", openErr)
	}
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("write host-id temp file: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("chmod host-id temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("sync host-id temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close host-id temp file: %w", err)
	}

	linkErr := os.Link(tmpPath, target)
	if linkErr == nil {
		return id, nil
	}
	if errors.Is(linkErr, os.ErrExist) {
		if existing, err := ReadHostID(dataDir); err == nil {
			return existing, nil
		}
	}

	// Fallback for filesystems that disallow hard links.
	if err := atomicfile.Write(target, data, 0o600); err != nil {
		return "", fmt.Errorf("write host-id: %w", err)
	}
	return id, nil
}
