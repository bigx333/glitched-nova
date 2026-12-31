package accountpool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// RoutePrefix is where Service.Handler is mounted on the daemon mux.
const RoutePrefix = "/api/pool"

const (
	envAnthropicBaseURL = "ANTHROPIC_BASE_URL"
	envAnthropicToken   = "ANTHROPIC_AUTH_TOKEN"
	envToolSearch       = "ENABLE_TOOL_SEARCH"
	envPromptCache1h    = "ENABLE_PROMPT_CACHING_1H"
	envManagedByHost    = "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"
	envCodexPoolToken   = "NOVA_CODEX_POOL_AUTH_TOKEN"
	codexPoolProviderID = "nova-account-pool"
)

// ServiceOptions configures a Service. Every external dependency (clock,
// HTTP client, endpoints) is injectable for tests.
type ServiceOptions struct {
	Store   *store.Store
	DataDir string

	Now    func() int64
	Client *http.Client
	Getenv func(string) string

	ClaudeAuthorizeURL string
	ClaudeTokenURL     string
	ClaudeUsageURL     string
	ClaudeProfileURL   string
	CodexAuthBaseURL   string
	CodexUsageURL      string

	// HostNames maps enrolled host ids to display names. Tokens of hosts
	// missing from it are pruned on Status.
	HostNames func(context.Context) map[string]string

	DrainTimeout        time.Duration
	MaxAffinityBindings int
	// DisableUsagePolling skips the five-minute background usage poll.
	DisableUsagePolling bool
	// OnChange runs after any change a UI should re-read.
	OnChange func()
	// OnUsage runs when what UsageLimits returns may have changed, which can
	// be many times a second.
	OnUsage func()
	// OnServed reports which pool answered a provider session successfully.
	OnServed func(providerID, sessionID string, shared bool)
}

// Service is the account pool's public surface: HTTP hub, operations for
// pool.* RPCs, and per-session routing.
type Service struct {
	store   *store.Store
	secrets *SecretStore
	hub     *Hub
	now     func() int64

	claudeLogin *ClaudeOAuthLogin
	codexLogin  *CodexDeviceLogin

	parent      *ParentPool
	parentAvail *ParentAvailability
	relay       *relayParent

	hostNames      func(context.Context) map[string]string
	onChange       func()
	pollingEnabled bool

	pollMu     sync.Mutex
	pollCancel context.CancelFunc
	pollDone   chan struct{}

	relayHandlersMu sync.RWMutex
	relayHandlers   map[string]relayHandler // By path prefix, see SetRelayHandler.
}

func defaultNow() int64 { return time.Now().UnixMilli() }

