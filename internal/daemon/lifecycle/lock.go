package lifecycle

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// ExitCodeAlreadyOwned is the dedicated process exit code returned by novad
	// when another daemon already owns daemon.lock.
	ExitCodeAlreadyOwned = 42

	// DefaultLockRetryAttempts and DefaultLockRetryInterval implement the
	// 40 x 25ms retry window to survive transient fd inheritance across fork-exec.
	DefaultLockRetryAttempts = 40
	DefaultLockRetryInterval = 25 * time.Millisecond
)

// ErrLockAlreadyHeld indicates another daemon instance holds the exclusive flock.
var ErrLockAlreadyHeld = errors.New("daemon lock already held")

// InstanceLock represents an exclusively held OS flock on {dataDir}/daemon.lock.
type InstanceLock struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	pid      int
	unlocked bool
}

// AcquireLock acquires an exclusive OS flock on {dataDir}/daemon.lock using the
// default 40 x 25ms EWOULDBLOCK retry window.
func AcquireLock(dataDir string) (*InstanceLock, error) {
	return AcquireLockWithRetry(dataDir, DefaultLockRetryAttempts, DefaultLockRetryInterval)
}

// AcquireLockWithRetry acquires an exclusive OS flock on {dataDir}/daemon.lock
// with configurable retry attempts and spacing.
func AcquireLockWithRetry(dataDir string, attempts int, interval time.Duration) (*InstanceLock, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("empty dataDir")
	}
	if attempts < 1 {
		attempts = 1
	}
	if interval < 0 {
		interval = 0
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}

	lockPath := filepath.Join(dataDir, LockFileName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}

	acquired := false
	for i := 0; i < attempts; i++ {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			// Another file can have taken its place while this one waited. Then
			// others look at that one.
			if isFileAt(f, lockPath) {
				acquired = true
				break
			}
			_ = f.Close()
			if f, err = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600); err != nil {
				return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
			}
			i--
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, fmt.Errorf("flock %s: %w", lockPath, err)
		}
		if i+1 < attempts && interval > 0 {
			time.Sleep(interval)
		}
	}

	if !acquired {
		holderPID := readLockPID(f)
		_ = f.Close()
		if holderPID > 0 {
			return nil, fmt.Errorf("%w (pid %d)", ErrLockAlreadyHeld, holderPID)
		}
		return nil, ErrLockAlreadyHeld
	}

	pid := os.Getpid()
	if err := writeLockPID(f, pid); err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return nil, fmt.Errorf("write lock pid: %w", err)
	}

	return &InstanceLock{
		path: lockPath,
		file: f,
		pid:  pid,
	}, nil
}

// Path returns the filesystem path to the lock file.
func (l *InstanceLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// PID returns the process ID written into the lock file.
func (l *InstanceLock) PID() int {
	if l == nil {
		return 0
	}
	return l.pid
}

// Unlock explicitly releases the OS flock and closes the underlying file descriptor.
// It is safe to call Unlock more than once.
func (l *InstanceLock) Unlock() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unlocked || l.file == nil {
		return nil
	}
	l.unlocked = true

	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil

	if unlockErr != nil {
		return fmt.Errorf("unlock %s: %w", l.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close lock file %s: %w", l.path, closeErr)
	}
	return nil
}

func isFileAt(f *os.File, path string) bool {
	mine, err := f.Stat()
	if err != nil {
		return false
	}
	there, err := os.Stat(path)
	return err == nil && os.SameFile(mine, there)
}

// IsLockHeld performs a non-blocking flock probe on {dataDir}/daemon.lock.
// It returns (true, holderPID, nil) if another open file description currently
// holds the exclusive lock, or (false, 0, nil) if unlocked or absent.
func IsLockHeld(dataDir string) (bool, int, error) {
	if strings.TrimSpace(dataDir) == "" {
		return false, 0, errors.New("empty dataDir")
	}
	lockPath := filepath.Join(dataDir, LockFileName)
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, 0, nil
		}
		return false, 0, fmt.Errorf("probe lock file %s: %w", lockPath, err)
	}
	defer f.Close()

	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false, 0, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return true, readLockPID(f), nil
	}
	return false, 0, fmt.Errorf("probe flock %s: %w", lockPath, err)
}

func writeLockPID(f *os.File, pid int) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := f.WriteString(strconv.Itoa(pid) + "\n"); err != nil {
		return err
	}
	return f.Sync()
}

func readLockPID(f *os.File) int {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0
	}
	buf := make([]byte, 64)
	n, err := f.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}
