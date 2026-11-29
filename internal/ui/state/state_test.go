package state_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

func TestTabHistoryReopenAndPin(t *testing.T) {
	st := state.NewAppState(nil)
	if len(st.Tabs) != 1 || st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected initial New tab, got %+v", st.Tabs)
	}

	// Navigate builds per-tab history stack
	st.Navigate(state.Route{Kind: state.RouteThreads})
	st.Navigate(state.Route{Kind: state.RouteIssues})
	if !st.CanBack() || st.CanForward() {
		t.Fatalf("unexpected history flags: back=%v fwd=%v", st.CanBack(), st.CanForward())
	}
	if !st.Back() || st.ActiveRoute().Kind != state.RouteThreads {
		t.Fatalf("Back() failed, route=%+v", st.ActiveRoute())
	}
	if !st.CanForward() || !st.Forward() || st.ActiveRoute().Kind != state.RouteIssues {
		t.Fatalf("Forward() failed, route=%+v", st.ActiveRoute())
	}

	// Branching truncates forward stack
	st.Back()
	st.Navigate(state.Route{Kind: state.RoutePulls})
	if st.CanForward() {
		t.Fatal("expected forward stack to clear after branching navigation")
	}

	// New tabs, pinning keeps pinned on left, move within same pin group
	t1 := st.ActiveTab().ID
	t2 := st.NewTab(state.Route{Kind: state.RouteDrive}).ID
	t3 := st.NewTab(state.Route{Kind: state.RouteMemory}).ID

	if !st.TogglePinTab(t3) {
		t.Fatal("TogglePinTab failed")
	}
	if st.Tabs[0].ID != t3 || !st.Tabs[0].Pinned {
		t.Fatalf("expected pinned tab %s at index 0, got %+v", t3, st.Tabs)
	}
	if !st.MoveTab(t2, t1) {
		t.Fatal("MoveTab failed for unpinned tabs")
	}
	if st.Tabs[1].ID != t2 || st.Tabs[2].ID != t1 {
		t.Fatalf("unexpected tab order after MoveTab: %+v", st.Tabs)
	}
	// Cross-group move (pinned <-> unpinned) rejected
	if st.MoveTab(t3, t1) {
		t.Fatal("expected cross-pin-group MoveTab to return false")
	}

	// CloseOtherTabs preserves target + pinned tabs
	st.CloseOtherTabs(t2)
	if len(st.Tabs) != 2 || st.Tabs[0].ID != t3 || st.Tabs[1].ID != t2 {
		t.Fatalf("unexpected tabs after CloseOtherTabs: %+v", st.Tabs)
	}
	if !st.ReopenClosedTab() || st.ActiveRoute().Kind != state.RoutePulls {
		t.Fatalf("expected ReopenClosedTab to restore Pulls tab, got %+v", st.ActiveRoute())
	}

	// Verify reopen stack max-20 cap
	for i := 0; i < 25; i++ {
		tab := st.NewTab(state.Route{Kind: state.RouteThread, ID: fmt.Sprintf("th-%d", i)})
		st.CloseTab(tab.ID)
	}
	if len(st.ClosedTabs) != 20 {
		t.Fatalf("expected ClosedTabs capped at 20, got %d", len(st.ClosedTabs))
	}
}

func TestSidebarWidthSnapAndClamp(t *testing.T) {
	st := state.NewAppState(nil)
	st.SetSidebarWidth(280)
	if !st.Sidebar.Open || st.Sidebar.Width != 280 {
		t.Fatalf("expected open width 280, got open=%v w=%v", st.Sidebar.Open, st.Sidebar.Width)
	}
	st.SetSidebarWidth(500)
	if st.Sidebar.Width != theme.SidebarMaxWidth {
		t.Fatalf("expected clamped max %v, got %v", theme.SidebarMaxWidth, st.Sidebar.Width)
	}
	st.SetSidebarWidth(180)
	if st.Sidebar.Width != theme.SidebarMinWidth {
		t.Fatalf("expected clamped min %v, got %v", theme.SidebarMinWidth, st.Sidebar.Width)
	}
	st.SetSidebarWidth(100) // < 112px snap-close
	if st.Sidebar.Open {
		t.Fatal("expected sidebar to snap close below 112px")
	}
}

