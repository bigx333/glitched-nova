package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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
// it. Its launch command can get lost or arrive late, as it is detached. As on Boat,
// its processes go on after a stop and a start, also a novad that hangs.
type tokenBox struct {
	*mockSandboxAdapter
	t     *testing.T
	dir   string
	proxy *httptest.Server
	fail  atomic.Value // The proxy answers requests with this login with 502.

	handler      atomic.Pointer[http.Handler] // What the proxy does, see serve.
	proxyRefuses atomic.Bool            // It answers them with a 401 of its own instead.
	afterTicket  atomic.Pointer[func()] // Runs once, after an answer about a token.
	beforeDial   atomic.Pointer[func()] // Runs once, while the hub connects.
	other        atomic.Pointer[http.HandlerFunc] // It has novad's port.
	address      atomic.Pointer[string] // Where the provider says novad is now, if not at proxy.
	afterSetup   atomic.Pointer[func()] // Runs once, before the hub saves a setup that worked.
	works        atomic.Bool            // novad says that it has a run.
	old          atomic.Bool            // novad is too old to prove that it knows its login.
	answers      sync.Map               // Part of a command to what it prints.
	agent        *provider.MockAdapter  // of every novad there
	asked        atomic.Int32           // How often novad was asked how it is.
	hubBuild     atomic.Int32           // The build that a launch brings.
	build        atomic.Int32           // That of the novad that runs. One of another is replaced.
	hangs        atomic.Bool            // novad runs, and doesn't answer.
	silent       atomic.Bool            // It hangs before it listens.
	recovers     atomic.Int32           // After how many more questions it answers again, if set.
	boots        atomic.Int32           // How often it got a fresh machine.
	beforeStop   atomic.Pointer[func()] // Runs before a stop.
	failFresh    atomic.Bool            // The answer about a fresh machine gets lost.
	keepsMachine atomic.Bool            // The provider can't give it a fresh one.

	mu       sync.Mutex
	staged   string
	stagings int
	given    []string // The token of each launch.
	novad    *server.Server
	up       bool
	launch   func(run func()) // Replaces the launch of novad, if set.
}

// serve changes what the proxy does, also while requests come in.
func (b *tokenBox) serve(h http.Handler) { b.handler.Store(&h) }

func newTokenBox(t *testing.T) *tokenBox {
	b := &tokenBox{mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, nil), t: t, dir: t.TempDir(), agent: provider.NewMockAdapter()}
	b.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			b.asked.Add(1)
		}
		b.mu.Lock()
		novad := b.novad
		b.mu.Unlock()
		if b.hangs.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if other := b.other.Load(); other != nil {
			(*other)(w, r)
			return
		}
		if r.URL.Path == lifecycle.LoginProofPath && b.old.Load() {
			http.NotFound(w, r)
			return
		}
		login := r.Header.Get("Authorization")
		if asked := askedLogin(r); asked != "" {
			login = asked // It is about a login, though it doesn't have it.
			if fail, _ := b.fail.Load().(string); asked == lifecycle.LoginID(lifecycle.HashToken(strings.TrimPrefix(fail, "Bearer "))) {
				login = fail
			}
		}
		if login == b.fail.Load() {
			if b.proxyRefuses.Load() {
				http.Error(w, "Sign in to the provider", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/api/ws-ticket" && r.Header.Get("Authorization") == "" {
			http.Error(w, "Sign in to the provider", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/healthz" && b.works.Load() {
			resp, err := http.Get(novad.URL() + "/healthz")
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			var health protocol.HealthStatus
			_ = json.NewDecoder(resp.Body).Decode(&health)
			health.ActiveRuns = 1
			_ = json.NewEncoder(w).Encode(health)
			return
		}
		if before := b.beforeDial.Load(); before != nil && r.URL.Path == "/ws" && b.beforeDial.CompareAndSwap(before, nil) {
			(*before)()
		}
		target, _ := url.Parse(novad.URL())
		httputil.NewSingleHostReverseProxy(target).ServeHTTP(w, r)
		if after := b.afterTicket.Load(); after != nil && (r.URL.Path == "/api/ws-ticket" || r.URL.Path == lifecycle.LoginProofPath) && b.afterTicket.CompareAndSwap(after, nil) {
			(*after)()
		}
	}))
	b.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*b.handler.Load()).ServeHTTP(w, r) }))
	t.Cleanup(b.proxy.Close)
	t.Cleanup(b.stop)
	return b
}

