package accountpool

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

const relayHost = "sandbox-1"

func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

// connectRelay lends owner's pool to child and returns a func that drops the
// connection and waits for both ends to finish.
func connectRelay(t *testing.T, owner, child *fixture) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	near, far := tcpPair(t)
	attached := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { _ = owner.svc.ServeRelay(ctx, near, relayHost, func() { close(attached) }) })
	wg.Go(func() { _ = child.svc.AttachRelay(ctx, far) })
	select {
	case <-attached:
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not attach")
	}
	drop := func() {
		cancel()
		wg.Wait()
	}
	t.Cleanup(drop)
	return drop
}

func newRelayChild(t *testing.T) *fixture {
	t.Helper()
	return newFixture(t, func(http.ResponseWriter, *http.Request, string) {
		t.Error("child must not call an upstream itself")
	}, nil)
}

func TestRelayServesChildFromOwnersPool(t *testing.T) {
	var mu sync.Mutex
	var leaked []string
	owner := newFixture(t, func(w http.ResponseWriter, r *http.Request, key string) {
		mu.Lock()
		if v := r.Header.Get(HubTokenHeader); v != "" {
			leaked = append(leaked, v)
		}
		mu.Unlock()
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	child := newRelayChild(t)

	if _, _, sig, routed := child.svc.SessionRouting(child.ctx, "claude", "t", testHost, child.hub.URL); routed || sig != "direct" {
		t.Fatalf("before the relay: sig=%q routed=%v", sig, routed)
	}
	owner.addAccounts(protocol.PoolProviderClaude, "sk-owner")
	connectRelay(t, owner, child)

	env, _, sig, routed := child.svc.SessionRouting(child.ctx, "claude", "t", testHost, child.hub.URL)
	if !routed || !strings.HasPrefix(sig, "pooled:claude:") || env[envAnthropicBaseURL] != child.hub.URL+RoutePrefix || env[envAnthropicToken] != child.token {
		t.Fatalf("with the relay: env=%v sig=%q routed=%v", env, sig, routed)
	}
	if child.svc.CanServe(child.ctx, protocol.PoolProviderCodex) {
		t.Fatal("codex has no account on the owner")
	}

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if got := child.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil); got != "sk-owner" {
				t.Errorf("served by %q", got)
			}
		})
	}
	wg.Wait()
	if len(leaked) != 0 {
		t.Fatal("hub tokens must not reach the model provider")
	}

	accounts, err := owner.svc.ListAccounts(owner.ctx)
	if err != nil || accounts[0].LastUsedHostID != relayHost {
		t.Fatalf("usage must be attributed to the sandbox: %+v, %v", accounts, err)
	}
	st, err := child.svc.Status(child.ctx)
	if err != nil || st.Parent == nil || !st.Parent.Availability.Claude {
		t.Fatalf("child status parent = %+v, %v", st.Parent, err)
	}
}

func TestRelayPicksUpAccountsAddedAfterAttach(t *testing.T) {
	owner := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	child := newRelayChild(t)
	connectRelay(t, owner, child)
	if child.svc.CanServe(child.ctx, protocol.PoolProviderClaude) {
		t.Fatal("an empty pool cannot serve")
	}
	owner.addAccounts(protocol.PoolProviderClaude, "sk-late")
	child.now.Add(relayAvailTTLMS)
	if got := child.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil); got != "sk-late" {
		t.Fatalf("served by %q", got)
	}
}

func TestRelayCarriesLargeRequests(t *testing.T) {
	const size = 8 << 20
	owner := newFixture(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		n, _ := io.Copy(io.Discard, r.Body)
		writeJSON(w, 200, nil, map[string]string{"account": strconv.FormatInt(n, 10)})
	}, nil)
	child := newRelayChild(t)
	owner.addAccounts(protocol.PoolProviderClaude, "sk-owner")
	connectRelay(t, owner, child)
	body := `{"model":"claude-fable-5","pad":"` + strings.Repeat("x", size) + `"}`
	if got := child.sendOK(protocol.PoolProviderClaude, body, nil); got != strconv.Itoa(len(body)) {
		t.Fatalf("upstream read %s bytes, want %d", got, len(body))
	}
}

