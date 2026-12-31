package hosts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// route is an address of a novad that wants a cookie of its own, and no login in
// the refuses header.
type route struct {
	*httptest.Server
	close   func() // Ends its connections too, and answers no request anymore.
	drop    func() // Ends its connections.
	dials   atomic.Int32
	refused atomic.Int32
	asked   atomic.Int32 // for the novad's identity
	logins  atomic.Int32
	legacy  atomic.Bool // Its novad doesn't say who it is, and can't prove it.
	old     atomic.Bool // Its novad can't prove who it is.
	// front sees each request first, and reports whether it answered that.
	front atomic.Pointer[func(http.ResponseWriter, *http.Request) bool]
}

// loginHeader is one that a machine can be set up to take its token in.
const loginHeader = "X-Login"

func newRoute(t *testing.T, novad *server.Server, cookie, refuses string) *route {
	target, err := url.Parse(novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	conns, end := context.WithCancel(ctx)
	r := &route{close: cancel}
	r.drop = func() {
		mu.Lock()
		defer mu.Unlock()
		end()
		conns, end = context.WithCancel(ctx)
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.URL.Path != "/healthz" || !r.legacy.Load() {
			return nil
		}
		var health map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
			return err
		}
		_ = resp.Body.Close()
		delete(health, "hostId")
		body, err := json.Marshal(health)
		resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		resp.Header.Del("Content-Length")
		return err
	}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if front := r.front.Load(); front != nil && (*front)(w, req) {
			return
		}
		if ctx.Err() != nil || req.Header.Get("Cookie") != cookie || req.Header.Get(refuses) != "" {
			r.refused.Add(1)
			http.Error(w, "the route is closed, or wants another cookie or login", http.StatusForbidden)
			return
		}
		if req.URL.Path == "/healthz" {
			r.asked.Add(1)
		}
		if req.URL.Path == lifecycle.LoginProofPath && (r.legacy.Load() || r.old.Load()) {
			http.NotFound(w, req)
			return
		}
		if req.Header.Get("Authorization") != "" || req.Header.Get("X-Nova-Token") != "" || req.Header.Get(loginHeader) != "" {
			r.logins.Add(1)
		}
		if req.Header.Get("Upgrade") != "" {
			r.dials.Add(1)
		}
		mu.Lock()
		reqCtx := conns
		mu.Unlock()
		proxy.ServeHTTP(w, req.WithContext(reqCtx))
	}))
	t.Cleanup(r.Close)
	t.Cleanup(cancel)
	return r
}

// movingBox is a hub that is connected to a machine at the old route.
type movingBox struct {
	t               *testing.T
	mgr             *hosts.Manager
	peer            *client.Client
	novad           *server.Server
	old, other, now *route // other leads to another machine

	mu          sync.Mutex
	token, next string
	secretErr   error
	headers     map[string]string
	tokenHeader string
	settle      func() // called once the next token has been proven
	settledAt   string
	plain       atomic.Int32 // requests at http://box.test with a login, or for more than the identity
}

func newMovingBox(t *testing.T, legacy bool) *movingBox {
	novad := startTestDaemon(t, "box")
	b := &movingBox{
		t: t, novad: novad, token: novad.Tokens().Full, headers: map[string]string{"Cookie": "at=old"},
		old: newRoute(t, novad, "at=old", ""), other: newRoute(t, startTestDaemon(t, "other"), "at=other", ""), now: newRoute(t, novad, "at=now", "Authorization"),
	}
	b.old.legacy.Store(legacy)
	b.now.legacy.Store(legacy)
	var err error
	b.mgr, err = hosts.NewManager(hosts.Config{
		LocalHostID: "hub", LocalHostName: "Hub", HTTPClient: &http.Client{Timeout: 15 * time.Second, Transport: b.upgrading()},
		SandboxFailure: func(err error) string { return err.Error() },
		SecretLookup: func(string) (string, map[string]string, string, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.token, maps.Clone(b.headers), b.tokenHeader, nil
		},
		Logins: func(string) (string, string, bool, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.token, b.next, false, b.secretErr
		},
		LoginProven: func(_, token string) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.settle != nil && token == b.next {
				b.settle()
			}
			return nil
		},
		SettleToken: func(_ context.Context, _ string, at protocol.BootstrapConfig, _, _ string, _ func(func() error) error) (string, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.settledAt = at.HTTPURL
			return b.next, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.mgr.Close() })
	if _, err := b.mgr.AddHost(t.Context(), protocol.HostAddParams{ID: "box", Name: "Box", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportDirect, HTTPURL: b.old.URL,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "box", SandboxState: "running"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.mgr.Connect(t.Context(), "box"); err != nil {
		t.Fatal(err)
	}
	if b.peer, err = b.mgr.PeerClient(t.Context(), "box"); err != nil {
		t.Fatal(err)
	}
	return b
}

// upgrading reaches b.now at https://box.test, and at http://box.test a server
// that only redirects there.
func (b *movingBox) upgrading() *http.Transport {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/healthz" || req.Header.Get("Authorization") != "" || req.Header.Get("X-Nova-Token") != "" {
			b.plain.Add(1)
		}
		http.Redirect(w, req, "https://box.test"+req.URL.RequestURI(), http.StatusMovedPermanently)
	}))
	b.t.Cleanup(plain.Close)
	dial := func(from string, to *httptest.Server) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == from {
				addr = to.Listener.Addr().String()
			}
			return new(net.Dialer).DialContext(ctx, network, addr)
		}
	}
	return &http.Transport{DialContext: dial("box.test:80", plain), DialTLSContext: dial("box.test:443", b.now.Server)}
}