// NewService wires the hub, adapters, and login flows.
func NewService(opts ServiceOptions) (*Service, error) {
	if opts.Store == nil || opts.DataDir == "" {
		return nil, errors.New("account pool: Store and DataDir are required")
	}
	now := opts.Now
	if now == nil {
		now = defaultNow
	}
	client := opts.Client
	if client == nil {
		client = NewUpstreamClient()
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	codexAuth := strings.TrimRight(orStr(opts.CodexAuthBaseURL, codexAuthBaseURL), "/")
	claudeToken := orStr(opts.ClaudeTokenURL, claudeOAuthTokenURL)
	claudeProfile := orStr(opts.ClaudeProfileURL, claudeOAuthProfileURL)
	onChange := opts.OnChange
	if onChange == nil {
		onChange = func() {}
	}
	hostNames := opts.HostNames
	if hostNames == nil {
		hostNames = func(context.Context) map[string]string { return nil }
	}

	secrets := NewSecretStore(opts.DataDir, now)
	adapters := map[protocol.PoolProvider]providerAdapter{
		protocol.PoolProviderClaude: &claudeAdapter{
			client: client, now: now, refreshURL: claudeToken,
			usageURL: orStr(opts.ClaudeUsageURL, claudeOAuthUsageURL), profileURL: claudeProfile,
		},
		protocol.PoolProviderCodex: &codexAdapter{
			client: client, now: now, refreshURL: codexAuth + "/oauth/token",
			usageURL: orStr(opts.CodexUsageURL, codexUsageURL),
		},
	}
	s := &Service{
		store: opts.Store, secrets: secrets, now: now,
		hub: newHub(opts.Store, secrets, adapters, client, now),
		claudeLogin: &ClaudeOAuthLogin{
			client: client, now: now, authorizeURL: orStr(opts.ClaudeAuthorizeURL, claudeOAuthAuthorizeURL),
			tokenURL: claudeToken, profileURL: claudeProfile,
		},
		codexLogin:     &CodexDeviceLogin{client: client, now: now, authBaseURL: codexAuth, sessions: map[string]*codexDeviceSession{}},
		hostNames:      hostNames,
		onChange:       onChange,
		pollingEnabled: !opts.DisableUsagePolling,
	}
	if opts.DrainTimeout > 0 {
		s.hub.drainTimeout = opts.DrainTimeout
	}
	if opts.MaxAffinityBindings > 0 {
		s.hub.maxAffinity = opts.MaxAffinityBindings
	}
	s.hub.onChange = onChange
	s.hub.onServed = opts.OnServed
	if opts.OnUsage != nil {
		s.hub.onUsage = opts.OnUsage
	}
	s.relay = newRelayParent(now)
	if s.parent = ReadParentPool(getenv); s.parent != nil {
		s.parentAvail = NewParentAvailability(*s.parent, client, now)
	}
	s.hub.parentRoute = s.parentRoute
	return s, nil
}

// Start loads router state, starts accepting hub traffic, and (unless
// disabled) polls usage every five minutes until Stop.
func (s *Service) Start(ctx context.Context) error {
	if err := s.hub.start(ctx); err != nil {
		return err
	}
	if !s.pollingEnabled {
		return nil
	}
	pollCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	s.pollMu.Lock()
	s.pollCancel, s.pollDone = cancel, done
	s.pollMu.Unlock()
	go func() {
		defer close(done)
		t := time.NewTicker(time.Duration(usageRefreshIntervalMS) * time.Millisecond)
		defer t.Stop()
		for {
			s.hub.refreshUsage(pollCtx, "", false)
			select {
			case <-pollCtx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return nil
}

// Stop drains in-flight hub requests (bounded by ctx) and stops polling.
func (s *Service) Stop(ctx context.Context) {
	s.pollMu.Lock()
	cancel, done := s.pollCancel, s.pollDone
	s.pollCancel, s.pollDone = nil, nil
	s.pollMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	if !s.RelayAttached() {
		s.relay.close() // Requests that wait for the hub have nothing to drain.
	}
	s.hub.stop(ctx)
	s.relay.close()
}

// Handler serves every hub route under RoutePrefix.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	route := func(method string, provider protocol.PoolProvider, path string) {
		mux.HandleFunc(method+" "+RoutePrefix+path, func(w http.ResponseWriter, r *http.Request) {
			s.hub.handle(w, r, provider, path)
		})
	}
	for _, p := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		route(http.MethodPost, protocol.PoolProviderClaude, p)
	}
	for _, p := range []string{"/v1/responses", "/v1/images/generations", "/v1/images/edits", "/v1/alpha/search"} {
		route(http.MethodPost, protocol.PoolProviderCodex, p)
	}
	route(http.MethodGet, protocol.PoolProviderCodex, "/v1/models")
	mux.HandleFunc("GET "+RoutePrefix+availabilityPath, func(w http.ResponseWriter, r *http.Request) {
		if s.hub.authenticate(r) == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		avail := protocol.PoolAvailability{
			Claude: s.CanServe(r.Context(), protocol.PoolProviderClaude),
			Codex:  s.CanServe(r.Context(), protocol.PoolProviderCodex),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(avail)
	})
	mux.HandleFunc("HEAD "+RoutePrefix+"/api/hello", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func (s *Service) proxyingParent(ctx context.Context) *ParentPool {
	if s.parent == nil {
		return nil
	}
	cfg, err := s.store.GetPoolConfig(ctx)
	if err != nil || cfg.ParentMode != protocol.PoolParentProxy {
		return nil
	}
	return s.parent
}

// relayingParent returns the relayed parent pool when it can serve provider.
func (s *Service) relayingParent(ctx context.Context, provider protocol.PoolProvider) *ParentPool {
	if s.parent != nil || !s.relay.used() {
		return nil
	}
	cfg, err := s.store.GetPoolConfig(ctx)
	if err != nil || cfg.ParentMode != protocol.PoolParentProxy {
		return nil
	}
	if !s.relay.availability(ctx).Serves(provider) {
		return nil
	}
	return &s.relay.pool
}

// parentRoute keeps the configured parent even when it reports no accounts.
// The hub needs its error if no local account can serve the requested model.
func (s *Service) parentRoute(ctx context.Context, provider protocol.PoolProvider) (*ParentPool, bool) {
	if parent := s.proxyingParent(ctx); parent != nil {
		return parent, s.parentAvail.Get(ctx).Serves(provider)
	}
	parent := s.relayingParent(ctx, provider)
	return parent, parent != nil
}

// parentFor reports the pool in use at the provider level.
func (s *Service) parentFor(ctx context.Context, provider protocol.PoolProvider) *ParentPool {
	parent, available := s.parentRoute(ctx, provider)
	if parent != nil && !available && s.hub.canServeLocally(ctx, provider, nil) {
		return nil
	}
	return parent
}

// CanServe reports whether provider traffic should route through the pool.
func (s *Service) CanServe(ctx context.Context, provider protocol.PoolProvider) bool {
	enabled, err := s.store.IsPoolProviderRoutingEnabled(ctx, provider)
	if err != nil || !enabled {
		return false
	}
	if s.proxyingParent(ctx) != nil {
		return s.parentAvail.Get(ctx).Serves(provider)
	}
	return s.relayingParent(ctx, provider) != nil || s.hub.canServeLocally(ctx, provider, nil)
}

// For a new session, a configured account is enough. For a fallback, at
// least one of those accounts must be eligible for this request now.
func (h *Hub) canServeLocally(ctx context.Context, provider protocol.PoolProvider, request *ParsedRequest) bool {
	accounts, err := h.store.ListPoolAccounts(ctx)
	if err != nil {
		return false
	}
	for _, a := range accounts {
		if !a.Enabled || a.Provider != provider {
			continue
		}
		if request != nil {
			q, err := h.store.GetPoolQuota(ctx, a.ID)
			now := h.now()
			if err != nil || q.Error != "" || IsQuotaExhausted(q, request.Family, now) || (q.HeldUntil != nil && *q.HeldUntil > now) {
				continue
			}
		}
		if _, err := h.secrets.ReadAccount(a.ID); err == nil {
			return true
		}
	}
	return false
}

// servesOnlyAPIKeys reports whether every usable account for provider is a
// metered API key, for which a one-hour cache write costs more.
func (s *Service) servesOnlyAPIKeys(ctx context.Context, provider protocol.PoolProvider) bool {
	accounts, err := s.store.ListPoolAccounts(ctx)
	if err != nil {
		return false
	}
	found := false
	for _, a := range accounts {
		if !a.Enabled || a.Provider != provider {
			continue
		}
		if _, err := s.secrets.ReadAccount(a.ID); err != nil {
			continue
		}
		if a.Kind != protocol.PoolAccountKindAPIKey {
			return false
		}
		found = true
	}
	return found
}

func shortHash(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:4])
}

func tomlString(v string) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// SessionRouting returns the env and CLI args that send one provider
// session through the pool, plus a signature that changes whenever that
// routing changes. routed is false for a direct or bypassed session.
func (s *Service) SessionRouting(ctx context.Context, providerID, threadID, hostID, hubBaseURL string) (env map[string]string, extraArgs []string, signature string, routed bool) {
	provider := protocol.PoolProvider(providerID)
	if !provider.Valid() {
		return nil, nil, "", false
	}
	bypassed, _ := s.store.IsPoolThreadBypassed(ctx, threadID)
	if !bypassed && strings.TrimSpace(hubBaseURL) != "" && s.CanServe(ctx, provider) {
		if token, err := s.secrets.ForHost(hostID); err == nil {
			base := strings.TrimRight(hubBaseURL, "/") + RoutePrefix
			env = map[string]string{ParentURLEnv: base, ParentTokenEnv: token}
			signature = "pooled:" + providerID + ":" + base + "#" + shortHash(token)
			switch provider {
			case protocol.PoolProviderClaude:
				env[envAnthropicBaseURL] = base
				env[envAnthropicToken] = token
				env[envToolSearch] = "true"
				// Claude Code otherwise refreshes this machine's own login while
				// routed, which spends its single-use refresh token.
				env[envManagedByHost] = "1"
				// Behind a custom base URL Claude Code drops to a 5-minute prompt
				// cache; subscriptions get the hour a direct login would.
				if s.proxyingParent(ctx) != nil || !s.servesOnlyAPIKeys(ctx, provider) {
					env[envPromptCache1h] = "1"
					signature += ":1h"
				} else if s.parent != nil {
					env[envPromptCache1h] = "" // inherited from the parent's session
				}
			case protocol.PoolProviderCodex:
				env[envCodexPoolToken] = token
				v1 := base + "/v1"
				p := "model_providers." + codexPoolProviderID + "."
				for _, kv := range []string{
					"openai_base_url=" + tomlString(v1),
					"model_provider=" + tomlString(codexPoolProviderID),
					p + "name=" + tomlString("OpenAI"),
					p + "base_url=" + tomlString(v1),
					p + "wire_api=" + tomlString("responses"),
					p + "requires_openai_auth=true",
					p + "supports_websockets=false",
					p + "env_http_headers." + HubTokenHeader + "=" + tomlString(envCodexPoolToken),
				} {
					extraArgs = append(extraArgs, "-c", kv)
				}
			}
			return env, extraArgs, signature, true
		}
	}
	signature = "direct"
	if bypassed {
		signature = "bypassed"
	}
	if s.parent != nil {
		switch provider {
		case protocol.PoolProviderClaude:
			env = map[string]string{envAnthropicBaseURL: "", envAnthropicToken: "", envManagedByHost: "", envPromptCache1h: ""}
		case protocol.PoolProviderCodex:
			env = map[string]string{envCodexPoolToken: ""}
		}
	}
	return env, nil, signature, false
}

// PoolOf tells the pool that a routed session uses apart from others: this daemon's own,
// or the one that it borrows.
func (s *Service) PoolOf(ctx context.Context, providerID string) string {
	switch parent := s.parentFor(ctx, protocol.PoolProvider(providerID)); parent {
	case nil:
		return "pool"
	case &s.relay.pool: // That of the hub, which is always the same.
		return "pool:hub"
	default:
		return "pool:" + shortHash(parent.BaseURL+"#"+parent.Token)
	}
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", store.ErrInvalidInput, fmt.Sprintf(format, args...))
}

func (s *Service) changed() { s.onChange() }

func (s *Service) config(ctx context.Context) (protocol.PoolConfig, error) {
	return s.store.GetPoolConfig(ctx)
}

func (s *Service) summaries(ctx context.Context, names map[string]string) ([]protocol.PoolAccountSummary, error) {
	accounts, err := s.hub.listAccounts(ctx)
	if err != nil {
		return nil, err
	}
	quotas, err := s.store.ListPoolQuotas(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]protocol.PoolAccountSummary, 0, len(accounts))
	for _, a := range accounts {
		q, ok := quotas[a.ID]
		if !ok {
			q = protocol.PoolQuota{AccountID: a.ID, PoolQuotaState: protocol.PoolQuotaState{LimitWindows: []protocol.PoolLimitWindow{}}}
		}
		inFlight, failure := s.hub.accountActivity(a.ID)
		out = append(out, protocol.PoolAccountSummary{
			PoolAccount: a, LastUsedHostName: names[a.LastUsedHostID], PoolQuotaState: q.PoolQuotaState,
			InFlight: inFlight, UsageFailure: failure, Status: AccountStatus(a, q, now),
		})
	}
	return out, nil
}

func (s *Service) summary(ctx context.Context, id string) (protocol.PoolAccountSummary, error) {
	all, err := s.summaries(ctx, s.hostNames(ctx))
	if err != nil {
		return protocol.PoolAccountSummary{}, err
	}
	for _, a := range all {
		if a.ID == id {
			return a, nil
		}
	}
	return protocol.PoolAccountSummary{}, store.ErrNotFound
}

func (s *Service) routingFlags(ctx context.Context) (protocol.PoolAvailability, error) {
	claude, err := s.store.IsPoolProviderRoutingEnabled(ctx, protocol.PoolProviderClaude)
	if err != nil {
		return protocol.PoolAvailability{}, err
	}
	codex, err := s.store.IsPoolProviderRoutingEnabled(ctx, protocol.PoolProviderCodex)
	return protocol.PoolAvailability{Claude: claude, Codex: codex}, err
}

// Status is the pool.status result.
func (s *Service) Status(ctx context.Context) (protocol.PoolStatus, error) {
	names := s.hostNames(ctx)
	if names != nil {
		keep := make([]string, 0, len(names))
		for id := range names {
			keep = append(keep, id)
		}
		if err := s.secrets.Prune(keep); err != nil {
			return protocol.PoolStatus{}, err
		}
	}
	accounts, err := s.summaries(ctx, names)
	if err != nil {
		return protocol.PoolStatus{}, err
	}
	hosts, err := s.secrets.List()
	if err != nil {
		return protocol.PoolStatus{}, err
	}
	for i := range hosts {
		hosts[i].HostName = names[hosts[i].HostID]
	}
	routing, err := s.routingFlags(ctx)
	if err != nil {
		return protocol.PoolStatus{}, err
	}
	cfg, err := s.config(ctx)
	if err != nil {
		return protocol.PoolStatus{}, err
	}
	enabled := 0
	for _, a := range accounts {
		if a.Enabled {
			enabled++
		}
	}
	st := protocol.PoolStatus{
		Route: RoutePrefix, EnabledAccountCount: enabled, InFlight: s.hub.inFlightTotal(), Accepting: s.hub.isAccepting(),
		Hosts: hosts, Accounts: accounts, Routing: routing, Config: cfg,
	}
	if s.parent != nil {
		st.Parent = &protocol.PoolParentStatus{BaseURL: s.parent.BaseURL, Mode: cfg.ParentMode, Availability: s.parentAvail.Get(ctx)}
	} else if s.relay.used() {
		st.Parent = &protocol.PoolParentStatus{BaseURL: s.relay.pool.BaseURL, Mode: cfg.ParentMode, Availability: s.relay.availability(ctx)}
	}
	return st, nil
}

func (s *Service) GetConfig(ctx context.Context) (protocol.PoolConfig, error) { return s.config(ctx) }

func (s *Service) UpdateConfig(ctx context.Context, u protocol.PoolConfigUpdate) (protocol.PoolConfig, error) {
	cfg, err := s.store.UpdatePoolConfig(ctx, u)
	if err == nil {
		s.changed()
	}
	return cfg, err
}

func (s *Service) ListAccounts(ctx context.Context) ([]protocol.PoolAccountSummary, error) {
	return s.summaries(ctx, s.hostNames(ctx))
}

func (s *Service) nextPriority(ctx context.Context, provider protocol.PoolProvider) (int, error) {
	accounts, err := s.store.ListPoolAccounts(ctx)
	if err != nil {
		return 0, err
	}
	next := 1
	for _, a := range accounts {
		if a.Provider == provider && a.Priority >= next {
			next = a.Priority + 1
		}
	}
	return next, nil
}

func (s *Service) insertAccount(ctx context.Context, a protocol.PoolAccount, secret AccountSecret, priority *int) (protocol.PoolAccountSummary, error) {
	if priority != nil {
		a.Priority = *priority
	} else {
		p, err := s.nextPriority(ctx, a.Provider)
		if err != nil {
			return protocol.PoolAccountSummary{}, err
		}
		a.Priority = p
	}
	a.ID = uuid.NewString()
	a.Enabled = true
	a.CreatedAt = s.now()
	if err := s.secrets.WriteAccount(a.ID, secret); err != nil {
		return protocol.PoolAccountSummary{}, err
	}
	if _, err := s.store.InsertPoolAccount(ctx, a); err != nil {
		_ = s.secrets.DeleteAccount(a.ID)
		return protocol.PoolAccountSummary{}, err
	}
	s.changed()
	s.hub.refreshUsage(ctx, a.ID, true)
	return s.summary(ctx, a.ID)
}

// AddAccount stores a Claude API key. OAuth accounts are added by signing in:
// refresh tokens are single use, so a login shared with the local CLI would
// sign one of the two out at its next refresh.
func (s *Service) AddAccount(ctx context.Context, p protocol.PoolAccountAddParams) (protocol.PoolAccountSummary, error) {
	if !p.Provider.Valid() {
		return protocol.PoolAccountSummary{}, invalid("unknown provider %q", p.Provider)
	}
	switch p.SourceKind {
	case protocol.PoolAccountSourceAPIKey:
		if p.Provider != protocol.PoolProviderClaude {
			return protocol.PoolAccountSummary{}, invalid("Codex accounts can only be added by device login")
		}
		key := strings.TrimSpace(p.APIKey)
		if key == "" {
			return protocol.PoolAccountSummary{}, invalid("apiKey is required")
		}
		return s.insertAccount(ctx, protocol.PoolAccount{
			Provider: p.Provider, Kind: protocol.PoolAccountKindAPIKey, Label: orStr(strings.TrimSpace(p.Label), "Claude API key"),
		}, AccountSecret{Kind: protocol.PoolAccountKindAPIKey, APIKey: key}, p.Priority)
	}
	return protocol.PoolAccountSummary{}, invalid("unknown sourceKind %q", p.SourceKind)
}

func (s *Service) RemoveAccount(ctx context.Context, id string) (bool, error) {
	removed, err := s.hub.removeAccount(ctx, id)
	if err != nil {
		return false, err
	}
	if removed {
		s.changed()
	}
	return removed, nil
}

// EnableAccount turns an account back on, clears its error and hold, and
// refreshes its usage.
func (s *Service) EnableAccount(ctx context.Context, id string) (protocol.PoolAccountSummary, error) {
	if _, err := s.store.SetPoolAccountEnabled(ctx, id, true); err != nil {
		return protocol.PoolAccountSummary{}, err
	}
	s.hub.forgetRejection(id)
	s.hub.updateQuota(ctx, id, func(q protocol.PoolQuota) protocol.PoolQuota {
		q.Error, q.HeldUntil = "", nil
		return q
	})
	s.changed()
	s.hub.refreshUsage(ctx, id, true)
	return s.summary(ctx, id)
}

func (s *Service) DisableAccount(ctx context.Context, id string) (protocol.PoolAccountSummary, error) {
	if _, err := s.store.SetPoolAccountEnabled(ctx, id, false); err != nil {
		return protocol.PoolAccountSummary{}, err
	}
	s.changed()
	return s.summary(ctx, id)
}

func (s *Service) SetPriority(ctx context.Context, id string, priority int) (protocol.PoolAccountSummary, error) {
	if _, err := s.store.SetPoolAccountPriority(ctx, id, priority); err != nil {
		return protocol.PoolAccountSummary{}, err
	}
	s.changed()
	return s.summary(ctx, id)
}

func (s *Service) ReorderAccounts(ctx context.Context, provider protocol.PoolProvider, ids []string) ([]protocol.PoolAccountSummary, error) {
	if err := s.store.ReorderPoolAccounts(ctx, provider, ids); err != nil {
		return nil, err
	}
	s.changed()
	return s.ListAccounts(ctx)
}

func (s *Service) RefreshUsage(ctx context.Context, id string) (protocol.PoolAccountSummary, error) {
	if _, err := s.store.GetPoolAccount(ctx, id); err != nil {
		return protocol.PoolAccountSummary{}, err
	}
	s.hub.refreshUsage(ctx, id, true)
	s.changed()
	return s.summary(ctx, id)
}

func (s *Service) SetRouting(ctx context.Context, provider protocol.PoolProvider, enabled bool) (protocol.PoolAvailability, error) {
	if err := s.store.SetPoolProviderRoutingEnabled(ctx, provider, enabled); err != nil {
		return protocol.PoolAvailability{}, err
	}
	s.changed()
	return s.routingFlags(ctx)
}

func (s *Service) SetBypass(ctx context.Context, threadID string, bypassed bool) (protocol.PoolBypassStatus, error) {
	if err := s.store.SetPoolThreadBypass(ctx, threadID, bypassed); err != nil {
		return protocol.PoolBypassStatus{}, err
	}
	s.changed()
	return protocol.PoolBypassStatus{ThreadID: threadID, Bypassed: bypassed}, nil
}

func (s *Service) GetBypass(ctx context.Context, threadID string) (protocol.PoolBypassStatus, error) {
	bypassed, err := s.store.IsPoolThreadBypassed(ctx, threadID)
	return protocol.PoolBypassStatus{ThreadID: threadID, Bypassed: bypassed}, err
}

// RotateToken mints a new hub token for a host named by id or name.
func (s *Service) RotateToken(ctx context.Context, host string) (protocol.PoolHubTokenSummary, error) {
	names := s.hostNames(ctx)
	var matches []string
	for id, name := range names {
		if id == host || name == host {
			matches = append(matches, id)
		}
	}
	switch {
	case len(matches) == 0:
		return protocol.PoolHubTokenSummary{}, fmt.Errorf("%w: host %s does not exist", store.ErrNotFound, host)
	case len(matches) > 1:
		return protocol.PoolHubTokenSummary{}, invalid("host name %s matches more than one host", host)
	}
	summary, err := s.secrets.Rotate(matches[0])
	if err != nil {
		return summary, err
	}
	summary.HostName = names[matches[0]]
	s.changed()
	return summary, nil
}

func (s *Service) StartClaudeLogin() protocol.PoolClaudeLoginStartResult {
	id, u := s.claudeLogin.Start()
	return protocol.PoolClaudeLoginStartResult{SessionID: id, AuthorizeURL: u}
}

func (s *Service) CompleteClaudeLogin(ctx context.Context, sessionID, pasted string) (protocol.PoolAccountSummary, error) {
	a, err := s.claudeLogin.Complete(ctx, sessionID, pasted)
	if err != nil {
		return protocol.PoolAccountSummary{}, invalid("%v", err)
	}
	return s.insertAccount(ctx, protocol.PoolAccount{
		Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth, Label: a.Label, Email: a.Email,
		AccountUUID: a.AccountUUID, SubscriptionType: a.SubscriptionType, RateLimitTier: a.RateLimitTier,
	}, a.Secret, nil)
}

func (s *Service) StartCodexLogin(ctx context.Context) (protocol.PoolCodexLoginStartResult, error) {
	st, err := s.codexLogin.Start(ctx)
	if err != nil {
		return protocol.PoolCodexLoginStartResult{}, err
	}
	return protocol.PoolCodexLoginStartResult{
		SessionID: st.SessionID, VerificationURI: st.VerificationURI, UserCode: st.UserCode,
		ExpiresAt: st.ExpiresAt, IntervalMS: st.IntervalMS,
	}, nil
}

func (s *Service) PollCodexLogin(ctx context.Context, sessionID string) protocol.PoolCodexLoginPollResult {
	var saved *protocol.PoolAccountSummary
	poll := s.codexLogin.pollWithCommit(ctx, sessionID, func(commitCtx context.Context, a CodexDeviceAccount) error {
		summary, err := s.insertAccount(commitCtx, protocol.PoolAccount{
			Provider: protocol.PoolProviderCodex, Kind: protocol.PoolAccountKindOAuth, Label: a.Label, Email: a.Email,
			CodexAccountID: a.AccountID,
		}, a.Secret, nil)
		if err != nil {
			return err
		}
		saved = &summary
		return nil
	})
	switch {
	case poll.Pending:
		return protocol.PoolCodexLoginPollResult{Status: protocol.PoolLoginPending}
	case poll.Account == nil || saved == nil:
		return protocol.PoolCodexLoginPollResult{Status: protocol.PoolLoginError, Message: poll.Message}
	}
	return protocol.PoolCodexLoginPollResult{Status: protocol.PoolLoginComplete, Account: saved}
}

func (s *Service) CancelCodexLogin(sessionID string) bool { return s.codexLogin.Cancel(sessionID) }
