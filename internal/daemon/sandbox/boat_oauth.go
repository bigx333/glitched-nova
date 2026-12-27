package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultBoatOrigin is the origin hosting Boat.dev OAuth2 endpoints.
	DefaultBoatOrigin = "https://boat.dev"

	// DefaultBoatOAuthCallbackAddr is the preferred fixed loopback address for
	// Boat OAuth callbacks (falls back to 127.0.0.1:0 if already in use).
	DefaultBoatOAuthCallbackAddr = "127.0.0.1:27481"

	// BoatOAuthCallbackPath is the HTTP path for Boat OAuth loopback redirects.
	BoatOAuthCallbackPath = "/api/boat/callback"

	// BoatOAuthRefreshMargin refreshes OAuth access tokens 10 minutes before expiry
	// (matching autopr's BOAT_REFRESH_MARGIN_MS so rotation happens safely ahead of use).
	BoatOAuthRefreshMargin = 10 * time.Minute

	// BoatOAuthModeClaim is the clientless boat.dev/auth.md claim-ceremony flow.
	BoatOAuthModeClaim = "claim"
	// BoatOAuthModePKCE is the classic pre-registered client_id OAuth2 + PKCE flow.
	BoatOAuthModePKCE = "pkce"

	boatOAuthCallbackPath    = BoatOAuthCallbackPath
	boatOAuthFlowTimeout     = 10 * time.Minute
	boatOAuthRequestWindow   = 15 * time.Second
	boatAgentIdentityPath    = "/api/boat/agent/identity"
	boatAgentClaimPath       = "/api/boat/agent/identity/claim"
	boatGrantTypeClaim       = "urn:workos:agent-auth:grant-type:claim"
	boatGrantTypeJWTBearer   = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	defaultClaimPollInterval = 5 * time.Second
	defaultAssertionLifetime = 30 * 24 * time.Hour
)

// BoatOAuthScopes lists every OAuth2 scope Nova needs for Boat.dev sandboxes.
var BoatOAuthScopes = []string{
	"account.read",
	"sandbox.read",
	"sandbox.create",
	"sandbox.resume",
	"sandbox.fork",
	"sandbox.update",
	"sandbox.stop",
	"sandbox.delete-own",
	"exec",
	"file.read",
	"file.write",
	"ssh",
	"desktop",
	"host",
	"snapshot.read",
	"snapshot.write",
}

// ErrBoatOAuthNotConfigured indicates BOAT_OAUTH_CLIENT_ID is not set for PKCE sign-in.
var ErrBoatOAuthNotConfigured = errors.New("boat oauth client ID is not configured (set BOAT_OAUTH_CLIENT_ID or provide clientId)")

// ErrBoatEmailRequired indicates an email address is needed to start the clientless Boat claim ceremony.
var ErrBoatEmailRequired = errors.New("enter your boat.dev email address to sign in")

// ErrBoatOAuthRevoked indicates Boat rejected the refresh token or identity assertion (invalid_grant).
var ErrBoatOAuthRevoked = errors.New("boat oauth connection was revoked; sign in again in Settings")

// BoatOAuthError captures an OAuth2 token/authorization failure from Boat.dev.
type BoatOAuthError struct {
	StatusCode int
	Code       string
	Message    string
	Revoked    bool
	Cause      error
}

func (e *BoatOAuthError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return fmt.Sprintf("boat oauth error (%s)", e.Code)
	}
	return "boat oauth error"
}

func (e *BoatOAuthError) Unwrap() error {
	if e.Revoked {
		return ErrBoatOAuthRevoked
	}
	return e.Cause
}

// BoatOAuthTokens holds the OAuth2 token bundle returned by Boat.dev.
type BoatOAuthTokens struct {
	AccessToken        string
	RefreshToken       string
	ExpiresAt          time.Time
	Scope              string
	IdentityAssertion  string
	AssertionExpiresAt time.Time
}

