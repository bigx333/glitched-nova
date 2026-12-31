package accountpool

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	testHost    = "host-1"
	testSession = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	startMS     = int64(1_800_000_000_000)
)

type upstreamFunc func(w http.ResponseWriter, r *http.Request, key string)

type fixture struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	svc      *Service
	hub      *httptest.Server
	upstream *httptest.Server
	token    string
	now      atomic.Int64

	mu       sync.Mutex
	attempts []string
	handler  upstreamFunc
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newFixture(t *testing.T, handler upstreamFunc, tweak func(*ServiceOptions)) *fixture {
	t.Helper()
	f := &fixture{t: t, ctx: context.Background(), st: openStore(t), handler: handler}
	f.now.Store(startMS)
	f.upstream = httptest.NewServer(http.HandlerFunc(f.serveUpstream))
	t.Cleanup(f.upstream.Close)
	opts := ServiceOptions{
		Store: f.st, DataDir: t.TempDir(), Now: f.now.Load, Client: f.upstream.Client(),
		ClaudeTokenURL: f.upstream.URL + "/oauth/token", ClaudeUsageURL: f.upstream.URL + "/usage",
		ClaudeProfileURL: f.upstream.URL + "/profile", CodexUsageURL: f.upstream.URL + "/usage",
		CodexAuthBaseURL: f.upstream.URL + "/auth", DisableUsagePolling: true, DrainTimeout: 2 * time.Second,
		Getenv: func(string) string { return "" },
	}
	if tweak != nil {
		tweak(&opts)
	}
	svc, err := NewService(opts)
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	if err := svc.Start(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.hub = httptest.NewServer(svc.Handler())
	t.Cleanup(func() {
		svc.Stop(context.Background())
		f.hub.Close()
	})
	if f.token, err = svc.secrets.ForHost(testHost); err != nil {
		t.Fatal(err)
	}
	base := f.upstream.URL
	codexBase := f.upstream.URL + "/codex"
	if _, err := svc.UpdateConfig(f.ctx, protocol.PoolConfigUpdate{AnthropicUpstreamBaseURL: &base, CodexUpstreamBaseURL: &codexBase}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) serveUpstream(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/usage" {
		_, _ = io.WriteString(w, "{}")
		return
	}
	key := r.Header.Get("X-Api-Key")
	if key == "" {
		key = readBearer(r.Header.Get("Authorization"))
	}
	f.mu.Lock()
	if !strings.HasPrefix(r.URL.Path, "/oauth") {
		f.attempts = append(f.attempts, key)
	}
	h := f.handler
	f.mu.Unlock()
	h(w, r, key)
}

func (f *fixture) gotAttempts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.attempts)
}