// askedLogin returns the ID of the login that r wants a proof for, if it does.
func askedLogin(r *http.Request) string {
	if r.URL.Path != lifecycle.LoginProofPath {
		return ""
	}
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var q struct{ Login string }
	_ = json.Unmarshal(raw, &q)
	return q.Login
}

func (b *tokenBox) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.novad != nil {
		_ = b.novad.Shutdown(context.Background())
	}
	b.up = false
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
		DataDir: b.dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(b.agent), DisableCLIUpdateChecker: true,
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
	b.novad, b.up = srv, true
	b.mu.Unlock()
}

func (b *tokenBox) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if before := b.beforeStop.Load(); before != nil {
		(*before)()
	}
	return b.mockSandboxAdapter.Stop(ctx, creds, id)
}

// StartFresh is a start without the processes, for a sandbox that is stopped.
func (b *tokenBox) StartFresh(ctx context.Context, creds map[string]string, id string, _ int) (protocol.SandboxInstance, error) {
	if inst, err := b.Get(ctx, creds, id); err != nil || inst.State != sandbox.StateStopped {
		return inst, fmt.Errorf("a fresh machine for one that is %s: %w", inst.State, err)
	}
	if !b.keepsMachine.Load() {
		b.stop()
		b.hangs.Store(false)
		b.boots.Add(1)
	}
	inst, err := b.Start(ctx, creds, id)
	if err == nil && b.failFresh.Load() {
		err = errors.New("connection lost")
	}
	return inst, err
}

func (b *tokenBox) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if b.hangs.Load() {
		switch cmd := params.Command; {
		case strings.HasPrefix(cmd, "curl -q -fsS -m"):
			if b.recovers.Load() > 0 && b.recovers.Add(-1) == 0 {
				b.hangs.Store(false)
			}
			return protocol.SandboxExecResult{ExitCode: 28}, nil
		case strings.Contains(cmd, askPort) && b.silent.Load():
			return protocol.SandboxExecResult{Stdout: "nova-port:nobody\n"}, nil
		case strings.Contains(cmd, `nohup "$NOVAD_BIN" daemon`):
			return protocol.SandboxExecResult{}, nil
		case strings.Contains(cmd, ".result"): // see takeOver in cmd/novad
			return protocol.SandboxExecResult{Stdout: "failed: Nova on this sandbox is running but doesn't answer. Stop and start the sandbox to restart it."}, nil
		}
	}
	switch cmd := params.Command; {
	case strings.HasSuffix(cmd, "/boot_id"):
		return protocol.SandboxExecResult{Stdout: fmt.Sprintf("boot-%d\n", b.boots.Load())}, nil
	case strings.Contains(cmd, "echo runs"):
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.up {
			return protocol.SandboxExecResult{Stdout: "runs\n"}, nil
		}
		return protocol.SandboxExecResult{Stdout: "none\n"}, nil
	}
	b.mu.Lock()
	if tok := params.Env[lifecycle.EnvRemoteToken]; tok != "" {
		b.staged = tok
		b.stagings++
	}
	token, launch := b.staged, b.launch
	// A novad of this build that runs with this token is kept, as in cmd/novad's takeOver.
	isLaunch := strings.Contains(params.Command, `nohup "$NOVAD_BIN" daemon`) && !(b.up && b.file() == token && b.build.Load() == b.hubBuild.Load())
	if isLaunch {
		b.given = append(b.given, token)
	}
	b.mu.Unlock()
	if isLaunch {
		run := func() {
			b.old.Store(false) // The hub brings its own.
			b.build.Store(b.hubBuild.Load())
			b.setToken(token)
		}
		if launch != nil {
			launch(run)
		} else {
			run()
		}
	}
	answer := ""
	b.answers.Range(func(part, prints any) bool {
		if strings.Contains(params.Command, part.(string)) {
			answer = prints.(string)
		}
		return answer == ""
	})
	if strings.HasSuffix(params.Command, "/host-id") {
		if f := b.afterSetup.Swap(nil); f != nil {
			(*f)()
		}
		id, err := os.ReadFile(filepath.Join(b.dir, "host-id"))
		return protocol.SandboxExecResult{Stdout: string(id)}, err
	}
	if answer == "" && strings.HasPrefix(params.Command, "curl -q -fsS -m") {
		b.mu.Lock()
		novad, up := b.novad, b.up
		b.mu.Unlock()
		if !up {
			return protocol.SandboxExecResult{ExitCode: 7}, nil
		}
		resp, err := http.Get(novad.URL() + "/healthz")
		if err != nil {
			return protocol.SandboxExecResult{ExitCode: 7}, nil
		}
		defer resp.Body.Close()
		health, err := io.ReadAll(resp.Body)
		return protocol.SandboxExecResult{Stdout: string(health)}, err
	}
	if answer == "" && strings.Contains(params.Command, askPort) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if answer = "nova-port:nobody\n"; b.up {
			answer = "nova-port:novad\n"
		}
	}
	if answer != "" {
		return protocol.SandboxExecResult{Stdout: answer}, nil
	}
	return b.mockSandboxAdapter.Exec(ctx, creds, id, params)
}

