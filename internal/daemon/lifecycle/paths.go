// Package lifecycle manages the capyd daemon's local filesystem paths,
// single-instance OS flock ownership, dual rotated 0600 IPC bearer tokens,
// daemon.json discovery metadata, and detached process auto-start/shutdown.
package lifecycle

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultProdPort is the default localhost TCP port for production capyd.
	DefaultProdPort = 27480
	// DefaultDevPort is the default localhost TCP port for development capyd.
	DefaultDevPort = 27481

	// DefaultProdDirName is the isolated production data directory under $HOME.
	// Capy Local never touches Electron Capy's ~/.capy directory.
	DefaultProdDirName = ".capy-local"
	// DefaultDevDirName is the isolated development data directory under $HOME.
	DefaultDevDirName = ".capy-local-dev"
	// ForbiddenElectronDirName is Electron Capy's legacy directory, which
	// Capy Local strictly refuses to touch.
	ForbiddenElectronDirName = ".capy"

	// EnvDataDir overrides the daemon data directory.
	EnvDataDir = "CAPY_DATA_DIR"
	// EnvAllowProdInDev permits a dev build to target the prod data dir or port
	// when explicitly set to "1" or "true".
	EnvAllowProdInDev = "CAPY_ALLOW_PROD_IN_DEV"
	// EnvRemoteToken supplies a static remote bearer token for non-loopback capyd.
	EnvRemoteToken = "CAPY_REMOTE_TOKEN"

	// Well-known filenames inside the daemon data directory.
	LockFileName        = "daemon.lock"
	InfoFileName        = "daemon.json"
	TokenFileName       = "ipc-token"
	AgentTokenFileName  = "ipc-token-agent"
	RemoteTokenFileName = "remote-token"
	HostIDFileName      = "host-id"
	SocketFileName      = "capyd.sock"
	DBFileName          = "capy.sqlite"
)

var (
	// ErrDevProdDirConflict is returned when a dev build attempts to run against
	// the production data directory or production port without explicit override.
	ErrDevProdDirConflict = errors.New("refusing to run dev build against production data directory or port without explicit override")

	// ErrElectronDirForbidden is returned when a resolved data directory points
	// to Electron Capy's ~/.capy directory.
	ErrElectronDirForbidden = errors.New("refusing to use Electron Capy's ~/.capy directory; use ~/.capy-local or ~/.capy-local-dev")
)

// Mode distinguishes production and development daemon environments.
type Mode string

const (
	ModeProd Mode = "prod"
	ModeDev  Mode = "dev"
)

// IsDevVersion reports whether a build version string looks like a development build.
func IsDevVersion(version string) bool {
	v := strings.ToLower(strings.TrimSpace(version))
	return v == "" || strings.Contains(v, "dev") || strings.Contains(v, "local")
}

// DefaultPort returns the default localhost port for the given Mode.
func DefaultPort(mode Mode) int {
	if mode == ModeDev {
		return DefaultDevPort
	}
	return DefaultProdPort
}

// PathConfig configures how ResolvePaths computes isolated daemon paths and ports.
type PathConfig struct {
	// Mode selects prod (~/.capy-local, 27480) or dev (~/.capy-local-dev, 27481).
	// Empty defaults to ModeProd.
	Mode Mode
	// DataDir overrides the data directory. When empty, CAPY_DATA_DIR is checked
	// before falling back to the mode default under HomeDir.
	DataDir string
	// Port overrides the listen port. When 0 and EphemeralPort is false, the mode
	// default port is selected.
	Port int
	// EphemeralPort allows Port == 0 to remain 0 so the OS assigns an ephemeral port.
	EphemeralPort bool
	// AllowProdInDev explicitly overrides the dev-against-prod safety check.
	AllowProdInDev bool
	// HomeDir overrides os.UserHomeDir() (primarily for deterministic tests).
	HomeDir string
}

// Paths holds all resolved filesystem paths and port settings for a daemon instance.
type Paths struct {
	Mode           Mode
	DataDir        string
	Port           int
	LockFile       string
	InfoFile       string
	TokenFile      string
	AgentTokenFile string
	HostIDFile     string
	SocketFile     string
	DBFile         string
	JournalsDir    string
	SnapshotsDir   string
	WorktreesDir   string
	ScratchDir     string
	BlobsDir       string
	AttachmentsDir string
}