func (f *fixture) addAccounts(provider protocol.PoolProvider, keys ...string) []protocol.PoolAccountSummary {
	f.t.Helper()
	var out []protocol.PoolAccountSummary
	for _, key := range keys {
		if provider == protocol.PoolProviderCodex {
			out = append(out, f.addOAuth(provider, key))
			continue
		}
		a, err := f.svc.AddAccount(f.ctx, protocol.PoolAccountAddParams{Provider: provider, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: key, Label: key})
		if err != nil {
			f.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// addOAuth pools a signed-in account whose access token is accessToken.
func (f *fixture) addOAuth(provider protocol.PoolProvider, accessToken string) protocol.PoolAccountSummary {
	f.t.Helper()
	a := protocol.PoolAccount{Provider: provider, Kind: protocol.PoolAccountKindOAuth, Label: accessToken}
	if provider == protocol.PoolProviderCodex {
		a.CodexAccountID = "codex-" + accessToken
	}
	out, err := f.svc.insertAccount(f.ctx, a, AccountSecret{
		Kind: protocol.PoolAccountKindOAuth, AccessToken: accessToken, RefreshToken: "refresh-1", ExpiresAt: i64(f.now.Load() + 24*60*60*1000),
	}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func claudeBody(id string) string {
	user, _ := json.Marshal(map[string]string{
		"account_uuid": "invalid-account-uuid", "device_id": "device", "parent_session_id": "parent", "session_id": id,
	})
	body, _ := json.Marshal(map[string]any{"model": "claude-fable-5", "metadata": map[string]string{"user_id": string(user)}})
	return string(body)
}

func routeFor(provider protocol.PoolProvider) string {
	if provider == protocol.PoolProviderClaude {
		return "/v1/messages"
	}
	return "/v1/responses"
}

func (f *fixture) post(provider protocol.PoolProvider, body string, header map[string]string) *http.Response {
	f.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.hub.URL+RoutePrefix+routeFor(provider), strings.NewReader(body))
	req.Header.Set(HubTokenHeader, f.token)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := f.hub.Client().Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

func (f *fixture) sendOK(provider protocol.PoolProvider, body string, header map[string]string) string {
	f.t.Helper()
	resp := f.post(provider, body, header)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		f.t.Fatalf("status = %d body = %s, %v", resp.StatusCode, raw, err)
	}
	var out struct {
		Account string `json:"account"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.Account
}

func writeJSON(w http.ResponseWriter, status int, header http.Header, body any) {
	for k, v := range header {
		w.Header()[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

var providers = []protocol.PoolProvider{protocol.PoolProviderClaude, protocol.PoolProviderCodex}

func TestWeeklyResetRoutingFailsOverAndReturnsOnReset(t *testing.T) {
	for _, provider := range providers {
		t.Run(string(provider), func(t *testing.T) {
			var rejectPreferred, failPreferred, holdPreferred atomic.Bool
			var f *fixture
			f = newFixture(t, func(w http.ResponseWriter, r *http.Request, key string) {
				now := f.now.Load()
				weeklySeconds := int64(2 * 86400)
				if key == "sk-first" {
					weeklySeconds = 4 * 86400
				}
				h := http.Header{}
				if provider == protocol.PoolProviderClaude {
					h.Set("anthropic-ratelimit-unified-7d-utilization", "0.2")
					h.Set("anthropic-ratelimit-unified-7d-reset", strconv.FormatInt(now/1000+weeklySeconds, 10))
				} else {
					h.Set("x-codex-primary-used-percent", "20")
					h.Set("x-codex-primary-window-minutes", "10080")
					h.Set("x-codex-primary-reset-after-seconds", strconv.FormatInt(weeklySeconds, 10))
				}
				switch {
				case key == "sk-second" && rejectPreferred.Load():
					if provider == protocol.PoolProviderClaude {
						h.Set("anthropic-ratelimit-unified-5h-status", "rejected")
						h.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(now/1000+60, 10))
					} else {
						h.Set("x-codex-secondary-over-limit", "true")
						h.Set("x-codex-secondary-window-minutes", "300")
						h.Set("x-codex-secondary-reset-after-seconds", "60")
					}
					writeJSON(w, 429, h, map[string]any{})
				case key == "sk-second" && failPreferred.Load():
					writeJSON(w, 503, h, map[string]any{})
				case key == "sk-second" && holdPreferred.Load():
					h.Set("Retry-After", "60")
					writeJSON(w, 429, h, map[string]any{})
				default:
					writeJSON(w, 200, h, map[string]string{"account": key})
				}
			}, nil)
			accounts := f.addAccounts(provider, "sk-first", "sk-second")
			mode := protocol.PoolRoutingWeeklyReset
			if _, err := f.svc.UpdateConfig(f.ctx, protocol.PoolConfigUpdate{RoutingMode: &mode}); err != nil {
				t.Fatal(err)
			}
			send := func(id string) string {
				body := "{}"
				if provider == protocol.PoolProviderClaude {
					body = claudeBody(id)
				}
				return f.sendOK(provider, body, map[string]string{"thread-id": id})
			}
			expect := func(id, want string) {
				t.Helper()
				if got := send(id); got != want {
					t.Fatalf("send(%s) = %s, want %s", id, got, want)
				}
			}
			advance := func() { f.now.Add(60_000) }

			expect("original", "sk-first")
			if _, err := f.svc.DisableAccount(f.ctx, accounts[0].ID); err != nil {
				t.Fatal(err)
			}
			expect("seed-second", "sk-second")
			if _, err := f.svc.EnableAccount(f.ctx, accounts[0].ID); err != nil {
				t.Fatal(err)
			}
			expect("original", "sk-second")
			rejectPreferred.Store(true)
			expect("original", "sk-first")
			expect("original", "sk-first")
			advance()
			rejectPreferred.Store(false)
			expect("original", "sk-second")
			failPreferred.Store(true)
			expect("original", "sk-first")
			failPreferred.Store(false)
			expect("original", "sk-second")
			holdPreferred.Store(true)
			expect("original", "sk-first")
			expect("original", "sk-first")
			advance()
			holdPreferred.Store(false)
			expect("original", "sk-second")
			want := []string{
				"sk-first", "sk-second", "sk-second", "sk-second", "sk-first", "sk-first", "sk-second",
				"sk-second", "sk-first", "sk-second", "sk-second", "sk-first", "sk-first", "sk-second",
			}
			if got := f.gotAttempts(); !slices.Equal(got, want) {
				t.Fatalf("attempts\n got %v\nwant %v", got, want)
			}
		})
	}
}

func TestSequentialRoutingKeepsSessionAndCursorAfterFailover(t *testing.T) {
	for _, provider := range providers {
		t.Run(string(provider), func(t *testing.T) {
			var outage atomic.Bool
			f := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
				status := 200
				if outage.Load() && key != "sk-third" {
					status = 503
				}
				writeJSON(w, status, nil, map[string]string{"account": key})
			}, nil)
			f.addAccounts(provider, "sk-first", "sk-second", "sk-third")
			send := func(id string) {
				body := "{}"
				if provider == protocol.PoolProviderClaude {
					body = claudeBody(id)
				}
				f.sendOK(provider, body, map[string]string{"session-id": id})
			}
			send("warm")
			outage.Store(true)
			send("warm")
			send("warm")
			send("fresh")
			outage.Store(false)
			send("warm")
			send("fresh-after-recovery")
			want := []string{"sk-first", "sk-first", "sk-second", "sk-third", "sk-third", "sk-third", "sk-third", "sk-third"}
			if got := f.gotAttempts(); !slices.Equal(got, want) {
				t.Fatalf("attempts\n got %v\nwant %v", got, want)
			}
		})
	}
}

func TestSequentialRoutingQuotaExhaustionAndReset(t *testing.T) {
	for _, provider := range providers {
		t.Run(string(provider), func(t *testing.T) {
			var mu sync.Mutex
			exhausted := map[string]bool{}
			var f *fixture
			f = newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
				mu.Lock()
				ex := exhausted[key]
				mu.Unlock()
				if !ex {
					writeJSON(w, 200, nil, map[string]string{"account": key})
					return
				}
				reset := int64(120)
				if key == "sk-first" {
					reset = 60
				}
				h := http.Header{}
				if provider == protocol.PoolProviderClaude {
					h.Set("anthropic-ratelimit-unified-5h-status", "rejected")
					h.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(f.now.Load()/1000+reset, 10))
				} else {
					h.Set("x-codex-primary-used-percent", "100")
					h.Set("x-codex-primary-window-minutes", "300")
					h.Set("x-codex-primary-reset-after-seconds", strconv.FormatInt(reset, 10))
				}
				writeJSON(w, 429, h, map[string]any{"error": map[string]string{"message": "Account usage exhausted."}})
			}, nil)
			f.addAccounts(provider, "sk-first", "sk-second")
			set := func(key string, v bool) {
				mu.Lock()
				exhausted[key] = v
				mu.Unlock()
			}
			body := `{"model":"gpt-5","input":[]}`
			if provider == protocol.PoolProviderClaude {
				body = claudeBody(testSession)
			}
			hdr := map[string]string{"session-id": testSession, "thread-id": "quota-thread"}
			expect := func(want string) {
				t.Helper()
				if got := f.sendOK(provider, body, hdr); got != want {
					t.Fatalf("account = %s, want %s", got, want)
				}
			}
			expectUnavailable := func() {
				t.Helper()
				resp := f.post(provider, body, hdr)
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "60" {
					t.Fatalf("status = %d retry-after = %q", resp.StatusCode, resp.Header.Get("Retry-After"))
				}
			}

			expect("sk-first")
			set("sk-first", true)
			expect("sk-second")
			expect("sk-second")
			f.now.Add(60_000)
			set("sk-first", false)
			expect("sk-second")
			if got, want := f.gotAttempts(), []string{"sk-first", "sk-first", "sk-second", "sk-second", "sk-second"}; !slices.Equal(got, want) {
				t.Fatalf("attempts %v, want %v", got, want)
			}
			set("sk-first", true)
			set("sk-second", true)
			expectUnavailable()
			if got := f.gotAttempts()[5:]; !slices.Equal(got, []string{"sk-second", "sk-first"}) {
				t.Fatalf("exhaustion attempts %v", got)
			}
			expectUnavailable()
			if n := len(f.gotAttempts()); n != 7 {
				t.Fatalf("attempts = %d, want 7 (no upstream call while exhausted)", n)
			}
			f.now.Add(60_000)
			set("sk-first", false)
			expect("sk-first")
			expect("sk-first")
			if got := f.gotAttempts()[7:]; !slices.Equal(got, []string{"sk-first", "sk-first"}) {
				t.Fatalf("recovery attempts %v", got)
			}
			st, err := f.svc.Status(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			var statuses []protocol.PoolAccountStatus
			for _, a := range st.Accounts {
				statuses = append(statuses, a.Status)
			}
			if !slices.Equal(statuses, []protocol.PoolAccountStatus{protocol.PoolStatusReady, protocol.PoolStatusExhausted}) {
				t.Fatalf("statuses = %v", statuses)
			}
		})
	}
}

func TestHubAuthHelloAndAvailability(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)

	req, _ := http.NewRequest(http.MethodPost, f.hub.URL+RoutePrefix+"/v1/messages", strings.NewReader(claudeBody("s")))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 || !strings.Contains(string(raw), `"authentication_error"`) {
		t.Fatalf("no token: %d %s", resp.StatusCode, raw)
	}

	head, _ := http.NewRequest(http.MethodHead, f.hub.URL+RoutePrefix+"/api/hello", nil)
	if resp, err = http.DefaultClient.Do(head); err != nil || resp.StatusCode != 200 {
		t.Fatalf("hello: %v %v", resp, err)
	}

	availability := func() protocol.PoolAvailability {
		req, _ := http.NewRequest(http.MethodGet, f.hub.URL+RoutePrefix+"/availability", nil)
		req.Header.Set("Authorization", "Bearer "+f.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("availability: %v %v", resp, err)
		}
		defer resp.Body.Close()
		var out protocol.PoolAvailability
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	if got := availability(); got.Claude || got.Codex {
		t.Fatalf("empty pool availability = %+v", got)
	}
	f.addAccounts(protocol.PoolProviderClaude, "sk-first")
	if got := availability(); !got.Claude || got.Codex {
		t.Fatalf("claude-only availability = %+v", got)
	}

	resp = f.post(protocol.PoolProviderCodex, "{}", nil)
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 503 || !strings.Contains(string(raw), `"Account Pooler has no enabled account"`) {
		t.Fatalf("codex empty: %d %s", resp.StatusCode, raw)
	}
}

func TestHubRewritesClaudeAccountUUIDAndForwardsAllowedHeaders(t *testing.T) {
	var gotBody atomic.Value
	var gotHeader atomic.Value
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request, key string) {
		raw, _ := io.ReadAll(r.Body)
		gotBody.Store(string(raw))
		gotHeader.Store(r.Header.Clone())
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	a := f.addAccounts(protocol.PoolProviderClaude, "sk-first")[0]
	uuid := "11111111-2222-4333-8444-555555555555"
	if _, err := f.st.SetPoolAccountUUID(f.ctx, a.ID, uuid); err != nil {
		t.Fatal(err)
	}
	user := `{"account_uuid":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","session_id":"s1"}`
	body, _ := json.Marshal(map[string]any{"model": "claude-opus-5", "metadata": map[string]string{"user_id": user}})
	f.sendOK(protocol.PoolProviderClaude, string(body), map[string]string{"anthropic-beta": "x", "X-Secret": "nope"})
	var sent struct {
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal([]byte(gotBody.Load().(string)), &sent)
	if !strings.Contains(sent.Metadata.UserID, uuid) {
		t.Fatalf("user_id not rewritten: %s", sent.Metadata.UserID)
	}
	h := gotHeader.Load().(http.Header)
	if h.Get("Anthropic-Beta") != "x" || h.Get("X-Secret") != "" || h.Get(HubTokenHeader) != "" || h.Get("X-Api-Key") != "sk-first" {
		t.Fatalf("upstream headers = %v", h)
	}
}

func TestHubStreamsSSEChunksAsTheyArrive(t *testing.T) {
	release := make(chan struct{})
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: started\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "data: done\n\n")
	}, nil)
	f.addAccounts(protocol.PoolProviderClaude, "sk-first")
	resp := f.post(protocol.PoolProviderClaude, claudeBody("s"), nil)
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || line != "data: started\n" {
		t.Fatalf("first chunk = %q, %v", line, err)
	}
	if st, _ := f.svc.Status(f.ctx); st.InFlight != 1 {
		t.Fatalf("in flight during stream = %d", st.InFlight)
	}
	close(release)
	rest, _ := io.ReadAll(reader)
	if !strings.Contains(string(rest), "data: done") {
		t.Fatalf("rest = %q", rest)
	}
}

func TestHubPacesShortHoldOnSameAccount(t *testing.T) {
	var calls atomic.Int32
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		if calls.Add(1) == 1 {
			writeJSON(w, 429, http.Header{"Retry-After": {"0.05"}}, map[string]any{})
			return
		}
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second")
	if got := f.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil); got != "sk-first" {
		t.Fatalf("paced request served by %s", got)
	}
	if got := f.gotAttempts(); !slices.Equal(got, []string{"sk-first", "sk-first"}) {
		t.Fatalf("attempts = %v", got)
	}
}

func TestHubRefreshesRejectedOAuthTokenOnce(t *testing.T) {
	var refreshes atomic.Int32
	var f *fixture
	f = newFixture(t, func(w http.ResponseWriter, r *http.Request, key string) {
		if r.URL.Path == "/oauth/token" {
			refreshes.Add(1)
			writeJSON(w, 200, nil, map[string]any{"access_token": "fresh-token", "refresh_token": "refresh-2", "expires_in": 3600})
			return
		}
		if key != "fresh-token" {
			writeJSON(w, 401, nil, map[string]any{"error": "expired"})
			return
		}
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	a := f.addOAuth(protocol.PoolProviderClaude, "stale-token")
	if got := f.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil); got != "fresh-token" {
		t.Fatalf("served by %s", got)
	}
	if refreshes.Load() != 1 {
		t.Fatalf("refreshes = %d", refreshes.Load())
	}
	secret, err := f.svc.secrets.ReadAccount(a.ID)
	if err != nil || secret.AccessToken != "fresh-token" || secret.RefreshToken != "refresh-2" {
		t.Fatalf("stored secret = %+v, %v", secret, err)
	}
	if q := f.svc.hub.quota(f.ctx, a.ID); q.Error != "" {
		t.Fatalf("quota error = %q", q.Error)
	}
}

func TestHubMarksAPIKeyAccountOnAuthFailure(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		if key == "sk-first" {
			writeJSON(w, 401, nil, map[string]any{"error": "bad key"})
			return
		}
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	accounts := f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second")
	if got := f.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil); got != "sk-second" {
		t.Fatalf("served by %s", got)
	}
	st, _ := f.svc.Status(f.ctx)
	if st.Accounts[0].Status != protocol.PoolStatusError || st.Accounts[0].ID != accounts[0].ID {
		t.Fatalf("first account = %+v", st.Accounts[0])
	}
	if _, err := f.svc.EnableAccount(f.ctx, accounts[0].ID); err != nil {
		t.Fatal(err)
	}
	if st, _ = f.svc.Status(f.ctx); st.Accounts[0].Status != protocol.PoolStatusReady {
		t.Fatalf("enable must clear the error: %+v", st.Accounts[0])
	}
}

func TestCanceledParentCheckKeepsLastAnswerAndRetries(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checks := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		checks++
		if checks == 2 {
			cancel()
			return nil, r.Context().Err()
		}
		body := fmt.Sprintf(`{"claude":true,"codex":%t}`, checks > 2)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	parent := NewParentAvailability(ParentPool{BaseURL: "http://parent.invalid"}, client, func() int64 { return startMS })
	first := parent.Get(t.Context())
	if !first.Claude || first.Codex {
		t.Fatalf("initial availability = %+v", first)
	}
	parent.Expire()
	if got := parent.Get(ctx); got != first || parent.Last() != first {
		t.Errorf("canceled check returned %+v and cached %+v, want %+v", got, parent.Last(), first)
	}
	if next := parent.Get(t.Context()); !next.Claude || !next.Codex || checks != 3 {
		t.Fatalf("next chat got %+v after %d checks, want a fresh answer", next, checks)
	}
}

func TestHubForwardsToParentPool(t *testing.T) {
	parent := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	parent.addAccounts(protocol.PoolProviderClaude, "sk-parent")
	env := map[string]string{ParentURLEnv: parent.hub.URL + RoutePrefix, ParentTokenEnv: parent.token}
	child := newFixture(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		t.Error("child must not call its own upstream while proxying")
	}, func(o *ServiceOptions) { o.Getenv = func(k string) string { return env[k] } })

	if !child.svc.CanServe(child.ctx, protocol.PoolProviderClaude) || child.svc.CanServe(child.ctx, protocol.PoolProviderCodex) {
		t.Fatal("child availability must mirror the parent's")
	}
	if got := child.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil); got != "sk-parent" {
		t.Fatalf("served by %s", got)
	}
	st, err := child.svc.Status(child.ctx)
	if err != nil || st.Parent == nil || !st.Parent.Availability.Claude || st.Parent.Mode != protocol.PoolParentProxy {
		t.Fatalf("parent status = %+v, %v", st.Parent, err)
	}
}

// A nested session can still use its own accounts if it can't connect to
// the parent. Without one, keep the original connection error.
func TestParentUnreachableDuringTurn(t *testing.T) {
	parent := newFixture(t, echoAccount, nil)
	shared := parent.addAccounts(protocol.PoolProviderCodex, "shared")[0]
	env := map[string]string{ParentURLEnv: parent.hub.URL + RoutePrefix, ParentTokenEnv: parent.token}
	child := newFixture(t, echoAccount, func(o *ServiceOptions) {
		o.Getenv = func(k string) string { return env[k] }
	})
	local := child.addAccounts(protocol.PoolProviderCodex, "local")[0]
	send := func(want string) {
		t.Helper()
		if got := child.sendTurn(protocol.PoolProviderCodex, testSession, ""); got != want {
			t.Fatalf("served by %q, want %q", got, want)
		}
	}
	send("shared")
	if _, err := parent.svc.DisableAccount(parent.ctx, shared.ID); err != nil {
		t.Fatal(err)
	}
	child.now.Add(parentAvailTTLMS)
	send("local")
	if _, err := parent.svc.EnableAccount(parent.ctx, shared.ID); err != nil {
		t.Fatal(err)
	}
	child.now.Add(parentAvailTTLMS)
	send("shared")
	// Force a fresh dial while cached availability still says yes. Losing a
	// connection after writing the request would not be safe to retry.
	child.svc.hub.client.CloseIdleConnections()
	parent.hub.Close()
	send("local")
	if _, err := child.svc.DisableAccount(child.ctx, local.ID); err != nil {
		t.Fatal(err)
	}
	resp := child.post(protocol.PoolProviderCodex, "{}", map[string]string{"thread-id": testSession})
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(raw), "could not reach the parent pool") {
		t.Fatalf("status %d, body %s", resp.StatusCode, raw)
	}
}