func TestTileTreeSplitDropMergeAndCollapse(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-1"
	layout := st.LayoutForThread(tid)
	if layout.Root.LeafCount() != 2 {
		t.Fatalf("expected 2 initial leaves (main+side), got %d", layout.Root.LeafCount())
	}

	// Open a Shell tab into side pane
	shellID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneShell, Title: "Shell", Closable: true})
	if shellID == "" {
		t.Fatal("expected non-empty shell tab ID")
	}

	// Drag Shell tab to DropBottom of "main" -> creates vertical col split (3 leaves!)
	if !st.MovePaneTab(tid, "side", shellID, "main", state.DropBottom) {
		t.Fatal("MovePaneTab(DropBottom) failed")
	}
	if layout.Root.LeafCount() != 3 {
		t.Fatalf("expected 3 leaves after DropBottom split, got %d", layout.Root.LeafCount())
	}

	// Verify ratio set and reset
	if !st.SetSplitRatio(tid, layout.Root.ID, 0.7) || layout.Root.Ratio != 0.7 || layout.Root.RatioPct != 70 {
		t.Fatalf("SetSplitRatio failed: ratio=%v pct=%v", layout.Root.Ratio, layout.Root.RatioPct)
	}
	if !st.ResetSplitRatio(tid, layout.Root.ID) || layout.Root.Ratio != 0.5 || layout.Root.RatioPct != 50 {
		t.Fatalf("ResetSplitRatio failed: ratio=%v pct=%v", layout.Root.Ratio, layout.Root.RatioPct)
	}

	// Expand active shell pane then restore
	shellLeafID := layout.ActivePaneID
	st.ToggleExpandPane(tid, shellLeafID)
	if layout.ExpandedPaneID != shellLeafID {
		t.Fatalf("expected ExpandedPaneID=%s, got %s", shellLeafID, layout.ExpandedPaneID)
	}
	st.ToggleExpandPane(tid, shellLeafID)
	if layout.ExpandedPaneID != "" {
		t.Fatal("expected second ToggleExpandPane to restore tiles")
	}

	// Merge Shell tab back onto "side" via DropCenter -> shell leaf collapses back to 2 leaves
	if !st.MovePaneTab(tid, shellLeafID, shellID, "side", state.DropCenter) {
		t.Fatal("MovePaneTab(DropCenter) failed")
	}
	if layout.Root.LeafCount() != 2 {
		t.Fatalf("expected 2 leaves after merging shell back to side, got %d", layout.Root.LeafCount())
	}

	// ToggleRightPane closes side pane (1 leaf), toggling again restores it (2 leaves)
	st.ToggleRightPane(tid)
	if layout.Root.LeafCount() != 1 {
		t.Fatalf("expected 1 leaf after ToggleRightPane close, got %d", layout.Root.LeafCount())
	}
	st.ToggleRightPane(tid)
	if layout.Root.LeafCount() != 2 {
		t.Fatalf("expected 2 leaves after ToggleRightPane restore, got %d", layout.Root.LeafCount())
	}

	// Close last remaining non-closable tab guard
	st.ToggleRightPane(tid) // back to 1 leaf ("main" with pinned Chat)
	if st.ClosePaneTab(tid, "main", "tab-chat") {
		t.Fatal("expected pinned sole Chat tab to resist close")
	}
}

