package shell_test

import (
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func newSwipeTestState() *state.AppState {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	return st
}

func assertRouteThread(t *testing.T, st *state.AppState, wantID string) {
	t.Helper()
	got := st.ActiveRoute()
	if got.Kind != state.RouteThread || got.ID != wantID {
		t.Fatalf("active route = %+v, want RouteThread(%q)", got, wantID)
	}
}

func TestVisibleSidebarThreadIDsHybridFlatOrderFilterCollapseAndDedup(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	if got := shell.VisibleSidebarThreadIDs(nil, now); got != nil {
		t.Fatalf("VisibleSidebarThreadIDs(nil) = %v, want nil", got)
	}

	st := newSwipeTestState()
	st.Sidebar.Mode = state.SidebarHybrid
	st.Sidebar.ThreadGrouping = state.GroupFlat
	st.Captains = []protocol.Thread{
		{
			ID:     "cap-1",
			Kind:   protocol.ThreadKindCaptain,
			Title:  "Release Captain",
			Branch: "main",
			CaptainMeta: &protocol.CaptainMeta{
				Alias:       "rel",
				Description: "Owns deployments",
			},
		},
		{ID: "", Kind: protocol.ThreadKindCaptain, Title: "Empty ID Captain"},
		{ID: "cap-archived", Kind: protocol.ThreadKindCaptain, Title: "Archived Captain", Archived: true},
		{ID: "cap-2", Kind: protocol.ThreadKindCaptain, Title: "Ops Captain", Code: "CAP-OPS"},
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Duplicate Captain"},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-auto-settled", Title: "Nightly sweep", Kind: protocol.ThreadKindAutomation, Settled: true},
		{ID: "th-settled-flag", Title: "Legacy settled", Status: protocol.ThreadStatusIdle, Settled: true},
		{ID: "th-settled-disp", Title: "Disposition settled", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSettled},
		{ID: "th-recent-1", Title: "Refactor parser", Code: "TH-10", Branch: "feat/parser"},
		{ID: "th-working", Title: "Run migrations", Status: protocol.ThreadStatusWorking, Branch: "feat/deploy"},
		{ID: "th-asks-attn", Title: "Approve deploy", Status: protocol.ThreadStatusIdle, NeedsAttention: true},
		{ID: "th-asks-wait", Title: "Confirm schema", Status: protocol.ThreadStatusWaiting},
		{ID: "th-pinned-wait", Title: "Pinned waiting", Status: protocol.ThreadStatusWaiting, Pinned: true},
		{ID: "th-archived", Title: "Old thread", Archived: true},
		{ID: "th-cap-in-threads", Kind: protocol.ThreadKindCaptain, Title: "Captain mirrored in threads"},
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Captain mirrored with same ID"},
		{ID: "th-recent-1", Title: "Duplicate recent thread"},
		{ID: "", Title: "Empty ID thread"},
	}

	wantAll := []string{
		"cap-1",
		"cap-2",
		"th-pinned-wait",
		"th-asks-attn",
		"th-asks-wait",
		"th-working",
		"th-recent-1",
		"th-settled-flag",
		"th-settled-disp",
		"th-auto-settled",
	}
	if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantAll) {
		t.Fatalf("Hybrid+Flat visible IDs = %v, want %v", got, wantAll)
	}

	st.Sidebar.CollapsedGroups["captains"] = true
	st.Sidebar.CollapsedGroups["working"] = true
	st.Sidebar.CollapsedGroups["settled"] = true
	wantCollapsed := []string{
		"th-pinned-wait",
		"th-asks-attn",
		"th-asks-wait",
		"th-recent-1",
		"th-auto-settled",
	}
	if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantCollapsed) {
		t.Fatalf("Hybrid+Flat collapsed visible IDs = %v, want %v", got, wantCollapsed)
	}

	st.Sidebar.CollapsedGroups = map[string]bool{}
	st.Sidebar.ThreadFilter = "deploy"
	wantFiltered := []string{"cap-1", "th-asks-attn", "th-working"}
	if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantFiltered) {
		t.Fatalf("Hybrid+Flat filtered visible IDs = %v, want %v", got, wantFiltered)
	}
}

