package accountpool

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	claudeOAuthAuthorizeURL = "https://claude.ai/oauth/authorize"
	claudeOAuthTokenURL     = "https://platform.claude.com/v1/oauth/token"
	claudeOAuthProfileURL   = "https://api.anthropic.com/api/oauth/profile"
	claudeOAuthUsageURL     = "https://api.anthropic.com/api/oauth/usage"
	claudeOAuthClientID     = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	claudeOAuthScopes       = "org:create_api_key user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload"
	claudeOAuthRedirectURI  = "https://console.anthropic.com/oauth/code/callback"
	claudeOAuthBeta         = "oauth-2025-04-20"

	codexAuthBaseURL      = "https://auth.openai.com"
	codexOAuthClientID    = "app_EMoamEEZ73f0CkXaXp7hrann"
	codexUsageURL         = "https://chatgpt.com/backend-api/wham/usage"
	codexDeviceCallback   = "/deviceauth/callback"
	loginSessionTTLMS     = int64(10 * 60 * 1000)
	loginRequestTimeout   = 30 * time.Second
	errStartAgainNotFound = "Login session was not found. Start again."
	errCodeExpired        = "Code expired, start again."
)

func randomURLToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func doJSON(ctx context.Context, client *http.Client, method, target string, header http.Header, body io.Reader, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, loginRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return 0, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if out != nil {
		_ = json.Unmarshal(raw, out)
	}
	return resp.StatusCode, nil
}

func jsonHeader() http.Header {
	return http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}
}

// ClaudeOAuthAccount is a Claude account authorized through the PKCE flow.
type ClaudeOAuthAccount struct {
	Label            string
	Email            string
	AccountUUID      string
	SubscriptionType string
	RateLimitTier    string
	Secret           AccountSecret
}

type claudeLoginSession struct {
	id, verifier, state string
	createdAt           int64
}

// ClaudeOAuthLogin runs Claude's manual-code PKCE flow. One login is live
// at a time; starting another replaces it.
type ClaudeOAuthLogin struct {
	client                             *http.Client
	now                                func() int64
	authorizeURL, tokenURL, profileURL string

	mu      sync.Mutex
	session *claudeLoginSession
}

