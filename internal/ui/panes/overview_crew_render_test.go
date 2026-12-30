package panes_test

import (
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// crewBackend serves captain.crew.list with crew that the desktop thread cache
// never holds (kind=subagent), mirroring the real hub behaviour.
type crewBackend struct {
	state.BaseBackend
	mu      sync.Mutex
	crew    []protocol.Thread
	crewErr error
	block   chan struct{}
	calls   int
}

func (b *crewBackend) Call(_ context.Context, method string, _ any, result any) error {
	b.mu.Lock()
	block := b.block
	b.mu.Unlock()
	if block != nil {
		<-block
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch method {
	case protocol.MethodThreadChildren:
		return nil
	case protocol.MethodCaptainCrewList:
		b.calls++
		if b.crewErr != nil {
			return b.crewErr
		}
		if res, ok := result.(*protocol.ThreadListResult); ok {
			res.Threads = append([]protocol.Thread(nil), b.crew...)
			res.Total = len(b.crew)
		}
		return nil
	default:
		return state.ErrBackendUnavailable
	}
}

func crewCaptainState(be state.Backend) (*state.AppState, string) {
	st := state.NewAppState(be)
	tid := "thr_cap"
	st.Projects = []protocol.Project{{ID: "proj-1", Name: "Client Portal", RootPath: "/tmp/client-portal"}}
	st.Threads = []protocol.Thread{{
		ID:          tid,
		Kind:        protocol.ThreadKindCaptain,
		ProjectID:   "proj-1",
		Title:       "Client Portal",
		Branch:      "glitched-nova/Client-Portal",
		ModelID:     "claude-opus-5-5",
		Status:      protocol.ThreadStatusIdle,
		CaptainMeta: &protocol.CaptainMeta{Alias: "Client Portal", CrewIDs: []string{"thr_7d8674b9"}},
	}}
	return st, tid
}

func pump(tt *ui.Tester, until func() bool) {
	for i := 0; i < 100; i++ {
		tt.Frame()
		if until() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func saveProof(t *testing.T, name string, img *image.RGBA) {
	t.Helper()
	dir := os.Getenv("NOVA_PROOF_DIR")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
}

func crewView(mgr *panes.Manager, st *state.AppState, tid string) func() {
	tab := state.PaneTab{ID: "tab-ov", Kind: state.PaneOverview, Title: "Overview", Closable: true}
	return func() {
		theme.ApplyTheme(true, s.Color{})
		mgr.RenderPane(st, tid, tab, "side", true)
	}
}

func TestOverviewShowsSubagentCrewLive(t *testing.T) {
	be := &crewBackend{
		block: make(chan struct{}),
		crew: []protocol.Thread{{
			ID: "thr_7d8674b9", Kind: protocol.ThreadKindSubagent, CaptainID: "thr_cap", ParentThreadID: "thr_cap",
			Title: "OK-215: fix deferred minors (no push)", Status: protocol.ThreadStatusWorking,
		}},
	}
	st, tid := crewCaptainState(be)
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(crewView(mgr, st, tid), 720, 640)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	tt.Frame()

	// 1. Loading: the Captain reports crew but the roster isn't back yet → no "0"/empty copy.
	if !tt.HasText("Loading crew…") || tt.HasText("No crew threads assigned to this Captain yet.") {
		t.Fatalf("expected loading state; texts=%q", tt.Texts())
	}
	saveProof(t, "01-loading.png", tt.Image())

	// 2. Roster arrives: subagent crew (absent from st.Threads) is listed as working.
	close(be.block)
	be.mu.Lock()
	be.block = nil
	be.mu.Unlock()
	pump(tt, func() bool { return tt.HasText("OK-215: fix deferred minors (no push)") })
	for _, want := range []string{"OK-215: fix deferred minors (no push)", "1 working", "working"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q; texts=%q", want, tt.Texts())
		}
	}
	saveProof(t, "02-crew-working.png", tt.Image())

	// 3. Live update: hub reports a thread change (ThreadsSeq bump) → status refreshes.
	be.mu.Lock()
	be.crew[0].Status = protocol.ThreadStatusIdle
	be.mu.Unlock()
	st.ThreadsSeq++
	st.Touch(state.DomainThreads)
	pump(tt, func() bool { return !tt.HasText("1 working") })
	// The "working" status badge only exists on the crew row (Captain is idle).
	if tt.HasText("1 working") || tt.HasText("working") {
		t.Fatalf("expected crew to refresh to idle; texts=%q", tt.Texts())
	}
	saveProof(t, "03-crew-idle-after-refresh.png", tt.Image())

	// 4. A later failed refresh is surfaced alongside the stale row, with Retry.
	be.mu.Lock()
	be.crewErr = errors.New("hub unreachable")
	be.mu.Unlock()
	st.ThreadsSeq++
	st.Touch(state.DomainThreads)
	pump(tt, func() bool { return tt.HasText("Couldn't load crew: hub unreachable") })
	if !tt.HasText("Couldn't load crew: hub unreachable") || !tt.HasText("OK-215: fix deferred minors (no push)") {
		t.Fatalf("expected error shown with stale row; texts=%q", tt.Texts())
	}
	saveProof(t, "05-error-after-success.png", tt.Image())
	be.mu.Lock()
	be.crewErr = nil
	be.mu.Unlock()
	if err := tt.Click("Retry"); err != nil {
		t.Fatalf("click retry: %v", err)
	}
	pump(tt, func() bool { return !tt.HasText("Couldn't load crew: hub unreachable") })
	if tt.HasText("Couldn't load crew: hub unreachable") {
		t.Fatalf("expected retry to clear error; texts=%q", tt.Texts())
	}

	// Clicking the crew row opens it as a task pane.
	if err := tt.Click("OK-215: fix deferred minors (no push)"); err != nil {
		t.Fatalf("click crew: %v", err)
	}
	leaf := st.LayoutForThread(tid).Root.FindNode("side")
	if leaf == nil || leaf.ActiveTab() == nil || leaf.ActiveTab().ResourceID != "thr_7d8674b9" {
		t.Fatalf("expected crew pane opened, got %+v", leaf)
	}
}

func TestOverviewCrewErrorState(t *testing.T) {
	be := &crewBackend{crewErr: errors.New("hub unreachable")}
	st, tid := crewCaptainState(be)
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(crewView(mgr, st, tid), 720, 640)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	pump(tt, func() bool { return tt.HasText("Couldn't load crew: hub unreachable") })
	if !tt.HasText("Couldn't load crew: hub unreachable") || tt.HasText("No crew threads assigned to this Captain yet.") {
		t.Fatalf("expected error state; texts=%q", tt.Texts())
	}
	saveProof(t, "04-error.png", tt.Image())
}

func TestOverviewMixedCrewShowsLoadingUntilRosterArrives(t *testing.T) {
	be := &crewBackend{
		block: make(chan struct{}),
		crew: []protocol.Thread{
			{ID: "thr_plain", CaptainID: "thr_cap", Title: "Docs polish", Status: protocol.ThreadStatusIdle},
			{ID: "thr_7d8674b9", Kind: protocol.ThreadKindSubagent, CaptainID: "thr_cap", Title: "OK-215 crew", Status: protocol.ThreadStatusWorking},
		},
	}
	st, tid := crewCaptainState(be)
	st.Threads[0].CaptainMeta.CrewIDs = []string{"thr_plain", "thr_7d8674b9"}
	st.Threads = append(st.Threads, protocol.Thread{ID: "thr_plain", CaptainID: tid, Title: "Docs polish", Status: protocol.ThreadStatusIdle})
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(crewView(mgr, st, tid), 720, 640)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	tt.Frame()
	if !tt.HasText("Docs polish") || !tt.HasText("Loading crew…") || tt.HasText("1") {
		t.Fatalf("expected cached row + loading, no partial count; texts=%q", tt.Texts())
	}
	close(be.block)
	be.mu.Lock()
	be.block = nil
	be.mu.Unlock()
	pump(tt, func() bool { return tt.HasText("OK-215 crew") })
	if !tt.HasText("2") || tt.HasText("Loading crew…") {
		t.Fatalf("expected full roster of 2; texts=%q", tt.Texts())
	}
}

// childrenBackend serves thread.children for a plain (non-Captain) thread.
type childrenBackend struct {
	state.BaseBackend
	children []protocol.Thread
}

func (b *childrenBackend) Call(_ context.Context, method string, _ any, result any) error {
	if method != protocol.MethodThreadChildren {
		return state.ErrBackendUnavailable
	}
	if res, ok := result.(*protocol.ThreadChildrenResult); ok {
		res.Children = append([]protocol.Thread(nil), b.children...)
	}
	return nil
}

func TestOverviewSubagentsHidesArchivedChildren(t *testing.T) {
	const tid = "thr_main"
	be := &childrenBackend{children: []protocol.Thread{
		{ID: "thr_c1", ParentThreadID: tid, Kind: protocol.ThreadKindSubagent, Title: "Live fetched task", Status: protocol.ThreadStatusIdle},
		{ID: "thr_c2", ParentThreadID: tid, Kind: protocol.ThreadKindSubagent, Title: "Archived fetched task", Status: protocol.ThreadStatusIdle, Archived: true},
	}}
	st := state.NewAppState(be)
	st.Projects = []protocol.Project{{ID: "proj-1", Name: "P", RootPath: "/tmp/p"}}
	st.Threads = []protocol.Thread{
		{ID: tid, ProjectID: "proj-1", Title: "Main", Status: protocol.ThreadStatusIdle},
		{ID: "thr_c3", ParentThreadID: tid, Kind: protocol.ThreadKindSideThread, Title: "Archived cached side", Status: protocol.ThreadStatusIdle, Archived: true},
	}
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(crewView(mgr, st, tid), 720, 640)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	pump(tt, func() bool { return tt.HasText("Live fetched task") })
	if !tt.HasText("Live fetched task") {
		t.Fatalf("expected unarchived child listed; texts=%q", tt.Texts())
	}
	for _, gone := range []string{"Archived fetched task", "Archived cached side"} {
		if tt.HasText(gone) {
			t.Fatalf("archived child %q still listed; texts=%q", gone, tt.Texts())
		}
	}
}

// Answering a subagent crew member's card in the app updates the shared
// roster copy (UpdateThreadCopies); the Overview crew card must show that
// at once rather than its own fetched roster until the next refetch.
func TestOverviewCrewCardClearsWaitingOnAnswer(t *testing.T) {
	waiting := protocol.Thread{
		ID: "thr_7d8674b9", Kind: protocol.ThreadKindSubagent, CaptainID: "thr_cap", ParentThreadID: "thr_cap",
		Title: "OK-215: fix deferred minors (no push)", Status: protocol.ThreadStatusWaiting, NeedsAttention: true,
	}
	be := &crewBackend{crew: []protocol.Thread{waiting}}
	st, tid := crewCaptainState(be)
	st.Captains = []protocol.Thread{st.Threads[0]}
	st.ApplyCaptainRosters(st.Captains, map[string][]protocol.Thread{tid: {waiting}}, st.NextRosterGen(), st.RequestsSeq())
	delta := func(status protocol.RuntimeRequestStatus) {
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Kind: protocol.DeltaRuntimeRequest, ThreadID: waiting.ID,
			RuntimeRequest: &protocol.RuntimeRequestDelta{Request: protocol.RuntimeRequest{ID: "req-1", ThreadID: waiting.ID, Kind: protocol.RequestKindClarify, Status: status, Title: "Pick a base"}},
		}})
	}
	delta(protocol.RequestStatusPending)
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(crewView(mgr, st, tid), 720, 640)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	pump(tt, func() bool { return tt.HasText(waiting.Title) && tt.HasText("waiting") })
	if !tt.HasText("waiting") {
		t.Fatalf("precondition: crew shown waiting; texts=%q", tt.Texts())
	}

	delta(protocol.RequestStatusResolved)
	tt.Frame()
	if tt.HasText("waiting") {
		t.Fatalf("answered crew member still shown waiting; texts=%q", tt.Texts())
	}
}