func TestParentUnreachableWithLocalModelLimit(t *testing.T) {
	const provider = protocol.PoolProviderClaude
	parent := newFixture(t, echoAccount, nil)
	parent.addAccounts(provider, "sk-parent")
	env := map[string]string{ParentURLEnv: parent.hub.URL + RoutePrefix, ParentTokenEnv: parent.token}
	child := newFixture(t, echoAccount, func(o *ServiceOptions) {
		o.Getenv = func(k string) string { return env[k] }
	})
	local := child.addAccounts(provider, "sk-local", "sk-held", "sk-error")
	child.setQuota(local[0].ID, func(q *protocol.PoolQuota) {
		q.FamilyWeekly.Set(protocol.PoolFamilyFable, &protocol.PoolFamilyQuota{Status: "rejected"})
	})
	child.setQuota(local[1].ID, func(q *protocol.PoolQuota) { q.HeldUntil = i64(startMS + 60_000) })
	child.setQuota(local[2].ID, func(q *protocol.PoolQuota) { q.Error = "sign in again" })
	if got := child.sendOK(provider, claudeBody(testSession), nil); got != "sk-parent" {
		t.Fatalf("served by %q", got)
	}
	child.svc.hub.client.CloseIdleConnections()
	parent.hub.Close()
	// Exercise both a failed dial with cached availability and a failed refresh.
	for _, advance := range []int64{0, parentAvailTTLMS} {
		child.now.Add(advance)
		resp := child.post(provider, claudeBody(testSession), nil)
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(raw), "could not reach the parent pool") {
			t.Errorf("after %dms: status %d, body %s", advance, resp.StatusCode, raw)
		}
	}
	if got := child.sendOK(provider, claudeTurn("claude-sonnet-5", testSession, ""), nil); got != "sk-local" {
		t.Fatalf("another family should still work locally, got %q", got)
	}
}

