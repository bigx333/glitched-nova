package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	mobileHubKeychainService      = "glitched-nova.hub"
	mobileDisableKeychainEnv      = "NOVA_DISABLE_KEYCHAIN"
	mobileLocalHubErrMsg          = "Mobile connects to a remote hub."
	mobileTailscaleAPIKeySecretID = "__tailscale_api_key__"
)

// mobileHubSecretStore stores remote hub tokens in Android Keystore / iOS
// Keychain via mygo.Secrets.Service("glitched-nova.hub"), falling back to
// client.FileHubSecretStore(dataDir) when native secrets are unavailable.
type mobileHubSecretStore struct {
	svc      mygo.SecretsModule
	fallback *client.FileHubSecretStore
	disabled atomic.Bool
}

var _ client.HubSecretStore = (*mobileHubSecretStore)(nil)

func newMobileHubSecretStore(dataDir string, allowSecrets bool) client.HubSecretStore {
	fallback := client.NewFileHubSecretStore(dataDir)
	if !allowSecrets || testing.Testing() || mobileEnvFlagTruthy(os.Getenv(mobileDisableKeychainEnv)) {
		return fallback
	}
	return &mobileHubSecretStore{
		svc:      mygo.Secrets.Service(mobileHubKeychainService),
		fallback: fallback,
	}
}

func (s *mobileHubSecretStore) Get(hubID string) (string, error) {
	hubID = strings.TrimSpace(hubID)
	if hubID == "" {
		return "", os.ErrNotExist
	}
	if !s.disabled.Load() {
		raw, err := s.svc.Get(hubID)
		if err == nil {
			tok := strings.TrimSpace(string(raw))
			if tok != "" {
				return tok, nil
			}
		} else if errors.Is(err, mygo.ErrSecretNotFound) {
			if tok, ferr := s.fallback.Get(hubID); ferr == nil && tok != "" {
				return tok, nil
			}
			return "", os.ErrNotExist
		} else {
			s.disabled.Store(true)
		}
	}
	return s.fallback.Get(hubID)
}

func (s *mobileHubSecretStore) Set(hubID, token string) error {
	hubID = strings.TrimSpace(hubID)
	token = strings.TrimSpace(token)
	if hubID == "" {
		return errors.New("mobile hub secret: hubID is required")
	}
	if token == "" {
		return s.Delete(hubID)
	}
	if !s.disabled.Load() {
		if err := s.svc.Set(hubID, []byte(token)); err == nil {
			_ = s.fallback.Delete(hubID)
			return nil
		}
		s.disabled.Store(true)
	}
	return s.fallback.Set(hubID, token)
}

func (s *mobileHubSecretStore) Delete(hubID string) error {
	hubID = strings.TrimSpace(hubID)
	if hubID == "" {
		return nil
	}
	_ = s.fallback.Delete(hubID)
	if !s.disabled.Load() {
		err := s.svc.Delete(hubID)
		if err == nil || errors.Is(err, mygo.ErrSecretNotFound) {
			return nil
		}
		s.disabled.Store(true)
	}
	return nil
}

// strictNativeSecretStore stores high-value keys (such as a Tailscale API key)
// strictly in Android Keystore / iOS Keychain via mygo.Secrets without ever
// falling back to a plaintext JSON file on disk.
type strictNativeSecretStore struct {
	svc mygo.SecretsModule
}

var _ client.HubSecretStore = (*strictNativeSecretStore)(nil)

func (s *strictNativeSecretStore) Get(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", os.ErrNotExist
	}
	raw, err := s.svc.Get(key)
	if err != nil {
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return "", os.ErrNotExist
		}
		return "", fmt.Errorf("secure storage unavailable: %w", err)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", os.ErrNotExist
	}
	return tok, nil
}

func (s *strictNativeSecretStore) Set(key, token string) error {
	key = strings.TrimSpace(key)
	token = strings.TrimSpace(token)
	if key == "" {
		return errors.New("secret key is required")
	}
	if token == "" {
		return s.Delete(key)
	}
	if err := s.svc.Set(key, []byte(token)); err != nil {
		return fmt.Errorf("secure storage unavailable: %w", err)
	}
	return nil
}

func (s *strictNativeSecretStore) Delete(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	if err := s.svc.Delete(key); err != nil && !errors.Is(err, mygo.ErrSecretNotFound) {
		return fmt.Errorf("remove from secure storage: %w", err)
	}
	return nil
}

// MobileHubManagerOptions configures a MobileHubManager.
type MobileHubManagerOptions struct {
	DataDir          string
	Store            *client.HubStore
	Secrets          client.HubSecretStore
	TailscaleSecrets client.HubSecretStore
	Backend          *clientBackend
	State            *state.AppState
	HTTPClient       *http.Client
	AllowKeychain    bool
	DiscoverHook     func(client.HubDiscoverOptions) client.HubDiscoverOptions
}

