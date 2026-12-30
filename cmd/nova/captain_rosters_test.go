//go:build !android && !ios

package main

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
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

// The app knows which Captains the hub has no record of, from the first load and
// from each change since.
func TestUnrecordedCaptainsReachTheApp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	srv, backend, st := startRosterHub(ctx, t)
	// A sandbox that sleeps, with a Captain in it.
	if _, err := srv.Store().UpsertSandbox(ctx, protocol.SandboxInstance{ID: "sb", ProviderID: protocol.SandboxProviderBoat, HostID: "box", State: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Store().UpsertHost(ctx, protocol.Host{ID: "box", Name: "box", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped, Sandbox: &protocol.HostSandboxMeta{
		ProviderID: protocol.SandboxProviderBoat, SandboxID: "sb", SandboxState: "stopped", CachedThreads: []protocol.Thread{{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk"}},
	}}); err != nil {
		t.Fatal(err)
	}
	has := func() bool { return slices.Equal(st.UnrecordedCaptains, []string{"cap"}) }
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatal(err)
	}
	waitUI(t, "the first load", has)
	onUI(func() { st.UnrecordedCaptains = nil })
	(&cdcRefresher{ctx: ctx, backend: backend, state: st}).refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
	waitUI(t, "a change", has)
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
		if slices.ContainsFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == crew.ID }) {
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

// waitRosterIdle waits until rs has no sweep running or queued.
func waitRosterIdle(t *testing.T, rs *rosterSync) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rs.mu.Lock()
		idle := !rs.running && !rs.hasQueue
		rs.mu.Unlock()
		if idle {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("roster sweep still running after 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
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
// every hint, nor ask its other Captains, while Captains on other hosts keep
// refreshing.
func TestCrewListBacksOffWhenMethodIsMissing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	missing := protocol.NewRPCError(protocol.ErrCodeNotFound, `unknown RPC method "captain.crewList"`, false)
	h := newNCaptainHub(ctx, t, 3, func(int) bool { return false })
	oldA, local, oldC := h.ids[0], h.ids[1], h.ids[2]
	inner := h.backend.crewList
	h.backend.crewList = func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
		if captainID != local {
			h.mu.Lock()
			h.calls[captainID]++
			h.mu.Unlock()
			return nil, missing
		}
		return inner(ctx, cli, captainID)
	}
	rs := h.backend.rosterSyncFor(h.st)
	targets := rosterTargetsFor([]string{oldA, local}, "old-host", "")
	for i := range 3 {
		if i == 1 {
			targets = rosterTargetsFor([]string{oldA, local, oldC}, "old-host", "", "old-host")
		}
		rs.trigger(targets, h.st.HubEpoch())
		waitRosterIdle(t, rs)
	}
	if n := h.callsFor(oldA); n != 1 {
		t.Fatalf("captain.crewList asked of a host without it %d times over 3 hints, want 1", n)
	}
	if n := h.callsFor(oldC); n != 0 {
		t.Fatalf("another Captain on the muted host was asked %d times, want 0", n)
	}
	if n := h.callsFor(local); n != 3 {
		t.Fatalf("healthy Captain on another host asked %d times over 3 hints, want 3", n)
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
	rs.trigger(rosterTargets(caps.Captains), h.st.HubEpoch())
	for h.slowCalls.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	for range 3 {
		rs.trigger(rosterTargets(caps.Captains), h.st.HubEpoch())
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

// nCaptainHub seeds n Captains (each with one subagent crew member) and a
// crewList that hangs until released (or its context ends) for the IDs in
// hung, counting calls per Captain.
type nCaptainHub struct {
	backend *clientBackend
	st      *state.AppState
	ids     []string
	release chan struct{}
	mu      sync.Mutex
	calls   map[string]int
	// failOnRelease makes hung calls fail (no apply, so no dispatch) when
	// released.
	failOnRelease bool
}

func (h *nCaptainHub) callsFor(id string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[id]
}

func newNCaptainHub(ctx context.Context, t *testing.T, n int, hung func(i int) bool) *nCaptainHub {
	t.Helper()
	srv, backend, st := startRosterHub(ctx, t)
	store := srv.Store()
	h := &nCaptainHub{backend: backend, st: st, release: make(chan struct{}), calls: map[string]int{}}
	t.Cleanup(func() {
		select {
		case <-h.release:
		default:
			close(h.release)
		}
	})
	hungIDs := map[string]bool{}
	for i := range n {
		c, err := store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "cap", Kind: protocol.ThreadKindCaptain})
		if err != nil {
			t.Fatalf("create captain: %v", err)
		}
		if _, err := store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "crew", Kind: protocol.ThreadKindSubagent, CaptainID: c.ID, ParentThreadID: c.ID}); err != nil {
			t.Fatalf("create crew: %v", err)
		}
		h.ids = append(h.ids, c.ID)
		hungIDs[c.ID] = hung(i)
	}
	backend.crewList = func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
		h.mu.Lock()
		h.calls[captainID]++
		h.mu.Unlock()
		if hungIDs[captainID] {
			select {
			case <-h.release:
				if h.failOnRelease {
					return nil, errors.New("host went away")
				}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		res, err := cli.CaptainCrewList(ctx, captainID)
		if err != nil {
			return nil, err
		}
		return res.Threads, nil
	}
	return h
}

// captainsInOrder lists the hub's Captains in creation order.
func (h *nCaptainHub) captainsInOrder(ctx context.Context, t *testing.T) []protocol.Thread {
	t.Helper()
	cli, err := h.backend.ready()
	if err != nil {
		t.Fatal(err)
	}
	res, err := cli.CaptainList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]protocol.Thread{}
	for _, c := range res.Captains {
		byID[c.ID] = c
	}
	out := make([]protocol.Thread, 0, len(h.ids))
	for _, id := range h.ids {
		out = append(out, byID[id])
	}
	return out
}

// The refresher hands the sweep the same Captain list it then installs as
// st.Captains; the UI thread writes Captains in place (UpdateThreadCopies)
// when a card arrives. The sweep must work on its own copy. Run with -race.
func TestRosterSweepDoesNotShareTheCaptainSlice(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newNCaptainHub(ctx, t, 8, func(int) bool { return true })
	h.failOnRelease = true
	h.backend.rosterCallTimeout = 10 * time.Second
	caps := h.captainsInOrder(ctx, t)
	onUI(func() { h.st.Captains = caps })
	rs := h.backend.rosterSyncFor(h.st)
	rs.trigger(rosterTargets(caps), h.st.HubEpoch())
	for h.callsFor(h.ids[0]) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	// A card lands on the last Captain on the UI thread, unordered with the
	// sweep, which is still walking the list.
	last := h.ids[len(h.ids)-1]
	wrote := make(chan struct{})
	go onUI(func() {
		defer close(wrote)
		h.st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Kind: protocol.DeltaRuntimeRequest, ThreadID: last,
			RuntimeRequest: &protocol.RuntimeRequestDelta{Request: protocol.RuntimeRequest{ID: "card", ThreadID: last, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending}},
		}})
	})
	close(h.release)
	<-wrote
	deadline := time.Now().Add(5 * time.Second)
	for {
		rs.mu.Lock()
		idle := !rs.running
		rs.mu.Unlock()
		if idle || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	onUI(func() {
		if !h.st.Captains[len(caps)-1].NeedsAttention {
			t.Fatal("precondition: the card should mark the Captain")
		}
	})
}

