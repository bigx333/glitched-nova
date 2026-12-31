package hosts_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A connection that is being made saves what it finds out about the machine, and
// keeps what others change in its record meanwhile.
func TestConnectKeepsChangesMadeMeanwhile(t *testing.T) {
	for _, saved := range []bool{true, false} {
		for _, stage := range []string{"health", "handshake"} {
			t.Run(map[bool]string{true: "stored", false: "in memory"}[saved]+", during the "+stage, func(t *testing.T) {
				changeWhileConnecting(t, saved, stage)
			})
		}
	}
}

func changeWhileConnecting(t *testing.T, saved bool, stage string) {
	novad := startTestDaemon(t, "box")
	target, err := url.Parse(novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	waiting, goOn := make(chan struct{}, 9), make(chan struct{})
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (stage == "health" && r.URL.Path == "/healthz") || (stage == "handshake" && r.Header.Get("Upgrade") != "") {
			waiting <- struct{}{}
			<-goOn
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(edge.Close)
	cfg := hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", SecretLookup: func(string) (string, map[string]string, string, error) {
		return novad.Tokens().Full, nil, "", nil
	}}
	if saved {
		if cfg.Store, err = store.Open(t.Context(), store.Options{DataDir: hosts.DataDirForTest(t)}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cfg.Store.Close() })
	}
	mgr, err := hosts.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if _, err := mgr.AddHost(t.Context(), protocol.HostAddParams{
		ID: "box", Name: "Box", HTTPURL: edge.URL, ExtraHeaders: map[string]string{"X-Route": "old"},
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "box", SandboxState: "running"},
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := mgr.Connect(t.Context(), "box")
		done <- err
	}()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("connected without the %s: %v", stage, err)
	}
	name, moved := "New name", strings.Replace(edge.URL, "127.0.0.1", "localhost", 1)
	_, err = mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", Name: &name, HTTPURL: &moved, ExtraHeaders: map[string]string{"X-Route": "new"}})
	if err == nil && saved {
		err = cfg.Store.SetSandboxProjects(t.Context(), "box", []protocol.Project{{ID: "p"}})
	}
	close(goOn)
	if cerr := <-done; err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
	h, err := mgr.GetHost(t.Context(), protocol.HostGetParams{ID: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if h.Name != name || h.HTTPURL != moved || h.ExtraHeaders["X-Route"] != "new" {
		t.Errorf("the record went back to %s, %s, %v", h.Name, h.HTTPURL, h.ExtraHeaders)
	}
	if h.Version != "0.2.0-box" || h.BuildID != "build-box" || h.Platform == "" || !h.HasToken || h.LastSeenAt == nil {
		t.Errorf("the record lacks what the connection found out: %+v", h)
	}
	if saved && len(h.Sandbox.CachedProjects) != 1 {
		t.Error("the sandbox's projects are gone")
	}
}

// copyBox is a hub with a machine that it isn't connected to yet.
type copyBox struct {
	t      *testing.T
	novad  *server.Server
	db     *store.Store
	mgr    *hosts.Manager
	during func() // runs while a connection is made
}

func newCopyBox(t *testing.T) *copyBox {
	b := &copyBox{t: t, novad: startTestDaemon(t, "box"), during: func() {}}
	target, err := url.Parse(b.novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			b.during()
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(edge.Close)
	if b.db, err = store.Open(t.Context(), store.Options{DataDir: hosts.DataDirForTest(t)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.db.Close() })
	if b.mgr, err = hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", Store: b.db, SecretLookup: func(string) (string, map[string]string, string, error) {
		return b.novad.Tokens().Full, nil, "", nil
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.mgr.Close() })
	if _, err := b.mgr.AddHost(t.Context(), protocol.HostAddParams{ID: "box", Name: "Box", HTTPURL: edge.URL,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "box", SandboxState: "running"}}); err != nil {
		t.Fatal(err)
	}
	return b
}

// link records a copy, and returns the ID of the hub's project.
func (b *copyBox) link() string {
	p := protocol.ProjectCreateParams{Name: "app", RootPath: b.t.TempDir()}
	there, err := b.novad.Store().CreateProject(b.t.Context(), p)
	if err != nil {
		b.t.Error(err)
	}
	here, err := b.db.CreateProject(b.t.Context(), p)
	if err == nil {
		err = b.db.LinkProjectCopy(b.t.Context(), store.ProjectCopy{HostID: "box", CopyID: there.ID, ProjectID: here.ID})
	}
	if err != nil {
		b.t.Error(err)
	}
	return here.ID
}

// readable says whether the hub can read the copies.
func (b *copyBox) readable(yes bool) {
	from, to := "root_path", "unreadable"
	if yes {
		from, to = to, from
	}
	if _, err := b.db.WriteTx(b.t.Context(), []sqlite.Statement{{SQL: "ALTER TABLE project_copies RENAME COLUMN " + from + " TO " + to}}); err != nil {
		b.t.Error(err)
	}
}

// wantFound asks the machine for its copy of a project of the hub.
func (b *copyBox) wantFound(id string) {
	b.t.Helper()
	cli, err := b.mgr.PeerClient(b.t.Context(), "box")
	if err != nil {
		b.t.Fatal(err)
	}
	if got, err := cli.ProjectGet(b.t.Context(), id); err != nil || got.ID != id {
		b.t.Errorf("the machine's copy is %+v, %v", got, err)
	}
}

// A copy that is recorded while the connection is made is known to it from the start.
func TestConnectKnowsACopyRecordedMeanwhile(t *testing.T) {
	b, ctx := newCopyBox(t), t.Context()
	b.readable(false)
	if _, err := b.mgr.Connect(ctx, "box"); err == nil || !strings.Contains(err.Error(), "read the projects of box") {
		t.Fatalf("connected without knowing the copies: %v", err)
	}
	b.readable(true)
	var once sync.Once
	var id string
	b.during = func() {
		once.Do(func() {
			id = b.link()
			if err := b.mgr.ProjectCopiesChanged(ctx, "box"); err != nil {
				t.Error(err)
			}
			b.readable(false) // Nothing may depend on another read.
		})
	}
	if _, err := b.mgr.Connect(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	b.wantFound(id)
}

// A recorded copy is used also if who recorded it gave up. If the hub can't read the
// copies, it doesn't go on with the old ones.
func TestARecordedCopyIsUsedOrTheConnectionCloses(t *testing.T) {
	b, ctx := newCopyBox(t), t.Context()
	if _, err := b.mgr.Connect(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(ctx)
	id := b.link()
	cancel()
	if err := b.mgr.ProjectCopiesChanged(gone, "box"); err != nil {
		t.Error(err)
	}
	b.wantFound(id)

	id = b.link()
	b.readable(false)
	if err := b.mgr.ProjectCopiesChanged(gone, "box"); err == nil {
		t.Error("read copies that can't be read")
	}
	if h, err := b.mgr.GetHost(ctx, protocol.HostGetParams{ID: "box"}); err != nil || h.Status != protocol.HostStatusOffline {
		t.Errorf("the machine is %s, %v", h.Status, err)
	}
	b.readable(true)
	b.wantFound(id)
}
