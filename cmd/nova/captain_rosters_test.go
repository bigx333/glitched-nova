//go:build !android && !ios

package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// uiMu stands in for the UI thread: dispatched work and test reads of the
// AppState both hold it, so background roster fetches don't race the test.
var uiMu sync.Mutex

// onUI runs fn holding uiMu.
func onUI(fn func()) {
	uiMu.Lock()
	defer uiMu.Unlock()
	fn()
}

// waitUI polls cond on the "UI thread" until it holds or 3s pass.
func waitUI(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var ok bool
		onUI(func() { ok = cond() })
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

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
	backend.SetDispatcher(func(fn func()) {
		uiMu.Lock()
		defer uiMu.Unlock()
		fn()
	})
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
	onUI(func() {
		if _, ok := st.FindThread(crew.ID); ok {
			t.Fatal("precondition: subagent crew is expected to be absent from thread.list")
		}
	})
	working := func(wantTotal, wantWorking int) func() bool {
		return func() bool {
			if len(st.Captains) != 1 {
				return false
			}
			members, unresolved := st.CaptainCrew(st.Captains[0])
			n := 0
			for _, m := range members {
				if state.CrewWorking(m) {
					n++
				}
			}
			return len(members)+unresolved == wantTotal && n == wantWorking
		}
	}
	waitUI(t, "hydrate roster: crew 1 working 1", working(1, 1))

	if err := store.UpdateThreadRuntimeState(ctx, crew.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatalf("set crew idle: %v", err)
	}
	r := &cdcRefresher{ctx: ctx, backend: backend, state: st}
	r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
	waitUI(t, "threads-hint roster: crew 1 working 0", working(1, 0))
}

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

// twoCaptainHub seeds a hub with Captains "slow" and "fast", each with one
// subagent crew member, and swaps in a crewList that hangs for the slow one
// until released (or its context ends) and counts calls.
type twoCaptainHub struct {
	backend          *clientBackend
	st               *state.AppState
	slowID, fastID   string
	release          chan struct{}
	slowCalls, fastC atomic.Int32
}

func newTwoCaptainHub(ctx context.Context, t *testing.T, slowErr error) *twoCaptainHub {
	t.Helper()
	srv, backend, st := startRosterHub(ctx, t)
	store := srv.Store()
	h := &twoCaptainHub{backend: backend, st: st, release: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-h.release:
		default:
			close(h.release)
		}
	})
	for _, name := range []string{"slow", "fast"} {
		c, err := store.CreateThread(ctx, protocol.ThreadCreateParams{Title: name, Kind: protocol.ThreadKindCaptain})
		if err != nil {
			t.Fatalf("create captain: %v", err)
		}
		if _, err := store.CreateThread(ctx, protocol.ThreadCreateParams{Title: name + " crew", Kind: protocol.ThreadKindSubagent, CaptainID: c.ID, ParentThreadID: c.ID}); err != nil {
			t.Fatalf("create crew: %v", err)
		}
		if name == "slow" {
			h.slowID = c.ID
		} else {
			h.fastID = c.ID
		}
	}
	backend.rosterCallTimeout = 300 * time.Millisecond
	backend.crewList = func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
		if captainID == h.slowID {
			h.slowCalls.Add(1)
			if slowErr != nil {
				return nil, slowErr
			}
			select {
			case <-h.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			h.fastC.Add(1)
		}
		res, err := cli.CaptainCrewList(ctx, captainID)
		if err != nil {
			return nil, err
		}
		return res.Threads, nil
	}
	return h
}

// returnsWithin fails the test unless fn returns within d.
func returnsWithin(t *testing.T, what string, d time.Duration, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s blocked for more than %v", what, d)
	}
}

// A slow or offline host answering captain.crewList must not hold up the
// refresher loop (messages, requests, queue hints wait behind it), and the
// other Captains' rosters still land.
func TestSlowCrewListDoesNotBlockHintRefresh(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 10 * time.Second // the slow host hangs past any hint
	r := &cdcRefresher{ctx: ctx, backend: h.backend, state: h.st}
	returnsWithin(t, "threads hint refresh", time.Second, func() {
		r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
	})
	waitUI(t, "fast Captain's roster while the slow host hangs", func() bool {
		return len(h.st.CaptainRosters[h.fastID]) == 1
	})
}

// Hydrate paints first; rosters follow in their own dispatch.
func TestHydrateDoesNotWaitForCrewRosters(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 10 * time.Second
	returnsWithin(t, "Hydrate", 2*time.Second, func() {
		if err := h.backend.Hydrate(ctx, h.st); err != nil {
			t.Errorf("Hydrate: %v", err)
		}
	})
	close(h.release)
	waitUI(t, "slow Captain's roster after release", func() bool {
		return len(h.st.CaptainRosters[h.slowID]) == 1
	})
}

// One run transition emits both a threads and a runs hint; they refresh the
// same tables, so they must coalesce into one refresh (and one roster sweep).
func TestThreadsAndRunsHintsCoalesce(t *testing.T) {
	r := &cdcRefresher{pending: make(map[string]protocol.HintEvent), wakeCh: make(chan struct{}, 1)}
	r.enqueue(protocol.HintEvent{Table: protocol.TableThreads})
	r.enqueue(protocol.HintEvent{Table: protocol.TableRuns})
	if n := len(r.pending); n != 1 {
		t.Fatalf("pending refreshes = %d (%v), want 1", n, r.pending)
	}
}

// A host without captain.crewList answers NotFound; don't ask it again on
// every hint.
func TestCrewListBacksOffWhenMethodIsMissing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	missing := protocol.NewRPCError(protocol.ErrCodeNotFound, `unknown RPC method "captain.crewList"`, false)
	h := newTwoCaptainHub(ctx, t, missing)
	r := &cdcRefresher{ctx: ctx, backend: h.backend, state: h.st}
	for i := 1; i <= 3; i++ {
		r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
		deadline := time.Now().Add(3 * time.Second)
		for h.fastC.Load() < int32(i) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if n := h.slowCalls.Load(); n != 1 {
		t.Fatalf("captain.crewList asked of a host without it %d times over 3 hints, want 1", n)
	}
}

// Triggers that arrive while a sweep is running collapse into one trailing
// sweep with the latest Captain list.
func TestRosterSweepsAreSingleFlightWithOneTrailingRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 10 * time.Second
	cli, err := h.backend.ready()
	if err != nil {
		t.Fatal(err)
	}
	caps, err := cli.CaptainList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rs := h.backend.rosterSyncFor(h.st)
	rs.trigger(caps.Captains)
	for h.slowCalls.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	for range 3 {
		rs.trigger(caps.Captains)
		time.Sleep(30 * time.Millisecond)
	}
	if n := h.slowCalls.Load(); n != 1 {
		t.Fatalf("triggers during a running sweep started %d overlapping sweeps, want none", n-1)
	}
	close(h.release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		rs.mu.Lock()
		idle := !rs.running
		rs.mu.Unlock()
		if idle || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := h.slowCalls.Load(); n != 2 {
		t.Fatalf("sweeps hitting the slow host = %d, want 2 (the running one + one trailing)", n)
	}
}