// Four Captains on a hung host listed first must not hold every fetch slot
// while a healthy Captain waits: a slow host only delays its own Captains.
func TestHungCaptainsDoNotStarveAHealthyOne(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newNCaptainHub(ctx, t, 5, func(i int) bool { return i < 4 })
	h.backend.rosterCallTimeout = 10 * time.Second
	healthy := h.ids[4]
	start := time.Now()
	h.backend.rosterSyncFor(h.st).trigger(rosterTargets(h.captainsInOrder(ctx, t)), h.st.HubEpoch())
	waitUI(t, "healthy Captain's roster", func() bool { return len(h.st.CaptainRosters[healthy]) == 1 })
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("healthy roster took %v behind hung Captains", d)
	}
}

// Only "unknown RPC method" mutes a host; any other refusal is asked again
// on the next hint. A reconnect hydrate lifts the mute.
func TestRosterBackoffScopeAndReset(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var answer atomic.Value
	answer.Store(error(protocol.NewRPCError(protocol.ErrCodeForbidden, "forbidden", false)))
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.crewList = func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
		if captainID == h.slowID {
			h.slowCalls.Add(1)
			return nil, answer.Load().(error)
		}
		return nil, nil
	}
	r := &cdcRefresher{ctx: ctx, backend: h.backend, state: h.st}
	rs := h.backend.rosterSyncFor(h.st)
	for range 2 {
		r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
		waitRosterIdle(t, rs)
	}
	if n := h.slowCalls.Load(); n != 2 {
		t.Fatalf("Forbidden Captain asked %d times over 2 hints, want 2 (no back-off)", n)
	}
	answer.Store(error(protocol.NewRPCError(protocol.ErrCodeNotFound, `unknown RPC method "captain.crewList"`, false)))
	for range 2 {
		r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
		waitRosterIdle(t, rs)
	}
	if n := h.slowCalls.Load(); n != 3 {
		t.Fatalf("after unknown method the host was asked %d times in total, want 3 (muted after the first)", n)
	}
	if err := h.backend.Hydrate(ctx, h.st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	waitRosterIdle(t, rs)
	if n := h.slowCalls.Load(); n != 4 {
		t.Fatalf("after reconnect hydrate the muted host was asked %d times in total, want 4", n)
	}
}