func TestRealtimeEventProjection(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{
		ID:           "th-1",
		Title:        "Build UI Foundation",
		Status:       protocol.ThreadStatusIdle,
		WorktreePath: "/repo/wt",
	})

	var gotHint protocol.HintEvent
	st.OnHint = func(h protocol.HintEvent) { gotHint = h }

	// 1. CDC Hint invalidation
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeHint,
		Hint: &protocol.HintEvent{
			Seq:   10,
			Table: protocol.TableThreads,
			Op:    protocol.HintUpdate,
		},
	})
	if st.DirtyTables[protocol.TableThreads] != 10 || gotHint.Table != protocol.TableThreads {
		t.Fatalf("hint not recorded: dirty=%v gotHint=%+v", st.DirtyTables, gotHint)
	}

	// 2. Streaming run -> turn -> text -> reasoning -> tool -> command -> request -> end
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 11, Kind: protocol.DeltaRunStart, ThreadID: "th-1", RunID: "run-1",
			RunStart: &protocol.RunStartDelta{RunID: "run-1", ProviderID: "claude", ModelID: "claude-sonnet-4"},
		},
	})
	th, _ := st.FindThread("th-1")
	if th.Status != protocol.ThreadStatusWorking || th.ActiveRunID != "run-1" {
		t.Fatalf("expected working thread, got %+v", th)
	}

	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 12, Kind: protocol.DeltaTextDelta, ThreadID: "th-1", RunID: "run-1",
			Text: &protocol.TextDelta{MessageID: "msg-1", Delta: "Hello "},
		},
	})
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 13, Kind: protocol.DeltaTextDelta, ThreadID: "th-1", RunID: "run-1",
			Text: &protocol.TextDelta{MessageID: "msg-1", Delta: "Capy!", Done: true},
		},
	})
	msgs := st.MessagesFor("th-1")
	if len(msgs) != 1 || msgs[0].Text != "Hello Capy!" || msgs[0].Status != "complete" {
		t.Fatalf("unexpected messages after text delta: %+v", msgs)
	}

	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 14, Kind: protocol.DeltaToolActivity, ThreadID: "th-1", RunID: "run-1",
			ToolActivity: &protocol.ToolActivityDelta{
				ItemID: "item-1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseRunning, Title: "go test",
			},
		},
	})
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 15, Kind: protocol.DeltaCommandOutput, ThreadID: "th-1", RunID: "run-1",
			CommandOutput: &protocol.CommandOutputDelta{ItemID: "item-1", Chunk: "PASS\n"},
		},
	})
	if len(st.TurnItemsFor("th-1")) != 1 || st.CommandOutputs["item-1"] != "PASS\n" {
		t.Fatalf("unexpected tool/command state: items=%+v out=%q", st.TurnItemsFor("th-1"), st.CommandOutputs["item-1"])
	}

	// Runtime request sets NeedsAttention + ThreadStatusWaiting
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 16, Kind: protocol.DeltaRuntimeRequest, ThreadID: "th-1",
			RuntimeRequest: &protocol.RuntimeRequestDelta{
				Request: protocol.RuntimeRequest{
					ID: "req-1", ThreadID: "th-1", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow shell?",
				},
			},
		},
	})
	th, _ = st.FindThread("th-1")
	if !th.NeedsAttention || th.Status != protocol.ThreadStatusWaiting || len(st.PendingRequestsFor("th-1")) != 1 {
		t.Fatalf("expected thread waiting on request, got %+v", th)
	}

	// Git change updates matching worktree thread
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 17, Kind: protocol.DeltaGitChange,
			GitChange: &protocol.GitChangeDelta{
				WorktreePath: "/repo/wt", Branch: "feat/ui", DiffStat: &protocol.DiffStat{FilesChanged: 3, Additions: 120, Deletions: 10},
			},
		},
	})
	th, _ = st.FindThread("th-1")
	if th.Branch != "feat/ui" || th.DiffStat == nil || th.DiffStat.Additions != 120 {
		t.Fatalf("expected git change applied, got %+v", th)
	}

	// Notification delta pushes toast
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 18, Kind: protocol.DeltaNotification,
			Notification: &protocol.NotificationDelta{
				Notification: protocol.NotificationItem{ID: "n-1", Kind: "turn_done", Title: "Turn finished", CreatedAt: time.Now()},
			},
		},
	})
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastSuccess {
		t.Fatalf("expected success toast from notification delta, got %+v", st.Toasts)
	}
}

func TestDispatchHeadlessRaceSafety(t *testing.T) {
	st := state.NewAppState(nil)
	var mu sync.Mutex
	count := 0
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st.Dispatch(func() {
				mu.Lock()
				count++
				mu.Unlock()
			})
		}()
	}
	wg.Wait()
	if count != 8 {
		t.Fatalf("expected 8 dispatches, got %d", count)
	}
}

func TestReconcileRuntimeRequestsPreservesPendingAndPreventsResurrection(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "th-1", Title: "Perm thread", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1"}}

	// 1. DeltaRuntimeRequest arrives live with a pending permission prompt.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:      1,
			Kind:     protocol.DeltaRuntimeRequest,
			ThreadID: "th-1",
			RuntimeRequest: &protocol.RuntimeRequestDelta{
				Request: protocol.RuntimeRequest{
					ID:       "req-live",
					ThreadID: "th-1",
					Kind:     protocol.RequestKindPermission,
					Status:   protocol.RequestStatusPending,
					Title:    "Allow Bash",
				},
			},
		},
	})
	if len(st.PendingRequestsFor("th-1")) != 1 {
		t.Fatalf("expected 1 pending request after delta")
	}

	// 2. A stale racing MessageList refresh (without req-live yet) must NOT drop req-live.
	st.ApplyMessageList("th-1", protocol.MessageListResult{
		Requests: nil,
	})
	if len(st.PendingRequestsFor("th-1")) != 1 {
		t.Fatalf("stale ApplyMessageList dropped pending DeltaRuntimeRequest: %+v", st.ActiveRequests["th-1"])
	}
	th, _ := st.FindThread("th-1")
	if !th.NeedsAttention || th.Status != protocol.ThreadStatusWaiting {
		t.Fatalf("expected thread still waiting after stale MessageList, got %+v", th)
	}

	// 3. A racing ThreadList refresh must NOT clear NeedsAttention/Waiting while req-live is pending.
	st.Threads = []protocol.Thread{{ID: "th-1", Title: "Perm thread", Status: protocol.ThreadStatusWorking, NeedsAttention: false}}
	st.SyncPendingThreadFlags()
	th, _ = st.FindThread("th-1")
	if !th.NeedsAttention || th.Status != protocol.ThreadStatusWaiting {
		t.Fatalf("expected SyncPendingThreadFlags to keep waiting/attention, got %+v", th)
	}

	// 4. Optimistically resolve req-live locally; a stale CDC snapshot with req-live=pending must NOT resurrect it.
	now := time.Now()
	st.ActiveRequests["th-1"][0].Status = protocol.RequestStatusResolved
	st.ActiveRequests["th-1"][0].ResolvedAt = &now
	st.ReconcileRuntimeRequests("th-1", []protocol.RuntimeRequest{
		{ID: "req-live", ThreadID: "th-1", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending},
	}, false)
	if len(st.PendingRequestsFor("th-1")) != 0 {
		t.Fatalf("stale CDC snapshot resurrected just-resolved request: %+v", st.ActiveRequests["th-1"])
	}
}

