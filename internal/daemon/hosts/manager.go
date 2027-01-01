package hosts

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	// LocalHostIDAlias is the canonical synthesized host ID for the local daemon.
	LocalHostIDAlias = "local"
	// defaultProbeTimeout bounds unauthenticated /healthz and TestHost probes.
	defaultProbeTimeout = 8 * time.Second
	// defaultPeerSilence leaves a busy machine time: novad only has to get a moment
	// of computing in it.
	defaultPeerSilence = 45 * time.Second
	// peerSessionReadyTimeout bounds how long Connect waits for PeerSession.
	peerSessionReadyTimeout = 5 * time.Second
)

var (
	// ErrHostNotFound indicates the requested host does not exist.
	ErrHostNotFound = errors.New("hosts: host not found")
	// ErrHostIdentityMismatch indicates a remote /healthz advertised a different hostId
	// than the pinned host identity; credentials are withheld to prevent token leakage.
	ErrHostIdentityMismatch = errors.New("hosts: remote host identity mismatch")
	// ErrTLSDowngrade indicates an https/wss-pinned host attempted to connect over plaintext http/ws.
	ErrTLSDowngrade = client.ErrHubTLSDowngrade
	// ErrLocalHost indicates an operation requires a remote host rather than the local daemon.
	ErrLocalHost = errors.New("hosts: target is the local host")
	// ErrHostDisabled indicates a remote host is disabled and cannot be connected.
	ErrHostDisabled = errors.New("hosts: host is disabled")
	// ErrTokenRefused indicates a sandbox that takes neither its saved token nor the new one.
	ErrTokenRefused = errors.New("hosts: the sandbox refused the hub's tokens; put it to sleep and wake it to repair this")
	// ErrNotProven indicates a machine that could not prove that it knows its login, and got none.
	ErrNotProven = lifecycle.ErrNotProven
	// errMachineForgot is ErrTokenRefused for a machine that isn't a sandbox.
	errMachineForgot = errors.New("hosts: the machine doesn't accept the hub's login any more; remove it and pair it again")
	// errMoved indicates a peer whose login would go to a server that may be another machine.
	errMoved = errors.New("hosts: the machine's address or headers changed, and the hub can't tell whether it is still the same machine; connect to it again if it is")
	// ErrHostChanged indicates a machine that was given another address or login while
	// a dial asked who is there. A new login may not go to the address from before.
	ErrHostChanged = errors.New("hosts: the machine's address or login was changed while the hub connected; connect to it again")
	// errOnlyLooked ends a change of a record without one.
	errOnlyLooked = errors.New("hosts: nothing to save")
	// ErrManagerClosed indicates the Manager has been closed.
	ErrManagerClosed = errors.New("hosts: manager closed")
)

// Config configures a multi-host federation Manager.
// Dependencies on sandbox lifecycle and secret storage are injected via callbacks
// so internal/daemon/hosts has zero circular dependencies on sandbox or server.
type Config struct {
	LocalHostID    string
	LocalHostName  string
	Version        string
	BuildID        string
	Store          *store.Store
	LocalGit       *git.Runner
	LocalWorktrees *git.WorktreeManager
	EventSink      func(protocol.RealtimeEvent)
	// EventsMissed is called when a host left out events of its stream, once
	// new ones arrive again.
	EventsMissed   func(hostID string)
	SecretLookup   func(hostID string) (string, map[string]string, string, error)
	// SecretSave, SecretSaveToken and SecretDelete run under a lock, and in an
	// update under the store's too. They must not call the store or the manager.
	SecretSave     func(hostID string, token string, extraHeaders map[string]string, tokenHeader string) error
	// SecretSaveToken changes the token and keeps the headers saved with it. undo
	// brings the old one back, unless a token was saved since, and says whether it
	// did. It has to be there if SecretSave is.
	SecretSaveToken func(hostID, token string) (undo func() (bool, error), err error)
	SecretDelete   func(hostID string) error
	// Logins returns the token of a host, the one that is to replace it, if any, and
	// whether the host gets neither without a proof that it knows one. LoginProven
	// notes such a proof for token. They have to be there if SecretSave is.
	Logins      func(hostID string) (saved, next string, proves bool, err error)
	LoginProven func(hostID, token string) error
	// SettleToken returns which of saved and next a novad takes that is too old for a
	// proof. It runs still right before it sends one, and once more to note the answer
	// in then, under the lock of the host's record. An error of still ends it.
	SettleToken func(ctx context.Context, hostID string, at protocol.BootstrapConfig, saved, next string, still func(then func() error) error) (string, error)
	// SandboxWaker returns what the wake changes in the host's record. The rest
	// can have changed while it took its time.
	SandboxWaker   func(ctx context.Context, host protocol.Host) (func(*protocol.Host), error)
	// SandboxFailure returns what the apps show for a sandbox that could not be
	// woken or reached, instead of the error.
	SandboxFailure func(err error) string
	// NotReached is told that a call of method didn't reach a machine, and returns
	// what the caller gets instead of err. Optional.
	NotReached func(ctx context.Context, hostID, method string, err error) error
	// HostDeleted returns an error for a machine that no longer exists.
	HostDeleted     func(hostID string) error
	// AskedWakes reports whether a request to a machine that should be running would
	// wake it, as it has paused by itself. With an error nobody may send one. asked
	// means that the user wants something there, which need not wait until the provider
	// answers again. Optional.
	AskedWakes func(ctx context.Context, host protocol.Host, asked bool) (bool, error)
	OnProxyActivity func(hostID, method string)
	// EnterHost admits non-passive calls. Call leave even on a failed
	// connection, and only after a sent call has returned.
	EnterHost func(ctx context.Context, hostID, method string) (leave func(), err error)
	HTTPClient      *http.Client
	SSHTunnels     *SSHTunnelManager
	ProbeTimeout   time.Duration
	// PeerSilence is how long a machine gives no sign of life before the hub gives up
	// its connection (default 45s).
	PeerSilence time.Duration
	LocalStatus    func() (activeRuns int, activeTerminals int, capabilities []string)
	// PeerSession runs alongside each peer connection until ctx ends. Connect
	// waits, up to peerSessionReadyTimeout, for it to call ready or return, so
	// that work started on the peer right after Connect can rely on it. What it
	// gives to problem is the host's LastError until it gives "".
	PeerSession func(ctx context.Context, host protocol.Host, cli *client.Client, ready func(), problem func(string))
}

type storedSecret struct {
	token        string
	extraHeaders map[string]string
	tokenHeader  string
}

// peerIsSilent is what the apps show for a machine whose connection ended that way.
const peerIsSilent = "Nova on this machine isn't answering. It may be stuck or cut off. The hub keeps trying to reach it."

type peerConn struct {
	hostID      string
	client      *client.Client
	first       protocol.BootstrapConfig // how it connected
	known       bool                     // the machine said who it is
	requested   atomic.Bool              // the next redial is not Unasked
	cancel      context.CancelFunc
	reconnectCh chan struct{}
	wg          sync.WaitGroup

	mu              sync.RWMutex
	status          protocol.HostStatus
	latencyMs       int64
	lastError       string
	silent          bool   // the connection ended by Config.PeerSilence, and isn't back
	problem         string // of the peer session
	lastSeenAt      *time.Time
	activeRuns      int
	activeTerminals int
}

// Manager coordinates multi-host peer connections, SSH tunnels, sandbox auto-wake,
// RPC/stream proxying, realtime event fan-in, and pairing redemption for the Hub daemon.
type Manager struct {
	cfg           Config
	localHostID   string
	localHostName string
	hostname      string
	httpClient    *http.Client
	sshTunnels    *SSHTunnelManager
	ownsTunnels   bool
	probeTimeout  time.Duration

	mu              sync.RWMutex
	closed          bool
	peers           map[string]*peerConn
	activeRPCs      map[string]int
	secretsMu       sync.Mutex // held while the hub's file is written too; may be taken while mu or the store's write lock is held
	secrets         map[string]storedSecret
	pinnedHostIDs   map[string]string
	unpinnedAutoIDs map[string]bool
	memHosts        map[string]protocol.Host // fallback only when cfg.Store == nil
	projectIDs      sync.Map                 // host ID to *projectIDs

	hostLocksMu sync.Mutex
	hostLocks   map[string]chan struct{} // holds one value while locked
}

// NewManager constructs a multi-host federation Manager.
func NewManager(cfg Config) (*Manager, error) {
	if cfg.SecretSave != nil && cfg.SecretSaveToken == nil {
		return nil, errors.New("hosts: SecretSave needs SecretSaveToken")
	}
	if cfg.SecretSave != nil && (cfg.Logins == nil || cfg.LoginProven == nil) {
		return nil, errors.New("hosts: SecretSave needs Logins and LoginProven")
	}
	hostname, _ := os.Hostname()
	localID := strings.TrimSpace(cfg.LocalHostID)
	if localID == "" {
		localID = LocalHostIDAlias
	}
	localName := strings.TrimSpace(cfg.LocalHostName)
	if localName == "" {
		if hostname != "" {
			localName = hostname
		} else {
			localName = "This Machine"
		}
	}
	httpCli := cfg.HTTPClient
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 15 * time.Second}
	}
	tunnels := cfg.SSHTunnels
	ownsTunnels := false
	if tunnels == nil {
		tunnels = NewSSHTunnelManager()
		ownsTunnels = true
	}
	reach := *httpCli
	reach.Transport = tunnels.roundTripper(httpCli.Transport)
	probeTimeout := cfg.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = defaultProbeTimeout
	}

	return &Manager{
		cfg:             cfg,
		localHostID:     localID,
		localHostName:   localName,
		hostname:        hostname,
		httpClient:      &reach,
		sshTunnels:      tunnels,
		ownsTunnels:     ownsTunnels,
		probeTimeout:    probeTimeout,
		peers:           make(map[string]*peerConn),
		secrets:         make(map[string]storedSecret),
		pinnedHostIDs:   make(map[string]string),
		unpinnedAutoIDs: make(map[string]bool),
		memHosts:        make(map[string]protocol.Host),
		hostLocks:       make(map[string]chan struct{}),
	}, nil
}

// HTTPClient reaches the machines, those over SSH too: no other client may get an
// address from Config.SettleToken.
func (m *Manager) HTTPClient() *http.Client { return m.httpClient }

// LocalHostID returns the configured local daemon's persistent host ID.
func (m *Manager) LocalHostID() string {
	return m.localHostID
}

// IsLocalHost reports whether hostID refers to the local Hub daemon.
func (m *Manager) IsLocalHost(hostID string) bool {
	id := strings.TrimSpace(hostID)
	return id == "" || id == LocalHostIDAlias || (m.localHostID != "" && id == m.localHostID)
}