// A proxy that only redirects to https is no reason to stay away. The login goes
// to the address that said who it is, not to the one that sent the hub there.
func TestPeerFollowsItsProxyToHTTPS(t *testing.T) {
	for _, ws := range []string{"", "ws://box.test:80/ws"} {
		t.Run("WebSocket address "+ws, func(t *testing.T) {
			b := newMovingBox(t, false)
			b.now.old.Store(true) // Only an old one is asked with its token.
			b.set(func() {
				b.headers, b.tokenHeader = map[string]string{"Cookie": "at=now"}, "X-Nova-Token"
				b.token, b.next = "made-up-old-token", b.token
			})
			at := "http://box.test"
			if _, err := b.mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", HTTPURL: &at, WSURL: &ws}); err != nil {
				t.Fatal(err)
			}
			b.old.close()
			b.wait("the connection", func() bool { return b.now.logins.Load() > 0 && b.connected() })
			if file, _, err := b.peer.DownloadAttachment(t.Context(), "made-up"); err == nil {
				_ = file.Close()
			}
			b.set(func() {
				if n := b.plain.Load(); n != 0 || b.settledAt != "https://box.test" {
					t.Errorf("%d requests at http, and the token was settled at %s", n, b.settledAt)
				}
			})
		})
	}
}

func (b *movingBox) set(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

// moveTo changes the HTTP address, and the WebSocket address if ws is set.
func (b *movingBox) moveTo(r *route, ws *string, tokenHeader string, headers map[string]string) {
	b.t.Helper()
	b.set(func() { b.headers, b.tokenHeader = headers, tokenHeader })
	if _, err := b.mgr.UpdateHost(b.t.Context(), protocol.HostUpdateParams{ID: "box", HTTPURL: &r.URL, WSURL: ws}); err != nil {
		b.t.Fatal(err)
	}
}

func (b *movingBox) wait(what string, done func() bool) {
	b.t.Helper()
	for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			b.t.Fatal("still waiting for ", what)
		}
	}
}

func (b *movingBox) connected() bool { return b.peer.State() == client.StateConnected }

// refused waits until the machine shows that the hub doesn't follow it.
func (b *movingBox) refused(reason string) {
	b.t.Helper()
	b.wait("the reason why it stays away", func() bool {
		h, err := b.mgr.GetHost(b.t.Context(), protocol.HostGetParams{ID: "box"})
		return err == nil && h.Status == protocol.HostStatusOffline && strings.Contains(h.LastError, reason)
	})
	if n := b.other.logins.Load() + b.now.logins.Load(); n != 0 || b.connected() {
		b.t.Fatalf("%d logins at a new address", n)
	}
}

