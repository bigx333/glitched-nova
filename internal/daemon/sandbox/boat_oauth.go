package sandbox

import (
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

	boatOAuthCallbackPath  = BoatOAuthCallbackPath
	boatOAuthFlowTimeout   = 10 * time.Minute
	boatOAuthRequestWindow = 15 * time.Second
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

// ErrBoatOAuthNotConfigured indicates BOAT_OAUTH_CLIENT_ID is not set.
var ErrBoatOAuthNotConfigured = errors.New("boat oauth client ID is not configured (set BOAT_OAUTH_CLIENT_ID or provide clientId)")

// ErrBoatOAuthRevoked indicates Boat rejected the refresh token (invalid_grant).
var ErrBoatOAuthRevoked = errors.New("boat oauth connection was revoked; sign in again in Settings")

// BoatOAuthError captures an OAuth2 token/authorization failure from Boat.dev.
type BoatOAuthError struct {
	Code    string
	Message string
	Revoked bool
	Cause   error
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
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	Scope        string
}

// BoatOAuthStatus is the non-secret snapshot of Boat OAuth connection/flow state.
type BoatOAuthStatus struct {
	ClientConfigured bool       `json:"clientConfigured"`
	Connected        bool       `json:"connected"`
	Revoked          bool       `json:"revoked,omitempty"`
	Pending          bool       `json:"pending,omitempty"`
	AuthURL          string     `json:"authUrl,omitempty"`
	RedirectURI      string     `json:"redirectUri,omitempty"`
	Login            string     `json:"login,omitempty"`
	Email            string     `json:"email,omitempty"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	LastError        string     `json:"lastError,omitempty"`
}

// BoatOAuthStartOptions configures a loopback OAuth2 + PKCE sign-in flow.
type BoatOAuthStartOptions struct {
	ClientID     string
	ClientSecret string
	BaseURL      string
	Org          string
	CallbackAddr string // optional bind address override (defaults to DefaultBoatOAuthCallbackAddr with :0 fallback)
	RedirectURI  string // optional external loopback redirect URI owned by the desktop client; hub skips binding a socket and waits for CompleteFlow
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
	state        string
	codeVerifier string
	redirectURI  string
	authURL      string
	clientID     string
	clientSecret string
	baseURL      string
	org          string
	expiresAt    time.Time
	claimed      bool
	srv          *http.Server
	cancel       context.CancelFunc
}

// BoatOAuthManager coordinates Boat.dev OAuth2 + PKCE loopback sign-in,
// single-flight serialized token refresh, and token revocation.
type BoatOAuthManager struct {
	secrets    *SecretStore
	httpClient *http.Client
	nowFn      func() time.Time
	envLookup  func(string) string
	onChange   func()

	refreshMu sync.Mutex

	flowMu    sync.Mutex
	pending   *pendingBoatOAuthFlow
	lastError string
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

// StartFlow starts a Boat.dev OAuth2 + PKCE sign-in flow and returns the
// authorization URL for the browser to open.
//
// When opts.RedirectURI is provided (e.g. by the desktop client running its own
// local loopback listener, including when talking to a remote novad hub), the
// hub does not bind a socket and waits for CompleteFlow with the callback params.
// Otherwise, the hub binds its own local loopback listener directly.
func (m *BoatOAuthManager) StartFlow(ctx context.Context, opts BoatOAuthStartOptions) (BoatOAuthStatus, error) {
	var stored map[string]string
	if m.secrets != nil {
		stored, _ = m.secrets.Get(protocol.SandboxProviderBoat)
	}
	clientID, clientSecret, baseURL := m.resolveClientConfig(stored, opts)
	if clientID == "" {
		return BoatOAuthStatus{}, ErrBoatOAuthNotConfigured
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
		state:        state,
		codeVerifier: verifier,
		redirectURI:  redirectURI,
		authURL:      authURL,
		clientID:     clientID,
		clientSecret: clientSecret,
		baseURL:      baseURL,
		org:          firstNonEmpty(opts.Org, stored[CredOrg]),
		expiresAt:    m.now().Add(boatOAuthFlowTimeout),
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
	old := m.pending
	m.pending = flow
	m.lastError = ""
	m.flowMu.Unlock()
	if old != nil {
		m.stopFlow(old)
	}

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

	return m.Status(), nil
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
		m.setLastError(msg)
		m.notifyChange()
		return m.Status(), errors.New(msg)
	}

	code := strings.TrimSpace(req.Code)
	if code == "" {
		msg := "Boat did not return an authorization code."
		m.setLastError(msg)
		m.notifyChange()
		return m.Status(), errors.New(msg)
	}

	reqCtx, cancel := context.WithTimeout(ctx, boatOAuthRequestWindow)
	defer cancel()

	tokens, err := m.ExchangeCode(reqCtx, flow.baseURL, flow.clientID, flow.clientSecret, code, flow.codeVerifier, flow.redirectURI)
	if err != nil {
		m.setLastError(err.Error())
		m.notifyChange()
		return m.Status(), err
	}

	login, email, _ := m.FetchProfile(reqCtx, flow.baseURL, tokens.AccessToken)
	if err := m.saveOAuthCredentials(tokens, flow.clientID, flow.clientSecret, flow.baseURL, flow.org, login, email); err != nil {
		m.setLastError(err.Error())
		m.notifyChange()
		return m.Status(), err
	}

	m.setLastError("")
	m.notifyChange()
	return m.Status(), nil
}

// CancelFlow shuts down any active loopback OAuth listener.
func (m *BoatOAuthManager) CancelFlow() {
	m.flowMu.Lock()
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

func (m *BoatOAuthManager) saveOAuthCredentials(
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
	next[CredRefreshToken] = tokens.RefreshToken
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
	if strings.TrimSpace(baseURL) != "" && strings.TrimRight(baseURL, "/") != DefaultBoatBaseURL {
		next[CredBaseURL] = strings.TrimRight(baseURL, "/")
	}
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
	return m.tokenRequest(ctx, baseURL, clientID, clientSecret, form)
}

// Refresh exchanges a refresh token for rotated Boat OAuth tokens.
func (m *BoatOAuthManager) Refresh(ctx context.Context, baseURL, clientID, clientSecret, refreshToken string) (BoatOAuthTokens, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	return m.tokenRequest(ctx, baseURL, clientID, clientSecret, form)
}

func (m *BoatOAuthManager) tokenRequest(ctx context.Context, baseURL, clientID, clientSecret string, form url.Values) (BoatOAuthTokens, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return BoatOAuthTokens{}, ErrBoatOAuthNotConfigured
	}
	form.Set("client_id", clientID)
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
		return BoatOAuthTokens{}, &BoatOAuthError{Message: fmt.Sprintf("could not reach Boat: %v", err), Cause: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return BoatOAuthTokens{}, &BoatOAuthError{Message: fmt.Sprintf("read boat token response: %v", err), Cause: err}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errResp struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		_ = json.Unmarshal(raw, &errResp)
		msg := strings.TrimSpace(errResp.ErrorDescription)
		if msg == "" {
			if errResp.Error != "" {
				msg = fmt.Sprintf("Boat rejected the token request (%s).", errResp.Error)
			} else {
				msg = fmt.Sprintf("Boat rejected the token request (%d).", resp.StatusCode)
			}
		}
		return BoatOAuthTokens{}, &BoatOAuthError{
			Code:    strings.TrimSpace(errResp.Error),
			Message: msg,
			Revoked: strings.TrimSpace(errResp.Error) == "invalid_grant",
		}
	}

	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || strings.TrimSpace(parsed.AccessToken) == "" || strings.TrimSpace(parsed.RefreshToken) == "" {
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
		AccessToken:  parsed.AccessToken,
		RefreshToken: parsed.RefreshToken,
		ExpiresAt:    requestedAt.Add(time.Duration(expiresIn) * time.Second),
		Scope:        scope,
	}, nil
}

// Revoke revokes a Boat OAuth refresh token at /api/boat/oauth2/revoke.
func (m *BoatOAuthManager) Revoke(ctx context.Context, baseURL, refreshToken string) error {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" {
		return nil
	}
	origin := boatOriginFromBaseURL(baseURL)
	form := url.Values{}
	form.Set("token", refreshToken)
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

	// Re-read from SecretStore in case another goroutine already rotated the token.
	current := creds
	if m.secrets != nil {
		if latest, err := m.secrets.Get(protocol.SandboxProviderBoat); err == nil && len(latest) > 0 {
			current = latest
		}
	}
	if !usesBoatOAuth(current) {
		return current, nil
	}
	if strings.EqualFold(strings.TrimSpace(current[CredOAuthRevoked]), "true") {
		return nil, ErrBoatOAuthRevoked
	}
	if !boatTokenNeedsRefresh(current, m.now()) {
		return current, nil
	}

	refreshToken := strings.TrimSpace(current[CredRefreshToken])
	if refreshToken == "" {
		if strings.TrimSpace(current[CredAccessToken]) != "" {
			return current, nil
		}
		return nil, ErrMissingCredentials
	}

	clientID, clientSecret, baseURL := m.resolveClientConfig(current, BoatOAuthStartOptions{})
	if clientID == "" {
		return nil, ErrBoatOAuthNotConfigured
	}

	// Retry once on transient non-revoked failure (matches autopr ADR 0001).
	var (
		tokens BoatOAuthTokens
		err    error
	)
	for attempt := 0; attempt < 2; attempt++ {
		refreshCtx, cancel := context.WithTimeout(ctx, boatOAuthRequestWindow)
		tokens, err = m.Refresh(refreshCtx, baseURL, clientID, clientSecret, refreshToken)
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
	updated[CredRefreshToken] = tokens.RefreshToken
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
	next[CredAuthMethod] = "oauth"
	next[CredOAuthRevoked] = "true"
	_ = m.secrets.Set(protocol.SandboxProviderBoat, next)
}

// Disconnect revokes the Boat OAuth refresh token (best-effort) and removes
// stored OAuth tokens from SecretStore.
func (m *BoatOAuthManager) Disconnect(ctx context.Context) error {
	m.CancelFlow()
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	if m.secrets == nil {
		return nil
	}
	current, err := m.secrets.Get(protocol.SandboxProviderBoat)
	if err != nil || len(current) == 0 {
		m.setLastError("")
		m.notifyChange()
		return nil
	}

	if rt := strings.TrimSpace(current[CredRefreshToken]); rt != "" {
		revokeCtx, cancel := context.WithTimeout(ctx, boatOAuthRequestWindow)
		_ = m.Revoke(revokeCtx, current[CredBaseURL], rt)
		cancel()
	}

	next := cloneStringMap(current)
	for _, k := range []string{
		CredAPIKey,
		CredAccessToken,
		CredRefreshToken,
		CredTokenExpiresAt,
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
	clientID, _, _ := m.resolveClientConfig(creds, BoatOAuthStartOptions{})

	m.flowMu.Lock()
	flow := m.pending
	lastErr := m.lastError
	m.flowMu.Unlock()

	revoked := strings.EqualFold(strings.TrimSpace(creds[CredOAuthRevoked]), "true")
	connected := !revoked && (strings.TrimSpace(creds[CredAccessToken]) != "" || strings.TrimSpace(creds[CredRefreshToken]) != "")
	var exp *time.Time
	if t := parseTimeRFC3339(creds[CredTokenExpiresAt]); !t.IsZero() {
		exp = &t
	}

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
		st.AuthURL = flow.authURL
		st.RedirectURI = flow.redirectURI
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
		strings.EqualFold(strings.TrimSpace(creds[CredOAuthRevoked]), "true")
}

func boatTokenNeedsRefresh(creds map[string]string, now time.Time) bool {
	if strings.TrimSpace(creds[CredRefreshToken]) == "" {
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
