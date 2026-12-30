package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func startPoolServer(t *testing.T, ctx context.Context, cfg server.Config) *server.Server {
	t.Helper()
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.Registry = provider.NewRegistry(provider.NewMockAdapter())
	cfg.AccountPool.Getenv = func(string) string { return "" }
	srv, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	})
	return srv
}

// A new sandbox has no Claude login. Its first turn must already go through
// the pool of the daemon that created it.
func TestSandboxUsesHubAccountPool(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	restorePoll := server.SetSandboxWaitPollIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restorePoll)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"account": r.Header.Get("X-Api-Key")})
	}))
	defer upstream.Close()

	boxDir := t.TempDir()
	box := startPoolServer(t, ctx, server.Config{DataDir: boxDir})
	hubDir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: hubDir, DisableKeychain: true, DisableEnv: true})
	hub := startPoolServer(t, ctx, server.Config{
		DataDir:         hubDir,
		Sandboxes:       sandbox.NewRegistry(secrets, newMockSandboxAdapter(t, protocol.SandboxProviderBoat, box)),
		NovadBinaryPath: stubNovadBinary(t),
		AccountPool:     accountpool.ServiceOptions{Client: upstream.Client()},
	})
	seedMockBoatOAuth(t, secrets, "boat_pool_relay_1234")
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	base := upstream.URL
	if _, err := cli.PoolConfigSet(ctx, protocol.PoolConfigUpdate{AnthropicUpstreamBaseURL: &base}); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.PoolAccountAdd(ctx, protocol.PoolAccountAddParams{
		Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: "sk-hub", Label: "hub",
	}); err != nil {
		t.Fatal(err)
	}

	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "box"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", created, err)
	}

	env, _, sig, routed := box.AccountPool().SessionRouting(ctx, "claude", "thread-1", box.HostID(), box.URL())
	if !routed {
		t.Fatalf("sandbox session is not pooled right after create: sig=%q", sig)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, env["ANTHROPIC_BASE_URL"]+"/v1/messages", strings.NewReader(`{"model":"claude-opus-5"}`))
	req.Header.Set("Authorization", "Bearer "+env["ANTHROPIC_AUTH_TOKEN"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Account string `json:"account"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != http.StatusOK || out.Account != "sk-hub" {
		t.Fatalf("status=%d account=%q", resp.StatusCode, out.Account)
	}
	if left, _ := filepath.Glob(filepath.Join(boxDir, "account-pool", "secrets", "account-*")); len(left) != 0 {
		t.Fatalf("account credentials must stay on the hub, found %v", left)
	}

	// Disconnecting must not hang on the relay.
	started := time.Now()
	if _, err := cli.HostDisconnect(ctx, created.Host.ID); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("disconnect took %s", took)
	}
}

func TestPoolRelayRequiresFullScope(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	srv := startPoolServer(t, ctx, server.Config{})
	httpClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	for token, want := range map[string]int{"": http.StatusUnauthorized, "nope": http.StatusUnauthorized, srv.Tokens().Agent: http.StatusForbidden} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL()+accountpool.RelayPath, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("status = %d, want %d", resp.StatusCode, want)
		}
	}
}
