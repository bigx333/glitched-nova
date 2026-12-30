package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// tokenBox is a sandbox whose novad has the token that the hub's bootstrap gave
// it. Its provider's proxy can lose requests of a renewal, or their answers.
type tokenBox struct {
	*mockSandboxAdapter
	t     *testing.T
	dir   string
	proxy *httptest.Server
	lose  atomic.Value // such as "answer POST" or "request PUT"

	mu     sync.Mutex
	staged string
	novad  *server.Server
}

func newTokenBox(t *testing.T) *tokenBox {
	b := &tokenBox{mockSandboxAdapter: newMockSandboxAdapter(protocol.SandboxProviderBoat, nil), t: t, dir: t.TempDir()}
	b.lose.Store("nothing")
	b.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		novad := b.novad
		b.mu.Unlock()
		target, _ := url.Parse(novad.URL())
		forward := httputil.NewSingleHostReverseProxy(target)
		if lose := b.lose.Load().(string); r.URL.Path == "/api/remote-token" && strings.HasSuffix(lose, r.Method) {
			if strings.HasPrefix(lose, "answer") {
				forward.ServeHTTP(httptest.NewRecorder(), r)
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(b.proxy.Close)
	t.Cleanup(b.stop)
	return b
}

func (b *tokenBox) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.novad != nil {
		_ = b.novad.Shutdown(context.Background())
	}
}

func (b *tokenBox) file() string {
	tok, err := lifecycle.ReadToken(filepath.Join(b.dir, "remote-token"))
	if err != nil {
		b.t.Error(err)
	}
	return tok
}

// restart starts novad with the token of its file, as the launch command does.
func (b *tokenBox) restart() {
	b.stop()
	srv, err := server.New(server.Config{
		DataDir: b.dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()), DisableCLIUpdateChecker: true,
		Tokens: &lifecycle.TokenPair{Full: b.file(), Agent: "made-up-agent-token"}, RemoteToken: b.file(),
	})
	if err == nil {
		err = srv.Start(context.Background())
	}
	if err != nil {
		b.t.Error(err)
		return
	}
	b.mu.Lock()
	b.novad = srv
	b.mu.Unlock()
}

func (b *tokenBox) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if tok := params.Env[lifecycle.EnvRemoteToken]; tok != "" {
		b.staged = tok
	} else if strings.Contains(params.Command, `nohup "$NOVAD_BIN" daemon`) {
		if err := lifecycle.WriteRemoteToken(filepath.Join(b.dir, "remote-token"), b.staged); err != nil {
			return protocol.SandboxExecResult{}, err
		}
		b.restart()
	}
	return b.mockSandboxAdapter.Exec(ctx, creds, id, params)
}

func (b *tokenBox) Endpoint(context.Context, map[string]string, string, int) (sandbox.EndpointInfo, error) {
	return sandbox.EndpointInfo{Transport: sandbox.EndpointHTTPSProxy, HTTPURL: b.proxy.URL, WSURL: "ws" + strings.TrimPrefix(b.proxy.URL, "http") + "/ws"}, nil
}

func (b *tokenBox) accepts(token string) bool {
	req, _ := http.NewRequest(http.MethodPost, b.proxy.URL+"/api/ws-ticket", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

type tokenHub struct {
	t      *testing.T
	box    *tokenBox
	dir    string
	cli    *client.Client
	hostID string
	old    string
}

// newTokenHub has a sandbox from before tokens were kept out of commands.
func newTokenHub(t *testing.T) *tokenHub {
	t.Helper()
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)
	h := &tokenHub{t: t, box: newTokenBox(t), dir: t.TempDir()}
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: h.dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, secrets, "boat_renewal")
	hub := startGitEnvServer(t, server.Config{DataDir: h.dir, Sandboxes: sandbox.NewRegistry(secrets, h.box), NovadBinaryPath: stubNovadBinary(t)})
	h.cli = newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	created, err := h.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "old"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", created, err)
	}
	h.hostID = created.Host.ID
	h.reconnect()
	var state string
	if h.old, state = h.saved(); state != "done" || h.old != h.box.file() {
		t.Fatalf("a new sandbox needs no renewal, but its state is %q", state)
	}
	path := filepath.Join(h.dir, "host-secrets.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), `"renewal": "done"`, `"renewal": ""`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *tokenHub) saved() (token, state string) {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.dir, "host-secrets.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var all map[string]struct{ Token, Renewal string }
	if err := json.Unmarshal(raw, &all); err != nil {
		h.t.Fatal(err)
	}
	return all[h.hostID].Token, all[h.hostID].Renewal
}

func (h *tokenHub) reconnect() {
	h.t.Helper()
	if _, err := h.cli.HostDisconnect(h.t.Context(), h.hostID); err != nil {
		h.t.Fatal(err)
	}
	if host, err := h.cli.HostConnect(h.t.Context(), h.hostID); err != nil || host.Status != protocol.HostStatusOnline {
		h.t.Fatalf("the hub can't connect: %+v, %v", host, err)
	}
}

// renewed checks the end of every way: one new token, on both sides.
func (h *tokenHub) renewed() {
	h.t.Helper()
	token, state := h.saved()
	if state != "done" || token == h.old || token != h.box.file() || !h.box.accepts(token) {
		h.t.Errorf("not renewed: state %q, new %v, the same in the sandbox %v, accepted %v", state, token != h.old, token == h.box.file(), h.box.accepts(token))
	}
	if h.box.accepts(h.old) {
		h.t.Error("the sandbox still takes the old token")
	}
	h.box.restart()
	h.reconnect()
	if again, _ := h.saved(); again != token || !h.box.accepts(token) || h.box.accepts(h.old) {
		h.t.Error("the tokens changed over a restart of novad")
	}
}

func TestOldSandboxTokenIsRenewedOnce(t *testing.T) {
	h := newTokenHub(t)
	h.reconnect()
	h.renewed()
}

// The sandbox has the new token, but the hub doesn't know.
func TestTokenRenewalWhoseOfferIsNotAnswered(t *testing.T) {
	h := newTokenHub(t)
	h.box.lose.Store("answer POST")
	h.reconnect()
	if token, _ := h.saved(); token != h.old || !h.box.accepts(h.old) {
		t.Fatal("the old token has to go on")
	}
	h.box.restart()
	h.box.lose.Store("nothing")
	h.reconnect()
	h.renewed()
}

// novad starts again before it is told to drop the old token.
func TestTokenRenewalInterruptedByARestart(t *testing.T) {
	h := newTokenHub(t)
	h.box.lose.Store("request PUT")
	h.reconnect()
	token, state := h.saved()
	if state != "unconfirmed" || token == h.old || !h.box.accepts(token) || !h.box.accepts(h.old) || h.box.file() != h.old {
		t.Fatalf("both tokens have to work: state %q", state)
	}
	h.box.restart()
	h.box.lose.Store("nothing")
	h.reconnect()
	h.renewed()
}

// The sandbox dropped the old token, but the hub doesn't know.
func TestTokenRenewalWhoseEndIsNotAnswered(t *testing.T) {
	h := newTokenHub(t)
	h.box.lose.Store("answer PUT")
	h.reconnect()
	if token, state := h.saved(); state != "unconfirmed" || !h.box.accepts(token) || h.box.accepts(h.old) {
		t.Fatalf("state %q", state)
	}
	h.box.lose.Store("nothing")
	h.reconnect()
	h.renewed()
}
