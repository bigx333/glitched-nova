//go:build !android && !ios

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	envHubURL   = "NOVA_HUB_URL"
	envHubToken = "NOVA_HUB_TOKEN"
)

// hubLaunchOverride captures CLI/environment overrides that target a specific
// Nova control hub at startup without launching a local daemon.
type hubLaunchOverride struct {
	HubURL      string
	PairCode    string
	TokenEnv    string
	TokenFile   string
	TokenHeader string
}

func (o *hubLaunchOverride) active() bool {
	return o != nil && strings.TrimSpace(o.HubURL) != ""
}

// newHubSecretStore returns the desktop hub token store backed by an atomic
// 0600 JSON file ({dataDir}/hub-secrets.json). Desktop builds avoid OS Keychain
// prompts on ad-hoc signed binaries; mobile builds keep OS Keychain/Keystore in
// mobile_hub.go.
func newHubSecretStore(dataDir string, _ bool) client.HubSecretStore {
	return client.NewFileHubSecretStore(dataDir)
}

// HubManager manages Nova's active control server lifecycle across the local
// daemon and saved remote VPS hubs, implementing state.HubController.
type HubManager struct {
	store      *client.HubStore
	backend    *clientBackend
	state      *state.AppState
	paths      lifecycle.Paths
	buildID    string
	httpClient *http.Client

	// Optional hooks primarily for deterministic tests.
	localBootstrapOverride client.BootstrapFunc
	tailscaleDiscoverFn    func(ctx context.Context) (protocol.HostDiscoverTailscaleResult, error)

	opMu       sync.Mutex
	connMu     sync.Mutex
	parentCtx  context.Context
	connCancel context.CancelFunc
	streamDone chan struct{}
	activeCli  *client.Client
	daemonMgr  *lifecycle.DaemonManager
	adhocHub   *client.HubProfile
	// shown is the hub that the app shows or tries to show. With --hub it
	// isn't the one that hubs.json has for the next start.
	shown *hubTarget
}

// hubTarget is what connectTargetLocked was asked to connect to.
type hubTarget struct {
	profile client.HubProfile
	token   string
	adhoc   bool
}

var _ state.HubController = (*HubManager)(nil)

type hubManagerOptions struct {
	Store                  *client.HubStore
	Backend                *clientBackend
	State                  *state.AppState
	Paths                  lifecycle.Paths
	BuildID                string
	HTTPClient             *http.Client
	AllowKeychain          bool
	LocalBootstrapOverride client.BootstrapFunc
	TailscaleDiscoverFn    func(ctx context.Context) (protocol.HostDiscoverTailscaleResult, error)
}

func newHubManager(opts hubManagerOptions) *HubManager {
	store := opts.Store
	if store == nil {
		store = client.NewHubStore(opts.Paths.DataDir, newHubSecretStore(opts.Paths.DataDir, opts.AllowKeychain))
	}
	httpCli := opts.HTTPClient
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 15 * time.Second}
	}
	if opts.Backend != nil && strings.TrimSpace(opts.Paths.DataDir) != "" {
		dir := strings.TrimSpace(opts.Paths.DataDir)
		if opts.Backend.ProviderCachePath() == "" {
			opts.Backend.SetProviderCachePath(filepath.Join(dir, client.ClientModelsCacheFileName))
		}
		if opts.Backend.ClientCachePath() == "" {
			opts.Backend.SetClientCachePath(filepath.Join(dir, client.ClientCacheFileName))
		}
	}
	return &HubManager{
		store:                  store,
		backend:                opts.Backend,
		state:                  opts.State,
		paths:                  opts.Paths,
		buildID:                opts.BuildID,
		httpClient:             httpCli,
		localBootstrapOverride: opts.LocalBootstrapOverride,
		tailscaleDiscoverFn:    opts.TailscaleDiscoverFn,
	}
}

func hubCacheKey(id, address string) string {
	id = strings.TrimSpace(id)
	if id == "adhoc-remote" && strings.TrimSpace(address) != "" {
		return strings.TrimSpace(address)
	}
	return id
}

func (m *HubManager) providerCachePath() string {
	if m == nil {
		return ""
	}
	if m.backend != nil {
		if p := m.backend.ProviderCachePath(); p != "" {
			return p
		}
	}
	if dir := strings.TrimSpace(m.paths.DataDir); dir != "" {
		return filepath.Join(dir, client.ClientModelsCacheFileName)
	}
	return ""
}

// LoadInitialProfiles reads saved hub profiles from disk and populates AppState
// synchronously before the first UI frame so the top-bar pill and Settings reflect
// the active hub immediately, and hydrates cached providers/models on Frame 1.
func (m *HubManager) LoadInitialProfiles() {
	if m == nil || m.state == nil {
		return
	}
	list, activeID, err := m.ListHubs(context.Background())
	if err != nil {
		return
	}
	activeAddr := ""
	for _, h := range list {
		if h.ID == activeID {
			activeAddr = h.Address
			break
		}
	}
	cacheKey := hubCacheKey(activeID, activeAddr)
	var (
		cachedWS    client.ClientWorkspaceCache
		hasCachedWS bool
	)
	if m.backend != nil {
		m.backend.SetActiveHubKey(cacheKey)
		cachedWS, hasCachedWS = m.backend.LoadCachedWorkspace(cacheKey)
	}
	cachedProviders, hasCachedProviders := client.LoadProviderCache(m.providerCachePath(), cacheKey)
	m.dispatchUI(func() {
		m.state.ApplyHubProfiles(list, activeID)
		if hasCachedProviders {
			m.state.SetProviders(cachedProviders)
		}
		if hasCachedWS {
			applyCachedWorkspaceOnUI(m.state, cachedWS)
		}
	})
}