func TestRelayStreamsWithoutBuffering(t *testing.T) {
	release := make(chan struct{})
	owner := newFixture(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: one\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "event: two\n\n")
	}, nil)
	child := newRelayChild(t)
	owner.addAccounts(protocol.PoolProviderClaude, "sk-owner")
	connectRelay(t, owner, child)

	resp := child.post(protocol.PoolProviderClaude, claudeBody("s"), nil)
	defer resp.Body.Close()
	first := make([]byte, len("event: one\n\n"))
	_, err := io.ReadFull(resp.Body, first)
	close(release)
	if err != nil || string(first) != "event: one\n\n" {
		t.Fatalf("first event = %q, %v", first, err)
	}
	if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != "event: two\n\n" {
		t.Fatalf("rest = %q, %v", rest, err)
	}
}

func TestRelayDropKeepsRoutingAndRecovers(t *testing.T) {
	owner := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	child := newRelayChild(t)
	owner.addAccounts(protocol.PoolProviderClaude, "sk-owner")
	drop := connectRelay(t, owner, child)
	child.svc.CanServe(child.ctx, protocol.PoolProviderClaude)
	drop()

	child.now.Add(10 * relayAvailTTLMS)
	if _, _, sig, routed := child.svc.SessionRouting(child.ctx, "claude", "t", testHost, child.hub.URL); !routed {
		t.Fatalf("a dropped relay must not fall back to a missing login: sig=%q", sig)
	}

	child.svc.relay.wait = 50 * time.Millisecond
	resp := child.post(protocol.PoolProviderClaude, claudeBody("s"), nil)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(raw), "lost its connection") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}

	child.svc.relay.wait = 10 * time.Second
	served := make(chan string, 1)
	go func() { served <- child.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil) }()
	time.Sleep(50 * time.Millisecond)
	connectRelay(t, owner, child)
	select {
	case got := <-served:
		if got != "sk-owner" {
			t.Fatalf("served by %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a waiting request must resume once the relay is back")
	}
}

func TestRelayIsolateModeKeepsChildOnItsOwnAccounts(t *testing.T) {
	owner := newFixture(t, func(http.ResponseWriter, *http.Request, string) {
		t.Error("an isolated child must not use the owner's pool")
	}, nil)
	child := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	owner.addAccounts(protocol.PoolProviderClaude, "sk-owner")
	connectRelay(t, owner, child)
	mode := protocol.PoolParentIsolate
	if _, err := child.svc.UpdateConfig(child.ctx, protocol.PoolConfigUpdate{ParentMode: &mode}); err != nil {
		t.Fatal(err)
	}
	if child.svc.CanServe(child.ctx, protocol.PoolProviderClaude) {
		t.Fatal("isolated child has no accounts yet")
	}
	child.addAccounts(protocol.PoolProviderClaude, "sk-child")
	if got := child.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil); got != "sk-child" {
		t.Fatalf("served by %q", got)
	}
}

// Additional relay paths reach the hub's handler; a hub without one, such as an
// older version, answers not found.
func TestRelayHandler(t *testing.T) {
	const url = RelayBaseURL + "/api/other/login"
	for _, handles := range []bool{false, true} {
		owner, child := newFixture(t, echoAccount, nil), newRelayChild(t)
		if resp, err := child.svc.RelayClient(0).Get(url); err == nil {
			resp.Body.Close()
			t.Fatal("a request without a hub succeeded")
		}
		if handles {
			owner.svc.SetRelayHandler("/api/other/", func(w http.ResponseWriter, _ *http.Request, hostID string) {
				_, _ = io.WriteString(w, hostID)
			})
			// Another prefix leaves the first one alone.
			owner.svc.SetRelayHandler("/api/more/", func(w http.ResponseWriter, _ *http.Request, _ string) {
				_, _ = io.WriteString(w, "more")
			})
		}
		connectRelay(t, owner, child)
		resp, err := child.svc.RelayClient(0).Get(url)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if handles && (resp.StatusCode != http.StatusOK || string(body) != relayHost) {
			t.Errorf("with a handler: %d %q", resp.StatusCode, body)
		}
		if handles {
			resp, err := child.svc.RelayClient(0).Get(RelayBaseURL + "/api/more/x")
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(body) != "more" {
				t.Errorf("second handler: %d %q", resp.StatusCode, body)
			}
		}
		if !handles && resp.StatusCode != http.StatusNotFound {
			t.Errorf("without a handler: %d, want 404", resp.StatusCode)
		}
	}
}