func TestVisibleSidebarThreadIDsHybridProjectsAndFolders(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	t.Run("Projects", func(t *testing.T) {
		st := newSwipeTestState()
		st.Sidebar.Mode = state.SidebarHybrid
		st.Sidebar.ThreadGrouping = state.GroupProjects
		st.Captains = []protocol.Thread{
			{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Captain"},
		}
		st.Projects = []protocol.Project{
			{ID: "p-beta", Name: "Beta"},
			{ID: "p-empty", Name: "Empty"},
			{ID: "p-alpha", Name: "Alpha"},
		}
		st.Threads = []protocol.Thread{
			{ID: "th-scratch-1", Title: "No project"},
			{ID: "th-alpha-1", ProjectID: "p-alpha", Title: "Alpha 1"},
			{ID: "th-orphan", ProjectID: "p-removed", Title: "Removed project"},
			{ID: "th-beta-1", ProjectID: "p-beta", Title: "Beta 1"},
			{ID: "th-beta-2", ProjectID: "p-beta", Title: "Beta 2"},
		}

		want := []string{"cap-1", "th-beta-1", "th-beta-2", "th-alpha-1", "th-scratch-1", "th-orphan"}
		if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, want) {
			t.Fatalf("Hybrid+Projects visible IDs = %v, want %v", got, want)
		}

		st.Sidebar.CollapsedGroups["proj-p-beta"] = true
		wantNoBeta := []string{"cap-1", "th-alpha-1", "th-scratch-1", "th-orphan"}
		if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantNoBeta) {
			t.Fatalf("Hybrid+Projects collapsed beta IDs = %v, want %v", got, wantNoBeta)
		}

		st.Sidebar.CollapsedGroups["proj-none"] = true
		wantNoScratch := []string{"cap-1", "th-alpha-1"}
		if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantNoScratch) {
			t.Fatalf("Hybrid+Projects collapsed scratch IDs = %v, want %v", got, wantNoScratch)
		}
	})

	t.Run("Folders", func(t *testing.T) {
		st := newSwipeTestState()
		st.Sidebar.Mode = state.SidebarHybrid
		st.Sidebar.ThreadGrouping = state.GroupFolders
		st.Captains = []protocol.Thread{
			{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Captain"},
		}
		st.Folders = []protocol.Folder{
			{ID: "f-ops", Name: "Ops"},
			{ID: "f-empty", Name: "Empty"},
			{ID: "f-ui", Name: "UI"},
		}
		st.Threads = []protocol.Thread{
			{ID: "th-unfiled-1", Title: "Unfiled"},
			{ID: "th-ui-1", FolderID: "f-ui", Title: "UI 1"},
			{ID: "th-unknown-fld", FolderID: "f-deleted", Title: "Unknown folder"},
			{ID: "th-ops-1", FolderID: "f-ops", Title: "Ops 1"},
		}

		want := []string{"cap-1", "th-ops-1", "th-ui-1", "th-unfiled-1", "th-unknown-fld"}
		if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, want) {
			t.Fatalf("Hybrid+Folders visible IDs = %v, want %v", got, want)
		}

		st.Sidebar.CollapsedGroups["fld-f-ops"] = true
		wantNoOps := []string{"cap-1", "th-ui-1", "th-unfiled-1", "th-unknown-fld"}
		if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantNoOps) {
			t.Fatalf("Hybrid+Folders collapsed ops IDs = %v, want %v", got, wantNoOps)
		}

		st.Sidebar.CollapsedGroups["fld-none"] = true
		wantNoUnfiled := []string{"cap-1", "th-ui-1"}
		if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantNoUnfiled) {
			t.Fatalf("Hybrid+Folders collapsed unfiled IDs = %v, want %v", got, wantNoUnfiled)
		}
	})
}

