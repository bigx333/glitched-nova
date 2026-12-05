//go:build !android && !ios

package main

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Every hydration (first connect and each reconnect) reloads subscription
// usage from the hub's store, so deltas missed while offline are picked up.
func TestHydrateLoadsRateLimits(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})
	cli, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
		Token:           srv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	backend := newClientBackend(nil)
	backend.SetDispatcher(func(fn func()) { fn() })
	backend.SetClient(cli)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	if !st.RateLimitsFetchedAt().IsZero() {
		t.Fatal("usage loaded before hydrate")
	}
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	first := st.RateLimitsFetchedAt()
	if first.IsZero() {
		t.Fatal("hydrate must load provider.rateLimits")
	}
	// A reconnect to the same hub hydrates again: usage is fetched again.
	time.Sleep(2 * time.Millisecond)
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("second Hydrate: %v", err)
	}
	if !st.RateLimitsFetchedAt().After(first) {
		t.Fatal("a reconnect hydrate must refetch provider.rateLimits")
	}
}