// LocalHost returns the live synthesized host descriptor for the local Hub daemon.
func (m *Manager) LocalHost() protocol.Host {
	now := time.Now().UTC()
	var activeRuns, activeTerms int
	var caps []string
	if m.cfg.LocalStatus != nil {
		activeRuns, activeTerms, caps = m.cfg.LocalStatus()
	}
	return protocol.Host{
		ID:              LocalHostIDAlias,
		Name:            m.localHostName,
		Kind:            protocol.HostKindLocal,
		Transport:       protocol.HostTransportLocal,
		Status:          protocol.HostStatusOnline,
		IsLocal:         true,
		Enabled:         true,
		Platform:        runtime.GOOS,
		Arch:            runtime.GOARCH,
		Hostname:        m.hostname,
		Version:         m.cfg.Version,
		BuildID:         m.cfg.BuildID,
		ProtocolVersion: protocol.ProtocolVersion,
		Capabilities:    caps,
		ActiveRuns:      activeRuns,
		ActiveTerminals: activeTerms,
		LastSeenAt:      &now,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
}

// ListHosts returns the synthesized "local" host first (unless filtered out by Kind)
// followed by all persisted remote machine & sandbox hosts enriched with live status.
func (m *Manager) ListHosts(ctx context.Context, params protocol.HostListParams) ([]protocol.Host, error) {
	persisted, err := m.loadHosts(ctx, params.IncludeDisabled)
	if err != nil {
		return nil, err
	}

	out := make([]protocol.Host, 0, len(persisted)+1)
	if params.Kind == "" || params.Kind == protocol.HostKindLocal {
		out = append(out, m.LocalHost())
	}
	for _, h := range persisted {
		if h.IsLocal || h.ID == LocalHostIDAlias {
			continue
		}
		if params.Kind != "" && h.Kind != params.Kind {
			continue
		}
		out = append(out, m.enrichHost(h))
	}
	return out, nil
}

// GetHost looks up a host by ID or case-insensitive display name, returning live status.
func (m *Manager) GetHost(ctx context.Context, params protocol.HostGetParams) (protocol.Host, error) {
	id := strings.TrimSpace(params.ID)
	name := strings.TrimSpace(params.Name)

	if id != "" && m.IsLocalHost(id) {
		return m.LocalHost(), nil
	}
	if id == "" && name != "" {
		local := m.LocalHost()
		if strings.EqualFold(name, LocalHostIDAlias) || strings.EqualFold(name, local.Name) || (local.Hostname != "" && strings.EqualFold(name, local.Hostname)) {
			return local, nil
		}
	}

	if id != "" {
		h, err := m.loadHost(ctx, id)
		if err != nil {
			return protocol.Host{}, err
		}
		return m.enrichHost(h), nil
	}

	if name == "" {
		return m.LocalHost(), nil
	}

	all, err := m.loadHosts(ctx, true)
	if err != nil {
		return protocol.Host{}, err
	}
	for _, h := range all {
		if strings.EqualFold(strings.TrimSpace(h.Name), name) || strings.EqualFold(strings.TrimSpace(h.ID), name) {
			return m.enrichHost(h), nil
		}
	}
	return protocol.Host{}, fmt.Errorf("%w: %q", ErrHostNotFound, name)
}

// AddHost registers a new remote machine or sandbox host, optionally redeeming a pairing
// code and/or probing /healthz to learn its platform and identity.
func (m *Manager) AddHost(ctx context.Context, params protocol.HostAddParams) (protocol.Host, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(params.PairCode) != "" && strings.TrimSpace(params.Token) == "" {
		addr := firstNonEmpty(params.HTTPURL, params.Address)
		if addr == "" {
			return protocol.Host{}, errors.New("hosts: address or httpUrl is required when redeeming a pairCode")
		}
		h, _, err := m.PairRedeem(ctx, addr, params.PairCode, params.Name)
		if err != nil {
			return protocol.Host{}, err
		}
		if params.Transport != "" && h.Transport != params.Transport {
			h.Transport = params.Transport
			if saved, serr := m.changeHost(ctx, h.ID, func(h *protocol.Host) { h.Transport = params.Transport }); serr == nil {
				h = m.enrichHost(saved)
			}
		}
		return h, nil
	}

	name := strings.TrimSpace(params.Name)
	if name == "" {
		return protocol.Host{}, errors.New("hosts: name is required")
	}

	transport := params.Transport
	if transport == "" {
		if params.Sandbox != nil {
			transport = protocol.HostTransportSandbox
		} else if params.SSH != nil && strings.TrimSpace(params.SSH.Target) != "" {
			transport = protocol.HostTransportSSH
		} else {
			transport = protocol.HostTransportDirect
		}
	}
	kind := params.Kind
	if kind == "" {
		if params.Sandbox != nil || transport == protocol.HostTransportSandbox {
			kind = protocol.HostKindSandbox
		} else {
			kind = protocol.HostKindMachine
		}
	}

	enabled := true
	if params.Enabled != nil {
		enabled = *params.Enabled
	}

	h := protocol.Host{
		ID:           strings.TrimSpace(params.ID),
		Name:         name,
		Kind:         kind,
		Transport:    transport,
		Status:       protocol.HostStatusOffline,
		Address:      strings.TrimSpace(params.Address),
		HTTPURL:      strings.TrimSpace(params.HTTPURL),
		WSURL:        strings.TrimSpace(params.WSURL),
		TLSRequired:  params.TLSRequired,
		TokenHeader:  strings.TrimSpace(params.TokenHeader),
		ExtraHeaders: cloneStringMap(params.ExtraHeaders),
		SSH:          cloneSSHConfig(params.SSH),
		Sandbox:      cloneSandboxMeta(params.Sandbox),
		Enabled:      enabled,
		HasToken:     strings.TrimSpace(params.Token) != "",
	}
	if h.Sandbox != nil && strings.EqualFold(h.Sandbox.SandboxState, "stopped") {
		h.Status = protocol.HostStatusStopped
	}

	switch transport {
	case protocol.HostTransportSSH:
		if h.SSH == nil {
			return protocol.Host{}, errors.New("hosts: ssh.target is required for ssh transport")
		}
		if err := ValidateSSHConfig(*h.SSH); err != nil {
			return protocol.Host{}, err
		}
		h.SSH.Target = strings.TrimSpace(h.SSH.Target)
		h.SSH.IdentityFile = strings.TrimSpace(h.SSH.IdentityFile)
		if h.SSH.RemotePort <= 0 {
			h.SSH.RemotePort = DefaultRemoteNovadPort
		}
	case protocol.HostTransportDirect, protocol.HostTransportTailscale, protocol.HostTransportSandbox:
		if h.HTTPURL != "" || h.Address != "" {
			httpURL, wsURL, err := resolveEndpoints(h)
			if err != nil {
				return protocol.Host{}, err
			}
			h.HTTPURL = httpURL
			h.WSURL = wsURL
			if strings.HasPrefix(strings.ToLower(httpURL), "https://") {
				h.TLSRequired = true
			}
		} else if transport != protocol.HostTransportSandbox {
			return protocol.Host{}, errors.New("hosts: address or httpUrl is required")
		}
	default:
		return protocol.Host{}, fmt.Errorf("hosts: unsupported transport %q", transport)
	}

	autoGeneratedID := false
	if h.ID == "" {
		// Opportunistically learn remote hostId & platform via unauthenticated /healthz if reachable.
		if h.HTTPURL != "" && transport != protocol.HostTransportSSH {
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			health, _, err := probeHealthz(probeCtx, m.httpClient, h.HTTPURL, h.TLSRequired)
			cancel()
			if err == nil {
				if strings.TrimSpace(health.HostID) != "" {
					h.ID = strings.TrimSpace(health.HostID)
				}
				applyHealthToHost(&h, health, 0)
			}
		}
		if h.ID == "" {
			h.ID = "host_" + uuid.NewString()
			autoGeneratedID = true
		}
	}

	if m.IsLocalHost(h.ID) {
		return protocol.Host{}, errors.New("hosts: cannot register host with reserved local ID")
	}

	saved, err := m.addHost(ctx, h, strings.TrimSpace(params.Token))
	if err != nil {
		return protocol.Host{}, err
	}

	if autoGeneratedID {
		m.mu.Lock()
		m.unpinnedAutoIDs[saved.ID] = true
		m.mu.Unlock()
	}

	m.emitHostHint(protocol.HintInsert, saved.ID)
	return m.enrichHost(saved), nil
}

// errManagedToken: a token from outside could be an old one that others know.
var errManagedToken = errors.New("hosts: the hub manages the access token of this sandbox itself")

func hasManagedToken(h protocol.Host) bool { return h.Sandbox != nil && h.Sandbox.SandboxID != "" }

// addHost saves a machine and its token. It keeps no new machine without the
// token, and doesn't replace a sandbox.
func (m *Manager) addHost(ctx context.Context, h protocol.Host, token string) (protocol.Host, error) {
	defer m.lockHost(h.ID)() // ForgetHost may be at work on the last one with this ID.
	before, lookErr := m.loadHost(ctx, h.ID)
	if lookErr == nil && hasManagedToken(before) {
		return protocol.Host{}, errManagedToken
	}
	saved, err := m.saveHost(ctx, h)
	if err == nil && lookErr == nil {
		m.sshTunnels.peerChanged(saved.ID, saved.SSH)
	}
	if err != nil || token == "" && len(h.ExtraHeaders) == 0 && h.TokenHeader == "" {
		return saved, err
	}
	if err = m.saveSecret(saved.ID, token, h.ExtraHeaders, h.TokenHeader); err != nil {
		if errors.Is(lookErr, ErrHostNotFound) {
			_ = m.deleteHost(ctx, saved.ID)
		}
		return protocol.Host{}, fmt.Errorf("hosts: save secret: %w", err)
	}
	return saved, nil
}

// UpdateHost applies partial updates to an existing persisted remote host.
func (m *Manager) UpdateHost(ctx context.Context, params protocol.HostUpdateParams) (protocol.Host, error) {
	id := strings.TrimSpace(params.ID)
	if id == "" || m.IsLocalHost(id) {
		return protocol.Host{}, errors.New("hosts: cannot update local host")
	}
	change := func(h *protocol.Host) error {
		if params.Token != nil && hasManagedToken(*h) {
			return errManagedToken
		}
		if params.Name != nil {
			name := strings.TrimSpace(*params.Name)
			if name == "" {
				return errors.New("hosts: name cannot be empty")
			}
			h.Name = name
		}
		if params.Address != nil {
			h.Address = strings.TrimSpace(*params.Address)
		}
		if params.HTTPURL != nil {
			before := *h
			before.WSURL = ""
			if _, derived, err := resolveEndpoints(before); err == nil && derived == h.WSURL {
				h.WSURL = "" // It follows the new address.
			}
			h.HTTPURL = strings.TrimSpace(*params.HTTPURL)
		}
		if params.WSURL != nil {
			h.WSURL = strings.TrimSpace(*params.WSURL)
		}
		if params.TLSRequired != nil {
			h.TLSRequired = *params.TLSRequired
		}
		if params.TokenHeader != nil {
			h.TokenHeader = strings.TrimSpace(*params.TokenHeader)
		}
		if params.ExtraHeaders != nil {
			h.ExtraHeaders = cloneStringMap(params.ExtraHeaders)
		}
		if params.SSH != nil {
			h.SSH = cloneSSHConfig(params.SSH)
		}
		if params.Enabled != nil {
			h.Enabled = *params.Enabled
		}
		if h.Transport == protocol.HostTransportSSH && (params.SSH != nil || h.Enabled) {
			if h.SSH == nil {
				return errors.New("hosts: ssh.target is required for ssh transport")
			}
			if err := ValidateSSHConfig(*h.SSH); err != nil {
				return err
			}
			h.SSH.Target = strings.TrimSpace(h.SSH.Target)
			h.SSH.IdentityFile = strings.TrimSpace(h.SSH.IdentityFile)
		}
		if h.Transport != protocol.HostTransportSSH && (h.HTTPURL != "" || h.Address != "") {
			httpURL, wsURL, err := resolveEndpoints(*h)
			if err != nil {
				return err
			}
			h.HTTPURL = httpURL
			h.WSURL = wsURL
		}
		if params.Token != nil {
			h.HasToken = strings.TrimSpace(*params.Token) != ""
		}
		return nil
	}
	saved, err := m.tryChangeHost(ctx, id, func(h *protocol.Host) (func() error, error) {
		if err := change(h); err != nil || params.Token == nil {
			return nil, err
		}
		return m.changeToken(h.ID, strings.TrimSpace(*params.Token))
	})
	if err != nil {
		return protocol.Host{}, err
	}
	if params.SSH != nil {
		m.sshTunnels.peerChanged(saved.ID, saved.SSH)
	}
	if !saved.Enabled {
		_, _ = m.Disconnect(ctx, saved.ID)
	}
	m.emitHostHint(protocol.HintUpdate, saved.ID)
	return m.enrichHost(saved), nil
}

// RemoveHost disconnects any active peer session & SSH tunnel, clears stored
// credentials, and deletes the host record from SQLite (never deleting remote data).
func (m *Manager) RemoveHost(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" || m.IsLocalHost(id) {
		return errors.New("hosts: cannot remove local host")
	}

	// Hold the connect lock until the host is gone. A connection that got in
	// between would save the host again.
	unlock := m.lockHost(id)
	defer unlock()
	m.cleanUpLocked(ctx, id)
	if err := m.deleteHost(ctx, id); err != nil {
		return err
	}
	m.emitHostHint(protocol.HintDelete, id)
	return nil
}

// ForgetHost drops the connection and the secrets of a host whose record is gone.
// It returns false and leaves them if another machine has that ID by now.
func (m *Manager) ForgetHost(ctx context.Context, id string) bool {
	defer m.lockHost(id)()
	if _, err := m.loadHost(ctx, id); !errors.Is(err, ErrHostNotFound) {
		return false
	}
	m.cleanUpLocked(ctx, id)
	return true
}

func (m *Manager) cleanUpLocked(ctx context.Context, id string) {
	m.disconnectLocked(ctx, id)
	m.sshTunnels.peerChanged(id, nil)
	_ = m.deleteSecret(id)

	m.mu.Lock()
	delete(m.pinnedHostIDs, id)
	delete(m.unpinnedAutoIDs, id)
	m.mu.Unlock()
}

// TestHost probes a persisted or candidate remote host:
// 1. Probes GET /healthz WITHOUT sending bearer tokens and verifies hostId identity.
// 2. If credentials are present (or required), verifies bearer auth & RPC connectivity.
func (m *Manager) TestHost(ctx context.Context, params protocol.HostTestParams) (protocol.HostTestResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, m.probeTimeout)
	defer cancel()

	var host, record protocol.Host
	var token string
	var extraHeaders map[string]string
	var tokenHeader string

	if id := strings.TrimSpace(params.ID); id != "" {
		if m.IsLocalHost(id) {
			local := m.LocalHost()
			return protocol.HostTestResult{
				OK:              true,
				HostID:          m.localHostID,
				Name:            local.Name,
				Platform:        local.Platform,
				Arch:            local.Arch,
				Version:         local.Version,
				ProtocolVersion: protocol.ProtocolVersion,
				Capabilities:    local.Capabilities,
			}, nil
		}
		loaded, err := m.loadHost(probeCtx, id)
		if err != nil {
			return protocol.HostTestResult{OK: false, Error: err.Error()}, err
		}
		host, record = loaded, loaded
		_, extraHeaders, tokenHeader, _ = m.lookupSecret(host.ID, host)
	}

	// Overlay explicit test parameters on top of persisted host (if any).
	if params.Transport != "" {
		host.Transport = params.Transport
	}
	if strings.TrimSpace(params.Address) != "" {
		host.Address = strings.TrimSpace(params.Address)
	}
	if strings.TrimSpace(params.HTTPURL) != "" {
		host.HTTPURL = strings.TrimSpace(params.HTTPURL)
	}
	if strings.TrimSpace(params.WSURL) != "" {
		host.WSURL = strings.TrimSpace(params.WSURL)
	}
	if params.TLSRequired {
		host.TLSRequired = true
	}
	if params.SSH != nil {
		host.SSH = cloneSSHConfig(params.SSH)
	}
	if strings.TrimSpace(params.Token) != "" {
		token = strings.TrimSpace(params.Token)
	}
	if strings.TrimSpace(params.TokenHeader) != "" {
		tokenHeader = strings.TrimSpace(params.TokenHeader)
	}
	if len(params.ExtraHeaders) > 0 {
		extraHeaders = mergeStringMaps(extraHeaders, params.ExtraHeaders)
	}

	if host.Transport == "" {
		if host.SSH != nil && strings.TrimSpace(host.SSH.Target) != "" {
			host.Transport = protocol.HostTransportSSH
		} else {
			host.Transport = protocol.HostTransportDirect
		}
	}

	var httpURL, wsURL string
	var tempTunnelID string
	if host.Transport == protocol.HostTransportSSH {
		if host.SSH == nil {
			err := errors.New("hosts: ssh.target is required for ssh test")
			return protocol.HostTestResult{OK: false, Error: err.Error()}, err
		}
		if err := ValidateSSHConfig(*host.SSH); err != nil {
			return protocol.HostTestResult{OK: false, Error: err.Error()}, err
		}
		if host.ID != "" {
			if existing, ok := m.sshTunnels.Get(host.ID); ok {
				httpURL = existing.HTTPURL
				wsURL = existing.WSURL
			}
		}
		if httpURL == "" {
			tempTunnelID = "probe_" + uuid.NewString()
			tInfo, err := m.sshTunnels.Open(probeCtx, tempTunnelID, *host.SSH)
			if err != nil {
				return protocol.HostTestResult{OK: false, Error: err.Error()}, err
			}
			defer func() { _ = m.sshTunnels.Disconnect(tempTunnelID) }()
			httpURL = tInfo.HTTPURL
			wsURL = tInfo.WSURL
		}
	} else {
		var err error
		httpURL, wsURL, err = resolveEndpoints(host)
		if err != nil {
			return protocol.HostTestResult{OK: false, Error: err.Error()}, err
		}
	}

	// Step 1: Who is there, and may it have a login? Nothing is sent before.
	cfg, err := m.clearLogin(probeCtx, nil, host, record, protocol.BootstrapConfig{
		HTTPURL:         httpURL,
		WSURL:           wsURL,
		TokenHeader:     tokenHeader,
		ExtraHeaders:    extraHeaders,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}, token, false)
	health, latencyMs := cfg.health, cfg.latencyMs
	if err != nil {
		err = fullError(err)
		return protocol.HostTestResult{
			OK:        false,
			HostID:    health.HostID,
			LatencyMs: latencyMs,
			Error:     err.Error(),
		}, err
	}

	res := protocol.HostTestResult{
		OK:              true,
		HostID:          firstNonEmpty(health.HostID, host.ID),
		Name:            host.Name,
		Platform:        health.Platform,
		Arch:            health.Arch,
		Version:         health.Version,
		ProtocolVersion: health.ProtocolVersion,
		Capabilities:    health.Capabilities,
		LatencyMs:       latencyMs,
	}

	// Step 2: Verify token authentication via authenticated WebSocket RPC dial.
	probeClient, err := client.New(client.Options{
		StaticConfig: &cfg.BootstrapConfig,
		HTTPClient:   m.loginClient(),
		DialTimeout:  m.probeTimeout,
		TokenHeader:  tokenHeader,
		ExtraHeaders: extraHeaders,
	})
	if err != nil {
		res.OK = false
		res.Error = err.Error()
		return res, err
	}
	defer func() { _ = probeClient.Close() }()

	if err := probeClient.Connect(probeCtx); err != nil {
		res.OK = false
		res.Error = fmt.Sprintf("authentication or websocket handshake failed: %v", err)
		return res, err
	}

	if info, err := probeClient.DaemonInfo(probeCtx); err == nil && info != nil {
		if info.HostID != "" {
			res.HostID = info.HostID
		}
		if info.Platform != "" {
			res.Platform = info.Platform
		}
		if info.Arch != "" {
			res.Arch = info.Arch
		}
		if info.Version != "" {
			res.Version = info.Version
		}
		if info.ProtocolVersion > 0 {
			res.ProtocolVersion = info.ProtocolVersion
		}
		if len(info.Capabilities) > 0 {
			res.Capabilities = info.Capabilities
		}
	}
	if provs, err := probeClient.ProviderList(probeCtx); err == nil && provs != nil {
		for i := range provs.Providers {
			provs.Providers[i].HostID = res.HostID
		}
		res.Providers = provs.Providers
	}

	return res, nil
}