// BoatOAuthStatus is the non-secret snapshot of Boat OAuth connection/flow state.
type BoatOAuthStatus struct {
	ClientConfigured bool       `json:"clientConfigured"`
	Connected        bool       `json:"connected"`
	Revoked          bool       `json:"revoked,omitempty"`
	Pending          bool       `json:"pending,omitempty"`
	FlowID           uint64     `json:"flowId,omitempty"`
	Mode             string     `json:"mode,omitempty"` // "claim" | "pkce"
	AuthURL          string     `json:"authUrl,omitempty"`
	VerificationURI  string     `json:"verificationUri,omitempty"`
	UserCode         string     `json:"userCode,omitempty"`
	CodeExpiresAt    *time.Time `json:"codeExpiresAt,omitempty"`
	IntervalSeconds  int        `json:"intervalSeconds,omitempty"`
	RedirectURI      string     `json:"redirectUri,omitempty"`
	Login            string     `json:"login,omitempty"`
	Email            string     `json:"email,omitempty"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	LastError        string     `json:"lastError,omitempty"`
}

// BoatOAuthStartOptions configures a Boat.dev sign-in flow.
// When Email is provided (or no OAuth ClientID is configured), StartFlow runs
// Boat's clientless claim ceremony (boat.dev/auth.md) with no client_id or
// loopback listener required. When ClientID is explicitly supplied (or
// BOAT_OAUTH_CLIENT_ID is set and Email is empty), StartFlow runs classic
// OAuth2 + PKCE.
type BoatOAuthStartOptions struct {
	Mode         string // "" (auto) | BoatOAuthModeClaim | BoatOAuthModePKCE
	Email        string
	ClientID     string
	ClientSecret string
	BaseURL      string
	Org          string
	CallbackAddr string // optional bind address override (PKCE mode only)
	RedirectURI  string // optional external loopback redirect URI owned by the desktop client (PKCE mode only)
}

// BoatOAuthCompleteRequest carries the OAuth2 redirect query parameters received
// by a local desktop loopback callback listener to be exchanged and saved on the hub.
type BoatOAuthCompleteRequest struct {
	State            string
	Code             string
	Error            string
	ErrorDescription string
}

// ListenBoatOAuthLoopback binds a local TCP listener for Boat OAuth callbacks.
// When addr is empty, it prefers DefaultBoatOAuthCallbackAddr (127.0.0.1:27481)
// so a static redirect URI can be registered with Boat, falling back to an
// ephemeral 127.0.0.1:0 port if the preferred port is busy.
func ListenBoatOAuthLoopback(addr string) (net.Listener, string, error) {
	bindAddr := strings.TrimSpace(addr)
	var (
		ln  net.Listener
		err error
	)
	if bindAddr != "" {
		ln, err = net.Listen("tcp", bindAddr)
	} else {
		ln, err = net.Listen("tcp", DefaultBoatOAuthCallbackAddr)
		if err != nil {
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
	}
	if err != nil {
		return nil, "", fmt.Errorf("bind boat oauth loopback listener: %w", err)
	}
	redirectURI := fmt.Sprintf("http://%s%s", ln.Addr().String(), BoatOAuthCallbackPath)
	return ln, redirectURI, nil
}

type pendingBoatOAuthFlow struct {
	gen             uint64
	mode            string // BoatOAuthModeClaim | BoatOAuthModePKCE
	state           string
	codeVerifier    string
	redirectURI     string
	authURL         string
	verificationURI string
	userCode        string
	claimToken      string
	pollInterval    time.Duration
	email           string
	clientID        string
	clientSecret    string
	baseURL         string
	org             string
	expiresAt       time.Time
	claimed         bool
	srv             *http.Server
	ctx             context.Context
	cancel          context.CancelFunc
}

// BoatOAuthManager coordinates Boat.dev clientless claim-ceremony auth
// (boat.dev/auth.md), optional OAuth2 + PKCE loopback sign-in, single-flight
// serialized token rotation, and token revocation.
type BoatOAuthManager struct {
	secrets           *SecretStore
	httpClient        *http.Client
	nowFn             func() time.Time
	envLookup         func(string) string
	onChange          func()
	claimPollInterval time.Duration // optional test override

	refreshMu sync.Mutex

	flowMu       sync.Mutex
	flowGen      uint64
	pending      *pendingBoatOAuthFlow
	lastError    string
	lastErrorGen uint64
}

// WithCredsLock serializes Boat credential mutations against token rotation
// and flow completion. Calling cancelFlows invalidates any in-flight or pending
// sign-in flow atomically before new settings are persisted.
func (m *BoatOAuthManager) WithCredsLock(fn func(cancelFlows func()) error) error {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	return fn(func() {
		m.flowMu.Lock()
		m.flowGen++
		old := m.pending
		m.pending = nil
		m.lastError = ""
		m.lastErrorGen = 0
		m.flowMu.Unlock()
		if old != nil {
			m.stopFlow(old)
		}
	})
}

// NewBoatOAuthManager creates a BoatOAuthManager backed by secrets.
func NewBoatOAuthManager(secrets *SecretStore) *BoatOAuthManager {
	return &BoatOAuthManager{
		secrets:    secrets,
		httpClient: &http.Client{Timeout: boatOAuthRequestWindow},
		nowFn:      func() time.Time { return time.Now().UTC() },
		envLookup:  os.Getenv,
	}
}

// SetOnChange registers an optional callback invoked when OAuth state changes
// (for example, when the browser callback finishes storing tokens).
func (m *BoatOAuthManager) SetOnChange(fn func()) {
	m.flowMu.Lock()
	m.onChange = fn
	m.flowMu.Unlock()
}

// SetHTTPClient overrides the HTTP client used for OAuth token/profile/revoke requests.
func (m *BoatOAuthManager) SetHTTPClient(c *http.Client) {
	if c != nil {
		m.httpClient = c
	}
}

// SetClaimPollInterval overrides the polling cadence for clientless claim ceremonies (for tests).
func (m *BoatOAuthManager) SetClaimPollInterval(d time.Duration) {
	m.flowMu.Lock()
	m.claimPollInterval = d
	m.flowMu.Unlock()
}

func (m *BoatOAuthManager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (m *BoatOAuthManager) lookupEnv(k string) string {
	if m.envLookup != nil {
		return strings.TrimSpace(m.envLookup(k))
	}
	return strings.TrimSpace(os.Getenv(k))
}

func boatOriginFromBaseURL(baseURL string) string {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return DefaultBoatOrigin
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return DefaultBoatOrigin
	}
	return u.Scheme + "://" + u.Host
}

func (m *BoatOAuthManager) resolveClientConfig(creds map[string]string, opts BoatOAuthStartOptions) (clientID, clientSecret, baseURL string) {
	clientID = firstNonEmpty(opts.ClientID, creds[CredOAuthClientID], m.lookupEnv("BOAT_OAUTH_CLIENT_ID"))
	clientSecret = firstNonEmpty(opts.ClientSecret, creds[CredOAuthClientSecret], m.lookupEnv("BOAT_OAUTH_CLIENT_SECRET"))
	baseURL = resolveBaseURL(creds, opts.BaseURL, DefaultBoatBaseURL)
	return clientID, clientSecret, baseURL
}

// AuthorizationURL constructs a Boat.dev OAuth2 + PKCE authorization URL.
func (m *BoatOAuthManager) AuthorizationURL(baseURL, clientID, redirectURI, state, codeChallenge string) (string, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return "", ErrBoatOAuthNotConfigured
	}
	origin := boatOriginFromBaseURL(baseURL)
	u, err := url.Parse(origin + "/api/boat/oauth2/authorize")
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", strings.Join(BoatOAuthScopes, " "))
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// StartFlow starts a Boat.dev sign-in flow and returns the pending status.
//
// By default (when Email is provided or no OAuth client_id is configured),
// StartFlow runs Boat's clientless claim ceremony (POST /api/boat/agent/identity)
// with background token polling on the hub — requiring zero OAuth client setup
// and working identically across macOS, Android/iOS, and remote VPS hubs.
//
// When a client_id is explicitly provided (or BOAT_OAUTH_CLIENT_ID is set and
// Email is omitted), StartFlow uses classic OAuth2 + PKCE loopback sign-in.
func (m *BoatOAuthManager) StartFlow(ctx context.Context, opts BoatOAuthStartOptions) (BoatOAuthStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	// Read saved settings and reserve the flow generation together under refreshMu
	// so an origin change in SetCredentials cannot interleave between reading the
	// old origin and reserving a generation that outlives the origin reset.
	m.refreshMu.Lock()
	var stored map[string]string
	if m.secrets != nil {
		stored, _ = m.secrets.Get(protocol.SandboxProviderBoat)
	}
	clientID, clientSecret, baseURL := m.resolveClientConfig(stored, opts)
	explicitClientID := strings.TrimSpace(opts.ClientID)
	email := strings.TrimSpace(opts.Email)
	org := firstNonEmpty(opts.Org, stored[CredOrg])

	usePKCE := explicitClientID != "" || (email == "" && clientID != "")
	switch strings.ToLower(strings.TrimSpace(opts.Mode)) {
	case BoatOAuthModeClaim:
		usePKCE = false
	case BoatOAuthModePKCE:
		usePKCE = true
	}
	if !usePKCE {
		if email == "" {
			email = strings.TrimSpace(stored[CredOAuthEmail])
		}
		if !isValidBoatEmail(email) {
			m.refreshMu.Unlock()
			return BoatOAuthStatus{}, ErrBoatEmailRequired
		}
	} else if clientID == "" {
		m.refreshMu.Unlock()
		return BoatOAuthStatus{}, ErrBoatOAuthNotConfigured
	}

	gen, old := m.reserveFlowAttemptLocked()
	m.refreshMu.Unlock()
	if old != nil {
		m.stopFlow(old)
	}

	if !usePKCE {
		return m.startClaimFlow(ctx, gen, stored, baseURL, org, email)
	}

	state, err := randomBase64URL(32)
	if err != nil {
		return BoatOAuthStatus{}, fmt.Errorf("generate oauth state: %w", err)
	}
	verifier, err := randomBase64URL(48)
	if err != nil {
		return BoatOAuthStatus{}, fmt.Errorf("generate pkce verifier: %w", err)
	}
	challenge := pkceChallengeS256(verifier)

	var (
		ln          net.Listener
		redirectURI = strings.TrimSpace(opts.RedirectURI)
	)
	if redirectURI == "" {
		ln, redirectURI, err = ListenBoatOAuthLoopback(opts.CallbackAddr)
		if err != nil {
			return BoatOAuthStatus{}, err
		}
	}

	authURL, err := m.AuthorizationURL(baseURL, clientID, redirectURI, state, challenge)
	if err != nil {
		if ln != nil {
			_ = ln.Close()
		}
		return BoatOAuthStatus{}, err
	}

	flowCtx, cancel := context.WithTimeout(context.Background(), boatOAuthFlowTimeout)
	flow := &pendingBoatOAuthFlow{
		gen:          gen,
		mode:         BoatOAuthModePKCE,
		state:        state,
		codeVerifier: verifier,
		redirectURI:  redirectURI,
		authURL:      authURL,
		clientID:     clientID,
		clientSecret: clientSecret,
		baseURL:      baseURL,
		org:          org,
		expiresAt:    m.now().Add(boatOAuthFlowTimeout),
		ctx:          flowCtx,
		cancel:       cancel,
	}

	if ln != nil {
		mux := http.NewServeMux()
		mux.HandleFunc(boatOAuthCallbackPath, func(w http.ResponseWriter, r *http.Request) {
			m.handleCallback(flow, w, r)
		})
		flow.srv = &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	m.flowMu.Lock()
	if m.flowGen != gen {
		m.flowMu.Unlock()
		cancel()
		if ln != nil {
			_ = ln.Close()
		}
		return BoatOAuthStatus{}, errors.New("Boat sign-in was cancelled or superseded")
	}
	m.pending = flow
	m.lastError = ""
	m.lastErrorGen = 0
	res := m.buildStatus(stored, flow, "", 0)
	m.flowMu.Unlock()

	if ln != nil {
		go func() {
			_ = flow.srv.Serve(ln)
		}()
	}
	go func() {
		<-flowCtx.Done()
		m.clearPendingIfMatch(flow)
		m.stopFlow(flow)
	}()

	return res, nil
}

type boatClaimMaterials struct {
	ClaimToken      string
	UserCode        string
	VerificationURI string
	ExpiresIn       int
	IntervalSeconds int
}

func isValidBoatEmail(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	at := strings.IndexByte(s, '@')
	if at <= 0 || at >= len(s)-1 || strings.IndexByte(s[at+1:], '@') >= 0 {
		return false
	}
	domain := s[at+1:]
	return strings.Contains(domain, ".") && !strings.HasPrefix(domain, ".") && !strings.HasSuffix(domain, ".")
}

func validateBoatVerificationURI(baseURL, rawURI string) (string, error) {
	trimmed := strings.TrimSpace(rawURI)
	if trimmed == "" {
		return "", errors.New("Boat did not return a verification URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("Boat returned an invalid verification URL")
	}
	origin := boatOriginFromBaseURL(baseURL)
	ou, err := url.Parse(origin)
	if err != nil {
		return "", err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != strings.ToLower(ou.Scheme) || !strings.EqualFold(u.Host, ou.Host) {
		return "", fmt.Errorf("Boat verification URL host %q did not match expected origin %q", u.Host, ou.Host)
	}
	if scheme != "https" && !isLoopbackOriginHost(ou.Hostname()) {
		return "", errors.New("Boat verification URL must use HTTPS")
	}
	return u.String(), nil
}

func isLoopbackOriginHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (m *BoatOAuthManager) reserveFlowAttemptLocked() (uint64, *pendingBoatOAuthFlow) {
	m.flowMu.Lock()
	m.flowGen++
	gen := m.flowGen
	old := m.pending
	m.pending = nil
	m.lastError = ""
	m.lastErrorGen = 0
	m.flowMu.Unlock()
	return gen, old
}

func (m *BoatOAuthManager) setLastErrorIfGen(gen uint64, msg string) {
	m.flowMu.Lock()
	if m.flowGen == gen {
		m.lastError = strings.TrimSpace(msg)
		m.lastErrorGen = gen
	}
	m.flowMu.Unlock()
}

func (m *BoatOAuthManager) startClaimFlow(ctx context.Context, gen uint64, stored map[string]string, baseURL, org, email string) (BoatOAuthStatus, error) {
	reqCtx, cancelReq := context.WithTimeout(ctx, boatOAuthRequestWindow)
	defer cancelReq()

	materials, err := m.registerBoatClaim(reqCtx, baseURL, email)
	if err != nil {
		m.setLastErrorIfGen(gen, err.Error())
		return BoatOAuthStatus{}, err
	}
	verURI, err := validateBoatVerificationURI(baseURL, materials.VerificationURI)
	if err != nil {
		m.setLastErrorIfGen(gen, err.Error())
		return BoatOAuthStatus{}, err
	}
	if strings.TrimSpace(materials.ClaimToken) == "" || strings.TrimSpace(materials.UserCode) == "" {
		err := errors.New("Boat returned an incomplete sign-in challenge")
		m.setLastErrorIfGen(gen, err.Error())
		return BoatOAuthStatus{}, err
	}

	ttl := boatOAuthFlowTimeout
	if materials.ExpiresIn > 0 {
		ttl = min(time.Duration(materials.ExpiresIn)*time.Second, 30*time.Minute)
	}
	interval := defaultClaimPollInterval
	if materials.IntervalSeconds > 0 {
		interval = time.Duration(materials.IntervalSeconds) * time.Second
		if interval < time.Second {
			interval = time.Second
		} else if interval > 30*time.Second {
			interval = 30 * time.Second
		}
	}
	m.flowMu.Lock()
	pollOverride := m.claimPollInterval
	m.flowMu.Unlock()
	if pollOverride > 0 {
		interval = pollOverride
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	flow := &pendingBoatOAuthFlow{
		gen:             gen,
		mode:            BoatOAuthModeClaim,
		authURL:         verURI,
		verificationURI: verURI,
		userCode:        strings.TrimSpace(materials.UserCode),
		claimToken:      strings.TrimSpace(materials.ClaimToken),
		pollInterval:    interval,
		email:           email,
		baseURL:         baseURL,
		org:             org,
		expiresAt:       m.now().Add(ttl),
		ctx:             cancelCtx,
		cancel:          cancel,
	}

	m.flowMu.Lock()
	if m.flowGen != gen {
		m.flowMu.Unlock()
		cancel()
		return BoatOAuthStatus{}, errors.New("Boat sign-in was cancelled or superseded")
	}
	m.pending = flow
	m.lastError = ""
	m.lastErrorGen = 0
	res := m.buildStatus(stored, flow, "", 0)
	m.flowMu.Unlock()

	go m.pollClaimFlow(cancelCtx, ttl, flow)

	return res, nil
}

func (m *BoatOAuthManager) registerBoatClaim(ctx context.Context, baseURL, email string) (boatClaimMaterials, error) {
	origin := boatOriginFromBaseURL(baseURL)
	mat, code, err := m.postAgentIdentity(ctx, origin, map[string]string{
		"type":       "service_auth",
		"login_hint": email,
	})
	if err == nil {
		return mat, nil
	}
	if code != "service_auth_not_enabled" {
		return boatClaimMaterials{}, err
	}

	// Fallback when service_auth is disabled on the target host: register
	// anonymous and immediately initiate a claim ceremony with the email.
	anon, _, err := m.postAgentIdentity(ctx, origin, map[string]string{"type": "anonymous"})
	if err != nil {
		return boatClaimMaterials{}, err
	}
	if strings.TrimSpace(anon.ClaimToken) == "" {
		return boatClaimMaterials{}, errors.New("Boat did not return a claim token")
	}
	claimMat, err := m.postAgentClaim(ctx, origin, anon.ClaimToken, email)
	if err != nil {
		return boatClaimMaterials{}, err
	}
	claimMat.ClaimToken = anon.ClaimToken
	return claimMat, nil
}

func (m *BoatOAuthManager) postAgentIdentity(ctx context.Context, origin string, body map[string]string) (boatClaimMaterials, string, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return boatClaimMaterials{}, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+boatAgentIdentityPath, bytes.NewReader(payload))
	if err != nil {
		return boatClaimMaterials{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := pickHTTPClient(m.httpClient).Do(req)
	if err != nil {
		return boatClaimMaterials{}, "", fmt.Errorf("could not reach Boat: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return boatClaimMaterials{}, "", fmt.Errorf("read boat identity response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errCode, msg := parseBoatOAuthErrorBody(raw, resp.StatusCode)
		return boatClaimMaterials{}, errCode, &BoatOAuthError{Code: errCode, Message: msg}
	}

	var parsed struct {
		ClaimToken      string `json:"claim_token"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Claim           *struct {
			UserCode        string `json:"user_code"`
			VerificationURI string `json:"verification_uri"`
			ExpiresIn       int    `json:"expires_in"`
			Interval        int    `json:"interval"`
		} `json:"claim"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return boatClaimMaterials{}, "", errors.New("Boat returned an unexpected sign-in response")
	}
	out := boatClaimMaterials{
		ClaimToken:      strings.TrimSpace(parsed.ClaimToken),
		UserCode:        strings.TrimSpace(parsed.UserCode),
		VerificationURI: strings.TrimSpace(parsed.VerificationURI),
		ExpiresIn:       parsed.ExpiresIn,
		IntervalSeconds: parsed.Interval,
	}
	if parsed.Claim != nil {
		if out.UserCode == "" {
			out.UserCode = strings.TrimSpace(parsed.Claim.UserCode)
		}
		if out.VerificationURI == "" {
			out.VerificationURI = strings.TrimSpace(parsed.Claim.VerificationURI)
		}
		if out.ExpiresIn == 0 {
			out.ExpiresIn = parsed.Claim.ExpiresIn
		}
		if out.IntervalSeconds == 0 {
			out.IntervalSeconds = parsed.Claim.Interval
		}
	}
	return out, "", nil
}

func (m *BoatOAuthManager) postAgentClaim(ctx context.Context, origin, claimToken, email string) (boatClaimMaterials, error) {
	payload, err := json.Marshal(map[string]string{
		"claim_token": claimToken,
		"email":       email,
	})
	if err != nil {
		return boatClaimMaterials{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+boatAgentClaimPath, bytes.NewReader(payload))
	if err != nil {
		return boatClaimMaterials{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := pickHTTPClient(m.httpClient).Do(req)
	if err != nil {
		return boatClaimMaterials{}, fmt.Errorf("could not reach Boat: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return boatClaimMaterials{}, fmt.Errorf("read boat claim response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errCode, msg := parseBoatOAuthErrorBody(raw, resp.StatusCode)
		return boatClaimMaterials{}, &BoatOAuthError{Code: errCode, Message: msg}
	}

	var parsed struct {
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Claim           *struct {
			UserCode        string `json:"user_code"`
			VerificationURI string `json:"verification_uri"`
			ExpiresIn       int    `json:"expires_in"`
			Interval        int    `json:"interval"`
		} `json:"claim"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return boatClaimMaterials{}, errors.New("Boat returned an unexpected claim response")
	}
	out := boatClaimMaterials{
		ClaimToken:      claimToken,
		UserCode:        strings.TrimSpace(parsed.UserCode),
		VerificationURI: strings.TrimSpace(parsed.VerificationURI),
		ExpiresIn:       parsed.ExpiresIn,
		IntervalSeconds: parsed.Interval,
	}
	if parsed.Claim != nil {
		if out.UserCode == "" {
			out.UserCode = strings.TrimSpace(parsed.Claim.UserCode)
		}
		if out.VerificationURI == "" {
			out.VerificationURI = strings.TrimSpace(parsed.Claim.VerificationURI)
		}
		if out.ExpiresIn == 0 {
			out.ExpiresIn = parsed.Claim.ExpiresIn
		}
		if out.IntervalSeconds == 0 {
			out.IntervalSeconds = parsed.Claim.Interval
		}
	}
	return out, nil
}