func TestAppStateHostsAndSandboxesHelpers(t *testing.T) {
	st := state.NewAppState(nil)
	st.UpsertHost(protocol.Host{ID: "local", Name: "Nelson's Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline})
	st.UpsertHost(protocol.Host{ID: "host-linux", Name: "linux-box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline})
	st.UpsertHost(protocol.Host{ID: "host-boat-1", Name: "boat-api", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "sb-1"}})

	if st.IsRemoteHost("") || st.IsRemoteHost("local") {
		t.Fatalf("local host must not be remote")
	}
	if !st.IsRemoteHost("host-linux") || !st.IsRemoteHost("host-boat-1") {
		t.Fatalf("expected remote/sandbox hosts to report IsRemoteHost=true")
	}
	if got := st.HostDisplayName("local"); got != "Nelson's Mac" {
		t.Fatalf("HostDisplayName(local) = %q, want Nelson's Mac", got)
	}
	if got := st.HostDisplayName("host-boat-1"); got != "boat-api" {
		t.Fatalf("HostDisplayName(host-boat-1) = %q, want boat-api", got)
	}
	if h, ok := st.HostByID("host-linux"); !ok || h.Name != "linux-box" {
		t.Fatalf("HostByID(host-linux) failed: %+v %v", h, ok)
	}

	st.UpsertSandbox(protocol.SandboxInstance{ID: "sb-1", ProviderID: protocol.SandboxProviderBoat, HostID: "host-boat-1", Name: "boat-api", State: "running"})
	st.UpsertSandbox(protocol.SandboxInstance{ID: "sb-1", ProviderID: protocol.SandboxProviderBoat, HostID: "host-boat-1", Name: "boat-api", State: "stopped"})
	if len(st.Sandboxes) != 1 || st.Sandboxes[0].State != "stopped" {
		t.Fatalf("UpsertSandbox did not update in place: %+v", st.Sandboxes)
	}
	st.RemoveSandbox("sb-1")
	if len(st.Sandboxes) != 0 {
		t.Fatalf("RemoveSandbox failed: %+v", st.Sandboxes)
	}

	st.SetProviders([]protocol.ProviderInfo{
		{ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, Models: []protocol.ModelInfo{{ID: "claude-local", ProviderID: "claude", Enabled: true}}},
	})
	st.SetHostProviders("host-boat-1", []protocol.ProviderInfo{
		{ID: "codex", Name: "Codex", HostID: "host-boat-1", Available: true, Authenticated: true, Models: []protocol.ModelInfo{{ID: "codex-boat", ProviderID: "codex", HostID: "host-boat-1", Enabled: true}}},
	})
	if len(st.ProvidersForHost("local")) != 1 || st.ProvidersForHost("local")[0].ID != "claude" {
		t.Fatalf("unexpected local providers: %+v", st.ProvidersForHost("local"))
	}
	if len(st.ModelsForHost("host-boat-1")) != 1 || st.ModelsForHost("host-boat-1")[0].ID != "codex-boat" {
		t.Fatalf("unexpected remote models: %+v", st.ModelsForHost("host-boat-1"))
	}

	st.RemoveHost("host-linux")
	if _, ok := st.HostByID("host-linux"); ok {
		t.Fatalf("RemoveHost did not delete host-linux")
	}
}