// The CLI session on a borrowing daemon and the owner's own login must be
// recognized as one account, and another pooled account must not.
func TestRelayNamesTheAccountThatServedASession(t *testing.T) {
	owner := newFixture(t, echoAccount, nil)
	child := newRelayChild(t)
	add := func(token, email string) {
		t.Helper()
		if _, err := owner.svc.insertAccount(owner.ctx, protocol.PoolAccount{
			Provider: protocol.PoolProviderCodex, Kind: protocol.PoolAccountKindOAuth, Label: email, Email: email, CodexAccountID: "workspace-1",
		}, AccountSecret{Kind: protocol.PoolAccountKindOAuth, AccessToken: token, RefreshToken: "r", ExpiresAt: i64(owner.now.Load() + 24*60*60*1000)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	add("first", "Dev@example.com")
	add("second", "other@example.com")
	owner.setRoutingMode(protocol.PoolRoutingLoadBalance)
	connectRelay(t, owner, child)

	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"dev@example.com"}`))
	login := map[string]string{
		"first":  CodexLoginKey([]byte(`{"tokens":{"account_id":"workspace-1","id_token":"h.` + claims + `.s"}}`)),
		"second": codexAccountKey("workspace-1", "other@example.com"),
	}
	if login["first"] == "" || login["first"] == login["second"] {
		t.Fatalf("login keys = %v", login)
	}
	served := map[string]bool{}
	for _, session := range []string{"one", "two"} {
		by := child.sendTurn(protocol.PoolProviderCodex, session, "")
		served[by] = true
		if got := child.svc.ServedAccountKey("codex", session); got != login[by] {
			t.Errorf("session %s was served by %s, but its account is %q, want %q", session, by, got, login[by])
		}
		// The owner's own sessions go through the same hub.
		by = owner.sendTurn(protocol.PoolProviderCodex, session, "")
		served[by] = true
		if got := owner.svc.ServedAccountKey("codex", session); got != login[by] {
			t.Errorf("owner session %s was served by %s, but its account is %q, want %q", session, by, got, login[by])
		}
	}
	if len(served) != 2 {
		t.Fatalf("load balancing should use both accounts, used %v", served)
	}
	if got := child.svc.ServedAccountKey("codex", "unseen"); got != "" {
		t.Errorf("an unseen session has account %q", got)
	}
}

// A session refused on its first turn, or by another account than before, must
// credit the usage in the pool's limit error to the account it belongs to.
func TestRelayNamesTheAccountOfALimitError(t *testing.T) {
	up := newCodexLimits()
	owner := newFixture(t, up.serve, nil)
	child := newRelayChild(t)
	first := owner.addAccounts(protocol.PoolProviderCodex, "first")[0]
	connectRelay(t, owner, child)
	child.sendTurn(protocol.PoolProviderCodex, "old", "")
	if _, err := owner.svc.DisableAccount(owner.ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	second := owner.addAccounts(protocol.PoolProviderCodex, "second")[0]
	up.set(up.full, "second", true)
	for _, session := range []string{"new", "old"} {
		resp := child.post(protocol.PoolProviderCodex, "{}", map[string]string{"thread-id": session})
		resp.Body.Close()
		if resp.StatusCode != 429 || resp.Header.Get("x-codex-primary-used-percent") != "100" {
			t.Fatalf("status = %d, headers = %v", resp.StatusCode, resp.Header)
		}
		if got, want := child.svc.ServedAccountKey("codex", session), pooledAccountKey(second.PoolAccount, nil); got != want {
			t.Errorf("session %s: account %q, want the refused one %q", session, got, want)
		}
	}
}

func TestClaudeAccountKeys(t *testing.T) {
	login := ClaudeLoginKey([]byte(`{"oauthAccount":{"accountUuid":"u-1","organizationUuid":"o-1"}}`))
	a := protocol.PoolAccount{ID: "p-1", Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth, AccountUUID: "u-1"}
	org := func(id string) http.Header { return http.Header{"Anthropic-Organization-Id": {id}} }
	if login == "" || pooledAccountKey(a, org("o-1")) != login {
		t.Error("the pooled account and the login are the same account")
	}
	if pooledAccountKey(a, org("o-2")) == login {
		t.Error("another organization has its own limits")
	}
	if got := pooledAccountKey(a, http.Header{}); got == "" || got == login {
		t.Errorf("without an organization the pooled account keeps a key of its own, got %q", got)
	}
	if ClaudeLoginKey([]byte(`{}`)) != "" || CodexLoginKey([]byte(`{}`)) != "" {
		t.Error("no login has no key")
	}
}

// A daemon that stops doesn't wait for requests that wait for its hub. Claude
// Code drops a request that is silent for 304 seconds.
func TestStopEndsRequestsThatWaitForTheHub(t *testing.T) {
	if relayReattachWait > 280*time.Second {
		t.Errorf("a request may wait %s", relayReattachWait)
	}
	owner := newFixture(t, nil, nil)
	child := newRelayChild(t)
	child.svc.hub.drainTimeout = time.Minute
	owner.addAccounts(protocol.PoolProviderClaude, "sk-owner")
	drop := connectRelay(t, owner, child)
	child.svc.CanServe(child.ctx, protocol.PoolProviderClaude)
	drop()
	status := make(chan int, 1)
	go func() {
		resp := child.post(protocol.PoolProviderClaude, claudeBody("s"), nil)
		resp.Body.Close()
		status <- resp.StatusCode
	}()
	for {
		child.svc.hub.mu.Lock()
		waiting := child.svc.hub.inFlightTotalLocked()
		child.svc.hub.mu.Unlock()
		if waiting > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	began := time.Now()
	child.svc.Stop(child.ctx)
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the stop took %s", took)
	}
	if got := <-status; got != http.StatusBadGateway {
		t.Errorf("the request ended with %d", got)
	}
}

// Only so much waits for the hub. What is over that is told to come back later.
func TestRequestsThatWaitForTheHubAreLimited(t *testing.T) {
	owner := newFixture(t, func(w http.ResponseWriter, r *http.Request, key string) {
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	child := newRelayChild(t)
	owner.addAccounts(protocol.PoolProviderClaude, "sk-owner")
	drop := connectRelay(t, owner, child)
	child.svc.CanServe(child.ctx, protocol.PoolProviderClaude)
	relay := child.svc.relay
	body := claudeBody("s")
	relay.maxHeld = int64(len(body)) + 10
	big := body + strings.Repeat(" ", 1<<20)
	child.sendOK(protocol.PoolProviderClaude, big, nil) // With the hub there, nothing waits.
	drop()

	first := make(chan int, 1)
	go func() {
		resp := child.post(protocol.PoolProviderClaude, body, nil)
		resp.Body.Close()
		first <- resp.StatusCode
	}()
	for child.svc.hub.inFlightTotal() == 0 {
		time.Sleep(time.Millisecond)
	}
	for _, more := range []string{body, big} {
		resp := child.post(protocol.PoolProviderClaude, more, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
			t.Errorf("%d bytes more: %d, %v", len(more), resp.StatusCode, resp.Header)
		}
	}
	// It is refused before it takes the memory.
	tooBig := &heldBody{Reader: strings.NewReader(big), relay: relay}
	if raw, err := io.ReadAll(tooBig); !errors.Is(err, errRelayFull) || int64(len(raw)) > relay.maxHeld {
		t.Errorf("kept %d bytes: %v", len(raw), err)
	}
	tooBig.release()
	// The hub may also go after a body was read.
	relay.held.Add(100)
	req, _ := http.NewRequest(http.MethodPost, relayBaseURL, strings.NewReader("{}"))
	if _, err := relay.RoundTrip(req); !errors.Is(err, errRelayFull) {
		t.Errorf("a request that was read already: %v", err)
	}
	relay.held.Add(-100)

	// Requests for this daemon's own accounts don't wait for the hub.
	child.svc.hub.parentRoute = func(context.Context, protocol.PoolProvider) *ParentPool { return nil }
	resp := child.post(protocol.PoolProviderClaude, big, nil)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(raw), "Too many requests") {
		t.Errorf("a request for an account here: %d %s", resp.StatusCode, raw)
	}
	child.svc.hub.parentRoute = child.svc.parentFor

	connectRelay(t, owner, child)
	if got := <-first; got != http.StatusOK {
		t.Errorf("the request that waited: %d", got)
	}
	child.sendOK(protocol.PoolProviderClaude, body, nil)
	child.hub.Close() // Waits for the handlers.
	if n := relay.held.Load(); n != 0 {
		t.Errorf("%d bytes still count", n)
	}
}