type sandboxWakePolicy uint8

const (
	wakeAllSandboxes sandboxWakePolicy = iota
	wakeNoSandboxes
)

// ErrAsleep is a machine that isn't used because WithoutWaking forbids to wake it.
var ErrAsleep = errors.New("the machine is asleep")

type withoutWakingKey struct{}

// WithoutWaking has nothing that runs with the returned context wake hostID, or set
// it up, whatever it calls here.
func WithoutWaking(ctx context.Context, hostID string) context.Context {
	return context.WithValue(ctx, withoutWakingKey{}, strings.TrimSpace(hostID))
}

// MayWake reports whether what runs with ctx may wake hostID or set it up.
func MayWake(ctx context.Context, hostID string) bool {
	return ctx.Value(withoutWakingKey{}) != strings.TrimSpace(hostID)
}

// SameWaking returns ctx with what WithoutWaking says in from.
func SameWaking(ctx, from context.Context) context.Context {
	return context.WithValue(ctx, withoutWakingKey{}, from.Value(withoutWakingKey{}))
}

// Connect establishes a live peer connection to hostID, transparently waking
// stopped sandbox hosts via SandboxWaker, opening SSH tunnels for ssh hosts,
// verifying /healthz identity before sending credentials, and starting realtime
// event fan-in stamped with HostID into EventSink.
func (m *Manager) Connect(ctx context.Context, hostID string) (protocol.Host, error) {
	return m.connect(ctx, hostID, wakeAllSandboxes)
}