// Start returns the authorize URL the user opens.
func (l *ClaudeOAuthLogin) Start() (sessionID, authorizeURL string) {
	verifier := randomURLToken()
	sum := sha256.Sum256([]byte(verifier))
	s := &claudeLoginSession{id: uuid.NewString(), verifier: verifier, state: randomURLToken(), createdAt: l.now()}
	l.mu.Lock()
	l.session = s
	l.mu.Unlock()
	u, _ := url.Parse(l.authorizeURL)
	q := u.Query()
	q.Set("code", "true")
	q.Set("client_id", claudeOAuthClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", claudeOAuthRedirectURI)
	q.Set("scope", claudeOAuthScopes)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("code_challenge_method", "S256")
	q.Set("state", s.state)
	u.RawQuery = q.Encode()
	return s.id, u.String()
}

var errStateMismatch = errors.New("OAuth state mismatch. Start again.")

func parseManualCode(pasted, expectedState string) (code, state string, err error) {
	trimmed := strings.TrimSpace(pasted)
	if trimmed == "" {
		return "", "", errors.New("Paste the authorization code.")
	}
	if u, perr := url.Parse(trimmed); perr == nil && u.Scheme != "" && u.Host != "" {
		if c := u.Query().Get("code"); c != "" {
			s := u.Query().Get("state")
			if s != "" && s != expectedState {
				return "", "", errStateMismatch
			}
			return c, orStr(s, expectedState), nil
		}
	}
	if c, s, ok := strings.Cut(trimmed, "#"); ok {
		c, s = strings.TrimSpace(c), strings.TrimSpace(s)
		if c == "" {
			return "", "", errors.New("Paste the authorization code.")
		}
		if s != "" && s != expectedState {
			return "", "", errStateMismatch
		}
		return c, orStr(s, expectedState), nil
	}
	return trimmed, expectedState, nil
}

// Complete exchanges the pasted code and looks up the account profile.
func (l *ClaudeOAuthLogin) Complete(ctx context.Context, sessionID, pasted string) (ClaudeOAuthAccount, error) {
	l.mu.Lock()
	s := l.session
	if s == nil || s.id != sessionID {
		l.mu.Unlock()
		return ClaudeOAuthAccount{}, errors.New(errStartAgainNotFound)
	}
	l.session = nil
	l.mu.Unlock()
	if l.now()-s.createdAt >= loginSessionTTLMS {
		return ClaudeOAuthAccount{}, errors.New(errCodeExpired)
	}
	code, state, err := parseManualCode(pasted, s.state)
	if err != nil {
		return ClaudeOAuthAccount{}, err
	}
	reqBody, _ := json.Marshal(map[string]string{
		"grant_type": "authorization_code", "code": code, "state": state, "code_verifier": s.verifier,
		"redirect_uri": claudeOAuthRedirectURI, "client_id": claudeOAuthClientID,
	})
	var tokens struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiresIn    float64 `json:"expires_in"`
	}
	status, err := doJSON(ctx, l.client, http.MethodPost, l.tokenURL, jsonHeader(), bytes.NewReader(reqBody), &tokens)
	if err != nil {
		return ClaudeOAuthAccount{}, fmt.Errorf("Claude token exchange failed: %w. Start again.", err)
	}
	if status/100 != 2 {
		return ClaudeOAuthAccount{}, fmt.Errorf("Claude token exchange failed (HTTP %d). Start again.", status)
	}
	if tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.ExpiresIn <= 0 {
		return ClaudeOAuthAccount{}, errors.New("Claude token exchange returned an invalid response. Start again.")
	}
	var profile struct {
		Account *struct {
			UUID             string `json:"uuid"`
			Email            string `json:"email"`
			DisplayName      string `json:"display_name"`
			HasClaudeMax     bool   `json:"has_claude_max"`
			HasClaudePro     bool   `json:"has_claude_pro"`
			SubscriptionType string `json:"subscription_type"`
			RateLimitTier    string `json:"rate_limit_tier"`
		} `json:"account"`
		Organization *struct {
			Name             string `json:"name"`
			OrganizationType string `json:"organization_type"`
			RateLimitTier    string `json:"rate_limit_tier"`
		} `json:"organization"`
	}
	ph := http.Header{"Authorization": {"Bearer " + tokens.AccessToken}, "Anthropic-Beta": {claudeOAuthBeta}}
	status, err = doJSON(ctx, l.client, http.MethodGet, l.profileURL, ph, nil, &profile)
	if err != nil {
		return ClaudeOAuthAccount{}, fmt.Errorf("Claude profile lookup failed: %w. Start again.", err)
	}
	if status/100 != 2 {
		return ClaudeOAuthAccount{}, fmt.Errorf("Claude profile lookup failed (HTTP %d). Start again.", status)
	}
	if profile.Account == nil {
		return ClaudeOAuthAccount{}, errors.New("Claude profile lookup returned an invalid response. Start again.")
	}
	a := profile.Account
	org := profile.Organization
	if org == nil {
		org = &struct {
			Name             string `json:"name"`
			OrganizationType string `json:"organization_type"`
			RateLimitTier    string `json:"rate_limit_tier"`
		}{}
	}
	sub := orStr(a.SubscriptionType, org.OrganizationType)
	switch {
	case a.HasClaudeMax:
		sub = "max"
	case a.HasClaudePro:
		sub = "pro"
	}
	accountUUID := strings.TrimSpace(a.UUID)
	if !uuidRE.MatchString(accountUUID) {
		accountUUID = ""
	}
	return ClaudeOAuthAccount{
		Label:            orStr(strings.TrimSpace(a.DisplayName), orStr(a.Email, orStr(org.Name, "Claude account"))),
		Email:            a.Email,
		AccountUUID:      accountUUID,
		SubscriptionType: sub,
		RateLimitTier:    orStr(a.RateLimitTier, org.RateLimitTier),
		Secret: AccountSecret{
			Kind: "oauth", AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken,
			ExpiresAt: i64(l.now() + int64(tokens.ExpiresIn*1000)),
		},
	}, nil
}

// CodexDeviceAccount is a Codex account authorized through the device flow.
type CodexDeviceAccount struct {
	Label     string
	Email     string
	AccountID string
	Secret    AccountSecret
}

// CodexLoginStart is what the user needs to finish a device login.
type CodexLoginStart struct {
	SessionID       string
	VerificationURI string
	UserCode        string
	ExpiresAt       int64
	IntervalMS      int64
}

// CodexLoginPoll is one poll result. Account is set when Done; Message is
// set when Err.
type CodexLoginPoll struct {
	Pending bool
	Account *CodexDeviceAccount
	Message string
}

type codexDeviceSession struct {
	id, deviceAuthID, userCode string
	intervalMS, expiresAt      int64
	nextPollAt                 int64
	polling                    bool
	canceled                   bool
	cancel                     context.CancelFunc
}

// CodexDeviceLogin runs OpenAI's device-code flow for Codex.
type CodexDeviceLogin struct {
	client      *http.Client
	now         func() int64
	authBaseURL string

	mu       sync.Mutex
	sessions map[string]*codexDeviceSession
}

