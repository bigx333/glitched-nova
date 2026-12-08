package accountpool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"glitched-nova/internal/protocol"
)

var (
	claudeAllowedHeaders = map[string]bool{"accept": true, "content-type": true, "user-agent": true, "x-app": true}
	claudeHeaderPrefixes = []string{"anthropic-", "x-stainless-"}
)

const claudeUsageTimeout = 10 * time.Second

type claudeAdapter struct {
	client               *http.Client
	now                  func() int64
	refreshURL           string
	usageURL, profileURL string
	importCredentials    func(context.Context) (ImportedClaudeCredentials, error)
}

func (a *claudeAdapter) provider() protocol.PoolProvider { return protocol.PoolProviderClaude }
func (a *claudeAdapter) upstreamName() string            { return "Anthropic" }

func (a *claudeAdapter) importAccount(ctx context.Context) (importedAccount, error) {
	c, err := a.importCredentials(ctx)
	if err != nil {
		return importedAccount{}, err
	}
	return importedAccount{
		label: orStr(c.Email, "Claude Code account"), email: c.Email, accountUUID: c.AccountUUID,
		subscriptionType: c.SubscriptionType, rateLimitTier: c.RateLimitTier,
		secret: AccountSecret{Kind: protocol.PoolAccountKindOAuth, AccessToken: c.AccessToken, RefreshToken: c.RefreshToken, ExpiresAt: c.ExpiresAt},
	}, nil
}

func (a *claudeAdapter) parseRequest(body []byte, _ http.Header) ParsedRequest {
	return ParseClaudeRequestBody(body)
}

func (a *claudeAdapter) upstreamURL(cfg protocol.PoolConfig, routePath, rawQuery string) string {
	return joinUpstream(cfg.AnthropicUpstreamBaseURL, routePath, rawQuery)
}

func (a *claudeAdapter) requestHeaders(inbound http.Header, _ protocol.PoolAccount, secret AccountSecret) (http.Header, error) {
	h := filterHeaders(inbound, claudeAllowedHeaders, claudeHeaderPrefixes)
	if secret.oauth() {
		h.Set("Authorization", "Bearer "+secret.AccessToken)
	} else {
		h.Set("X-Api-Key", secret.APIKey)
	}
	return h, nil
}

func (a *claudeAdapter) quotaFromHeaders(prev protocol.PoolQuota, h http.Header, family protocol.PoolModelFamily, nowMS int64) protocol.PoolQuota {
	return QuotaFromClaudeHeaders(prev, h, family, nowMS)
}

func (a *claudeAdapter) isQuotaRejection(h http.Header) bool { return IsClaudeQuotaRejection(h) }

func (a *claudeAdapter) refreshSecret(ctx context.Context, secret AccountSecret, force bool) (AccountSecret, bool, error) {
	now := a.now()
	if !oauthDue(secret, force, now) {
		return secret, false, nil
	}
	raw, err := fetchOAuthRefresh(ctx, a.client, a.refreshURL, map[string]string{
		"grant_type": "refresh_token", "refresh_token": secret.RefreshToken, "client_id": claudeOAuthClientID,
	}, now)
	if err != nil {
		return secret, false, err
	}
	var p struct {
		AccessToken  string   `json:"access_token"`
		RefreshToken string   `json:"refresh_token"`
		ExpiresIn    *float64 `json:"expires_in"`
		ExpiresAt    *float64 `json:"expires_at"`
	}
	if json.Unmarshal(raw, &p) != nil || p.AccessToken == "" {
		return secret, false, errors.New("OAuth refresh returned an invalid response.")
	}
	now = a.now()
	expires := float64(now + 60*60*1000)
	switch {
	case p.ExpiresAt != nil && *p.ExpiresAt > 0:
		expires = *p.ExpiresAt
	case p.ExpiresIn != nil && *p.ExpiresIn > 0:
		expires = float64(now) + *p.ExpiresIn*1000
	}
	return AccountSecret{
		Kind: protocol.PoolAccountKindOAuth, AccessToken: p.AccessToken,
		RefreshToken: orStr(p.RefreshToken, secret.RefreshToken), ExpiresAt: i64(EpochMS(expires)), IDToken: secret.IDToken,
	}, true, nil
}

func (a *claudeAdapter) fetchUsage(ctx context.Context, account protocol.PoolAccount, secret AccountSecret) (usageUpdate, error) {
	h := http.Header{"Authorization": {"Bearer " + secret.AccessToken}, "Anthropic-Beta": {claudeOAuthBeta}, "Accept": {"application/json"}}
	var out usageUpdate
	usageRaw, _, err := getJSON(ctx, a.client, a.usageURL, h.Clone(), claudeUsageTimeout)
	if err != nil {
		return out, err
	}
	if usageRaw != nil {
		out.apply = func(prev protocol.PoolQuota, nowMS int64) (protocol.PoolQuota, bool) {
			return QuotaFromClaudeUsage(prev, usageRaw, nowMS)
		}
	}
	if account.AccountUUID != "" {
		return out, nil
	}
	profileRaw, _, profileErr := getJSON(ctx, a.client, a.profileURL, h.Clone(), claudeUsageTimeout)
	if profileErr != nil || profileRaw == nil {
		return out, nil
	}
	var profile struct {
		Account *struct {
			UUID string `json:"uuid"`
		} `json:"account"`
	}
	if json.Unmarshal(profileRaw, &profile) == nil && profile.Account != nil && uuidRE.MatchString(profile.Account.UUID) {
		out.accountUUID = profile.Account.UUID
	}
	return out, nil
}

func (a *claudeAdapter) errorBody(status int, message string) []byte {
	typ := "api_error"
	switch status {
	case http.StatusUnauthorized:
		typ = "authentication_error"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	}
	raw, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": message}})
	return raw
}