func TestVisibleSidebarThreadIDsSplitMode(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	st := newSwipeTestState()
	st.Sidebar.Mode = state.SidebarSplit
	st.Sidebar.ThreadGrouping = state.GroupFlat
	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Captain 1"},
		{ID: "cap-2", Kind: protocol.ThreadKindCaptain, Title: "Captain 2"},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-1", Title: "Pinned thread", Pinned: true},
		{ID: "th-2", Title: "Recent thread"},
	}

	st.Sidebar.ActiveSplitTab = state.SplitTabThreads
	if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, []string{"th-1", "th-2"}) {
		t.Fatalf("Split+Threads visible IDs = %v, want [th-1 th-2]", got)
	}

	st.Sidebar.ActiveSplitTab = state.SplitTabCaptains
	st.Sidebar.CollapsedGroups["captains"] = true
	if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, []string{"cap-1", "cap-2"}) {
		t.Fatalf("Split+Captains visible IDs = %v, want [cap-1 cap-2]", got)
	}
}

func TestVisibleSidebarThreadIDsActivityMode(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	past := now.Add(-10 * time.Minute)
	future := now.Add(30 * time.Minute)

	st := newSwipeTestState()
	st.Sidebar.Mode = state.SidebarModeActivity
	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Captain 1"},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-inbox", Title: "Inbox thread"},
		{ID: "th-snooze-expired", Title: "Woke up", Disposition: protocol.DispositionSnoozed, SnoozedUntil: &past},
		{ID: "th-working", Title: "Working thread", Status: protocol.ThreadStatusWorking},
		{ID: "th-req-working", Title: "Pending request thread", Status: protocol.ThreadStatusIdle},
		{ID: "th-snoozed", Title: "Still snoozed", Disposition: protocol.DispositionSnoozed, SnoozedUntil: &future},
		{ID: "th-settled", Title: "Done thread", Disposition: protocol.DispositionSettled, Settled: true},
	}
	st.ActiveRequests["th-req-working"] = []protocol.RuntimeRequest{
		{ID: "req-1", ThreadID: "th-req-working", Status: protocol.RequestStatusPending},
	}

	wantDefault := []string{"cap-1", "th-inbox", "th-snooze-expired", "th-working", "th-req-working"}
	if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantDefault) {
		t.Fatalf("Activity default visible IDs = %v, want %v", got, wantDefault)
	}

	st.Sidebar.CollapsedGroups["activity-inbox"] = true
	if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantDefault) {
		t.Fatalf("Activity with activity-inbox in CollapsedGroups = %v, want %v", got, wantDefault)
	}

	st.Sidebar.CollapsedGroups["activity-snoozed"] = false
	st.Sidebar.CollapsedGroups["activity-settled"] = false
	wantExpanded := []string{"cap-1", "th-inbox", "th-snooze-expired", "th-working", "th-req-working", "th-snoozed", "th-settled"}
	if got := shell.VisibleSidebarThreadIDs(st, now); !slices.Equal(got, wantExpanded) {
		t.Fatalf("Activity expanded visible IDs = %v, want %v", got, wantExpanded)
	}

	st.Sidebar.CollapsedGroups["activity-snoozed"] = true
	st.Sidebar.CollapsedGroups["activity-settled"] = true
	later := future.Add(time.Minute)
	wantAfterWake := []string{"cap-1", "th-inbox", "th-snooze-expired", "th-snoozed", "th-working", "th-req-working"}
	if got := shell.VisibleSidebarThreadIDs(st, later); !slices.Equal(got, wantAfterWake) {
		t.Fatalf("Activity after snooze expiry = %v, want %v", got, wantAfterWake)
	}

	st.Sidebar.CollapsedGroups["captains"] = true
	st.Sidebar.CollapsedGroups["activity-working"] = true
	wantInboxOnly := []string{"th-inbox", "th-snooze-expired", "th-snoozed"}
	if got := shell.VisibleSidebarThreadIDs(st, later); !slices.Equal(got, wantInboxOnly) {
		t.Fatalf("Activity with Captains and Working collapsed = %v, want %v", got, wantInboxOnly)
	}
}