// The address, the headers and the token's header of a machine change while its
// connection is down. The peer has to find it there by itself.
func TestPeerReconnectsWhereItsHostIsNow(t *testing.T) {
	b := newMovingBox(t, false)
	// Another machine has the address for a while. It must not get a login,
	// with the question who is there neither.
	b.moveTo(b.other, nil, loginHeader, map[string]string{"Cookie": "at=other", "x-nova-token": "made-up", loginHeader: "made-up"})
	if health, err := b.mgr.ProbeHostHealth(t.Context(), "box"); err != nil || b.other.asked.Load() != 0 {
		t.Errorf("the health of a connected machine is that of its new address: %+v, %v", health, err)
	}
	b.old.close()
	b.wait("the question who is there", func() bool { return b.other.asked.Load() >= 2 })
	if _, err := b.mgr.ProbeHostHealth(t.Context(), "box"); !errors.Is(err, hosts.ErrHostIdentityMismatch) {
		t.Errorf("the health of another machine at the address: %v", err)
	}
	b.refused(otherMachine)
	// Without a header of its own for the token, any login can be one for novad.
	b.moveTo(b.other, nil, "", map[string]string{"Cookie": "at=other", " authorization": "Bearer another-login"})
	asked := b.other.asked.Load()
	b.wait("the question who is there", func() bool { return b.other.asked.Load() >= asked+2 })
	b.refused(otherMachine)

	b.moveTo(b.now, nil, "X-Nova-Token", map[string]string{"Cookie": "at=now"})
	b.wait("the connection", b.connected)
	if again, err := b.mgr.PeerClient(t.Context(), "box"); err != nil || again != b.peer {
		t.Fatalf("the peer did not come back by itself: %v", err)
	}
	// Requests outside of the connection go there too.
	if _, err := b.mgr.ProbeHostHealth(t.Context(), "box"); err != nil {
		t.Error(err)
	}
	logins := b.now.logins.Load()
	if conn, err := b.peer.DialPath(t.Context(), ""); err != nil {
		t.Error(err)
	} else {
		_ = conn.CloseNow()
	}
	if logins == 0 || b.now.logins.Load() == logins || b.now.refused.Load() != 0 {
		t.Errorf("%d logins at the new address, then %d, and %d requests with the old cookie or login", logins, b.now.logins.Load(), b.now.refused.Load())
	}
}

const (
	otherMachine = "identity mismatch"
	noIdentity   = "address or headers changed"
)

// The machine answers at one of its two new addresses only, but the token would
// go to both: to one with the connection, to the other with files.
func TestPeerKeepsItsLoginFromAnotherServer(t *testing.T) {
	for _, tc := range []string{"other WebSocket server", "other HTTP server", "other path of one server", "other path with an escaped slash", "other path with two slashes"} {
		t.Run(tc, func(t *testing.T) {
			b := newMovingBox(t, false)
			toOther := func(w http.ResponseWriter, req *http.Request) bool {
				req.Header.Set("Cookie", "at=other")
				return false
			}
			b.other.front.Store(&toOther)
			paths := func(w http.ResponseWriter, req *http.Request) bool {
				path, isOther := strings.CutPrefix(req.URL.Path, "/box-b")
				isOther = isOther || strings.HasPrefix(req.URL.EscapedPath(), "/box%2Da%2F") || req.URL.Path == "/box-a//ws"
				req.URL.Path = strings.TrimPrefix(path, "/box-a")
				if isOther {
					b.other.Config.Handler.ServeHTTP(w, req)
				}
				return isOther
			}
			b.now.front.Store(&paths)
			at, wsAt, reason := b.now.URL, b.other.URL, otherMachine
			switch tc {
			case "other HTTP server":
				at, wsAt = wsAt, at
			case "other path of one server":
				at, wsAt = b.now.URL+"/box-a", b.now.URL+"/box-b"
			case "other path with an escaped slash":
				at, wsAt, reason = b.now.URL+"/box-a", b.now.URL+"/box%2Da%2F", noIdentity
			case "other path with two slashes":
				at, wsAt, reason = b.now.URL+"/box-a", b.now.URL+"/box-a/", noIdentity
			}
			ws := "ws" + strings.TrimPrefix(wsAt, "http") + "/ws"
			b.set(func() { b.headers, b.tokenHeader = map[string]string{"Cookie": "at=now"}, "X-Nova-Token" })
			if _, err := b.mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", HTTPURL: &at, WSURL: &ws}); err != nil {
				t.Fatal(err)
			}
			b.old.close()
			b.refused(reason)
		})
	}
}

