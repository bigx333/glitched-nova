// Package hosts implements Nova's Hub-Proxy multi-host federation layer:
// managed OpenSSH loopback tunnels, Tailscale peer discovery, remote daemon
// lifecycle & RPC/stream proxying, realtime event fan-in, pairing redemption,
// and atomic cross-host thread handoff.
package hosts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultRemoteNovadPort is the standard loopback port for a remote novad instance.
	DefaultRemoteNovadPort = 28480
	// DefaultSSHTunnelReadyTimeout bounds waiting for an ssh -N -L tunnel to bind its local port.
	DefaultSSHTunnelReadyTimeout = 10 * time.Second
	// maxSSHStderrBytes caps diagnostic stderr captured from an ssh subprocess.
	maxSSHStderrBytes = 8 * 1024
)

// TunnelInfo describes an active local-to-remote OpenSSH port-forwarding tunnel.
type TunnelInfo struct {
	HostID          string    `json:"hostId"`
	Target          string    `json:"target"`
	LocalPort       int       `json:"localPort"`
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
func WithSSHArgsBuilder(fn func(localPort int, cfg protocol.HostSSHConfig) []string) SSHTunnelOption {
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
	buildArgs    func(localPort int, cfg protocol.HostSSHConfig) []string
	extraEnv     []string
	readyTimeout time.Duration
	skipTCPWait  bool

	mu      sync.Mutex
	closed  bool
	tunnels map[string]*activeTunnel
}

// NewSSHTunnelManager creates an SSHTunnelManager with sensible defaults.
func NewSSHTunnelManager(opts ...SSHTunnelOption) *SSHTunnelManager {
	m := &SSHTunnelManager{
		sshBin:       "ssh",
		readyTimeout: DefaultSSHTunnelReadyTimeout,
		tunnels:      make(map[string]*activeTunnel),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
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
// 127.0.0.1:<localPort> -> 127.0.0.1:<remotePort> on cfg.Target.
func BuildSSHArgs(localPort int, cfg protocol.HostSSHConfig) []string {
	remotePort := cfg.RemotePort
	if remotePort <= 0 {
		remotePort = DefaultRemoteNovadPort
	}
	args := []string{
		"-N",
		"-T",
		"-o", "BatchMode=yes",
		"-o", "ExitOnForwardFailure=yes",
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
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", localPort, remotePort),
		"--",
		strings.TrimSpace(cfg.Target),
	)
	return args
}

// Open establishes (or reuses an existing live) SSH loopback tunnel for hostID.
// Disconnecting the tunnel kills only the local ssh process and leaves the remote
// novad untouched (KeepRemoteAlive defaults to true).
func (m *SSHTunnelManager) Open(ctx context.Context, hostID string, cfg protocol.HostSSHConfig) (TunnelInfo, error) {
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
	cfg.Target = strings.TrimSpace(cfg.Target)
	cfg.IdentityFile = strings.TrimSpace(cfg.IdentityFile)
	if cfg.RemotePort <= 0 {
		cfg.RemotePort = DefaultRemoteNovadPort
	}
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
	if existing, ok := m.tunnels[hostID]; ok {
		if existing.isAlive() && sameSSHConfig(existing.cfg, cfg) {
			info := existing.info
			m.mu.Unlock()
			return info, nil
		}
		delete(m.tunnels, hostID)
		m.mu.Unlock()
		_ = existing.stop()
	} else {
		m.mu.Unlock()
	}

	localPort, err := allocateLoopbackPort()
	if err != nil {
		return TunnelInfo{}, fmt.Errorf("ssh tunnel: allocate local port: %w", err)
	}

	var args []string
	if m.buildArgs != nil {
		args = m.buildArgs(localPort, cfg)
	} else {
		args = BuildSSHArgs(localPort, cfg)
	}

	cmd := exec.Command(m.sshBin, args...)
	if len(m.extraEnv) > 0 {
		cmd.Env = append(cmd.Environ(), m.extraEnv...)
	}
	stderrBuf := newCappedBuffer(maxSSHStderrBytes)
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		return TunnelInfo{}, fmt.Errorf("ssh tunnel: start %s: %w", m.sshBin, err)
	}

	at := &activeTunnel{
		info: TunnelInfo{
			HostID:          hostID,
			Target:          cfg.Target,
			LocalPort:       localPort,
			RemotePort:      cfg.RemotePort,
			HTTPURL:         fmt.Sprintf("http://127.0.0.1:%d", localPort),
			WSURL:           fmt.Sprintf("ws://127.0.0.1:%d/ws", localPort),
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
		close(at.doneCh)
	}()

	if !m.skipTCPWait {
		if err := waitForTunnelReady(ctx, localPort, m.readyTimeout, at.doneCh, stderrBuf, &at.waitErr); err != nil {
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
	return firstErr
}

func sameSSHConfig(a, b protocol.HostSSHConfig) bool {
	return strings.TrimSpace(a.Target) == strings.TrimSpace(b.Target) &&
		a.Port == b.Port &&
		strings.TrimSpace(a.IdentityFile) == strings.TrimSpace(b.IdentityFile) &&
		a.RemotePort == b.RemotePort
}

func allocateLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 {
		return 0, errors.New("failed to obtain ephemeral TCP port")
	}
	return tcpAddr.Port, nil
}

func waitForTunnelReady(ctx context.Context, localPort int, timeout time.Duration, doneCh <-chan struct{}, stderrBuf *cappedBuffer, waitErr *error) error {
	if timeout <= 0 {
		timeout = DefaultSSHTunnelReadyTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	addr := fmt.Sprintf("127.0.0.1:%d", localPort)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	dialer := &net.Dialer{Timeout: 150 * time.Millisecond}
	for {
		select {
		case <-doneCh:
			msg := strings.TrimSpace(stderrBuf.String())
			if msg != "" {
				return fmt.Errorf("ssh exited before forward became ready: %s", msg)
			}
			if waitErr != nil && *waitErr != nil {
				return fmt.Errorf("ssh exited before forward became ready: %w", *waitErr)
			}
			return errors.New("ssh exited before forward became ready")
		case <-waitCtx.Done():
			msg := strings.TrimSpace(stderrBuf.String())
			if msg != "" {
				return fmt.Errorf("timed out waiting for local forward on %s (%s): %w", addr, msg, waitCtx.Err())
			}
			return fmt.Errorf("timed out waiting for local forward on %s: %w", addr, waitCtx.Err())
		case <-ticker.C:
			conn, err := dialer.DialContext(waitCtx, "tcp", addr)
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
