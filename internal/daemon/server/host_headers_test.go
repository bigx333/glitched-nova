package server_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// New headers for a machine replace the old ones, wherever those were saved, and
// the update leaves the token alone.
func TestNewHeadersOfAMachineReplaceTheOldOnes(t *testing.T) {
	dir := t.TempDir()
	hub, box := startGitEnvServer(t, server.Config{DataDir: dir}), startTestServer(t)
	target, err := url.Parse(box.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var seen atomic.Pointer[http.Header] // by the last request that opened a connection
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			h := r.Header.Clone()
			seen.Store(&h)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(edge.Close)
	token := box.Tokens().Full
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := cli.HostAdd(t.Context(), protocol.HostAddParams{
		Name: "Box", Transport: protocol.HostTransportDirect, HTTPURL: edge.URL, Token: token, TokenHeader: "X-Nova-Token",
		ExtraHeaders: map[string]string{"X-Route": "old", "X-Gone": "old"},
	})
	if err != nil {
		t.Fatal(err)
	}
	connect := func(want map[string]string) {
		t.Helper()
		if _, err := cli.HostDisconnect(t.Context(), host.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := cli.HostConnect(t.Context(), host.ID); err != nil {
			t.Fatal(err)
		}
		for name, value := range want {
			if got := seen.Load().Get(name); got != value {
				t.Errorf("%s: %q, want %q", name, strings.ReplaceAll(got, token, "the token"), strings.ReplaceAll(value, token, "the token"))
			}
		}
	}
	connect(map[string]string{"X-Route": "old", "X-Gone": "old", "X-Nova-Token": token, "Authorization": ""})

	path := filepath.Join(dir, "host-secrets.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: host.ID, ExtraHeaders: map[string]string{"X-Route": "new"}}); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the file with the token changed, or %v", err)
	}
	connect(map[string]string{"X-Route": "new", "X-Gone": "", "X-Nova-Token": token})

	header := ""
	if _, err := cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: host.ID, TokenHeader: &header}); err != nil {
		t.Fatal(err)
	}
	connect(map[string]string{"X-Route": "new", "X-Nova-Token": "", "Authorization": "Bearer " + token})
}
