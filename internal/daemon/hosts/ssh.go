// Package hosts implements Nova's Hub-Proxy multi-host federation layer:
// managed OpenSSH loopback tunnels, Tailscale peer discovery, remote daemon
// lifecycle & RPC/stream proxying, realtime event fan-in, pairing redemption,
// and atomic cross-host thread handoff.
package hosts

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/unixpeer"
)

const (
	// DefaultRemoteNovadPort is the standard loopback port for a remote novad instance.
	DefaultRemoteNovadPort = 28480
	// DefaultSSHTunnelReadyTimeout bounds waiting for an ssh -N -L tunnel to bind its local socket.
	DefaultSSHTunnelReadyTimeout = 10 * time.Second
	// maxSSHStderrBytes caps diagnostic stderr captured from an ssh subprocess.
	maxSSHStderrBytes = 8 * 1024
)

// TunnelInfo describes an active local-to-remote OpenSSH port-forwarding tunnel.
// Only the manager's HTTP client reaches its URLs.
type TunnelInfo struct {
	HostID          string    `json:"hostId"`
	Target          string    `json:"target"`
	Socket          string    `json:"socket"`
	RemotePort      int       `json:"remotePort"`
	HTTPURL         string    `json:"httpUrl"`
	WSURL           string    `json:"wsUrl"`
	KeepRemoteAlive bool      `json:"keepRemoteAlive"`
	PID             int       `json:"pid,omitempty"`
	StartedAt       time.Time `json:"startedAt"`
}

// SSHTunnelOption configures an SSHTunnelManager.
type SSHTunnelOption func(*SSHTunnelManager)

// WithSSHBinary overrides the ssh executable path (defaults to "ssh").
func WithSSHBinary(bin string) SSHTunnelOption {
	return func(m *SSHTunnelManager) {
		if strings.TrimSpace(bin) != "" {
			m.sshBin = strings.TrimSpace(bin)
		}
	}
}

// WithSSHArgsBuilder overrides argument construction for deterministic tests
// without requiring a live OpenSSH server.
func WithSSHArgsBuilder(fn func(socket string, cfg protocol.HostSSHConfig) []string) SSHTunnelOption {
	return func(m *SSHTunnelManager) {
		m.buildArgs = fn
	}
}

// WithSSHEnv sets extra environment variables for spawned tunnel subprocesses.
func WithSSHEnv(env []string) SSHTunnelOption {
	return func(m *SSHTunnelManager) {
		m.extraEnv = append([]string(nil), env...)
	}
}

// WithSSHReadyTimeout overrides the startup readiness timeout for opening a tunnel.
func WithSSHReadyTimeout(d time.Duration) SSHTunnelOption {
	return func(m *SSHTunnelManager) {
		if d > 0 {
			m.readyTimeout = d
		}
	}
}

// WithSkipTCPReadyCheck disables waiting for 127.0.0.1:<localPort> TCP readiness
// after spawning the tunnel command (useful for mock subprocesses that do not bind a socket).
func WithSkipTCPReadyCheck(skip bool) SSHTunnelOption {
	return func(m *SSHTunnelManager) {
		m.skipTCPWait = skip
	}
}

type activeTunnel struct {
	info    TunnelInfo
	cfg     protocol.HostSSHConfig
	cmd     *exec.Cmd
	stderr  *cappedBuffer
	doneCh  chan struct{}
	waitErr error
	mu      sync.Mutex
	stopped bool
}

func (t *activeTunnel) isAlive() bool {
	select {
	case <-t.doneCh:
		return false
	default:
		return true
	}
}

func (t *activeTunnel) stop() error {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		<-t.doneCh
		return nil
	}
	t.stopped = true
	proc := t.cmd.Process
	t.mu.Unlock()

	if proc != nil {
		// Graceful SIGTERM first so ssh exits cleanly; never touches remote novad.
		_ = proc.Signal(syscall.SIGTERM)
		select {
		case <-t.doneCh:
			return nil
		case <-time.After(1500 * time.Millisecond):
			_ = proc.Kill()
		}
	}
	<-t.doneCh
	return nil
}

