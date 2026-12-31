package accountpool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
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

// codexLimitErrorType is the error for which Codex ends the turn and says when
// the limit resets. For any other 429 it silently waits out Retry-After.
const codexLimitErrorType = "usage_limit_reached"

type codexAdapter struct {
	client     *http.Client
	now        func() int64
	refreshURL string
	usageURL   string
}

func (a *codexAdapter) provider() protocol.PoolProvider { return protocol.PoolProviderCodex }
func (a *codexAdapter) upstreamName() string            { return "ChatGPT" }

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

func (a *codexAdapter) quotaFromHeaders(prev protocol.PoolQuota, h http.Header, _ protocol.PoolModelFamily, refusal quotaRefusal, nowMS int64) protocol.PoolQuota {
	return QuotaFromCodexHeaders(prev, h, refusal, nowMS)
}

func (a *codexAdapter) quotaRefusal(h http.Header, body func() []byte, nowMS int64) quotaRefusal {
	return codexQuotaRefusal(h, body(), nowMS)
}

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
		return secret, false, &transientRefreshError{msg: "OAuth refresh returned an invalid response."}
	}
	return AccountSecret{
		Kind: protocol.PoolAccountKindOAuth, AccessToken: p.AccessToken,
		RefreshToken: orStr(p.RefreshToken, secret.RefreshToken), IDToken: orStr(p.IDToken, secret.IDToken),
		ExpiresAt: codexAccessTokenExpiresAt(p.AccessToken),
	}, true, nil
}

func (a *codexAdapter) fetchUsage(ctx context.Context, account protocol.PoolAccount, secret AccountSecret, _ bool) (usageUpdate, error) {
	var out usageUpdate
	if account.CodexAccountID == "" {
		return out, nil
	}
	h := http.Header{
		"Authorization": {"Bearer " + secret.AccessToken}, "Chatgpt-Account-Id": {account.CodexAccountID},
		"Originator": {"nova"}, "Accept": {"application/json"},
	}
	raw, status, err := getJSON(ctx, a.client, a.usageURL, h, codexUsageTimeout)
	out.status = status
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

func (a *codexAdapter) errorBody(f failure, header http.Header) []byte {
	if f.resetAt > 0 {
		if w := f.window; w != nil {
			// Codex reports these to its client as the current usage.
			prefix := "x-codex-" + string(w.Slot)
			header.Set(prefix+"-used-percent", "100")
			header.Set(prefix+"-reset-at", strconv.FormatInt(f.resetAt/1000, 10))
			if w.WindowMinutes != nil {
				header.Set(prefix+"-window-minutes", strconv.Itoa(*w.WindowMinutes))
			}
			header.Set("x-codex-rate-limit-reached-type", "rate_limit_reached")
		}
		raw, _ := json.Marshal(map[string]any{"error": map[string]any{"message": f.message, "type": codexLimitErrorType, "resets_at": f.resetAt / 1000}})
		return raw
	}
	typ, code := "api_error", any(nil)
	if f.status == http.StatusTooManyRequests {
		typ, code = "rate_limit_error", "rate_limit_exceeded"
	}
	raw, _ := json.Marshal(map[string]any{"error": map[string]any{"message": f.message, "type": typ, "code": code}})
	return raw
}