func (m *Manager) connect(ctx context.Context, hostID string, wakePolicy sandboxWakePolicy) (_ protocol.Host, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hostID = strings.TrimSpace(hostID)
	if m.IsLocalHost(hostID) {
		return m.LocalHost(), nil
	}

	m.mu.RLock()
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return protocol.Host{}, ErrManagerClosed
	}

	unlock, err := m.lockHostContext(ctx, hostID)
	if err != nil {
		return protocol.Host{}, err
	}
	defer unlock()

	var overSSH *protocol.HostSSHConfig
	defer func() {
		if u, ok := errors.AsType[*unreachedError](err); ok {
			u.log(hostID)
			err = &unreachedError{err, u.text, true} // Without what was put before it.
		}
		// A failed first connection closes the tunnel. Remember why before
		// the next caller gets the lock and starts ssh all over again.
		if overSSH != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrManagerClosed) {
			m.sshTunnels.triedPeer(ctx, hostID, overSSH, err)
		}
	}()

	if m.cfg.HostDeleted != nil {
		if err := m.cfg.HostDeleted(hostID); err != nil {
			return protocol.Host{}, err
		}
	}
	host, err := m.loadHost(ctx, hostID)
	if err != nil {
		return protocol.Host{}, err
	}
	if !host.Enabled {
		return protocol.Host{}, fmt.Errorf("%w: %s", ErrHostDisabled, hostID)
	}
	if host.Sandbox != nil && host.Sandbox.ProviderID.IsCloudVM() && host.Sandbox.SandboxState == "deleted" {
		return protocol.Host{}, fmt.Errorf("hosts: %s machine was deleted", host.Sandbox.ProviderID.CloudName())
	}
	// A stop can finish while a read waits for this host lock.
	wake := NeedsWake(host)
	if !wake {
		if wake, err = m.askedWakes(ctx, host, wakePolicy == wakeAllSandboxes && ctx.Value(unaskedKey{}) == nil); err != nil {
			return protocol.Host{}, err
		}
	}
	if wake && ctx.Value(withoutWakingKey{}) == hostID {
		return protocol.Host{}, ErrAsleep
	}
	if wake && wakePolicy == wakeNoSandboxes {
		return protocol.Host{}, protocol.NewRPCError(protocol.ErrCodeUnavailable, "The machine is asleep or changing state. Wake it or send a message to continue.", true)
	}
	m.mu.RLock()
	existingPeer := m.peers[hostID]
	m.mu.RUnlock()
	if host.Transport == protocol.HostTransportSSH && host.SSH != nil {
		if err := m.sshTunnels.connectPause(ctx, host); err != nil {
			return protocol.Host{}, err // The try that failed noted it.
		}
	}
	if !wake && existingPeer != nil && existingPeer.client != nil {
		switch existingPeer.client.State() {
		case client.StateConnected:
			return m.enrichHost(host), nil
		case client.StateReconnecting:
			// Stopping it for an attempt of its own would leave nobody to dial
			// again if that fails.
			err := m.redialNow(ctx, host, existingPeer)
			if err == nil {
				return m.enrichHost(host), nil
			}
			if !errors.Is(err, errMoved) { // It can't follow there, but a new one can.
				// The peer itself shows that another machine answers. If only the
				// caller or the manager went away, nothing has failed.
				if !errors.Is(err, ErrHostIdentityMismatch) && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrManagerClosed) {
					m.noteFailure(ctx, host, err)
				}
				return protocol.Host{}, err
			}
		}
	}

	// Remove stale peers before publishing progress. Otherwise enrichHost
	// overlays the dead peer's status on the entire wake (including failures).
	m.mu.Lock()
	closed = m.closed
	delete(m.peers, hostID)
	m.mu.Unlock()
	if closed { // Close stops the peer, and may still wait for it.
		return protocol.Host{}, ErrManagerClosed
	}
	if existingPeer != nil {
		m.stopPeer(existingPeer)
	}

	m.updatePersistedStatus(ctx, host.ID, protocol.HostStatusConnecting, "", 0, nil)
	m.emitHostHint(protocol.HintUpdate, host.ID)

	// 1. Transparently wake stopped sandbox hosts via SandboxWaker callback.
	if wake {
		if m.cfg.SandboxWaker == nil {
			err := errors.New("hosts: sandbox host is stopped and no SandboxWaker is configured")
			m.noteFailure(ctx, host, err)
			return protocol.Host{}, err
		}
		woken, wakeErr := m.cfg.SandboxWaker(ctx, host)
		if wakeErr != nil {
			m.noteFailure(ctx, host, wakeErr)
			return protocol.Host{}, fmt.Errorf("hosts: wake sandbox %s: %w", host.ID, wakeErr)
		}
		change := func(h *protocol.Host) {
			woken(h)
			h.LastError = ""
		}
		saved, serr := m.changeHost(ctx, host.ID, change)
		if serr != nil {
			m.noteFailure(ctx, host, serr)
			return protocol.Host{}, serr
		}
		if !saved.Enabled {
			m.disconnectLocked(ctx, host.ID)
			return protocol.Host{}, fmt.Errorf("%w: %s", ErrHostDisabled, host.ID)
		}
		host = saved
	}

	// 2. Resolve transport endpoints (opening SSH tunnel when Transport == ssh).
	var httpURL, wsURL string
	if host.Transport == protocol.HostTransportSSH {
		if host.SSH == nil || strings.TrimSpace(host.SSH.Target) == "" {
			err := errors.New("hosts: ssh configuration missing")
			m.noteFailure(ctx, host, err)
			return protocol.Host{}, err
		}
		tInfo, terr := m.sshTunnels.Open(ctx, host.ID, *host.SSH)
		if terr != nil {
			terr = unreached(host, terr)
			m.noteFailure(ctx, host, terr)
			return protocol.Host{}, terr
		}
		overSSH = host.SSH
		httpURL = tInfo.HTTPURL
		wsURL = tInfo.WSURL
	} else {
		var rerr error
		httpURL, wsURL, rerr = resolveEndpoints(host)
		if rerr != nil {
			rerr = unreached(host, rerr)
			m.noteFailure(ctx, host, rerr)
			return protocol.Host{}, rerr
		}
	}

	cleanupOnFailure := func(reason error) (protocol.Host, error) {
		if overSSH != nil {
			_ = m.sshTunnels.Disconnect(host.ID)
		}
		m.noteFailure(ctx, host, reason)
		return protocol.Host{}, reason
	}

	_, extraHeaders, tokenHeader, secretErr := m.lookupSecret(host.ID, host)
	if secretErr != nil && !errors.Is(secretErr, os.ErrNotExist) {
		return cleanupOnFailure(fmt.Errorf("hosts: lookup secret for %s: %w", host.ID, secretErr))
	}

	// 3. Find out who is there, and which login it may have, BEFORE sending any.
	route := protocol.BootstrapConfig{
		HTTPURL:         httpURL,
		WSURL:           wsURL,
		TokenHeader:     tokenHeader,
		ExtraHeaders:    extraHeaders,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	login, lerr := m.clearLogin(ctx, nil, host, host, route, "", false)
	if lerr != nil {
		return cleanupOnFailure(lerr)
	}
	health := login.health

	// 4. Create & connect *client.Client with reconnect + state change callbacks.
	peerCtx, peerCancel := context.WithCancel(context.Background())
	pc := &peerConn{
		hostID:      host.ID,
		cancel:      peerCancel,
		reconnectCh: make(chan struct{}, 1),
		status:      protocol.HostStatusConnecting,
		latencyMs:   login.latencyMs,
	}

	ids, err := m.readProjectIDs(ctx, host.ID)
	if err != nil {
		peerCancel()
		return cleanupOnFailure(err)
	}
	pc.first, pc.known = route, strings.TrimSpace(health.HostID) != ""

	// stayAway shows why the peer isn't back, and may not be for long.
	stayAway := func(err error) {
		err = fullError(err)
		if pc.client.State() != client.StateConnected {
			pc.mu.Lock()
			news := !strings.HasSuffix(pc.lastError, err.Error()) // noteFailure says more.
			if news {
				pc.status, pc.lastError = protocol.HostStatusOffline, err.Error()
			}
			pc.mu.Unlock()
			if news {
				m.emitHostHint(protocol.HintUpdate, hostID)
			}
		}
	}
	var connected atomic.Bool
	cli, err := client.New(client.Options{
		// It has the headers too. As options, they would win over new ones.
		Bootstrap: func(ctx context.Context) (protocol.BootstrapConfig, error) {
			if !connected.Load() {
				return login.BootstrapConfig, nil
			}
			cfg, err := m.redialConfig(ctx, pc)
			if errors.Is(err, errMoved) || errors.Is(err, ErrHostIdentityMismatch) || errors.Is(err, ErrNotProven) {
				stayAway(err)
			}
			return cfg, err
		},
		BeforeRedial: func(ctx context.Context) error {
			connected.Store(true) // It can come before Connect has returned.
			err := m.reopenTunnel(ctx, pc)
			if err != nil {
				stayAway(err)
			}
			return err
		},
		HTTPClient:   m.loginClient(),
		FreshLogin:   true,
		Incoming:     func(b []byte) []byte { return ids.now.Load().in.swap(b) },
		Outgoing:     func(b []byte) []byte { return ids.now.Load().out.swap(b) },
		Unreached: func(err error, dial bool) error {
			now, lerr := m.loadHost(context.Background(), host.ID)
			if lerr != nil {
				now = host
			}
			u := unreached(now, err)
			if !dial { // The background dials all the time.
				u.log(now.ID)
			}
			return u
		},
		OnStateChange: func(st client.State) {
			var mapped protocol.HostStatus
			switch st {
			case client.StateConnected:
				mapped = protocol.HostStatusOnline
			case client.StateConnecting, client.StateReconnecting:
				mapped = protocol.HostStatusConnecting
			default:
				mapped = protocol.HostStatusOffline
			}
			pc.mu.Lock()
			prev := pc.status
			pc.status = mapped
			if mapped == protocol.HostStatusOnline {
				now := time.Now().UTC()
				pc.lastSeenAt = &now
				pc.lastError, pc.silent = "", false
			} else if pc.silent && mapped == protocol.HostStatusConnecting {
				mapped = protocol.HostStatusError
				pc.status, pc.lastError = mapped, peerIsSilent
			}
			pc.mu.Unlock()
			if prev != mapped {
				m.emitHostHint(protocol.HintUpdate, host.ID)
			}
		},
		SilenceLimit: cmp.Or(m.cfg.PeerSilence, defaultPeerSilence),
		OnSilent: func() {
			slog.Warn("a machine is silent, so its connection is given up", "host", host.ID)
			pc.mu.Lock()
			pc.silent = true
			pc.mu.Unlock()
		},
		OnReconnect: func() {
			select {
			case pc.reconnectCh <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		peerCancel()
		return cleanupOnFailure(err)
	}
	pc.client = cli

	if err := cli.Connect(ctx); err != nil {
		peerCancel()
		_ = cli.Close()
		return cleanupOnFailure(fmt.Errorf("hosts: connect %s: %w", host.ID, err))
	}

	connected.Store(true)

	// 5. Subscribe to peer's realtime event stream synchronously before returning
	// so callers immediately observe events from Peer B without startup races.
	// ctx only bounds the sending, and what it says of the caller's request stays out.
	initialStream, subErr := cli.SubscribeEvents(client.WithRoute(ctx, client.Route{}), protocol.SubscribeEventsParams{ForHub: true})
	if subErr != nil {
		peerCancel()
		_ = cli.Close()
		return cleanupOnFailure(fmt.Errorf("hosts: subscribe events on %s: %w", host.ID, subErr))
	}

	// 6. Populate metadata from /healthz and daemon.info.
	now := time.Now().UTC()
	applyHealthToHost(&host, health, login.latencyMs)
	if info, ierr := cli.DaemonInfo(ctx); ierr == nil && info != nil {
		if info.Platform != "" {
			host.Platform = info.Platform
		}
		if info.Arch != "" {
			host.Arch = info.Arch
		}
		if info.Version != "" {
			host.Version = info.Version
		}
		if info.BuildID != "" {
			host.BuildID = info.BuildID
		}
		if info.ProtocolVersion > 0 {
			host.ProtocolVersion = info.ProtocolVersion
		}
		if len(info.Capabilities) > 0 {
			host.Capabilities = info.Capabilities
		}
	}
	host.Status = protocol.HostStatusOnline
	if host.Sandbox != nil {
		sb := *host.Sandbox
		sb.CachedThreads = nil
		host.Sandbox = &sb
	}
	host.LastError = ""
	host.LastSeenAt = &now
	host.LatencyMs = login.latencyMs
	newToken := login.Token != "" && !host.HasToken
	host.HasToken = host.HasToken || newToken

	pc.mu.Lock()
	// It may be lost again, which OnStateChange has told already. From here on that waits.
	if cli.State() != client.StateConnected {
		pc.mu.Unlock()
		_ = initialStream.Cancel()
		peerCancel()
		_ = cli.Close()
		return cleanupOnFailure(unreached(host, client.ErrConnectionLost))
	}
	pc.status = protocol.HostStatusOnline
	pc.latencyMs = login.latencyMs
	pc.lastError = ""
	pc.lastSeenAt = &now
	pc.activeRuns = health.ActiveRuns
	pc.activeTerminals = health.ActiveTerminals
	pc.mu.Unlock()

	// Only what the connection found out. The rest of the record, such as its
	// address and headers, can have changed meanwhile.
	saved, err := m.changeHost(ctx, host.ID, func(h *protocol.Host) {
		h.Platform, h.Arch, h.Version, h.BuildID = host.Platform, host.Arch, host.Version, host.BuildID
		h.ProtocolVersion, h.Capabilities = host.ProtocolVersion, host.Capabilities
		h.Status, h.LastError, h.LastSeenAt, h.LatencyMs = host.Status, host.LastError, host.LastSeenAt, host.LatencyMs
		h.ActiveRuns, h.ActiveTerminals = host.ActiveRuns, host.ActiveTerminals
		h.HasToken = h.HasToken || newToken
		if h.Sandbox != nil {
			h.Sandbox.CachedThreads = nil // NeedsBootstrap is not the connection's to clear.
		}
	})
	if errors.Is(err, ErrHostNotFound) { // Its sandbox was deleted meanwhile.
		_ = initialStream.Cancel()
		peerCancel()
		_ = cli.Close()
		return cleanupOnFailure(err)
	}
	if err != nil {
		saved = host
	}

	// Start realtime event fan-in and the peer session before publishing the
	// peer, so concurrent PeerClient callers wait on the host lock until ready.
	pc.wg.Add(1)
	go m.fanInLoop(peerCtx, pc, initialStream)
	m.startPeerSession(ctx, peerCtx, pc, saved)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = initialStream.Cancel()
		peerCancel()
		_ = cli.Close()
		if overSSH != nil {
			_ = m.sshTunnels.Disconnect(host.ID)
		}
		return protocol.Host{}, ErrManagerClosed
	}
	m.peers[host.ID] = pc
	m.mu.Unlock()

	m.emitHostHint(protocol.HintUpdate, saved.ID)
	m.emitThreadsHint(host.ID)
	return m.enrichHost(saved), nil
}

// redialNow has a peer that connects again by itself do so now, and returns how
// that went. After a failure it goes on.
func (m *Manager) redialNow(ctx context.Context, host protocol.Host, pc *peerConn) error {
	if ctx.Value(unaskedKey{}) == nil {
		pc.requested.Store(true)
	}
	err := pc.client.RedialNow(ctx)
	m.mu.RLock()
	left := m.peers[host.ID] != pc
	m.mu.RUnlock()
	if left {
		return ErrManagerClosed
	}
	if err != nil {
		return fmt.Errorf("hosts: connect %s: %w", host.ID, err)
	}
	return nil
}

// reopenTunnel opens the tunnel of a machine over SSH again if it is gone, or if
// the host's SSH settings changed. Only pc's redials may call it: whoever stops
// pc waits for them, and then closes the tunnel.
func (m *Manager) reopenTunnel(ctx context.Context, pc *peerConn) error {
	loadCtx, cancel := context.WithTimeout(ctx, client.DefaultDialTimeout)
	defer cancel()
	host, err := m.loadHost(loadCtx, pc.hostID)
	if err != nil || host.Transport != protocol.HostTransportSSH || host.SSH == nil {
		return err
	}
	m.mu.RLock()
	current := m.peers[pc.hostID] == pc
	m.mu.RUnlock()
	if !host.Enabled || !current { // Nobody would close a new one.
		return nil
	}
	if !pc.requested.Swap(false) {
		ctx = Unasked(ctx)
	}
	if _, err = m.sshTunnels.Open(ctx, host.ID, *host.SSH); err != nil {
		return unreached(host, err)
	}
	return nil
}

// redialConfig is how a peer connects again by itself: over the route that the
// hub has for the host by now.
func (m *Manager) redialConfig(ctx context.Context, pc *peerConn) (protocol.BootstrapConfig, error) {
	host, err := m.loadHost(ctx, pc.hostID)
	if err != nil {
		return pc.first, err
	}
	cfg, err := m.route(ctx, host, pc.requested.Swap(false))
	if err != nil {
		return cfg, err
	}
	login, err := m.clearLogin(ctx, pc, host, host, cfg, "", false)
	return login.BootstrapConfig, err
}

// unsure reports whether cfg may lead to another machine than pc's, without a
// way to tell: that machine never said who it is, and its address or headers,
// which can choose the machine too, are not those of its connection.
func (pc *peerConn) unsure(cfg protocol.BootstrapConfig) bool {
	return pc != nil && !pc.known && !sameRoute(cfg, pc.first)
}

func sameRoute(a, b protocol.BootstrapConfig) bool {
	return a.HTTPURL == b.HTTPURL && a.WSURL == b.WSURL && a.TokenHeader == b.TokenHeader && maps.Equal(a.ExtraHeaders, b.ExtraHeaders)
}

// Clearance is why a login may go to a machine.
type Clearance int

const (
	NoLogin  Clearance = iota // There is none that could go.
	Proven                    // The machine has proven that it knows it.
	OldNovad                  // Novad is too old for a proof, and has never given one.
)

// clearedLogin is all that a connection to a host may use: the one token for it, and
// the addresses where whoever answers may have that. Only clearLogin makes one.
type clearedLogin struct {
	protocol.BootstrapConfig
	how       Clearance
	health    protocol.HealthStatus
	latencyMs int64
}

// clearLogin finds out who answers at each address in cfg, and which login of host
// may go there. That is the one that they have proven to know, or the saved one if
// novad is too old for a proof and has never given one. typed is a login to use
// instead of the saved ones. pc, if any, is the connection from before: over a new
// route, only the same machine will do. With ask, an old novad has to say that it
// takes the login. The addresses are then those that answered. record is host as it
// was saved, without what the user only tries out.
func (m *Manager) clearLogin(ctx context.Context, pc *peerConn, host, record protocol.Host, cfg protocol.BootstrapConfig, typed string, ask bool) (login clearedLogin, err error) {
	if pc.unsure(cfg) {
		return login, errMoved
	}
	if pc != nil && !sameRoute(cfg, pc.first) {
		_, webErr := parseAddress(cfg.HTTPURL)
		if _, err := parseAddress(cfg.WSURL); err != nil || webErr != nil {
			return login, errMoved
		}
	}
	saved, next := typed, ""
	if typed == "" {
		if saved, next, _, err = m.logins(host); err != nil {
			return login, err
		}
	}
	tokens := []string{saved, next}
	tokens = slices.DeleteFunc(tokens, func(t string) bool { return t == "" })
	web, socket := httpBase(cfg.HTTPURL), httpBase(cfg.WSURL)
	at, health, latencyMs, how, err := m.askWho(ctx, host, cfg, web, &tokens)
	login.health, login.latencyMs = health, latencyMs
	if err != nil {
		return login, err
	}
	cfg.HTTPURL = atServer(cfg.HTTPURL, at)
	if socket != web {
		var there protocol.HealthStatus
		var too Clearance
		if at, there, _, too, err = m.askWho(ctx, host, cfg, socket, &tokens); err == nil && there.HostID != health.HostID {
			err = unreached(host, fmt.Errorf("%w: %q at one address, %q at the other", ErrHostIdentityMismatch, health.HostID, there.HostID))
		} else if err == nil && how != too {
			err = notProven(host) // One novad can't be too old at only one of its addresses.
		}
		if err != nil {
			return login, err
		}
	}
	cfg.WSURL = atServer(cfg.WSURL, at)
	// All addresses have answered. Only now does anything change that is saved.
	switch how {
	case Proven:
		cfg.Token = tokens[0]
		if m.cfg.LoginProven != nil {
			err = m.cfg.LoginProven(host.ID, cfg.Token)
		}
	case OldNovad:
		cfg.Token, err = m.oldNovadsLogin(ctx, host, record, cfg, saved, next, typed != "", ask)
	}
	if err != nil {
		return login, err
	}
	if err := m.CheckIdentity(host, health.HostID); err != nil && !(how == Proven && host.Kind == protocol.HostKindSandbox) {
		return login, unreached(host, err)
	}
	if login.BootstrapConfig = cfg; cfg.Token != "" {
		login.how = how
	}
	return login, nil
}

// askWho asks at one address who is there, and to prove that it knows one of tokens.
// Then only that one stays. It changes nothing that is saved. at is base, or where a
// proxy moved it from http to https.
func (m *Manager) askWho(ctx context.Context, host protocol.Host, cfg protocol.BootstrapConfig, base string, tokens *[]string) (at string, health protocol.HealthStatus, latencyMs int64, how Clearance, err error) {
	code, body, at, latencyMs, err := askHealthz(ctx, m.samePathClient(), base, host.TLSRequired, edgeHeaders(host, cfg))
	if err != nil {
		return at, health, latencyMs, NoLogin, unreached(host, err)
	}
	if health, err = readHealthz(code, body); err == nil && !health.Ready {
		err = errors.New("hosts: remote daemon /healthz reported ready=false")
	}
	if err != nil {
		return at, health, latencyMs, NoLogin, err
	}
	health.HostID = strings.TrimSpace(health.HostID)
	// A machine is added as the one with this ID. In a sandbox, the hub can set novad
	// up anew, and anybody can say an ID, so there the proof counts instead.
	mismatch := m.mismatch(host, health.HostID)
	if mismatch != nil {
		mismatch = unreached(host, mismatch)
	}
	if mismatch != nil && host.Kind != protocol.HostKindSandbox || len(*tokens) == 0 {
		return at, health, latencyMs, NoLogin, mismatch
	}
	for _, token := range *tokens {
		provenID, err := lifecycle.AskLoginProof(ctx, m.httpClient, at, withoutLogin(cfg), token)
		switch {
		case err == nil && provenID != health.HostID, errors.Is(err, ErrNotProven):
			return at, health, latencyMs, NoLogin, notProven(host)
		case err == nil:
			*tokens = []string{token}
			return at, health, latencyMs, Proven, nil
		case errors.Is(err, lifecycle.ErrNoLoginProof):
			return at, health, latencyMs, OldNovad, mismatch
		case !errors.Is(err, lifecycle.ErrLoginUnknown):
			return at, health, latencyMs, NoLogin, unreached(host, client.HubRequestError(err))
		}
	}
	if mismatch == nil && host.Kind == protocol.HostKindSandbox {
		mismatch = ErrTokenRefused
	} else if mismatch == nil {
		mismatch = errMachineForgot
	}
	return at, health, latencyMs, NoLogin, mismatch
}

// oldNovadsLogin is the login for a novad that is too old for a proof: saved or next,
// which are from before the hub asked at this address. still is the only thing that
// lets one out: the record is what this dial began with, and there is no proof since.
func (m *Manager) oldNovadsLogin(ctx context.Context, host, record protocol.Host, at protocol.BootstrapConfig, saved, next string, typed, ask bool) (_ string, err error) {
	if host.ID == "" {
		return saved, nil
	}
	still := func(then func() error) error {
		_, err := m.tryChangeHost(ctx, host.ID, func(now *protocol.Host) (func() error, error) {
			savedNow, nextNow, proves, err := m.logins(*now)
			switch {
			case err != nil:
				return nil, err
			case proves:
				return nil, ErrNotProven
			case !typed && (savedNow != saved || nextNow != next || !sameWay(*now, record)),
				host.Transport == protocol.HostTransportSSH && !m.sshTunnels.leadsTo(at.HTTPURL, *host.SSH):
				return nil, ErrHostChanged
			}
			if then != nil {
				err = then()
			}
			return nil, cmp.Or(err, errOnlyLooked)
		})
		if errors.Is(err, errOnlyLooked) {
			return nil
		}
		return err
	}
	token := saved
	if !typed && (ask || next != "") && m.cfg.SettleToken != nil {
		token, err = m.cfg.SettleToken(ctx, host.ID, at, saved, next, still)
	} else {
		err = still(nil)
	}
	if errors.Is(err, ErrNotProven) {
		err = notProven(host)
	}
	if err != nil {
		return "", err
	}
	return token, nil
}

// sameWay reports whether two records of a host lead to the same machine.
func sameWay(a, b protocol.Host) bool {
	return a.Transport == b.Transport && a.Address == b.Address && a.HTTPURL == b.HTTPURL && a.WSURL == b.WSURL &&
		a.TokenHeader == b.TokenHeader && maps.Equal(a.ExtraHeaders, b.ExtraHeaders) &&
		(a.SSH == b.SSH || a.SSH != nil && b.SSH != nil && *a.SSH == *b.SSH)
}

func notProven(host protocol.Host) error {
	wayOut := "Check the address, or remove the machine and pair it again"
	if host.Kind == protocol.HostKindSandbox {
		wayOut = "Stop the machine and start it again"
	}
	return fmt.Errorf("%w, so the hub sent it no login. %s", ErrNotProven, wayOut)
}

// logins returns the logins of host as they are now, see Config.Logins.
func (m *Manager) logins(host protocol.Host) (saved, next string, proves bool, err error) {
	if m.cfg.Logins != nil && host.ID != "" {
		if saved, next, proves, err = m.cfg.Logins(host.ID); err != nil {
			return "", "", false, fmt.Errorf("hosts: read the login of %s: %w", host.ID, err)
		}
	}
	if saved == "" && next == "" {
		saved, _, _, err = m.lookupSecret(host.ID, host)
	}
	return saved, next, proves, err
}

// Disconnect cleanly stops the peer client, fan-in stream, and any local SSH tunnel
// for hostID (leaving the remote novad running!).
func (m *Manager) Disconnect(ctx context.Context, hostID string) (protocol.Host, error) {
	hostID = strings.TrimSpace(hostID)
	if m.IsLocalHost(hostID) {
		return m.LocalHost(), nil
	}

	unlock := m.lockHost(hostID)
	defer unlock()

	m.disconnectLocked(ctx, hostID)

	h, err := m.loadHost(ctx, hostID)
	if err != nil {
		return protocol.Host{}, err
	}
	return m.enrichHost(h), nil
}

// DisconnectAndRun disconnects hostID and then runs fn while still holding the
// host's connect lock. A concurrent Connect/PeerClient waits until fn returns,
// so it cannot reattach to the host (and persist it as online) halfway through
// a sandbox stop; it instead observes the state fn persisted.
func (m *Manager) DisconnectAndRun(ctx context.Context, hostID string, fn func() error) error {
	hostID = strings.TrimSpace(hostID)
	if m.IsLocalHost(hostID) {
		return fn()
	}

	unlock := m.lockHost(hostID)
	defer unlock()

	m.disconnectLocked(ctx, hostID)
	return fn()
}

// DisconnectIfIdleAndRun acquires hostID's connect lock, runs check while still
// connected, atomically checks that no active remote RPCs are in flight and
// stillIdle holds before detaching the peer, and then runs fn. Returns (false, nil)
// without disconnecting when check or stillIdle reports the host is no longer idle.
func (m *Manager) DisconnectIfIdleAndRun(ctx context.Context, hostID string, check func(context.Context) bool, stillIdle func() bool, fn func() error) (bool, error) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || m.IsLocalHost(hostID) {
		return false, nil
	}
	unlock := m.lockHost(hostID)
	defer unlock()

	if check != nil && !check(ctx) {
		return false, nil
	}

	m.mu.Lock()
	if m.activeRPCs[hostID] > 0 || (stillIdle != nil && !stillIdle()) {
		m.mu.Unlock()
		return false, nil
	}
	pc := m.peers[hostID]
	delete(m.peers, hostID)
	m.mu.Unlock()

	if pc != nil {
		m.stopPeer(pc)
	}
	_ = m.sshTunnels.Disconnect(hostID)
	m.updatePersistedStatus(ctx, hostID, protocol.HostStatusOffline, "", 0, nil)
	m.emitHostHint(protocol.HintUpdate, hostID)

	return true, fn()
}

// WithHostLock acquires hostID's connect lock and invokes fn with a disconnect
// helper that tears down any active peer while the lock is held. Callers can
// verify state first, invoke disconnect(), and then persist the final host
// status without disconnectLocked overwriting it.
func (m *Manager) WithHostLock(ctx context.Context, hostID string, fn func(disconnect func())) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || m.IsLocalHost(hostID) {
		fn(func() {})
		return
	}
	unlock := m.lockHost(hostID)
	defer unlock()
	fn(func() { m.disconnectLocked(ctx, hostID) })
}