// A trigger carrying the previous hub's epoch must not replace the new
// hub's queued list.
func TestRosterTriggerFromAnOlderHubIsDropped(t *testing.T) {
	st := state.NewAppState(nil)
	b := newClientBackend(nil)
	rs := b.rosterSyncFor(st)
	old := st.HubEpoch()
	st.ResetForHubSwitch()
	rs.mu.Lock()
	rs.running = true // hold the queue: no sweep goroutine
	rs.mu.Unlock()
	rs.trigger([]rosterTarget{{id: "new-hub-cap", hasCrew: true}}, st.HubEpoch())
	rs.trigger([]rosterTarget{{id: "old-hub-cap", hasCrew: true}}, old)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if len(rs.queued) != 1 || rs.queued[0].id != "new-hub-cap" {
		t.Fatalf("queued = %+v, want the new hub's list", rs.queued)
	}
}

// rosterTargetsFor lists ids as Captains with crew on the given hosts.
func rosterTargetsFor(ids []string, hosts ...string) []rosterTarget {
	out := make([]rosterTarget, len(ids))
	for i, id := range ids {
		out[i] = rosterTarget{id: id, hostID: hosts[i], hasCrew: true}
	}
	return out
}

// A reset (reconnect hydrate) during a sweep must not be undone by that
// sweep's late "unknown RPC method": the trailing sweep the reset asked for
// still asks the host.
func TestBackoffResetSurvivesTheSweepInFlight(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	missing := protocol.NewRPCError(protocol.ErrCodeNotFound, `unknown RPC method "captain.crewList"`, false)
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 5 * time.Second
	h.backend.crewList = func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
		if captainID == h.slowID && h.slowCalls.Add(1) == 1 {
			<-h.release // the first answer arrives after the reset
		}
		return nil, missing
	}
	rs := h.backend.rosterSyncFor(h.st)
	targets := rosterTargetsFor([]string{h.slowID}, "")
	rs.trigger(targets, h.st.HubEpoch())
	for h.slowCalls.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	// What Hydrate does after a reconnect, while the old call is in flight.
	rs.resetBackoffs()
	rs.trigger(targets, h.st.HubEpoch())
	close(h.release)
	waitRosterIdle(t, rs)
	if n := h.slowCalls.Load(); n != 2 {
		t.Fatalf("after a reset mid-sweep the host was asked %d times, want 2 (the reset's trailing sweep must ask again)", n)
	}
}

