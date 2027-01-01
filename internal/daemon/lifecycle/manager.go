package lifecycle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultSpawnSpacing enforces a minimum interval between daemon spawn attempts.
	DefaultSpawnSpacing = 10 * time.Second
	// DefaultPollInterval is how frequently EnsureRunning polls GET /healthz.
	DefaultPollInterval = 100 * time.Millisecond
	// DefaultReadyTimeout is the maximum wait budget for daemon startup (including migrations).
	DefaultReadyTimeout = 3 * time.Minute
	// DefaultMaxSpawnAttempts caps consecutive early-crash spawn retries.
	DefaultMaxSpawnAttempts = 3
	// DefaultInitialRetryBackoff is the initial backoff after an early crash.
	DefaultInitialRetryBackoff = 500 * time.Millisecond
	// DefaultMaxRetryBackoff caps the early-crash retry backoff.
	DefaultMaxRetryBackoff = 10 * time.Second
	// ShutdownTimeout is how long Nova gives the daemon to drain running turns.
	ShutdownTimeout = 10 * time.Second
	// DefaultStopGrace is the SIGTERM grace period before SIGKILL escalation.
	DefaultStopGrace = 5 * time.Second
	// DefaultStopWait is how long Stop waits for a daemon that is shutting down
	// in an orderly way before it reports it and leaves it alone.
	DefaultStopWait = 60 * time.Second
	// StderrFileName is the file in the data directory that a daemon started by
	// the app writes its standard error to. It is a file and not a pipe because
	// the daemon outlives the app, and a pipe that nobody reads would end it.
	StderrFileName = "daemon-stderr.log"
	// maxStderrFileSize is the size from which on the file is begun anew.
	maxStderrFileSize = 1 << 20
	// StderrTailCapacity is the maximum number of stderr bytes retained for crash diagnostics.
	StderrTailCapacity = 4000
)

// ManagerOptions configures a DaemonManager.
type ManagerOptions struct {
	// Paths specifies the resolved daemon paths and target port.
	// If Paths.DataDir is empty, ResolvePaths(PathConfig{}) is used.
	Paths Paths
	// BinaryPath overrides os.Executable() when spawning the daemon.
	BinaryPath string
	// ArgsBuilder optionally customizes argv passed to BinaryPath.
	// When nil, defaults to ["daemon", "--data-dir", paths.DataDir, "--port", strconv.Itoa(paths.Port)].
	ArgsBuilder func(paths Paths) []string
	// Env appends extra environment variables to the spawned daemon process.
	Env []string
	// HTTPClient is used for /healthz and /api/ws-ticket requests.
	HTTPClient *http.Client
	// SpawnSpacing enforces minimum spacing between spawn attempts (default 10s).
	SpawnSpacing time.Duration
	// PollInterval controls /healthz polling cadence (default 100ms).
	PollInterval time.Duration
	// ReadyTimeout caps the total wait budget for EnsureRunning (default 3m).
	ReadyTimeout time.Duration
	// MaxSpawnAttempts caps early-crash retries (default 3).
	MaxSpawnAttempts int
	// InitialRetryBackoff is the first retry delay after an early crash (default 500ms).
	InitialRetryBackoff time.Duration
	// MaxRetryBackoff caps retry delay after early crashes (default 10s).
	MaxRetryBackoff time.Duration
	// StopGrace is the SIGTERM grace period before SIGKILL (default 5s).
	StopGrace time.Duration
	// StopWait caps the wait for a daemon that agreed to stop and is still
	// shutting down (default 60s). Such a daemon is never killed.
	StopWait time.Duration
	// UseWSTicket causes Bootstrap to also exchange the bearer token for a
	// short-lived ticket via POST /api/ws-ticket.
	UseWSTicket bool
	// ExpectedBuildID, when non-empty, causes EnsureRunning to compare the
	// running daemon's BuildID against ExpectedBuildID and cleanly restart an
	// idle stale daemon (ActiveRuns == 0) so rebuilt binaries never stay stuck
	// talking to an outdated detached novad process.
	ExpectedBuildID string
	// RequestShutdown optionally performs an in-band graceful shutdown call
	// (e.g. daemon.shutdown RPC) before Stop falls back to SIGTERM.
	RequestShutdown func(ctx context.Context) error
}