// SSHTunnelManager manages local `ssh -N -L` loopback tunnels to remote novad instances.
// It inherits ~/.ssh/config and ssh-agent from the user's environment and never terminates
// remote daemons on disconnect (respecting KeepRemoteAlive).
type SSHTunnelManager struct {
	sshBin       string
	buildArgs    func(socket string, cfg protocol.HostSSHConfig) []string
	extraEnv     []string
	readyTimeout time.Duration
	skipTCPWait  bool

	mu           sync.Mutex
	closed       bool
	ctx          context.Context // until Close
	cancel       context.CancelFunc
	busy         sync.WaitGroup // Close waits for these
	tunnels      map[string]*activeTunnel
	failed       map[protocol.HostSSHConfig]sshFailure // ssh itself, shared with probes
	peerFailures map[string]sshPeerFailure             // novad, one address per host
	now          func() time.Time
}

// NewSSHTunnelManager creates an SSHTunnelManager with sensible defaults.
func NewSSHTunnelManager(opts ...SSHTunnelOption) *SSHTunnelManager {
	m := &SSHTunnelManager{
		sshBin:       "ssh",
		readyTimeout: DefaultSSHTunnelReadyTimeout,
		tunnels:      make(map[string]*activeTunnel),
		failed:       make(map[protocol.HostSSHConfig]sshFailure),
		peerFailures: make(map[string]sshPeerFailure),
		now:          time.Now,
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

type sshPeerFailure struct {
	cfg protocol.HostSSHConfig
	sshFailure
}

// sshFailure has Unasked callers wait, as each ssh can ask the user for a key:
// after a refused login until somebody asks, else for a pause that doubles.
type sshFailure struct {
	err     error
	refused bool // the login
	pause   time.Duration
	until   time.Time
}

type unaskedKey struct{}

// Unasked marks what the hub does by itself, again and again, with a machine.
func Unasked(ctx context.Context) context.Context {
	return context.WithValue(ctx, unaskedKey{}, true)
}

// connectPause checks both pauses before the hub announces a new attempt.
// Neither keeps it from using a tunnel that is already open.
func (m *SSHTunnelManager) connectPause(ctx context.Context, host protocol.Host) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at := m.tunnels[host.ID]; at != nil && at.isAlive() {
		return nil
	}
	if err := m.pausing(ctx, m.failed[*host.SSH]); err != nil {
		return unreached(host, err)
	}
	return m.pausing(ctx, m.peerFailure(host.ID, host.SSH))
}

// A connection can finish after an edit. Check the address both on the edit
// and when using the pause. A removed host has no address. Needs mu.
func (m *SSHTunnelManager) peerFailure(id string, cfg *protocol.HostSSHConfig) sshFailure {
	f := m.peerFailures[id]
	if cfg == nil || f.cfg != *cfg {
		delete(m.peerFailures, id)
		return sshFailure{}
	}
	return f.sshFailure
}

func (m *SSHTunnelManager) peerChanged(id string, cfg *protocol.HostSSHConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.peerFailure(id, cfg)
}

func (m *SSHTunnelManager) triedPeer(ctx context.Context, id string, cfg *protocol.HostSSHConfig, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		delete(m.peerFailures, id)
		return
	}
	prev := m.peerFailure(id, cfg)
	m.peerFailures[id] = sshPeerFailure{*cfg, m.failure(ctx, prev, err)}
}

// pausing returns the last failure if the caller has to wait after it.
// It needs mu.
func (m *SSHTunnelManager) pausing(ctx context.Context, f sshFailure) error {
	if ctx.Value(unaskedKey{}) != nil && (f.refused || m.now().Before(f.until)) {
		return f.err
	}
	return nil
}

// tried notes how the attempt went, and what ssh said.
func (m *SSHTunnelManager) tried(ctx context.Context, cfg protocol.HostSSHConfig, err error, said string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		delete(m.failed, cfg)
		return
	}
	f := m.failure(ctx, m.failed[cfg], err)
	f.refused = strings.Contains(said, "Permission denied (") || strings.Contains(said, "Too many authentication failures")
	m.failed[cfg] = f
}

func (m *SSHTunnelManager) failure(ctx context.Context, prev sshFailure, err error) sshFailure {
	pause := 10 * time.Second
	if ctx.Value(unaskedKey{}) != nil {
		pause = min(max(pause, 2*prev.pause), 5*time.Minute)
	}
	return sshFailure{err: err, pause: pause, until: m.now().Add(pause)}
}

var ErrInvalidSSHConfig = errors.New("hosts: invalid ssh config")