func (b *tokenBox) onLaunch(f func(run func())) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.launch = f
}

func (b *tokenBox) bootstraps() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stagings
}

func (b *tokenBox) launches() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.given)
}

// setToken starts novad with another token.
func (b *tokenBox) setToken(token string) {
	if err := lifecycle.WriteRemoteToken(filepath.Join(b.dir, "remote-token"), token); err != nil {
		b.t.Error(err)
	}
	b.restart()
}

func (b *tokenBox) Endpoint(context.Context, map[string]string, string, int) (sandbox.EndpointInfo, error) {
	at := b.proxy.URL
	if now := b.address.Load(); now != nil {
		at = *now
	}
	return sandbox.EndpointInfo{Transport: sandbox.EndpointHTTPSProxy, HTTPURL: at, WSURL: "ws" + strings.TrimPrefix(at, "http") + "/ws"}, nil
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

type savedToken struct {
	Token   string `json:"token"`
	Next    string `json:"next,omitempty"`
	Renewed bool   `json:"renewed,omitempty"`
}

type tokenHub struct {
	t      *testing.T
	box    *tokenBox
	hub    *server.Server
	path   string
	cli    *client.Client
	hostID string
	id     string
	old    string
}

// newTokenHub has a running sandbox from before tokens were kept out of commands.
func newTokenHub(t *testing.T) *tokenHub {
	t.Helper()
	t.Cleanup(server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond))
	t.Cleanup(server.SetHungNovadPatienceForTest(200*time.Millisecond, 10*time.Millisecond))
	timeout, poll := sandbox.BootstrapHealthTimeout, sandbox.BootstrapPollInterval
	sandbox.BootstrapHealthTimeout, sandbox.BootstrapPollInterval = time.Second, 20*time.Millisecond
	t.Cleanup(func() { sandbox.BootstrapHealthTimeout, sandbox.BootstrapPollInterval = timeout, poll })
	dir := t.TempDir()
	h := &tokenHub{t: t, box: newTokenBox(t), path: filepath.Join(dir, "host-secrets.json")}
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, secrets, "boat_renewal")
	hub := startGitEnvServer(t, server.Config{DataDir: dir, Sandboxes: sandbox.NewRegistry(secrets, h.box), NovadBinaryPath: stubNovadBinary(t)})
	h.hub = hub
	h.cli = newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	created, err := h.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "old"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", created, err)
	}
	h.hostID, h.id = created.Host.ID, created.Sandbox.ID
	if got := h.saved(); !got.Renewed || got.Next != "" || got.Token != h.box.file() {
		t.Fatal("a new sandbox needs no renewal")
	}
	h.old = h.box.file()
	h.save(savedToken{Token: h.old})
	return h
}