func TestStepSidebarThreadClampingHiddenRoutesSidebarClosedAndTabs(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	if shell.StepSidebarThread(nil, shell.ThreadStepNext, now) {
		t.Fatal("StepSidebarThread(nil) = true, want false")
	}

	st := newSwipeTestState()
	st.Sidebar.Mode = state.SidebarHybrid
	st.Sidebar.ThreadGrouping = state.GroupFlat
	st.Threads = []protocol.Thread{
		{ID: "th-1", Title: "One", Pinned: true},
		{ID: "th-2", Title: "Two", Status: protocol.ThreadStatusWorking},
		{ID: "th-3", Title: "Three"},
		{ID: "th-hidden", Title: "Hidden settled", Settled: true},
		{ID: "th-archived", Title: "Archived", Archived: true},
	}

	st.OpenOrFocusThread("th-2")
	if shell.StepSidebarThread(st, shell.ThreadStep(0), now) {
		t.Fatal("StepSidebarThread(0) = true, want false")
	}
	if shell.StepSidebarThread(st, shell.ThreadStep(2), now) {
		t.Fatal("StepSidebarThread(2) = true, want false")
	}
	assertRouteThread(t, st, "th-2")

	for _, route := range []state.Route{
		{Kind: state.RouteNew},
		{Kind: state.RouteIssues},
		{Kind: state.RouteSettings, Section: "general"},
		{Kind: state.RouteThread, ID: ""},
	} {
		st.Navigate(route)
		if shell.StepSidebarThread(st, shell.ThreadStepNext, now) {
			t.Fatalf("StepSidebarThread(Next) on %+v = true, want false", route)
		}
		if shell.StepSidebarThread(st, shell.ThreadStepPrev, now) {
			t.Fatalf("StepSidebarThread(Prev) on %+v = true, want false", route)
		}
		if st.ActiveRoute() != route {
			t.Fatalf("route changed to %+v, want %+v", st.ActiveRoute(), route)
		}
	}

	st.Sidebar.CollapsedGroups["settled"] = true
	st.OpenOrFocusThread("th-1")

	if shell.StepSidebarThread(st, shell.ThreadStepPrev, now) {
		t.Fatal("expected clamp at first thread")
	}
	assertRouteThread(t, st, "th-1")

	if !shell.StepSidebarThread(st, shell.ThreadStepNext, now) {
		t.Fatal("expected step th-1 -> th-2")
	}
	assertRouteThread(t, st, "th-2")

	if !shell.StepSidebarThread(st, shell.ThreadStepNext, now) {
		t.Fatal("expected step th-2 -> th-3")
	}
	assertRouteThread(t, st, "th-3")

	if shell.StepSidebarThread(st, shell.ThreadStepNext, now) {
		t.Fatal("expected clamp at last thread")
	}
	assertRouteThread(t, st, "th-3")

	st.Sidebar.Open = false
	if !shell.StepSidebarThread(st, shell.ThreadStepPrev, now) {
		t.Fatal("expected step th-3 -> th-2 with closed sidebar")
	}
	assertRouteThread(t, st, "th-2")
	if !shell.StepSidebarThread(st, shell.ThreadStepPrev, now) {
		t.Fatal("expected step th-2 -> th-1 with closed sidebar")
	}
	assertRouteThread(t, st, "th-1")

	st.OpenOrFocusThread("th-hidden")
	if !shell.StepSidebarThread(st, shell.ThreadStepNext, now) {
		t.Fatal("expected Next from hidden thread to open first visible")
	}
	assertRouteThread(t, st, "th-1")

	st.OpenOrFocusThread("th-archived")
	if !shell.StepSidebarThread(st, shell.ThreadStepPrev, now) {
		t.Fatal("expected Prev from archived thread to open last visible")
	}
	assertRouteThread(t, st, "th-3")

	st.Sidebar.ThreadFilter = "Two"
	st.OpenOrFocusThread("th-1")
	if !shell.StepSidebarThread(st, shell.ThreadStepNext, now) {
		t.Fatal("expected Next from filtered-out thread to open first matching visible")
	}
	assertRouteThread(t, st, "th-2")

	st.Sidebar.ThreadFilter = "no-match-anywhere"
	if shell.StepSidebarThread(st, shell.ThreadStepNext, now) {
		t.Fatal("expected false when visible list is empty")
	}
	assertRouteThread(t, st, "th-2")
	st.Sidebar.ThreadFilter = ""

	stTabs := newSwipeTestState()
	stTabs.Threads = []protocol.Thread{
		{ID: "th-a", Title: "Alpha"},
		{ID: "th-b", Title: "Beta"},
	}
	stTabs.Preferences.SwitchExistingTab = true
	stTabs.Navigate(state.Route{Kind: state.RouteThread, ID: "th-a"})
	tabA := stTabs.ActiveTabID
	stTabs.NewTab(state.Route{Kind: state.RouteThread, ID: "th-b"})
	tabB := stTabs.ActiveTabID
	stTabs.SelectTab(tabA)

	if !shell.StepSidebarThread(stTabs, shell.ThreadStepNext, now) {
		t.Fatal("expected step th-a -> th-b with SwitchExistingTab=true")
	}
	if stTabs.ActiveTabID != tabB {
		t.Fatalf("ActiveTabID = %q, want existing tab %q", stTabs.ActiveTabID, tabB)
	}
	assertRouteThread(t, stTabs, "th-b")

	stTabs.Preferences.SwitchExistingTab = false
	stTabs.SelectTab(tabA)
	if !shell.StepSidebarThread(stTabs, shell.ThreadStepNext, now) {
		t.Fatal("expected step th-a -> th-b with SwitchExistingTab=false")
	}
	if stTabs.ActiveTabID != tabA {
		t.Fatalf("ActiveTabID = %q, want active tab %q", stTabs.ActiveTabID, tabA)
	}
	assertRouteThread(t, stTabs, "th-b")
}