// ResolvePaths computes isolated paths and validates dev/prod and ~/.capy safety guards.
func ResolvePaths(cfg PathConfig) (Paths, error) {
	mode := cfg.Mode
	if mode == "" {
		mode = ModeProd
	}
	if mode != ModeProd && mode != ModeDev {
		return Paths{}, fmt.Errorf("invalid daemon mode %q", mode)
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		return Paths{}, fmt.Errorf("invalid daemon port %d", cfg.Port)
	}

	homeDir := cfg.HomeDir
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return Paths{}, fmt.Errorf("resolve home directory: %w", err)
		}
	}
	homeDir, err := normalizePath(homeDir)
	if err != nil {
		return Paths{}, fmt.Errorf("normalize home directory: %w", err)
	}

	prodDir := filepath.Join(homeDir, DefaultProdDirName)
	devDir := filepath.Join(homeDir, DefaultDevDirName)
	electronDir := filepath.Join(homeDir, ForbiddenElectronDirName)

	rawDir := strings.TrimSpace(cfg.DataDir)
	if rawDir == "" {
		rawDir = strings.TrimSpace(os.Getenv(EnvDataDir))
	}
	if rawDir == "" {
		if mode == ModeDev {
			rawDir = devDir
		} else {
			rawDir = prodDir
		}
	} else {
		rawDir = expandHomePrefix(rawDir, homeDir)
	}

	dataDir, err := normalizePath(rawDir)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve data directory %q: %w", rawDir, err)
	}

	if isSameOrSubpath(dataDir, electronDir) {
		return Paths{}, fmt.Errorf("%w: %s", ErrElectronDirForbidden, dataDir)
	}

	port := cfg.Port
	if port == 0 && !cfg.EphemeralPort {
		port = DefaultPort(mode)
	}

	allowProd := cfg.AllowProdInDev || envTruthy(os.Getenv(EnvAllowProdInDev))
	if mode == ModeDev && !allowProd {
		if isSameOrSubpath(dataDir, prodDir) {
			return Paths{}, fmt.Errorf("%w: dataDir=%s", ErrDevProdDirConflict, dataDir)
		}
		if port == DefaultProdPort {
			return Paths{}, fmt.Errorf("%w: port=%d", ErrDevProdDirConflict, port)
		}
	}

	return Paths{
		Mode:           mode,
		DataDir:        dataDir,
		Port:           port,
		LockFile:       filepath.Join(dataDir, LockFileName),
		InfoFile:       filepath.Join(dataDir, InfoFileName),
		TokenFile:      filepath.Join(dataDir, TokenFileName),
		AgentTokenFile: filepath.Join(dataDir, AgentTokenFileName),
		HostIDFile:     filepath.Join(dataDir, HostIDFileName),
		SocketFile:     filepath.Join(dataDir, SocketFileName),
		DBFile:         filepath.Join(dataDir, DBFileName),
		JournalsDir:    filepath.Join(dataDir, "journals"),
		SnapshotsDir:   filepath.Join(dataDir, "snapshots"),
		WorktreesDir:   filepath.Join(dataDir, "worktrees"),
		ScratchDir:     filepath.Join(dataDir, "scratch"),
		BlobsDir:       filepath.Join(dataDir, "blobs"),
		AttachmentsDir: filepath.Join(dataDir, "attachments"),
	}, nil
}

// EnsureDataDir creates the root daemon data directory with 0700 permissions.
func EnsureDataDir(p Paths) error {
	if p.DataDir == "" {
		return errors.New("empty daemon data directory")
	}
	if err := os.MkdirAll(p.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data dir %s: %w", p.DataDir, err)
	}
	return nil
}

func expandHomePrefix(path, homeDir string) string {
	if path == "~" {
		return homeDir
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~"+string(filepath.Separator)) {
		return filepath.Join(homeDir, path[2:])
	}
	return path
}

func normalizePath(p string) (string, error) {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return "", err
	}
	// Walk upward until we find the deepest existing ancestor so symlinked roots
	// (such as macOS /var -> /private/var or /tmp -> /private/tmp) resolve
	// consistently even for multi-level non-existent paths.
	cur := abs
	var suffix []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(suffix))
			parts = append(parts, resolved)
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Join(parts...), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

func isSameOrSubpath(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func envTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