func (l *CodexDeviceLogin) pruneLocked(now int64) {
	for id, s := range l.sessions {
		if now >= s.expiresAt {
			delete(l.sessions, id)
		}
	}
}

type flexibleInterval float64

func (f *flexibleInterval) UnmarshalJSON(b []byte) error {
	var n float64
	if err := json.Unmarshal(b, &n); err == nil {
		*f = flexibleInterval(n)
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return err
	}
	*f = flexibleInterval(n)
	return nil
}

// Start requests a user code.
func (l *CodexDeviceLogin) Start(ctx context.Context) (CodexLoginStart, error) {
	l.mu.Lock()
	l.pruneLocked(l.now())
	l.mu.Unlock()
	body, _ := json.Marshal(map[string]string{"client_id": codexOAuthClientID})
	var payload struct {
		DeviceAuthID string           `json:"device_auth_id"`
		UserCode     string           `json:"user_code"`
		Interval     flexibleInterval `json:"interval"`
		ExpiresAt    string           `json:"expires_at"`
		ExpiresIn    float64          `json:"expires_in"`
	}
	status, err := doJSON(ctx, l.client, http.MethodPost, l.authBaseURL+"/api/accounts/deviceauth/usercode", jsonHeader(), bytes.NewReader(body), &payload)
	if err != nil {
		return CodexLoginStart{}, fmt.Errorf("Codex device login could not start: %w. Try again.", err)
	}
	if status/100 != 2 {
		return CodexLoginStart{}, fmt.Errorf("Codex device login could not start (HTTP %d). Try again.", status)
	}
	if payload.DeviceAuthID == "" || payload.UserCode == "" || payload.Interval <= 0 {
		return CodexLoginStart{}, errors.New("Codex device login returned an invalid response.")
	}
	now := l.now()
	expires := now + loginSessionTTLMS
	switch {
	case payload.ExpiresAt != "":
		t, perr := time.Parse(time.RFC3339Nano, payload.ExpiresAt)
		if perr != nil {
			return CodexLoginStart{}, errors.New("Codex device login returned an invalid expiry.")
		}
		expires = min(expires, t.UnixMilli())
	case payload.ExpiresIn > 0:
		expires = min(expires, now+int64(payload.ExpiresIn*1000))
	}
	interval := int64(float64(payload.Interval) * 1000)
	s := &codexDeviceSession{
		id: uuid.NewString(), deviceAuthID: payload.DeviceAuthID, userCode: payload.UserCode,
		intervalMS: interval, expiresAt: expires, nextPollAt: now + interval,
	}
	l.mu.Lock()
	l.sessions[s.id] = s
	l.mu.Unlock()
	return CodexLoginStart{
		SessionID: s.id, VerificationURI: l.authBaseURL + "/codex/device", UserCode: s.userCode,
		ExpiresAt: s.expiresAt, IntervalMS: s.intervalMS,
	}, nil
}

