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

// startRosterHub starts a real hub and returns it with a connected backend
// and an empty AppState.
func startRosterHub(ctx context.Context, t *testing.T) (*server.Server, *clientBackend, *state.AppState) {
	t.Helper()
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
	return srv, backend, st
}

// Subagent-kind crew never come back from thread.list, so the sidebar's crew
// status depends on the roster fetched alongside the Captains: on hydrate
// and again on every threads hint.
func TestCaptainRostersLoadSubagentCrewOnHydrateAndHint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, backend, st := startRosterHub(ctx, t)
	store := srv.Store()
	captain, err := store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Captain", Kind: protocol.ThreadKindCaptain})
	if err != nil {
		t.Fatalf("create captain: %v", err)
	}
	crew, err := store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "crew", Kind: protocol.ThreadKindSubagent, CaptainID: captain.ID, ParentThreadID: captain.ID})
	if err != nil {
		t.Fatalf("create crew: %v", err)
	}
	if err := store.UpdateThreadRuntimeState(ctx, crew.ID, protocol.ThreadStatusWorking, "", false); err != nil {
		t.Fatalf("set crew working: %v", err)
	}

	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if _, ok := st.FindThread(crew.ID); ok {
		t.Fatal("precondition: subagent crew is expected to be absent from thread.list")
	}
	working := func() (int, int) {
		t.Helper()
		if len(st.Captains) != 1 {
			t.Fatalf("captains = %+v", st.Captains)
		}
		members, unresolved := st.CaptainCrew(st.Captains[0])
		n := 0
		for _, m := range members {
			if state.CrewWorking(m) {
				n++
			}
		}
		return len(members) + unresolved, n
	}
	if total, n := working(); total != 1 || n != 1 {
		t.Fatalf("after hydrate: crew %d working %d, want 1/1", total, n)
	}

	if err := store.UpdateThreadRuntimeState(ctx, crew.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatalf("set crew idle: %v", err)
	}
	r := &cdcRefresher{ctx: ctx, backend: backend, state: st}
	r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
	if total, n := working(); total != 1 || n != 0 {
		t.Fatalf("after threads hint: crew %d working %d, want 1/0", total, n)
	}
}

// A hub restart dismisses pending permission requests without any event.
// The reconnect hydrate must drop them, or the thread stays "Needs you".
func TestHydrateDropsPendingRequestsTheHubNoLongerHas(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	srv, backend, st := startRosterHub(ctx, t)
	store := srv.Store()
	th, err := store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "plain"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	req, err := store.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{ThreadID: th.ID, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash"})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if err := store.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWaiting, "", true); err != nil {
		t.Fatalf("mark waiting: %v", err)
	}
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if len(st.PendingRequestsFor(th.ID)) != 1 {
		t.Fatalf("precondition: pending request not loaded")
	}

	// What engine recovery does on restart: dismiss and settle, no hint.
	if err := store.DismissRuntimeRequest(ctx, req.ID); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if err := store.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("reconnect Hydrate: %v", err)
	}
	if n := len(st.PendingRequestsFor(th.ID)); n != 0 {
		t.Fatalf("stale pending requests after reconnect: %d", n)
	}
	got, _ := st.FindThread(th.ID)
	if got.NeedsAttention || got.Status == protocol.ThreadStatusWaiting {
		t.Fatalf("thread still needs you after reconnect: %+v", *got)
	}
}