func TestRootViewMacThreadSwipeGestures(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS trackpad swipe gesture wiring is darwin-only")
	}

	st := newSwipeTestState()
	st.Preferences.SwitchExistingTab = false
	st.Sidebar.Mode = state.SidebarHybrid
	st.Sidebar.ThreadGrouping = state.GroupFlat
	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain"},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-1", Title: "First thread", Pinned: true},
		{ID: "th-2", Title: "Second thread"},
	}

	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1440, 900)

	for _, route := range []state.Route{
		{Kind: state.RouteNew},
		{Kind: state.RouteIssues},
		{Kind: state.RouteSettings, Section: "general"},
	} {
		st.Navigate(route)
		tt.Frame()
		tt.Key(0, ui.KeyForward)
		tt.Key(0, ui.KeyBack)
		if st.ActiveRoute() != route {
			t.Fatalf("swipe on non-thread route %+v changed route to %+v", route, st.ActiveRoute())
		}
	}

	st.OpenOrFocusThread("cap-1")
	tt.Frame()

	tt.Key(0, ui.KeyBack)
	assertRouteThread(t, st, "cap-1")

	tt.Key(0, ui.KeyForward)
	assertRouteThread(t, st, "th-1")

	tt.Key(0, ui.KeyForward)
	assertRouteThread(t, st, "th-2")

	tt.Key(0, ui.KeyForward)
	assertRouteThread(t, st, "th-2")

	tt.Key(0, ui.KeyBack)
	assertRouteThread(t, st, "th-1")

	for _, mods := range []ui.Modifiers{ui.Cmd, ui.Shift, ui.Alt, ui.Ctrl, ui.Cmd | ui.Shift} {
		tt.Key(mods, ui.KeyForward)
		assertRouteThread(t, st, "th-1")
		tt.Key(mods, ui.KeyBack)
		assertRouteThread(t, st, "th-1")
	}

	st.ToggleCommandPalette(state.CmdModeSearch)
	tt.Frame()
	tt.Key(0, ui.KeyForward)
	assertRouteThread(t, st, "th-1")
	st.CloseCommandPalette()
	tt.Frame()
	tt.Key(0, ui.KeyForward)
	assertRouteThread(t, st, "th-2")

	st.OpenNewCaptainModal()
	tt.Frame()
	tt.Key(0, ui.KeyBack)
	assertRouteThread(t, st, "th-2")
	st.CloseNewCaptainModal()
	tt.Frame()
	tt.Key(0, ui.KeyBack)
	assertRouteThread(t, st, "th-1")

	st.OpenAddProjectModal("", "", nil)
	tt.Frame()
	tt.Key(0, ui.KeyForward)
	assertRouteThread(t, st, "th-1")
	st.CloseAddProjectModal()
	tt.Frame()
	tt.Key(0, ui.KeyForward)
	assertRouteThread(t, st, "th-2")

	st.Modal = &state.ModalState{Kind: "confirm", Title: "Confirm action"}
	st.Touch(state.DomainModal)
	tt.Frame()
	tt.Key(0, ui.KeyBack)
	assertRouteThread(t, st, "th-2")
	st.Modal = nil
	st.Touch(state.DomainModal)
	tt.Frame()
	tt.Key(0, ui.KeyBack)
	assertRouteThread(t, st, "th-1")

	tt.Key(ui.Cmd, ui.KeyB)
	if st.Sidebar.Open {
		t.Fatal("expected Cmd+B to close sidebar")
	}
	tt.Key(0, ui.KeyForward)
	assertRouteThread(t, st, "th-2")
	tt.Key(0, ui.KeyBack)
	assertRouteThread(t, st, "th-1")
	tt.Key(ui.Cmd, ui.KeyB)
	if !st.Sidebar.Open {
		t.Fatal("expected second Cmd+B to reopen sidebar")
	}

	st.NewTab(state.Route{Kind: state.RouteThread, ID: "cap-1"})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "th-2"})
	tt.Frame()
	assertRouteThread(t, st, "th-2")

	tt.Key(ui.Cmd, ui.KeyBracketLeft)
	assertRouteThread(t, st, "cap-1")

	tt.Key(ui.Cmd, ui.KeyBracketRight)
	assertRouteThread(t, st, "th-2")
}

func TestStatusProjectsKeepsOpenThreadAndFollowsVisualOrder(t *testing.T) {
	st := newSwipeTestState()
	st.Sidebar.Mode = state.SidebarHybrid
	st.Sidebar.ThreadGrouping = state.GroupStatusProjects
	st.Projects = []protocol.Project{{ID: "p", Name: "Project"}}
	st.Captains = []protocol.Thread{{ID: "crew", Kind: protocol.ThreadKindCaptain, Title: "Captain"}}
	st.Threads = []protocol.Thread{
		{ID: "open", ProjectID: "p", Title: "Open"},
		{ID: "busy", ProjectID: "p", Title: "Busy", Status: protocol.ThreadStatusWorking},
		{ID: "review", ProjectID: "p", Title: "Review", Status: protocol.ThreadStatusWaiting},
		{ID: "done", ProjectID: "p", Title: "Done", Disposition: protocol.DispositionSettled, Settled: true},
	}
	st.OpenOrFocusThread("open")
	want := []string{"review", "busy", "crew", "open", "done"}
	if got := shell.VisibleSidebarThreadIDs(st, time.Now()); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