// ValidateSSHConfig validates OpenSSH connection parameters against option
// injection, control characters, and out-of-range TCP ports.
func ValidateSSHConfig(cfg protocol.HostSSHConfig) error {
	if strings.ContainsAny(cfg.Target, "\r\n\x00") {
		return fmt.Errorf("%w: target contains control characters", ErrInvalidSSHConfig)
	}
	target := strings.TrimSpace(cfg.Target)
	if target == "" {
		return fmt.Errorf("%w: target is required", ErrInvalidSSHConfig)
	}
	if strings.HasPrefix(target, "-") {
		return fmt.Errorf("%w: target must not start with '-'", ErrInvalidSSHConfig)
	}
	if strings.ContainsAny(target, " \t") {
		return fmt.Errorf("%w: target must not contain whitespace", ErrInvalidSSHConfig)
	}
	if strings.ContainsAny(cfg.IdentityFile, "\r\n\x00") {
		return fmt.Errorf("%w: identityFile contains control characters", ErrInvalidSSHConfig)
	}
	if idFile := strings.TrimSpace(cfg.IdentityFile); idFile != "" && strings.HasPrefix(idFile, "-") {
		return fmt.Errorf("%w: identityFile must not start with '-'", ErrInvalidSSHConfig)
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		return fmt.Errorf("%w: port %d out of range", ErrInvalidSSHConfig, cfg.Port)
	}
	if cfg.RemotePort < 0 || cfg.RemotePort > 65535 {
		return fmt.Errorf("%w: remotePort %d out of range", ErrInvalidSSHConfig, cfg.RemotePort)
	}
	return nil
}

// BuildSSHArgs constructs the standard OpenSSH arguments for forwarding
// the local socket -> 127.0.0.1:<remotePort> on cfg.Target. A master process of
// the user's would keep the forward when this one ends, and a forward in their
// config that fails, as its port is taken, is no reason to end.
func BuildSSHArgs(socket string, cfg protocol.HostSSHConfig) []string {
	remotePort := cfg.RemotePort
	if remotePort <= 0 {
		remotePort = DefaultRemoteNovadPort
	}
	args := []string{
		"-N",
		"-T",
		"-o", "BatchMode=yes",
		"-o", "ExitOnForwardFailure=no",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
	}
	if cfg.Port > 0 {
		args = append(args, "-p", strconv.Itoa(cfg.Port))
	}
	if idFile := strings.TrimSpace(cfg.IdentityFile); idFile != "" {
		args = append(args, "-i", idFile)
	}
	args = append(args,
		"-L", fmt.Sprintf("%s:127.0.0.1:%d", socket, remotePort),
		"--",
		strings.TrimSpace(cfg.Target),
	)
	return args
}

func withSSHDefaults(cfg protocol.HostSSHConfig) protocol.HostSSHConfig {
	cfg.Target = strings.TrimSpace(cfg.Target)
	cfg.IdentityFile = strings.TrimSpace(cfg.IdentityFile)
	if cfg.RemotePort <= 0 {
		cfg.RemotePort = DefaultRemoteNovadPort
	}
	return cfg
}

// leadsTo reports whether httpURL is the end of an open tunnel for cfg. After a
// change of a machine's record, its tunnel is still the one from before.
func (m *SSHTunnelManager) leadsTo(httpURL string, cfg protocol.HostSSHConfig) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, at := range m.tunnels {
		if at.info.HTTPURL == httpURL {
			return sameSSHConfig(at.cfg, withSSHDefaults(cfg))
		}
	}
	return false
}