func TestSessionRoutingEnvArgsAndSignature(t *testing.T) {
	f := newFixture(t, func(http.ResponseWriter, *http.Request, string) {}, nil)
	const hub = "http://127.0.0.1:4242"

	env, args, sig, routed := f.svc.SessionRouting(f.ctx, "claude", "t1", testHost, hub)
	if routed || sig != "direct" || env != nil || args != nil {
		t.Fatalf("empty pool: env=%v args=%v sig=%q routed=%v", env, args, sig, routed)
	}
	f.addAccounts(protocol.PoolProviderClaude, "sk-first")
	f.addAccounts(protocol.PoolProviderCodex, "x")

	env, args, sig, routed = f.svc.SessionRouting(f.ctx, "claude", "t1", testHost, hub)
	base := hub + RoutePrefix
	if !routed || env[envAnthropicBaseURL] != base || env[envAnthropicToken] != f.token || env[envToolSearch] != "true" ||
		env[envManagedByHost] != "1" ||
		env[ParentURLEnv] != base || env[ParentTokenEnv] != f.token || args != nil || !strings.HasPrefix(sig, "pooled:claude:"+base+"#") {
		t.Fatalf("claude routing env=%v args=%v sig=%q", env, args, sig)
	}
	if _, ok := env[envPromptCache1h]; ok {
		t.Fatal("a pool of metered keys must keep the cheaper 5-minute cache")
	}
	f.addOAuth(protocol.PoolProviderClaude, "oauth")
	env, _, withOAuth, _ := f.svc.SessionRouting(f.ctx, "claude", "t1", testHost, hub)
	if env[envPromptCache1h] != "1" || withOAuth == sig {
		t.Fatalf("a subscription must get the 1-hour cache and restart live sessions: env=%v sig=%q", env, withOAuth)
	}

	env, args, sig, _ = f.svc.SessionRouting(f.ctx, "codex", "t1", testHost, hub)
	wantArgs := []string{
		"-c", `openai_base_url="` + base + `/v1"`,
		"-c", `model_provider="nova-account-pool"`,
		"-c", `model_providers.nova-account-pool.name="OpenAI"`,
		"-c", `model_providers.nova-account-pool.base_url="` + base + `/v1"`,
		"-c", `model_providers.nova-account-pool.wire_api="responses"`,
		"-c", `model_providers.nova-account-pool.requires_openai_auth=true`,
		"-c", `model_providers.nova-account-pool.supports_websockets=false`,
		"-c", `model_providers.nova-account-pool.env_http_headers.x-nova-account-pool-token="NOVA_CODEX_POOL_AUTH_TOKEN"`,
	}
	if env[envCodexPoolToken] != f.token || !slices.Equal(args, wantArgs) || !strings.HasPrefix(sig, "pooled:codex:") {
		t.Fatalf("codex routing env=%v args=%v sig=%q", env, args, sig)
	}

	if _, err := f.svc.SetBypass(f.ctx, "t1", true); err != nil {
		t.Fatal(err)
	}
	if _, _, sig, routed = f.svc.SessionRouting(f.ctx, "claude", "t1", testHost, hub); routed || sig != "bypassed" {
		t.Fatalf("bypassed sig=%q routed=%v", sig, routed)
	}
	if _, _, sig, _ = f.svc.SessionRouting(f.ctx, "claude", "t2", testHost, hub); !strings.HasPrefix(sig, "pooled:") {
		t.Fatalf("other thread sig = %q", sig)
	}
	if _, err := f.svc.SetRouting(f.ctx, protocol.PoolProviderClaude, false); err != nil {
		t.Fatal(err)
	}
	if _, _, sig, _ = f.svc.SessionRouting(f.ctx, "claude", "t2", testHost, hub); sig != "direct" {
		t.Fatalf("routing off sig = %q", sig)
	}
	if env, _, sig, _ = f.svc.SessionRouting(f.ctx, "mock", "t2", testHost, hub); env != nil || sig != "" {
		t.Fatalf("non-pool provider env=%v sig=%q", env, sig)
	}

	_, _, before, _ := f.svc.SessionRouting(f.ctx, "codex", "t2", testHost, hub)
	if _, err := f.svc.secrets.Rotate(testHost); err != nil {
		t.Fatal(err)
	}
	if _, _, after, _ := f.svc.SessionRouting(f.ctx, "codex", "t2", testHost, hub); after == before {
		t.Fatal("rotation must change the routing signature")
	}
}

