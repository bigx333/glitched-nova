package accountpool

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	oauthRefreshTimeout  = 15 * time.Second
	oauthRefreshWindowMS = int64(5 * 60 * 1000)
)

// providerAdapter holds everything that differs between Anthropic and
// ChatGPT. The hub owns routing, retries, and state; adapters are stateless.
type providerAdapter interface {
	provider() protocol.PoolProvider
	upstreamName() string
	parseRequest(body []byte, h http.Header) ParsedRequest
	// upstreamURL maps a hub route ("/v1/messages") onto the upstream.
	upstreamURL(cfg protocol.PoolConfig, routePath, rawQuery string) string
	requestHeaders(inbound http.Header, account protocol.PoolAccount, secret AccountSecret) (http.Header, error)
	quotaFromHeaders(prev protocol.PoolQuota, h http.Header, family protocol.PoolModelFamily, nowMS int64) protocol.PoolQuota
	isQuotaRejection(h http.Header) bool
	// refreshSecret returns a fresh secret when secret is due (or force),
	// with refreshed=false when it was still good.
	refreshSecret(ctx context.Context, secret AccountSecret, force bool) (next AccountSecret, refreshed bool, err error)
	// fetchUsage reads the provider's usage endpoint for an OAuth account.
	fetchUsage(ctx context.Context, account protocol.PoolAccount, secret AccountSecret) (usageUpdate, error)
	errorBody(status int, message string) []byte
	importAccount(ctx context.Context) (importedAccount, error)
}

// usageUpdate is what a usage poll learned; the hub applies it.
type usageUpdate struct {
	apply            func(prev protocol.PoolQuota, nowMS int64) (protocol.PoolQuota, bool)
	subscriptionType string
	accountUUID      string
}

// importedAccount is a local CLI login ready to store.
type importedAccount struct {
	label            string
	email            string
	accountUUID      string
	codexAccountID   string
	subscriptionType string
	rateLimitTier    string
	secret           AccountSecret
}

// transientRefreshError is an OAuth refresh failure worth retrying later.
type transientRefreshError struct {
	msg          string
	retryAfterMS int64
}

func (e *transientRefreshError) Error() string { return e.msg }

// NewUpstreamClient returns the HTTP/1.1-only client the hub forwards with.
// It honors proxy env vars and has no overall timeout so SSE streams run as
// long as the upstream keeps them open.
func NewUpstreamClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		MaxIdleConns:          64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: time.Second,
	}}
}

func oauthDue(secret AccountSecret, force bool, nowMS int64) bool {
	if !secret.oauth() {
		return false
	}
	return force || (secret.ExpiresAt != nil && *secret.ExpiresAt <= nowMS+oauthRefreshWindowMS)
}

// fetchOAuthRefresh posts a refresh grant and returns the raw JSON reply.
// Network errors, 408, 429, and 5xx are transient.
func fetchOAuthRefresh(ctx context.Context, client *http.Client, target string, body map[string]string, nowMS int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, oauthRefreshTimeout)
	defer cancel()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, &transientRefreshError{msg: "OAuth refresh failed due to a network error or timeout."}
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg := fmt.Sprintf("OAuth refresh failed with HTTP %d.", resp.StatusCode)
		if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return nil, &transientRefreshError{msg: msg, retryAfterMS: RetryAfterMS(resp.Header.Get("Retry-After"), nowMS)}
		}
		return nil, errors.New(msg)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, &transientRefreshError{msg: "OAuth refresh response failed due to a network error or timeout."}
	}
	return out, nil
}

// filterHeaders keeps only allowed names and prefixes.
func filterHeaders(inbound http.Header, allowed map[string]bool, prefixes []string) http.Header {
	out := http.Header{}
	for name, vals := range inbound {
		lower := strings.ToLower(name)
		keep := allowed[lower]
		for _, p := range prefixes {
			keep = keep || strings.HasPrefix(lower, p)
		}
		if keep {
			out[name] = append([]string(nil), vals...)
		}
	}
	return out
}

func joinUpstream(base, path, rawQuery string) string {
	u := strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	return u
}

// getJSON fetches target with header and returns a 2xx body, or nil with
// the status for any other reply.
func getJSON(ctx context.Context, client *http.Client, target string, header http.Header, timeout time.Duration) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header = header
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, resp.StatusCode, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return raw, resp.StatusCode, err
}