// Open establishes (or reuses an existing live) SSH loopback tunnel for hostID.
// Disconnecting the tunnel kills only the local ssh process and leaves the remote
// novad untouched (KeepRemoteAlive defaults to true).
func (m *SSHTunnelManager) Open(ctx context.Context, hostID string, cfg protocol.HostSSHConfig) (_ TunnelInfo, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return TunnelInfo{}, errors.New("ssh tunnel: hostID is required")
	}
	if err := ValidateSSHConfig(cfg); err != nil {
		return TunnelInfo{}, err
	}
	asGiven := cfg
	cfg = withSSHDefaults(cfg)
	// Default KeepRemoteAlive is always preserved; disconnecting a tunnel never kills remote novad.
	keepRemoteAlive := true
	if cfg.KeepRemoteAlive {
		keepRemoteAlive = true
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return TunnelInfo{}, errors.New("ssh tunnel manager closed")
	}
	m.busy.Add(1)
	defer m.busy.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(m.ctx, cancel)()
	existing, ok := m.tunnels[hostID]
	if ok {
		if _, gone := os.Stat(existing.info.Socket); gone == nil && existing.isAlive() && sameSSHConfig(existing.cfg, cfg) {
			info := existing.info
			m.mu.Unlock()
			return info, nil
		}
	}
	if err := m.pausing(ctx, m.failed[asGiven]); err != nil {
		m.mu.Unlock()
		return TunnelInfo{}, err
	}
	if ok {
		delete(m.tunnels, hostID)
		m.mu.Unlock()
		_ = existing.stop()
	} else {
		m.mu.Unlock()
	}

	stderrBuf := newCappedBuffer(maxSSHStderrBytes)
	defer func() { m.tried(ctx, asGiven, err, stderrBuf.String()) }()
	socket, host, err := newSocket(cfg.Target)
	if err != nil {
		return TunnelInfo{}, fmt.Errorf("ssh tunnel: make a local socket: %w", err)
	}

	var args []string
	if m.buildArgs != nil {
		args = m.buildArgs(socket, cfg)
	} else {
		args = BuildSSHArgs(socket, cfg)
	}

	cmd := exec.Command(m.sshBin, args...)
	if len(m.extraEnv) > 0 {
		cmd.Env = append(cmd.Environ(), m.extraEnv...)
	}
	cmd.Stderr = stderrBuf

	cmd.WaitDelay = time.Second // A child of ssh can hold on to stderr.

	if err := cmd.Start(); err != nil {
		removeSocket(socket)
		return TunnelInfo{}, fmt.Errorf("ssh tunnel: start %s: %w", m.sshBin, err)
	}

	at := &activeTunnel{
		info: TunnelInfo{
			HostID:          hostID,
			Target:          cfg.Target,
			Socket:          socket,
			RemotePort:      cfg.RemotePort,
			HTTPURL:         "http://" + host,
			WSURL:           "ws://" + host + "/ws",
			KeepRemoteAlive: keepRemoteAlive,
			PID:             cmd.Process.Pid,
			StartedAt:       time.Now().UTC(),
		},
		cfg:    cfg,
		cmd:    cmd,
		stderr: stderrBuf,
		doneCh: make(chan struct{}),
	}

	go func() {
		at.waitErr = cmd.Wait()
		removeSocket(socket) // ssh leaves it.
		close(at.doneCh)
	}()

	if !m.skipTCPWait {
		if err := waitForTunnelReady(ctx, socket, m.readyTimeout, at.doneCh, stderrBuf, &at.waitErr); err != nil {
			_ = at.stop()
			return TunnelInfo{}, fmt.Errorf("ssh tunnel to %s failed: %w", cfg.Target, err)
		}
	} else {
		// Briefly check for immediate crash when TCP readiness is skipped in tests.
		select {
		case <-at.doneCh:
			msg := strings.TrimSpace(stderrBuf.String())
			if msg != "" {
				return TunnelInfo{}, fmt.Errorf("ssh tunnel exited immediately: %s", msg)
			}
			return TunnelInfo{}, fmt.Errorf("ssh tunnel exited immediately: %w", at.waitErr)
		case <-time.After(30 * time.Millisecond):
		case <-ctx.Done():
			_ = at.stop()
			return TunnelInfo{}, ctx.Err()
		}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = at.stop()
		return TunnelInfo{}, errors.New("ssh tunnel manager closed")
	}
	if prev, ok := m.tunnels[hostID]; ok {
		delete(m.tunnels, hostID)
		m.tunnels[hostID] = at
		m.mu.Unlock()
		_ = prev.stop()
		return at.info, nil
	}
	m.tunnels[hostID] = at
	m.mu.Unlock()

	return at.info, nil
}

// Get returns the active TunnelInfo for hostID if a live tunnel exists.
func (m *SSHTunnelManager) Get(hostID string) (TunnelInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.tunnels[strings.TrimSpace(hostID)]
	if !ok || !at.isAlive() {
		return TunnelInfo{}, false
	}
	return at.info, true
}

// ActiveCount returns the number of currently live SSH tunnels.
func (m *SSHTunnelManager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for id, at := range m.tunnels {
		if at.isAlive() {
			n++
		} else {
			delete(m.tunnels, id)
		}
	}
	return n
}

// Disconnect terminates the local SSH tunnel subprocess for hostID without
// affecting the remote novad daemon (KeepRemoteAlive is always respected).
func (m *SSHTunnelManager) Disconnect(hostID string) error {
	hostID = strings.TrimSpace(hostID)
	m.mu.Lock()
	at, ok := m.tunnels[hostID]
	if ok {
		delete(m.tunnels, hostID)
		m.busy.Add(1)
		defer m.busy.Done()
	}
	m.mu.Unlock()
	if !ok {
		return nil
	}
	return at.stop()
}

