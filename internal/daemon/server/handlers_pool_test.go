package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func providerByID(t *testing.T, call func(string, any, any), id string) protocol.ProviderInfo {
	t.Helper()
	var res protocol.ProviderListResult
	call(protocol.MethodProviderList, protocol.ProviderListParams{}, &res)
	for _, p := range res.Providers {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("provider %s missing", id)
	return protocol.ProviderInfo{}
}

func TestServer_AccountPoolRPCsAndProxy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var mu sync.Mutex
	var attempts []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-Api-Key")
		mu.Lock()
		attempts = append(attempts, key)
		mu.Unlock()
		days := int64(2)
		if key == "sk-first" {
			days = 4
		}
		w.Header().Set("anthropic-ratelimit-unified-7d-utilization", "0.1")
		w.Header().Set("anthropic-ratelimit-unified-7d-reset", strconv.FormatInt(time.Now().Unix()+days*86400, 10))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"account": key, "path": r.URL.Path})
	}))
	defer upstream.Close()

	claude := provider.NewMockAdapter()
	claude.SetDriverID("claude")
	claude.SetProbeInfo(protocol.ProviderInfo{ID: "claude", Name: "Claude", Available: true}, nil)
	srv, err := server.New(server.Config{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(claude),
		AccountPool: accountpool.ServiceOptions{Client: upstream.Client(), Getenv: func(string) string { return "" }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		_ = srv.Shutdown(sctx)
	})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	call := func(method string, params, out any) {
		t.Helper()
		if err := cli.Call(ctx, method, params, out); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}

	if p := providerByID(t, call, "claude"); p.Authenticated {
		t.Fatal("claude must start unauthenticated")
	}
	base := upstream.URL
	var cfg protocol.PoolConfig
	call(protocol.MethodPoolConfigSet, protocol.PoolConfigUpdate{AnthropicUpstreamBaseURL: &base}, &cfg)
	if cfg.AnthropicUpstreamBaseURL != base {
		t.Fatalf("config = %+v", cfg)
	}
	var ids []string
	for _, key := range []string{"sk-first", "sk-second"} {
		var added protocol.PoolAccountAddResult
		call(protocol.MethodPoolAccountAdd, protocol.PoolAccountAddParams{Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: key, Label: key}, &added)
		ids = append(ids, added.Account.ID)
	}
	if err := cli.Call(ctx, protocol.MethodPoolAccountAdd, protocol.PoolAccountAddParams{Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey}, nil); err == nil {
		t.Fatal("api-key add without a key must fail")
	}
	if p := providerByID(t, call, "claude"); !p.Authenticated || p.AccountLabel != "Account Pool" {
		t.Fatalf("pooled claude provider = %+v", p)
	}

	env, _, sig, routed := srv.AccountPool().SessionRouting(ctx, "claude", "thread-1", srv.HostID(), srv.URL())
	hubBase := srv.URL() + accountpool.RoutePrefix
	if !routed || env["ANTHROPIC_BASE_URL"] != hubBase || !strings.HasPrefix(sig, "pooled:claude:") {
		t.Fatalf("routing env=%v sig=%q", env, sig)
	}
	send := func(token string) (int, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, hubBase+"/v1/messages", strings.NewReader(`{"model":"claude-opus-5"}`))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out struct {
			Account string `json:"account"`
			Path    string `json:"path"`
		}
		_ = json.Unmarshal(raw, &out)
		if resp.StatusCode == 200 && out.Path != "/v1/messages" {
			t.Fatalf("upstream path = %q", out.Path)
		}
		return resp.StatusCode, out.Account
	}
	expect := func(want string) {
		t.Helper()
		if status, got := send(env["ANTHROPIC_AUTH_TOKEN"]); status != 200 || got != want {
			t.Fatalf("status=%d account=%q, want %q", status, got, want)
		}
	}
	if status, _ := send(""); status != 401 {
		t.Fatalf("no token status = %d", status)
	}

	expect("sk-first")
	mode := protocol.PoolRoutingWeeklyReset
	call(protocol.MethodPoolConfigSet, protocol.PoolConfigUpdate{RoutingMode: &mode}, &cfg)
	var summary protocol.PoolAccountSummary
	call(protocol.MethodPoolAccountDisable, protocol.PoolAccountIDParams{ID: ids[0]}, &summary)
	if summary.Status != protocol.PoolStatusDisabled {
		t.Fatalf("disable = %+v", summary)
	}
	expect("sk-second")
	call(protocol.MethodPoolAccountEnable, protocol.PoolAccountIDParams{ID: ids[0]}, &summary)
	expect("sk-second")

	var status protocol.PoolStatus
	call(protocol.MethodPoolStatus, nil, &status)
	if len(status.Accounts) != 2 || !status.Routing.Claude || status.Config.RoutingMode != protocol.PoolRoutingWeeklyReset ||
		len(status.Hosts) != 1 || status.Hosts[0].HostID != srv.HostID() || status.Accounts[1].SevenDayResetAt == nil {
		t.Fatalf("status = %+v", status)
	}
	var list protocol.PoolAccountListResult
	call(protocol.MethodPoolAccountReorder, protocol.PoolAccountReorderParams{Provider: protocol.PoolProviderClaude, AccountIDs: []string{ids[1], ids[0]}}, &list)
	if list.Accounts[0].ID != ids[1] || list.Accounts[0].Priority != 1 {
		t.Fatalf("reorder = %+v", list.Accounts)
	}
	call(protocol.MethodPoolAccountSetPriority, protocol.PoolAccountSetPriorityParams{AccountID: ids[0], Priority: 0}, &summary)
	call(protocol.MethodPoolAccountList, nil, &list)
	if list.Accounts[0].ID != ids[0] {
		t.Fatalf("setPriority order = %+v", list.Accounts)
	}

	var bypass protocol.PoolBypassStatus
	call(protocol.MethodPoolBypassSet, protocol.PoolBypassSetParams{ThreadID: "thread-1", Bypassed: true}, &bypass)
	call(protocol.MethodPoolBypassGet, protocol.PoolBypassGetParams{ThreadID: "thread-1"}, &bypass)
	if !bypass.Bypassed {
		t.Fatal("bypass not stored")
	}
	if _, _, sig, _ := srv.AccountPool().SessionRouting(ctx, "claude", "thread-1", srv.HostID(), srv.URL()); sig != "bypassed" {
		t.Fatalf("bypassed sig = %q", sig)
	}

	var rotated protocol.PoolHubTokenSummary
	call(protocol.MethodPoolTokenRotate, protocol.PoolTokenRotateParams{HostID: srv.HostID()}, &rotated)
	if rotated.HostID != srv.HostID() {
		t.Fatalf("rotate = %+v", rotated)
	}
	expect("sk-second")

	var login protocol.PoolClaudeLoginStartResult
	call(protocol.MethodPoolLoginClaudeStart, nil, &login)
	if login.SessionID == "" || !strings.Contains(login.AuthorizeURL, "code_challenge_method=S256") {
		t.Fatalf("login start = %+v", login)
	}
	var cancelled protocol.PoolCodexLoginCancelResult
	call(protocol.MethodPoolLoginCodexCancel, protocol.PoolCodexLoginCancelParams{SessionID: "nope"}, &cancelled)
	var poll protocol.PoolCodexLoginPollResult
	call(protocol.MethodPoolLoginCodexPoll, protocol.PoolCodexLoginPollParams{SessionID: "nope"}, &poll)
	if cancelled.Cancelled || poll.Status != protocol.PoolLoginError {
		t.Fatalf("codex login cancel=%+v poll=%+v", cancelled, poll)
	}

	var tok protocol.PoolHubTokenSummary
	call(protocol.MethodPoolTokenRotate, protocol.PoolTokenRotateParams{HostID: "local"}, &tok)
	if tok.HostID != srv.HostID() {
		t.Fatalf("rotate local hostId = %q, want %q", tok.HostID, srv.HostID())
	}

	var probed protocol.ProviderListResult
	call(protocol.MethodProviderProbe, protocol.ProviderProbeParams{ProviderID: "claude"}, &probed)
	if len(probed.Providers) != 1 || !probed.Providers[0].Authenticated {
		t.Fatalf("provider.probe single must mark pooled claude authenticated: %+v", probed.Providers)
	}
	var probedAll protocol.ProviderListResult
	call(protocol.MethodProviderProbe, protocol.ProviderProbeParams{}, &probedAll)
	if len(probedAll.Providers) != 1 || !probedAll.Providers[0].Authenticated {
		t.Fatalf("provider.probe all must mark pooled claude authenticated: %+v", probedAll.Providers)
	}

	agentCli := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	for _, method := range []string{protocol.MethodPoolConfigGet, protocol.MethodPoolAccountList, protocol.MethodPoolBypassGet} {
		if err := agentCli.Call(ctx, method, nil, nil); err == nil {
			t.Fatalf("agent scope must be denied %s", method)
		}
	}
	var emailAdded protocol.PoolAccountAddResult
	call(protocol.MethodPoolAccountAdd, protocol.PoolAccountAddParams{
		Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey,
		APIKey: "sk-email-label", Label: "private@example.com",
	}, &emailAdded)
	var agentStatus protocol.PoolStatus
	if err := agentCli.Call(ctx, protocol.MethodPoolStatus, nil, &agentStatus); err != nil {
		t.Fatalf("agent pool.status: %v", err)
	}
	rawAgent, _ := json.Marshal(agentStatus)
	for _, leak := range []string{"private@example.com", upstream.URL, srv.HostID()} {
		if strings.Contains(string(rawAgent), leak) {
			t.Fatalf("agent pool.status leaked %q: %s", leak, rawAgent)
		}
	}
	call(protocol.MethodPoolAccountRemove, protocol.PoolAccountIDParams{ID: emailAdded.Account.ID}, &protocol.PoolAccountRemoveResult{})

	var routing protocol.PoolAvailability
	call(protocol.MethodPoolRoutingSet, protocol.PoolRoutingSetParams{Provider: protocol.PoolProviderClaude, Enabled: false}, &routing)
	if routing.Claude || !routing.Codex {
		t.Fatalf("routing = %+v", routing)
	}
	if p := providerByID(t, call, "claude"); p.Authenticated {
		t.Fatal("routing off must not mark claude authenticated")
	}
	var removed protocol.PoolAccountRemoveResult
	call(protocol.MethodPoolAccountRemove, protocol.PoolAccountIDParams{ID: ids[0]}, &removed)
	if !removed.Removed {
		t.Fatal("remove failed")
	}
	call(protocol.MethodPoolAccountRemove, protocol.PoolAccountIDParams{ID: ids[0]}, &removed)
	if removed.Removed {
		t.Fatal("second remove must report false")
	}
	if err := cli.Call(ctx, protocol.MethodPoolAccountEnable, protocol.PoolAccountIDParams{ID: ids[0]}, nil); err == nil {
		t.Fatal("enabling a removed account must fail")
	}

	mu.Lock()
	defer mu.Unlock()
	if want := []string{"sk-first", "sk-second", "sk-second", "sk-second"}; strings.Join(attempts, ",") != strings.Join(want, ",") {
		t.Fatalf("upstream attempts = %v, want %v", attempts, want)
	}
}