func (m *BoatOAuthManager) pollClaimFlow(cancelCtx context.Context, ttl time.Duration, flow *pendingBoatOAuthFlow) {
	pollCtx, cancelPoll := context.WithTimeout(cancelCtx, ttl)
	defer func() {
		cancelPoll()
		m.clearPendingIfMatch(flow)
		if flow.cancel != nil {
			flow.cancel()
		}
	}()

	const expireMsg = "Boat sign-in code expired. Get a new code to try again."
	interval := flow.pollInterval
	if interval <= 0 {
		interval = defaultClaimPollInterval
	}
	consecutiveTransientErrs := 0

	failFlow := func(msg string) {
		if m.clearPendingWithError(flow, msg) {
			m.notifyChange()
		}
	}
	backoffInterval := func() {
		m.flowMu.Lock()
		hasOverride := m.claimPollInterval > 0
		m.flowMu.Unlock()
		if !hasOverride {
			interval = min(interval+5*time.Second, 30*time.Second)
		}
	}
	handlePollDone := func() {
		if cancelCtx.Err() == nil && errors.Is(pollCtx.Err(), context.DeadlineExceeded) {
			failFlow(expireMsg)
		}
	}

	for {
		timer := time.NewTimer(interval)
		select {
		case <-pollCtx.Done():
			timer.Stop()
			handlePollDone()
			return
		case <-timer.C:
		}

		if !m.isPendingFlow(flow) {
			return
		}

		reqCtx, cancelReq := context.WithTimeout(pollCtx, boatOAuthRequestWindow)
		tokens, err := m.PollClaimToken(reqCtx, flow.baseURL, flow.claimToken)
		cancelReq()
		if err != nil {
			if pollCtx.Err() != nil {
				handlePollDone()
				return
			}
			var oauthErr *BoatOAuthError
			if errors.As(err, &oauthErr) {
				switch {
				case oauthErr.Code == "authorization_pending":
					consecutiveTransientErrs = 0
					continue
				case oauthErr.Code == "slow_down" || oauthErr.StatusCode == http.StatusTooManyRequests:
					consecutiveTransientErrs = 0
					backoffInterval()
					continue
				case oauthErr.Code == "expired_token":
					failFlow(expireMsg)
					return
				case oauthErr.StatusCode >= 500:
					consecutiveTransientErrs++
					if consecutiveTransientErrs < 4 {
						backoffInterval()
						continue
					}
					failFlow(oauthErr.Error())
					return
				default:
					failFlow(oauthErr.Error())
					return
				}
			}
			consecutiveTransientErrs++
			if consecutiveTransientErrs < 4 {
				backoffInterval()
				continue
			}
			failFlow(err.Error())
			return
		}

		// Claim succeeded! Mark flow claimed before profile lookup; use cancelCtx
		// (not pollCtx) so code TTL expiry during profile lookup cannot discard
		// already-redeemed tokens unless explicitly cancelled/disconnected/replaced.
		if !m.claimPendingFlow(flow) {
			return
		}

		profCtx, cancelProf := context.WithTimeout(cancelCtx, boatOAuthRequestWindow)
		login, email, _ := m.FetchProfile(profCtx, flow.baseURL, tokens.AccessToken)
		cancelProf()
		if strings.TrimSpace(email) == "" {
			email = flow.email
		}
		_, _ = m.commitFlowCredentials(flow, tokens, "", "", flow.baseURL, flow.org, login, email)
		return
	}
}