func (h *tokenHub) all() map[string]savedToken {
	h.t.Helper()
	raw, err := os.ReadFile(h.path)
	if err != nil {
		h.t.Fatal(err)
	}
	var all map[string]savedToken
	if err := json.Unmarshal(raw, &all); err != nil {
		h.t.Fatal(err)
	}
	return all
}

func (h *tokenHub) saved() savedToken { return h.all()[h.hostID] }

// write replaces the hub's file. The hub notes the proof of a login there while it
// connects by itself, and must not bring back what it read before.
func (h *tokenHub) write(raw []byte) {
	h.t.Helper()
	var err error
	h.hub.WhileNoSecretsAreSavedForTest(func() { err = os.WriteFile(h.path, raw, 0o600) })
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *tokenHub) save(tok savedToken) {
	h.t.Helper()
	raw, _ := json.Marshal(map[string]savedToken{h.hostID: tok})
	h.write(raw)
}

func (h *tokenHub) disconnect() {
	h.t.Helper()
	if _, err := h.cli.HostDisconnect(h.t.Context(), h.hostID); err != nil {
		h.t.Fatal(err)
	}
}

func (h *tokenHub) reconnect() error {
	h.t.Helper()
	h.disconnect()
	_, err := h.cli.HostConnect(h.t.Context(), h.hostID)
	return err
}

func (h *tokenHub) start() error {
	_, err := h.cli.SandboxStart(h.t.Context(), protocol.SandboxActionParams{SandboxID: h.id})
	return err
}

func (h *tokenHub) sleep() {
	h.t.Helper()
	if _, err := h.cli.SandboxStop(h.t.Context(), protocol.SandboxActionParams{SandboxID: h.id}); err != nil {
		h.t.Fatal(err)
	}
}

// renewed checks the end of every way: one new token, on both sides.
func (h *tokenHub) renewed() {
	h.t.Helper()
	// If the connection was open when novad was replaced, it needs a moment.
	waitUntil(h.t, "the renewal", func() bool { return h.saved().Next == "" })
	got := h.saved()
	if !got.Renewed || got.Next != "" || got.Token == h.old || !h.box.accepts(got.Token) {
		h.t.Errorf("not renewed: marked %v, pending %v, new %v, accepted %v", got.Renewed, got.Next != "", got.Token != h.old, h.box.accepts(got.Token))
	}
	if h.box.accepts(h.old) {
		h.t.Error("the sandbox still takes the old token")
	}
	if err := h.reconnect(); err != nil {
		h.t.Errorf("connect after the renewal: %v", err)
	}
}

func TestSandboxTokenIsRenewedOnceAtItsNextWake(t *testing.T) {
	h := newTokenHub(t)
	if err := h.reconnect(); err != nil {
		t.Fatal(err)
	}
	if h.saved() != (savedToken{Token: h.old}) || len(h.box.launches()) != 1 {
		t.Fatal("a running sandbox was set up again")
	}
	h.sleep()
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	h.renewed()
	token := h.saved().Token
	h.sleep()
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	h.renewed()
	if h.saved().Token != token {
		t.Error("the token was renewed twice")
	}
	// novad was running each time. Only the one with the old token was replaced.
	if n := len(h.box.launches()); n != 2 {
		t.Errorf("%d launches of novad, want 2", n)
	}
}

// The launch fails: once before it does anything, once after novad has started,
// where the hub only doesn't hear of it.
func TestSandboxTokenRenewalAfterAFailedStart(t *testing.T) {
	h := newTokenHub(t)
	h.sleep()
	h.box.onLaunch(func(func()) {})
	if h.start() == nil {
		t.Fatal("the start did not fail")
	}
	first := h.saved()
	if first.Token != h.old || first.Next == "" || first.Next != h.box.launches()[1] {
		t.Fatal("both tokens have to be saved")
	}
	h.box.onLaunch(func(run func()) { run(); h.box.fail.Store("Bearer " + first.Next) })
	if h.start() == nil {
		t.Fatal("the start did not fail")
	}
	if h.saved() != first || h.box.file() != first.Next {
		t.Fatal("the saved tokens changed")
	}
	h.box.fail.Store("nothing")
	h.box.onLaunch(nil)
	if err := h.reconnect(); err != nil {
		t.Fatal(err)
	}
	h.renewed()
	if h.saved().Token != first.Next {
		t.Error("the pending token was replaced by another")
	}
}

