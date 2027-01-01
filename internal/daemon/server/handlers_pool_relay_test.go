package server_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func startPoolServer(t *testing.T, ctx context.Context, cfg server.Config) *server.Server {
	t.Helper()
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	cfg.ListenAddr = "127.0.0.1:0"
	if cfg.Registry == nil {
		cfg.Registry = provider.NewRegistry(provider.NewMockAdapter())
	}
	if cfg.AccountPool.Getenv == nil {
		cfg.AccountPool.Getenv = func(string) string { return "" }
	}
	srv, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	})
	return srv
}

// A new sandbox has no Claude login. Its first turn must already go through
// the pool of the daemon that created it.
func TestSandboxUsesHubAccountPool(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"account": r.Header.Get("X-Api-Key")})
	}))
	defer upstream.Close()

	boxDir := t.TempDir()
	box := startPoolServer(t, ctx, server.Config{DataDir: boxDir})
	hubDir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: hubDir, DisableKeychain: true, DisableEnv: true})
	hub := startPoolServer(t, ctx, server.Config{
		DataDir:         hubDir,
		Sandboxes:       sandbox.NewRegistry(secrets, newMockSandboxAdapter(t, protocol.SandboxProviderBoat, box)),
		NovadBinaryPath: stubNovadBinary(t),
		AccountPool:     accountpool.ServiceOptions{Client: upstream.Client()},
	})
	seedMockBoatOAuth(t, secrets, "boat_pool_relay_1234")
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	base := upstream.URL
	if _, err := cli.PoolConfigSet(ctx, protocol.PoolConfigUpdate{AnthropicUpstreamBaseURL: &base}); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.PoolAccountAdd(ctx, protocol.PoolAccountAddParams{
		Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: "sk-hub", Label: "hub",
	}); err != nil {
		t.Fatal(err)
	}

	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "box"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", created, err)
	}

	env, _, sig, routed := box.AccountPool().SessionRouting(ctx, "claude", "thread-1", box.HostID(), box.URL())
	if !routed {
		t.Fatalf("sandbox session is not pooled right after create: sig=%q", sig)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, env["ANTHROPIC_BASE_URL"]+"/v1/messages", strings.NewReader(`{"model":"claude-opus-5"}`))
	req.Header.Set("Authorization", "Bearer "+env["ANTHROPIC_AUTH_TOKEN"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Account string `json:"account"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != http.StatusOK || out.Account != "sk-hub" {
		t.Fatalf("status=%d account=%q", resp.StatusCode, out.Account)
	}
	if left, _ := filepath.Glob(filepath.Join(boxDir, "account-pool", "secrets", "account-*")); len(left) != 0 {
		t.Fatalf("account credentials must stay on the hub, found %v", left)
	}

	// Disconnecting must not hang on the relay.
	started := time.Now()
	if _, err := cli.HostDisconnect(ctx, created.Host.ID); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("disconnect took %s", took)
	}
}

func TestPoolRelayRequiresFullScope(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	srv := startPoolServer(t, ctx, server.Config{})
	httpClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	for token, want := range map[string]int{"": http.StatusUnauthorized, "nope": http.StatusUnauthorized, srv.Tokens().Agent: http.StatusForbidden} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL()+accountpool.RelayPath, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("status = %d, want %d", resp.StatusCode, want)
		}
	}
}

// An agent in a sandbox asks its model something while the hub is away. The hub
// comes back, finds it at work, and answers. It leaves idle sandboxes alone, and
// those that the user disconnects.
func TestRestartedHubServesSandboxesThatWork(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("X-Api-Key")))
	}))
	defer upstream.Close()
	for _, id := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker} {
		for _, works := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, works: %v", id, works), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				box := startPoolServer(t, ctx, server.Config{Registry: provider.NewRegistry(provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true}))})
				hubDir := t.TempDir()
				secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: hubDir, DisableKeychain: true, DisableEnv: true})
				adapter := newMockSandboxAdapter(t, id, box)
				startHub := func() (*server.Server, *client.Client) {
					hub := startPoolServer(t, ctx, server.Config{
						DataDir: hubDir, Sandboxes: sandbox.NewRegistry(secrets, adapter), NovadBinaryPath: stubNovadBinary(t),
						AccountPool: accountpool.ServiceOptions{Client: upstream.Client()}, SandboxIdleCheckInterval: time.Hour,
					})
					return hub, newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
				}
				hub, cli := startHub()
				if id == protocol.SandboxProviderBoat {
					seedMockBoatOAuth(t, secrets, "boat_hub_restart")
				} else if err := secrets.Set(id, map[string]string{sandbox.CredAPIKey: "key_1234"}); err != nil {
					t.Fatal(err)
				}
				if _, err := cli.PoolConfigSet(ctx, protocol.PoolConfigUpdate{AnthropicUpstreamBaseURL: &upstream.URL}); err != nil {
					t.Fatal(err)
				}
				if _, err := cli.PoolAccountAdd(ctx, protocol.PoolAccountAddParams{
					Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: "sk-hub", Label: "hub",
				}); err != nil {
					t.Fatal(err)
				}
				created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: id, Name: "box"})
				if err != nil || created.Host == nil {
					t.Fatalf("SandboxCreate: %+v, %v", created, err)
				}
				env, _, _, routed := box.AccountPool().SessionRouting(ctx, "claude", "thread-1", box.HostID(), box.URL())
				if !routed {
					t.Fatal("the sandbox doesn't use the pool")
				}
				th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: created.Host.ID, WorktreeMode: "scratch", Title: "work", ProviderID: "mock", ModelID: "mock-model"})
				if err != nil {
					t.Fatal(err)
				}
				if works {
					if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
						t.Fatal(err)
					}
					eventually(t, 20*time.Second, func() bool {
						return box.Engine().ActiveRunCount() == 1
					}, "the run did not start")
				}

				_ = cli.Close()
				if err := hub.Shutdown(ctx); err != nil {
					t.Fatal(err)
				}
				eventually(t, 20*time.Second, func() bool { return !box.AccountPool().RelayAttached() }, "the sandbox still has its hub")
				answer := make(chan string, 1)
				asking, stopAsking := context.WithCancel(ctx)
				defer stopAsking()
				go func() {
					req, _ := http.NewRequestWithContext(asking, http.MethodPost, env["ANTHROPIC_BASE_URL"]+"/v1/messages", strings.NewReader(`{"model":"claude-opus-5"}`))
					req.Header.Set("Authorization", "Bearer "+env["ANTHROPIC_AUTH_TOKEN"])
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						answer <- err.Error()
						return
					}
					defer resp.Body.Close()
					raw, _ := io.ReadAll(resp.Body)
					answer <- fmt.Sprint(resp.StatusCode, " ", string(raw))
				}()

				hub, cli = startHub()
				hub.MeetSandboxesForTest(ctx)
				if !works {
					if hub.Hosts().ConnectedPeerClient(created.Host.ID) != nil {
						t.Error("the hub connected to an idle sandbox")
					}
					return
				}
				select {
				case got := <-answer:
					if got != "200 sk-hub" {
						t.Errorf("the model said %q", got)
					}
				case <-time.After(20 * time.Second):
					t.Fatal("the hub is back, but the request still waits")
				}
				if box.Engine().ActiveRunCount() != 1 {
					t.Error("the run is gone")
				}

				if _, err := cli.HostDisconnect(ctx, created.Host.ID); err != nil {
					t.Fatal(err)
				}
				hub.MeetSandboxesForTest(ctx)
				if hub.Hosts().ConnectedPeerClient(created.Host.ID) != nil {
					t.Error("the hub connected to a sandbox that the user disconnected")
				}
			})
		}
	}
}

// slowBoat reaches its sandboxes through proxies that can hold WebSockets.
type slowBoat struct {
	*gatedBoat
	proxies *sync.Map // address of a sandbox to that of the proxy before it
	before  func(sandboxID string, next http.Handler) http.Handler
	omitted *atomic.Value // ID of a sandbox that isn't listed
}

func (a slowBoat) List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error) {
	all, err := a.gatedBoat.List(ctx, creds)
	return slices.DeleteFunc(all, func(sb protocol.SandboxInstance) bool { return sb.ID == a.omitted.Load() }), err
}

func (a slowBoat) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (sandbox.EndpointInfo, error) {
	ep, err := a.gatedBoat.Endpoint(ctx, creds, id, port)
	if err != nil {
		return ep, err
	}
	target, err := url.Parse(ep.HTTPURL)
	if err != nil {
		return ep, err
	}
	proxy, ok := a.proxies.Load(target.Host)
	if !ok {
		srv := httptest.NewServer(a.before(id, httputil.NewSingleHostReverseProxy(target)))
		if proxy, ok = a.proxies.LoadOrStore(target.Host, srv); ok {
			srv.Close()
		}
	}
	own, via := target.Host, strings.TrimPrefix(proxy.(*httptest.Server).URL, "http://")
	ep.HTTPURL, ep.WSURL = strings.Replace(ep.HTTPURL, own, via, 1), strings.Replace(ep.WSURL, own, via, 1)
	return ep, nil
}

// Sandboxes that don't answer must not keep a restarted hub from the next one,
// nor from giving machines that work their time.
func TestRestartedHubConnectsSandboxesSideBySide(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var hold, gaveUp atomic.Bool
	held, letGo := make(chan string, 16), make(chan struct{})
	adapter := slowBoat{&gatedBoat{mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, nil)}, new(sync.Map), func(id string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hold.Load() && r.Header.Get("Upgrade") != "" {
				held <- id
				select {
				case <-letGo:
				case <-r.Context().Done():
					gaveUp.Store(true)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}, new(atomic.Value)}
	t.Cleanup(func() {
		adapter.proxies.Range(func(_, srv any) bool { srv.(*httptest.Server).Close(); return true })
	})
	hubDir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: hubDir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, secrets, "boat_side_by_side")
	startHub := func(pass time.Duration) *server.Server {
		return startPoolServer(t, ctx, server.Config{DataDir: hubDir, Sandboxes: sandbox.NewRegistry(secrets, adapter), NovadBinaryPath: stubNovadBinary(t), SandboxIdleCheckInterval: pass})
	}
	hub := startHub(time.Hour)
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	var hostIDs []string
	var first string
	for range 2 {
		box := startPoolServer(t, ctx, server.Config{Registry: provider.NewRegistry(provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true}))})
		adapter.targetServers = []*server.Server{box}
		created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "box"})
		if err != nil || created.Host == nil {
			t.Fatalf("SandboxCreate: %+v, %v", created, err)
		}
		first = cmp.Or(first, created.Sandbox.ID)
		hostIDs = append(hostIDs, created.Host.ID)
		th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: created.Host.ID, WorktreeMode: "scratch", Title: "work", ProviderID: "mock", ModelID: "mock-model"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, func() bool { return box.Engine().ActiveRunCount() == 1 }, "the run did not start")
	}
	_ = cli.Close()
	if err := hub.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	hold.Store(true)
	hub = startHub(20 * time.Millisecond)
	waiting := map[string]bool{}
	for len(waiting) < 2 {
		select {
		case id := <-held:
			waiting[id] = true
		case <-time.After(10 * time.Second): // Less than one attempt takes.
			t.Fatalf("the hub waits for %d of 2 sandboxes", len(waiting))
		}
	}
	renewals := adapter.keepAlives.Load()
	eventually(t, 10*time.Second, func() bool { return adapter.keepAlives.Load() >= renewals+4 }, "no renewals while sandboxes stall")
	// Boat's list may miss one of them, and the hub then wants to look at it.
	adapter.omitted.Store(first)
	renewals = adapter.keepAlives.Load()
	eventually(t, 10*time.Second, func() bool { return adapter.keepAlives.Load() >= renewals+6 }, "no renewals while a sandbox that stalls isn't listed")
	if gaveUp.Load() {
		t.Error("the renewals waited until the hub gave up on a sandbox")
	}
	close(letGo)
	for _, id := range hostIDs {
		eventually(t, 20*time.Second, func() bool { return hub.Hosts().ConnectedPeerClient(id) != nil }, id+" isn't connected")
	}
}

// A second novad, as one with a copy of the hub's data, finds the place taken.
// Its machine list says why, until the first hub stops.
func TestSecondHubIsRefusedAndSaysWhy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	box := startPoolServer(t, ctx, server.Config{})
	connect := func(version string) (*server.Server, func() string) {
		hub := startPoolServer(t, ctx, server.Config{Version: version})
		host, err := hub.Hosts().AddHost(ctx, protocol.HostAddParams{
			ID: box.HostID(), Name: "box", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportDirect,
			HTTPURL: box.URL(), WSURL: box.WSURL(), Token: box.Tokens().Full,
		})
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		if _, err := hub.Hosts().Connect(ctx, host.ID); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(started); took > 4*time.Second {
			t.Errorf("connecting took %s", took)
		}
		return hub, func() string {
			h, err := hub.Hosts().GetHost(ctx, protocol.HostGetParams{ID: host.ID})
			if err != nil || h.Status != protocol.HostStatusOnline {
				t.Fatalf("host %+v, %v", h, err)
			}
			return h.LastError
		}
	}
	first, problem := connect("0.1.1")
	eventually(t, 5*time.Second, box.AccountPool().RelayAttached, "the first hub isn't connected")
	if text := problem(); text != "" {
		t.Errorf("the first hub says %q", text)
	}
	_, problem = connect("0.1.2")
	text := problem()
	if !strings.Contains(text, "Another Nova is connected as this machine's hub since ") || !strings.Contains(text, "0.1.1") || strings.Contains(text, box.Tokens().Full) || strings.Contains(text, "://") {
		t.Errorf("the second hub says %q", text)
	}
	if hub, _ := box.AccountPool().RelayHub(); hub.Version != "0.1.1" {
		t.Errorf("the hub is %s", hub)
	}
	if err := first.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, 30*time.Second, func() bool {
		hub, ok := box.AccountPool().RelayHub()
		return ok && hub.Version == "0.1.2" && problem() == ""
	}, "the second hub didn't take over")
}

// A pooled turn keeps running when the parent setting changes. Only the
// conversation that actually used both pools should hear about it.
func TestPoolSwitchInChat(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := t.Context()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get("X-Api-Key"))
	}))
	t.Cleanup(upstream.Close)
	add := func(s *server.Server, key string) string {
		t.Helper()
		if _, err := s.AccountPool().UpdateConfig(ctx, protocol.PoolConfigUpdate{AnthropicUpstreamBaseURL: &upstream.URL}); err != nil {
			t.Fatal(err)
		}
		a, err := s.AccountPool().AddAccount(ctx, protocol.PoolAccountAddParams{
			Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: key, Label: key,
		})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	parent := startPoolServer(t, ctx, server.Config{})
	add(parent, "sk-parent")
	env, _, _, _ := parent.AccountPool().SessionRouting(ctx, "claude", "outer", parent.HostID(), parent.URL())
	agent := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	agent.SetDriverID("claude")
	child := startPoolServer(t, ctx, server.Config{
		Registry:    provider.NewRegistry(agent),
		AccountPool: accountpool.ServiceOptions{Getenv: func(k string) string { return env[k] }},
	})
	first := add(child, "sk-first")
	add(child, "sk-next")

	cli := newConnectedClient(t, child, child.Tokens().Full, protocol.ScopeFull)
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Chat", ProviderID: "claude", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "work"})
	if err != nil || sent.Run == nil {
		t.Fatalf("send = %+v, %v", sent, err)
	}
	waitFor(t, func() bool {
		s := agent.Sessions()
		return len(s) == 1 && len(s[0].SentTurns()) == 1
	}, "the turn did not start")
	session := agent.Sessions()[0]
	route := session.Request().Env
	send := func(id, want string) {
		t.Helper()
		body := fmt.Sprintf(`{"metadata":{"user_id":%q}}`, `{"session_id":"`+id+`"}`)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, route["ANTHROPIC_BASE_URL"]+"/v1/messages", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+route["ANTHROPIC_AUTH_TOKEN"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || string(raw) != want {
			t.Fatalf("served by %q, status %d, %v", raw, resp.StatusCode, err)
		}
	}
	mode := func(m protocol.PoolParentMode) {
		t.Helper()
		if _, err := child.AccountPool().UpdateConfig(ctx, protocol.PoolConfigUpdate{ParentMode: &m}); err != nil {
			t.Fatal(err)
		}
	}
	id := session.ProviderSessionID()
	send(id, "sk-parent")
	send("other", "sk-parent")
	mode(protocol.PoolParentIsolate)
	send("other", "sk-first")
	send(id, "sk-first")
	if _, err := child.AccountPool().DisableAccount(ctx, first); err != nil {
		t.Fatal(err)
	}
	send(id, "sk-next")
	for range 4 {
		mode(protocol.PoolParentProxy)
		send(id, "sk-parent")
		mode(protocol.PoolParentIsolate)
		send(id, "sk-next")
	}
	mode(protocol.PoolParentProxy)
	send(id, "sk-parent")

	page, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	for _, m := range page.Messages {
		if protocol.IsNotice(m) {
			if m.RunID != sent.Run.ID {
				t.Errorf("notice on run %q, want %q", m.RunID, sent.Run.ID)
			}
			notices = append(notices, m.Text)
		}
	}
	want := []string{
		"Account sharing is off. This chat continues with this machine's own accounts.",
		"Shared accounts are available. This chat now uses them.",
	}
	if !slices.Equal(notices, want) || !child.Engine().HasActiveRun(th.ID) {
		t.Fatalf("expected a switch and return in the running chat, got %q", notices)
	}
}