func (m *BoatOAuthManager) isPendingFlow(flow *pendingBoatOAuthFlow) bool {
	m.flowMu.Lock()
	ok := m.pending == flow && !flow.claimed
	m.flowMu.Unlock()
	return ok
}

func (m *BoatOAuthManager) claimPendingFlow(flow *pendingBoatOAuthFlow) bool {
	m.flowMu.Lock()
	defer m.flowMu.Unlock()
	if m.pending != flow || flow.claimed {
		return false
	}
	flow.claimed = true
	return true
}

func (m *BoatOAuthManager) clearPendingWithError(flow *pendingBoatOAuthFlow, msg string) bool {
	m.flowMu.Lock()
	defer m.flowMu.Unlock()
	if m.pending != flow {
		return false
	}
	m.pending = nil
	m.lastError = strings.TrimSpace(msg)
	m.lastErrorGen = flow.gen
	return true
}

func (m *BoatOAuthManager) commitFlowCredentials(
	flow *pendingBoatOAuthFlow,
	tokens BoatOAuthTokens,
	clientID, clientSecret, baseURL, org, login, email string,
) (bool, error) {
	m.refreshMu.Lock()
	m.flowMu.Lock()
	if m.pending != flow || (flow.ctx != nil && flow.ctx.Err() != nil) {
		m.flowMu.Unlock()
		m.refreshMu.Unlock()
		return false, nil
	}
	serr := m.saveOAuthCredentialsLocked(tokens, clientID, clientSecret, baseURL, org, login, email)
	m.pending = nil
	if serr != nil {
		m.lastError = strings.TrimSpace(serr.Error())
		m.lastErrorGen = flow.gen
		m.flowMu.Unlock()
		m.refreshMu.Unlock()
		m.notifyChange()
		return false, serr
	}
	m.lastError = ""
	m.lastErrorGen = 0
	m.flowMu.Unlock()
	m.refreshMu.Unlock()
	m.notifyChange()
	return true, nil
}

