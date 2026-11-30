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
	// DefaultStopGrace is the SIGTERM grace period before SIGKILL escalation.
	DefaultStopGrace = 5 * time.Second
	// StderrTailCapacity is the maximum number of stderr bytes retained for crash diagnostics.
	StderrTailCapacity = 4000
)

// RingBuffer is a thread-safe circular byte buffer that retains the most recent
// cap bytes written to it.
type RingBuffer struct {
	mu  sync.Mutex
	buf []byte
	cap int
}

// NewRingBuffer constructs a RingBuffer with capacity n bytes.
func NewRingBuffer(n int) *RingBuffer {
	if n <= 0 {
		n = StderrTailCapacity
	}
	return &RingBuffer{
		cap: n,
		buf: make([]byte, 0, min(n, 4096)),
	}
}

// Write appends p to the ring buffer, discarding the oldest bytes beyond capacity.
func (r *RingBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if n >= r.cap {
		r.buf = append(r.buf[:0], p[n-r.cap:]...)
		return n, nil
	}
	overflow := len(r.buf) + n - r.cap
	if overflow > 0 {
		copy(r.buf, r.buf[overflow:])
		r.buf = r.buf[:len(r.buf)-overflow]
	}
	r.buf = append(r.buf, p...)
	return n, nil
}

// Bytes returns a copy of the currently buffered tail bytes.
func (r *RingBuffer) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]byte, len(r.buf))
	copy(out, r.buf)
	return out
}

// String returns the currently buffered tail as a string.
func (r *RingBuffer) String() string {
	return string(r.Bytes())
}

// Reset clears the buffered tail.
func (r *RingBuffer) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = r.buf[:0]
}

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

	ensureMu   sync.Mutex
	mu         sync.Mutex
	lastSpawn  time.Time
	lastPID    int
	stderrTail *RingBuffer
	reapWG     sync.WaitGroup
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

	return &DaemonManager{
		opts:       opts,
		stderrTail: NewRingBuffer(StderrTailCapacity),
	}, nil
}

// Paths returns the resolved daemon paths managed by this DaemonManager.
func (m *DaemonManager) Paths() Paths {
	return m.opts.Paths
}

// StderrTail returns up to the last 4,000 bytes of stderr captured from the
// most recently spawned daemon process.
func (m *DaemonManager) StderrTail() string {
	return m.stderrTail.String()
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
// a protocol.BootstrapConfig. If daemon.json is missing (e.g. during a transient
// restart), Bootstrap attempts EnsureRunning once before failing. When
// ManagerOptions.UseWSTicket is true, it also exchanges the bearer token for a
// short-lived ticket via POST /api/ws-ticket.
func (m *DaemonManager) Bootstrap(ctx context.Context) (protocol.BootstrapConfig, error) {
	info, err := ReadDaemonInfo(m.opts.Paths.DataDir)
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

// Stop requests graceful shutdown of the running daemon (via RequestShutdown if
// configured, then SIGTERM -> StopGrace -> SIGKILL).
func (m *DaemonManager) Stop(ctx context.Context) error {
	pid := m.resolveTargetPID()

	if m.opts.RequestShutdown != nil {
		shutCtx, cancel := context.WithTimeout(ctx, min(m.opts.StopGrace, 2*time.Second))
		_ = m.opts.RequestShutdown(shutCtx)
		cancel()
	} else {
		// Best-effort HTTP shutdown hook if the daemon exposes POST /api/shutdown.
		m.tryHTTPShutdown(ctx)
	}

	if pid <= 1 || pid == os.Getpid() {
		return nil
	}

	// Send SIGTERM for graceful drain.
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return fmt.Errorf("send SIGTERM to daemon pid %d: %w", pid, err)
	}

	if exited := m.waitForExit(ctx, pid, m.opts.StopGrace); exited {
		return nil
	}

	// Escalate to SIGKILL after grace period expires.
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("send SIGKILL to daemon pid %d: %w", pid, err)
	}
	if m.waitForExit(ctx, pid, 2*time.Second) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("daemon pid %d did not exit after SIGKILL", pid)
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

	m.stderrTail.Reset()

	cmd := exec.Command(binary, args...)
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = m.stderrTail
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

func (m *DaemonManager) tryHTTPShutdown(ctx context.Context) {
	info, err := ReadDaemonInfo(m.opts.Paths.DataDir)
	if err != nil || info.HTTPURL == "" {
		return
	}
	token, err := ReadToken(m.opts.Paths.TokenFile)
	if err != nil {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(info.HTTPURL, "/")+"/api/shutdown", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := m.opts.HTTPClient.Do(req)
	if err == nil && resp != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
	}
}

func (m *DaemonManager) resolveTargetPID() int {
	if held, pid, err := IsLockHeld(m.opts.Paths.DataDir); err == nil && held && pid > 1 {
		return pid
	}
	if info, err := ReadDaemonInfo(m.opts.Paths.DataDir); err == nil && info.PID > 1 {
		return info.PID
	}
	m.mu.Lock()
	pid := m.lastPID
	m.mu.Unlock()
	return pid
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
	tail := strings.TrimSpace(m.stderrTail.String())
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
