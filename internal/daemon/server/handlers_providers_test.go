package server_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestServer_ProviderCapabilities(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dataDir := filepath.Join(t.TempDir(), "data")
	mockAdapter := provider.NewMockAdapter()
	reg := provider.NewRegistry(mockAdapter)

	srv, err := server.New(server.Config{
		DataDir:                 dataDir,
		Version:                 "1.0.0",
		ListenAddr:              "127.0.0.1:0",
		Registry:                reg,
		SkipLock:                true,
		SkipWriteFiles:          true,
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer srv.Shutdown(context.Background())

	fullCli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentCli := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	var agentCaps protocol.ProviderCapabilitiesResult
	if err := agentCli.Call(ctx, protocol.MethodProviderCapabilities, protocol.ProviderCapabilitiesParams{}, &agentCaps); err != nil {
		t.Fatalf("ScopeAgent provider.capabilities: %v", err)
	}
	if len(agentCaps.Providers) != 1 || agentCaps.Providers[0].ID != mockAdapter.DriverID() {
		t.Fatalf("unexpected provider.capabilities result: %+v", agentCaps.Providers)
	}
	p0 := agentCaps.Providers[0]
	if !p0.Available || !p0.Authenticated || len(p0.Models) == 0 || !p0.Capabilities.Streaming {
		t.Fatalf("expected populated capabilities summary, got %+v", p0)
	}

	var refreshedCaps protocol.ProviderCapabilitiesResult
	if err := fullCli.Call(ctx, protocol.MethodProviderCapabilities, protocol.ProviderCapabilitiesParams{Refresh: true}, &refreshedCaps); err != nil {
		t.Fatalf("provider.capabilities(refresh=true): %v", err)
	}
	if len(refreshedCaps.Providers) != 1 || len(refreshedCaps.Providers[0].Models) == 0 {
		t.Fatalf("unexpected refreshed provider.capabilities: %+v", refreshedCaps.Providers)
	}
}