// CompleteFlow verifies state, claims the pending OAuth flow single-use,
// exchanges the authorization code + PKCE verifier with Boat.dev, fetches the
// user profile, and persists the OAuth tokens into the hub's SecretStore.
func (m *BoatOAuthManager) CompleteFlow(ctx context.Context, req BoatOAuthCompleteRequest) (BoatOAuthStatus, error) {
	m.flowMu.Lock()
	flow := m.pending
	if flow == nil || m.now().After(flow.expiresAt) || subtle.ConstantTimeCompare([]byte(req.State), []byte(flow.state)) != 1 {
		m.flowMu.Unlock()
		return m.Status(), errors.New("this Boat sign-in link expired or did not match; start connecting Boat again from Glitched Nova Settings")
	}
	// Claim single-use BEFORE exchanging so a browser reload cannot replay the
	// authorization code and cause Boat to revoke the new tokens.
	if flow.claimed {
		m.flowMu.Unlock()
		return m.Status(), nil
	}
	flow.claimed = true
	m.flowMu.Unlock()

	return m.completeClaimedFlow(ctx, flow, req)
}

func (m *BoatOAuthManager) completeClaimedFlow(ctx context.Context, flow *pendingBoatOAuthFlow, req BoatOAuthCompleteRequest) (BoatOAuthStatus, error) {
	defer func() {
		m.clearPendingIfMatch(flow)
		go func() {
			time.Sleep(500 * time.Millisecond)
			m.stopFlow(flow)
		}()
	}()

	if errParam := strings.TrimSpace(req.Error); errParam != "" {
		desc := strings.TrimSpace(req.ErrorDescription)
		msg := desc
		if msg == "" {
			msg = fmt.Sprintf("Boat sign-in was declined (%s).", errParam)
		}
		if m.clearPendingWithError(flow, msg) {
			m.notifyChange()
		}
		return m.Status(), errors.New(msg)
	}

	code := strings.TrimSpace(req.Code)
	if code == "" {
		msg := "Boat did not return an authorization code."
		if m.clearPendingWithError(flow, msg) {
			m.notifyChange()
		}
		return m.Status(), errors.New(msg)
	}

	reqCtx, cancel := context.WithTimeout(ctx, boatOAuthRequestWindow)
	defer cancel()

	tokens, err := m.ExchangeCode(reqCtx, flow.baseURL, flow.clientID, flow.clientSecret, code, flow.codeVerifier, flow.redirectURI)
	if err != nil {
		if m.clearPendingWithError(flow, err.Error()) {
			m.notifyChange()
		}
		return m.Status(), err
	}

	login, email, _ := m.FetchProfile(reqCtx, flow.baseURL, tokens.AccessToken)
	committed, err := m.commitFlowCredentials(flow, tokens, flow.clientID, flow.clientSecret, flow.baseURL, flow.org, login, email)
	if err != nil {
		return m.Status(), err
	}
	if !committed {
		return m.Status(), errors.New("this Boat sign-in was cancelled or superseded; start connecting Boat again from Glitched Nova Settings")
	}
	return m.Status(), nil
}

// CancelFlow shuts down any active loopback OAuth listener or claim flow.
func (m *BoatOAuthManager) CancelFlow() {
	m.flowMu.Lock()
	m.flowGen++
	flow := m.pending
	m.pending = nil
	m.flowMu.Unlock()
	if flow != nil {
		m.stopFlow(flow)
	}
}

func (m *BoatOAuthManager) clearPendingIfMatch(flow *pendingBoatOAuthFlow) {
	m.flowMu.Lock()
	if m.pending == flow {
		m.pending = nil
	}
	m.flowMu.Unlock()
}

func (m *BoatOAuthManager) stopFlow(flow *pendingBoatOAuthFlow) {
	if flow == nil {
		return
	}
	if flow.cancel != nil {
		flow.cancel()
	}
	if flow.srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = flow.srv.Shutdown(shutCtx)
	}
}

func (m *BoatOAuthManager) handleCallback(flow *pendingBoatOAuthFlow, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	q := r.URL.Query()
	gotState := q.Get("state")
	if subtle.ConstantTimeCompare([]byte(gotState), []byte(flow.state)) != 1 {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, RenderBoatOAuthResultHTML("Sign-in expired", "This Boat sign-in link expired or did not match. Start connecting Boat again from Glitched Nova Settings.", false))
		return
	}

	// Claim the authorization code single-use BEFORE exchanging it so a browser
	// reload cannot replay the code and cause Boat to revoke the new tokens.
	m.flowMu.Lock()
	if flow.claimed {
		m.flowMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, RenderBoatOAuthResultHTML("Already connected", "Boat sign-in has already been processed. You can close this tab and return to Glitched Nova.", true))
		return
	}
	flow.claimed = true
	m.flowMu.Unlock()

	req := BoatOAuthCompleteRequest{
		State:            gotState,
		Code:             q.Get("code"),
		Error:            q.Get("error"),
		ErrorDescription: q.Get("error_description"),
	}
	st, err := m.completeClaimedFlow(r.Context(), flow, req)
	if err != nil {
		title := "Sign-in failed"
		statusCode := http.StatusBadGateway
		if strings.TrimSpace(req.Error) != "" {
			title = "Sign-in cancelled"
			statusCode = http.StatusOK
		} else if strings.TrimSpace(req.Code) == "" {
			statusCode = http.StatusBadRequest
		}
		w.WriteHeader(statusCode)
		_, _ = io.WriteString(w, RenderBoatOAuthResultHTML(title, err.Error(), false))
		return
	}

	ident := firstNonEmpty(st.Email, st.Login, "your Boat account")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, RenderBoatOAuthResultHTML("Connected to boat.dev", fmt.Sprintf("Signed in as %s. You can close this tab and return to Glitched Nova.", ident), true))
}

func (m *BoatOAuthManager) setLastError(msg string) {
	m.flowMu.Lock()
	m.lastError = strings.TrimSpace(msg)
	if m.lastError == "" {
		m.lastErrorGen = 0
	} else {
		m.lastErrorGen = m.flowGen
	}
	m.flowMu.Unlock()
}