func TestSessionRoutingNeutralizesInheritedParentEnv(t *testing.T) {
	env := map[string]string{ParentURLEnv: "http://127.0.0.1:1/api/pool", ParentTokenEnv: strings.Repeat("a", 43)}
	f := newFixture(t, func(http.ResponseWriter, *http.Request, string) {}, func(o *ServiceOptions) {
		o.Getenv = func(k string) string { return env[k] }
	})
	mode := protocol.PoolParentIsolate
	if _, err := f.svc.UpdateConfig(f.ctx, protocol.PoolConfigUpdate{ParentMode: &mode}); err != nil {
		t.Fatal(err)
	}
	got, _, sig, routed := f.svc.SessionRouting(f.ctx, "claude", "t", testHost, "http://127.0.0.1:2")
	want := map[string]string{envAnthropicBaseURL: "", envAnthropicToken: "", envManagedByHost: "", envPromptCache1h: ""}
	if routed || sig != "direct" || !maps.Equal(got, want) {
		t.Fatalf("claude isolated env=%v sig=%q", got, sig)
	}
	f.addAccounts(protocol.PoolProviderClaude, "sk-own")
	got, _, _, _ = f.svc.SessionRouting(f.ctx, "claude", "t", testHost, "http://127.0.0.1:2")
	if v, ok := got[envPromptCache1h]; !ok || v != "" {
		t.Fatalf("metered keys must not inherit the parent's 1-hour cache: env=%v", got)
	}
	got, _, _, _ = f.svc.SessionRouting(f.ctx, "codex", "t", testHost, "http://127.0.0.1:2")
	if v, ok := got[envCodexPoolToken]; !ok || v != "" {
		t.Fatalf("codex isolated env=%v", got)
	}
}

func TestServiceAccountOperations(t *testing.T) {
	var changes atomic.Int32
	f := newFixture(t, func(http.ResponseWriter, *http.Request, string) {}, func(o *ServiceOptions) {
		o.OnChange = func() { changes.Add(1) }
		o.HostNames = func(context.Context) map[string]string { return map[string]string{testHost: "laptop"} }
	})
	a := f.addAccounts(protocol.PoolProviderClaude, "k1", "k2", "k3")
	if a[0].Priority != 1 || a[2].Priority != 3 || a[0].Kind != protocol.PoolAccountKindAPIKey {
		t.Fatalf("priorities/kind = %+v", a)
	}
	if _, err := f.svc.AddAccount(f.ctx, protocol.PoolAccountAddParams{Provider: protocol.PoolProviderCodex, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: "x"}); err == nil {
		t.Fatal("codex api-key add must fail")
	}
	list, err := f.svc.ReorderAccounts(f.ctx, protocol.PoolProviderClaude, []string{a[2].ID, a[0].ID, a[1].ID})
	if err != nil || list[0].ID != a[2].ID {
		t.Fatalf("reorder = %+v, %v", list, err)
	}
	if removed, err := f.svc.RemoveAccount(f.ctx, a[1].ID); err != nil || !removed {
		t.Fatalf("remove = %v, %v", removed, err)
	}
	if _, err := f.svc.secrets.ReadAccount(a[1].ID); err == nil {
		t.Fatal("secret must be removed with the account")
	}
	f.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil)
	st, err := f.svc.Status(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Hosts) != 1 || st.Hosts[0].HostName != "laptop" || st.Accounts[0].LastUsedHostName != "laptop" || st.EnabledAccountCount != 2 {
		t.Fatalf("status = %+v", st)
	}
	rotated, err := f.svc.RotateToken(f.ctx, "laptop")
	if err != nil || rotated.HostID != testHost {
		t.Fatalf("rotate = %+v, %v", rotated, err)
	}
	if _, err := f.svc.RotateToken(f.ctx, "nope"); err == nil {
		t.Fatal("unknown host must fail")
	}
	if changes.Load() == 0 {
		t.Fatal("OnChange never fired")
	}
}