// Start resolves the initial target hub (honoring any CLI/env override before
// persisted HubStore.Active) and connects directly without launching a local
// daemon whenever the target is a remote VPS hub.
func (m *HubManager) Start(ctx context.Context, override *hubLaunchOverride) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.connMu.Lock()
	m.parentCtx = ctx
	m.connMu.Unlock()

	m.opMu.Lock()
	defer m.opMu.Unlock()

	target, overrideTok, isAdhoc, err := m.resolveInitialTargetLocked(ctx, override)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		views, activeID := m.snapshotHubViewsLocked(m.shownAdhocHub(), m.shownHubID())
		m.dispatchUI(func() {
			if len(views) > 0 {
				m.state.ApplyHubProfiles(views, activeID)
			}
			m.state.Connection = state.ConnDisconnected
			m.state.ConnectionError = err.Error()
			m.state.HubSwitching = false
		})
		return err
	}

	return m.connectTargetLocked(ctx, target, overrideTok, isAdhoc, false)
}

func (m *HubManager) resolveInitialTargetLocked(ctx context.Context, override *hubLaunchOverride) (client.HubProfile, string, bool, error) {
	if override.active() {
		rawTarget := strings.TrimSpace(override.HubURL)
		pairCode := strings.TrimSpace(override.PairCode)

		// If no pairing code was given, allow --hub <local|id|name> to select a saved hub.
		if pairCode == "" && !strings.Contains(rawTarget, "://") {
			if prof, ok, err := m.store.Resolve(rawTarget); err == nil && ok {
				if prof.Kind == client.HubKindLocal {
					return prof, "", false, nil
				}
				tok, err := m.resolveOverrideToken(override, &prof)
				if err != nil {
					return client.HubProfile{}, "", false, err
				}
				return prof, tok, false, nil
			}
		}

		httpBase, _, err := client.NormalizeHubAddress(rawTarget)
		if err != nil {
			return client.HubProfile{}, "", false, fmt.Errorf("invalid --hub address: %w", err)
		}

		if pairCode != "" {
			redeemed, health, err := client.RedeemPairingCode(ctx, m.httpClient, httpBase, pairCode, defaultHubClientLabel())
			if err != nil {
				return client.HubProfile{}, "", false, fmt.Errorf("redeem pairing code for %s: %w", httpBase, err)
			}
			prof := m.buildHubProfileFromRedeem(httpBase, "", override.TokenHeader, redeemed, health)
			m.keepSavedIdentityLocked(&prof, "")
			saved, err := m.store.Save(prof, redeemed.Token)
			if err != nil {
				return client.HubProfile{}, "", false, fmt.Errorf("save paired hub profile: %w", err)
			}
			if err := m.store.SetActive(saved.ID); err != nil {
				return client.HubProfile{}, "", false, fmt.Errorf("activate paired hub: %w", err)
			}
			return saved, redeemed.Token, false, nil
		}

		existing := m.findSavedHubByAddressLocked(httpBase)
		tok, err := m.resolveOverrideToken(override, existing)
		if err != nil {
			return client.HubProfile{}, "", false, err
		}
		if existing != nil {
			prof := *existing
			if hdr := strings.TrimSpace(override.TokenHeader); hdr != "" {
				prof.TokenHeader = hdr
			}
			return prof, tok, false, nil
		}

		// Ad-hoc remote hub URL with explicit token flag/env: probe /healthz and connect directly.
		health, err := client.ProbeHub(ctx, m.httpClient, httpBase, "")
		if err != nil {
			return client.HubProfile{}, "", false, fmt.Errorf("probe remote hub %s: %w", httpBase, err)
		}
		hostName := hostFromAddress(httpBase)
		adhoc := client.HubProfile{
			ID:          "adhoc-remote",
			Name:        hostName,
			Kind:        client.HubKindRemote,
			Address:     httpBase,
			TokenHeader: strings.TrimSpace(override.TokenHeader),
			HostID:      health.HostID,
			Hostname:    hostName,
			Platform:    health.Platform,
			Arch:        health.Arch,
			Version:     health.Version,
		}
		return adhoc, tok, true, nil
	}

	active, err := m.store.Active()
	if err != nil {
		return client.HubProfile{}, "", false, fmt.Errorf("load active hub profile: %w", err)
	}
	return active, "", false, nil
}

func (m *HubManager) resolveOverrideToken(override *hubLaunchOverride, saved *client.HubProfile) (string, error) {
	if override != nil {
		if f := strings.TrimSpace(override.TokenFile); f != "" {
			tok, err := lifecycle.ReadToken(f)
			if err != nil {
				return "", fmt.Errorf("read --hub-token-file %s: %w", f, err)
			}
			return tok, nil
		}
		if envName := strings.TrimSpace(override.TokenEnv); envName != "" {
			tok := strings.TrimSpace(os.Getenv(envName))
			if tok == "" {
				return "", fmt.Errorf("hub token environment variable %s is empty", envName)
			}
			return tok, nil
		}
		if tok := strings.TrimSpace(os.Getenv(envHubToken)); tok != "" {
			return tok, nil
		}
	}
	if saved != nil && saved.ID != "" && saved.Kind == client.HubKindRemote {
		tok, err := m.store.TokenFor(saved.ID)
		if err == nil && strings.TrimSpace(tok) != "" {
			return tok, nil
		}
	}
	return "", errors.New("remote hub token not configured (provide --hub-pair, --hub-token-env, --hub-token-file, or NOVA_HUB_TOKEN)")
}