// A Captain whose host always times out costs one call per hint and never
// delays a healthy Captain: the healthy roster lands while the slow call is
// still running. Nothing outlives the sweeps.
func TestTimingOutCaptainIsAskedEachHintWithoutDelayingOthers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 400 * time.Millisecond
	inner := h.backend.crewList
	var active, slowActive atomic.Int32
	// The fast call waits for the slow one to be running (failed Captains
	// launch last, so the fast one could otherwise finish first).
	h.backend.crewList = func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
		active.Add(1)
		defer active.Add(-1)
		if captainID == h.slowID {
			slowActive.Add(1)
			defer slowActive.Add(-1)
		} else {
			for slowActive.Load() == 0 {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
		return inner(ctx, cli, captainID)
	}
	// Count fresh healthy rosters applied while the slow call is running.
	var lastFast *protocol.Thread
	var whileSlow atomic.Int32
	h.backend.SetDispatcher(func(fn func()) {
		onUI(func() {
			fn()
			if r := h.st.CaptainRosters[h.fastID]; len(r) == 1 && &r[0] != lastFast {
				lastFast = &r[0]
				if slowActive.Load() > 0 {
					whileSlow.Add(1)
				}
			}
		})
	})
	r := &cdcRefresher{ctx: ctx, backend: h.backend, state: h.st}
	rs := h.backend.rosterSyncFor(h.st)
	const hints = 3
	for i := range hints {
		r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
		waitUI(t, "healthy roster applied while the slow call runs", func() bool { return whileSlow.Load() == int32(i+1) })
		waitRosterIdle(t, rs)
		for active.Load() > 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if n := h.slowCalls.Load(); n != hints {
		t.Fatalf("timing-out Captain asked %d times over %d hints, want %d", n, hints, hints)
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.running || rs.hasQueue || len(rs.inflight) != 0 || !rs.failed[h.slowID] {
		t.Fatalf("after the calls: running=%v queued=%v inflight=%v failed=%v; want idle, nothing in flight, slow Captain marked failed", rs.running, rs.hasQueue, rs.inflight, rs.failed[h.slowID])
	}
}

// A list queued behind a running sweep belongs to the hub it was listed on;
// after a hub switch the loop drops it instead of sweeping it.
func TestQueuedRosterListIsDroppedAfterAHubSwitch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	rs := h.backend.rosterSyncFor(h.st)
	rs.mu.Lock()
	rs.running = true // hold the queue: no sweep goroutine
	rs.mu.Unlock()
	rs.trigger(rosterTargetsFor([]string{h.slowID, h.fastID}, "", ""), h.st.HubEpoch())
	onUI(h.st.ResetForHubSwitch)
	rs.loop()
	if n := h.slowCalls.Load() + h.fastC.Load(); n != 0 {
		t.Fatalf("old hub's queued list swept after a hub switch: %d crewList calls, want 0", n)
	}
}

// Captains whose last fetch failed launch after healthy ones.
func TestFailedCaptainsLaunchLast(t *testing.T) {
	rs := newClientBackend(nil).rosterSyncFor(state.NewAppState(nil))
	rs.failed["a"], rs.failed["c"] = true, true
	_, due := rs.dueTargets(rosterTargetsFor([]string{"a", "b", "c", "d"}, "", "", "", ""), time.Now())
	var got []string
	for _, t := range due {
		got = append(got, t.id)
	}
	if want := []string{"b", "d", "a", "c"}; !slices.Equal(got, want) {
		t.Fatalf("launch order = %v, want %v", got, want)
	}
}

// A slow call that outlives its slot hold (but not its timeout) still
// applies its roster when it finally answers.
func TestSlotReleasedCallStillAppliesItsLateSuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 5 * time.Second
	rs := h.backend.rosterSyncFor(h.st)
	rs.trigger(rosterTargetsFor([]string{h.slowID, h.fastID}, "", ""), h.st.HubEpoch())
	time.Sleep(rosterSlotHold + 300*time.Millisecond)
	close(h.release)
	waitUI(t, "slow Captain's late roster", func() bool {
		return len(h.st.CaptainRosters[h.slowID]) == 1
	})
}