// What a connected machine redirects to must not get its login. That address has proven
// nothing, also at the same server.
func TestPeerKeepsItsLoginFromARedirect(t *testing.T) {
	b := newMovingBox(t, false)
	b.moveTo(b.now, nil, "X-Nova-Token", map[string]string{"Cookie": "at=now"})
	b.old.close()
	b.wait("the connection", func() bool { return b.now.logins.Load() > 0 && b.connected() })
	var elsewhere, here atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	t.Cleanup(other.Close)
	to := func(at string, count *atomic.Int32) {
		redirect := func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == "/moved" {
				count.Add(1)
				return false
			}
			if req.URL.Path == "/healthz" || req.URL.Path == lifecycle.LoginProofPath {
				return false
			}
			http.Redirect(w, req, at+"/moved", http.StatusTemporaryRedirect)
			return true
		}
		b.now.front.Store(&redirect)
	}
	ask := func() {
		if file, _, err := b.peer.DownloadAttachment(t.Context(), "made-up"); err == nil {
			_ = file.Close()
			t.Error("the hub took a file from another address")
		}
		if file, _, err := b.peer.DownloadArtifact(t.Context(), "made-up", strings.Repeat("a", 64)); err == nil {
			_ = file.Close()
			t.Error("the hub took an artifact from another address")
		}
		if conn, err := b.peer.DialPath(t.Context(), ""); err == nil {
			_ = conn.CloseNow()
			t.Error("the hub connected to another address")
		}
	}
	to(other.URL, &elsewhere)
	ask()
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("another server got %d requests", n)
	}
	to(b.now.URL, &here)
	ask()
	if n := here.Load(); n != 0 {
		t.Errorf("%d of 3 redirects at the same server were followed", n)
	}
}

// The new address only passes the question who is there on to the machine.
func TestPeerDoesNotTrustARedirectedIdentity(t *testing.T) {
	for _, where := range []string{"other server", "other path"} {
		t.Run(where, func(t *testing.T) {
			b := newMovingBox(t, false)
			real := newRoute(t, b.novad, "at=now", "").URL
			if where == "other path" {
				real = b.now.URL + "/real"
			}
			var asked atomic.Int32
			redirect := func(w http.ResponseWriter, req *http.Request) bool {
				if req.URL.Path != "/healthz" {
					req.URL.Path = strings.TrimPrefix(req.URL.Path, "/real")
					return false
				}
				asked.Add(1)
				http.Redirect(w, req, real+"/healthz", http.StatusTemporaryRedirect)
				return true
			}
			b.now.front.Store(&redirect)
			b.moveTo(b.now, nil, "X-Nova-Token", map[string]string{"Cookie": "at=now"})
			b.old.close()
			b.wait("the question who is there", func() bool { return asked.Load() >= 2 })
			if n := b.now.logins.Load(); n != 0 || b.connected() {
				t.Errorf("%d logins at an address that redirects", n)
			}
		})
	}
}

// The provider's cookie alone can choose the machine behind an address.
func TestPeerOfAMachineWithoutIdentityKeepsItsHeaders(t *testing.T) {
	b := newMovingBox(t, true)
	b.other.legacy.Store(true)
	byCookie := func(w http.ResponseWriter, req *http.Request) bool {
		isOther := req.Header.Get("Cookie") == "at=other"
		if isOther {
			b.other.Config.Handler.ServeHTTP(w, req)
		}
		return isOther
	}
	b.old.front.Store(&byCookie)
	b.set(func() { b.headers = map[string]string{"Cookie": "at=other"} })
	if _, err := b.mgr.ProbeHostHealth(t.Context(), "box"); err != nil || b.other.asked.Load() != 0 {
		t.Errorf("the health of a connected machine was asked with its new cookie: %v", err)
	}
	b.old.drop()
	b.refused(noIdentity)
	if err := b.mgr.CheckLogin(t.Context(), "box"); err == nil {
		t.Error("another machine passes for the one that was connected")
	}
	if _, err := b.mgr.ProbeHostHealth(t.Context(), "box"); err == nil {
		t.Error("the health of another machine passes for that of the one that was connected")
	}
	b.refused(noIdentity)
}

// A machine that said who it is has to say it at its new address too.
func TestPeerRefusesAnAnswerWithoutTheIdentityItKnows(t *testing.T) {
	b := newMovingBox(t, false)
	b.now.legacy.Store(true)
	b.moveTo(b.now, nil, "X-Nova-Token", map[string]string{"Cookie": "at=now"})
	b.old.close()
	b.refused(otherMachine)
}