func (m *BoatOAuthManager) notifyChange() {
	m.flowMu.Lock()
	fn := m.onChange
	m.flowMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (m *BoatOAuthManager) saveOAuthCredentialsLocked(
	tokens BoatOAuthTokens,
	clientID, clientSecret, baseURL, org, login, email string,
) error {
	if m.secrets == nil {
		return errors.New("secret store unavailable")
	}
	existing, _ := m.secrets.Get(protocol.SandboxProviderBoat)
	next := make(map[string]string, len(existing)+10)
	for k, v := range existing {
		next[k] = v
	}
	delete(next, CredAPIKey)
	next[CredAuthMethod] = "oauth"
	next[CredAccessToken] = tokens.AccessToken
	if strings.TrimSpace(tokens.RefreshToken) != "" {
		next[CredRefreshToken] = strings.TrimSpace(tokens.RefreshToken)
		delete(next, CredIdentityAssertion)
		delete(next, CredAssertionExpiresAt)
	} else {
		delete(next, CredRefreshToken)
	}
	if strings.TrimSpace(tokens.IdentityAssertion) != "" {
		next[CredIdentityAssertion] = strings.TrimSpace(tokens.IdentityAssertion)
		if !tokens.AssertionExpiresAt.IsZero() {
			next[CredAssertionExpiresAt] = tokens.AssertionExpiresAt.UTC().Format(time.RFC3339Nano)
		} else {
			next[CredAssertionExpiresAt] = m.now().Add(defaultAssertionLifetime).UTC().Format(time.RFC3339Nano)
		}
	}
	next[CredTokenExpiresAt] = tokens.ExpiresAt.UTC().Format(time.RFC3339Nano)
	next[CredOAuthScope] = tokens.Scope
	delete(next, CredOAuthRevoked)
	if strings.TrimSpace(login) != "" {
		next[CredOAuthLogin] = strings.TrimSpace(login)
	}
	if strings.TrimSpace(email) != "" {
		next[CredOAuthEmail] = strings.TrimSpace(email)
	}
	if strings.TrimSpace(clientID) != "" {
		next[CredOAuthClientID] = strings.TrimSpace(clientID)
	}
	if strings.TrimSpace(clientSecret) != "" {
		next[CredOAuthClientSecret] = strings.TrimSpace(clientSecret)
	}
	// Always bind every saved token bundle to its exact issuing API URL so a
	// concurrent or prior custom base URL can never hijack default-origin tokens.
	next[CredBaseURL] = strings.TrimRight(resolveBaseURL(nil, baseURL, DefaultBoatBaseURL), "/")
	if strings.TrimSpace(org) != "" {
		next[CredOrg] = strings.TrimSpace(org)
	}
	return m.secrets.Set(protocol.SandboxProviderBoat, next)
}

// ExchangeCode exchanges an authorization code + PKCE verifier for Boat OAuth tokens.
func (m *BoatOAuthManager) ExchangeCode(ctx context.Context, baseURL, clientID, clientSecret, code, codeVerifier, redirectURI string) (BoatOAuthTokens, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("code_verifier", codeVerifier)
	form.Set("redirect_uri", redirectURI)
	return m.tokenRequest(ctx, baseURL, clientID, clientSecret, form, true)
}

// Refresh exchanges a refresh token for rotated Boat OAuth tokens (PKCE flow).
func (m *BoatOAuthManager) Refresh(ctx context.Context, baseURL, clientID, clientSecret, refreshToken string) (BoatOAuthTokens, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	return m.tokenRequest(ctx, baseURL, clientID, clientSecret, form, true)
}

// PollClaimToken polls Boat's token endpoint for a completed clientless claim ceremony.
func (m *BoatOAuthManager) PollClaimToken(ctx context.Context, baseURL, claimToken string) (BoatOAuthTokens, error) {
	form := url.Values{}
	form.Set("grant_type", boatGrantTypeClaim)
	form.Set("claim_token", strings.TrimSpace(claimToken))
	return m.tokenRequest(ctx, baseURL, "", "", form, false)
}

// RefreshWithAssertion exchanges a valid Boat identity_assertion for a fresh
// access token and renewed 30-day identity_assertion (boat.dev/auth.md Step 5).
func (m *BoatOAuthManager) RefreshWithAssertion(ctx context.Context, baseURL, assertion string) (BoatOAuthTokens, error) {
	resolvedBase := resolveBaseURL(nil, baseURL, DefaultBoatBaseURL)
	resource := strings.TrimRight(resolvedBase, "/") + "/"
	form := url.Values{}
	form.Set("grant_type", boatGrantTypeJWTBearer)
	form.Set("assertion", strings.TrimSpace(assertion))
	form.Set("resource", resource)
	return m.tokenRequest(ctx, baseURL, "", "", form, false)
}

func parseBoatOAuthErrorBody(raw []byte, statusCode int) (code, msg string) {
	var errResp struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		Message          string `json:"message"`
	}
	_ = json.Unmarshal(raw, &errResp)
	code = strings.TrimSpace(errResp.Error)
	msg = strings.TrimSpace(errResp.ErrorDescription)
	if msg == "" {
		msg = strings.TrimSpace(errResp.Message)
	}
	if msg == "" {
		if code != "" {
			msg = fmt.Sprintf("Boat rejected the request (%s).", code)
		} else {
			msg = fmt.Sprintf("Boat rejected the request (%d).", statusCode)
		}
	}
	return code, msg
}

func parseBoatAssertionExpires(raw json.RawMessage, now time.Time) time.Time {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return time.Time{}
	}
	var asStr string
	if err := json.Unmarshal(raw, &asStr); err == nil {
		if t := parseTimeRFC3339(asStr); !t.IsZero() {
			return t
		}
	}
	var asNum int64
	if err := json.Unmarshal(raw, &asNum); err == nil && asNum > 0 {
		if asNum > 1_000_000_000 {
			return time.Unix(asNum, 0).UTC()
		}
		return now.Add(time.Duration(asNum) * time.Second)
	}
	return time.Time{}
}