// With no Captain crew there is nothing to fetch: Hydrate resolves rosters
// inline and leaves no background sweep writing to the AppState. Headless
// callers (no window, no dispatcher) apply on their own goroutine.
func TestHydrateWithoutCrewStartsNoBackgroundSweep(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	srv, backend, st := startRosterHub(ctx, t)
	captain, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Captain", Kind: protocol.ThreadKindCaptain})
	if err != nil {
		t.Fatalf("create captain: %v", err)
	}
	// Dispatches from any goroutine but Hydrate's wait until Hydrate has
	// returned, so a background sweep can't finish before the checks.
	var hydrateG atomic.Value // the goroutine running Hydrate
	hydrateG.Store("")
	gate := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(open)
	var background atomic.Int32
	backend.SetDispatcher(func(fn func()) {
		if goroutineID() != hydrateG.Load().(string) {
			background.Add(1)
			<-gate
		}
		onUI(fn)
	})
	returnsWithin(t, "Hydrate", 5*time.Second, func() {
		hydrateG.Store(goroutineID())
		if err := backend.Hydrate(ctx, st); err != nil {
			t.Errorf("Hydrate: %v", err)
		}
	})
	rs := backend.rosterSyncFor(st)
	rs.mu.Lock()
	running := rs.running
	rs.mu.Unlock()
	var resolved bool
	onUI(func() { _, resolved = st.CaptainRosters[captain.ID] })
	if running || !resolved {
		t.Fatalf("after Hydrate: sweep running=%v, crewless Captain resolved=%v; want resolved inline with nothing running", running, resolved)
	}
	open()
	time.Sleep(50 * time.Millisecond)
	if n := background.Load(); n != 0 {
		t.Fatalf("%d UI dispatches from background goroutines, want 0", n)
	}
}

// goroutineID parses the current goroutine's id from its stack header.
func goroutineID() string {
	buf := make([]byte, 64)
	buf = buf[:runtime.Stack(buf, false)]
	f := strings.Fields(string(buf))
	return f[1]
}

