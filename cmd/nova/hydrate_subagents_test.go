//go:build !android && !ios

package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Hydration loads subagents into their own list, so the sidebar can nest
// them under their parents while the top-level thread list leaves them out.
func TestHydrateLoadsSubagentsApartFromThreads(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Version: "0.1.0-test", Registry: provider.NewRegistry()})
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
		HTTPURL: srv.URL(), WSURL: srv.WSURL(), Token: srv.Tokens().Full, Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion,
	}})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	parent, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	sub, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, ParentThreadID: parent.ID})
	if err != nil {
		t.Fatalf("create subagent: %v", err)
	}

	backend := newClientBackend(nil)
	backend.SetDispatcher(func(fn func()) { fn() })
	backend.SetClient(cli)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	hasID := func(list []protocol.Thread, id string) bool {
		return slices.ContainsFunc(list, func(th protocol.Thread) bool { return th.ID == id })
	}
	if !hasID(st.Threads, parent.ID) || hasID(st.Threads, sub.ID) {
		t.Fatalf("Threads = %+v, want the parent without the subagent", st.Threads)
	}
	if subs := st.SubagentsForParent(parent.ID); len(subs) != 1 || subs[0].ID != sub.ID {
		t.Fatalf("SubagentsForParent = %+v, want %s", subs, sub.ID)
	}
}