var (
	execBuildIDOnce sync.Once
	execBuildIDVal  string
)

// ExecutableBuildID returns configuredBuildID when explicitly stamped by the
// build (non-empty and not "local"), or derives a stable fingerprint from the
// current executable's SHA-256 digest so rebuilt binaries automatically detect
// stale detached daemons.
func ExecutableBuildID(configuredBuildID string) string {
	trimmed := strings.TrimSpace(configuredBuildID)
	if trimmed != "" && !strings.EqualFold(trimmed, "local") {
		return trimmed
	}
	execBuildIDOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		f, err := os.Open(exe)
		if err != nil {
			return
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return
		}
		execBuildIDVal = "bin-" + hex.EncodeToString(h.Sum(nil))[:16]
	})
	if execBuildIDVal != "" {
		return execBuildIDVal
	}
	if trimmed != "" {
		return trimmed
	}
	return "local"
}

// DaemonManager supervises discovering, spawning, bootstrapping, and stopping
// a detached novad instance from the MyGo desktop app or CLI.
type DaemonManager struct {
	opts ManagerOptions

	ensureMu    sync.Mutex
	mu          sync.Mutex
	lastSpawn   time.Time
	lastPID     int
	stderrStart int64 // where the last daemon's lines begin in StderrFileName
	reapWG      sync.WaitGroup
}

// NewDaemonManager creates a new DaemonManager with validated defaults.
func NewDaemonManager(opts ManagerOptions) (*DaemonManager, error) {
	if opts.Paths.DataDir == "" {
		p, err := ResolvePaths(PathConfig{})
		if err != nil {
			return nil, err
		}
		opts.Paths = p
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 2 * time.Second}
	}
	// The local novad gets its token and never redirects.
	direct := *opts.HTTPClient
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	opts.HTTPClient = &direct
	if opts.SpawnSpacing <= 0 {
		opts.SpawnSpacing = DefaultSpawnSpacing
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = DefaultPollInterval
	}
	if opts.ReadyTimeout <= 0 {
		opts.ReadyTimeout = DefaultReadyTimeout
	}
	if opts.MaxSpawnAttempts <= 0 {
		opts.MaxSpawnAttempts = DefaultMaxSpawnAttempts
	}
	if opts.InitialRetryBackoff <= 0 {
		opts.InitialRetryBackoff = DefaultInitialRetryBackoff
	}
	if opts.MaxRetryBackoff <= 0 {
		opts.MaxRetryBackoff = DefaultMaxRetryBackoff
	}
	if opts.StopGrace <= 0 {
		opts.StopGrace = DefaultStopGrace
	}
	if opts.StopWait <= 0 {
		opts.StopWait = DefaultStopWait
	}

	return &DaemonManager{opts: opts}, nil
}

// Paths returns the resolved daemon paths managed by this DaemonManager.
func (m *DaemonManager) Paths() Paths {
	return m.opts.Paths
}

// StderrTail returns up to the last 4,000 bytes of stderr captured from the
// most recently spawned daemon process.
func (m *DaemonManager) StderrTail() string {
	m.mu.Lock()
	start := m.stderrStart
	m.mu.Unlock()
	f, err := os.Open(m.stderrPath())
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	if info.Size() < start { // begun anew since
		start = 0
	}
	raw, _ := io.ReadAll(io.NewSectionReader(f, max(start, info.Size()-StderrTailCapacity), StderrTailCapacity))
	return string(raw)
}

func (m *DaemonManager) stderrPath() string {
	return filepath.Join(m.opts.Paths.DataDir, StderrFileName)
}