// While one host hangs, hints keep arriving (no waiting for idle). Each one
// must refresh the healthy Captain within one sweep; the hung Captain keeps
// at most one call in flight.
func TestHungHostDoesNotDelayLaterHints(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 20 * time.Second
	inner := h.backend.crewList
	var slowNow, slowMax atomic.Int32
	h.backend.crewList = func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
		if captainID == h.slowID {
			n := slowNow.Add(1)
			defer slowNow.Add(-1)
			for m := slowMax.Load(); n > m && !slowMax.CompareAndSwap(m, n); m = slowMax.Load() {
			}
		}
		return inner(ctx, cli, captainID)
	}
	r := &cdcRefresher{ctx: ctx, backend: h.backend, state: h.st}
	const hints = 5
	for i := range hints {
		before := h.fastC.Load()
		r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
		deadline := time.Now().Add(3 * time.Second)
		for h.fastC.Load() == before {
			if time.Now().After(deadline) {
				t.Fatalf("hint %d: healthy Captain not refreshed while the slow call hangs (slow calls %d)", i+1, h.slowCalls.Load())
			}
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if m := slowMax.Load(); m > 1 {
		t.Fatalf("hung Captain had %d calls in flight at once, want at most 1", m)
	}
	if n := h.slowCalls.Load(); n != 1 {
		t.Fatalf("hung Captain asked %d times while its call was outstanding, want 1", n)
	}
	close(h.release)
	waitUI(t, "hung Captain's late roster", func() bool { return len(h.st.CaptainRosters[h.slowID]) == 1 })
}

// failed only orders launches; Captains no longer listed drop out of it.
func TestFailedIsPrunedForUnlistedCaptains(t *testing.T) {
	rs := newClientBackend(nil).rosterSyncFor(state.NewAppState(nil))
	rs.failed["gone"], rs.failed["kept"] = true, true
	rs.dueTargets(rosterTargetsFor([]string{"kept"}, ""), time.Now())
	if rs.failed["gone"] || !rs.failed["kept"] {
		t.Fatalf("failed = %v, want only the listed Captain", rs.failed)
	}
}

// versionedSlowCrew makes the slow Captain's first call hang until release
// and answer roster "v1"; later calls answer "v2" at once (its crew changed
// while the first call was out).
func versionedSlowCrew(h *twoCaptainHub) {
	inner := h.backend.crewList
	h.backend.crewList = func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
		if captainID != h.slowID {
			return inner(ctx, cli, captainID)
		}
		if h.slowCalls.Add(1) == 1 {
			select {
			case <-h.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []protocol.Thread{{ID: "v1"}}, nil
		}
		return []protocol.Thread{{ID: "v2"}}, nil
	}
}

func slowRosterIs(h *twoCaptainHub, id string) func() bool {
	return func() bool {
		r := h.st.CaptainRosters[h.slowID]
		return len(r) == 1 && r[0].ID == id
	}
}

// A hint that arrives while a Captain's call is out skips that Captain; when
// the call returns, the Captain is asked once more so the change the hint
// announced isn't lost.
func TestHintDuringAnInFlightCallIsNotLost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 10 * time.Second
	versionedSlowCrew(h)
	r := &cdcRefresher{ctx: ctx, backend: h.backend, state: h.st}
	rs := h.backend.rosterSyncFor(h.st)
	r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
	for h.slowCalls.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	// The crew changes; this hint's sweep skips the in-flight Captain.
	r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads})
	waitRosterIdle(t, rs)
	close(h.release)
	waitUI(t, "slow Captain's newer roster", slowRosterIs(h, "v2"))
	waitRosterIdle(t, rs)
	if n := h.slowCalls.Load(); n != 2 {
		t.Fatalf("slow Captain asked %d times, want 2 (one follow-up)", n)
	}
}

// Same on reconnect: Hydrate during an outstanding call still ends with a
// fresh roster for that Captain.
func TestHydrateDuringAnInFlightCallRefetchesThatCaptain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newTwoCaptainHub(ctx, t, nil)
	h.backend.rosterCallTimeout = 10 * time.Second
	versionedSlowCrew(h)
	rs := h.backend.rosterSyncFor(h.st)
	if err := h.backend.Hydrate(ctx, h.st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	for h.slowCalls.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	if err := h.backend.Hydrate(ctx, h.st); err != nil { // reconnect
		t.Fatalf("Hydrate: %v", err)
	}
	waitRosterIdle(t, rs)
	close(h.release)
	waitUI(t, "slow Captain's roster after reconnect", slowRosterIs(h, "v2"))
	waitRosterIdle(t, rs)
	if n := h.slowCalls.Load(); n != 2 {
		t.Fatalf("slow Captain asked %d times, want 2 (one follow-up)", n)
	}
}