// disconnectLocked requires the caller to hold lockHost(hostID).
func (m *Manager) disconnectLocked(ctx context.Context, hostID string) {
	m.mu.Lock()
	pc := m.peers[hostID]
	delete(m.peers, hostID)
	m.mu.Unlock()

	if pc != nil {
		m.stopPeer(pc)
	}
	_ = m.sshTunnels.Disconnect(hostID)

	m.updatePersistedStatus(ctx, hostID, protocol.HostStatusOffline, "", 0, nil)
	m.emitHostHint(protocol.HintUpdate, hostID)
}

// Close shuts down all active peer connections, event fan-in goroutines, and SSH tunnels.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	peers := make([]*peerConn, 0, len(m.peers))
	for id, pc := range m.peers {
		peers = append(peers, pc)
		delete(m.peers, id)
	}
	m.mu.Unlock()

	for _, pc := range peers {
		m.stopPeer(pc)
	}
	if m.ownsTunnels {
		return m.sshTunnels.Close()
	}
	return nil
}

// PeerClient returns the active *client.Client for hostID, auto-connecting (and waking
// stopped sandboxes or opening SSH tunnels) as needed. Returns (nil, nil) when hostID
// refers to the local daemon ("" | "local" | LocalHostID).
func (m *Manager) PeerClient(ctx context.Context, hostID string) (*client.Client, error) {
	return m.peerClient(ctx, hostID, wakeAllSandboxes)
}

// NoWakePeerClient returns a connected *client.Client for hostID without ever
// waking a stopped or sleeping sandbox host.
func (m *Manager) NoWakePeerClient(ctx context.Context, hostID string) (*client.Client, error) {
	return m.peerClient(ctx, hostID, wakeNoSandboxes)
}

func (m *Manager) peerClient(ctx context.Context, hostID string, wakePolicy sandboxWakePolicy) (*client.Client, error) {
	cli, release, err := m.acquirePeerClient(ctx, hostID, wakePolicy, false)
	if release != nil {
		release()
	}
	return cli, err
}

// acquirePeerClient returns a connected peer client for hostID. When trackActive
// is true, it increments activeRPCs[id] atomically under m.mu while confirming
// the peer is still attached so DisconnectIfIdleAndRun cannot detach or stop a
// sandbox while an active RPC is being admitted or executed.
func (m *Manager) acquirePeerClient(ctx context.Context, hostID string, wakePolicy sandboxWakePolicy, trackActive bool) (*client.Client, func(), error) {
	if m.IsLocalHost(hostID) {
		return nil, nil, nil
	}
	id := strings.TrimSpace(hostID)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, nil, ErrManagerClosed
	}
	pc := m.peers[id]
	if pc != nil && pc.client != nil && pc.client.State() == client.StateConnected {
		cli := pc.client
		var release func()
		if trackActive {
			if m.activeRPCs == nil {
				m.activeRPCs = make(map[string]int)
			}
			m.activeRPCs[id]++
			release = func() {
				m.mu.Lock()
				if n := m.activeRPCs[id] - 1; n <= 0 {
					delete(m.activeRPCs, id)
				} else {
					m.activeRPCs[id] = n
				}
				m.mu.Unlock()
			}
		}
		m.mu.Unlock()
		return cli, release, nil
	}
	m.mu.Unlock()

	if _, err := m.connect(ctx, id, wakePolicy); err != nil {
		return nil, nil, err
	}

	m.mu.Lock()
	pc = m.peers[id]
	if pc == nil || pc.client == nil {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("hosts: peer %s unavailable after connect", id)
	}
	cli := pc.client
	var release func()
	if trackActive {
		if m.activeRPCs == nil {
			m.activeRPCs = make(map[string]int)
		}
		m.activeRPCs[id]++
		release = func() {
			m.mu.Lock()
			if n := m.activeRPCs[id] - 1; n <= 0 {
				delete(m.activeRPCs, id)
			} else {
				m.activeRPCs[id] = n
			}
			m.mu.Unlock()
		}
	}
	m.mu.Unlock()
	return cli, release, nil
}

// ConnectedPeerClient returns the currently connected *client.Client for hostID
// without auto-connecting or waking a stopped sandbox. Returns nil if not connected.
func (m *Manager) ConnectedPeerClient(hostID string) *client.Client {
	if m.IsLocalHost(hostID) {
		return nil
	}
	id := strings.TrimSpace(hostID)
	m.mu.RLock()
	closed := m.closed
	pc := m.peers[id]
	m.mu.RUnlock()
	if closed || pc == nil || pc.client == nil || pc.client.State() != client.StateConnected {
		return nil
	}
	return pc.client
}

func (m *Manager) askedWakes(ctx context.Context, host protocol.Host, asked bool) (bool, error) {
	if m.cfg.AskedWakes == nil || host.Sandbox == nil || isStoppedSandbox(host) {
		return false, nil
	}
	return m.cfg.AskedWakes(ctx, host, asked)
}

// leaveAlone returns why no request may go to a machine now, or nil.
func (m *Manager) leaveAlone(ctx context.Context, host protocol.Host, asked bool) error {
	wakes, err := m.askedWakes(ctx, host, asked)
	if wakes {
		return ErrAsleep
	}
	return err
}

// route is how the hub's records say to reach host, without opening a tunnel. It has
// no token: see clearLogin.
func (m *Manager) route(ctx context.Context, host protocol.Host, asked bool) (protocol.BootstrapConfig, error) {
	if err := m.leaveAlone(ctx, host, asked); err != nil {
		return protocol.BootstrapConfig{}, err
	}
	cfg := protocol.BootstrapConfig{Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion}
	var err error
	if host.Transport != protocol.HostTransportSSH {
		if cfg.HTTPURL, cfg.WSURL, err = resolveEndpoints(host); err != nil {
			err = unreached(host, err)
		}
	} else if tunnel, ok := m.sshTunnels.Get(host.ID); ok && strings.TrimSpace(tunnel.HTTPURL) != "" {
		cfg.HTTPURL, cfg.WSURL = tunnel.HTTPURL, tunnel.WSURL
	} else {
		err = errors.New("hosts: ssh tunnel not connected")
	}
	if err == nil {
		_, cfg.ExtraHeaders, cfg.TokenHeader, err = m.lookupSecret(host.ID, host)
	}
	return cfg, err
}

// currentRoute is the route of host's connection, or else the one of its records.
func (m *Manager) currentRoute(ctx context.Context, host protocol.Host) (protocol.BootstrapConfig, *peerConn, error) {
	m.mu.RLock()
	pc := m.peers[host.ID]
	m.mu.RUnlock()
	if pc != nil && pc.client.State() == client.StateConnected {
		if err := m.leaveAlone(ctx, host, false); err != nil { // The connection doesn't know that yet.
			return protocol.BootstrapConfig{}, pc, err
		}
		return pc.client.BootstrapConfig(), pc, nil
	}
	cfg, err := m.route(ctx, host, false)
	return cfg, pc, err
}

// CheckLogin asks whether the next connection to hostID would have a login that novad
// takes there. It is ErrTokenRefused if not; any other error says that it isn't clear.
// It doesn't connect.
func (m *Manager) CheckLogin(ctx context.Context, hostID string) error {
	host, err := m.loadHost(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return err
	}
	m.mu.RLock()
	pc := m.peers[host.ID]
	m.mu.RUnlock()
	cfg, err := m.route(ctx, host, false) // An open connection can still use an older one.
	if err == nil {
		var login clearedLogin
		if login, err = m.clearLogin(ctx, pc, host, host, cfg, "", true); err == nil && login.how == NoLogin {
			err = ErrTokenRefused // A new one repairs that too.
		}
	}
	return err
}

// ProbeHostHealth probes GET /healthz on hostID without opening a WebSocket
// connection or waking a stopped sandbox.
func (m *Manager) ProbeHostHealth(ctx context.Context, hostID string) (protocol.HealthStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hostID = strings.TrimSpace(hostID)
	if m.IsLocalHost(hostID) {
		local := m.LocalHost()
		return protocol.HealthStatus{
			Ready:           true,
			HostID:          m.localHostID,
			Platform:        local.Platform,
			Arch:            local.Arch,
			Version:         local.Version,
			BuildID:         local.BuildID,
			ProtocolVersion: local.ProtocolVersion,
			Capabilities:    local.Capabilities,
			ActiveRuns:      local.ActiveRuns,
			ActiveTerminals: local.ActiveTerminals,
			CheckedAt:       time.Now().UTC(),
		}, nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, m.probeTimeout)
	defer cancel()

	host, err := m.loadHost(probeCtx, hostID)
	if err != nil {
		return protocol.HealthStatus{}, err
	}
	if isStoppedSandbox(host) {
		return protocol.HealthStatus{}, errors.New("hosts: sandbox host is stopped")
	}

	cfg, pc, err := m.currentRoute(probeCtx, host)
	if err == nil && pc.unsure(cfg) {
		err = errMoved
	}
	if err != nil {
		return protocol.HealthStatus{}, err
	}

	health, latencyMs, err := probeHealthzWithHeaders(probeCtx, m.httpClient, cfg.HTTPURL, host.TLSRequired, edgeHeaders(host, cfg))
	if err != nil {
		return protocol.HealthStatus{}, err
	}
	// Another machine at a new address says nothing about the work on this one.
	if pinned := m.getPinnedHostID(host.ID); pinned != "" && strings.TrimSpace(health.HostID) != pinned {
		return protocol.HealthStatus{}, ErrHostIdentityMismatch
	}
	if pc != nil {
		now := time.Now().UTC()
		pc.mu.Lock()
		pc.latencyMs = latencyMs
		pc.lastSeenAt = &now
		pc.activeRuns = health.ActiveRuns
		pc.activeTerminals = health.ActiveTerminals
		pc.mu.Unlock()
	}
	return health, nil
}

