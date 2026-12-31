package hosts_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// Machines with a novad from before the proof keep working, until it has given one.
func TestMachinesWithAnOldNovadKeepWorking(t *testing.T) {
	for name, sandbox := range map[string]*protocol.HostSandboxMeta{
		"a paired machine": nil,
		"Docker":           {ProviderID: protocol.SandboxProviderDocker, SandboxID: "box", SandboxState: "running"},
	} {
		t.Run(name, func(t *testing.T) {
			novad := startTestDaemon(t, "box")
			target, _ := url.Parse(novad.URL())
			proxy := httputil.NewSingleHostReverseProxy(target)
			var old atomic.Bool
			var logins atomic.Int32
			old.Store(true)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					logins.Add(1)
				}
				if r.URL.Path == lifecycle.LoginProofPath && old.Load() {
					http.NotFound(w, r)
					return
				}
				proxy.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			login := novad.Tokens().Full
			var proves atomic.Bool
			mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub",
				SecretLookup: func(string) (string, map[string]string, string, error) { return login, nil, "", nil },
				Logins:       func(string) (string, string, bool, error) { return login, "", proves.Load(), nil },
				LoginProven: func(_, token string) error {
					if token != login {
						t.Error("another login was proven")
					}
					proves.Store(true)
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = mgr.Close() })
			host := protocol.HostAddParams{ID: novad.HostID(), Name: "Box", Transport: protocol.HostTransportDirect, HTTPURL: srv.URL, Sandbox: sandbox}
			if sandbox != nil {
				host.Kind = protocol.HostKindSandbox
			}
			if _, err := mgr.AddHost(t.Context(), host); err != nil {
				t.Fatal(err)
			}
			connect := func() error {
				_, _ = mgr.Disconnect(t.Context(), host.ID)
				logins.Store(0)
				_, err := mgr.Connect(t.Context(), host.ID)
				return err
			}
			if err := connect(); err != nil || proves.Load() || logins.Load() == 0 {
				t.Fatalf("an old one: %v, proven %v, %d logins", err, proves.Load(), logins.Load())
			}
			old.Store(false)
			if err := connect(); err != nil || !proves.Load() {
				t.Fatalf("a newer one: %v, proven %v", err, proves.Load())
			}
			old.Store(true)
			wayOut := "remove the machine and pair it again"
			if sandbox != nil {
				wayOut = "Stop the machine and start it again"
			}
			if err := connect(); !errors.Is(err, hosts.ErrNotProven) || !strings.Contains(err.Error(), wayOut) || logins.Load() != 0 {
				t.Errorf("one that says it is old again: %v, %d logins", err, logins.Load())
			}
		})
	}
}