func TestClaudeFetchUsagePreservesQuotaAlongsideProfileFetch(t *testing.T) {
	var profileStatus atomic.Int32
	profileStatus.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/usage":
			writeJSON(w, 200, nil, map[string]any{
				"five_hour": map[string]any{"utilization": 30, "resets_at": 1_800_003_600},
				"seven_day": map[string]any{"utilization": 55, "resets_at": 1_800_600_000},
			})
		case "/profile":
			if st := int(profileStatus.Load()); st != 200 {
				w.WriteHeader(st)
				return
			}
			writeJSON(w, 200, nil, map[string]any{
				"account": map[string]any{"uuid": origUUID},
			})
		}
	}))
	defer srv.Close()

	adapter := &claudeAdapter{client: srv.Client(), usageURL: srv.URL + "/usage", profileURL: srv.URL + "/profile", now: func() int64 { return 1_800_000_000_000 }}
	acct := protocol.PoolAccount{ID: "acct-u", Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth}
	sec := AccountSecret{Kind: protocol.PoolAccountKindOAuth, AccessToken: "at", RefreshToken: "rt"}

	upd, err := adapter.fetchUsage(context.Background(), acct, sec, false)
	if err != nil {
		t.Fatal(err)
	}
	if upd.accountUUID != origUUID {
		t.Fatalf("accountUUID = %q, want %q", upd.accountUUID, origUUID)
	}
	if upd.apply == nil {
		t.Fatal("missing usage apply func")
	}
	q, ok := upd.apply(protocol.PoolQuota{AccountID: acct.ID}, 1_800_000_000_000)
	if !ok || q.SevenDayUtilization == nil || *q.SevenDayUtilization != 0.55 || q.SevenDayResetAt == nil || *q.SevenDayResetAt != 1_800_600_000_000 {
		t.Fatalf("quota overwritten by profile response: %+v ok=%v", q, ok)
	}

	profileStatus.Store(500)
	upd2, err := adapter.fetchUsage(context.Background(), acct, sec, false)
	if err != nil || upd2.apply == nil {
		t.Fatalf("profile failure must preserve usage update: err=%v upd=%+v", err, upd2)
	}
	q2, ok := upd2.apply(protocol.PoolQuota{AccountID: acct.ID}, 1_800_000_000_000)
	if !ok || q2.FiveHourUtilization == nil || *q2.FiveHourUtilization != 0.30 {
		t.Fatalf("quota lost on profile error: %+v ok=%v", q2, ok)
	}
}

func TestRemoveAccountDoesNotResurrectSecretOrQuota(t *testing.T) {
	var armed atomic.Bool
	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})
	refreshSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if armed.CompareAndSwap(true, false) {
			close(refreshStarted)
			<-releaseRefresh
		}
		writeJSON(w, 200, nil, map[string]any{"access_token": "new-at", "refresh_token": "new-rt", "expires_in": 3600})
	}))
	defer refreshSrv.Close()

	f := newFixture(t, func(w http.ResponseWriter, r *http.Request, cred string) {
		writeJSON(w, 200, nil, map[string]string{"ok": cred})
	}, func(o *ServiceOptions) {
		o.ClaudeTokenURL = refreshSrv.URL
	})
	acct, err := f.st.InsertPoolAccount(f.ctx, protocol.PoolAccount{
		Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth, Label: "OAuth", Enabled: true, Priority: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.secrets.WriteAccount(acct.ID, AccountSecret{
		Kind: protocol.PoolAccountKindOAuth, AccessToken: "old-at", RefreshToken: "rt", ExpiresAt: i64(f.now.Load() - 1000),
	}); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)

	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		resp := f.post(protocol.PoolProviderClaude, claudeBody("s-del"), nil)
		_ = resp.Body.Close()
	}()
	<-refreshStarted
	removed, err := f.svc.RemoveAccount(f.ctx, acct.ID)
	if err != nil || !removed {
		t.Fatalf("RemoveAccount = %v, %v", removed, err)
	}
	close(releaseRefresh)
	<-reqDone

	if _, err := f.svc.secrets.ReadAccount(acct.ID); err == nil {
		t.Fatal("removed account secret was written back after removal")
	}
	f.svc.hub.updateQuota(f.ctx, acct.ID, func(q protocol.PoolQuota) protocol.PoolQuota {
		q.Error = "late-error"
		return q
	})
	quotas, err := f.st.ListPoolQuotas(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := quotas[acct.ID]; exists {
		t.Fatal("late quota write recreated row for removed account")
	}
}

func TestConcurrentSameSessionAffinityRaceFree(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request, cred string) {
		writeJSON(w, 200, nil, map[string]string{"account": cred})
	}, nil)
	f.addAccounts(protocol.PoolProviderClaude, "sk-a", "sk-b")

	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				f.sendOK(protocol.PoolProviderClaude, claudeBody("shared-session"), nil)
			}
		}()
	}
	wg.Wait()
}