// MobileHubManager implements state.HubController and state.HubDiscoverer for
// Android and iOS clients. It connects exclusively to remote Mac or VPS novad
// hubs over HTTP/WS and never imports, spawns, or manages a local daemon.
type MobileHubManager struct {
	dataDir      string
	store        *client.HubStore
	secrets      client.HubSecretStore
	tsSecrets    client.HubSecretStore
	backend      *clientBackend
	state        *state.AppState
	httpClient   *http.Client
	discoverHook func(client.HubDiscoverOptions) client.HubDiscoverOptions
	push         *phonePush // nil if hubs can't send to this phone

	opMu        sync.Mutex
	connMu      sync.Mutex
	parentCtx   context.Context
	connCancel  context.CancelFunc
	streamDone  chan struct{}
	activeCli   *client.Client
	tailnetName string
}

var (
	_ state.HubController = (*MobileHubManager)(nil)
	_ state.HubDiscoverer = (*MobileHubManager)(nil)
)

// NewMobileHubManager constructs a remote-only hub manager backed by HubStore
// and native mobile secrets (Keystore/Keychain with file fallback).
func NewMobileHubManager(opts MobileHubManagerOptions) *MobileHubManager {
	dataDir := strings.TrimSpace(opts.DataDir)
	secrets := opts.Secrets
	if secrets == nil {
		secrets = newMobileHubSecretStore(dataDir, opts.AllowKeychain)
	}
	tsSecrets := opts.TailscaleSecrets
	if tsSecrets == nil {
		if opts.AllowKeychain && !testing.Testing() && !mobileEnvFlagTruthy(os.Getenv(mobileDisableKeychainEnv)) {
			tsSecrets = &strictNativeSecretStore{svc: mygo.Secrets.Service(mobileHubKeychainService)}
		} else if testing.Testing() {
			tsSecrets = secrets
		}
	}
	store := opts.Store
	if store == nil {
		store = client.NewHubStore(dataDir, secrets)
	}
	httpCli := opts.HTTPClient
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 15 * time.Second}
	}
	if opts.Backend != nil && dataDir != "" {
		if opts.Backend.ProviderCachePath() == "" {
			opts.Backend.SetProviderCachePath(filepath.Join(dataDir, client.ClientModelsCacheFileName))
		}
		if opts.Backend.ClientCachePath() == "" {
			opts.Backend.SetClientCachePath(filepath.Join(dataDir, client.ClientCacheFileName))
		}
	}
	return &MobileHubManager{
		dataDir:      dataDir,
		store:        store,
		secrets:      secrets,
		tsSecrets:    tsSecrets,
		backend:      opts.Backend,
		state:        opts.State,
		httpClient:   httpCli,
		discoverHook: opts.DiscoverHook,
	}
}

func (m *MobileHubManager) providerCachePath() string {
	if m == nil {
		return ""
	}
	if m.backend != nil {
		if p := m.backend.ProviderCachePath(); p != "" {
			return p
		}
	}
	if m.dataDir != "" {
		return filepath.Join(m.dataDir, client.ClientModelsCacheFileName)
	}
	return ""
}

// LoadInitialProfiles reads saved remote hub profiles from disk and populates
// AppState synchronously before the first UI frame, including any cached
// provider/model catalog for the active hub.
func (m *MobileHubManager) LoadInitialProfiles() {
	if m == nil || m.state == nil {
		return
	}
	views, activeID, err := m.ListHubs(context.Background())
	if err != nil {
		return
	}
	var (
		cachedProviders    []protocol.ProviderInfo
		hasCachedProviders bool
		cachedWS           client.ClientWorkspaceCache
		hasCachedWS        bool
	)
	if activeID != "" {
		if m.backend != nil {
			m.backend.SetActiveHubKey(activeID)
			cachedWS, hasCachedWS = m.backend.LoadCachedWorkspace(activeID)
		}
		cachedProviders, hasCachedProviders = client.LoadProviderCache(m.providerCachePath(), activeID)
	}
	m.dispatchUI(func() {
		m.applyMobileHubViewsOnUI(views, activeID)
		if hasCachedProviders {
			m.state.SetProviders(cachedProviders)
		}
		if hasCachedWS {
			applyCachedWorkspaceOnUI(m.state, cachedWS)
		}
	})
}

// Start connects to the currently active saved remote hub if one exists.
// When no remote hub is active yet (fresh phone launch), it stays cleanly
// disconnected so the mobile onboarding screen renders with any saved hubs.
//
// Connections, also later ones, live as long as ctx does.
func (m *MobileHubManager) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.connMu.Lock()
	m.parentCtx = ctx
	m.connMu.Unlock()
	return m.connectActiveLocked(ctx)
}

func (m *MobileHubManager) connectActiveLocked(ctx context.Context) error {
	active, err := m.store.Active()
	if err != nil {
		views, activeID := m.snapshotRemoteViewsLocked("")
		m.markDisconnectedOnUI(err, views, activeID)
		return err
	}
	if active.Kind != client.HubKindRemote || strings.EqualFold(active.ID, client.LocalHubID) {
		views, _ := m.snapshotRemoteViewsLocked("")
		if m.state != nil {
			m.dispatchUI(func() {
				m.applyMobileHubViewsOnUI(views, "")
				m.state.SetConnection(state.ConnDisconnected)
				m.state.ConnectionError = ""
				m.state.HubSwitching = false
			})
		}
		return nil
	}
	return m.connectTargetLocked(ctx, active, false)
}