// Private peer calls share the same wake policy as public RPCs.
const (
	MethodCrewCollect  = "crew.collect"
	MethodCrewPeer     = "crew.peer"
	MethodSubagentPeer = "subagent.peer"
)

// IsPassiveRemoteMethod reports whether a call may neither wake a sandbox nor
// extend its idle deadline. New RPCs are passive until explicitly admitted.
func IsPassiveRemoteMethod(method string) bool {
	switch strings.TrimSpace(method) {
	case MethodCrewPeer, MethodSubagentPeer,
		protocol.MethodProjectCreate,
		protocol.MethodProjectUpdate,
		protocol.MethodProjectSetFolder,
		protocol.MethodProjectDelete,
		protocol.MethodProjectRestore,
		protocol.MethodProjectClone,
		protocol.MethodProjectSetupUpdate,
		protocol.MethodProjectSetupRun,
		protocol.MethodWorktreeEnsure,
		protocol.MethodWorktreeArchive,
		protocol.MethodWorktreeRestore,
		protocol.MethodWorktreeDelete,
		protocol.MethodWorktreeInstallRift,
		protocol.MethodThreadCreate,
		protocol.MethodThreadUpdate,
		protocol.MethodThreadDelete,
		protocol.MethodThreadArchive,
		protocol.MethodThreadPin,
		protocol.MethodThreadSettle,
		protocol.MethodThreadFork,
		protocol.MethodThreadCreateSide,
		protocol.MethodThreadStop,
		protocol.MethodThreadCompact,
		protocol.MethodThreadAtLimitReset,
		protocol.MethodThreadRegenerateTitle,
		protocol.MethodThreadRollback,
		protocol.MethodThreadRollbackUndo,
		protocol.MethodThreadNotify,
		protocol.MethodSubagentDraft,
		protocol.MethodSubagentStart,
		protocol.MethodSubagentMessage,
		protocol.MethodSubagentStop,
		protocol.MethodSubagentOpenPR,
		protocol.MethodMessageSend,
		protocol.MethodMessageSteer,
		protocol.MethodMessageEdit,
		protocol.MethodMessageRetry,
		protocol.MethodMessageSwitchVer,
		protocol.MethodMessageQueueCancel,
		protocol.MethodMessageQueueNow,
		protocol.MethodMessageQueueEdit,
		protocol.MethodMessageInterruptSteer,
		protocol.MethodReplyActionPress,
		protocol.MethodRequestCreate,
		protocol.MethodRequestResolve,
		protocol.MethodRequestDismiss,
		protocol.MethodCaptainCreate,
		protocol.MethodCaptainUpdate,
		protocol.MethodCaptainPromoteThread,
		protocol.MethodCaptainDemote,
		protocol.MethodCaptainCrewAdd,
		protocol.MethodCaptainCrewRemove,
		protocol.MethodCaptainCrewMove,
		protocol.MethodCaptainCrewStart,
		protocol.MethodProviderUpdateCLI,
		protocol.MethodTerminalCreate,
		protocol.MethodTerminalWrite,
		protocol.MethodGitCheckout,
		protocol.MethodGitCommit,
		protocol.MethodGitCommitFiles,
		protocol.MethodGitPush,
		protocol.MethodGitRevert,
		protocol.MethodFSWrite,
		protocol.MethodFSDelete,
		protocol.MethodFSMkdir,
		protocol.MethodFSRename,
		protocol.MethodPRAutopilotSet,
		protocol.MethodPRAutopilotTrigger,
		protocol.MethodPRCreate,
		protocol.MethodPRPushCreate,
		protocol.MethodPRDraft,
		protocol.MethodDriveSyncMount,
		protocol.MethodDriveVolumeCreate,
		protocol.MethodDriveWrite,
		protocol.MethodDriveDelete,
		protocol.MethodDriveRestore,
		protocol.MethodArtifactSave,
		protocol.MethodArtifactDelete,
		protocol.MethodArtifactAttachPR:
		return false
	default:
		return true
	}
}

// ProxyRPC forwards an arbitrary unary NDJSON RPC to the peer daemon identified by hostID.
func (m *Manager) ProxyRPC(ctx context.Context, hostID, method string, params any) (json.RawMessage, error) {
	return m.ProxyCommand(ctx, hostID, method, "", params)
}

// ProxyCommand is ProxyRPC for a request with a command ID. Its error is
// ErrNotSent if the request never got as far as the connection.
func (m *Manager) ProxyCommand(ctx context.Context, hostID, method, commandID string, params any) (json.RawMessage, error) {
	if !IsPassiveRemoteMethod(method) && m.cfg.EnterHost != nil {
		leave, err := m.cfg.EnterHost(ctx, hostID, method)
		if leave != nil {
			defer leave()
		}
		if err != nil {
			return nil, client.NotSent(err)
		}
	}
	cli, params, release, err := m.prepareCall(ctx, hostID, method, params)
	if release != nil {
		defer release()
	}
	if err != nil {
		return nil, client.NotSent(err)
	}
	var raw json.RawMessage
	if err := cli.CallWithCommandID(ctx, method, commandID, params, &raw); err != nil {
		if len(protocol.WorkLossesToConfirm(err)) > 0 { // Whoever gets it must know where the work is.
			name := ""
			if h, herr := m.GetHost(ctx, protocol.HostGetParams{ID: hostID}); herr == nil {
				name = h.Name
			}
			err = protocol.WorkLossFrom(err, name)
		}
		return nil, err
	}
	if m.cfg.OnProxyActivity != nil {
		m.cfg.OnProxyActivity(hostID, method)
	}
	return raw, nil
}

// prepareCall does all that comes before a call: it connects to the machine and
// then makes the parameters. The caller calls release, if any, when it is done.
func (m *Manager) prepareCall(ctx context.Context, hostID, method string, params any) (cli *client.Client, _ any, release func(), err error) {
	passive := IsPassiveRemoteMethod(method)
	wakePolicy := wakeAllSandboxes
	if passive {
		wakePolicy = wakeNoSandboxes
	}
	cli, release, err = m.acquirePeerClient(ctx, hostID, wakePolicy, !passive)
	if err != nil {
		if m.cfg.NotReached != nil {
			err = m.cfg.NotReached(ctx, hostID, method, err)
		}
		return nil, nil, release, err
	}
	if cli == nil {
		return nil, nil, release, ErrLocalHost
	}
	if m.cfg.OnProxyActivity != nil {
		m.cfg.OnProxyActivity(hostID, method)
	}
	if at, ok := params.(AtSend); ok {
		params, err = at.Params(ctx)
	}
	return cli, params, release, err
}

// ProxyStream forwards a streaming NDJSON RPC (e.g. terminal.attach, subscribe.thread,
// subscribe.commandOutput) to the peer daemon identified by hostID.
func (m *Manager) ProxyStream(ctx context.Context, hostID, method string, params any) (*client.Stream, error) {
	wakePolicy := wakeAllSandboxes
	if IsPassiveRemoteMethod(method) {
		wakePolicy = wakeNoSandboxes
	} else if m.cfg.EnterHost != nil {
		leave, err := m.cfg.EnterHost(ctx, hostID, method)
		if leave != nil {
			defer leave()
		}
		if err != nil {
			return nil, err
		}
	}
	cli, err := m.peerClient(ctx, hostID, wakePolicy)
	if err != nil {
		return nil, err
	}
	if cli == nil {
		return nil, ErrLocalHost
	}
	if m.cfg.OnProxyActivity != nil {
		m.cfg.OnProxyActivity(hostID, method)
	}
	return cli.Subscribe(ctx, method, params)
}