// Cancel drops a pending login and reports whether it existed.
func (l *CodexDeviceLogin) Cancel(sessionID string) bool {
	l.mu.Lock()
	s := l.sessions[sessionID]
	if s == nil {
		l.mu.Unlock()
		return false
	}
	s.canceled = true
	cancel := s.cancel
	delete(l.sessions, sessionID)
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

func (l *CodexDeviceLogin) drop(s *codexDeviceSession) {
	l.mu.Lock()
	if l.sessions[s.id] == s {
		delete(l.sessions, s.id)
	}
	l.mu.Unlock()
}

func pollError(msg string) CodexLoginPoll { return CodexLoginPoll{Message: msg} }

var pendingPoll = CodexLoginPoll{Pending: true}

// Poll checks the device authorization once the interval has passed.
func (l *CodexDeviceLogin) Poll(ctx context.Context, sessionID string) CodexLoginPoll {
	return l.pollWithCommit(ctx, sessionID, nil)
}

func (l *CodexDeviceLogin) pollWithCommit(ctx context.Context, sessionID string, commit func(context.Context, CodexDeviceAccount) error) CodexLoginPoll {
	l.mu.Lock()
	s := l.sessions[sessionID]
	if s == nil {
		l.mu.Unlock()
		return pollError(errStartAgainNotFound)
	}
	now := l.now()
	if now >= s.expiresAt {
		delete(l.sessions, sessionID)
		l.mu.Unlock()
		return pollError(errCodeExpired)
	}
	if s.polling || now < s.nextPollAt {
		l.mu.Unlock()
		return pendingPoll
	}
	pollCtx, pollCancel := context.WithCancel(ctx)
	s.polling = true
	s.cancel = pollCancel
	s.nextPollAt = now + s.intervalMS
	l.mu.Unlock()
	defer func() {
		pollCancel()
		l.mu.Lock()
		s.polling = false
		s.cancel = nil
		l.mu.Unlock()
	}()

	body, _ := json.Marshal(map[string]string{"device_auth_id": s.deviceAuthID, "user_code": s.userCode})
	var payload struct {
		Error *struct {
			Code *string `json:"code"`
		} `json:"error"`
		AuthorizationCode string `json:"authorization_code"`
		CodeChallenge     string `json:"code_challenge"`
		CodeVerifier      string `json:"code_verifier"`
	}
	status, err := doJSON(pollCtx, l.client, http.MethodPost, l.authBaseURL+"/api/accounts/deviceauth/token", jsonHeader(), bytes.NewReader(body), &payload)

	l.mu.Lock()
	current := l.sessions[s.id]
	canceled := s.canceled
	l.mu.Unlock()
	if canceled || current != s {
		return pollError(errStartAgainNotFound)
	}
	if l.now() >= s.expiresAt {
		l.drop(s)
		return pollError(errCodeExpired)
	}
	if err != nil {
		return pendingPoll
	}
	var code string
	if payload.Error != nil && payload.Error.Code != nil {
		code = strings.ToLower(*payload.Error.Code)
	}
	switch {
	case strings.Contains(code, "slow_down"):
		l.mu.Lock()
		s.intervalMS += 5000
		s.nextPollAt = l.now() + s.intervalMS
		l.mu.Unlock()
		return pendingPoll
	case strings.Contains(code, "expired"):
		l.drop(s)
		return pollError(errCodeExpired)
	case strings.Contains(code, "denied") || strings.Contains(code, "declined"):
		l.drop(s)
		return pollError("Codex authorization was declined. Start again.")
	}
	if status/100 != 2 {
		if status == http.StatusForbidden || status == http.StatusNotFound || status >= 500 {
			return pendingPoll
		}
		return pollError(fmt.Sprintf("Codex authorization failed (HTTP %d). Start again.", status))
	}
	if payload.AuthorizationCode == "" || payload.CodeChallenge == "" || payload.CodeVerifier == "" {
		return pollError("Codex authorization returned an invalid response. Start again.")
	}
	res := l.exchange(pollCtx, payload.AuthorizationCode, payload.CodeVerifier)
	l.mu.Lock()
	canceled = s.canceled || l.sessions[s.id] != s
	if l.sessions[s.id] == s {
		delete(l.sessions, s.id)
	}
	l.mu.Unlock()
	if canceled {
		return pollError(errStartAgainNotFound)
	}
	if res.Account == nil || commit == nil {
		return res
	}
	if err := commit(context.WithoutCancel(ctx), *res.Account); err != nil {
		return pollError("Codex account could not be saved. Start again.")
	}
	return res
}

func (l *CodexDeviceLogin) exchange(ctx context.Context, code, verifier string) CodexLoginPoll {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {l.authBaseURL + codexDeviceCallback},
		"client_id":     {codexOAuthClientID},
		"code_verifier": {verifier},
	}
	h := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}}
	var tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}
	status, err := doJSON(ctx, l.client, http.MethodPost, l.authBaseURL+"/oauth/token", h, strings.NewReader(form.Encode()), &tokens)
	if err != nil {
		return pollError("Codex token exchange failed. Start again.")
	}
	if status/100 != 2 {
		return pollError(fmt.Sprintf("Codex token exchange failed (HTTP %d). Start again.", status))
	}
	if tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.IDToken == "" {
		return pollError("Codex token exchange returned an invalid response. Start again.")
	}
	claims := unverifiedJWTClaims(tokens.IDToken)
	if claims == nil {
		return pollError("Codex token exchange returned an invalid ID token. Start again.")
	}
	accountID := nestedClaim(claims, chatGPTAuthClaim, "chatgpt_account_id")
	if accountID == "" {
		accountID, _ = claims["chatgpt_account_id"].(string)
	}
	if accountID == "" {
		return pollError("Codex ID token does not include a ChatGPT account id. Start again.")
	}
	email, _ := claims["email"].(string)
	if email == "" {
		email = nestedClaim(claims, chatGPTProfileClaim, "email")
	}
	return CodexLoginPoll{Account: &CodexDeviceAccount{
		Label: orStr(email, "Codex account"), Email: email, AccountID: accountID,
		Secret: AccountSecret{
			Kind: "oauth", AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken,
			IDToken: tokens.IDToken, ExpiresAt: codexAccessTokenExpiresAt(tokens.AccessToken),
		},
	}}
}