// A gateway can want a login of its own in the header that novad doesn't use.
func TestPeerPassesAGatewayWithItsOwnLogin(t *testing.T) {
	b := newMovingBox(t, false)
	gateway := func(w http.ResponseWriter, req *http.Request) bool {
		if req.Header.Get("Authorization") != "Basic made-up" {
			http.Error(w, "the gateway wants its login", http.StatusUnauthorized)
			return true
		}
		req.Header.Del("Authorization")
		return false
	}
	b.now.front.Store(&gateway)
	b.moveTo(b.now, nil, "X-Nova-Token", map[string]string{"Cookie": "at=now", "Authorization": "Basic made-up"})
	b.old.close()
	b.wait("the connection", func() bool { return b.now.logins.Load() > 0 && b.connected() })
}

// A machine that never said who it is can only be known by its address.
func TestPeerOfAMachineWithoutIdentityStaysAtItsAddress(t *testing.T) {
	b := newMovingBox(t, true)
	b.old.drop()
	b.wait("the connection at the same address", func() bool { return b.old.dials.Load() >= 2 && b.connected() })

	b.moveTo(b.now, nil, "X-Nova-Token", map[string]string{"Cookie": "at=now"})
	b.old.close()
	b.refused(noIdentity)
	if _, err := b.mgr.Connect(t.Context(), "box"); err != nil {
		t.Errorf("connect by hand: %v", err)
	}
}

// Another dial settles the new token after this one read the old one.
func TestPeerReadsATokenAgainThatWasJustSettled(t *testing.T) {
	b := newMovingBox(t, false)
	var settled atomic.Int32
	b.set(func() {
		b.token, b.next = "made-up-old-token", b.novad.Tokens().Full
		b.settle = func() { settled.Add(1); b.token, b.next = b.next, "" }
	})
	b.old.drop()
	b.wait("the connection", func() bool { return settled.Load() > 0 && b.connected() })
	if n := settled.Load(); n != 1 {
		t.Errorf("it took %d dials", n)
	}
}

// Something wants the machine while its connection redials, and can't reach it
// either. The connection still comes back by itself.
func TestPeerRedialsAfterAFailedConnect(t *testing.T) {
	b := newMovingBox(t, false)
	host := func() protocol.Host {
		h, err := b.mgr.GetHost(t.Context(), protocol.HostGetParams{ID: "box"})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	var failed atomic.Int32
	down := func(w http.ResponseWriter, _ *http.Request) bool {
		failed.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		return true
	}
	b.old.front.Store(&down)
	b.old.drop()
	b.wait("a failed redial", func() bool { return failed.Load() > 0 && b.peer.State() == client.StateReconnecting })
	if _, err := b.mgr.NoWakePeerClient(t.Context(), "box"); err == nil {
		t.Fatal("connected to a machine that is down")
	}
	if h := host(); h.Status != protocol.HostStatusError || !strings.Contains(h.LastError, "502") {
		t.Errorf("the machine shows %s, %q", h.Status, h.LastError)
	}
	b.old.front.Store(nil)
	b.wait("the connection", b.connected)
	b.wait("the machine to show it", func() bool { h := host(); return h.Status == protocol.HostStatusOnline && h.LastError == "" })
	if again, err := b.mgr.PeerClient(t.Context(), "box"); err != nil || again != b.peer {
		t.Fatalf("the peer did not come back by itself: %v", err)
	}
}

// A request to a machine whose connection redials gets that one, once it is back.
// The end of a caller's time doesn't end the redials.
func TestConnectWaitsForTheRedial(t *testing.T) {
	b := newMovingBox(t, false)
	release := make(chan struct{})
	slow := func(_ http.ResponseWriter, req *http.Request) bool {
		select {
		case <-release:
		case <-req.Context().Done():
		}
		return false
	}
	b.old.front.Store(&slow)
	b.old.drop()
	b.wait("the loss", func() bool { return b.peer.State() == client.StateReconnecting })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := b.mgr.PeerClient(ctx, "box"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the caller got %v", err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.mgr.PeerClient(gone, "box"); !errors.Is(err, context.Canceled) {
		t.Errorf("the caller that left got %v", err)
	}
	time.AfterFunc(50*time.Millisecond, func() { close(release) })
	if got, err := b.mgr.PeerClient(t.Context(), "box"); err != nil || got != b.peer || !b.connected() {
		t.Errorf("not the connection that redials: %v", err)
	}
}