func (f *fixture) setRoutingMode(mode protocol.PoolRoutingMode) {
	f.t.Helper()
	if _, err := f.svc.UpdateConfig(f.ctx, protocol.PoolConfigUpdate{RoutingMode: &mode}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) setQuota(id string, fn func(*protocol.PoolQuota)) {
	f.svc.hub.updateQuota(f.ctx, id, func(q protocol.PoolQuota) protocol.PoolQuota {
		fn(&q)
		return q
	})
}

func claudeTurn(model, session, parent string) string {
	user, _ := json.Marshal(map[string]string{
		"account_uuid": "invalid-account-uuid", "device_id": "device", "parent_session_id": parent, "session_id": session,
	})
	body, _ := json.Marshal(map[string]any{"model": model, "metadata": map[string]string{"user_id": string(user)}})
	return string(body)
}

// sendTurn sends one turn of conversation id, optionally as a subagent of
// parent, and returns the account that served it.
func (f *fixture) sendTurn(provider protocol.PoolProvider, id, parent string) string {
	f.t.Helper()
	if provider == protocol.PoolProviderClaude {
		return f.sendOK(provider, claudeTurn("claude-fable-5", id, parent), nil)
	}
	hdr := map[string]string{"thread-id": id}
	if parent != "" {
		hdr["x-codex-parent-thread-id"] = parent
	}
	return f.sendOK(provider, "{}", hdr)
}

func echoAccount(w http.ResponseWriter, _ *http.Request, key string) {
	writeJSON(w, 200, nil, map[string]string{"account": key})
}

func TestLoadBalanceSpreadsNewConversationsAndKeepsThemSticky(t *testing.T) {
	for _, provider := range providers {
		t.Run(string(provider), func(t *testing.T) {
			f := newFixture(t, echoAccount, nil)
			f.addAccounts(provider, "sk-first", "sk-second", "sk-third")
			f.setRoutingMode(protocol.PoolRoutingLoadBalance)
			var got []string
			for _, id := range []string{"a", "b", "c", "a", "b", "c", "d", "d"} {
				got = append(got, f.sendTurn(provider, id, ""))
			}
			want := []string{"sk-first", "sk-second", "sk-third", "sk-first", "sk-second", "sk-third", "sk-first", "sk-first"}
			if !slices.Equal(got, want) {
				t.Fatalf("served\n got %v\nwant %v", got, want)
			}
		})
	}
}

func TestLoadBalanceSpreadsSubagentsInsteadOfInheritingParent(t *testing.T) {
	for _, provider := range providers {
		t.Run(string(provider), func(t *testing.T) {
			f := newFixture(t, echoAccount, nil)
			f.addAccounts(provider, "sk-first", "sk-second", "sk-third")
			f.setRoutingMode(protocol.PoolRoutingLoadBalance)
			got := []string{
				f.sendTurn(provider, "main", ""),
				f.sendTurn(provider, "sub-1", "main"),
				f.sendTurn(provider, "sub-2", "main"),
				f.sendTurn(provider, "sub-1", "main"),
				f.sendTurn(provider, "main", ""),
			}
			want := []string{"sk-first", "sk-second", "sk-third", "sk-second", "sk-first"}
			if !slices.Equal(got, want) {
				t.Fatalf("served\n got %v\nwant %v", got, want)
			}
		})
	}
}

func TestLoadBalancePrefersFewerInFlightRequests(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request, key string) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "slow") {
			entered <- struct{}{}
			<-release
		}
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second")
	f.setRoutingMode(protocol.PoolRoutingLoadBalance)

	slow := make(chan string, 1)
	go func() {
		defer close(slow) // Also if the request fails.
		// It reads the response to its end, which the hub only sends once the
		// request isn't in flight any more. The JSON alone can come before that.
		slow <- f.sendTurn(protocol.PoolProviderClaude, "slow", "")
	}()
	select {
	case <-entered:
	case got := <-slow:
		t.Fatalf("slow ended before it reached an account, served by %q", got)
	}
	if got := f.sendTurn(protocol.PoolProviderClaude, "b", ""); got != "sk-second" {
		t.Fatalf("b served by %s, want sk-second", got)
	}
	// sk-first is least recently picked, but its slow request is in flight.
	if got := f.sendTurn(protocol.PoolProviderClaude, "c", ""); got != "sk-second" {
		t.Fatalf("c served by %s while sk-first is busy, want sk-second", got)
	}
	close(release)
	if got := <-slow; got != "sk-first" {
		t.Fatalf("slow served by %s", got)
	}
	if got := f.sendTurn(protocol.PoolProviderClaude, "d", ""); got != "sk-first" {
		t.Fatalf("d served by %s after sk-first went idle, want sk-first", got)
	}
}

func TestLoadBalanceConcurrentNewConversationsSpread(t *testing.T) {
	f := newFixture(t, echoAccount, nil)
	f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second", "sk-third")
	f.setRoutingMode(protocol.PoolRoutingLoadBalance)
	served := make([]string, 9)
	var wg sync.WaitGroup
	for i := range served {
		wg.Go(func() { served[i] = f.sendTurn(protocol.PoolProviderClaude, fmt.Sprintf("conv-%d", i), "") })
	}
	wg.Wait()
	counts := map[string]int{}
	for _, a := range served {
		counts[a]++
	}
	// In-flight counts lag selection, so exact shares vary; every account
	// still serves work because an unpicked idle account always ranks first.
	if len(counts) != 3 {
		t.Fatalf("counts = %v, want all 3 accounts used", counts)
	}
	for i, want := range served {
		if got := f.sendTurn(protocol.PoolProviderClaude, fmt.Sprintf("conv-%d", i), ""); got != want {
			t.Fatalf("conv-%d moved from %s to %s", i, want, got)
		}
	}
}

func TestLoadBalancePrefersLowerUtilization(t *testing.T) {
	f := newFixture(t, echoAccount, nil)
	accounts := f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second", "sk-third")
	f.setRoutingMode(protocol.PoolRoutingLoadBalance)
	now := f.now.Load()
	f.setQuota(accounts[0].ID, func(q *protocol.PoolQuota) {
		q.FiveHourUtilization, q.FiveHourResetAt = f64(0.7), i64(now+60_000)
	})
	f.setQuota(accounts[1].ID, func(q *protocol.PoolQuota) {
		q.FiveHourUtilization, q.FiveHourResetAt = f64(0.9), i64(now)
	})
	f.setQuota(accounts[2].ID, func(q *protocol.PoolQuota) {
		q.SevenDayUtilization, q.SevenDayResetAt = f64(0.3), i64(now+60_000)
	})
	for _, id := range []string{"a", "b"} {
		if got := f.sendTurn(protocol.PoolProviderClaude, id, ""); got != "sk-second" {
			t.Fatalf("%s served by %s, want sk-second (expired window ignored)", id, got)
		}
	}
	f.setQuota(accounts[1].ID, func(q *protocol.PoolQuota) { q.FiveHourResetAt = i64(now + 60_000) })
	if got := f.sendTurn(protocol.PoolProviderClaude, "c", ""); got != "sk-third" {
		t.Fatalf("c served by %s, want sk-third", got)
	}
}

func TestLoadBalancePrefersSubscriptionsOverMeteredKeys(t *testing.T) {
	f := newFixture(t, echoAccount, nil)
	f.addAccounts(protocol.PoolProviderClaude, "sk-metered")
	var oauth []protocol.PoolAccountSummary
	for _, token := range []string{"oauth-1", "oauth-2"} {
		oauth = append(oauth, f.addOAuth(protocol.PoolProviderClaude, token))
	}
	f.setRoutingMode(protocol.PoolRoutingLoadBalance)
	var got []string
	for _, id := range []string{"a", "b", "c"} {
		got = append(got, f.sendTurn(protocol.PoolProviderClaude, id, ""))
	}
	if want := []string{"oauth-1", "oauth-2", "oauth-1"}; !slices.Equal(got, want) {
		t.Fatalf("served\n got %v\nwant %v", got, want)
	}
	now := f.now.Load()
	for _, a := range oauth {
		f.setQuota(a.ID, func(q *protocol.PoolQuota) { q.FiveHourStatus, q.FiveHourResetAt = "rejected", i64(now+60_000) })
	}
	if got := f.sendTurn(protocol.PoolProviderClaude, "a", ""); got != "sk-metered" {
		t.Fatalf("exhausted subscriptions served by %s, want sk-metered", got)
	}
	f.now.Add(60_000)
	if got := f.sendTurn(protocol.PoolProviderClaude, "d", ""); got != "oauth-1" && got != "oauth-2" {
		t.Fatalf("recovered subscriptions not preferred, served by %s", got)
	}
}

