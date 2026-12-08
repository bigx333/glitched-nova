package accountpool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

var (
	codexAllowedHeaders = map[string]bool{
		"accept": true, "content-encoding": true, "content-type": true, "openai-beta": true, "originator": true,
		"session-id": true, "session_id": true, "thread-id": true, "user-agent": true,
		"x-openai-internal-codex-responses-lite": true,
	}
	codexHeaderPrefixes = []string{"x-codex-", "x-stainless-"}
)

const codexUsageTimeout = 15 * time.Second

type codexAdapter struct {
	client            *http.Client
	now               func() int64
	refreshURL        string
	usageURL          string
	importCredentials func(context.Context) (ImportedCodexCredentials, error)
}

func (a *codexAdapter) provider() protocol.PoolProvider { return protocol.PoolProviderCodex }
func (a *codexAdapter) upstreamName() string            { return "ChatGPT" }

func (a *codexAdapter) importAccount(ctx context.Context) (importedAccount, error) {
	c, err := a.importCredentials(ctx)
	if err != nil {
		return importedAccount{}, err
	}
	return importedAccount{
		label: orStr(c.Email, "Codex account"), email: c.Email, codexAccountID: c.AccountID,
		secret: AccountSecret{
			Kind: protocol.PoolAccountKindOAuth, AccessToken: c.AccessToken, RefreshToken: c.RefreshToken,
			ExpiresAt: c.ExpiresAt, IDToken: c.IDToken,
		},
	}, nil
}

func (a *codexAdapter) parseRequest(body []byte, h http.Header) ParsedRequest {
	return ParseCodexRequestBody(body, h)
}

// upstreamURL strips the OpenAI-style "/v1" prefix: the ChatGPT backend
// serves /responses directly under its codex base.
func (a *codexAdapter) upstreamURL(cfg protocol.PoolConfig, routePath, rawQuery string) string {
	return joinUpstream(cfg.CodexUpstreamBaseURL, strings.TrimPrefix(strings.TrimLeft(routePath, "/"), "v1/"), rawQuery)
}

func (a *codexAdapter) requestHeaders(inbound http.Header, account protocol.PoolAccount, secret AccountSecret) (http.Header, error) {
	if !secret.oauth() || account.CodexAccountID == "" {
		return nil, errors.New("Codex accounts require OAuth credentials and a ChatGPT account id.")
	}
	h := filterHeaders(inbound, codexAllowedHeaders, codexHeaderPrefixes)
	h.Set("Authorization", "Bearer "+secret.AccessToken)
	h.Set("Chatgpt-Account-Id", account.CodexAccountID)
	return h, nil
}

func (a *codexAdapter) quotaFromHeaders(prev protocol.PoolQuota, h http.Header, _ protocol.PoolModelFamily, nowMS int64) protocol.PoolQuota {
	return QuotaFromCodexHeaders(prev, h, nowMS)
}

func (a *codexAdapter) isQuotaRejection(h http.Header) bool { return IsCodexQuotaRejection(h) }

func (a *codexAdapter) refreshSecret(ctx context.Context, secret AccountSecret, force bool) (AccountSecret, bool, error) {
	now := a.now()
	if !oauthDue(secret, force, now) {
		return secret, false, nil
	}
	raw, err := fetchOAuthRefresh(ctx, a.client, a.refreshURL, map[string]string{
		"client_id": codexOAuthClientID, "grant_type": "refresh_token", "refresh_token": secret.RefreshToken,
	}, now)
	if err != nil {
		return secret, false, err
	}
	var p struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}
	if json.Unmarshal(raw, &p) != nil || p.AccessToken == "" {
		return secret, false, errors.New("OAuth refresh returned an invalid response.")
	}
	return AccountSecret{
		Kind: protocol.PoolAccountKindOAuth, AccessToken: p.AccessToken,
		RefreshToken: orStr(p.RefreshToken, secret.RefreshToken), IDToken: orStr(p.IDToken, secret.IDToken),
		ExpiresAt: codexAccessTokenExpiresAt(p.AccessToken),
	}, true, nil
}

func (a *codexAdapter) fetchUsage(ctx context.Context, account protocol.PoolAccount, secret AccountSecret) (usageUpdate, error) {
	var out usageUpdate
	if account.CodexAccountID == "" {
		return out, nil
	}
	h := http.Header{
		"Authorization": {"Bearer " + secret.AccessToken}, "Chatgpt-Account-Id": {account.CodexAccountID},
		"Originator": {"nova"}, "Accept": {"application/json"},
	}
	raw, _, err := getJSON(ctx, a.client, a.usageURL, h, codexUsageTimeout)
	if err != nil || raw == nil {
		return out, err
	}
	_, plan, _ := QuotaFromCodexUsage(protocol.PoolQuota{}, raw, 0)
	out.subscriptionType = plan
	out.apply = func(prev protocol.PoolQuota, nowMS int64) (protocol.PoolQuota, bool) {
		q, _, ok := QuotaFromCodexUsage(prev, raw, nowMS)
		return q, ok
	}
	return out, nil
}

func (a *codexAdapter) errorBody(status int, message string) []byte {
	typ, code := "api_error", any(nil)
	if status == http.StatusTooManyRequests {
		typ, code = "rate_limit_error", "rate_limit_exceeded"
	}
	raw, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": typ, "code": code}})
	return raw
}