// PairRedeem exchanges a short-lived single-use pairing code with a remote novad via
// POST /api/pair/redeem, verifies its /healthz hostId, saves the paired host record,
// caches its secret, and returns the saved Host alongside the minted long-lived token.
func (m *Manager) PairRedeem(ctx context.Context, address, code, name string) (protocol.Host, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normCode := lifecycle.NormalizePairingCode(code)
	if normCode == "" {
		return protocol.Host{}, "", errors.New("hosts: pairing code is required")
	}

	httpURL, wsURL, err := resolveAddressEndpoints(address, false)
	if err != nil {
		return protocol.Host{}, "", err
	}
	tlsRequired := strings.HasPrefix(strings.ToLower(httpURL), "https://")

	// 1. Unauthenticated /healthz probe before pairing exchange.
	health, latencyMs, err := probeHealthz(ctx, m.httpClient, httpURL, tlsRequired)
	if err != nil {
		return protocol.Host{}, "", fmt.Errorf("hosts: probe remote before pairing: %w", err)
	}

	// 2. Call POST /api/pair/redeem.
	reqBody, err := json.Marshal(protocol.HostPairRedeemParams{
		Code:  normCode,
		Label: m.localHostName,
	})
	if err != nil {
		return protocol.Host{}, "", err
	}
	redeemURL, err := appendURLPath(httpURL, "/api/pair/redeem")
	if err != nil {
		return protocol.Host{}, "", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, redeemURL, bytes.NewReader(reqBody))
	if err != nil {
		return protocol.Host{}, "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	cli := client.StayOnHub(m.httpClient)
	resp, err := cli.Do(httpReq)
	if err != nil {
		return protocol.Host{}, "", fmt.Errorf("hosts: pair redeem request: %w", client.HubRequestError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return protocol.Host{}, "", fmt.Errorf("hosts: pair redeem failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var redeemRes protocol.HostPairRedeemResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&redeemRes); err != nil {
		return protocol.Host{}, "", fmt.Errorf("hosts: decode pair redeem response: %w", err)
	}
	if strings.TrimSpace(redeemRes.Token) == "" {
		return protocol.Host{}, "", errors.New("hosts: pair redeem returned empty token")
	}

	// 3. Cross-check hostId between /healthz and /api/pair/redeem.
	if health.HostID != "" && redeemRes.HostID != "" && health.HostID != redeemRes.HostID {
		return protocol.Host{}, "", fmt.Errorf("%w: /healthz reported %q but pair redeem reported %q",
			ErrHostIdentityMismatch, health.HostID, redeemRes.HostID)
	}

	hostID := firstNonEmpty(redeemRes.HostID, health.HostID, "host_"+uuid.NewString())
	displayName := firstNonEmpty(strings.TrimSpace(name), strings.TrimSpace(redeemRes.Name), hostID)

	// The token goes to the address that was paired, whatever the reply names.
	now := time.Now().UTC()
	h := protocol.Host{
		ID:              hostID,
		Name:            displayName,
		Kind:            protocol.HostKindMachine,
		Transport:       protocol.HostTransportDirect,
		Status:          protocol.HostStatusOffline,
		Address:         strings.TrimSpace(address),
		HTTPURL:         httpURL,
		WSURL:           wsURL,
		TLSRequired:     tlsRequired,
		Enabled:         true,
		HasToken:        true,
		Platform:        firstNonEmpty(redeemRes.Platform, health.Platform),
		Arch:            firstNonEmpty(redeemRes.Arch, health.Arch),
		Version:         firstNonEmpty(redeemRes.Version, health.Version),
		BuildID:         health.BuildID,
		ProtocolVersion: firstNonZero(redeemRes.ProtocolVersion, health.ProtocolVersion),
		Capabilities:    firstNonEmptySlice(redeemRes.Capabilities, health.Capabilities),
		LatencyMs:       latencyMs,
		LastSeenAt:      &now,
	}

	saved, err := m.addHost(ctx, h, redeemRes.Token)
	if err != nil {
		return protocol.Host{}, "", err
	}
	m.ReplaceIdentity(saved, firstNonEmpty(redeemRes.HostID, health.HostID))

	m.emitHostHint(protocol.HintInsert, saved.ID)
	return m.enrichHost(saved), redeemRes.Token, nil
}

// DiscoverTailscale runs local Tailscale peer discovery and optional novad probing.
func (m *Manager) DiscoverTailscale(ctx context.Context, params protocol.HostDiscoverTailscaleParams) (protocol.HostDiscoverTailscaleResult, error) {
	return DiscoverTailscaleDetailed(ctx, TailscaleDiscoverOptions{
		ProbeNova:   params.ProbeNova,
		PairingOnly: params.PairingOnly,
		NovaOnly:    params.NovaOnly,
		Port:        params.Port,
		HTTPClient:  m.httpClient,
	})
}

// --- Internal helpers ---

// startPeerSession launches PeerSession for pc and waits until it is ready.
func (m *Manager) startPeerSession(ctx, peerCtx context.Context, pc *peerConn, host protocol.Host) {
	if m.cfg.PeerSession == nil {
		return
	}
	readyCh := make(chan struct{})
	var once sync.Once
	ready := func() { once.Do(func() { close(readyCh) }) }
	problem := func(text string) {
		pc.mu.Lock()
		news := pc.problem != text
		pc.problem = text
		pc.mu.Unlock()
		if news {
			m.emitHostHint(protocol.HintUpdate, host.ID)
		}
	}
	pc.wg.Go(func() {
		defer ready()
		m.cfg.PeerSession(peerCtx, host, pc.client, ready, problem)
	})
	timer := time.NewTimer(peerSessionReadyTimeout)
	defer timer.Stop()
	select {
	case <-readyCh:
	case <-timer.C:
	case <-ctx.Done():
	case <-peerCtx.Done():
	}
}

func (m *Manager) fanInLoop(ctx context.Context, pc *peerConn, stream *client.Stream) {
	defer pc.wg.Done()
	cur := stream
	var lastSeq int64
	missed := false
	for {
		if cur != nil {
			for {
				var ev protocol.RealtimeEvent
				ok, err := cur.NextContext(ctx, &ev)
				if !ok {
					_ = cur.Cancel()
					cur = nil
					if ctx.Err() != nil {
						return
					}
					var rpcErr *protocol.RPCError
					if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeEventsMissed {
						missed = true
					}
					break
				}
				if ev.Hint != nil {
					lastSeq = max(lastSeq, ev.Hint.Seq)
				}
				if ev.Delta != nil {
					lastSeq = max(lastSeq, ev.Delta.Seq)
				}
				stampRealtimeEvent(&ev, pc.hostID)
				m.emitEvent(ev)
			}
		}

		// Wait for reconnect notification or cancellation before re-subscribing.
		select {
		case <-ctx.Done():
			return
		case <-pc.reconnectCh:
		case <-time.After(1 * time.Second):
			if pc.client.State() != client.StateConnected {
				continue
			}
		}

		if ctx.Err() != nil {
			return
		}
		if pc.client.State() != client.StateConnected {
			continue
		}
		nextStream, err := pc.client.SubscribeEvents(ctx, protocol.SubscribeEventsParams{AfterSeq: lastSeq, ForHub: true})
		if err == nil {
			cur = nextStream
			m.emitThreadsHint(pc.hostID)
			if missed && m.cfg.EventsMissed != nil {
				m.cfg.EventsMissed(pc.hostID)
			}
			missed = false
		}
	}
}

func stampRealtimeEvent(ev *protocol.RealtimeEvent, hostID string) {
	if ev == nil || hostID == "" {
		return
	}
	if ev.Hint != nil {
		ev.Hint.Scopes.HostID = hostID
	}
	if ev.Delta != nil {
		ev.Delta.HostID = hostID
	}
}

func (m *Manager) stopPeer(pc *peerConn) {
	if pc == nil {
		return
	}
	if pc.cancel != nil {
		pc.cancel()
	}
	if pc.client != nil {
		_ = pc.client.Close()
	}
	_ = m.sshTunnels.Disconnect(pc.hostID) // Its redials have ended.
	pc.wg.Wait()
}

// edgeHeaders are the headers for /healthz, before it is known who answers: what
// a sandbox's provider needs to pass the request on, without novad's token.
func edgeHeaders(host protocol.Host, cfg protocol.BootstrapConfig) map[string]string {
	if host.Kind != protocol.HostKindSandbox {
		return nil
	}
	return withoutLogin(cfg)
}

func withoutLogin(cfg protocol.BootstrapConfig) map[string]string {
	headers := cloneStringMap(cfg.ExtraHeaders)
	maps.DeleteFunc(headers, func(k, _ string) bool {
		return protocol.IsNovadLogin(k, cfg.TokenHeader)
	})
	return headers
}

// CheckIdentity returns an error if remoteID isn't who the hub knows host as. If it
// doesn't know that yet, it learns it here, and otherwise this changes nothing.
func (m *Manager) CheckIdentity(host protocol.Host, remoteID string) error {
	return m.identify(host, remoteID, false)
}

// ReplaceIdentity notes that host is remoteID from now on. It is for a machine that
// was just paired, and for a sandbox where the hub has set novad up. host is the
// record as it was saved then: until its new address is saved, only the one from
// before counts, as a redial could find anybody at the old address. An empty remoteID
// changes nothing.
func (m *Manager) ReplaceIdentity(host protocol.Host, remoteID string) {
	_ = m.identify(host, remoteID, true)
}

// identify is the only place that writes who a host is. It checks and writes under one
// lock, so that a check from before a replacement can't bring the old one back.
func (m *Manager) identify(host protocol.Host, remoteID string, replace bool) error {
	remoteID = strings.TrimSpace(remoteID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !replace {
		if err := m.mismatchLocked(host, remoteID); err != nil {
			return err
		}
		if m.pinnedHostIDs[host.ID] != "" {
			return nil
		}
	}
	if host.ID != "" && remoteID != "" {
		m.pinnedHostIDs[host.ID] = remoteID
		delete(m.unpinnedAutoIDs, host.ID)
	}
	return nil
}

// mismatch is CheckIdentity for somebody who may still fail to prove who it is, so
// nothing is learned.
func (m *Manager) mismatch(host protocol.Host, remoteID string) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mismatchLocked(host, remoteID)
}

func (m *Manager) mismatchLocked(host protocol.Host, remoteID string) error {
	pinned := m.pinnedHostIDs[host.ID]
	expected := pinned
	if expected == "" && host.Kind != protocol.HostKindSandbox && !m.IsLocalHost(host.ID) && !m.unpinnedAutoIDs[host.ID] {
		expected = host.ID
	}
	if expected != "" && remoteID != "" && remoteID != expected {
		return fmt.Errorf("%w: expected %q, remote /healthz returned %q", ErrHostIdentityMismatch, expected, remoteID)
	}
	if pinned != "" && remoteID == "" {
		return fmt.Errorf("%w: expected pinned %q, remote /healthz returned empty hostId", ErrHostIdentityMismatch, pinned)
	}
	return nil
}

func (m *Manager) getPinnedHostID(hostKey string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pinnedHostIDs[hostKey]
}

// lookupSecret returns host's token and headers. The headers of a machine are
// those of its record. Only a sandbox has more with its token: its provider's.
func (m *Manager) lookupSecret(hostID string, host protocol.Host) (string, map[string]string, string, error) {
	var token string
	extra := cloneStringMap(host.ExtraHeaders)
	tokenHeader := strings.TrimSpace(host.TokenHeader)

	if m.cfg.SecretLookup != nil {
		t, eh, th, err := m.cfg.SecretLookup(hostID)
		if err == nil {
			if strings.TrimSpace(t) != "" {
				token = strings.TrimSpace(t)
			}
			if host.Sandbox != nil && len(eh) > 0 {
				extra = mergeStringMaps(extra, eh)
			}
			if host.Sandbox != nil && strings.TrimSpace(th) != "" {
				tokenHeader = strings.TrimSpace(th)
			}
			return token, extra, tokenHeader, nil
		}
		// Fall through to in-memory cache when external lookup doesn't have an entry.
	}

	m.secretsMu.Lock()
	sec, ok := m.secrets[hostID]
	m.secretsMu.Unlock()
	if ok {
		if sec.token != "" {
			token = sec.token
		}
		if host.Sandbox != nil && len(sec.extraHeaders) > 0 {
			extra = mergeStringMaps(extra, sec.extraHeaders)
		}
		if host.Sandbox != nil && sec.tokenHeader != "" {
			tokenHeader = sec.tokenHeader
		}
	}
	return token, extra, tokenHeader, nil
}

func (m *Manager) saveSecret(hostID, token string, extraHeaders map[string]string, tokenHeader string) error {
	m.secretsMu.Lock()
	defer m.secretsMu.Unlock()
	token, tokenHeader = strings.TrimSpace(token), strings.TrimSpace(tokenHeader)
	if m.cfg.SecretSave != nil {
		if err := m.cfg.SecretSave(hostID, token, cloneStringMap(extraHeaders), tokenHeader); err != nil {
			return err
		}
	}
	m.secrets[hostID] = storedSecret{token: token, extraHeaders: cloneStringMap(extraHeaders), tokenHeader: tokenHeader}
	return nil
}

// changeToken saves a new token of a host whose record is about to be written,
// and returns how to take that back. The headers saved with the old one stay: a
// sandbox gets them from its provider, and a machine's are in its record.
func (m *Manager) changeToken(hostID, token string) (undo func() error, err error) {
	m.secretsMu.Lock()
	defer m.secretsMu.Unlock()
	undoSaved := func() (bool, error) { return true, nil }
	if m.cfg.SecretSaveToken != nil {
		if undoSaved, err = m.cfg.SecretSaveToken(hostID, token); err != nil {
			return nil, fmt.Errorf("hosts: save secret: %w", err)
		}
	}
	sec := m.secrets[hostID]
	old := sec.token
	sec.token = token
	m.secrets[hostID] = sec
	return func() error {
		m.secretsMu.Lock()
		defer m.secretsMu.Unlock()
		undone, err := undoSaved()
		if sec := m.secrets[hostID]; undone && sec.token == token {
			sec.token = old
			m.secrets[hostID] = sec
			if old == "" && len(sec.extraHeaders) == 0 && sec.tokenHeader == "" {
				delete(m.secrets, hostID)
			}
		}
		return err
	}, nil
}

func (m *Manager) deleteSecret(hostID string) error {
	m.secretsMu.Lock()
	defer m.secretsMu.Unlock()
	delete(m.secrets, hostID)
	if m.cfg.SecretDelete != nil {
		return m.cfg.SecretDelete(hostID)
	}
	return nil
}

func (m *Manager) enrichHost(h protocol.Host) protocol.Host {
	m.mu.RLock()
	pc := m.peers[h.ID]
	m.mu.RUnlock()
	m.secretsMu.Lock()
	_, hasMemSec := m.secrets[h.ID]
	m.secretsMu.Unlock()

	if hasMemSec {
		h.HasToken = true
	}
	if pc != nil {
		pc.mu.RLock()
		h.Status = pc.status
		h.LatencyMs = pc.latencyMs
		h.LastError = cmp.Or(pc.lastError, pc.problem)
		if pc.lastSeenAt != nil {
			t := *pc.lastSeenAt
			h.LastSeenAt = &t
		}
		h.ActiveRuns = pc.activeRuns
		h.ActiveTerminals = pc.activeTerminals
		pc.mu.RUnlock()
	}
	return h
}

func (m *Manager) loadHost(ctx context.Context, id string) (protocol.Host, error) {
	if m.cfg.Store != nil {
		h, err := m.cfg.Store.GetHost(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return protocol.Host{}, fmt.Errorf("%w: %s", ErrHostNotFound, id)
		}
		return h, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	h, ok := m.memHosts[id]
	if !ok {
		return protocol.Host{}, fmt.Errorf("%w: %s", ErrHostNotFound, id)
	}
	return h, nil
}

func (m *Manager) loadHosts(ctx context.Context, includeDisabled bool) ([]protocol.Host, error) {
	if m.cfg.Store != nil {
		return m.cfg.Store.ListHosts(ctx, includeDisabled)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]protocol.Host, 0, len(m.memHosts))
	for _, h := range m.memHosts {
		if !includeDisabled && !h.Enabled {
			continue
		}
		out = append(out, h)
	}
	return out, nil
}

// changeHost changes the record of a known host as it is now. One that was
// removed stays so.
func (m *Manager) changeHost(ctx context.Context, id string, change func(*protocol.Host)) (protocol.Host, error) {
	return m.tryChangeHost(ctx, id, func(h *protocol.Host) (func() error, error) {
		change(h)
		return nil, nil
	})
}

// tryChangeHost is Store.ChangeHost, also for hosts that are only in memory.
func (m *Manager) tryChangeHost(ctx context.Context, id string, change func(*protocol.Host) (undo func() error, err error)) (protocol.Host, error) {
	if m.cfg.Store != nil {
		h, err := m.cfg.Store.ChangeHost(ctx, id, change)
		if errors.Is(err, store.ErrNotFound) {
			err = fmt.Errorf("%w: %s", ErrHostNotFound, id)
		}
		return h, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.memHosts[id]
	if !ok {
		return protocol.Host{}, fmt.Errorf("%w: %s", ErrHostNotFound, id)
	}
	// Others may be reading what the current record points to.
	h.SSH, h.ExtraHeaders = cloneSSHConfig(h.SSH), cloneStringMap(h.ExtraHeaders)
	if h.Sandbox != nil {
		sb := *h.Sandbox
		h.Sandbox = &sb
	}
	if _, err := change(&h); err != nil {
		return protocol.Host{}, err
	}
	h.UpdatedAt = time.Now().UTC()
	m.memHosts[id] = h
	return h, nil
}

func (m *Manager) saveHost(ctx context.Context, h protocol.Host) (protocol.Host, error) {
	if m.cfg.Store != nil {
		return m.cfg.Store.UpsertHost(ctx, h)
	}
	now := time.Now().UTC()
	if h.ID == "" {
		h.ID = "host_" + uuid.NewString()
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = now
	}
	h.UpdatedAt = now
	m.mu.Lock()
	m.memHosts[h.ID] = h
	m.mu.Unlock()
	return h, nil
}

func (m *Manager) deleteHost(ctx context.Context, id string) error {
	if m.cfg.Store != nil {
		err := m.cfg.Store.DeleteHost(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: %s", ErrHostNotFound, id)
		}
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.memHosts[id]; !ok {
		return fmt.Errorf("%w: %s", ErrHostNotFound, id)
	}
	delete(m.memHosts, id)
	return nil
}

func (m *Manager) updatePersistedStatus(ctx context.Context, id string, status protocol.HostStatus, lastErr string, latencyMs int64, seenAt *time.Time) {
	if m.cfg.Store != nil {
		_ = m.cfg.Store.UpdateHostStatus(ctx, id, status, lastErr, latencyMs, seenAt)
		return
	}
	m.mu.Lock()
	if h, ok := m.memHosts[id]; ok {
		h.Status = status
		h.LastError = lastErr
		h.LatencyMs = latencyMs
		if seenAt != nil {
			t := *seenAt
			h.LastSeenAt = &t
		}
		h.UpdatedAt = time.Now().UTC()
		m.memHosts[id] = h
	}
	m.mu.Unlock()
}

// NoteFailure has the apps show why host can't be used. The caller holds its lock.
func (m *Manager) NoteFailure(ctx context.Context, host protocol.Host, err error) {
	m.noteFailure(ctx, host, err)
}

func (m *Manager) noteFailure(ctx context.Context, host protocol.Host, err error) {
	reason := fullError(err).Error()
	if host.Kind == protocol.HostKindSandbox && m.cfg.SandboxFailure != nil {
		if _, ok := errors.AsType[*unreachedError](err); !ok { // The others are logged where they are returned.
			slog.Warn("sandbox not reached", "host", host.ID, "err", client.WithoutURLSecrets(reason))
		}
		reason = m.cfg.SandboxFailure(err)
	}
	m.mu.RLock()
	pc := m.peers[host.ID]
	m.mu.RUnlock()
	if pc != nil { // It still redials, and clears this once it is back.
		pc.mu.Lock()
		if pc.status != protocol.HostStatusOnline {
			pc.status = protocol.HostStatusError
			if _, ok := errors.AsType[*unreachedError](err); !ok || !pc.silent { // That one says less.
				pc.lastError = reason
			}
		}
		pc.mu.Unlock()
	} else {
		m.updatePersistedStatus(context.WithoutCancel(ctx), host.ID, protocol.HostStatusError, reason, 0, nil)
	}
	m.emitHostHint(protocol.HintUpdate, host.ID)
}

func (m *Manager) emitEvent(ev protocol.RealtimeEvent) {
	if m.cfg.EventSink != nil {
		m.cfg.EventSink(ev)
	}
}

// emitThreadsHint has clients read the threads of hostID and their open chats
// again: a new connection replays no events from before it, and a host that is
// back only some, or none.
func (m *Manager) emitThreadsHint(hostID string) {
	m.emitEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeHint,
		Hint: &protocol.HintEvent{
			Table:      protocol.TableThreads,
			Op:         protocol.HintUpdate,
			Scopes:     protocol.HintScopes{HostID: hostID},
			HostIsBack: true,
			Timestamp:  time.Now().UTC(),
		},
	})
}

func (m *Manager) emitHostHint(op protocol.HintOp, hostID string) {
	if m.cfg.EventSink == nil {
		return
	}
	m.cfg.EventSink(protocol.RealtimeEvent{
		Type: protocol.RealtimeHint,
		Hint: &protocol.HintEvent{
			Table:     protocol.TableHosts,
			Op:        op,
			EntityID:  hostID,
			Scopes:    protocol.HintScopes{HostID: hostID},
			Timestamp: time.Now().UTC(),
		},
	})
}

func (m *Manager) lockHost(hostID string) func() {
	unlock, _ := m.lockHostContext(context.Background(), hostID)
	return unlock
}

// lockHostContext is lockHost for callers that may give up waiting: another
// holder can take as long as a sandbox takes to stop.
func (m *Manager) lockHostContext(ctx context.Context, hostID string) (func(), error) {
	m.hostLocksMu.Lock()
	mu, ok := m.hostLocks[hostID]
	if !ok {
		mu = make(chan struct{}, 1)
		m.hostLocks[hostID] = mu
	}
	m.hostLocksMu.Unlock()
	unlock := func() { <-mu }
	select {
	case mu <- struct{}{}: // free, whatever the state of ctx
		return unlock, nil
	default:
	}
	select {
	case mu <- struct{}{}:
		return unlock, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("hosts: %s is busy: %w", hostID, ctx.Err())
	}
}

// BoatNeedsWake includes in-progress archives and resumes. Boat's Start waits
// for the former and joins the latter before setting up the remote daemon.
func BoatNeedsWake(h protocol.Host) bool {
	sb := h.Sandbox
	return sb != nil && sb.ProviderID.IsCloudVM() &&
		(isStoppedSandbox(h) || sb.NeedsBootstrap || sb.SandboxState == "stopping" || sb.SandboxState == "starting")
}

// NeedsWake reports whether a machine has to be woken or set up again before it
// can be used.
func NeedsWake(h protocol.Host) bool { return isStoppedSandbox(h) || BoatNeedsWake(h) }

func isStoppedSandbox(h protocol.Host) bool {
	if h.Kind != protocol.HostKindSandbox && h.Transport != protocol.HostTransportSandbox {
		return false
	}
	if h.Status == protocol.HostStatusStopped {
		return true
	}
	return h.Sandbox != nil && strings.EqualFold(strings.TrimSpace(h.Sandbox.SandboxState), "stopped")
}

func applyHealthToHost(h *protocol.Host, health protocol.HealthStatus, latencyMs int64) {
	if health.Platform != "" {
		h.Platform = health.Platform
	}
	if health.Arch != "" {
		h.Arch = health.Arch
	}
	if health.Version != "" {
		h.Version = health.Version
	}
	if health.BuildID != "" {
		h.BuildID = health.BuildID
	}
	if health.ProtocolVersion > 0 {
		h.ProtocolVersion = health.ProtocolVersion
	}
	if len(health.Capabilities) > 0 {
		h.Capabilities = append([]string(nil), health.Capabilities...)
	}
	h.ActiveRuns = health.ActiveRuns
	h.ActiveTerminals = health.ActiveTerminals
	if latencyMs > 0 {
		h.LatencyMs = latencyMs
	}
}

func resolveEndpoints(h protocol.Host) (string, string, error) {
	httpURL := strings.TrimSpace(h.HTTPURL)
	wsURL := strings.TrimSpace(h.WSURL)
	addr := strings.TrimSpace(h.Address)

	if httpURL == "" && addr != "" {
		var err error
		httpURL, wsURL, err = resolveAddressEndpoints(addr, h.TLSRequired)
		if err != nil {
			return "", "", err
		}
		if strings.TrimSpace(h.WSURL) != "" {
			wsURL = strings.TrimSpace(h.WSURL)
		}
	} else if httpURL != "" {
		var derivedWS string
		var err error
		httpURL, derivedWS, err = resolveAddressEndpoints(httpURL, h.TLSRequired)
		if err != nil {
			return "", "", err
		}
		if wsURL == "" {
			wsURL = derivedWS
		}
	} else if wsURL != "" {
		u, err := url.Parse(wsURL)
		if err != nil || u.Host == "" {
			return "", "", fmt.Errorf("hosts: invalid wsUrl %q", wsURL)
		}
		scheme := strings.ToLower(u.Scheme)
		if h.TLSRequired && scheme != "wss" {
			return "", "", ErrTLSDowngrade
		}
		httpScheme := "http"
		if scheme == "wss" {
			httpScheme = "https"
		}
		basePath := strings.TrimRight(u.Path, "/")
		basePath = strings.TrimSuffix(basePath, "/ws")
		httpCopy := *u
		httpCopy.Scheme = httpScheme
		httpCopy.Path = basePath
		httpCopy.RawPath = ""
		httpCopy.Fragment = ""
		httpURL = httpCopy.String()
	} else {
		return "", "", errors.New("hosts: no httpUrl, wsUrl, or address configured")
	}

	if h.TLSRequired {
		if !strings.HasPrefix(strings.ToLower(httpURL), "https://") || !strings.HasPrefix(strings.ToLower(wsURL), "wss://") {
			return "", "", ErrTLSDowngrade
		}
	}
	return httpURL, wsURL, nil
}

func resolveAddressEndpoints(raw string, tlsRequired bool) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("hosts: address is required")
	}
	if !strings.Contains(raw, "://") {
		if tlsRequired {
			raw = "https://" + raw
		} else {
			raw = "http://" + raw
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("hosts: invalid address %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https":
	case "ws":
		scheme = "http"
	case "wss":
		scheme = "https"
	default:
		return "", "", fmt.Errorf("hosts: unsupported URL scheme %q", u.Scheme)
	}
	if tlsRequired && scheme != "https" {
		return "", "", ErrTLSDowngrade
	}
	basePath := strings.TrimRight(u.Path, "/")
	basePath = strings.TrimSuffix(basePath, "/ws")

	httpCopy := *u
	httpCopy.Scheme = scheme
	httpCopy.Path = basePath
	httpCopy.RawPath = ""
	httpCopy.Fragment = ""
	httpURL := httpCopy.String()

	wsScheme := "ws"
	if scheme == "https" {
		wsScheme = "wss"
	}
	wsCopy := *u
	wsCopy.Scheme = wsScheme
	wsCopy.Path = basePath + "/ws"
	wsCopy.RawPath = ""
	wsCopy.Fragment = ""
	wsURL := wsCopy.String()
	return httpURL, wsURL, nil
}

func appendURLPath(baseURL, suffix string) (string, error) {
	trimmed := strings.TrimSpace(baseURL)
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("hosts: invalid URL %q", baseURL)
	}
	u.Path = strings.TrimRight(u.Path, "/") + suffix
	u.RawPath = ""
	u.Fragment = ""
	return u.String(), nil
}

func probeHealthz(ctx context.Context, httpClient *http.Client, baseURL string, tlsRequired bool) (protocol.HealthStatus, int64, error) {
	return probeHealthzWithHeaders(ctx, httpClient, baseURL, tlsRequired, nil)
}

func probeHealthzWithHeaders(ctx context.Context, httpClient *http.Client, baseURL string, tlsRequired bool, headers map[string]string) (protocol.HealthStatus, int64, error) {
	code, body, _, latencyMs, err := askHealthz(ctx, httpClient, httpBase(baseURL), tlsRequired, headers)
	if err != nil {
		return protocol.HealthStatus{}, latencyMs, err
	}
	status, err := readHealthz(code, body)
	return status, latencyMs, err
}

func addPath(u *url.URL, suffix string) {
	if u.Path += suffix; u.RawPath != "" {
		u.RawPath += suffix
	}
	u.Fragment = ""
}

// askHealthz fails if no whole answer came. base is the address that answered, which
// a redirect can have changed.
func askHealthz(ctx context.Context, httpClient *http.Client, baseURL string, tlsRequired bool, headers map[string]string) (code int, body []byte, base string, latencyMs int64, err error) {
	trimmed := strings.TrimSpace(baseURL)
	if tlsRequired && !strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		return 0, nil, "", 0, ErrTLSDowngrade
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return 0, nil, "", 0, fmt.Errorf("hosts: invalid healthz base URL %q", baseURL)
	}
	if tlsRequired && !strings.EqualFold(u.Scheme, "https") {
		return 0, nil, "", 0, ErrTLSDowngrade
	}
	addPath(u, "/healthz")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, nil, "", 0, err
	}
	for k, v := range headers {
		if k = strings.TrimSpace(k); k != "" {
			req.Header.Set(k, v)
		}
	}

	cli := client.StayOnHub(httpClient)
	start := time.Now()
	resp, err := cli.Do(req)
	latencyMs = time.Since(start).Milliseconds()
	if err != nil {
		return 0, nil, "", latencyMs, client.HubRequestError(err)
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	at := *u
	if resp.Request != nil {
		at = *resp.Request.URL
	}
	at.Path, at.RawPath = strings.TrimSuffix(at.Path, "/healthz"), strings.TrimSuffix(at.RawPath, "/healthz")
	return resp.StatusCode, body, at.String(), latencyMs, err
}

func readHealthz(code int, body []byte) (protocol.HealthStatus, error) {
	if code != http.StatusOK {
		return protocol.HealthStatus{}, fmt.Errorf("GET /healthz returned HTTP %d: %s", code, strings.TrimSpace(string(body[:min(len(body), 1024)])))
	}

	var status protocol.HealthStatus
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&status); err != nil {
		return protocol.HealthStatus{}, fmt.Errorf("decode /healthz: %w", err)
	}
	return status, nil
}