// With the shared roster present (the sidebar's sync keeps it fresh), the
// Overview must not fetch captain.crewList itself.
func TestOverviewSkipsItsOwnCrewFetchWhenTheSharedRosterExists(t *testing.T) {
	crew := protocol.Thread{
		ID: "thr_7d8674b9", Kind: protocol.ThreadKindSubagent, CaptainID: "thr_cap", ParentThreadID: "thr_cap",
		Title: "OK-215: fix deferred minors (no push)", Status: protocol.ThreadStatusWorking,
	}
	be := &crewBackend{crew: []protocol.Thread{crew}}
	st, tid := crewCaptainState(be)
	st.Captains = []protocol.Thread{st.Threads[0]}
	st.ApplyCaptainRosters(st.Captains, map[string][]protocol.Thread{tid: {crew}}, st.NextRosterGen(), st.RequestsSeq())
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(crewView(mgr, st, tid), 720, 640)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	pump(tt, func() bool { return tt.HasText(crew.Title) })
	for range 5 {
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	st.ThreadsSeq++ // a threads hint: the pane refetches its children
	st.Touch(state.DomainThreads)
	pump(tt, func() bool { return false })
	be.mu.Lock()
	calls := be.calls
	be.mu.Unlock()
	if calls != 0 {
		t.Fatalf("Overview fetched captain.crewList %d times despite the shared roster", calls)
	}
	if !tt.HasText(crew.Title) || tt.HasText("Loading crew…") {
		t.Fatalf("crew card should show the shared roster; texts=%q", tt.Texts())
	}
}