// The follow-up for a skipped in-flight Captain belongs to the hub and list
// that skipped it: none after a hub switch, on a muted host, or once the
// Captain has no crew.
func TestInFlightFollowUpIsDroppedWhenNoLongerWanted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after func(h *twoCaptainHub, rs *rosterSync)
	}{
		{"hub switch", func(h *twoCaptainHub, rs *rosterSync) { onUI(h.st.ResetForHubSwitch) }},
		{"host muted", func(h *twoCaptainHub, rs *rosterSync) {
			rs.mu.Lock()
			rs.missingAt[""] = time.Now().Add(time.Hour)
			rs.mu.Unlock()
		}},
		{"crew gone", func(h *twoCaptainHub, rs *rosterSync) {
			rs.trigger([]rosterTarget{{id: h.slowID}, {id: h.fastID, hasCrew: true}}, h.st.HubEpoch())
			waitRosterIdle(t, rs)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			h := newTwoCaptainHub(ctx, t, nil)
			h.backend.rosterCallTimeout = 10 * time.Second
			versionedSlowCrew(h)
			rs := h.backend.rosterSyncFor(h.st)
			targets := rosterTargetsFor([]string{h.slowID, h.fastID}, "", "")
			rs.trigger(targets, h.st.HubEpoch())
			for h.slowCalls.Load() < 1 {
				time.Sleep(5 * time.Millisecond)
			}
			rs.trigger(targets, h.st.HubEpoch()) // marks the slow Captain stale
			waitRosterIdle(t, rs)
			tc.after(h, rs)
			close(h.release)
			deadline := time.Now().Add(time.Second)
			for {
				rs.mu.Lock()
				out := rs.inflight[h.slowID]
				rs.mu.Unlock()
				if !out || time.Now().After(deadline) {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(100 * time.Millisecond)
			if n := h.slowCalls.Load(); n != 1 {
				t.Fatalf("slow Captain asked %d times, want 1 (no follow-up)", n)
			}
		})
	}
}

// A trigger that lands between a follow-up's decision and its call must not
// be overtaken: the follow-up's list is the older one, so its generation
// must be too, or it would prune the newer list's Captains and bring back
// the ones it dropped.
func TestFollowUpDoesNotOvertakeANewerList(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newNCaptainHub(ctx, t, 3, func(i int) bool { return i == 0 })
	h.backend.rosterCallTimeout = 10 * time.Second
	s, k, x := h.ids[0], h.ids[1], h.ids[2]
	l1 := rosterTargetsFor([]string{s, k}, "", "")
	l2 := rosterTargetsFor([]string{k, x}, "", "") // drops S, adds X
	rs := h.backend.rosterSyncFor(h.st)
	rs.trigger(l1, h.st.HubEpoch())
	for h.callsFor(s) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	rs.trigger(l1, h.st.HubEpoch()) // skips in-flight S: marks it stale
	waitRosterIdle(t, rs)
	rs.followUpHook = func() {
		rs.trigger(l2, h.st.HubEpoch())
		waitRosterIdle(t, rs)
		waitUI(t, "X's roster from the newer list", func() bool { return len(h.st.CaptainRosters[x]) == 1 })
	}
	close(h.release)
	for h.callsFor(s) < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	waitRosterIdle(t, rs)
	for {
		rs.mu.Lock()
		out := rs.inflight[s]
		rs.mu.Unlock()
		if !out {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	onUI(func() {
		if _, ok := h.st.CaptainRosters[s]; ok {
			t.Error("S, dropped by the newer list, was brought back by the follow-up")
		}
		if len(h.st.CaptainRosters[x]) != 1 {
			t.Error("X, added by the newer list, was pruned by the follow-up")
		}
	})
}

// A folder is renamed right after another one, or a tag, is deleted: the threads
// that had it are still read again, once.
func TestDeletedFolderSurvivesTheNextHint(t *testing.T) {
	for _, table := range []string{protocol.TableFolders, protocol.TableTags} {
		r := &cdcRefresher{pending: make(map[string]protocol.HintEvent), wakeCh: make(chan struct{}, 1)}
		r.enqueue(protocol.HintEvent{Table: table, Op: protocol.HintUpdate})
		if len(r.pending) != 1 {
			t.Errorf("%s: a change alone asks for %v", table, r.pending)
		}
		r.enqueue(protocol.HintEvent{Table: table, Op: protocol.HintDelete})
		r.enqueue(protocol.HintEvent{Table: table, Op: protocol.HintUpdate})
		if _, ok := r.pending[protocol.TableThreads]; !ok {
			t.Errorf("%s: the threads aren't read again: %v", table, r.pending)
		}
		r.enqueue(protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintUpdate})
		if len(r.pending) != 2 {
			t.Errorf("%s: the threads are read more than once: %v", table, r.pending)
		}
	}
}