// ListHubs implements state.HubController.
func (m *HubManager) ListHubs(_ context.Context) ([]state.HubProfileView, string, error) {
	if m == nil || m.store == nil {
		return []state.HubProfileView{state.DefaultLocalHubProfile()}, client.LocalHubID, nil
	}
	profiles, activeID, err := m.store.List()
	if err != nil {
		return nil, "", err
	}
	m.connMu.Lock()
	adhoc := m.adhocHub
	m.connMu.Unlock()
	if id := m.shownHubID(); id != "" {
		activeID = id
	}

	views, activeID := m.buildHubViews(profiles, activeID, adhoc)
	return views, activeID, nil
}

// shownHubID is the ID of the hub that the app shows, or "" before one was
// chosen.
func (m *HubManager) shownHubID() string {
	m.connMu.Lock()
	defer m.connMu.Unlock()
	if m.shown == nil {
		return ""
	}
	return m.shown.profile.ID
}

// RetryConnection tries the hub that is shown again if its first connection
// failed, as when the app starts before the VPN is up. A client that was
// connected once looks after itself.
func (m *HubManager) RetryConnection(ctx context.Context) error {
	if !m.opMu.TryLock() {
		return nil // something is connecting already
	}
	defer m.opMu.Unlock()
	m.connMu.Lock()
	shown, connected, parent := m.shown, m.activeCli != nil, m.parentCtx
	m.connMu.Unlock()
	if shown == nil || connected || (parent != nil && parent.Err() != nil) {
		return nil
	}
	return m.connectTargetLocked(ctx, shown.profile, shown.token, shown.adhoc, false)
}

