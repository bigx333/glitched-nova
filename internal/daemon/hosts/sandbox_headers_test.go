package hosts_test

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
)

// A sandbox gets the headers that its provider needs, which are saved with its
// token, and those of its record.
func TestSandboxGetsItsProvidersHeaders(t *testing.T) {
	novad := startTestDaemon(t, "box")
	target, err := url.Parse(novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var seen atomic.Pointer[http.Header]
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			h := r.Header.Clone()
			seen.Store(&h)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(edge.Close)
	mgr, err := hosts.NewManager(hosts.Config{
		LocalHostID: "hub", LocalHostName: "Hub",
		SecretLookup: func(string) (string, map[string]string, string, error) {
			return novad.Tokens().Full, map[string]string{"X-Provider": "right"}, "X-Nova-Token", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if _, err := mgr.AddHost(t.Context(), protocol.HostAddParams{
		ID: "box", Name: "Box", HTTPURL: edge.URL, ExtraHeaders: map[string]string{"X-Provider": "wrong", "X-Mine": "too"},
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "box", SandboxState: "running"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Connect(t.Context(), "box"); err != nil {
		t.Fatal(err)
	}
	if h := seen.Load(); h.Get("X-Provider") != "right" || h.Get("X-Mine") != "too" || h.Get("X-Nova-Token") == "" || h.Get("Authorization") != "" {
		t.Errorf("the sandbox got %d headers, but not the right ones", len(*h))
	}
}