func TestLoadBalanceFailsOverAndRebindsSession(t *testing.T) {
	var mu sync.Mutex
	mode := map[string]string{}
	var f *fixture
	f = newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		mu.Lock()
		m := mode[key]
		mu.Unlock()
		h := http.Header{}
		switch m {
		case "5xx":
			writeJSON(w, 503, nil, map[string]any{})
		case "hold":
			h.Set("Retry-After", "60")
			writeJSON(w, 429, h, map[string]any{})
		case "5h":
			h.Set("anthropic-ratelimit-unified-5h-status", "rejected")
			h.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(f.now.Load()/1000+60, 10))
			writeJSON(w, 429, h, map[string]any{})
		default:
			writeJSON(w, 200, nil, map[string]string{"account": key})
		}
	}, nil)
	set := func(key, m string) {
		mu.Lock()
		mode[key] = m
		mu.Unlock()
	}
	accounts := f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second", "sk-third")
	f.setRoutingMode(protocol.PoolRoutingLoadBalance)
	expect := func(model, want string) {
		t.Helper()
		if got := f.sendOK(protocol.PoolProviderClaude, claudeTurn(model, "main", ""), nil); got != want {
			t.Fatalf("main (%s) served by %s, want %s", model, got, want)
		}
	}
	const fable, sonnet = "claude-fable-5", "claude-sonnet-5"

	expect(fable, "sk-first")
	set("sk-first", "5xx")
	expect(fable, "sk-second")
	set("sk-first", "")
	expect(fable, "sk-second")

	set("sk-second", "hold")
	expect(fable, "sk-third")
	set("sk-second", "")
	expect(fable, "sk-third")

	set("sk-third", "5h")
	expect(fable, "sk-first")
	set("sk-third", "")
	expect(fable, "sk-first")

	f.now.Add(61_000)
	now := f.now.Load()
	f.setQuota(accounts[0].ID, func(q *protocol.PoolQuota) {
		q.FamilyWeekly.Set(protocol.PoolFamilyFable, &protocol.PoolFamilyQuota{Utilization: f64(1), Status: "rejected", ResetAt: i64(now + 7*86400_000)})
	})
	expect(fable, "sk-second")
	expect(sonnet, "sk-first")

	want := []string{
		"sk-first", "sk-first", "sk-second", "sk-second",
		"sk-second", "sk-third", "sk-third",
		"sk-third", "sk-first", "sk-first",
		"sk-second", "sk-first",
	}
	if got := f.gotAttempts(); !slices.Equal(got, want) {
		t.Fatalf("attempts\n got %v\nwant %v", got, want)
	}
}

func TestLoadBalanceProvisionalBindingRebindsOnFamilyReject(t *testing.T) {
	var f *fixture
	f = newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		if key == "sk-first" {
			h := http.Header{}
			h.Set("anthropic-ratelimit-unified-5h-utilization", "0.10")
			h.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(f.now.Load()/1000+3600, 10))
			h.Set("anthropic-ratelimit-unified-7d-utilization", "0.20")
			h.Set("anthropic-ratelimit-unified-7d-reset", strconv.FormatInt(f.now.Load()/1000+7*86400, 10))
			h.Set("anthropic-ratelimit-unified-7d_sonnet-utilization", "1.0")
			h.Set("anthropic-ratelimit-unified-7d_sonnet-status", "rejected")
			h.Set("anthropic-ratelimit-unified-7d_sonnet-reset", strconv.FormatInt(f.now.Load()/1000+7*86400, 10))
			writeJSON(w, 429, h, map[string]any{})
			return
		}
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	accounts := f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second", "sk-third")
	f.setRoutingMode(protocol.PoolRoutingLoadBalance)

	const sonnet, opus = "claude-sonnet-5", "claude-opus-5"
	if got := f.sendOK(protocol.PoolProviderClaude, claudeTurn(sonnet, "fresh", ""), nil); got != "sk-second" {
		t.Fatalf("turn 1 served by %s, want sk-second", got)
	}
	if got := f.sendOK(protocol.PoolProviderClaude, claudeTurn(sonnet, "fresh", ""), nil); got != "sk-second" {
		t.Fatalf("turn 2 served by %s, want sticky sk-second", got)
	}
	if got := f.sendOK(protocol.PoolProviderClaude, claudeTurn(opus, "fresh", ""), nil); got != "sk-second" {
		t.Fatalf("turn 3 opus served by %s, want confirmed sk-second", got)
	}

	now := f.now.Load()
	f.setQuota(accounts[1].ID, func(q *protocol.PoolQuota) {
		q.FamilyWeekly.Set(protocol.PoolFamilySonnet, &protocol.PoolFamilyQuota{Utilization: f64(1), Status: "rejected", ResetAt: i64(now + 7*86400_000)})
	})
	if got := f.sendOK(protocol.PoolProviderClaude, claudeTurn(sonnet, "fresh", ""), nil); got != "sk-third" {
		t.Fatalf("turn 4 detour served by %s, want sk-third", got)
	}
	if got := f.sendOK(protocol.PoolProviderClaude, claudeTurn(opus, "fresh", ""), nil); got != "sk-second" {
		t.Fatalf("turn 5 opus after confirmed detour served by %s, want sk-second", got)
	}
}

func TestSequentialExpiredBindingDoesNotPinHeldActiveAccount(t *testing.T) {
	var mu sync.Mutex
	holds := map[string]string{}
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		mu.Lock()
		retryAfter := holds[key]
		mu.Unlock()
		if retryAfter != "" {
			writeJSON(w, 429, http.Header{"Retry-After": {retryAfter}}, map[string]any{})
			return
		}
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	accounts := f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second")

	if _, err := f.svc.DisableAccount(f.ctx, accounts[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := f.sendTurn(protocol.PoolProviderClaude, "s1", ""); got != "sk-second" {
		t.Fatalf("seed s1 served by %s, want sk-second", got)
	}
	if _, err := f.svc.EnableAccount(f.ctx, accounts[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.DisableAccount(f.ctx, accounts[1].ID); err != nil {
		t.Fatal(err)
	}
	if got := f.sendTurn(protocol.PoolProviderClaude, "other", ""); got != "sk-first" {
		t.Fatalf("seed active served by %s, want sk-first", got)
	}
	if _, err := f.svc.EnableAccount(f.ctx, accounts[1].ID); err != nil {
		t.Fatal(err)
	}

	f.now.Add(affinityIdleTTLMS + 1000)
	mu.Lock()
	holds["sk-first"] = "60"
	holds["sk-second"] = "30"
	mu.Unlock()
	resp := f.post(protocol.PoolProviderClaude, claudeTurn("claude-sonnet-5", "s1", ""), nil)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Fatalf("both held status = %d, want 429", resp.StatusCode)
	}

	f.now.Add(35_000)
	mu.Lock()
	delete(holds, "sk-second")
	mu.Unlock()
	if got := f.sendTurn(protocol.PoolProviderClaude, "s1", ""); got != "sk-second" {
		t.Fatalf("retry after B recovered served by %s, want sk-second", got)
	}
}