// openStderr opens the file for the next daemon's standard error and remembers
// where that daemon's lines begin.
func (m *DaemonManager) openStderr() (*os.File, error) {
	f, err := os.OpenFile(m.stderrPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	size := int64(0)
	if info, err := f.Stat(); err == nil {
		size = info.Size()
	}
	if size > maxStderrFileSize && f.Truncate(0) == nil {
		size = 0
	}
	m.mu.Lock()
	m.stderrStart = size
	m.mu.Unlock()
	return f, nil
}

// Probe reads daemon.json from DataDir, verifies HostID ownership when
// available, and checks GET /healthz on the discovered daemon endpoint.
func (m *DaemonManager) Probe(ctx context.Context) (*protocol.HealthStatus, DaemonInfo, error) {
	info, httpURL, err := m.discoveryTarget()
	if err != nil {
		return nil, info, err
	}

	localHostID, hostIDErr := ReadHostID(m.opts.Paths.DataDir)
	infoHostID := strings.TrimSpace(info.HostID)
	if hostIDErr == nil && localHostID != "" && infoHostID != "" && infoHostID != localHostID {
		return nil, info, fmt.Errorf("daemon.json hostId %q does not match local hostId %q in %s", infoHostID, localHostID, m.opts.Paths.DataDir)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(httpURL, "/")+"/healthz", nil)
	if err != nil {
		return nil, info, err
	}

	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, info, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, info, fmt.Errorf("healthz returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var status protocol.HealthStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&status); err != nil {
		return nil, info, fmt.Errorf("decode healthz response: %w", err)
	}

	statusHostID := strings.TrimSpace(status.HostID)
	if hostIDErr == nil && localHostID != "" && statusHostID != "" && statusHostID != localHostID {
		return &status, info, fmt.Errorf("daemon hostId mismatch: /healthz reported %q, expected local hostId %q for %s", statusHostID, localHostID, m.opts.Paths.DataDir)
	}
	if infoHostID != "" && statusHostID != "" && statusHostID != infoHostID {
		return &status, info, fmt.Errorf("daemon hostId mismatch: /healthz reported %q, expected daemon.json hostId %q for %s", statusHostID, infoHostID, m.opts.Paths.DataDir)
	}

	if !status.Ready {
		return &status, info, errors.New("daemon reported ready=false")
	}
	return &status, info, nil
}

// EnsureRunning probes GET /healthz and, if the daemon is not yet running (or
// is an idle stale build when ExpectedBuildID is configured), checks
// daemon.lock, enforces spawn spacing, spawns a detached novad process with
// Setsid and a background reaper goroutine, and polls /healthz until ready.
func (m *DaemonManager) EnsureRunning(ctx context.Context) (*protocol.HealthStatus, error) {
	m.ensureMu.Lock()
	defer m.ensureMu.Unlock()

	readyCtx, cancel := context.WithTimeout(ctx, m.opts.ReadyTimeout)
	defer cancel()

	if status, info, err := m.Probe(ctx); err == nil {
		if !m.shouldRestartStaleDaemon(status, info) {
			if m.verifyDaemonInfoPresent() {
				return status, nil
			}
		} else if stopErr := m.Stop(readyCtx); stopErr != nil {
			// If stopping the stale daemon failed (e.g. permission or transient error),
			// keep using the healthy daemon rather than blocking app launch.
			if status2, _, err2 := m.Probe(ctx); err2 == nil && m.verifyDaemonInfoPresent() {
				return status2, nil
			}
		} else {
			m.waitForLockRelease(readyCtx, 3*time.Second)
		}
	}

	// If another process already holds daemon.lock, wait for it to finish
	// starting up rather than double-spawning.
	if held, _, err := IsLockHeld(m.opts.Paths.DataDir); err == nil && held {
		if status, err := m.waitWhileLockHeld(readyCtx); err == nil {
			return status, nil
		} else if readyCtx.Err() != nil {
			return nil, fmt.Errorf("wait for existing daemon startup: %w", err)
		}
		// Lock was released without becoming ready; proceed to spawn.
	}

	if err := EnsureDataDir(m.opts.Paths); err != nil {
		return nil, err
	}

	var lastErr error
	backoff := m.opts.InitialRetryBackoff

	for attempt := 1; attempt <= m.opts.MaxSpawnAttempts; attempt++ {
		if err := readyCtx.Err(); err != nil {
			return nil, m.wrapStartupError(fmt.Errorf("daemon startup timed out: %w", err))
		}

		// Enforce spawn spacing between spawn attempts.
		if wait := m.remainingSpawnSpacing(); wait > 0 {
			if err := sleepContext(readyCtx, wait); err != nil {
				return nil, m.wrapStartupError(err)
			}
		}

		// Re-check health and lock after waiting.
		if status, info, err := m.Probe(readyCtx); err == nil && !m.shouldRestartStaleDaemon(status, info) && m.verifyDaemonInfoPresent() {
			return status, nil
		}
		if held, _, err := IsLockHeld(m.opts.Paths.DataDir); err == nil && held {
			if status, err := m.waitWhileLockHeld(readyCtx); err == nil {
				return status, nil
			} else if readyCtx.Err() != nil {
				return nil, m.wrapStartupError(err)
			}
		}

		exitCh, pid, err := m.spawnDetached()
		if err != nil {
			lastErr = fmt.Errorf("spawn attempt %d: %w", attempt, err)
			if attempt < m.opts.MaxSpawnAttempts {
				if err := sleepContext(readyCtx, backoff); err != nil {
					return nil, m.wrapStartupError(lastErr)
				}
				backoff = min(backoff*2, m.opts.MaxRetryBackoff)
			}
			continue
		}

		status, waitErr, exitCode, exited := m.pollUntilReadyOrExit(readyCtx, exitCh)
		if waitErr == nil {
			return status, nil
		}

		if exited && exitCode == ExitCodeAlreadyOwned {
			// Another daemon instance won the flock race; wait for that instance.
			if status, err := m.waitWhileLockHeld(readyCtx); err == nil {
				return status, nil
			}
			lastErr = fmt.Errorf("daemon pid %d exited with already-owned (%d) and owner never became ready", pid, exitCode)
		} else {
			lastErr = fmt.Errorf("attempt %d (pid %d): %w", attempt, pid, waitErr)
		}

		if readyCtx.Err() != nil {
			return nil, m.wrapStartupError(lastErr)
		}

		if attempt < m.opts.MaxSpawnAttempts {
			if err := sleepContext(readyCtx, backoff); err != nil {
				return nil, m.wrapStartupError(lastErr)
			}
			backoff = min(backoff*2, m.opts.MaxRetryBackoff)
		}
	}

	if lastErr == nil {
		lastErr = errors.New("daemon failed to become ready")
	}
	return nil, m.wrapStartupError(lastErr)
}

// Bootstrap reads daemon.json and ipc-token from the data directory and returns
// a protocol.BootstrapConfig. If no daemon runs (e.g. during a transient restart
// or after a crash), Bootstrap attempts EnsureRunning once before failing. When
// ManagerOptions.UseWSTicket is true, it also exchanges the bearer token for a
// short-lived ticket via POST /api/ws-ticket.
func (m *DaemonManager) Bootstrap(ctx context.Context) (protocol.BootstrapConfig, error) {
	info, err := ReadDaemonInfo(m.opts.Paths.DataDir)
	if err == nil {
		// A daemon that crashed leaves its daemon.json behind. The lock tells:
		// nobody holds it, so nothing runs, and a slow daemon still has it.
		if held, _, lockErr := IsLockHeld(m.opts.Paths.DataDir); lockErr == nil && !held {
			err = fmt.Errorf("daemon.json is of a daemon that ended: %w", os.ErrNotExist)
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		if _, ensureErr := m.EnsureRunning(ctx); ensureErr != nil {
			return protocol.BootstrapConfig{}, fmt.Errorf("read daemon info: %w (ensure running failed: %v)", err, ensureErr)
		}
		info, err = ReadDaemonInfo(m.opts.Paths.DataDir)
	}
	if err != nil {
		return protocol.BootstrapConfig{}, fmt.Errorf("read daemon info: %w", err)
	}
	token, err := ReadToken(m.opts.Paths.TokenFile)
	if err != nil {
		return protocol.BootstrapConfig{}, fmt.Errorf("read ipc token: %w", err)
	}

	cfg := protocol.BootstrapConfig{
		HTTPURL:         info.HTTPURL,
		WSURL:           info.WSURL,
		SocketPath:      info.SocketPath,
		Token:           token,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: info.ProtocolVersion,
		Daemon:          info.DaemonInfo,
	}

	if m.opts.UseWSTicket {
		ticket, err := m.requestWSTicket(ctx, info.HTTPURL, token)
		if err != nil {
			return protocol.BootstrapConfig{}, fmt.Errorf("mint ws ticket: %w", err)
		}
		cfg.Ticket = ticket
	}
	return cfg, nil
}

// MintWSTicket reads daemon.json + ipc-token and calls POST /api/ws-ticket to
// obtain a short-lived WebSocket authentication ticket.
func (m *DaemonManager) MintWSTicket(ctx context.Context) (string, error) {
	info, err := ReadDaemonInfo(m.opts.Paths.DataDir)
	if err != nil {
		return "", fmt.Errorf("read daemon info: %w", err)
	}
	token, err := ReadToken(m.opts.Paths.TokenFile)
	if err != nil {
		return "", fmt.Errorf("read ipc token: %w", err)
	}
	return m.requestWSTicket(ctx, info.HTTPURL, token)
}

// Stop asks the running daemon to shut down and waits until it has. It signals
// only the process that holds daemon.lock, and only one that didn't agree to
// stop: a daemon that is shutting down in an orderly way gets StopWait for it
// and is never killed.
func (m *DaemonManager) Stop(ctx context.Context) error {
	held, pid, err := m.lockHolder(ctx)
	if err != nil {
		return err
	}
	if !held {
		// No daemon runs, whatever daemon.json says: its PID may be another
		// program's by now. Only a child of ours may still be on its way up.
		m.mu.Lock()
		pid = m.lastPID
		m.mu.Unlock()
		if pid <= 1 {
			return nil
		}
		return m.terminate(ctx, pid, func() bool { return m.isUnreapedChild(pid) })
	}

	agreed := m.requestShutdown(ctx, pid)
	if pid <= 1 || pid == os.Getpid() {
		return nil
	}
	if agreed || m.daemonState(ctx, pid) == daemonStopping {
		if m.waitForExit(ctx, pid, m.opts.StopGrace) {
			return nil
		}
		if m.daemonState(ctx, pid) != daemonReady {
			if m.waitForExit(ctx, pid, m.opts.StopWait) {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("daemon pid %d is still shutting down", pid)
		}
	}
	return m.terminate(ctx, pid, func() bool { return m.holdsLock(pid) })
}

// terminate ends pid with SIGTERM and, after StopGrace, with SIGKILL. Before
// each signal stillOurs says whether the number still means the process meant.
func (m *DaemonManager) terminate(ctx context.Context, pid int, stillOurs func() bool) error {
	for _, step := range []struct {
		sig  syscall.Signal
		wait time.Duration
	}{{syscall.SIGTERM, m.opts.StopGrace}, {syscall.SIGKILL, 2 * time.Second}} {
		if !stillOurs() {
			return nil
		}
		if step.sig == syscall.SIGKILL && m.daemonState(ctx, pid) == daemonStopping {
			// It caught the first signal and is on its way out.
			if m.waitForExit(ctx, pid, m.opts.StopWait) {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("daemon pid %d is still shutting down", pid)
		}
		if err := syscall.Kill(pid, step.sig); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return nil
			}
			return fmt.Errorf("signal daemon pid %d: %w", pid, err)
		}
		if m.waitForExit(ctx, pid, step.wait) {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("daemon pid %d did not exit after SIGKILL", pid)
}

type daemonState int

const (
	daemonUnknown  daemonState = iota // it doesn't answer, or can't be asked
	daemonReady                       // it answers and serves
	daemonStopping                    // it says so, or has closed its listener
)

// daemonState asks the daemon with this PID how it is. daemon.json counts only
// if it is that daemon's.
func (m *DaemonManager) daemonState(ctx context.Context, pid int) daemonState {
	info, httpURL, err := m.discoveryTarget()
	if err != nil || info.PID != pid {
		return daemonUnknown
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(httpURL, "/")+"/healthz", nil)
	if err != nil {
		return daemonUnknown
	}
	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return daemonStopping
		}
		return daemonUnknown
	}
	defer resp.Body.Close()
	var status protocol.HealthStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&status); err != nil {
		return daemonUnknown
	}
	if status.Ready {
		return daemonReady
	}
	return daemonStopping
}

// lockHolder reads who holds daemon.lock. The number is written just after the
// lock is taken, so for a moment it can be missing or that of the last holder.
func (m *DaemonManager) lockHolder(ctx context.Context) (held bool, pid int, err error) {
	for range 20 {
		held, pid, err = IsLockHeld(m.opts.Paths.DataDir)
		if err != nil || !held {
			return held, 0, err
		}
		if pid == os.Getpid() || (pid > 1 && m.holdsLock(pid)) {
			return true, pid, nil
		}
		if err := sleepContext(ctx, 50*time.Millisecond); err != nil {
			return true, 0, err
		}
	}
	return true, 0, fmt.Errorf("daemon.lock in %s is held, but not by the process it names", m.opts.Paths.DataDir)
}

func (m *DaemonManager) holdsLock(pid int) bool {
	return processHasFile(pid, filepath.Join(m.opts.Paths.DataDir, LockFileName))
}

func (m *DaemonManager) isUnreapedChild(pid int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastPID == pid
}

type spawnExit struct {
	err      error
	exitCode int
}

func (m *DaemonManager) spawnDetached() (<-chan spawnExit, int, error) {
	binary := m.opts.BinaryPath
	if binary == "" {
		var err error
		binary, err = os.Executable()
		if err != nil {
			return nil, 0, fmt.Errorf("resolve executable path: %w", err)
		}
	}

	var args []string
	if m.opts.ArgsBuilder != nil {
		args = m.opts.ArgsBuilder(m.opts.Paths)
	} else {
		args = []string{
			"daemon",
			"--data-dir", m.opts.Paths.DataDir,
			"--port", strconv.Itoa(m.opts.Paths.Port),
		}
	}

	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return nil, 0, fmt.Errorf("open %s: %w", os.DevNull, err)
	}
	defer devNull.Close()

	stderrFile, err := m.openStderr()
	if err != nil {
		return nil, 0, fmt.Errorf("open %s: %w", m.stderrPath(), err)
	}
	defer stderrFile.Close()

	cmd := exec.Command(binary, args...)
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = stderrFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if len(m.opts.Env) > 0 {
		cmd.Env = append(os.Environ(), m.opts.Env...)
	}

	if err := cmd.Start(); err != nil {
		return nil, 0, fmt.Errorf("start %s: %w", binary, err)
	}

	pid := cmd.Process.Pid
	m.mu.Lock()
	m.lastSpawn = time.Now()
	m.lastPID = pid
	m.mu.Unlock()

	exitCh := make(chan spawnExit, 1)
	m.reapWG.Add(1)
	go func() {
		defer m.reapWG.Done()
		waitErr := cmd.Wait()
		m.mu.Lock()
		if m.lastPID == pid {
			m.lastPID = 0 // the number may belong to another program from now on
		}
		m.mu.Unlock()
		code := 0
		if waitErr != nil {
			var ee *exec.ExitError
			if errors.As(waitErr, &ee) {
				code = ee.ExitCode()
			} else {
				code = -1
			}
		}
		exitCh <- spawnExit{err: waitErr, exitCode: code}
		close(exitCh)
	}()

	return exitCh, pid, nil
}