// Close terminates all active local SSH tunnel subprocesses cleanly.
func (m *SSHTunnelManager) Close() error {
	m.mu.Lock()
	m.closed = true
	m.cancel()
	list := make([]*activeTunnel, 0, len(m.tunnels))
	for id, at := range m.tunnels {
		list = append(list, at)
		delete(m.tunnels, id)
	}
	m.mu.Unlock()

	var firstErr error
	for _, at := range list {
		if err := at.stop(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	m.busy.Wait()
	return firstErr
}

func sameSSHConfig(a, b protocol.HostSSHConfig) bool {
	return strings.TrimSpace(a.Target) == strings.TrimSpace(b.Target) &&
		a.Port == b.Port &&
		strings.TrimSpace(a.IdentityFile) == strings.TrimSpace(b.IdentityFile) &&
		a.RemotePort == b.RemotePort
}

// newSocket returns the path for the socket of a new tunnel to target, in a
// folder of its own, and the tunnel's address. Neither is ever used again, so what
// was meant for a tunnel that has ended can't get to another one.
func newSocket(target string) (path, host string, err error) {
	// Not in $TMPDIR: a socket's path has at most 103 bytes on macOS, ssh reads
	// some characters in it, and others could replace the folder there.
	dir, err := os.MkdirTemp("/tmp", "nova-ssh-")
	id := strings.ToLower(rand.Text())
	return filepath.Join(dir, id), id + "." + client.SSHAddress(target), err
}

func removeSocket(path string) {
	_ = os.Remove(path)
	_ = os.Remove(filepath.Dir(path))
}

// roundTripper sends what is for a tunnel's address through its socket, without
// DNS and proxies, and the rest through base.
func (m *SSHTunnelManager) roundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return tunnelRoundTripper{base: base, tunnels: &http.Transport{
		IdleConnTimeout: 90 * time.Second,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			socket := ""
			m.mu.Lock()
			for _, at := range m.tunnels {
				if strings.EqualFold(at.info.HTTPURL, "http://"+host) && at.isAlive() {
					socket = at.info.Socket
				}
			}
			m.mu.Unlock()
			if socket != "" {
				conn, err := new(net.Dialer).DialContext(ctx, "unix", socket)
				if err == nil && unixpeer.SameUser(conn) == nil {
					return conn, nil
				} else if err == nil { // Somebody took the path after a cleanup of /tmp.
					_ = conn.Close()
				} else if ctx.Err() != nil {
					return nil, err
				}
			}
			return nil, errors.New("the ssh tunnel has ended")
		},
	}}
}

type tunnelRoundTripper struct {
	base    http.RoundTripper
	tunnels *http.Transport
}

func (t tunnelRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if client.IsSSHAddress(req.URL.Hostname()) {
		return t.tunnels.RoundTrip(req)
	}
	return t.base.RoundTrip(req)
}

func waitForTunnelReady(ctx context.Context, socket string, timeout time.Duration, doneCh <-chan struct{}, stderrBuf *cappedBuffer, waitErr *error) error {
	if timeout <= 0 {
		timeout = DefaultSSHTunnelReadyTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	dialer := &net.Dialer{Timeout: 150 * time.Millisecond}
	for {
		select {
		case <-doneCh:
			msg := strings.ReplaceAll(strings.TrimSpace(stderrBuf.String()), socket, "the local socket")
			if msg != "" {
				return fmt.Errorf("ssh exited before forward became ready: %s", msg)
			}
			if waitErr != nil && *waitErr != nil {
				return fmt.Errorf("ssh exited before forward became ready: %w", *waitErr)
			}
			return errors.New("ssh exited before forward became ready")
		case <-waitCtx.Done():
			msg := strings.ReplaceAll(strings.TrimSpace(stderrBuf.String()), socket, "the local socket")
			if msg != "" {
				return fmt.Errorf("timed out waiting for the local socket (%s): %w", msg, waitCtx.Err())
			}
			return fmt.Errorf("timed out waiting for the local socket: %w", waitCtx.Err())
		case <-ticker.C:
			conn, err := dialer.DialContext(waitCtx, "unix", socket)
			if err == nil {
				_ = conn.Close()
				return nil
			}
		}
	}
}

type cappedBuffer struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func newCappedBuffer(max int) *cappedBuffer {
	return &cappedBuffer{max: max}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