// address is where a daemon answers: a server, and a path on it.
type address struct {
	tls         bool
	authority   string // host and port as they were written
	path, query string
}

func addressOf(u *url.URL) address {
	return address{tls: u.Scheme == "https" || u.Scheme == "wss", authority: u.Host, path: u.EscapedPath(), query: u.RawQuery}
}

// parseAddress takes a saved address apart, without the /ws of a WebSocket. It
// refuses one with more to it, which url would not give back.
func parseAddress(raw string) (address, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return address{}, err
	}
	a := addressOf(u)
	prefix, isSocket := strings.CutSuffix(a.path, "/ws")
	if u.RawPath != "" || u.User != nil || u.Fragment != "" || isSocket != strings.HasPrefix(u.Scheme, "ws") || prefix != "" && prefix != path.Clean(prefix) || prefix == "/" {
		return address{}, errMoved
	}
	a.path = prefix
	return a, nil
}

// url is the address of suffix there. The scheme is http or ws.
func (a address) url(scheme, suffix string) string {
	if a.tls {
		scheme += "s"
	}
	u := scheme + "://" + a.authority + a.path + suffix
	if a.query != "" {
		u += "?" + a.query
	}
	return u
}

// httpBase is where novad's HTTP routes are for a saved address, also one of its
// WebSocket. That one keeps each slash: the login goes to exactly that path.
func httpBase(saved string) string {
	u, err := url.Parse(strings.TrimSpace(saved))
	if err != nil {
		return saved
	}
	if rest, isSocket := strings.CutPrefix(u.Scheme, "ws"); isSocket {
		u.Scheme, u.Path, u.RawPath = "http"+rest, strings.TrimSuffix(u.Path, "/ws"), strings.TrimSuffix(u.RawPath, "/ws")
	} else if u.RawPath == "" {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	return u.String()
}

// atServer is a saved address where a proxy moved its httpBase, which can only be to
// https and another port.
func atServer(saved, base string) string {
	u, err := url.Parse(strings.TrimSpace(saved))
	to, toErr := url.Parse(base)
	if err != nil || toErr != nil || base == httpBase(saved) {
		return saved
	}
	u.Host = to.Host
	if to.Scheme == "https" && !strings.HasPrefix(u.Scheme, "ws") {
		u.Scheme = "https"
	} else if to.Scheme == "https" {
		u.Scheme = "wss"
	}
	return u.String()
}

// loginClient is for requests with a login. It follows no redirect, as that would lead
// to an address that has proven nothing.
func (m *Manager) loginClient() *http.Client {
	cli := *m.httpClient
	cli.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
	return &cli
}

var errRedirect = errors.New("hosts: the machine redirects to another address")

// samePathClient follows a redirect only from http to https at the same server.
func (m *Manager) samePathClient() *http.Client {
	cli := client.StayOnHub(m.httpClient)
	stay := cli.CheckRedirect
	cli.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		from, to := addressOf(via[len(via)-1].URL), addressOf(req.URL)
		if from.path != to.path || from.query != to.query {
			return errRedirect
		}
		return stay(req, via)
	}
	return cli
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func mergeStringMaps(base, overlay map[string]string) map[string]string {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(overlay))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}

func cloneSSHConfig(in *protocol.HostSSHConfig) *protocol.HostSSHConfig {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneSandboxMeta(in *protocol.HostSandboxMeta) *protocol.HostSandboxMeta {
	if in == nil {
		return nil
	}
	cp := *in
	if len(in.CachedThreads) > 0 {
		cp.CachedThreads = append([]protocol.Thread(nil), in.CachedThreads...)
	}
	cp.CachedProjects = slices.Clone(in.CachedProjects)
	return &cp
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstNonZero(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstNonEmptySlice(a, b []string) []string {
	if len(a) > 0 {
		return append([]string(nil), a...)
	}
	if len(b) > 0 {
		return append([]string(nil), b...)
	}
	return nil
}
