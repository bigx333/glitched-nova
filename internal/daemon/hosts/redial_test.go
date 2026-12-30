package hosts_test

import (
	"context"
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
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// route is an address of a novad that wants a cookie of its own, and no login in
// the refuses header.
type route struct {
	*httptest.Server
	close   func() // Ends its connections too, and answers no request anymore.
	refused atomic.Int32
	asked   atomic.Int32 // for the novad's identity
	logins  atomic.Int32
}

func newRoute(t *testing.T, novad *server.Server, cookie, refuses string) *route {
	target, err := url.Parse(novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	ctx, cancel := context.WithCancel(context.Background())
	r := &route{close: cancel}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if ctx.Err() != nil || req.Header.Get("Cookie") != cookie || req.Header.Get(refuses) != "" {
			r.refused.Add(1)
			http.Error(w, "the route is closed, or wants another cookie or login", http.StatusForbidden)
			return
		}
		if req.URL.Path == "/healthz" {
			r.asked.Add(1)
		}
		if req.Header.Get("Authorization") != "" || req.Header.Get("X-Nova-Token") != "" {
			r.logins.Add(1)
		}
		proxy.ServeHTTP(w, req.WithContext(ctx))
	}))
	t.Cleanup(r.Close)
	t.Cleanup(cancel)
	return r
}

// The address, the headers and the token's header of a machine change while its
// connection is down. The peer has to find it there by itself.
func TestPeerReconnectsWhereItsHostIsNow(t *testing.T) {
	novad := startTestDaemon(t, "box")
	old, other, now := newRoute(t, novad, "at=old", ""), newRoute(t, startTestDaemon(t, "other"), "at=other", ""), newRoute(t, novad, "at=now", "Authorization")

	var mu sync.Mutex
	cookie, tokenHeader := "at=old", ""
	mgr, err := hosts.NewManager(hosts.Config{
		LocalHostID: "hub", LocalHostName: "Hub",
		SecretLookup: func(string) (string, map[string]string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			return novad.Tokens().Full, map[string]string{"Cookie": cookie}, tokenHeader, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	moveTo := func(r *route, newCookie, newHeader string) {
		t.Helper()
		mu.Lock()
		cookie, tokenHeader = newCookie, newHeader
		mu.Unlock()
		ws := "ws" + strings.TrimPrefix(r.URL, "http") + "/ws"
		if _, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", HTTPURL: &r.URL, WSURL: &ws}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mgr.AddHost(t.Context(), protocol.HostAddParams{ID: "box", Name: "Box", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportDirect, HTTPURL: old.URL}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Connect(t.Context(), "box"); err != nil {
		t.Fatal(err)
	}
	peer, err := mgr.PeerClient(t.Context(), "box")
	if err != nil {
		t.Fatal(err)
	}
	wait := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("still waiting for ", what)
			}
		}
	}

	// Another machine has the address for a while. It must not get the token.
	moveTo(other, "at=other", "")
	old.close()
	wait("the question who is there", func() bool { return other.asked.Load() >= 2 })
	if n := other.logins.Load(); n != 0 || peer.State() == client.StateConnected {
		t.Fatalf("another machine at the address got the token %d times", n)
	}

	moveTo(now, "at=now", "X-Nova-Token")
	wait("the connection", func() bool { return peer.State() == client.StateConnected })
	if again, err := mgr.PeerClient(t.Context(), "box"); err != nil || again != peer {
		t.Fatalf("the peer did not come back by itself: %v", err)
	}
	// Requests outside of the connection go there too.
	if _, err := mgr.ProbeHostHealth(t.Context(), "box"); err != nil {
		t.Error(err)
	}
	logins := now.logins.Load()
	if conn, err := peer.DialPath(t.Context(), ""); err != nil {
		t.Error(err)
	} else {
		_ = conn.CloseNow()
	}
	if logins == 0 || now.logins.Load() == logins || now.refused.Load() != 0 {
		t.Errorf("%d logins at the new address, then %d, and %d requests with the old cookie or login", logins, now.logins.Load(), now.refused.Load())
	}
}