// The first of two parallel starts is held back between reading its token and
// launching novad. A launch from it that arrives after the renewal is done
// can't bring back the old token.
func TestSlowStartDoesNotBringBackTheOldToken(t *testing.T) {
	h := newTokenHub(t)
	held, release := make(chan struct{}), make(chan struct{})
	var late func()
	h.box.onLaunch(func(run func()) {
		h.box.onLaunch(nil)
		late = run
		close(held)
		<-release
	})
	h.box.stop() // So that both starts set up novad again.
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- h.start() }()
	<-held
	go func() { second <- h.start() }()
	h.box.restart()
	if err := h.reconnect(); err != nil {
		t.Errorf("connect during a start: %v", err)
	}
	if got := h.saved(); got.Token != h.old || got.Next == "" {
		t.Error("both tokens have to be saved while the start is held back")
	}
	h.box.stop()
	close(release)
	if err := <-first; err == nil {
		t.Error("the first start did not fail, although its launch is late")
	}
	if err := <-second; err != nil {
		t.Errorf("second start: %v", err)
	}
	h.renewed()
	late()
	h.renewed()
	if got := h.box.launches(); len(got) != 3 || got[1] != got[2] {
		t.Errorf("%d launches, or two different new tokens", len(got))
	}
}

func TestConnectWhileANewSandboxTokenIsPending(t *testing.T) {
	const next = "made-up-next-token"
	h := newTokenHub(t)
	pending := savedToken{Token: h.old, Next: next}
	h.save(pending)
	if err := h.reconnect(); err != nil || h.saved() != pending {
		t.Fatalf("a sandbox with the old token: %v, or the saved tokens changed", err)
	}

	h.box.setToken(next)
	h.box.fail.Store("Bearer " + next)
	if h.reconnect() == nil || h.saved() != pending {
		t.Fatal("an answer that says nothing about the token has to fail the connect and change nothing")
	}
	h.box.fail.Store("nothing")

	h.box.setToken("made-up-other-token")
	if err := h.reconnect(); err == nil || !strings.Contains(err.Error(), "sleep and wake") || h.saved() != pending {
		t.Fatalf("a sandbox that refuses both: %v, or the saved tokens changed", err)
	}
	h.sleep()
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	h.renewed()
	if h.saved().Token != next {
		t.Error("the pending token was replaced by another")
	}
}

// resumeOutside is a sleep and a resume that Nova only hears of later. The
// sandbox's novad survives them.
func (h *tokenHub) resumeOutside() {
	h.t.Helper()
	for _, change := range []func(context.Context, map[string]string, string) (protocol.SandboxInstance, error){h.box.Stop, h.box.Start} {
		if _, err := change(h.t.Context(), nil, h.id); err != nil {
			h.t.Fatal(err)
		}
		h.hub.ReapIdleSandboxesOnceForTest(h.t.Context(), time.Now())
	}
	host, err := h.hub.Store().GetHost(h.t.Context(), h.hostID)
	if err != nil || !host.Sandbox.NeedsBootstrap {
		h.t.Fatalf("the resume was not noticed: %+v, %v", host, err)
	}
}

