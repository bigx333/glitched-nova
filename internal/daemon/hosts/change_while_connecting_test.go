package hosts_test

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/hosts"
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
		if cfg.Store, err = store.Open(t.Context(), store.Options{DataDir: t.TempDir()}); err != nil {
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

// A copy that is recorded while the connection is made is known to it from the start.
func TestConnectKnowsACopyRecordedMeanwhile(t *testing.T) {
	ctx := t.Context()
	novad := startTestDaemon(t, "box")
	there, err := novad.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "app", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy, during := httputil.NewSingleHostReverseProxy(target), func() {}
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			during()
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(edge.Close)
	db, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	here, err := db.CreateProject(ctx, protocol.ProjectCreateParams{Name: "app", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", Store: db, SecretLookup: func(string) (string, map[string]string, string, error) {
		return novad.Tokens().Full, nil, "", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if _, err := mgr.AddHost(ctx, protocol.HostAddParams{ID: "box", Name: "Box", HTTPURL: edge.URL,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "box", SandboxState: "running"}}); err != nil {
		t.Fatal(err)
	}
	rename := func(from, to string) {
		if _, err := db.WriteTx(ctx, []sqlite.Statement{{SQL: "ALTER TABLE " + from + " RENAME TO " + to}}); err != nil {
			t.Error(err)
		}
	}
	rename("project_copies", "unreadable")
	if _, err := mgr.Connect(ctx, "box"); err == nil || !strings.Contains(err.Error(), "read the projects of box") {
		t.Fatalf("connected without knowing the copies: %v", err)
	}
	rename("unreadable", "project_copies")
	var once sync.Once
	during = func() {
		once.Do(func() {
			err := db.LinkProjectCopy(ctx, store.ProjectCopy{HostID: "box", CopyID: there.ID, ProjectID: here.ID})
			if err == nil {
				err = mgr.ProjectCopiesChanged(ctx, "box")
			}
			if err != nil {
				t.Error(err)
			}
			rename("project_copies", "unreadable") // Nothing may depend on another read.
		})
	}
	if _, err := mgr.Connect(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	cli, err := mgr.PeerClient(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := cli.ProjectGet(ctx, here.ID); err != nil || got.ID != here.ID {
		t.Errorf("the machine's copy is %+v, %v", got, err)
	}
}