func (m *DaemonManager) pollUntilReadyOrExit(ctx context.Context, exitCh <-chan spawnExit) (*protocol.HealthStatus, error, int, bool) {
	ticker := time.NewTicker(m.opts.PollInterval)
	defer ticker.Stop()

	for {
		if status, _, err := m.Probe(ctx); err == nil && m.verifyDaemonInfoPresent() {
			return status, nil, 0, false
		}

		select {
		case res := <-exitCh:
			if res.err != nil {
				return nil, fmt.Errorf("daemon exited early (code %d): %w", res.exitCode, res.err), res.exitCode, true
			}
			return nil, errors.New("daemon exited unexpectedly with status 0"), 0, true
		case <-ctx.Done():
			return nil, ctx.Err(), 0, false
		case <-ticker.C:
		}
	}
}

func (m *DaemonManager) waitWhileLockHeld(ctx context.Context) (*protocol.HealthStatus, error) {
	ticker := time.NewTicker(m.opts.PollInterval)
	defer ticker.Stop()

	for {
		if status, _, err := m.Probe(ctx); err == nil && m.verifyDaemonInfoPresent() {
			return status, nil
		}
		held, _, err := IsLockHeld(m.opts.Paths.DataDir)
		if err == nil && !held {
			return nil, errors.New("daemon lock released before healthz became ready")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *DaemonManager) shouldRestartStaleDaemon(status *protocol.HealthStatus, info DaemonInfo) bool {
	expected := strings.TrimSpace(m.opts.ExpectedBuildID)
	if expected == "" || status == nil {
		return false
	}
	if status.ActiveRuns > 0 {
		return false
	}
	running := strings.TrimSpace(status.BuildID)
	if running == "" {
		running = strings.TrimSpace(info.BuildID)
	}
	return running != expected
}

func (m *DaemonManager) waitForLockRelease(ctx context.Context, limit time.Duration) {
	deadline := time.Now().Add(limit)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		held, _, err := IsLockHeld(m.opts.Paths.DataDir)
		if err != nil || !held {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *DaemonManager) remainingSpawnSpacing() time.Duration {
	m.mu.Lock()
	last := m.lastSpawn
	m.mu.Unlock()
	if last.IsZero() {
		return 0
	}
	elapsed := time.Since(last)
	if elapsed >= m.opts.SpawnSpacing {
		return 0
	}
	return m.opts.SpawnSpacing - elapsed
}

func (m *DaemonManager) verifyDaemonInfoPresent() bool {
	info, err := ReadDaemonInfo(m.opts.Paths.DataDir)
	return err == nil && strings.TrimSpace(info.HTTPURL) != ""
}

func (m *DaemonManager) discoveryTarget() (DaemonInfo, string, error) {
	info, err := ReadDaemonInfo(m.opts.Paths.DataDir)
	if err != nil {
		return DaemonInfo{}, "", fmt.Errorf("read daemon info in %s: %w", m.opts.Paths.DataDir, err)
	}
	httpURL := strings.TrimSpace(info.HTTPURL)
	if httpURL == "" {
		return info, "", fmt.Errorf("daemon.json in %s is missing httpUrl", m.opts.Paths.DataDir)
	}
	return info, httpURL, nil
}

func (m *DaemonManager) requestWSTicket(ctx context.Context, httpURL, token string) (string, error) {
	endpoint := strings.TrimRight(httpURL, "/") + "/api/ws-ticket"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(nil))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("ws-ticket returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var payload struct {
		Ticket string `json:"ticket"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode ws-ticket response: %w", err)
	}
	if strings.TrimSpace(payload.Ticket) == "" {
		return "", errors.New("ws-ticket response contained empty ticket")
	}
	return payload.Ticket, nil
}

// requestShutdown asks the daemon with this PID to stop, and says whether it
// agreed.
func (m *DaemonManager) requestShutdown(ctx context.Context, pid int) bool {
	if m.opts.RequestShutdown != nil {
		ctx, cancel := context.WithTimeout(ctx, min(m.opts.StopGrace, 2*time.Second))
		defer cancel()
		return m.opts.RequestShutdown(ctx) == nil
	}
	info, httpURL, err := m.discoveryTarget()
	if err != nil || info.PID != pid {
		return false
	}
	token, err := ReadToken(m.opts.Paths.TokenFile)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(httpURL, "/")+"/api/shutdown", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	return resp.StatusCode == http.StatusOK
}

// RequestStop asks the running daemon to shut down without waiting for the end.
func (m *DaemonManager) RequestStop(ctx context.Context) error {
	held, pid, err := m.lockHolder(ctx)
	if err != nil || !held {
		return err
	}
	if !m.requestShutdown(ctx, pid) && m.holdsLock(pid) && pid != os.Getpid() {
		return syscall.Kill(pid, syscall.SIGTERM)
	}
	return nil
}

func (m *DaemonManager) waitForExit(ctx context.Context, pid int, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		if !processAlive(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return !processAlive(pid)
		case <-ticker.C:
		}
	}
}

func processAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return !errors.Is(err, syscall.ESRCH)
}

func (m *DaemonManager) wrapStartupError(err error) error {
	tail := strings.TrimSpace(m.StderrTail())
	if tail == "" {
		return err
	}
	return fmt.Errorf("%w (stderr tail: %s)", err, tail)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