// novad answers its health check, but it has neither token of the hub.
func TestStartAndWakeHealALockedOutHub(t *testing.T) {
	for _, way := range []string{"start", "wake"} {
		for _, saved := range []savedToken{{Token: "made-up-old"}, {Next: "made-up-next"}, {Token: "made-up-old", Next: "made-up-next"}, {Token: "made-up-kept", Renewed: true}} {
			t.Run(fmt.Sprintf("%s, saved %v, pending %v, renewed %v", way, saved.Token != "", saved.Next != "", saved.Renewed), func(t *testing.T) {
				h := newTokenHub(t)
				h.save(saved)
				var err error
				if way == "start" {
					err = h.start()
				} else {
					h.resumeOutside()
					_, err = h.cli.HostConnect(t.Context(), h.hostID)
				}
				if err != nil {
					t.Fatal(err)
				}
				h.renewed()
				if got := h.saved().Token; saved.Next != "" && got != saved.Next || saved.Renewed && got != saved.Token {
					t.Error("the sandbox got another token than the one that was meant for it")
				}
				if n := len(h.box.launches()); n != 2 {
					t.Errorf("%d launches of novad, want 2", n)
				}
			})
		}
	}
}

// A novad that runs is not restarted if it takes the token, or if its answer
// says nothing about the token.
func TestStartAndWakeKeepANovadThatRuns(t *testing.T) {
	h := newTokenHub(t)
	for i, fail := range []string{"nothing", "Bearer " + h.old, "Bearer " + h.old} {
		h.box.fail.Store(fail)
		h.box.proxyRefuses.Store(i == 2)
		h.disconnect()
		if err := h.start(); (err == nil) != (fail == "nothing") {
			t.Errorf("start while the proxy fails for %q: %v", strings.TrimSuffix(fail, h.old), err)
		}
		h.resumeOutside()
		if _, err := h.cli.HostConnect(t.Context(), h.hostID); (err == nil) != (fail == "nothing") {
			t.Errorf("connect while the proxy fails for %q: %v", strings.TrimSuffix(fail, h.old), err)
		}
	}
	if n := h.box.bootstraps(); n != 1 || h.saved() != (savedToken{Token: h.old}) {
		t.Errorf("%d bootstraps, want 1, or the saved tokens changed", n)
	}
}

func TestStartKeepsANovadWithThePendingToken(t *testing.T) {
	const next = "made-up-next-token"
	for name, saved := range map[string]savedToken{"late start between the questions": {Next: next}, "never confirmed": {Next: next}} {
		t.Run(name, func(t *testing.T) {
			h := newTokenHub(t)
			replace := func() { h.box.setToken(next) }
			if name == "never confirmed" {
				replace()
			} else {
				saved.Token = h.old
				h.box.afterTicket.Store(&replace)
			}
			h.save(saved)
			if err := h.start(); err != nil {
				t.Fatal(err)
			}
			if n := h.box.bootstraps(); n != 1 {
				t.Errorf("%d bootstraps, want 1", n)
			}
			h.renewed()
		})
	}
}

// The launch comes after the hub connected with the old token. The connection
// then finds the new one by itself.
func TestOpenConnectionFollowsALateLaunch(t *testing.T) {
	const next = "made-up-next-token"
	h := newTokenHub(t)
	h.save(savedToken{Token: h.old, Next: next})
	if err := h.reconnect(); err != nil {
		t.Fatal(err)
	}
	h.box.setToken(next)
	waitUntil(t, "the connection to come back", func() bool {
		host, err := h.hub.Store().GetHost(t.Context(), h.hostID)
		return err == nil && h.saved() == savedToken{Token: next, Renewed: true} && host.HasToken && h.connected()
	})
}

// connected asks the sandbox something, without a new connection or a wake.
func (h *tokenHub) connected() bool {
	list, err := h.cli.HostList(h.t.Context(), protocol.HostListParams{IncludeDisabled: true})
	if err != nil {
		h.t.Fatal(err)
	}
	for _, host := range list.Hosts {
		if host.ID == h.hostID {
			return host.Status == protocol.HostStatusOnline
		}
	}
	return false
}