// ListHubs implements state.HubController, returning only remote hubs.
func (m *MobileHubManager) ListHubs(_ context.Context) ([]state.HubProfileView, string, error) {
	if m == nil || m.store == nil {
		return nil, "", nil
	}
	profiles, activeID, err := m.store.List()
	if err != nil {
		return nil, "", err
	}
	if strings.EqualFold(strings.TrimSpace(activeID), client.LocalHubID) {
		activeID = ""
	}
	views := make([]state.HubProfileView, 0, len(profiles))
	activeFound := false
	for _, p := range profiles {
		if p.Kind != client.HubKindRemote || strings.EqualFold(strings.TrimSpace(p.ID), client.LocalHubID) {
			continue
		}
		isActive := activeID != "" && p.ID == activeID
		if isActive {
			activeFound = true
		}
		views = append(views, mobileHubProfileToView(p, isActive))
	}
	if !activeFound {
		activeID = ""
	}
	return views, activeID, nil
}

// SwitchHub implements state.HubController. Selecting "local" returns a clear
// error explaining that mobile connects to a remote Mac or VPS hub.
func (m *MobileHubManager) SwitchHub(ctx context.Context, hubID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	hubID = strings.TrimSpace(hubID)
	if hubID == "" {
		return fmt.Errorf("%w: empty hub id", client.ErrHubNotFound)
	}
	if strings.EqualFold(hubID, client.LocalHubID) {
		return errors.New(mobileLocalHubErrMsg)
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()

	return m.switchHubLocked(ctx, hubID)
}

func (m *MobileHubManager) switchHubLocked(ctx context.Context, hubID string) error {
	if strings.EqualFold(strings.TrimSpace(hubID), client.LocalHubID) {
		return errors.New(mobileLocalHubErrMsg)
	}
	target, ok, err := m.store.Get(hubID)
	if err != nil {
		return err
	}
	if !ok {
		target, ok, err = m.store.Resolve(hubID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", client.ErrHubNotFound, hubID)
		}
	}
	if target.Kind != client.HubKindRemote || strings.EqualFold(target.ID, client.LocalHubID) {
		return errors.New(mobileLocalHubErrMsg)
	}
	if err := m.store.SetActive(target.ID); err != nil {
		return err
	}
	return m.connectTargetLocked(ctx, target, true)
}

// AddAndConnectHub implements state.HubController via client.RedeemPairingCode
// or client.TestHubAuth, persisting the remote profile and token in HubStore.
func (m *MobileHubManager) AddAndConnectHub(ctx context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	httpBase, err := m.resolveConnectAddress(ctx, params.Address)
	if err != nil {
		return state.HubProfileView{}, err
	}

	pairCode := strings.TrimSpace(params.PairingCode)
	token := strings.TrimSpace(params.Token)
	tokenHeader := strings.TrimSpace(params.TokenHeader)
	displayName := strings.TrimSpace(params.Name)

	var prof client.HubProfile
	switch {
	case pairCode != "":
		redeemed, health, err := client.RedeemPairingCode(ctx, m.httpClient, httpBase, pairCode, mobileHubClientLabel())
		if err != nil {
			return state.HubProfileView{}, err
		}
		token = redeemed.Token
		prof = buildMobileHubProfileFromRedeem(httpBase, displayName, tokenHeader, redeemed, health)

	case token != "":
		health, info, err := client.TestHubAuth(ctx, m.httpClient, httpBase, token, tokenHeader, "")
		if err != nil {
			return state.HubProfileView{}, err
		}
		prof = buildMobileHubProfileFromAuth(httpBase, displayName, tokenHeader, health, info)

	default:
		return state.HubProfileView{}, errors.New("enter a pairing code or bearer token")
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()

	if existing := m.findSavedRemoteLocked(prof.HostID, httpBase); existing != nil {
		prof.ID = existing.ID
		if strings.TrimSpace(params.Name) == "" && existing.Name != "" {
			prof.Name = existing.Name
		}
	}

	saved, err := m.store.Save(prof, token)
	if err != nil {
		return state.HubProfileView{}, err
	}

	view := mobileHubProfileToView(saved, false)
	if params.Activate {
		if err := m.switchHubLocked(ctx, saved.ID); err != nil {
			return view, err
		}
		view.Active = true
		if latest, ok, gerr := m.store.Get(saved.ID); gerr == nil && ok {
			view = mobileHubProfileToView(latest, true)
		}
		return view, nil
	}

	views, activeID := m.snapshotRemoteViewsLocked("")
	if m.state != nil {
		m.dispatchUI(func() {
			m.applyMobileHubViewsOnUI(views, activeID)
		})
	}
	return view, nil
}

// TestHub implements state.HubController without consuming a pairing code.
func (m *MobileHubManager) TestHub(ctx context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	httpBase, err := m.resolveConnectAddress(ctx, params.Address)
	if err != nil {
		return state.HubProfileView{}, err
	}

	token := strings.TrimSpace(params.Token)
	tokenHeader := strings.TrimSpace(params.TokenHeader)
	hostFallback := mobileHostFromAddress(httpBase)

	if token != "" {
		health, info, err := client.TestHubAuth(ctx, m.httpClient, httpBase, token, tokenHeader, "")
		if err != nil {
			return state.HubProfileView{}, err
		}
		return state.HubProfileView{
			Name:        mobileNonEmpty(strings.TrimSpace(params.Name), hostFallback),
			Kind:        string(client.HubKindRemote),
			Address:     httpBase,
			TokenHeader: tokenHeader,
			HostID:      mobileNonEmpty(info.HostID, health.HostID),
			Hostname:    hostFallback,
			Platform:    mobileNonEmpty(info.Platform, health.Platform),
			Arch:        mobileNonEmpty(info.Arch, health.Arch),
			Version:     mobileNonEmpty(info.Version, health.Version),
		}, nil
	}

	health, err := client.ProbeHub(ctx, m.httpClient, httpBase, "")
	if err != nil {
		return state.HubProfileView{}, err
	}
	return state.HubProfileView{
		Name:     mobileNonEmpty(strings.TrimSpace(params.Name), hostFallback),
		Kind:     string(client.HubKindRemote),
		Address:  httpBase,
		HostID:   health.HostID,
		Hostname: hostFallback,
		Platform: health.Platform,
		Arch:     health.Arch,
		Version:  health.Version,
	}, nil
}

// RemoveHub implements state.HubController. If the removed hub was active, the
// active connection is closed and the app returns cleanly to the disconnected
// onboarding/saved-hubs state without attempting to start a local daemon.
func (m *MobileHubManager) RemoveHub(ctx context.Context, hubID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	hubID = strings.TrimSpace(hubID)
	if strings.EqualFold(hubID, client.LocalHubID) {
		return errors.New(mobileLocalHubErrMsg)
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()

	wasActive := false
	if active, err := m.store.Active(); err == nil && active.ID == hubID {
		wasActive = true
	}
	if m.state != nil && m.state.ActiveHub.ID == hubID {
		wasActive = true
	}

	forgotten := forgottenHub{id: hubID}
	var dialErr error
	if m.push != nil {
		forgotten.call, forgotten.done, dialErr = m.dialForPush(hubID) // while its token is known
	}
	if err := m.store.Delete(hubID); err != nil {
		return err
	}
	if m.push != nil && dialErr == nil {
		defer m.push.forget(forgotten) // once it is no longer in use
	}
	if m.backend != nil {
		m.backend.RemoveHubCache(hubID)
	} else if m.dataDir != "" {
		_ = client.RemoveClientCacheForHub(filepath.Join(m.dataDir, client.ClientCacheFileName), hubID)
	}

	defer m.dispatchUI(func() {
		if m.state != nil {
			m.state.ForgetHubDrafts(hubID)
			m.state.ForgetHubUnsent(hubID)
		}
	})
	if wasActive {
		m.stopActiveConnectionLocked(nil)
		views, _ := m.snapshotRemoteViewsLocked("")
		if m.state != nil {
			m.dispatchUI(func() {
				m.state.SwitchToHub(state.HubProfileView{})
				m.applyMobileHubViewsOnUI(views, "")
				m.state.SetConnection(state.ConnDisconnected)
				m.state.ConnectionError = ""
				m.state.HubSwitching = false
			})
		}
		return nil
	}

	views, activeID := m.snapshotRemoteViewsLocked("")
	if m.state != nil {
		m.dispatchUI(func() {
			m.applyMobileHubViewsOnUI(views, activeID)
		})
	}
	return nil
}

// JoinCurrentHubAsPeer implements state.HubController. Phones do not run a
// local daemon peer.
func (m *MobileHubManager) JoinCurrentHubAsPeer(_ context.Context, _ string) (protocol.Host, error) {
	return protocol.Host{}, errors.New(mobileLocalHubErrMsg)
}

// HasTailscaleAPIKey reports whether a Tailscale API key is saved in native secure storage.
func (m *MobileHubManager) HasTailscaleAPIKey() bool {
	if m == nil || m.tsSecrets == nil {
		return false
	}
	tok, err := m.tsSecrets.Get(mobileTailscaleAPIKeySecretID)
	return err == nil && strings.TrimSpace(tok) != ""
}

// SetTailscaleAPIKey saves or clears the optional Tailscale API key used to
// scan all Tailscale tailnet peers from mobile (including over cellular/5G).
// Production mobile builds require native Keystore/Keychain storage and refuse
// to fall back to plaintext JSON on disk.
func (m *MobileHubManager) SetTailscaleAPIKey(token string) error {
	if m == nil || m.tsSecrets == nil {
		return errors.New("native secure storage is required to save a Tailscale API key")
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return m.tsSecrets.Delete(mobileTailscaleAPIKeySecretID)
	}
	return m.tsSecrets.Set(mobileTailscaleAPIKeySecretID, token)
}

// DiscoverHubs implements state.HubDiscoverer, scanning Tailscale (MagicDNS,
// Quad100, optional Tailscale API key, and connected-hub peer discovery) plus
// local mDNS (promoted to Tailscale URLs when available).
func (m *MobileHubManager) DiscoverHubs(ctx context.Context) (state.HubDiscoverResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var saved []client.HubProfile
	if m != nil && m.store != nil {
		if profiles, _, err := m.store.List(); err == nil {
			saved = profiles
		}
	}
	var tsKey string
	if m != nil && m.tsSecrets != nil {
		if tok, err := m.tsSecrets.Get(mobileTailscaleAPIKeySecretID); err == nil {
			tsKey = strings.TrimSpace(tok)
		}
	}

	var extra []client.DiscoveredHub
	if m != nil {
		m.connMu.Lock()
		cli := m.activeCli
		m.connMu.Unlock()
		if cli != nil {
			rpcCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			var tsRes protocol.HostDiscoverTailscaleResult
			if err := cli.Call(rpcCtx, protocol.MethodHostDiscoverTailscale, protocol.HostDiscoverTailscaleParams{
				ProbeNova: true,
				NovaOnly:  true,
			}, &tsRes); err == nil {
				for _, peer := range tsRes.Peers {
					if !peer.NovaDetected || strings.TrimSpace(peer.HTTPURL) == "" || strings.TrimSpace(peer.NovaHostID) == "" {
						continue
					}
					tsIP := ""
					if len(peer.TailscaleIPs) > 0 {
						tsIP = peer.TailscaleIPs[0]
					}
					extra = append(extra, client.DiscoveredHub{
						Name:             mobileNonEmpty(peer.HostName, peer.DNSName, tsIP),
						Address:          peer.HTTPURL,
						HostID:           peer.NovaHostID,
						Hostname:         peer.HostName,
						Platform:         peer.OS,
						Version:          peer.Version,
						Source:           "tailscale-hub",
						TailscaleDNS:     peer.DNSName,
						TailscaleIP:      tsIP,
						PairingMode:      peer.PairingMode,
						PairingExpiresAt: peer.PairingExpiresAt,
					})
				}
			}
			cancel()
		}
	}

	opts := client.HubDiscoverOptions{
		HTTPClient:      m.httpClient,
		TailscaleAPIKey: tsKey,
		SavedHubs:       saved,
		ExtraCandidates: extra,
	}
	if m != nil && m.discoverHook != nil {
		opts = m.discoverHook(opts)
	}

	res := client.DiscoverHubs(ctx, opts)
	if m != nil && res.Tailscale.TailnetName != "" {
		m.connMu.Lock()
		m.tailnetName = res.Tailscale.TailnetName
		m.connMu.Unlock()
	}

	views := make([]state.DiscoveredHubView, 0, len(res.Hubs))
	for _, h := range res.Hubs {
		views = append(views, state.DiscoveredHubView{
			Name:             h.Name,
			Address:          h.Address,
			HostID:           h.HostID,
			Hostname:         h.Hostname,
			Platform:         h.Platform,
			Arch:             h.Arch,
			Version:          h.Version,
			Source:           h.Source,
			TailscaleDNS:     h.TailscaleDNS,
			TailscaleIP:      h.TailscaleIP,
			LatencyMs:        h.LatencyMs,
			PairingMode:      h.PairingMode,
			PairingExpiresAt: h.PairingExpiresAt,
			SavedHubID:       h.SavedHubID,
		})
	}
	return state.HubDiscoverResult{
		Hubs:            views,
		TailscaleActive: res.Tailscale.Active,
		TailnetName:     res.Tailscale.TailnetName,
		HasTailscaleKey: res.HasTailscaleKey,
		Warning:         res.Warning,
	}, nil
}

func (m *MobileHubManager) resolveConnectAddress(ctx context.Context, raw string) (string, error) {
	suffix := ""
	if m != nil {
		m.connMu.Lock()
		suffix = m.tailnetName
		m.connMu.Unlock()
		if suffix == "" && m.store != nil {
			if profiles, _, err := m.store.List(); err == nil {
				for _, p := range profiles {
					host := strings.ToLower(strings.TrimSuffix(mobileHostFromAddress(p.Address), "."))
					if strings.HasSuffix(host, ".ts.net") {
						if _, rest, ok := strings.Cut(host, "."); ok && strings.HasSuffix(rest, ".ts.net") {
							suffix = rest
							break
						}
					}
				}
			}
		}
	}
	return client.ResolveHubAddress(ctx, m.httpClient, raw, suffix)
}

// Reconnect probes or reconnects the active client after app foreground/resume,
// or connects to the active saved remote hub if not currently connected. ctx
// limits only the attempt: what it connects lives as long as Start's context.
// Before Start it does nothing, since Start connects.
func (m *MobileHubManager) Reconnect(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.connMu.Lock()
	cli, started := m.activeCli, m.parentCtx != nil
	m.connMu.Unlock()
	if cli != nil {
		return cli.ProbeOrReconnect(ctx)
	}
	if !started {
		return nil
	}

	// The app becomes active while Start still connects. Wait for that, and
	// connect only if it failed.
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.connMu.Lock()
	connected, parent := m.activeCli != nil, m.parentCtx
	m.connMu.Unlock()
	if connected {
		return nil
	}
	if err := cmp.Or(parent.Err(), ctx.Err()); err != nil {
		return err
	}
	return m.connectActiveLocked(ctx)
}

// Close tears down the active connection and background event stream cleanly.
func (m *MobileHubManager) Close() {
	if m == nil {
		return
	}
	m.opMu.Lock()
	m.stopActiveConnectionLocked(nil)
	if m.backend != nil {
		m.backend.CloseClientCache()
	}
	m.opMu.Unlock()
}

func (m *MobileHubManager) connectTargetLocked(ctx context.Context, target client.HubProfile, resetState bool) error {
	if target.Kind != client.HubKindRemote || strings.EqualFold(target.ID, client.LocalHubID) {
		return errors.New(mobileLocalHubErrMsg)
	}

	if m.state != nil {
		m.dispatchUI(func() {
			m.state.HubSwitching = true
			m.state.SetConnection(state.ConnReconnecting)
			m.state.ConnectionError = ""
		})
	}

	m.stopActiveConnectionLocked(&pushLink{hub: target.ID})

	m.connMu.Lock()
	parentCtx := m.parentCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	m.connMu.Unlock()

	views, activeID := m.snapshotRemoteViewsLocked(target.ID)
	var (
		cachedWS    client.ClientWorkspaceCache
		hasCachedWS bool
	)
	if m.backend != nil {
		m.backend.SetActiveHubKey(target.ID)
		cachedWS, hasCachedWS = m.backend.LoadCachedWorkspace(target.ID)
	}
	cachedProviders, hasCachedProviders := client.LoadProviderCache(m.providerCachePath(), target.ID)
	if m.state != nil {
		m.dispatchUI(func() {
			prevActiveID := m.state.ActiveHub.ID
			if resetState {
				m.state.SwitchToHub(mobileHubProfileToView(target, true))
			}
			m.applyMobileHubViewsOnUI(views, activeID)
			if hasCachedProviders && (resetState || !m.state.ProvidersLoaded || prevActiveID != activeID) {
				m.state.SetProviders(cachedProviders)
			}
			if hasCachedWS && (resetState || prevActiveID != activeID || len(m.state.Threads) == 0) {
				applyCachedWorkspaceOnUI(m.state, cachedWS)
			}
		})
	}

	tok, err := m.store.TokenFor(target.ID)
	if err != nil || strings.TrimSpace(tok) == "" {
		missingErr := fmt.Errorf("missing credentials for remote hub %q; re-pair or provide a token", mobileNonEmpty(target.Name, target.Address))
		m.markDisconnectedOnUI(missingErr, views, activeID)
		return missingErr
	}

	tokenHeader := strings.TrimSpace(target.TokenHeader)
	bootstrap := client.RemoteBootstrap(target.Address, tok, tokenHeader, target.HostID, m.httpClient)

	connCtx, connCancel := context.WithCancel(parentCtx)

	hubID := target.ID
	var cli *client.Client
	cli, err = client.New(client.Options{
		Bootstrap:   bootstrap,
		HTTPClient:  m.httpClient,
		TokenHeader: tokenHeader,
		Unreached:   explainHubError,
		OnStateChange: func(cs client.State) {
			if connCtx.Err() != nil || m.state == nil {
				return
			}
			m.connMu.Lock()
			if connCtx.Err() == nil { // stopActiveConnectionLocked has the same lock
				link := &pushLink{hub: hubID}
				if cli.State() == client.StateConnected { // cs may be late
					link.call = cli.Call
				}
				m.push.change(func(w *pushWant) { w.link = link })
			}
			m.connMu.Unlock()
			m.dispatchUI(func() {
				if connCtx.Err() != nil {
					return
				}
				switch cs {
				case client.StateConnected:
					m.state.SetConnection(state.ConnConnected)
					m.state.ConnectionError = ""
				case client.StateConnecting, client.StateReconnecting:
					m.state.SetConnection(state.ConnReconnecting)
				default:
					m.state.SetConnection(state.ConnDisconnected)
				}
			})
		},
	})
	if err != nil {
		connCancel()
		m.markDisconnectedOnUI(err, views, activeID)
		return err
	}

	if err := cli.Connect(ctx); err != nil {
		connCancel()
		m.push.change(func(w *pushWant) { w.link = &pushLink{hub: hubID} })
		_ = cli.Close()
		if parentCtx.Err() != nil {
			m.clearSwitchingOnUI()
			return parentCtx.Err()
		}
		m.markDisconnectedOnUI(err, views, activeID)
		return err
	}

	infoCtx, infoCancel := context.WithTimeout(ctx, 5*time.Second)
	if info, ierr := cli.DaemonInfo(infoCtx); ierr == nil && info != nil {
		target = mobileMergeDaemonInfo(target, *info)
		target.LastConnectedAt = time.Now().UTC()
		if updated, serr := m.store.Save(target, ""); serr == nil {
			target = updated
		}
	}
	infoCancel()

	if m.backend != nil {
		m.backend.SetClient(cli)
	}

	streamDone := make(chan struct{})
	m.connMu.Lock()
	m.connCancel = connCancel
	m.streamDone = streamDone
	m.activeCli = cli
	m.connMu.Unlock()

	refreshedViews, refreshedActiveID := m.snapshotRemoteViewsLocked(target.ID)
	if m.state != nil {
		m.dispatchUI(func() {
			m.applyMobileHubViewsOnUI(refreshedViews, refreshedActiveID)
			m.state.SetConnection(state.ConnConnected)
			m.state.ConnectionError = ""
			m.state.HubSwitching = false
		})
	}

	if m.backend != nil && m.state != nil {
		m.backend.startSession(ctx, connCtx, m.state, target.ID, streamDone)
	} else {
		close(streamDone)
	}

	return nil
}

// dialForPush calls a saved hub on a connection of its own, made with the first
// call.
func (m *MobileHubManager) dialForPush(hubID string) (call pushCall, done func(), err error) {
	target, ok, err := m.store.Get(hubID)
	if err != nil || !ok {
		return nil, nil, cmp.Or(err, client.ErrHubNotFound)
	}
	token, err := m.store.TokenFor(hubID)
	if err != nil {
		return nil, nil, err
	}
	header := strings.TrimSpace(target.TokenHeader)
	cli, err := client.New(client.Options{
		Bootstrap:  client.RemoteBootstrap(target.Address, token, header, target.HostID, m.httpClient),
		HTTPClient: m.httpClient, TokenHeader: header,
	})
	if err != nil {
		return nil, nil, err
	}
	return func(ctx context.Context, method string, params, result any) error {
		if err := cli.Connect(ctx); err != nil {
			return err
		}
		return cli.Call(ctx, method, params, result)
	}, func() { _ = cli.Close() }, nil
}

// stopActiveConnectionLocked ends the connection to the hub in use. next is of the
// one that is in use from then on, or nil for none.
func (m *MobileHubManager) stopActiveConnectionLocked(next *pushLink) {
	m.connMu.Lock()
	prevCancel := m.connCancel
	prevDone := m.streamDone
	prevCli := m.activeCli
	m.connCancel = nil
	m.streamDone = nil
	m.activeCli = nil
	if prevCancel != nil {
		prevCancel()
	}
	m.push.change(func(w *pushWant) { w.link = next })
	m.connMu.Unlock()

	if m.backend != nil {
		m.backend.SetClient(nil)
	}
	if prevCli != nil {
		_ = prevCli.Close()
	}
	if prevDone != nil {
		select {
		case <-prevDone:
		case <-time.After(3 * time.Second):
		}
	}
}

func (m *MobileHubManager) snapshotRemoteViewsLocked(overrideActiveID string) ([]state.HubProfileView, string) {
	if m.store == nil {
		return nil, ""
	}
	profiles, activeID, err := m.store.List()
	if err != nil {
		return nil, ""
	}
	if overrideActiveID != "" {
		activeID = overrideActiveID
	}
	if strings.EqualFold(strings.TrimSpace(activeID), client.LocalHubID) {
		activeID = ""
	}
	views := make([]state.HubProfileView, 0, len(profiles))
	activeFound := false
	for _, p := range profiles {
		if p.Kind != client.HubKindRemote || strings.EqualFold(strings.TrimSpace(p.ID), client.LocalHubID) {
			continue
		}
		isActive := activeID != "" && p.ID == activeID
		if isActive {
			activeFound = true
		}
		views = append(views, mobileHubProfileToView(p, isActive))
	}
	if !activeFound {
		activeID = ""
	}
	return views, activeID
}

func (m *MobileHubManager) applyMobileHubViewsOnUI(views []state.HubProfileView, activeID string) {
	if m.state == nil {
		return
	}
	if activeID != "" {
		m.state.ApplyHubProfiles(views, activeID)
		return
	}
	cloned := make([]state.HubProfileView, len(views))
	copy(cloned, views)
	for i := range cloned {
		cloned[i].Active = false
	}
	m.state.SavedHubs = cloned
	m.state.SetActiveHub(state.HubProfileView{})
}

func (m *MobileHubManager) findSavedRemoteLocked(_ string, httpBase string) *client.HubProfile {
	profiles, _, err := m.store.List()
	if err != nil {
		return nil
	}
	for i := range profiles {
		if profiles[i].Kind == client.HubKindRemote && strings.EqualFold(strings.TrimRight(profiles[i].Address, "/"), strings.TrimRight(httpBase, "/")) {
			cp := profiles[i]
			return &cp
		}
	}
	return nil
}

func (m *MobileHubManager) dispatchUI(fn func()) {
	if fn == nil {
		return
	}
	if m.backend != nil {
		m.backend.dispatchUI(m.state, fn)
		return
	}
	if m.state != nil {
		m.state.Dispatch(fn)
		return
	}
	fn()
}

func (m *MobileHubManager) markDisconnectedOnUI(err error, views []state.HubProfileView, activeID string) {
	if m.state == nil {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	m.dispatchUI(func() {
		m.applyMobileHubViewsOnUI(views, activeID)
		m.state.SetConnection(state.ConnDisconnected)
		m.state.ConnectionError = msg
		m.state.HubSwitching = false
	})
}

func (m *MobileHubManager) clearSwitchingOnUI() {
	if m.state == nil {
		return
	}
	m.dispatchUI(func() {
		m.state.HubSwitching = false
	})
}

func buildMobileHubProfileFromRedeem(httpBase, displayName, tokenHeader string, redeemed protocol.HostPairRedeemResult, health protocol.HealthStatus) client.HubProfile {
	hostname := mobileNonEmpty(strings.TrimSpace(redeemed.Name), strings.TrimSpace(health.Hostname), mobileHostFromAddress(httpBase))
	name := mobileNonEmpty(strings.TrimSpace(displayName), hostname)
	return client.HubProfile{
		Name:        name,
		Kind:        client.HubKindRemote,
		Address:     httpBase,
		TokenHeader: strings.TrimSpace(tokenHeader),
		HostID:      mobileNonEmpty(strings.TrimSpace(redeemed.HostID), strings.TrimSpace(health.HostID)),
		Hostname:    hostname,
		Platform:    mobileNonEmpty(strings.TrimSpace(redeemed.Platform), strings.TrimSpace(health.Platform)),
		Arch:        mobileNonEmpty(strings.TrimSpace(redeemed.Arch), strings.TrimSpace(health.Arch)),
		Version:     mobileNonEmpty(strings.TrimSpace(redeemed.Version), strings.TrimSpace(health.Version)),
	}
}

func buildMobileHubProfileFromAuth(httpBase, displayName, tokenHeader string, health protocol.HealthStatus, info protocol.DaemonInfo) client.HubProfile {
	hostname := mobileNonEmpty(strings.TrimSpace(health.Hostname), mobileHostFromAddress(httpBase))
	name := mobileNonEmpty(strings.TrimSpace(displayName), hostname)
	return client.HubProfile{
		Name:        name,
		Kind:        client.HubKindRemote,
		Address:     httpBase,
		TokenHeader: strings.TrimSpace(tokenHeader),
		HostID:      mobileNonEmpty(strings.TrimSpace(info.HostID), strings.TrimSpace(health.HostID)),
		Hostname:    hostname,
		Platform:    mobileNonEmpty(strings.TrimSpace(info.Platform), strings.TrimSpace(health.Platform)),
		Arch:        mobileNonEmpty(strings.TrimSpace(info.Arch), strings.TrimSpace(health.Arch)),
		Version:     mobileNonEmpty(strings.TrimSpace(info.Version), strings.TrimSpace(health.Version)),
	}
}

func mobileMergeDaemonInfo(p client.HubProfile, info protocol.DaemonInfo) client.HubProfile {
	if id := strings.TrimSpace(info.HostID); id != "" && p.HostID == "" {
		p.HostID = id
	}
	if plat := strings.TrimSpace(info.Platform); plat != "" {
		p.Platform = plat
	}
	if arch := strings.TrimSpace(info.Arch); arch != "" {
		p.Arch = arch
	}
	if ver := strings.TrimSpace(info.Version); ver != "" {
		p.Version = ver
	}
	return p
}

func mobileHubProfileToView(p client.HubProfile, active bool) state.HubProfileView {
	return state.HubProfileView{
		ID:          p.ID,
		Name:        strings.TrimSpace(p.Name),
		Kind:        string(p.Kind),
		Address:     p.Address,
		TokenHeader: p.TokenHeader,
		HostID:      p.HostID,
		Hostname:    p.Hostname,
		Platform:    p.Platform,
		Arch:        p.Arch,
		Version:     p.Version,
		Active:      active,
	}
}

func mobileHubClientLabel() string {
	switch runtime.GOOS {
	case "android":
		return "Glitched Nova Android"
	case "ios":
		return "Glitched Nova iOS"
	default:
		return "Glitched Nova Mobile"
	}
}

func mobileHostFromAddress(httpBase string) string {
	if u, err := url.Parse(strings.TrimSpace(httpBase)); err == nil && u.Host != "" {
		if h := strings.TrimSpace(u.Hostname()); h != "" {
			return h
		}
		return u.Host
	}
	return strings.TrimSpace(httpBase)
}

func mobileNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func mobileEnvFlagTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