// SwitchHub implements state.HubController.
func (m *HubManager) SwitchHub(ctx context.Context, hubID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	hubID = strings.TrimSpace(hubID)
	if hubID == "" {
		return fmt.Errorf("%w: empty hub id", client.ErrHubNotFound)
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()

	return m.switchHubLocked(ctx, hubID)
}

func (m *HubManager) switchHubLocked(ctx context.Context, hubID string) error {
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

	if err := m.store.SetActive(target.ID); err != nil {
		return err
	}

	return m.connectTargetLocked(ctx, target, "", false, true)
}

func (m *HubManager) connectTargetLocked(ctx context.Context, target client.HubProfile, overrideToken string, isAdhoc bool, resetState bool) error {
	if m.state != nil {
		m.dispatchUI(func() {
			m.state.HubSwitching = true
			m.state.Connection = state.ConnReconnecting
			m.state.ConnectionError = ""
		})
	}

	// Tear down prior connection and wait for RunEventStream to exit cleanly before resetting state.
	m.stopActiveConnectionLocked()

	m.connMu.Lock()
	if isAdhoc {
		cp := target
		m.adhocHub = &cp
	} else {
		m.adhocHub = nil
	}
	m.shown = &hubTarget{profile: target, token: overrideToken, adhoc: isAdhoc}
	parentCtx := m.parentCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	m.connMu.Unlock()

	views, activeID := m.snapshotHubViewsLocked(func() *client.HubProfile {
		if isAdhoc {
			cp := target
			return &cp
		}
		return nil
	}(), target.ID)

	cacheKey := hubCacheKey(target.ID, target.Address)
	var (
		cachedWS    client.ClientWorkspaceCache
		hasCachedWS bool
	)
	if m.backend != nil {
		m.backend.SetActiveHubKey(cacheKey)
		cachedWS, hasCachedWS = m.backend.LoadCachedWorkspace(cacheKey)
	}
	cachedProviders, hasCachedProviders := client.LoadProviderCache(m.providerCachePath(), cacheKey)

	if m.state != nil {
		m.dispatchUI(func() {
			prevActiveID := m.state.ActiveHub.ID
			if resetState {
				m.state.ResetForHubSwitch()
			}
			m.state.ApplyHubProfiles(views, activeID)
			if hasCachedProviders && (resetState || !m.state.ProvidersLoaded || prevActiveID != activeID) {
				m.state.SetProviders(cachedProviders)
			}
			if hasCachedWS && (resetState || prevActiveID != activeID || len(m.state.Threads) == 0) {
				applyCachedWorkspaceOnUI(m.state, cachedWS)
			}
		})
	}

	// Build bootstrap function according to hub kind.
	// Remote VPS hubs NEVER initialize or spawn a local daemon.
	var (
		bootstrap   client.BootstrapFunc
		tokenHeader string
	)
	if target.Kind == client.HubKindLocal {
		if m.localBootstrapOverride != nil {
			bootstrap = m.localBootstrapOverride
		} else {
			mgr, err := m.ensureDaemonManagerLocked()
			if err != nil {
				m.markDisconnectedOnUI(err, views, activeID)
				return err
			}
			if _, err := mgr.EnsureRunning(ctx); err != nil {
				if parentCtx.Err() != nil {
					m.clearSwitchingOnUI()
					return parentCtx.Err()
				}
				m.markDisconnectedOnUI(err, views, activeID)
				return err
			}
			bootstrap = mgr.Bootstrap
		}
	} else {
		tok := strings.TrimSpace(overrideToken)
		if tok == "" {
			var err error
			tok, err = m.store.TokenFor(target.ID)
			if err != nil || strings.TrimSpace(tok) == "" {
				missingErr := fmt.Errorf("missing credentials for remote hub %q; re-pair or provide a token", nonEmptyStr(target.Name, target.Address))
				m.markDisconnectedOnUI(missingErr, views, activeID)
				return missingErr
			}
		}
		tokenHeader = strings.TrimSpace(target.TokenHeader)
		bootstrap = client.RemoteBootstrap(target.Address, tok, tokenHeader, target.HostID, m.httpClient)
	}

	connCtx, connCancel := context.WithCancel(parentCtx)

	cli, err := client.New(client.Options{
		Bootstrap:   bootstrap,
		HTTPClient:  m.httpClient,
		TokenHeader: tokenHeader,
		OnStateChange: func(cs client.State) {
			if connCtx.Err() != nil || m.state == nil {
				return
			}
			m.dispatchUI(func() {
				if connCtx.Err() != nil {
					return
				}
				switch cs {
				case client.StateConnected:
					m.state.Connection = state.ConnConnected
					m.state.ConnectionError = ""
				case client.StateConnecting, client.StateReconnecting:
					m.state.Connection = state.ConnReconnecting
				default:
					m.state.Connection = state.ConnDisconnected
				}
			})
		},
		OnReconnect: func() {
			if connCtx.Err() != nil || m.backend == nil || m.state == nil {
				return
			}
			go func() {
				if connCtx.Err() != nil {
					return
				}
				_ = m.backend.Hydrate(connCtx, m.state)
			}()
		},
	})
	if err != nil {
		connCancel()
		m.markDisconnectedOnUI(err, views, activeID)
		return err
	}

	if err := cli.Connect(ctx); err != nil {
		connCancel()
		_ = cli.Close()
		if parentCtx.Err() != nil {
			m.clearSwitchingOnUI()
			return parentCtx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("%s didn't answer in time: %w", nonEmptyStr(target.Name, target.Address, "the hub"), err)
		}
		m.markDisconnectedOnUI(err, views, activeID)
		return err
	}

	// Best-effort metadata refresh for remote hubs (hostname, version, lastConnectedAt).
	if target.Kind == client.HubKindRemote {
		infoCtx, infoCancel := context.WithTimeout(ctx, 5*time.Second)
		if info, ierr := cli.DaemonInfo(infoCtx); ierr == nil && info != nil {
			target = mergeDaemonInfoIntoProfile(target, *info)
			target.LastConnectedAt = time.Now().UTC()
			if !isAdhoc {
				if updated, serr := m.store.Save(target, ""); serr == nil {
					target = updated
				}
			} else {
				m.connMu.Lock()
				cp := target
				m.adhocHub = &cp
				m.connMu.Unlock()
			}
		}
		infoCancel()
	}

	if m.backend != nil {
		m.backend.SetClient(cli)
	}

	streamDone := make(chan struct{})
	m.connMu.Lock()
	m.connCancel = connCancel
	m.streamDone = streamDone
	m.activeCli = cli
	m.connMu.Unlock()

	refreshedViews, refreshedActiveID := m.snapshotHubViewsLocked(func() *client.HubProfile {
		if isAdhoc {
			cp := target
			return &cp
		}
		return nil
	}(), target.ID)

	if m.state != nil {
		m.dispatchUI(func() {
			m.state.ApplyHubProfiles(refreshedViews, refreshedActiveID)
			m.state.Connection = state.ConnConnected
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

// AddAndConnectHub implements state.HubController.
func (m *HubManager) AddAndConnectHub(ctx context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	httpBase, _, err := client.NormalizeHubAddress(params.Address)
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
		redeemed, health, err := client.RedeemPairingCode(ctx, m.httpClient, httpBase, pairCode, defaultHubClientLabel())
		if err != nil {
			return state.HubProfileView{}, err
		}
		token = redeemed.Token
		prof = m.buildHubProfileFromRedeem(httpBase, displayName, tokenHeader, redeemed, health)

	case token != "":
		health, info, err := client.TestHubAuth(ctx, m.httpClient, httpBase, token, tokenHeader, "")
		if err != nil {
			return state.HubProfileView{}, err
		}
		prof = m.buildHubProfileFromAuth(httpBase, displayName, tokenHeader, health, info)

	default:
		return state.HubProfileView{}, errors.New("enter a pairing code or bearer token")
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.keepSavedIdentityLocked(&prof, displayName)

	saved, err := m.store.Save(prof, token)
	if err != nil {
		return state.HubProfileView{}, err
	}

	view := hubProfileToView(saved, false)
	if params.RegisterPeer && !params.Activate {
		m.registerSavedHubAsPeer(ctx, saved, httpBase, token, tokenHeader, params.Transport)
	}
	if params.Activate {
		if err := m.switchHubLocked(ctx, saved.ID); err != nil {
			return view, err
		}
		view.Active = true
		if latest, ok, gerr := m.store.Get(saved.ID); gerr == nil && ok {
			view = hubProfileToView(latest, true)
		}
		return view, nil
	}

	views, activeID := m.snapshotHubViewsLocked(m.shownAdhocHub(), m.shownHubID())
	if m.state != nil && len(views) > 0 {
		m.dispatchUI(func() {
			m.state.ApplyHubProfiles(views, activeID)
		})
	}
	return view, nil
}

// registerSavedHubAsPeer best-effort registers a saved hub as a machine peer on
// the active hub using its durable token. A one-time pairing code was already
// redeemed to obtain that token, so it is never sent again.
func (m *HubManager) registerSavedHubAsPeer(ctx context.Context, saved client.HubProfile, httpBase, token, tokenHeader string, transport protocol.HostTransport) {
	if m.backend == nil {
		return
	}
	hubCli, err := m.backend.ready()
	if err != nil {
		log.Printf("nova: skip peer registration for %s: active hub not connected: %v", httpBase, err)
		if m.state != nil {
			msg := "Saved as Hub only; active Hub is not connected to register peer."
			m.dispatchUI(func() { m.state.PushToast(state.ToastWarning, "Peer not registered", msg) })
		}
		return
	}
	if transport == "" {
		transport = inferHostTransport(httpBase)
	}
	added, err := hubCli.HostAdd(ctx, protocol.HostAddParams{
		Name:        saved.Name,
		Kind:        protocol.HostKindMachine,
		Transport:   transport,
		Address:     httpBase,
		HTTPURL:     httpBase,
		Token:       token,
		TokenHeader: tokenHeader,
	})
	if err != nil {
		log.Printf("nova: register %s as peer on active hub: %v", httpBase, err)
		if m.state != nil {
			msg := fmt.Sprintf("Saved %s as a Hub, but peer registration on active Hub failed: %v", saved.Name, err)
			m.dispatchUI(func() { m.state.PushToast(state.ToastWarning, "Peer not registered", msg) })
		}
		return
	}
	if added != nil && m.state != nil {
		host := *added
		m.dispatchUI(func() { m.state.UpsertHost(host) })
	}
}

func inferHostTransport(httpBase string) protocol.HostTransport {
	host := hostFromAddress(httpBase)
	if strings.HasSuffix(strings.ToLower(host), ".ts.net") || strings.HasPrefix(host, "100.") {
		return protocol.HostTransportTailscale
	}
	return protocol.HostTransportDirect
}

// TestHub implements state.HubController.
// It probes /healthz and, when Token is provided, verifies authentication via
// client.TestHubAuth without consuming any one-time pairing code.
func (m *HubManager) TestHub(ctx context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	httpBase, _, err := client.NormalizeHubAddress(params.Address)
	if err != nil {
		return state.HubProfileView{}, err
	}

	token := strings.TrimSpace(params.Token)
	tokenHeader := strings.TrimSpace(params.TokenHeader)
	hostFallback := hostFromAddress(httpBase)

	if token != "" {
		health, info, err := client.TestHubAuth(ctx, m.httpClient, httpBase, token, tokenHeader, "")
		if err != nil {
			return state.HubProfileView{}, err
		}
		return state.HubProfileView{
			Name:        nonEmptyStr(strings.TrimSpace(params.Name), hostFallback),
			Kind:        string(client.HubKindRemote),
			Address:     httpBase,
			TokenHeader: tokenHeader,
			HostID:      nonEmptyStr(info.HostID, health.HostID),
			Hostname:    hostFallback,
			Platform:    nonEmptyStr(info.Platform, health.Platform),
			Arch:        nonEmptyStr(info.Arch, health.Arch),
			Version:     nonEmptyStr(info.Version, health.Version),
		}, nil
	}

	// Never consume a one-time pairing code during Test; verify reachability and identity via /healthz.
	health, err := client.ProbeHub(ctx, m.httpClient, httpBase, "")
	if err != nil {
		return state.HubProfileView{}, err
	}
	return state.HubProfileView{
		Name:     nonEmptyStr(strings.TrimSpace(params.Name), hostFallback),
		Kind:     string(client.HubKindRemote),
		Address:  httpBase,
		HostID:   health.HostID,
		Hostname: hostFallback,
		Platform: health.Platform,
		Arch:     health.Arch,
		Version:  health.Version,
	}, nil
}

// RemoveHub implements state.HubController.
func (m *HubManager) RemoveHub(ctx context.Context, hubID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	hubID = strings.TrimSpace(hubID)

	m.opMu.Lock()
	defer m.opMu.Unlock()

	// Only the hub that is shown takes the app with it. The one that was used
	// last can be another, after a start with --hub.
	wasShown := m.shownHubID() == hubID
	if m.state != nil && m.state.ActiveHub.ID == hubID {
		wasShown = true
	}

	if err := m.store.Delete(hubID); err != nil {
		return err
	}
	// What is kept of its accounts goes with it.
	if err := client.RemoveProviderCache(filepath.Join(m.paths.DataDir, client.ClientModelsCacheFileName), hubID); err != nil {
		log.Printf("nova: %v", err)
	}
	if m.backend != nil {
		m.backend.RemoveHubCache(hubID)
	} else if err := client.RemoveClientCacheForHub(filepath.Join(m.paths.DataDir, client.ClientCacheFileName), hubID); err != nil {
		log.Printf("nova: %v", err)
	}

	if wasShown {
		return m.switchHubLocked(ctx, client.LocalHubID)
	}

	views, activeID := m.snapshotHubViewsLocked(m.shownAdhocHub(), m.shownHubID())
	if m.state != nil && len(views) > 0 {
		m.dispatchUI(func() {
			m.state.ApplyHubProfiles(views, activeID)
		})
	}
	return nil
}

// JoinCurrentHubAsPeer implements state.HubController.
// When connected to a remote VPS hub, it discovers this MacBook's reachable
// Tailscale address (or uses listenAddr), verifies or starts an authenticated
// local daemon (fail-closed: never binds non-loopback without a remote token),
// and registers this MacBook on the active VPS hub via host.add.
func (m *HubManager) JoinCurrentHubAsPeer(ctx context.Context, listenAddr string) (protocol.Host, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.state == nil || !m.state.IsRemoteHub() {
		return protocol.Host{}, errors.New("connect to a remote VPS hub before pairing this MacBook as a peer")
	}
	hubCli, err := m.backend.ready()
	if err != nil {
		return protocol.Host{}, fmt.Errorf("active VPS hub is not connected: %w", err)
	}

	port := m.paths.Port
	if localInfo, ierr := lifecycle.ReadDaemonInfo(m.paths.DataDir); ierr == nil && localInfo.Port > 0 {
		port = localInfo.Port
	}
	if port <= 0 {
		port = lifecycle.DefaultPort(m.paths.Mode)
	}

	var (
		peerHTTPBase string
		bindAddr     string
		transport    = protocol.HostTransportDirect
	)

	listenAddr = strings.TrimSpace(listenAddr)
	if listenAddr != "" {
		normHTTP, _, err := client.NormalizeHubAddress(listenAddr)
		if err != nil {
			return protocol.Host{}, fmt.Errorf("invalid peer listen address %q: %w", listenAddr, err)
		}
		peerHTTPBase = normHTTP
		u, _ := url.Parse(normHTTP)
		bindAddr = u.Host
	} else {
		tsRes, err := m.discoverLocalTailscale(ctx)
		if err != nil || strings.TrimSpace(tsRes.SelfDNSName) == "" {
			detail := ""
			if err != nil {
				detail = " (" + err.Error() + ")"
			} else if strings.TrimSpace(tsRes.Warning) != "" {
				detail = " (" + strings.TrimSpace(tsRes.Warning) + ")"
			}
			remoteTokPath := filepath.Join(m.paths.DataDir, lifecycle.RemoteTokenFileName)
			return protocol.Host{}, fmt.Errorf("Tailscale address unavailable on this MacBook%s. Start Tailscale or run: nova daemon --listen <tailscale-ip>:%d --remote-token-file %s", detail, port, remoteTokPath)
		}
		dnsName := strings.TrimSpace(tsRes.SelfDNSName)
		peerHTTPBase = fmt.Sprintf("http://%s:%d", dnsName, port)
		bindAddr = net.JoinHostPort(dnsName, strconv.Itoa(port))
		transport = protocol.HostTransportTailscale
	}

	if lifecycle.IsLoopbackListenAddr(bindAddr) {
		return protocol.Host{}, fmt.Errorf("refusing to register loopback address %q as a remote peer; use a Tailscale or LAN address", peerHTTPBase)
	}

	remoteTokPath := filepath.Join(m.paths.DataDir, lifecycle.RemoteTokenFileName)
	hostName := defaultHubClientLabel()

	// 1. Check if this MacBook's local daemon is already reachable at peerHTTPBase.
	probeCtx, probeCancel := context.WithTimeout(ctx, 2*time.Second)
	_, probeErr := client.ProbeHub(probeCtx, m.httpClient, peerHTTPBase, "")
	probeCancel()

	var (
		peerToken    string
		peerPairCode string
	)

	if probeErr == nil {
		// Reachable! Prefer minting a one-time pairing code from the running local daemon,
		// or fall back to its configured remote token.
		if code, cerr := m.mintLocalDaemonPairCode(ctx); cerr == nil && code != "" {
			peerPairCode = code
		} else if tok, terr := lifecycle.ReadRemoteToken(remoteTokPath); terr == nil && tok != "" {
			peerToken = tok
		} else if tok, terr := lifecycle.ReadToken(m.paths.TokenFile); terr == nil && tok != "" {
			peerToken = tok
		} else {
			return protocol.Host{}, fmt.Errorf("local daemon is reachable at %s, but no remote token was found at %s or %s", peerHTTPBase, remoteTokPath, lifecycle.EnvRemoteToken)
		}
	} else {
		// Not reachable at peerHTTPBase. Check if a loopback-only local daemon is already running.
		if localInfo, ierr := lifecycle.ReadDaemonInfo(m.paths.DataDir); ierr == nil && localInfo.HTTPURL != "" {
			if u, uerr := url.Parse(localInfo.HTTPURL); uerr == nil && lifecycle.IsLoopbackListenAddr(u.Host) {
				localProbeCtx, localProbeCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				_, lperr := client.ProbeHub(localProbeCtx, m.httpClient, localInfo.HTTPURL, "")
				localProbeCancel()
				if lperr == nil {
					return protocol.Host{}, fmt.Errorf("local daemon is running in loopback-only mode (%s) and not reachable at %s; restart it with: nova daemon --listen %s --remote-token-file %s",
						localInfo.HTTPURL, peerHTTPBase, bindAddr, remoteTokPath)
				}
			}
		}

		// No conflicting loopback daemon running: ensure a strong 0600 remote token exists
		// BEFORE starting the local daemon on bindAddr (fail-closed).
		tok, terr := lifecycle.ReadRemoteToken(remoteTokPath)
		if terr != nil {
			genTok, gerr := lifecycle.GenerateToken()
			if gerr != nil {
				return protocol.Host{}, fmt.Errorf("generate local remote token: %w", gerr)
			}
			if werr := lifecycle.WriteRemoteToken(remoteTokPath, genTok); werr != nil {
				return protocol.Host{}, fmt.Errorf("write local remote token %s: %w", remoteTokPath, werr)
			}
			tok = genTok
		}
		peerToken = tok

		peerMgr, merr := lifecycle.NewDaemonManager(lifecycle.ManagerOptions{
			Paths:           m.paths,
			ExpectedBuildID: lifecycle.ExecutableBuildID(m.buildID),
			Env:             []string{"MYGO_AUTOMATION="},
			ArgsBuilder: func(p lifecycle.Paths) []string {
				return []string{
					"daemon",
					"--data-dir", p.DataDir,
					"--listen", bindAddr,
					"--remote-token-file", remoteTokPath,
				}
			},
		})
		if merr != nil {
			return protocol.Host{}, fmt.Errorf("init local peer daemon manager: %w", merr)
		}
		if _, serr := peerMgr.EnsureRunning(ctx); serr != nil {
			return protocol.Host{}, fmt.Errorf("start local daemon on %s: %w (you can also start it manually with: nova daemon --listen %s --remote-token-file %s)",
				bindAddr, serr, bindAddr, remoteTokPath)
		}
		m.connMu.Lock()
		m.daemonMgr = peerMgr
		m.connMu.Unlock()
	}

	added, err := hubCli.HostAdd(ctx, protocol.HostAddParams{
		Name:      hostName,
		Kind:      protocol.HostKindMachine,
		Transport: transport,
		Address:   peerHTTPBase,
		HTTPURL:   peerHTTPBase,
		Token:     peerToken,
		PairCode:  peerPairCode,
	})
	if err != nil {
		return protocol.Host{}, fmt.Errorf("register MacBook peer on VPS hub: %w", err)
	}
	if added == nil {
		return protocol.Host{}, errors.New("VPS hub returned empty host record")
	}
	return *added, nil
}

// Close cleanly tears down the active connection and event stream, and
// optionally stops the managed local daemon when stopLocalDaemon is true.
func (m *HubManager) Close(stopLocalDaemon bool) {
	if m == nil {
		return
	}
	m.opMu.Lock()
	m.stopActiveConnectionLocked()
	if m.backend != nil {
		m.backend.CloseClientCache()
	}
	m.connMu.Lock()
	mgr := m.daemonMgr
	m.connMu.Unlock()
	m.opMu.Unlock()

	if stopLocalDaemon && mgr != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = mgr.RequestStop(stopCtx) // the app is quitting: it doesn't wait for the end
		cancel()
	}
}

func (m *HubManager) stopActiveConnectionLocked() {
	m.connMu.Lock()
	prevCancel := m.connCancel
	prevDone := m.streamDone
	prevCli := m.activeCli
	m.connCancel = nil
	m.streamDone = nil
	m.activeCli = nil
	m.connMu.Unlock()

	if m.backend != nil {
		m.backend.SetClient(nil)
	}
	if prevCancel != nil {
		prevCancel()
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

func (m *HubManager) ensureDaemonManagerLocked() (*lifecycle.DaemonManager, error) {
	m.connMu.Lock()
	mgr := m.daemonMgr
	m.connMu.Unlock()
	if mgr != nil {
		return mgr, nil
	}

	mgr, err := lifecycle.NewDaemonManager(lifecycle.ManagerOptions{
		Paths:           m.paths,
		ExpectedBuildID: lifecycle.ExecutableBuildID(m.buildID),
		// Strip MYGO_AUTOMATION so detached novad never collides with the GUI's E2E socket.
		Env: []string{"MYGO_AUTOMATION="},
	})
	if err != nil {
		return nil, err
	}
	m.connMu.Lock()
	m.daemonMgr = mgr
	m.connMu.Unlock()
	return mgr, nil
}

func (m *HubManager) discoverLocalTailscale(ctx context.Context) (protocol.HostDiscoverTailscaleResult, error) {
	if m.tailscaleDiscoverFn != nil {
		return m.tailscaleDiscoverFn(ctx)
	}
	return hosts.DiscoverTailscaleDetailed(ctx, hosts.TailscaleDiscoverOptions{})
}

func (m *HubManager) mintLocalDaemonPairCode(ctx context.Context) (string, error) {
	info, err := lifecycle.ReadDaemonInfo(m.paths.DataDir)
	if err != nil {
		return "", err
	}
	tok, err := lifecycle.ReadToken(m.paths.TokenFile)
	if err != nil {
		return "", err
	}
	bootCfg := protocol.BootstrapConfig{
		HTTPURL:         info.HTTPURL,
		WSURL:           info.WSURL,
		Token:           tok,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	localCli, err := client.New(client.Options{StaticConfig: &bootCfg})
	if err != nil {
		return "", err
	}
	defer func() { _ = localCli.Close() }()

	pairCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := localCli.Connect(pairCtx); err != nil {
		return "", err
	}
	pc, err := localCli.HostPairCreate(pairCtx, protocol.HostPairCreateParams{
		Label:      "VPS Hub Peer",
		TTLSeconds: 120,
	})
	if err != nil || pc == nil {
		return "", err
	}
	return strings.TrimSpace(pc.Code), nil
}

func (m *HubManager) shownAdhocHub() *client.HubProfile {
	m.connMu.Lock()
	defer m.connMu.Unlock()
	return m.adhocHub
}

func (m *HubManager) snapshotHubViewsLocked(adhoc *client.HubProfile, overrideActiveID string) ([]state.HubProfileView, string) {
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
	return m.buildHubViews(profiles, activeID, adhoc)
}

// buildHubViews projects saved profiles (plus an optional ad-hoc active hub)
// into UI views, enriching the synthetic local profile with this machine's
// read-only identity so it can be matched against peer host records.
func (m *HubManager) buildHubViews(profiles []client.HubProfile, activeID string, adhoc *client.HubProfile) ([]state.HubProfileView, string) {
	views := make([]state.HubProfileView, 0, len(profiles)+1)
	if adhoc != nil {
		activeID = adhoc.ID
		views = append(views, hubProfileToView(*adhoc, true))
	}
	for _, p := range profiles {
		v := hubProfileToView(p, adhoc == nil && p.ID == activeID)
		if p.Kind == client.HubKindLocal {
			m.enrichLocalHubView(&v)
		}
		views = append(views, v)
	}
	return views, activeID
}

// enrichLocalHubView fills local identity without creating files or starting a daemon.
func (m *HubManager) enrichLocalHubView(v *state.HubProfileView) {
	if id, err := lifecycle.ReadHostID(m.paths.DataDir); err == nil {
		v.HostID = id
	}
	v.Hostname = defaultHubClientLabel()
	v.Platform = runtime.GOOS
	v.Arch = runtime.GOARCH
}

func (m *HubManager) findSavedHubByAddressLocked(httpBase string) *client.HubProfile {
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

// keepSavedIdentityLocked makes prof the saved hub at the same address, if
// there is one. Its name stays unless the user gave one now.
func (m *HubManager) keepSavedIdentityLocked(prof *client.HubProfile, givenName string) {
	existing := m.findSavedHubByAddressLocked(prof.Address)
	if existing == nil {
		return
	}
	prof.ID = existing.ID
	if givenName == "" && existing.Name != "" {
		prof.Name = existing.Name
	}
}

func (m *HubManager) buildHubProfileFromRedeem(httpBase, displayName, tokenHeader string, redeemed protocol.HostPairRedeemResult, health protocol.HealthStatus) client.HubProfile {
	hostname := nonEmptyStr(strings.TrimSpace(redeemed.Name), hostFromAddress(httpBase))
	name := nonEmptyStr(strings.TrimSpace(displayName), hostname)
	return client.HubProfile{
		Name:        name,
		Kind:        client.HubKindRemote,
		Address:     httpBase,
		TokenHeader: strings.TrimSpace(tokenHeader),
		HostID:      nonEmptyStr(strings.TrimSpace(redeemed.HostID), strings.TrimSpace(health.HostID)),
		Hostname:    hostname,
		Platform:    nonEmptyStr(strings.TrimSpace(redeemed.Platform), strings.TrimSpace(health.Platform)),
		Arch:        nonEmptyStr(strings.TrimSpace(redeemed.Arch), strings.TrimSpace(health.Arch)),
		Version:     nonEmptyStr(strings.TrimSpace(redeemed.Version), strings.TrimSpace(health.Version)),
	}
}

func (m *HubManager) buildHubProfileFromAuth(httpBase, displayName, tokenHeader string, health protocol.HealthStatus, info protocol.DaemonInfo) client.HubProfile {
	hostname := hostFromAddress(httpBase)
	name := nonEmptyStr(strings.TrimSpace(displayName), hostname)
	return client.HubProfile{
		Name:        name,
		Kind:        client.HubKindRemote,
		Address:     httpBase,
		TokenHeader: strings.TrimSpace(tokenHeader),
		HostID:      nonEmptyStr(strings.TrimSpace(info.HostID), strings.TrimSpace(health.HostID)),
		Hostname:    hostname,
		Platform:    nonEmptyStr(strings.TrimSpace(info.Platform), strings.TrimSpace(health.Platform)),
		Arch:        nonEmptyStr(strings.TrimSpace(info.Arch), strings.TrimSpace(health.Arch)),
		Version:     nonEmptyStr(strings.TrimSpace(info.Version), strings.TrimSpace(health.Version)),
	}
}

func mergeDaemonInfoIntoProfile(p client.HubProfile, info protocol.DaemonInfo) client.HubProfile {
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

func (m *HubManager) dispatchUI(fn func()) {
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

func (m *HubManager) markDisconnectedOnUI(err error, views []state.HubProfileView, activeID string) {
	if m.state == nil {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	m.dispatchUI(func() {
		if len(views) > 0 {
			m.state.ApplyHubProfiles(views, activeID)
		}
		m.state.Connection = state.ConnDisconnected
		m.state.ConnectionError = msg
		m.state.HubSwitching = false
	})
}

func (m *HubManager) clearSwitchingOnUI() {
	if m.state == nil {
		return
	}
	m.dispatchUI(func() {
		m.state.HubSwitching = false
	})
}

func hubProfileToView(p client.HubProfile, active bool) state.HubProfileView {
	name := strings.TrimSpace(p.Name)
	if p.Kind == client.HubKindLocal && (name == "" || strings.EqualFold(name, "local")) {
		name = "Local machine"
	}
	return state.HubProfileView{
		ID:          p.ID,
		Name:        name,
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

func defaultHubClientLabel() string {
	if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
		return strings.TrimSpace(hn)
	}
	return "Glitched Nova Desktop"
}

func hostFromAddress(httpBase string) string {
	if u, err := url.Parse(strings.TrimSpace(httpBase)); err == nil && u.Host != "" {
		if h := strings.TrimSpace(u.Hostname()); h != "" {
			return h
		}
		return u.Host
	}
	return strings.TrimSpace(httpBase)
}

func nonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