// Another login that novad takes must not answer for the new token.
func TestExtraLoginDoesNotConfirmANewSandboxToken(t *testing.T) {
	h := newTokenHub(t)
	h.box.old.Store(true) // One that proves its login gets no other one with the question.
	h.box.setToken("made-up-extra") // Novad takes neither of the hub's own.
	raw := fmt.Sprintf(`{%q: {"token": %q, "next": "made-up-next", "extraHeaders": {"X-Nova-Token": "made-up-extra"}}}`, h.hostID, h.old)
	h.write([]byte(raw))
	if h.reconnect() == nil {
		t.Error("an unclear answer did not fail the connect")
	}
	if h.saved() != (savedToken{Token: h.old, Next: "made-up-next"}) {
		t.Error("the saved tokens changed")
	}
}

func TestTokenOfASandboxCannotBeSetByHand(t *testing.T) {
	h := newTokenHub(t)
	before, token := h.saved(), "made-up-token"
	if _, err := h.cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: h.hostID, Token: &token}); err == nil {
		t.Error("host.update replaced the token of a sandbox")
	}
	if _, err := h.cli.HostAdd(t.Context(), protocol.HostAddParams{ID: h.hostID, Name: "other", HTTPURL: "http://127.0.0.1:1", Token: token}); err == nil {
		t.Error("host.add replaced a sandbox")
	}
	if h.saved() != before {
		t.Error("the saved token changed")
	}
	name := "renamed"
	if _, err := h.cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: h.hostID, Name: &name}); err != nil {
		t.Errorf("rename a sandbox: %v", err)
	}
	machine, err := h.cli.HostAdd(t.Context(), protocol.HostAddParams{Name: "machine", HTTPURL: "http://127.0.0.1:1", Token: "made-up-first"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: machine.ID, Token: &token}); err != nil || h.all()[machine.ID].Token != token {
		t.Errorf("change the token of a machine: %v", err)
	}
}

// A new sandbox's token is on disk before novad gets it, or novad doesn't start.
func TestNewSandboxTokenIsSavedBeforeTheLaunch(t *testing.T) {
	for _, way := range []string{"create", "fork"} {
		t.Run(way, func(t *testing.T) {
			h := newTokenHub(t)
			add := func() (*protocol.SandboxCreateResult, error) {
				if way == "fork" {
					return h.cli.SandboxFork(t.Context(), protocol.SandboxForkParams{SandboxID: h.id, Name: "new"})
				}
				return h.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "new"})
			}
			h.box.stop()
			var atLaunch map[string]savedToken
			h.box.onLaunch(func(run func()) { atLaunch = h.all(); run() })
			res, err := add()
			if err != nil {
				t.Fatal(err)
			}
			given := h.box.launches()[1]
			if given == h.old || atLaunch[res.Host.ID] != (savedToken{Next: given}) {
				t.Error("the token was not saved before the launch, or is not new")
			}
			if h.all()[res.Host.ID] != (savedToken{Token: given, Renewed: true}) {
				t.Error("the token was not confirmed")
			}

			if err := os.WriteFile(h.path, []byte("{broken"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := add(); err == nil {
				t.Error("no error, although the hub can't save the token")
			}
			if n := len(h.box.launches()); n != 2 {
				t.Errorf("%d launches of novad, want 2", n)
			}
		})
	}
}

// A change of one host must not lose the tokens of the others.
func TestUnreadableTokensAreNotOverwritten(t *testing.T) {
	h := newTokenHub(t)
	token := "made-up-token"
	add := func() error {
		_, err := h.cli.HostAdd(t.Context(), protocol.HostAddParams{Name: "other", HTTPURL: "http://127.0.0.1:1", Token: token})
		return err
	}
	if err := os.WriteFile(h.path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if add() == nil {
		t.Error("a token that can't be saved is no error")
	}
	if raw, err := os.ReadFile(h.path); err != nil || string(raw) != "{broken" {
		t.Errorf("the saved tokens were overwritten: %v", err)
	}
	if hosts, err := h.hub.Store().ListHosts(t.Context(), true); err != nil || len(hosts) != 1 {
		t.Errorf("a machine whose token wasn't saved was kept: %d machines, %v", len(hosts), err)
	}
	h.save(savedToken{Token: h.old})
	if err := add(); err != nil || len(h.all()) != 2 || h.saved().Token != h.old {
		t.Errorf("add another host: %v", err)
	}
}
