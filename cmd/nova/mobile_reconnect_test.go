//go:build !android && !ios

package main

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// phoneApp is the phone's hub manager with saved hubs, before Start.
type phoneApp struct {
	*MobileHubManager
	st *state.AppState
	ui *lockedUI
}

type gatedTransport func(*http.Request)

func (g gatedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	g(r)
	return http.DefaultTransport.RoundTrip(r)
}

// newPhoneApp saves a hub at each address and makes one of them active.
func newPhoneApp(t *testing.T, gate func(*http.Request), hubs map[string]*server.Server, active string) phoneApp {
	t.Helper()
	ui := &lockedUI{}
	backend := newClientBackend(nil)
	backend.SetDispatcher(ui.run)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	mgr := NewMobileHubManager(MobileHubManagerOptions{
		DataDir: t.TempDir(), Backend: backend, State: st,
		HTTPClient: &http.Client{Transport: gatedTransport(gate)},
	})
	for addr, srv := range hubs {
		if _, err := mgr.store.Save(client.HubProfile{
			ID: addr, Name: addr, Kind: client.HubKindRemote, Address: "http://" + addr, HostID: srv.HostID(),
		}, srv.Tokens().Full); err != nil {
			t.Fatal(err)
		}
	}
	if err := mgr.store.SetActive(active); err != nil {
		t.Fatal(err)
	}
	return phoneApp{mgr, st, ui}
}

// showsNews checks that a project somebody else makes on the hub is shown.
func (p phoneApp) showsNews(t *testing.T, srv *server.Server, name string) {
	t.Helper()
	side := dialDaemon(t, srv, hostOf(srv))
	if err := side.Call(t.Context(), protocol.MethodProjectCreate, protocol.ProjectCreateParams{Name: name, RootPath: t.TempDir()}, nil); err != nil {
		t.Fatal(err)
	}
	p.ui.eventually(t, "project "+name+", made after the app connected", func() bool {
		for _, pr := range p.st.Projects {
			if pr.Name == name {
				return true
			}
		}
		return false
	})
}

func hostOf(srv *server.Server) string { return strings.TrimPrefix(srv.URL(), "http://") }

// becomeActive reconnects like main_mobile.go, whose context ends with the call.
func (p phoneApp) becomeActive(t *testing.T) error {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return p.Reconnect(ctx)
}

// start gives the manager the context of the app.
func (p phoneApp) start(t *testing.T) error {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); p.Close() })
	return p.Start(ctx)
}

func TestPhoneActiveBeforeTheFirstConnectionIsUp(t *testing.T) {
	srv := startMockDaemon(t)
	dialing, goOn := make(chan struct{}, 9), make(chan struct{})
	var starting atomic.Bool
	app := newPhoneApp(t, func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/ws") {
			dialing <- struct{}{}
			if starting.Load() {
				<-goOn
			}
		}
	}, map[string]*server.Server{hostOf(srv): srv}, hostOf(srv))

	if err := app.becomeActive(t); err != nil || len(dialing) != 0 {
		t.Fatalf("active before Start: %d connections, %v", len(dialing), err)
	}
	starting.Store(true)
	started, active := make(chan error, 1), make(chan error, 1)
	go func() { started <- app.start(t) }()
	<-dialing
	go func() { active <- app.becomeActive(t) }()
	time.Sleep(100 * time.Millisecond) // it waits for the first connection now
	close(goOn)
	for _, done := range []chan error{started, active} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	app.showsNews(t, srv, "first")
	if n := len(dialing); n != 0 {
		t.Errorf("connected %d times more than needed", n)
	}
}

func TestPhoneActiveAfterTheFirstConnectionFailed(t *testing.T) {
	first, second := startMockDaemon(t), startMockDaemon(t)
	proxy := newDroppableProxy(t, hostOf(first))
	addr := proxy.ln.Addr().String()
	app := newPhoneApp(t, func(*http.Request) {},
		map[string]*server.Server{addr: first, hostOf(second): second}, addr)

	proxy.down.Store(true)
	if err := app.start(t); err == nil {
		t.Fatal("connected to a hub that is down")
	}
	proxy.down.Store(false)
	if err := app.becomeActive(t); err != nil {
		t.Fatal(err)
	}
	app.showsNews(t, first, "first")

	// What connects later isn't bound to that attempt either.
	during := ""
	app.ui.run(func() {
		app.st.OnThreadGone = func(string) { during = app.st.ActiveHub.ID } // called in the switch's epoch
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	err := app.SwitchHub(ctx, hostOf(second))
	cancel()
	app.ui.run(func() {
		if app.st.OnThreadGone = nil; during != hostOf(second) {
			t.Errorf("the epoch of the switch began with hub %q", during)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	app.showsNews(t, second, "second")
}
