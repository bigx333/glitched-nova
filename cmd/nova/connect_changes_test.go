//go:build !android && !ios

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// subscribeProxy stands between the app and its hub. It calls before just
// before the app's event subscription reaches the hub, with how many came.
type subscribeProxy struct {
	srv    *httptest.Server
	before func(n int)

	mu    sync.Mutex
	n     int
	conns []*websocket.Conn
}

func newSubscribeProxy(t *testing.T, hub *server.Server, before func(n int)) *subscribeProxy {
	t.Helper()
	target, err := url.Parse(hub.URL())
	if err != nil {
		t.Fatal(err)
	}
	p := &subscribeProxy{before: before}
	rest := httputil.NewSingleHostReverseProxy(target)
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" {
			rest.ServeHTTP(w, r)
			return
		}
		out, _, err := websocket.Dial(r.Context(), hub.WSURL(), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": r.Header["Authorization"]}})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer out.CloseNow()
		in, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer in.CloseNow()
		in.SetReadLimit(-1)
		out.SetReadLimit(-1)
		p.mu.Lock()
		p.conns = append(p.conns, in)
		p.mu.Unlock()
		go func() {
			defer in.CloseNow()
			for {
				typ, data, err := out.Read(r.Context())
				if err != nil || in.Write(r.Context(), typ, data) != nil {
					return
				}
			}
		}()
		for {
			typ, data, err := in.Read(r.Context())
			if err != nil {
				return
			}
			if bytes.Contains(data, []byte(`"method":"`+protocol.MethodSubscribeEvents+`"`)) {
				p.mu.Lock()
				p.n++
				n := p.n
				p.mu.Unlock()
				p.before(n)
			}
			if out.Write(r.Context(), typ, data) != nil {
				return
			}
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *subscribeProxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.CloseNow()
	}
	p.conns = nil
}

// A change made while the app connects, by someone else, shows up without a
// reload.
func TestChangeMadeWhileConnectingIsShown(t *testing.T) {
	for _, tc := range []struct {
		name      string
		at        int // the subscription just before which the change is made
		seen, off int // events the app got before the link broke, and while it was down
	}{
		{"first connect", 1, 0, 0},
		{"reconnect", 2, 1, 0},
		{"reconnect of an app that got no event yet", 2, 0, 0},
		{"reconnect after many changes", 2, 1, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			hub := startMockDaemon(t)
			other := dialDaemon(t, hub, strings.TrimPrefix(hub.URL(), "http://"))
			tag := func(name string) {
				if _, err := other.TagCreate(ctx, protocol.TagCreateParams{Name: name}); err != nil {
					t.Error(err)
				}
			}
			proxy := newSubscribeProxy(t, hub, func(n int) {
				if n == 2 {
					for i := range tc.off {
						tag(fmt.Sprintf("offline %d", i))
					}
				}
				if n == tc.at {
					tag("late")
				}
			})
			mgr, st, ui := newSessionManager(t, t.TempDir())
			has := func(name string) func() bool {
				return func() bool {
					return slices.ContainsFunc(st.Tags, func(x protocol.Tag) bool { return x.Name == name })
				}
			}
			if _, err := mgr.AddAndConnectHub(ctx, state.HubConnectParams{Name: "Hub", Address: proxy.srv.URL, Token: hub.Tokens().Full, Activate: true}); err != nil {
				t.Fatal(err)
			}
			for i := range tc.seen {
				tag(fmt.Sprintf("seen %d", i))
				ui.eventually(t, "a tag made while connected", has(fmt.Sprintf("seen %d", i)))
			}
			if tc.at > 1 {
				proxy.drop()
			}
			ui.eventually(t, "the tag made while the app connected", has("late"))
		})
	}
}