func (m *BoatOAuthManager) tokenRequest(ctx context.Context, baseURL, clientID, clientSecret string, form url.Values, requireRefresh bool) (BoatOAuthTokens, error) {
	clientID = strings.TrimSpace(clientID)
	if requireRefresh && clientID == "" {
		return BoatOAuthTokens{}, ErrBoatOAuthNotConfigured
	}
	if clientID != "" {
		form.Set("client_id", clientID)
	}
	if strings.TrimSpace(clientSecret) != "" {
		form.Set("client_secret", strings.TrimSpace(clientSecret))
	}

	origin := boatOriginFromBaseURL(baseURL)
	endpoint := origin + "/api/boat/oauth2/token"
	requestedAt := m.now()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return BoatOAuthTokens{}, &BoatOAuthError{Message: fmt.Sprintf("build boat token request: %v", err), Cause: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := pickHTTPClient(m.httpClient).Do(req)
	if err != nil {
		return BoatOAuthTokens{}, fmt.Errorf("could not reach Boat: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return BoatOAuthTokens{}, fmt.Errorf("read boat token response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errCode, msg := parseBoatOAuthErrorBody(raw, resp.StatusCode)
		return BoatOAuthTokens{}, &BoatOAuthError{
			StatusCode: resp.StatusCode,
			Code:       errCode,
			Message:    msg,
			Revoked:    errCode == "invalid_grant",
		}
	}

	var parsed struct {
		AccessToken       string          `json:"access_token"`
		RefreshToken      string          `json:"refresh_token"`
		ExpiresIn         int64           `json:"expires_in"`
		Scope             string          `json:"scope"`
		IdentityAssertion string          `json:"identity_assertion"`
		AssertionExpires  json.RawMessage `json:"assertion_expires"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || strings.TrimSpace(parsed.AccessToken) == "" {
		return BoatOAuthTokens{}, &BoatOAuthError{Message: "Boat returned an unexpected token response."}
	}
	if requireRefresh && strings.TrimSpace(parsed.RefreshToken) == "" {
		return BoatOAuthTokens{}, &BoatOAuthError{Message: "Boat returned an unexpected token response."}
	}
	expiresIn := parsed.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	scope := strings.TrimSpace(parsed.Scope)
	if scope == "" {
		scope = strings.Join(BoatOAuthScopes, " ")
	}
	return BoatOAuthTokens{
		AccessToken:        strings.TrimSpace(parsed.AccessToken),
		RefreshToken:       strings.TrimSpace(parsed.RefreshToken),
		ExpiresAt:          requestedAt.Add(time.Duration(expiresIn) * time.Second),
		Scope:              scope,
		IdentityAssertion:  strings.TrimSpace(parsed.IdentityAssertion),
		AssertionExpiresAt: parseBoatAssertionExpires(parsed.AssertionExpires, requestedAt),
	}, nil
}

// Revoke revokes a Boat OAuth refresh token at /api/boat/oauth2/revoke.
func (m *BoatOAuthManager) Revoke(ctx context.Context, baseURL, token string) error {
	return m.RevokeWithHint(ctx, baseURL, token, "")
}

// RevokeWithHint revokes a Boat token (refresh_token or access_token) at /api/boat/oauth2/revoke.
func (m *BoatOAuthManager) RevokeWithHint(ctx context.Context, baseURL, token, tokenTypeHint string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	origin := boatOriginFromBaseURL(baseURL)
	form := url.Values{}
	form.Set("token", token)
	if hint := strings.TrimSpace(tokenTypeHint); hint != "" {
		form.Set("token_type_hint", hint)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/boat/oauth2/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := pickHTTPClient(m.httpClient).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("boat revoke failed (%d)", resp.StatusCode)
	}
	return nil
}

// FetchProfile retrieves the Boat user login and email from GET /api/v1/me.
func (m *BoatOAuthManager) FetchProfile(ctx context.Context, baseURL, accessToken string) (login, email string, err error) {
	baseURL = resolveBaseURL(nil, baseURL, DefaultBoatBaseURL)
	var resp boatMeResponse
	_, _, err = doJSONRequest(ctx, m.httpClient, protocol.SandboxProviderBoat, http.MethodGet, baseURL+"/me", map[string]string{
		"Authorization": "Bearer " + strings.TrimSpace(accessToken),
	}, nil, &resp)
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(resp.User.Login), strings.TrimSpace(resp.User.Email), nil
}

// EnsureFreshCreds returns creds with a guaranteed-fresh Boat OAuth access token.
// Concurrent calls serialize under refreshMu so Boat never sees overlapping
// refreshes or a replayed refresh token.
func (m *BoatOAuthManager) EnsureFreshCreds(ctx context.Context, creds map[string]string) (map[string]string, error) {
	if !usesBoatOAuth(creds) {
		return creds, nil
	}
	if strings.EqualFold(strings.TrimSpace(creds[CredOAuthRevoked]), "true") {
		return nil, ErrBoatOAuthRevoked
	}

	if !boatTokenNeedsRefresh(creds, m.now()) {
		return creds, nil
	}

	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	// Re-read from SecretStore authoritatively so concurrent rotation or Disconnect is honored.
	current := creds
	if m.secrets != nil {
		latest, err := m.secrets.Get(protocol.SandboxProviderBoat)
		if err != nil {
			return nil, fmt.Errorf("read boat oauth credentials: %w", err)
		}
		current = latest
	}
	if len(current) == 0 || !usesBoatOAuth(current) {
		return nil, ErrMissingCredentials
	}
	if strings.EqualFold(strings.TrimSpace(current[CredOAuthRevoked]), "true") {
		return nil, ErrBoatOAuthRevoked
	}
	if !boatTokenNeedsRefresh(current, m.now()) {
		return current, nil
	}

	refreshToken := strings.TrimSpace(current[CredRefreshToken])
	assertion := strings.TrimSpace(current[CredIdentityAssertion])
	if refreshToken == "" && assertion == "" {
		if strings.TrimSpace(current[CredAccessToken]) != "" {
			return current, nil
		}
		return nil, ErrMissingCredentials
	}

	clientID, clientSecret, baseURL := m.resolveClientConfig(current, BoatOAuthStartOptions{})
	useAssertion := refreshToken == "" && assertion != ""
	if !useAssertion && clientID == "" {
		return nil, ErrBoatOAuthNotConfigured
	}
	if useAssertion {
		if aExp := parseTimeRFC3339(current[CredAssertionExpiresAt]); !aExp.IsZero() && !m.now().Before(aExp) {
			m.markRevokedLocked(current)
			m.notifyChange()
			return nil, ErrBoatOAuthRevoked
		}
	}

	// Retry once on transient non-revoked failure (matches autopr ADR 0001).
	var (
		tokens BoatOAuthTokens
		err    error
	)
	for attempt := 0; attempt < 2; attempt++ {
		// boat.dev ends the old refresh token as it gives a new one, so its
		// answer must be kept also when whoever asked has gone.
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), boatOAuthRequestWindow)
		if useAssertion {
			tokens, err = m.RefreshWithAssertion(refreshCtx, baseURL, assertion)
		} else {
			tokens, err = m.Refresh(refreshCtx, baseURL, clientID, clientSecret, refreshToken)
		}
		cancel()
		if err == nil {
			break
		}
		var oauthErr *BoatOAuthError
		if errors.As(err, &oauthErr) && oauthErr.Revoked {
			m.markRevokedLocked(current)
			m.notifyChange()
			return nil, ErrBoatOAuthRevoked
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}

	updated := cloneStringMap(current)
	if updated == nil {
		updated = make(map[string]string)
	}
	updated[CredAuthMethod] = "oauth"
	updated[CredAccessToken] = tokens.AccessToken
	if tokens.RefreshToken != "" {
		updated[CredRefreshToken] = tokens.RefreshToken
	}
	if tokens.IdentityAssertion != "" {
		updated[CredIdentityAssertion] = tokens.IdentityAssertion
		if !tokens.AssertionExpiresAt.IsZero() {
			updated[CredAssertionExpiresAt] = tokens.AssertionExpiresAt.UTC().Format(time.RFC3339Nano)
		} else {
			updated[CredAssertionExpiresAt] = m.now().Add(defaultAssertionLifetime).UTC().Format(time.RFC3339Nano)
		}
	}
	updated[CredTokenExpiresAt] = tokens.ExpiresAt.UTC().Format(time.RFC3339Nano)
	updated[CredOAuthScope] = tokens.Scope
	delete(updated, CredOAuthRevoked)

	if m.secrets != nil {
		if serr := m.secrets.Set(protocol.SandboxProviderBoat, updated); serr != nil {
			return nil, fmt.Errorf("persist refreshed boat oauth tokens: %w", serr)
		}
	}
	return updated, nil
}

func (m *BoatOAuthManager) markRevokedLocked(current map[string]string) {
	if m.secrets == nil {
		return
	}
	next := cloneStringMap(current)
	if next == nil {
		next = make(map[string]string)
	}
	delete(next, CredAPIKey)
	delete(next, CredAccessToken)
	delete(next, CredRefreshToken)
	delete(next, CredTokenExpiresAt)
	delete(next, CredIdentityAssertion)
	delete(next, CredAssertionExpiresAt)
	next[CredAuthMethod] = "oauth"
	next[CredOAuthRevoked] = "true"
	_ = m.secrets.Set(protocol.SandboxProviderBoat, next)
}

// Disconnect revokes the active Boat token and removes stored OAuth/claim
// tokens from SecretStore. If Boat rejects or times out on revocation, local
// credentials are retained and the error is returned so the caller can retry.
func (m *BoatOAuthManager) Disconnect(ctx context.Context) error {
	m.CancelFlow()
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	if m.secrets == nil {
		return nil
	}
	current, err := m.secrets.Get(protocol.SandboxProviderBoat)
	if err != nil {
		return fmt.Errorf("read boat oauth credentials: %w", err)
	}
	if len(current) == 0 {
		m.setLastError("")
		m.notifyChange()
		return nil
	}

	var revokeErr error
	if rt := strings.TrimSpace(current[CredRefreshToken]); rt != "" {
		revokeCtx, cancel := context.WithTimeout(ctx, boatOAuthRequestWindow)
		revokeErr = m.Revoke(revokeCtx, current[CredBaseURL], rt)
		cancel()
	} else if at := strings.TrimSpace(current[CredAccessToken]); at != "" {
		revokeCtx, cancel := context.WithTimeout(ctx, boatOAuthRequestWindow)
		revokeErr = m.RevokeWithHint(revokeCtx, current[CredBaseURL], at, "access_token")
		cancel()
	}
	if revokeErr != nil {
		m.setLastError(revokeErr.Error())
		m.notifyChange()
		return fmt.Errorf("revoke boat session: %w", revokeErr)
	}

	next := cloneStringMap(current)
	for _, k := range []string{
		CredAPIKey,
		CredAccessToken,
		CredRefreshToken,
		CredTokenExpiresAt,
		CredIdentityAssertion,
		CredAssertionExpiresAt,
		CredOAuthScope,
		CredOAuthLogin,
		CredOAuthEmail,
		CredOAuthRevoked,
		CredAuthMethod,
	} {
		delete(next, k)
	}
	if len(next) > 0 {
		if err := m.secrets.Set(protocol.SandboxProviderBoat, next); err != nil {
			return err
		}
	} else {
		if err := m.secrets.Delete(protocol.SandboxProviderBoat); err != nil {
			return err
		}
	}
	m.setLastError("")
	m.notifyChange()
	return nil
}

// Status returns non-secret Boat OAuth connection and pending flow state.
func (m *BoatOAuthManager) Status() BoatOAuthStatus {
	var creds map[string]string
	if m.secrets != nil {
		creds, _ = m.secrets.Get(protocol.SandboxProviderBoat)
	}

	m.flowMu.Lock()
	flow := m.pending
	lastErr := m.lastError
	lastErrGen := m.lastErrorGen
	m.flowMu.Unlock()

	return m.buildStatus(creds, flow, lastErr, lastErrGen)
}

func (m *BoatOAuthManager) buildStatus(creds map[string]string, flow *pendingBoatOAuthFlow, lastErr string, lastErrGen uint64) BoatOAuthStatus {
	revoked := strings.EqualFold(strings.TrimSpace(creds[CredOAuthRevoked]), "true")
	connected := !revoked && (strings.TrimSpace(creds[CredAccessToken]) != "" ||
		strings.TrimSpace(creds[CredRefreshToken]) != "" ||
		strings.TrimSpace(creds[CredIdentityAssertion]) != "")
	var exp *time.Time
	if t := parseTimeRFC3339(creds[CredTokenExpiresAt]); !t.IsZero() {
		exp = &t
	}

	clientID, _, _ := m.resolveClientConfig(creds, BoatOAuthStartOptions{})
	st := BoatOAuthStatus{
		ClientConfigured: clientID != "",
		Connected:        connected,
		Revoked:          revoked,
		Login:            strings.TrimSpace(creds[CredOAuthLogin]),
		Email:            strings.TrimSpace(creds[CredOAuthEmail]),
		ExpiresAt:        exp,
		LastError:        lastErr,
	}
	if flow != nil && m.now().Before(flow.expiresAt) {
		st.Pending = true
		st.FlowID = flow.gen
		st.Mode = flow.mode
		st.AuthURL = flow.authURL
		st.VerificationURI = flow.verificationURI
		st.UserCode = flow.userCode
		if flow.mode == BoatOAuthModeClaim {
			codeExp := flow.expiresAt
			st.CodeExpiresAt = &codeExp
			if flow.pollInterval > 0 {
				st.IntervalSeconds = max(1, int(flow.pollInterval.Seconds()))
			}
		}
		st.RedirectURI = flow.redirectURI
	} else if lastErr != "" {
		st.FlowID = lastErrGen
	}
	return st
}

// BoatBearerToken extracts the active OAuth Bearer access token for Boat API requests.
func BoatBearerToken(creds map[string]string) string {
	if len(creds) == 0 {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(creds[CredOAuthRevoked]), "true") {
		return ""
	}
	return strings.TrimSpace(creds[CredAccessToken])
}

func usesBoatOAuth(creds map[string]string) bool {
	if len(creds) == 0 {
		return false
	}
	return strings.TrimSpace(creds[CredAuthMethod]) == "oauth" ||
		strings.TrimSpace(creds[CredAccessToken]) != "" ||
		strings.TrimSpace(creds[CredRefreshToken]) != "" ||
		strings.TrimSpace(creds[CredIdentityAssertion]) != "" ||
		strings.EqualFold(strings.TrimSpace(creds[CredOAuthRevoked]), "true")
}

func boatTokenNeedsRefresh(creds map[string]string, now time.Time) bool {
	if strings.TrimSpace(creds[CredRefreshToken]) == "" && strings.TrimSpace(creds[CredIdentityAssertion]) == "" {
		return false
	}
	if strings.TrimSpace(creds[CredAccessToken]) == "" {
		return true
	}
	exp := parseTimeRFC3339(creds[CredTokenExpiresAt])
	if exp.IsZero() {
		return false
	}
	return exp.Sub(now) <= BoatOAuthRefreshMargin
}

func randomBase64URL(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// RenderBoatOAuthResultHTML renders the browser callback status page shown after
// Boat.dev redirects back to the local loopback listener.
func RenderBoatOAuthResultHTML(title, message string, ok bool) string {
	accent := "#16a34a"
	if !ok {
		accent = "#dc2626"
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>%s — Glitched Nova</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", sans-serif; background: #0f1115; color: #f3f4f6; display: flex; align-items: center; justify-content: center; min-height: 100vh; margin: 0; }
  .card { max-width: 420px; padding: 28px 32px; border-radius: 14px; background: #171a21; border: 1px solid rgba(255,255,255,0.08); box-shadow: 0 20px 50px rgba(0,0,0,0.45); }
  .dot { display: inline-block; width: 10px; height: 10px; border-radius: 999px; background: %s; margin-right: 10px; vertical-align: middle; }
  h1 { font-size: 18px; margin: 0 0 10px; font-weight: 600; }
  p { font-size: 14px; line-height: 1.5; color: #9ca3af; margin: 0; }
</style>
</head>
<body>
  <div class="card">
    <h1><span class="dot"></span>%s</h1>
    <p>%s</p>
  </div>
</body>
</html>`, html.EscapeString(title), accent, html.EscapeString(title), html.EscapeString(message))
}
