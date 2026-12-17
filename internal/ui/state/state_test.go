package state_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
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

func TestSingleNewThreadTabDeduplication(t *testing.T) {
	st := state.NewAppState(nil)
	if !st.HasNewThreadTab() || len(st.Tabs) != 1 {
		t.Fatalf("expected initial New thread tab, got %+v", st.Tabs)
	}
	firstNewID := st.Tabs[0].ID

	// Calling NewTab(RouteNew) again focuses existing New thread tab instead of adding one.
	if got := st.NewTab(state.Route{Kind: state.RouteNew}); got == nil || got.ID != firstNewID || len(st.Tabs) != 1 {
		t.Fatalf("expected NewTab(RouteNew) to reuse %s, got %+v (len=%d)", firstNewID, got, len(st.Tabs))
	}

	// Open a second tab on another route; Navigate(RouteNew) jumps back to the existing New thread tab.
	second := st.NewTab(state.Route{Kind: state.RouteSettings})
	if len(st.Tabs) != 2 || st.ActiveTabID != second.ID {
		t.Fatalf("expected active settings tab, got len=%d active=%s", len(st.Tabs), st.ActiveTabID)
	}
	st.Navigate(state.Route{Kind: state.RouteNew, Query: "draft"})
	if len(st.Tabs) != 2 || st.ActiveTabID != firstNewID || st.ActiveRoute().Query != "draft" {
		t.Fatalf("expected Navigate(RouteNew) to focus %s with query, got len=%d active=%s route=%+v", firstNewID, len(st.Tabs), st.ActiveTabID, st.ActiveRoute())
	}

	// Closing another New thread after closing when a RouteNew exists: reopen focuses existing rather than adding.
	st.CloseTab(firstNewID)
	if len(st.Tabs) != 1 || st.HasNewThreadTab() {
		t.Fatalf("expected only settings tab left, got %+v", st.Tabs)
	}
	// Reopen restores New thread tab, and opening again after navigated away doesn't duplicate.
	if !st.ReopenClosedTab() || len(st.Tabs) != 2 || !st.HasNewThreadTab() {
		t.Fatalf("expected ReopenClosedTab to restore New thread tab, got %+v", st.Tabs)
	}
	// Push another RouteNew onto ClosedTabs manually by navigating a new tab? No, test NewTab once one exists:
	reopenedID := st.ActiveTabID
	st.SelectTab(second.ID)
	if got := st.NewTab(state.Route{Kind: state.RouteNew}); got.ID != reopenedID || len(st.Tabs) != 2 {
		t.Fatalf("expected NewTab to focus reopened %s, got %+v", reopenedID, st.Tabs)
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
			Text: &protocol.TextDelta{MessageID: "msg-1", Delta: "Nova!", Done: true},
		},
	})
	msgs := st.MessagesFor("th-1")
	if len(msgs) != 1 || msgs[0].Text != "Hello Nova!" || msgs[0].Status != "complete" {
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

type mockHubController struct {
	hubs     []state.HubProfileView
	activeID string
}

func (m *mockHubController) ListHubs(context.Context) ([]state.HubProfileView, string, error) {
	return m.hubs, m.activeID, nil
}
func (m *mockHubController) SwitchHub(_ context.Context, hubID string) error {
	m.activeID = hubID
	return nil
}
func (m *mockHubController) AddAndConnectHub(_ context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	p := state.HubProfileView{ID: "hub-new", Name: params.Name, Kind: "remote", Address: params.Address, Active: params.Activate}
	m.hubs = append(m.hubs, p)
	if params.Activate {
		m.activeID = p.ID
	}
	return p, nil
}
func (m *mockHubController) TestHub(_ context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	return state.HubProfileView{Name: params.Name, Address: params.Address, Platform: "linux", Arch: "amd64"}, nil
}
func (m *mockHubController) RemoveHub(_ context.Context, hubID string) error { return nil }
func (m *mockHubController) JoinCurrentHubAsPeer(_ context.Context, _ string) (protocol.Host, error) {
	return protocol.Host{ID: "peer-mac", Name: "MacBook Pro"}, nil
}

func TestAppStateRemoteHubAndResetForHubSwitch(t *testing.T) {
	st := state.NewAppState(nil)

	// 1. Default local hub checks.
	if st.IsRemoteHub() {
		t.Fatalf("expected default AppState to be local hub, got %+v", st.ActiveHub)
	}
	if st.ActiveHub.ID != "local" || st.ActiveHubLabel() != "Local" {
		t.Fatalf("unexpected default ActiveHub=%+v label=%q", st.ActiveHub, st.ActiveHubLabel())
	}
	if !st.IsLocalMacHost("") || !st.IsLocalMacHost("local") {
		t.Fatalf("expected local host on local hub to report IsLocalMacHost=true")
	}
	if st.IsLocalMacHost("host-remote-1") {
		t.Fatalf("expected remote host to report IsLocalMacHost=false")
	}

	// 2. RefreshHubs nil-safe, then backed by mock HubController switching to remote VPS.
	st.RefreshHubs() // nil-safe no-op
	ctrl := &mockHubController{
		activeID: "hub-vps-1",
		hubs: []state.HubProfileView{
			state.DefaultLocalHubProfile(),
			{ID: "hub-vps-1", Name: "prod-vps", Kind: "remote", Address: "https://vps.tailnet:3773", Hostname: "vps-01", Platform: "linux", Arch: "amd64"},
		},
	}
	st.Hubs = ctrl
	st.RefreshHubs()

	if !st.IsRemoteHub() {
		t.Fatalf("expected IsRemoteHub=true after RefreshHubs, got %+v", st.ActiveHub)
	}
	if st.ActiveHubLabel() != "prod-vps" {
		t.Fatalf("expected ActiveHubLabel=prod-vps, got %q", st.ActiveHubLabel())
	}
	if st.IsLocalMacHost("") || st.IsLocalMacHost("local") || st.IsLocalMacHost("host-remote-1") {
		t.Fatalf("expected IsLocalMacHost=false for every host while connected to remote VPS hub")
	}
	if got := st.HostDisplayName(""); got != "prod-vps" {
		t.Fatalf("HostDisplayName(\"\") on remote hub = %q, want prod-vps", got)
	}

	// ActiveHubLabel fallback chain: Name -> Hostname -> Remote VPS
	st.ActiveHub.Name = ""
	if st.ActiveHubLabel() != "vps-01" {
		t.Fatalf("expected hostname fallback vps-01, got %q", st.ActiveHubLabel())
	}
	st.ActiveHub.Hostname = ""
	if st.ActiveHubLabel() != "Remote VPS" {
		t.Fatalf("expected default fallback Remote VPS, got %q", st.ActiveHubLabel())
	}

	// 3. ResetForHubSwitch clears all hub-scoped caches and resets open tabs to RouteNew.
	st.Projects = []protocol.Project{{ID: "p1", Name: "repo"}}
	st.Worktrees = []protocol.Worktree{{ID: "wt1", ProjectID: "p1", Path: "/repo/wt"}}
	st.Threads = []protocol.Thread{{ID: "th-old", Title: "Old Hub Thread"}}
	st.Captains = []protocol.Thread{{ID: "cap-old", Kind: protocol.ThreadKindCaptain}}
	st.ActiveMessages["th-old"] = []protocol.Message{{ID: "m1", Text: "hi"}}
	st.ActiveTurnItems["th-old"] = []protocol.TurnItem{{ID: "ti1"}}
	st.ActiveRequests["th-old"] = []protocol.RuntimeRequest{{ID: "req1", Status: protocol.RequestStatusPending}}
	st.QueuedMessages["th-old"] = []protocol.QueuedMessage{{ID: "q1"}}
	st.CommandOutputs["ti1"] = "out"
	st.Hosts = []protocol.Host{{ID: "h1", Name: "host"}}
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat}}
	st.Sandboxes = []protocol.SandboxInstance{{ID: "sb1"}}
	st.SetProviders([]protocol.ProviderInfo{{ID: "claude", Models: []protocol.ModelInfo{{ID: "m1"}}}})
	st.Automations = []protocol.Automation{{ID: "a1"}}
	st.DriveVolumes = []protocol.DriveVolume{{ID: "v1"}}
	st.MemoryTopics = []protocol.MemoryTopic{{ID: "mem1"}}
	st.MCPServers = []protocol.MCPServer{{ID: "mcp1"}}
	st.NewTab(state.Route{Kind: state.RouteThread, ID: "th-old"})

	st.ResetForHubSwitch()

	if len(st.Projects) != 0 || len(st.Worktrees) != 0 || len(st.Threads) != 0 || len(st.Captains) != 0 ||
		len(st.ActiveMessages) != 0 || len(st.ActiveTurnItems) != 0 || len(st.ActiveRequests) != 0 ||
		len(st.QueuedMessages) != 0 || len(st.CommandOutputs) != 0 || len(st.Hosts) != 0 ||
		len(st.SandboxProviders) != 0 || len(st.Sandboxes) != 0 || len(st.Providers) != 0 || len(st.Models) != 0 ||
		st.ProvidersLoaded || len(st.Automations) != 0 || len(st.DriveVolumes) != 0 ||
		len(st.MemoryTopics) != 0 || len(st.MCPServers) != 0 || len(st.Layouts) != 0 || len(st.ClosedTabs) != 0 {
		t.Fatalf("ResetForHubSwitch left stale hub state behind")
	}
	if len(st.Tabs) != 1 || st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected single RouteNew tab after ResetForHubSwitch, got tabs=%+v route=%+v", st.Tabs, st.ActiveRoute())
	}
}

func TestAccentDefaultsAndPreferences(t *testing.T) {
	st := state.NewAppState(nil)
	if st.Accent != theme.DefaultAccentName {
		t.Fatalf("expected default Accent=%q, got %q", theme.DefaultAccentName, st.Accent)
	}
	if st.ResolvedAccentColor() != theme.AccentByName("Violet") {
		t.Fatalf("expected Violet accent color, got %v", st.ResolvedAccentColor())
	}

	st.ApplyPreferences(protocol.AppPreferences{
		ThemeMode:     "dark",
		ActiveThemeID: "accent-pink",
	})
	if st.Accent != "Pink" || st.ResolvedAccentColor() != theme.AccentByName("Pink") {
		t.Fatalf("expected Accent=Pink from preferences, got name=%q color=%v", st.Accent, st.ResolvedAccentColor())
	}
}

func TestThemePresetsCustomThemesAndModeGuard(t *testing.T) {
	st := state.NewAppState(nil)

	// 1. Hydrating a built-in preset restores background, surface, and accent.
	st.ApplyPreferences(protocol.AppPreferences{
		ThemeMode:     "dark",
		ActiveThemeID: "emerald-pine",
	})
	forest, ok := theme.FindBuiltInPreset("emerald-pine")
	if !ok {
		t.Fatal("missing emerald-pine preset")
	}
	forestBg, forestSurf, forestAcc := style.Hex(forest.BgHex), style.Hex(forest.SurfaceHex), style.Hex(forest.AccentHex)
	if !st.DarkMode || st.BackgroundColor != forestBg || st.SurfaceColor != forestSurf || st.AccentColor != forestAcc {
		t.Fatalf("unexpected Forest Pine state: dark=%v bg=%v surf=%v accent=%v", st.DarkMode, st.BackgroundColor, st.SurfaceColor, st.AccentColor)
	}
	ov := st.ResolvedThemeOverrides()
	if ov.Background != forestBg || ov.Surface != forestSurf || ov.Accent != forestAcc {
		t.Fatalf("unexpected ResolvedThemeOverrides: %+v", ov)
	}

	// 2. Switching to Light mode clears incompatible dark background/surface.
	st.SetThemeMode("light")
	if st.DarkMode || st.ThemeMode != "light" {
		t.Fatalf("expected light mode, got mode=%q dark=%v", st.ThemeMode, st.DarkMode)
	}
	if st.HasCustomThemeColors() {
		t.Fatalf("expected dark preset colors cleared on Light switch, got bg=%v surf=%v", st.BackgroundColor, st.SurfaceColor)
	}
	if st.Preferences.ActiveThemeID != "" {
		t.Fatalf("expected conflicting preset ActiveThemeID cleared, got %q", st.Preferences.ActiveThemeID)
	}

	// 3. Restoring a CustomTheme with custom background + surface via ApplyPreferences.
	fresh := state.NewAppState(nil)
	fresh.CustomThemes = []protocol.CustomTheme{
		{
			ID:         "custom-ocean",
			Name:       "Deep Ocean",
			Appearance: "dark",
			Tokens: map[string]string{
				"accent":     "#38bdf8",
				"background": "#0b192c",
				"surface":    "#12263f",
			},
		},
	}
	fresh.ApplyPreferences(protocol.AppPreferences{
		ThemeMode:     "dark",
		ActiveThemeID: "custom-ocean",
	})
	if fresh.BackgroundColor != style.Hex("#0b192c") || fresh.SurfaceColor != style.Hex("#12263f") || fresh.AccentColor != style.Hex("#38bdf8") {
		t.Fatalf("expected custom theme restored via ApplyPreferences, got bg=%v surf=%v acc=%v", fresh.BackgroundColor, fresh.SurfaceColor, fresh.AccentColor)
	}

	// 4. Even if DarkMode flips externally (e.g. OS System switch), ResolvedThemeOverrides blocks dark bg on light mode.
	fresh.DarkMode = false
	guarded := fresh.ResolvedThemeOverrides()
	if guarded.Background != (style.Color{}) || guarded.Surface != (style.Color{}) {
		t.Fatalf("expected dark overrides guarded off when DarkMode=false, got %+v", guarded)
	}
}

func TestSidebarModeActivityAndWindState(t *testing.T) {
	st := state.NewAppState(nil)
	if st.WindSeed == 0 {
		t.Fatalf("expected non-zero initial WindSeed, got 0")
	}
	initialSeed := st.WindSeed
	st.ReseedWind()
	if st.WindSeed != initialSeed+1 {
		t.Fatalf("expected WindSeed=%d, got %d", initialSeed+1, st.WindSeed)
	}
	// Wrap-around guard must never land on 0.
	st.WindSeed = math.MaxUint32
	st.ReseedWind()
	if st.WindSeed != 1 {
		t.Fatalf("expected wrap-around WindSeed=1, got %d", st.WindSeed)
	}

	if st.WindWakeSeq != 0 {
		t.Fatalf("expected initial WindWakeSeq=0, got %d", st.WindWakeSeq)
	}
	st.Preferences.BackgroundMode = theme.BgEffectWind
	st.WakeWind()
	st.WakeWind()
	if st.WindWakeSeq != 2 {
		t.Fatalf("expected WindWakeSeq=2, got %d", st.WindWakeSeq)
	}

	st.ApplyPreferences(protocol.AppPreferences{
		SidebarLayout: string(state.SidebarModeActivity),
	})
	if st.Sidebar.Mode != state.SidebarModeActivity {
		t.Fatalf("expected Sidebar.Mode=%q, got %q", state.SidebarModeActivity, st.Sidebar.Mode)
	}
}

func TestCLIUpdatesHelpersAndRealtimeProjection(t *testing.T) {
	st := state.NewAppState(nil)

	if st.SkillInstallBusy == nil || st.SkillUpdateBusy == nil ||
		st.CLIUpdateDismissed == nil || st.CLIUpdateBusy == nil ||
		st.CLIUpdateNeedsIdle == nil || st.CLIUpdateOutput == nil ||
		st.CLIUpdateError == nil {
		t.Fatal("expected skill/CLI update maps to be initialized non-nil")
	}

	if got := st.CLIUpdateKey("", "Claude"); got != "local|claude" {
		t.Fatalf("CLIUpdateKey(\"\", \"Claude\") = %q, want local|claude", got)
	}
	if got := st.CLIUpdateKey("host-vps", "codex"); got != "host-vps|codex" {
		t.Fatalf("CLIUpdateKey(\"host-vps\", \"codex\") = %q, want host-vps|codex", got)
	}

	updates := []protocol.CLIUpdateStatus{
		{HostID: "local", Provider: "claude", Installed: "1.0.0", Latest: "1.1.0", Available: true},
		{HostID: "local", Provider: "codex", Installed: "2.0.0", Latest: "2.0.0", Available: false},
	}

	// ApplyCLIUpdates stores updates without auto-opening a blocking popup;
	// undismissed updates surface quietly via UndismissedCLIUpdates / HasUndismissedCLIUpdates.
	st.CLIUpdatesLoading = true
	st.ApplyCLIUpdates(updates, false)
	if st.CLIUpdatesLoading {
		t.Fatal("expected CLIUpdatesLoading cleared by ApplyCLIUpdates")
	}
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected popup closed after ApplyCLIUpdates(..., false)")
	}
	outdated := st.OutdatedCLIUpdates()
	if len(outdated) != 1 || outdated[0].Provider != "claude" {
		t.Fatalf("unexpected OutdatedCLIUpdates: %+v", outdated)
	}
	if !st.HasUndismissedCLIUpdates() || len(st.UndismissedCLIUpdates()) != 1 {
		t.Fatalf("expected 1 undismissed CLI update, got %+v", st.UndismissedCLIUpdates())
	}

	// Even with openPopupIfNew=true, background arrivals must NOT auto-open ShowCLIUpdatePopup.
	st.ApplyCLIUpdates(updates, true)
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected ApplyCLIUpdates(..., true) never to auto-open blocking popup")
	}
	if !st.HasUndismissedCLIUpdates() {
		t.Fatal("expected HasUndismissedCLIUpdates()=true for undismissed update")
	}

	// User explicitly opens popover, then dismisses -> marks current latest dismissed and hides popover & indicator.
	st.ShowCLIUpdatePopup = true
	st.DismissCLIUpdatePopup()
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected popup hidden after DismissCLIUpdatePopup")
	}
	if !st.CLIUpdateDismissed["local|claude|1.1.0"] {
		t.Fatalf("expected dismissed key local|claude|1.1.0, got %+v", st.CLIUpdateDismissed)
	}
	if st.HasUndismissedCLIUpdates() || len(st.UndismissedCLIUpdates()) != 0 {
		t.Fatalf("expected 0 undismissed updates after DismissCLIUpdatePopup, got %+v", st.UndismissedCLIUpdates())
	}

	// Re-applying the same version keeps it dismissed and never opens the popup.
	st.ApplyCLIUpdates(updates, true)
	if st.ShowCLIUpdatePopup || st.HasUndismissedCLIUpdates() {
		t.Fatal("expected dismissed CLI update version to remain quiet and undismissed=false")
	}

	// A newer version arriving via EventCLIUpdatesAvailable surfaces as undismissed WITHOUT auto-opening popup.
	newer := protocol.ProviderCheckUpdatesResult{
		Updates: []protocol.CLIUpdateStatus{
			{HostID: "local", Provider: "claude", Installed: "1.0.0", Latest: "1.2.0", Available: true},
		},
	}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:        42,
			Kind:       protocol.EventCLIUpdatesAvailable,
			CLIUpdates: &newer,
		},
	})
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected EventCLIUpdatesAvailable NOT to auto-open ShowCLIUpdatePopup")
	}
	if !st.HasUndismissedCLIUpdates() || len(st.OutdatedCLIUpdates()) != 1 || st.CLIUpdates[0].Latest != "1.2.0" {
		t.Fatalf("expected EventCLIUpdatesAvailable to populate undismissed CLIUpdates, got undismissed=%v updates=%+v", st.HasUndismissedCLIUpdates(), st.CLIUpdates)
	}

	// Payload-only fallback (without typed CLIUpdates pointer) also projects cleanly without auto-opening popup.
	st.DismissCLIUpdatePopup()
	rawPayload, err := json.Marshal(protocol.ProviderCheckUpdatesResult{
		Updates: []protocol.CLIUpdateStatus{
			{HostID: "host-2", Provider: "codex", Installed: "0.1.0", Latest: "0.2.0", Available: true},
		},
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:     43,
			Kind:    protocol.EventCLIUpdatesAvailable,
			Payload: rawPayload,
		},
	})
	if st.ShowCLIUpdatePopup {
		t.Fatal("expected Payload fallback NOT to auto-open ShowCLIUpdatePopup")
	}
	if !st.HasUndismissedCLIUpdates() || len(st.OutdatedCLIUpdates()) != 1 || st.CLIUpdates[0].HostID != "host-2" {
		t.Fatalf("expected Payload fallback for EventCLIUpdatesAvailable, got undismissed=%v updates=%+v", st.HasUndismissedCLIUpdates(), st.CLIUpdates)
	}

	// HasBusyCLIUpdate reflects active update jobs.
	if st.HasBusyCLIUpdate() {
		t.Fatal("expected HasBusyCLIUpdate()=false initially")
	}
	st.CLIUpdateBusy["local|claude"] = true
	if !st.HasBusyCLIUpdate() {
		t.Fatal("expected HasBusyCLIUpdate()=true when an update is running")
	}

	// ResetForHubSwitch clears CLI/skill transient caches and global New Captain modal.
	st.OpenNewCaptainModal()
	if !st.ShowNewCaptainModal {
		t.Fatal("expected OpenNewCaptainModal to set ShowNewCaptainModal=true")
	}
	st.CloseNewCaptainModal()
	if st.ShowNewCaptainModal {
		t.Fatal("expected CloseNewCaptainModal to set ShowNewCaptainModal=false")
	}
	st.OpenNewCaptainModal()
	st.SkillRegistryResults = []protocol.SkillRegistryItem{{ID: "s1"}}
	st.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "s1", UpdateAvailable: true}}
	st.CLIUpdateBusy["local|claude"] = true
	st.CLIUpdateNeedsIdle["local|claude"] = true
	st.CLIUpdateOutput["local|claude"] = "ok"
	st.CLIUpdateError["local|claude"] = "err"
	st.ResetForHubSwitch()
	if len(st.CLIUpdates) != 0 || st.ShowCLIUpdatePopup || st.ShowNewCaptainModal || len(st.CLIUpdateDismissed) != 0 ||
		len(st.CLIUpdateBusy) != 0 || len(st.CLIUpdateNeedsIdle) != 0 ||
		len(st.CLIUpdateOutput) != 0 || len(st.CLIUpdateError) != 0 ||
		len(st.SkillRegistryResults) != 0 || len(st.SkillUpdates) != 0 {
		t.Fatal("expected ResetForHubSwitch to clear CLI, New Captain modal, and skill update state")
	}
}

func TestBaseBackendNewMethodsReturnUnavailable(t *testing.T) {
	var b state.Backend = state.BaseBackend{}
	ctx := context.Background()

	if _, err := b.SkillSearch(ctx, protocol.SkillSearchParams{Query: "git"}); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("SkillSearch err = %v, want ErrBackendUnavailable", err)
	}
	if _, err := b.SkillInstall(ctx, protocol.SkillInstallParams{}); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("SkillInstall err = %v, want ErrBackendUnavailable", err)
	}
	if _, err := b.SkillCheckUpdates(ctx, protocol.SkillCheckUpdatesParams{}); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("SkillCheckUpdates err = %v, want ErrBackendUnavailable", err)
	}
	if _, err := b.SkillUpdate(ctx, protocol.SkillUpdateParams{}); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("SkillUpdate err = %v, want ErrBackendUnavailable", err)
	}
	if _, err := b.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{}); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("CheckCLIUpdates err = %v, want ErrBackendUnavailable", err)
	}
	if _, err := b.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{}); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("UpdateProviderCLI err = %v, want ErrBackendUnavailable", err)
	}
}

type cloudSandboxTestBackend struct {
	state.BaseBackend
	calls []protocol.SandboxCreateParams
}

func (b *cloudSandboxTestBackend) Call(_ context.Context, method string, params any, result any) error {
	if method != protocol.MethodSandboxCreate {
		return nil
	}
	p, _ := params.(protocol.SandboxCreateParams)
	b.calls = append(b.calls, p)
	if out, ok := result.(*protocol.SandboxCreateResult); ok {
		hostID := "host-sb-" + string(p.ProviderID)
		*out = protocol.SandboxCreateResult{
			Sandbox: protocol.SandboxInstance{
				ID:         "sb-" + string(p.ProviderID),
				ProviderID: p.ProviderID,
				HostID:     hostID,
				Name:       p.Name,
				State:      "running",
			},
			Host: &protocol.Host{
				ID:   hostID,
				Name: p.Name,
				Kind: protocol.HostKindSandbox,
			},
		}
	}
	return nil
}

func TestCloudProviderHostHelpersAndEnsureCloudSandbox(t *testing.T) {
	if got := state.CloudProviderHostID(protocol.SandboxProviderBoat); got != "cloud:boat" {
		t.Fatalf("CloudProviderHostID(boat) = %q, want cloud:boat", got)
	}
	if got := state.CloudProviderHostID(""); got != "" {
		t.Fatalf("CloudProviderHostID(\"\") = %q, want empty", got)
	}
	if pid, ok := state.ParseCloudProviderHostID("cloud:daytona"); !ok || pid != protocol.SandboxProviderDaytona {
		t.Fatalf("ParseCloudProviderHostID(cloud:daytona) = (%q, %v), want (daytona, true)", pid, ok)
	}
	if _, ok := state.ParseCloudProviderHostID("cloud:"); ok {
		t.Fatal("expected ParseCloudProviderHostID(cloud:) to return false")
	}
	if _, ok := state.ParseCloudProviderHostID("host-boat-1"); ok {
		t.Fatal("expected ParseCloudProviderHostID(host-boat-1) to return false")
	}

	st := state.NewAppState(nil)
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude", Available: true, Authenticated: true,
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true}},
		},
	})
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: false}},
	}

	configured := st.ConfiguredSandboxProviders()
	if len(configured) != 1 || configured[0].ID != protocol.SandboxProviderBoat {
		t.Fatalf("ConfiguredSandboxProviders = %+v, want [boat]", configured)
	}
	boatCloud := state.CloudProviderHostID(protocol.SandboxProviderBoat)
	if !st.IsCloudProviderHost(boatCloud) || !st.IsRemoteHost(boatCloud) || st.IsLocalMacHost(boatCloud) {
		t.Fatalf("expected cloud host flags: cloud=%v remote=%v localMac=%v",
			st.IsCloudProviderHost(boatCloud), st.IsRemoteHost(boatCloud), st.IsLocalMacHost(boatCloud))
	}
	if got := st.HostDisplayName(boatCloud); got != "Cloud" {
		t.Fatalf("HostDisplayName with 1 configured provider = %q, want Cloud", got)
	}

	// Model & provider lookups fall back to local catalog for cloud hosts before creation.
	if provs := st.ProvidersForHost(boatCloud); len(provs) != 1 || provs[0].ID != "claude" {
		t.Fatalf("ProvidersForHost(cloud:boat) = %+v, want local claude provider", provs)
	}
	if mods := st.ModelsForHost(boatCloud); len(mods) != 1 || mods[0].ID != "claude-opus-4-6" {
		t.Fatalf("ModelsForHost(cloud:boat) = %+v, want local claude-opus-4-6 model", mods)
	}

	// With >1 configured provider, display name includes provider short name.
	st.SandboxProviders = append(st.SandboxProviders, protocol.SandboxProviderInfo{
		ID: protocol.SandboxProviderDaytona, Name: "Daytona", Credentials: protocol.SandboxCredentialStatus{Configured: true},
	})
	if got := st.HostDisplayName(boatCloud); got != "Cloud · boat.dev" {
		t.Fatalf("HostDisplayName(cloud:boat) with 2 configured = %q, want Cloud · boat.dev", got)
	}
	if got := st.HostDisplayName(state.CloudProviderHostID(protocol.SandboxProviderDaytona)); got != "Cloud · Daytona" {
		t.Fatalf("HostDisplayName(cloud:daytona) with 2 configured = %q, want Cloud · Daytona", got)
	}

	// EnsureCloudSandbox + ApplyCreatedSandbox provisions and upserts sandbox & host.
	bk := &cloudSandboxTestBackend{}
	res, targetHostID, err := state.EnsureCloudSandbox(context.Background(), bk, protocol.SandboxProviderDaytona, "Ship OAuth fix!", "https://github.com/org/repo.git")
	if err != nil {
		t.Fatalf("EnsureCloudSandbox failed: %v", err)
	}
	if targetHostID != "host-sb-daytona" {
		t.Fatalf("targetHostID = %q, want host-sb-daytona", targetHostID)
	}
	if len(bk.calls) != 1 || bk.calls[0].ProviderID != protocol.SandboxProviderDaytona || !bk.calls[0].Ephemeral || bk.calls[0].RepoURL != "https://github.com/org/repo.git" {
		t.Fatalf("unexpected sandbox.create params: %+v", bk.calls)
	}
	st.ApplyCreatedSandbox(res)
	if _, ok := st.HostByID("host-sb-daytona"); !ok {
		t.Fatal("expected ApplyCreatedSandbox to upsert host-sb-daytona")
	}
	if len(st.Sandboxes) != 1 || st.Sandboxes[0].ID != "sb-daytona" {
		t.Fatalf("expected ApplyCreatedSandbox to upsert sb-daytona, got %+v", st.Sandboxes)
	}

	// ProjectsForHost: Cloud includes both local checkout and Cloud Git-URL hub projects;
	// local host skips empty-RootPath Cloud projects; concrete remote host only returns its own.
	st.Projects = []protocol.Project{
		{ID: "p-local", Name: "local-app", RootPath: "/tmp/local-app"},
		{ID: "p-cloud", Name: "cloud-app", RepoIdentity: "https://github.com/org/cloud-app.git"},
		{ID: "p-remote", HostID: "host-sb-daytona", Name: "remote-app", RootPath: "/workspace/remote-app"},
	}
	localProjs := st.ProjectsForHost("")
	if len(localProjs) != 1 || localProjs[0].ID != "p-local" {
		t.Fatalf("ProjectsForHost(\"\") = %+v, want [p-local]", localProjs)
	}
	cloudProjs := st.ProjectsForHost(boatCloud)
	if len(cloudProjs) != 2 || cloudProjs[0].ID != "p-local" || cloudProjs[1].ID != "p-cloud" {
		t.Fatalf("ProjectsForHost(cloud:boat) = %+v, want [p-local, p-cloud]", cloudProjs)
	}
	remoteProjs := st.ProjectsForHost("host-sb-daytona")
	if len(remoteProjs) != 1 || remoteProjs[0].ID != "p-remote" {
		t.Fatalf("ProjectsForHost(host-sb-daytona) = %+v, want [p-remote]", remoteProjs)
	}

	// ProjectCloneURL extracts linked repo remote URL or RepoIdentity and normalizes owner/repo.
	urlCases := []struct {
		proj protocol.Project
		want string
	}{
		{
			proj: protocol.Project{Repos: []protocol.ProjectRepo{{RemoteURL: "https://github.com/org/linked.git"}}, RepoIdentity: "root:abc"},
			want: "https://github.com/org/linked.git",
		},
		{
			proj: protocol.Project{RepoIdentity: "https://github.com/org/repo.git"},
			want: "https://github.com/org/repo.git",
		},
		{
			proj: protocol.Project{RepoIdentity: "http://git.internal/team/app"},
			want: "http://git.internal/team/app",
		},
		{
			proj: protocol.Project{RepoIdentity: "ssh://git@github.com/org/repo.git"},
			want: "ssh://git@github.com/org/repo.git",
		},
		{
			proj: protocol.Project{RepoIdentity: "git@github.com:org/repo.git"},
			want: "git@github.com:org/repo.git",
		},
		{
			proj: protocol.Project{RepoIdentity: "acme/widgets"},
			want: "https://github.com/acme/widgets.git",
		},
		{
			proj: protocol.Project{RepoIdentity: "remote:acme/widgets"},
			want: "https://github.com/acme/widgets.git",
		},
		{
			proj: protocol.Project{RepoIdentity: "root:deadbeef"},
			want: "",
		},
		{
			proj: protocol.Project{RepoIdentity: "/tmp/local-repo"},
			want: "",
		},
	}
	for _, tc := range urlCases {
		if got := state.ProjectCloneURL(tc.proj); got != tc.want {
			t.Fatalf("ProjectCloneURL(%+v) = %q, want %q", tc.proj, got, tc.want)
		}
	}
}

type cleanupCloudSandboxTestBackend struct {
	state.BaseBackend
	deleted          []protocol.SandboxActionParams
	ctxErr           error
	timeoutRemaining time.Duration
	hasDeadline      bool
}

func (b *cleanupCloudSandboxTestBackend) Call(ctx context.Context, method string, params any, _ any) error {
	if method != protocol.MethodSandboxDelete {
		return nil
	}
	b.ctxErr = ctx.Err()
	if dl, ok := ctx.Deadline(); ok {
		b.hasDeadline = true
		b.timeoutRemaining = time.Until(dl)
	}
	if p, ok := params.(protocol.SandboxActionParams); ok {
		b.deleted = append(b.deleted, p)
	}
	return nil
}

func TestNormalizeLaunchHostIDAndCleanupCloudSandbox(t *testing.T) {
	st := state.NewAppState(nil)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
		{ID: "host-vps-1", Name: "Prod VPS", Kind: protocol.HostKindMachine},
		{
			ID:      "host-boat-1",
			Name:    "boat-api",
			Kind:    protocol.HostKindSandbox,
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "sb-1"},
		},
		{
			ID:      "host-e2b-1",
			Name:    "e2b-api",
			Kind:    protocol.HostKindSandbox,
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderE2B, SandboxID: "sb-2"},
		},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
		{ID: protocol.SandboxProviderE2B, Name: "E2B", Credentials: protocol.SandboxCredentialStatus{Configured: false}},
	}

	if got := st.NormalizeLaunchHostID(""); got != "" {
		t.Fatalf("NormalizeLaunchHostID(\"\") = %q, want empty", got)
	}
	if got := st.NormalizeLaunchHostID("local"); got != "" {
		t.Fatalf("NormalizeLaunchHostID(local) = %q, want empty", got)
	}
	if got := st.NormalizeLaunchHostID("host-vps-1"); got != "host-vps-1" {
		t.Fatalf("NormalizeLaunchHostID(host-vps-1) = %q, want host-vps-1", got)
	}
	if got := st.NormalizeLaunchHostID("cloud:boat"); got != "cloud:boat" {
		t.Fatalf("NormalizeLaunchHostID(cloud:boat) = %q, want cloud:boat", got)
	}
	if got := st.NormalizeLaunchHostID("cloud:e2b"); got != "" {
		t.Fatalf("NormalizeLaunchHostID(unconfigured cloud:e2b) = %q, want empty", got)
	}
	if got := st.NormalizeLaunchHostID("host-boat-1"); got != "cloud:boat" {
		t.Fatalf("NormalizeLaunchHostID(sandbox with configured provider) = %q, want cloud:boat", got)
	}
	if got := st.NormalizeLaunchHostID("host-e2b-1"); got != "" {
		t.Fatalf("NormalizeLaunchHostID(sandbox with unconfigured provider) = %q, want empty", got)
	}
	if got := st.NormalizeLaunchHostID("host-deleted"); got != "" {
		t.Fatalf("NormalizeLaunchHostID(deleted host) = %q, want empty", got)
	}

	// CleanupCloudSandbox detaches from a cancelled caller context and sends sandbox.delete.
	parentCtx, cancel := context.WithCancel(context.Background())
	cancel()
	bk := &cleanupCloudSandboxTestBackend{}
	sbRes := protocol.SandboxCreateResult{
		Sandbox: protocol.SandboxInstance{
			ID:         "sb-orphan-1",
			ProviderID: protocol.SandboxProviderBoat,
			HostID:     "host-sb-orphan-1",
		},
		Host: &protocol.Host{
			ID:   "host-sb-orphan-1",
			Kind: protocol.HostKindSandbox,
		},
	}
	state.CleanupCloudSandbox(parentCtx, bk, protocol.SandboxProviderBoat, sbRes, "host-sb-orphan-1")
	if len(bk.deleted) != 1 {
		t.Fatalf("expected 1 sandbox.delete cleanup call, got %d", len(bk.deleted))
	}
	if bk.deleted[0].ProviderID != protocol.SandboxProviderBoat || bk.deleted[0].SandboxID != "sb-orphan-1" || bk.deleted[0].HostID != "host-sb-orphan-1" {
		t.Fatalf("unexpected cleanup SandboxActionParams: %+v", bk.deleted[0])
	}
	if bk.ctxErr != nil {
		t.Fatalf("expected cleanup ctx detached from parent cancellation, got err=%v", bk.ctxErr)
	}
	if !bk.hasDeadline || bk.timeoutRemaining <= 5*time.Second || bk.timeoutRemaining > 20*time.Second {
		t.Fatalf("expected ~15s cleanup timeout, got hasDeadline=%v remaining=%v", bk.hasDeadline, bk.timeoutRemaining)
	}
}

func TestCloudProvidersIncludeGeminiClaudeAndCodex(t *testing.T) {
	for _, id := range []string{"claude", "codex", "antigravity"} {
		if !state.IsSandboxCompatibleProvider(id) {
			t.Fatalf("IsSandboxCompatibleProvider(%q) = false, want true", id)
		}
	}
	if state.IsSandboxCompatibleProvider("custom-local") {
		t.Fatal("IsSandboxCompatibleProvider(custom-local) = true, want false")
	}

	st := state.NewAppState(nil)
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
		{ID: "host-mac-remote", Name: "Mac Studio", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "antigravity", Name: "Antigravity", Available: true, Authenticated: true, DefaultModel: "gemini-3-pro",
			Models: []protocol.ModelInfo{{ID: "gemini-3-pro", ProviderID: "antigravity", Name: "Gemini 3 Pro", Enabled: true}},
		},
		{
			ID: "claude", Name: "Claude", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true}},
		},
		{
			ID: "codex", Name: "Codex", Available: true, Authenticated: true, DefaultModel: "gpt-5.4",
			Models: []protocol.ModelInfo{{ID: "gpt-5.4", ProviderID: "codex", Name: "GPT-5.4", Enabled: true}},
		},
		{
			ID: "custom-local", Name: "Custom Local", Available: true, Authenticated: true, DefaultModel: "local-only-1",
			Models: []protocol.ModelInfo{{ID: "local-only-1", ProviderID: "custom-local", Name: "Local Only 1", Enabled: true}},
		},
	})
	st.SetHostProviders("host-mac-remote", []protocol.ProviderInfo{
		{
			ID: "antigravity", Name: "Antigravity", Available: true, Authenticated: true, DefaultModel: "gemini-3-pro",
			Models: []protocol.ModelInfo{{ID: "gemini-3-pro", ProviderID: "antigravity", Name: "Gemini 3 Pro", Enabled: true}},
		},
	})

	// 1. Cloud/Docker sandbox host includes antigravity (Google Gemini), claude (Anthropic), and codex (OpenAI),
	// while filtering out non-sandbox providers when compatible providers are available.
	dockerCloud := state.CloudProviderHostID(protocol.SandboxProviderDocker)
	cloudProvs := st.ProvidersForHost(dockerCloud)
	if len(cloudProvs) != 3 || cloudProvs[0].ID != "antigravity" || cloudProvs[1].ID != "claude" || cloudProvs[2].ID != "codex" {
		t.Fatalf("ProvidersForHost(cloud:docker) = %+v, want [antigravity, claude, codex]", cloudProvs)
	}
	cloudModels := st.ModelsForHost(dockerCloud)
	if len(cloudModels) != 3 || cloudModels[0].ProviderID != "antigravity" || cloudModels[1].ProviderID != "claude" || cloudModels[2].ProviderID != "codex" {
		t.Fatalf("ModelsForHost(cloud:docker) = %+v, want antigravity+claude+codex", cloudModels)
	}

	// 2. Local host keeps all providers including antigravity and custom-local.
	localProvs := st.ProvidersForHost("")
	if len(localProvs) != 4 || localProvs[0].ID != "antigravity" {
		t.Fatalf("ProvidersForHost(\"\") = %+v, want all 4 including antigravity", localProvs)
	}

	// 3. Paired remote machine whose live HostProviders reports antigravity keeps antigravity.
	remoteProvs := st.ProvidersForHost("host-mac-remote")
	if len(remoteProvs) != 1 || remoteProvs[0].ID != "antigravity" {
		t.Fatalf("ProvidersForHost(host-mac-remote) = %+v, want [antigravity]", remoteProvs)
	}

	// 4. Graceful fallback when only non-sandbox providers exist (e.g. unit mocks).
	stOnlyMock := state.NewAppState(nil)
	stOnlyMock.SetProviders([]protocol.ProviderInfo{
		{
			ID: "custom-local", Name: "Custom Local", Available: true, Authenticated: true,
			Models: []protocol.ModelInfo{{ID: "local-only-1", ProviderID: "custom-local", Name: "Local Only 1", Enabled: true}},
		},
	})
	if fb := stOnlyMock.ProvidersForHost(dockerCloud); len(fb) != 1 || fb[0].ID != "custom-local" {
		t.Fatalf("expected graceful fallback when only custom-local exists, got %+v", fb)
	}
	if fbM := stOnlyMock.ModelsForHost(dockerCloud); len(fbM) != 1 || fbM[0].ID != "local-only-1" {
		t.Fatalf("expected graceful model fallback when only custom-local exists, got %+v", fbM)
	}
}

func TestThreadErrorsHintsRemovalAndErrorNotifDedup(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()

	capTh := protocol.Thread{
		ID:        "cap-err-1",
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Ops Captain",
		Status:    protocol.ThreadStatusWorking,
		UpdatedAt: now,
	}
	st.UpsertThread(capTh)
	st.OpenOrFocusThread(capTh.ID)
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != capTh.ID {
		t.Fatalf("expected active route on %s, got %+v", capTh.ID, st.ActiveRoute())
	}

	// 1. DeltaRunEnd(failed) stores ThreadErrors and marks both Threads and Captains as error.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:      100,
			Kind:     protocol.DeltaRunEnd,
			ThreadID: capTh.ID,
			RunID:    "run-fail-1",
			RunEnd: &protocol.RunEndDelta{
				RunID:  "run-fail-1",
				Status: protocol.RunStatusFailed,
				Error:  "  ⚠ claude not found in PATH  ",
			},
		},
	})
	if st.ThreadErrors[capTh.ID] != "⚠ claude not found in PATH" {
		t.Fatalf("expected raw trimmed error stored in ThreadErrors, got %q", st.ThreadErrors[capTh.ID])
	}
	if len(st.Captains) != 1 || st.Captains[0].Status != protocol.ThreadStatusError {
		t.Fatalf("expected Captain status=error, got %+v", st.Captains)
	}
	if st.Captains[0].LastError != "⚠ claude not found in PATH" {
		t.Fatalf("expected Captain LastError updated on DeltaRunEnd(failed), got %q", st.Captains[0].LastError)
	}
	if got := st.ThreadErrorMessage(st.Captains[0]); got != "claude not found in PATH" {
		t.Fatalf("ThreadErrorMessage = %q, want %q", got, "claude not found in PATH")
	}

	// 2. Fallback to latest error message in ActiveMessages when ThreadErrors and LastError are empty.
	delete(st.ThreadErrors, capTh.ID)
	st.Captains[0].LastError = ""
	st.ActiveMessages[capTh.ID] = []protocol.Message{
		{ID: "m-old", ThreadID: capTh.ID, Role: protocol.RoleAssistant, Status: "error", Text: "⚠ older error"},
		{ID: "m-user", ThreadID: capTh.ID, Role: protocol.RoleUser, Status: "complete", Text: "try again"},
		{ID: "m-new", ThreadID: capTh.ID, Role: protocol.RoleAssistant, Status: "error", Text: "⚠ sandbox healthz unreachable"},
	}
	if got := st.ThreadErrorMessage(st.Captains[0]); got != "sandbox healthz unreachable" {
		t.Fatalf("ThreadErrorMessage fallback = %q, want %q", got, "sandbox healthz unreachable")
	}
	if got := st.LastUserMessageID(capTh.ID); got != "m-user" {
		t.Fatalf("LastUserMessageID = %q, want m-user", got)
	}

	// 3. DeltaRunStart clears ThreadErrors and LastError.
	st.ThreadErrors[capTh.ID] = "temporary failure"
	st.Captains[0].LastError = "temporary failure"
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:      101,
			Kind:     protocol.DeltaRunStart,
			ThreadID: capTh.ID,
			RunID:    "run-2",
			RunStart: &protocol.RunStartDelta{RunID: "run-2"},
		},
	})
	if _, ok := st.ThreadErrors[capTh.ID]; ok {
		t.Fatalf("expected DeltaRunStart to clear ThreadErrors, got %q", st.ThreadErrors[capTh.ID])
	}
	if st.Captains[0].LastError != "" {
		t.Fatalf("expected DeltaRunStart to clear Captain LastError, got %q", st.Captains[0].LastError)
	}

	// 4. ErrorRecoveryHint & ErrorNeedsModelsSettings across all error categories.
	hintCases := []struct {
		errMsg     string
		wantSubstr string
		wantModels bool
	}{
		{"claude not found in PATH", "Settings → Models", true},
		{"provider binary not available on sandbox", "Settings → Models", true},
		{"provider unregistered", "Settings → Models", true},
		{"401 unauthorized: API key missing", "Authentication required", true},
		{"not authenticated with provider", "Authentication required", true},
		{"boat sandbox healthz connection refused", "delete this Captain to clean up its sandbox", false},
		{"docker daemon unreachable", "Sandbox or host could not be reached", false},
		{"INVALID_ARGUMENT: bad payload (code 400)", "The model rejected the request", false},
		{"unexpected EOF", "Retry the last turn, switch model, or delete", false},
	}
	for _, tc := range hintCases {
		gotHint := state.ErrorRecoveryHint(tc.errMsg)
		if !containsSubstring(gotHint, tc.wantSubstr) {
			t.Fatalf("ErrorRecoveryHint(%q) = %q, want substring %q", tc.errMsg, gotHint, tc.wantSubstr)
		}
		if gotModels := state.ErrorNeedsModelsSettings(tc.errMsg); gotModels != tc.wantModels {
			t.Fatalf("ErrorNeedsModelsSettings(%q) = %v, want %v", tc.errMsg, gotModels, tc.wantModels)
		}
	}

	// 5. HintDelete on TableThreads removes Captain from both slices, clears error/messages, and navigates away.
	st.ThreadErrors[capTh.ID] = "broken sandbox"
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeHint,
		Hint: &protocol.HintEvent{
			Seq:      102,
			Table:    protocol.TableThreads,
			Op:       protocol.HintDelete,
			EntityID: capTh.ID,
		},
	})
	if len(st.Captains) != 0 || len(st.Threads) != 0 {
		t.Fatalf("expected HintDelete to remove Captain from both slices, got captains=%d threads=%d", len(st.Captains), len(st.Threads))
	}
	if _, ok := st.ThreadErrors[capTh.ID]; ok {
		t.Fatal("expected HintDelete to clear ThreadErrors")
	}
	if _, ok := st.ActiveMessages[capTh.ID]; ok {
		t.Fatal("expected HintDelete to clear ActiveMessages")
	}
	if st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected HintDelete on active Captain to navigate to RouteNew, got %+v", st.ActiveRoute())
	}

	// 6. UpsertNotification with Kind=="error" pushes ToastError deduped by notification ID.
	st.Toasts = nil
	errNotif := protocol.NotificationItem{
		ID:        "notif-cap-fail-1",
		Kind:      "error",
		Title:     "Captain Ops failed to start",
		Body:      "sandbox unreachable",
		CreatedAt: now,
	}
	st.UpsertNotification(errNotif)
	st.UpsertNotification(errNotif) // duplicate ID must not push a second toast
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError || st.Toasts[0].Title != errNotif.Title {
		t.Fatalf("expected 1 deduped ToastError, got %+v", st.Toasts)
	}

	// 7. ResetForHubSwitch clears ThreadErrors.
	st.ThreadErrors["th-x"] = "stale error"
	st.ResetForHubSwitch()
	if len(st.ThreadErrors) != 0 {
		t.Fatalf("expected ResetForHubSwitch to clear ThreadErrors, got %+v", st.ThreadErrors)
	}
}

func TestThreadErrorMessageUsesLastErrorAndSyncNotificationsToasts(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()

	// 1. Pre-existing errored Captain hydrated on startup (empty ThreadErrors and ActiveMessages)
	// MUST surface protocol.Thread.LastError.
	preExisting := protocol.Thread{
		ID:        "cap-startup-err",
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Release Captain",
		Status:    protocol.ThreadStatusError,
		LastError: "  ⚠ provider binary not available: claude not found in PATH  ",
		UpdatedAt: now,
	}
	st.UpsertThread(preExisting)
	if len(st.ThreadErrors) != 0 || len(st.ActiveMessages) != 0 {
		t.Fatalf("expected empty ThreadErrors and ActiveMessages before test")
	}
	if got := st.ThreadErrorMessage(preExisting); got != "provider binary not available: claude not found in PATH" {
		t.Fatalf("ThreadErrorMessage(LastError) = %q, want %q", got, "provider binary not available: claude not found in PATH")
	}

	// 2. Live ThreadErrors takes precedence over an older th.LastError copy.
	st.ThreadErrors[preExisting.ID] = "live turn error: 401 unauthorized"
	if got := st.ThreadErrorMessage(preExisting); got != "live turn error: 401 unauthorized" {
		t.Fatalf("ThreadErrorMessage(live override) = %q, want %q", got, "live turn error: 401 unauthorized")
	}

	// 3. SetThreadStatus(Working) clears LastError across both Threads and Captains (e.g. Retry).
	delete(st.ThreadErrors, preExisting.ID)
	st.SetThreadStatus(preExisting.ID, protocol.ThreadStatusWorking)
	if st.Captains[0].LastError != "" || st.Threads[0].LastError != "" {
		t.Fatalf("expected SetThreadStatus(Working) to clear LastError, got captain=%q thread=%q",
			st.Captains[0].LastError, st.Threads[0].LastError)
	}

	// 4. DeltaRunEnd(completed) clears LastError.
	st.Captains[0].LastError = "old error"
	st.Threads[0].LastError = "old error"
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:      200,
			Kind:     protocol.DeltaRunEnd,
			ThreadID: preExisting.ID,
			RunID:    "run-ok",
			RunEnd:   &protocol.RunEndDelta{RunID: "run-ok", Status: protocol.RunStatusCompleted},
		},
	})
	if st.Captains[0].LastError != "" || st.Threads[0].LastError != "" {
		t.Fatalf("expected DeltaRunEnd(completed) to clear LastError, got captain=%q thread=%q",
			st.Captains[0].LastError, st.Threads[0].LastError)
	}

	// 5. SyncNotifications(false) during hydration marks pre-existing unread errors seen without spamming toasts.
	oldErr := protocol.NotificationItem{
		ID:        "notif-old-err",
		Kind:      "error",
		Title:     "Old failure",
		Body:      "yesterday",
		CreatedAt: now.Add(-time.Hour),
	}
	st.SyncNotifications([]protocol.NotificationItem{oldErr}, false)
	if len(st.Toasts) != 0 {
		t.Fatalf("expected hydration SyncNotifications(false) to push 0 toasts, got %+v", st.Toasts)
	}

	// 6. CDC TableNotifications SyncNotifications(true) surfaces newly inserted unread error notifications
	// as ToastError and deduplicates if DeltaNotification arrives for the same ID.
	newErr := protocol.NotificationItem{
		ID:        "notif-new-cap-err",
		Kind:      "error",
		Title:     `Captain "Ops" failed to start`,
		Body:      "claude not found in PATH",
		CreatedAt: now,
	}
	st.SyncNotifications([]protocol.NotificationItem{newErr, oldErr}, true)
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError || st.Toasts[0].Title != newErr.Title {
		t.Fatalf("expected 1 ToastError from CDC SyncNotifications(true), got %+v", st.Toasts)
	}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:          201,
			Kind:         protocol.DeltaNotification,
			Notification: &protocol.NotificationDelta{Notification: newErr},
		},
	})
	if len(st.Toasts) != 1 {
		t.Fatalf("expected DeltaNotification for already-toasted ID to dedupe, got %d toasts", len(st.Toasts))
	}

	// 7. DeltaNotification with empty ID and Kind=="error" must push exactly 1 toast (not 2).
	st.Toasts = nil
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq:  202,
			Kind: protocol.DeltaNotification,
			Notification: &protocol.NotificationDelta{
				Notification: protocol.NotificationItem{
					Kind:      "error",
					Title:     "Ephemeral error",
					Body:      "details",
					CreatedAt: now,
				},
			},
		},
	})
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError {
		t.Fatalf("expected 1 ToastError for empty-ID DeltaNotification, got %+v", st.Toasts)
	}
}

func TestPendingLaunchLifecycleAndSubSteps(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)

	// 1. StartPendingLaunch opens chat immediately, seeds placeholder + initial prompt.
	pendingID := st.NextPendingLaunchID()
	if !state.IsPendingLaunchID(pendingID) {
		t.Fatalf("expected NextPendingLaunchID to start with pending-, got %q", pendingID)
	}
	if state.IsPendingLaunchID("th-real-1") {
		t.Fatal("expected th-real-1 not to be a pending launch ID")
	}

	now := time.Now()
	pl := &state.PendingLaunch{
		ID:            pendingID,
		Kind:          protocol.ThreadKindCaptain,
		Title:         "Cloud Ops Captain",
		HostID:        "cloud:boat",
		HostLabel:     "Cloud · boat.dev",
		ProjectID:     "proj-1",
		ProjectName:   "glitched-nova",
		WorktreeMode:  "checkout",
		Branch:        "main",
		ProviderID:    "claude",
		ModelID:       "claude-opus-4-6",
		InitialPrompt: "Inspect the staging cluster",
		StartedAt:     now,
		Steps: []state.LaunchStep{
			{Key: "sandbox", Label: "Setting up boat.dev sandbox", Status: state.LaunchStepRunning, StartedAt: now},
			{Key: "clone_repo", Label: "Cloning glitched-nova", Status: state.LaunchStepPending},
			{Key: "create_thread", Label: "Starting Captain", Status: state.LaunchStepPending},
		},
	}
	st.StartPendingLaunch(pl)

	if st.PendingLaunch(pendingID) == nil {
		t.Fatalf("expected PendingLaunch stored for %s", pendingID)
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != pendingID {
		t.Fatalf("expected active route to open %s immediately, got %+v", pendingID, st.ActiveRoute())
	}
	if th, ok := st.FindThread(pendingID); !ok || th.Kind != protocol.ThreadKindCaptain || th.Status != protocol.ThreadStatusWorking {
		t.Fatalf("expected placeholder Captain in working status, got ok=%v th=%+v", ok, th)
	}
	if len(st.Captains) != 1 || st.Captains[0].ID != pendingID {
		t.Fatalf("expected placeholder Captain in st.Captains, got %+v", st.Captains)
	}
	msgs := st.MessagesFor(pendingID)
	if len(msgs) != 1 || msgs[0].Role != protocol.RoleUser || msgs[0].Text != "Inspect the staging cluster" {
		t.Fatalf("expected initial prompt seeded in ActiveMessages, got %+v", msgs)
	}
	if lbl := st.ActivePendingStepLabel(pendingID); lbl != "Setting up boat.dev sandbox" {
		t.Fatalf("expected active step label 'Setting up boat.dev sandbox', got %q", lbl)
	}

	// Open a second tab pointing to the same pending thread and create a layout for it.
	st.NewTab(state.Route{Kind: state.RouteThread, ID: pendingID})
	lay := state.DefaultThreadLayout(pendingID)
	st.Layouts[pendingID] = lay
	if lay == nil || lay.ThreadID != pendingID {
		t.Fatalf("expected layout created for %s, got %+v", pendingID, lay)
	}

	// 2. ApplySetupProgress dynamically inserts granular daemon sub-steps before pending clone_repo/create_thread.
	st.ApplySetupProgress(pendingID, "base_image", "Pulling base image", "ubuntu:24.04", "running", "")
	if lbl := st.ActivePendingStepLabel(pendingID); lbl != "Pulling base image" {
		t.Fatalf("expected active step label to reflect granular sub-step, got %q", lbl)
	}
	st.ApplySetupProgress(pendingID, "base_image", "", "Image ready", "done", "")
	st.ApplySetupProgress(pendingID, "wait_running", "Starting container", "Waiting for sandbox VM", "running", "")
	st.ApplySetupProgress(pendingID, "sandbox", "", "Sandbox ready", "done", "")
	st.ApplySetupProgress(pendingID, "clone_repo", "", "https://github.com/acme/nova.git", "running", "")
	if lbl := st.ActivePendingStepLabel(pendingID); lbl != "Cloning glitched-nova" {
		t.Fatalf("expected active step label 'Cloning glitched-nova', got %q", lbl)
	}

	// Verify ordering: sandbox -> base_image -> wait_running -> clone_repo -> create_thread
	gotKeys := make([]string, 0, len(pl.Steps))
	for _, s := range pl.Steps {
		gotKeys = append(gotKeys, s.Key)
	}
	wantKeys := []string{"sandbox", "base_image", "wait_running", "clone_repo", "create_thread"}
	if len(gotKeys) != len(wantKeys) {
		t.Fatalf("unexpected step keys %v, want %v", gotKeys, wantKeys)
	}
	for i := range wantKeys {
		if gotKeys[i] != wantKeys[i] {
			t.Fatalf("step[%d]=%q, want %q (all=%v)", i, gotKeys[i], wantKeys[i], gotKeys)
		}
	}
	if pl.Steps[2].Status != state.LaunchStepDone {
		t.Fatalf("expected wait_running completed when sandbox finished, got %s", pl.Steps[2].Status)
	}

	// 3. CompletePendingLaunch seamlessly swaps pendingID -> real ID across tabs, history, layouts, and messages.
	realCap := protocol.Thread{
		ID:         "cap-real-42",
		Kind:       protocol.ThreadKindCaptain,
		Title:      "Cloud Ops Captain (Live)",
		Status:     protocol.ThreadStatusWorking,
		HostID:     "host-boat-42",
		ProjectID:  "proj-remote-1",
		ProviderID: "claude",
		ModelID:    "claude-opus-4-6",
	}
	st.CompletePendingLaunch(pendingID, realCap)

	if st.PendingLaunch(pendingID) != nil {
		t.Fatal("expected PendingLaunch removed after CompletePendingLaunch")
	}
	if _, ok := st.FindThread(pendingID); ok {
		t.Fatal("expected placeholder thread removed after CompletePendingLaunch")
	}
	if th, ok := st.FindThread("cap-real-42"); !ok || th.Title != "Cloud Ops Captain (Live)" {
		t.Fatalf("expected real Captain upserted, got ok=%v th=%+v", ok, th)
	}
	if len(st.Captains) != 1 || st.Captains[0].ID != "cap-real-42" {
		t.Fatalf("expected only real Captain in st.Captains, got %+v", st.Captains)
	}
	if len(st.Tabs) != 2 {
		t.Fatalf("expected tabs preserved (2), got %d", len(st.Tabs))
	}
	for i, tab := range st.Tabs {
		if tab.Route.Kind != state.RouteThread || tab.Route.ID != "cap-real-42" {
			t.Fatalf("tab[%d] route not migrated: %+v", i, tab.Route)
		}
		if tab.Title != "Cloud Ops Captain (Live)" {
			t.Fatalf("tab[%d] title not updated: %q", i, tab.Title)
		}
		for j, h := range tab.History {
			if h.Kind == state.RouteThread && h.ID == pendingID {
				t.Fatalf("tab[%d].History[%d] still points to pendingID", i, j)
			}
		}
	}
	migratedMsgs := st.MessagesFor("cap-real-42")
	if len(migratedMsgs) != 1 || migratedMsgs[0].ThreadID != "cap-real-42" || migratedMsgs[0].Text != "Inspect the staging cluster" {
		t.Fatalf("expected messages migrated to cap-real-42, got %+v", migratedMsgs)
	}
	if len(st.MessagesFor(pendingID)) != 0 {
		t.Fatalf("expected pending messages deleted, got %+v", st.MessagesFor(pendingID))
	}
	if _, stillPending := st.Layouts[pendingID]; stillPending {
		t.Fatal("expected pending layout entry deleted")
	}
	if migratedLay := st.Layouts["cap-real-42"]; migratedLay == nil || migratedLay.ThreadID != "cap-real-42" {
		t.Fatalf("expected layout migrated to cap-real-42, got %+v", migratedLay)
	}

	// 4. FailPendingLaunch & DismissPendingLaunch
	failID := st.NextPendingLaunchID()
	st.StartPendingLaunch(&state.PendingLaunch{
		ID:    failID,
		Kind:  protocol.ThreadKindThread,
		Title: "Failing launch",
		Steps: []state.LaunchStep{
			{Key: "sandbox", Label: "Setting up Docker sandbox", Status: state.LaunchStepRunning, StartedAt: now},
			{Key: "create_thread", Label: "Starting thread", Status: state.LaunchStepPending},
		},
	})
	st.FailPendingLaunch(failID, "docker daemon unreachable")

	fpl := st.PendingLaunch(failID)
	if fpl == nil || !fpl.Failed || fpl.Error != "docker daemon unreachable" {
		t.Fatalf("expected failed PendingLaunch, got %+v", fpl)
	}
	if fpl.Steps[0].Status != state.LaunchStepError || fpl.Steps[0].Error != "docker daemon unreachable" {
		t.Fatalf("expected running step marked LaunchStepError, got %+v", fpl.Steps[0])
	}
	if lbl := st.ActivePendingStepLabel(failID); lbl != "Setting up Docker sandbox" {
		t.Fatalf("expected failed step label, got %q", lbl)
	}
	if th, ok := st.FindThread(failID); !ok || th.Status != protocol.ThreadStatusError {
		t.Fatalf("expected placeholder thread marked error, got ok=%v th=%+v", ok, th)
	}
	if st.ThreadErrors[failID] != "docker daemon unreachable" {
		t.Fatalf("expected ThreadErrors populated, got %q", st.ThreadErrors[failID])
	}

	st.DismissPendingLaunch(failID)
	if st.PendingLaunch(failID) != nil {
		t.Fatal("expected DismissPendingLaunch to delete pending launch")
	}
	if _, ok := st.FindThread(failID); ok {
		t.Fatal("expected DismissPendingLaunch to remove placeholder thread")
	}
	if st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected dismissing active pending thread to navigate to RouteNew, got %+v", st.ActiveRoute())
	}

	// 5. ResetForHubSwitch clears PendingLaunches.
	hubID := st.NextPendingLaunchID()
	st.StartPendingLaunch(&state.PendingLaunch{
		ID:    hubID,
		Title: "Switch test",
	})
	st.ResetForHubSwitch()
	if len(st.PendingLaunches) != 0 {
		t.Fatalf("expected ResetForHubSwitch to clear PendingLaunches, got %+v", st.PendingLaunches)
	}
}

func containsSubstring(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestFormatRelativeAgoAttentionAndVisualArtifactHelpers(t *testing.T) {
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	if got := state.FormatRelativeAgo(now, time.Time{}); got != "Just now" {
		t.Fatalf("zero time = %q, want Just now", got)
	}
	if got := state.FormatRelativeAgo(now, now.Add(-20*time.Second)); got != "Just now" {
		t.Fatalf("20s ago = %q, want Just now", got)
	}
	if got := state.FormatRelativeAgo(now, now.Add(-5*time.Minute)); got != "5m ago" {
		t.Fatalf("5m ago = %q, want 5m ago", got)
	}
	if got := state.FormatRelativeAgo(now, now.Add(-2*time.Hour)); got != "2h ago" {
		t.Fatalf("2h ago = %q, want 2h ago", got)
	}
	if got := state.FormatRelativeAgo(now, now.Add(-49*time.Hour)); got != "2d ago" {
		t.Fatalf("49h ago = %q, want 2d ago", got)
	}

	st := state.NewAppState(nil)
	th := protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", NeedsAttention: true}
	if got := st.AttentionLabel(th); got != "Needs you" {
		t.Fatalf("fallback AttentionLabel = %q, want Needs you", got)
	}
	if tip := st.AttentionTooltip(th); tip != "Needs you" {
		t.Fatalf("fallback AttentionTooltip = %q, want Needs you", tip)
	}

	// Thread.AttentionReason surfaces before ActiveRequests[th.ID] is fetched.
	thWithReason := protocol.Thread{
		ID:              "cap-reason",
		Kind:            protocol.ThreadKindCaptain,
		Title:           "Deploy Captain",
		NeedsAttention:  true,
		AttentionReason: "  Pick deployment strategy  ",
	}
	if got := st.AttentionLabel(thWithReason); got != "Pick deployment strategy" {
		t.Fatalf("AttentionLabel with AttentionReason = %q, want Pick deployment strategy", got)
	}
	if tip := st.AttentionTooltip(thWithReason); tip != "Pick deployment strategy" {
		t.Fatalf("AttentionTooltip with AttentionReason = %q, want Pick deployment strategy", tip)
	}

	// Once ActiveRequests[th.ID] is populated, PendingRequestTitle takes precedence.
	th.AttentionReason = "Hydrated fallback reason"
	st.ActiveRequests["cap-1"] = []protocol.RuntimeRequest{
		{
			ID:          "req-1",
			ThreadID:    "cap-1",
			Kind:        protocol.RequestKindClarify,
			Status:      protocol.RequestStatusPending,
			Title:       "Approve prod rollout",
			Description: "Ready to deploy v2.4 to production cluster.",
		},
	}
	if got := st.AttentionLabel(th); got != "Approve prod rollout" {
		t.Fatalf("AttentionLabel = %q, want Approve prod rollout", got)
	}
	if tip := st.AttentionTooltip(th); !containsSubstring(tip, "Approve prod rollout") || !containsSubstring(tip, "Ready to deploy v2.4") {
		t.Fatalf("unexpected AttentionTooltip: %q", tip)
	}

	// ParseNotificationTurnItem
	ntfItem := protocol.TurnItem{
		ID:            "ntf-1",
		Kind:          protocol.TurnItemKindNotification,
		Phase:         protocol.TurnPhaseDone,
		Title:         "Agent completed: Auth Refresh Worker",
		InputSummary:  `{"fromThreadId":"thr-crew-7","fromTitle":"Auth Refresh Worker","status":"completed","summary":"Migrated JWT refresh flow and added 12 tests.","branch":"feat/jwt-refresh"}`,
		OutputPreview: "Migrated JWT refresh flow and added 12 tests.",
	}
	ntf := state.ParseNotificationTurnItem(ntfItem)
	if ntf.StatusLabel != "Completed" || ntf.FromThreadID != "thr-crew-7" || ntf.Branch != "feat/jwt-refresh" {
		t.Fatalf("unexpected ParseNotificationTurnItem: %+v", ntf)
	}

	// ParseHTMLVisualTurnItem + OpenVisualArtifact
	visItem := protocol.TurnItem{
		ID:            "vis-1",
		Kind:          protocol.TurnItemMCPTool,
		ToolName:      "html_render",
		OutputPreview: `{"kind":"html_visual","id":"html_arch_1","title":"Architecture Flow","description":"Component dependency graph","fileUrl":"file:///tmp/arch.html","artifactPath":"/tmp/arch.html"}`,
	}
	vis, ok := state.ParseHTMLVisualTurnItem(visItem, "")
	if !ok || vis.Title != "Architecture Flow" || vis.Description != "Component dependency graph" || vis.FileURL != "file:///tmp/arch.html" {
		t.Fatalf("unexpected ParseHTMLVisualTurnItem: ok=%v vis=%+v", ok, vis)
	}

	// Also unwrap tool_call envelopes around html_render.
	wrappedVisItem := protocol.TurnItem{
		ID:            "vis-wrapped",
		Kind:          protocol.TurnItemMCPTool,
		ToolName:      "mcp__nova__tool_call",
		OutputPreview: `{"tool":"html_render","result":{"kind":"html_visual","id":"html_wrapped_1","title":"Latency Chart","description":"p95 over time","fileUrl":"file:///tmp/latency.html","artifactPath":"/tmp/latency.html"}}`,
	}
	wrappedVis, ok := state.ParseHTMLVisualTurnItem(wrappedVisItem, "")
	if !ok || wrappedVis.Title != "Latency Chart" || wrappedVis.FileURL != "file:///tmp/latency.html" {
		t.Fatalf("unexpected wrapped ParseHTMLVisualTurnItem: ok=%v vis=%+v", ok, wrappedVis)
	}

	// Match client-prefixed html_render tool names (Claude mcp__nova__html_render, Codex mcp_nova_html_render).
	for _, toolName := range []string{"mcp__nova__html_render", "mcp_nova_html_render"} {
		prefixed := protocol.TurnItem{
			ID:            "vis-" + toolName,
			Kind:          protocol.TurnItemMCPTool,
			ToolName:      toolName,
			OutputPreview: `{"kind":"html_visual","id":"html_prefixed","title":"Prefixed Chart","fileUrl":"file:///tmp/prefixed.html"}`,
		}
		got, ok := state.ParseHTMLVisualTurnItem(prefixed, "")
		if !ok || got.Title != "Prefixed Chart" || got.FileURL != "file:///tmp/prefixed.html" {
			t.Fatalf("ParseHTMLVisualTurnItem(%q): ok=%v got=%+v", toolName, ok, got)
		}
	}

	tabID := st.OpenVisualArtifact("cap-1", vis.FileURL, vis.Title)
	if tabID == "" {
		t.Fatal("expected non-empty tabID from OpenVisualArtifact")
	}
	if st.PreviewURLs["cap-1"] != "file:///tmp/arch.html" {
		t.Fatalf("expected PreviewURLs[cap-1] stored, got %q", st.PreviewURLs["cap-1"])
	}
	layout := st.LayoutForThread("cap-1")
	side := layout.Root.FindNode(layout.ActivePaneID)
	if side == nil || side.ActiveTab() == nil {
		t.Fatalf("expected active side tab after OpenVisualArtifact, got layout=%+v", layout)
	}
	tab := side.ActiveTab()
	if tab.Kind != state.PanePreview || tab.Path != "file:///tmp/arch.html" || tab.Title != "Architecture Flow" {
		t.Fatalf("unexpected PanePreview tab: %+v", tab)
	}
}

func TestAddProjectModalStateAndFindExistingProject(t *testing.T) {
	st := state.NewAppState(nil)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true},
		{ID: "vps-1", Name: "prod-vps", Kind: protocol.HostKindMachine},
	}

	// OpenAddProjectModal populates fields and increments OpenSeq.
	called := false
	st.OpenAddProjectModal("vps-1", "GitHub", func(p protocol.Project) {
		called = true
	})
	if !st.AddProjectModal.Open || st.AddProjectModal.HostID != "vps-1" || st.AddProjectModal.InitialTab != "github" || st.AddProjectModal.OpenSeq != 1 || st.AddProjectModal.OnCreated == nil {
		t.Fatalf("unexpected AddProjectModal state after Open: %+v", st.AddProjectModal)
	}
	st.AddProjectModal.OnCreated(protocol.Project{ID: "p1"})
	if !called {
		t.Fatal("expected OnCreated callback to be invoked")
	}

	// CloseAddProjectModal resets fields but preserves OpenSeq.
	st.CloseAddProjectModal()
	if st.AddProjectModal.Open || st.AddProjectModal.HostID != "" || st.AddProjectModal.InitialTab != "" || st.AddProjectModal.OnCreated != nil || st.AddProjectModal.OpenSeq != 1 {
		t.Fatalf("unexpected AddProjectModal state after Close: %+v", st.AddProjectModal)
	}

	// ResetForHubSwitch closes AddProjectModal cleanly.
	st.OpenAddProjectModal("cloud:boat", "url", func(protocol.Project) {})
	if st.AddProjectModal.OpenSeq != 2 {
		t.Fatalf("expected OpenSeq=2 on reopen, got %d", st.AddProjectModal.OpenSeq)
	}
	st.ResetForHubSwitch()
	if st.AddProjectModal.Open || st.AddProjectModal.OnCreated != nil {
		t.Fatalf("expected ResetForHubSwitch to close AddProjectModal, got %+v", st.AddProjectModal)
	}

	// NormalizeRepoRef across URL, SSH, remote:, shorthand, and local-only inputs.
	cases := []struct {
		in   string
		want string
	}{
		{"Owner/Repo", "owner/repo"},
		{"remote:Owner/Repo.git", "owner/repo"},
		{"https://github.com/Owner/Repo.git", "owner/repo"},
		{"http://github.com/Owner/Repo/", "owner/repo"},
		{"ssh://git@github.com/Owner/Repo.git", "owner/repo"},
		{"git@github.com:Owner/Repo.git", "owner/repo"},
		{"root:deadbeef", ""},
		{"gitdir:/tmp/foo", ""},
		{"/Users/dev/my-repo", ""},
		{"~/Projects/my-repo", ""},
	}
	for _, tc := range cases {
		if got := state.NormalizeRepoRef(tc.in); got != tc.want {
			t.Errorf("NormalizeRepoRef(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// FindExistingProject matches cleaned path, RepoIdentity, and Repos[] within host scope.
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true},
		{ID: "vps-1", Name: "prod-vps", Kind: protocol.HostKindMachine},
	}
	st.UpsertProject(protocol.Project{
		ID:           "p-local",
		Name:         "nova",
		RootPath:     "/Users/dev/nova/",
		RepoIdentity: "remote:acme/nova",
	})
	st.UpsertProject(protocol.Project{
		ID:       "p-remote",
		HostID:   "vps-1",
		Name:     "nova-vps",
		RootPath: "/srv/repos/nova",
		Repos: []protocol.ProjectRepo{
			{RemoteURL: "git@github.com:acme/nova.git", LocalPath: "/srv/repos/nova"},
		},
	})
	st.UpsertProject(protocol.Project{
		ID:           "p-cloud",
		Name:         "cloud-api",
		RepoIdentity: "https://github.com/acme/cloud-api.git",
	})

	if got, ok := st.FindExistingProject("", "/Users/dev/nova", ""); !ok || got.ID != "p-local" {
		t.Fatalf("expected local path match p-local, got ok=%v proj=%+v", ok, got)
	}
	if got, ok := st.FindExistingProject("local", "", "https://github.com/Acme/Nova.git"); !ok || got.ID != "p-local" {
		t.Fatalf("expected local repoRef match p-local, got ok=%v proj=%+v", ok, got)
	}
	if got, ok := st.FindExistingProject("vps-1", "", "acme/nova"); !ok || got.ID != "p-remote" {
		t.Fatalf("expected remote repoRef match p-remote, got ok=%v proj=%+v", ok, got)
	}
	if _, ok := st.FindExistingProject("vps-1", "/Users/dev/nova", ""); ok {
		t.Fatal("expected local path NOT to match remote host scope")
	}
	if got, ok := st.FindExistingProject("cloud:boat", "", "acme/cloud-api"); !ok || got.ID != "p-cloud" {
		t.Fatalf("expected cloud repoRef match p-cloud, got ok=%v proj=%+v", ok, got)
	}

	// Committed local git repo has RepoIdentity="root:<sha>" and linked Repos[0] carrying RemoteURL/RepoFullName.
	st.UpsertProject(protocol.Project{
		ID:           "p-committed",
		Name:         "glitched-nova",
		RootPath:     "/Users/dev/glitched-nova",
		RepoIdentity: "root:0123456789abcdef0123456789abcdef01234567",
		Repos: []protocol.ProjectRepo{
			{
				ProjectID:    "p-committed",
				Name:         "glitched-nova",
				RepoFullName: "bigx333/glitched-nova",
				LocalPath:    "/Users/dev/glitched-nova",
				RemoteURL:    "git@github.com:bigx333/glitched-nova.git",
			},
		},
	})
	if got, ok := st.FindExistingProject("", "", "bigx333/glitched-nova"); !ok || got.ID != "p-committed" {
		t.Fatalf("expected committed local repo to match FindExistingProject by owner/repo, got ok=%v proj=%+v", ok, got)
	}
	if got, ok := st.FindExistingProject("local", "", "https://github.com/bigx333/glitched-nova.git"); !ok || got.ID != "p-committed" {
		t.Fatalf("expected committed local repo to match FindExistingProject by HTTPS URL, got ok=%v proj=%+v", ok, got)
	}
	if gotURL := state.ProjectCloneURL(st.Projects[len(st.Projects)-1]); gotURL != "git@github.com:bigx333/glitched-nova.git" {
		t.Fatalf("expected ProjectCloneURL to return git@github.com:bigx333/glitched-nova.git, got %q", gotURL)
	}
	// RepoFullName-only entry (without RemoteURL) also matches FindExistingProject and ProjectCloneURL.
	st.UpsertProject(protocol.Project{
		ID:           "p-fullname-only",
		Name:         "fullname-only",
		RootPath:     "/Users/dev/fullname-only",
		RepoIdentity: "root:fedcba9876543210fedcba9876543210fedcba98",
		Repos: []protocol.ProjectRepo{
			{
				ProjectID:    "p-fullname-only",
				Name:         "fullname-only",
				RepoFullName: "owner/repo",
				LocalPath:    "/Users/dev/fullname-only",
			},
		},
	})
	if got, ok := st.FindExistingProject("", "", "owner/repo"); !ok || got.ID != "p-fullname-only" {
		t.Fatalf("expected RepoFullName-only repo to match FindExistingProject, got ok=%v proj=%+v", ok, got)
	}
	if gotURL := state.ProjectCloneURL(st.Projects[len(st.Projects)-1]); gotURL != "https://github.com/owner/repo.git" {
		t.Fatalf("expected ProjectCloneURL to normalize RepoFullName, got %q", gotURL)
	}
}

func TestAppState_PromptSuggestionsProjectionAndGuards(t *testing.T) {
	st := state.NewAppState(nil)
	th := protocol.Thread{
		ID:     "thr_ps_1",
		Kind:   protocol.ThreadKindThread,
		Title:  "Feature",
		Status: protocol.ThreadStatusIdle,
	}
	capTh := protocol.Thread{
		ID:     "cap_ps_1",
		Kind:   protocol.ThreadKindCaptain,
		Title:  "Release Captain",
		Status: protocol.ThreadStatusIdle,
	}
	st.Threads = []protocol.Thread{th}
	st.Captains = []protocol.Thread{capTh}

	// 1. DeltaPromptSuggestion sets suggestion for thread and Captain.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:     protocol.DeltaPromptSuggestion,
			ThreadID: th.ID,
			RunID:    "run_1",
			PromptSuggestion: &protocol.PromptSuggestionDelta{
				ThreadID: th.ID,
				RunID:    "run_1",
				Text:     "Run the test suite",
			},
		},
	})
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:     protocol.DeltaPromptSuggestion,
			ThreadID: capTh.ID,
			RunID:    "cap_run_1",
			PromptSuggestion: &protocol.PromptSuggestionDelta{
				ThreadID: capTh.ID,
				RunID:    "cap_run_1",
				Text:     "Check crew status",
			},
		},
	})

	txt, runID, ok := st.ActivePromptSuggestion(th.ID)
	if !ok || txt != "Run the test suite" || runID != "run_1" {
		t.Fatalf("ActivePromptSuggestion(thread) = (%q, %q, %v), want (Run the test suite, run_1, true)", txt, runID, ok)
	}
	capTxt, capRunID, capOK := st.ActivePromptSuggestion(capTh.ID)
	if !capOK || capTxt != "Check crew status" || capRunID != "cap_run_1" {
		t.Fatalf("ActivePromptSuggestion(captain) = (%q, %q, %v), want (Check crew status, cap_run_1, true)", capTxt, capRunID, capOK)
	}

	// 2. Preference disabled hides suggestion.
	off := false
	st.Preferences.PromptSuggestions = &off
	if _, _, ok := st.ActivePromptSuggestion(th.ID); ok {
		t.Fatalf("expected ActivePromptSuggestion == false when preference disabled")
	}
	on := true
	st.Preferences.PromptSuggestions = &on
	if _, _, ok := st.ActivePromptSuggestion(th.ID); !ok {
		t.Fatalf("expected ActivePromptSuggestion == true when preference re-enabled")
	}

	// 3. DismissPromptSuggestion hides current runID, but a newer runID appears.
	st.DismissPromptSuggestion(th.ID)
	if _, _, ok := st.ActivePromptSuggestion(th.ID); ok {
		t.Fatalf("expected dismissed run_1 suggestion to be hidden")
	}
	st.SetPromptSuggestion(th.ID, &protocol.PromptSuggestionDelta{
		ThreadID: th.ID,
		RunID:    "run_2",
		Text:     "Open a PR",
	})
	if txt, runID, ok := st.ActivePromptSuggestion(th.ID); !ok || txt != "Open a PR" || runID != "run_2" {
		t.Fatalf("expected new run_2 suggestion active after dismissing run_1, got (%q, %q, %v)", txt, runID, ok)
	}

	// 4. Empty-runID dismiss uses "__any__" sentinel.
	st.SetPromptSuggestion(th.ID, &protocol.PromptSuggestionDelta{
		ThreadID: th.ID,
		Text:     "Push branch",
	})
	st.DismissPromptSuggestion(th.ID)
	if _, _, ok := st.ActivePromptSuggestion(th.ID); ok {
		t.Fatalf("expected empty-runID dismissed suggestion to be hidden")
	}

	// 5. Working / archived guards.
	st.SetPromptSuggestion(th.ID, &protocol.PromptSuggestionDelta{
		ThreadID: th.ID,
		RunID:    "run_3",
		Text:     "Review diff",
	})
	st.Threads[0].Archived = true
	if _, _, ok := st.ActivePromptSuggestion(th.ID); ok {
		t.Fatalf("expected archived thread to hide prompt suggestion")
	}
	st.Threads[0].Archived = false
	st.Threads[0].Status = protocol.ThreadStatusWorking
	if _, _, ok := st.ActivePromptSuggestion(th.ID); ok {
		t.Fatalf("expected working thread to hide prompt suggestion")
	}
	st.Threads[0].Status = protocol.ThreadStatusIdle

	// 6. DeltaRuntimeRequest (pending) clears suggestion.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:     protocol.DeltaRuntimeRequest,
			ThreadID: th.ID,
			RuntimeRequest: &protocol.RuntimeRequestDelta{
				Request: protocol.RuntimeRequest{
					ID:       "req_1",
					ThreadID: th.ID,
					Kind:     protocol.RequestKindClarify,
					Status:   protocol.RequestStatusPending,
					Title:    "Pick option",
				},
			},
		},
	})
	if _, exists := st.PromptSuggestions[th.ID]; exists {
		t.Fatalf("expected pending DeltaRuntimeRequest to clear PromptSuggestions[%s]", th.ID)
	}
	// Even if re-inserted while request is still pending, ActivePromptSuggestion returns false.
	st.SetPromptSuggestion(th.ID, &protocol.PromptSuggestionDelta{ThreadID: th.ID, RunID: "run_3", Text: "Blocked"})
	if _, _, ok := st.ActivePromptSuggestion(th.ID); ok {
		t.Fatalf("expected ActivePromptSuggestion == false while pending runtime request exists")
	}
	st.ActiveRequests[th.ID] = nil

	// 7. DeltaRunStart clears suggestion.
	st.SetPromptSuggestion(th.ID, &protocol.PromptSuggestionDelta{ThreadID: th.ID, RunID: "run_3", Text: "Should clear"})
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:     protocol.DeltaRunStart,
			ThreadID: th.ID,
			RunStart: &protocol.RunStartDelta{RunID: "run_4"},
		},
	})
	if _, exists := st.PromptSuggestions[th.ID]; exists {
		t.Fatalf("expected DeltaRunStart to clear PromptSuggestions[%s]", th.ID)
	}

	// 8. Empty DeltaPromptSuggestion clears Captain suggestion; ResetForHubSwitch resets maps.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:     protocol.DeltaPromptSuggestion,
			ThreadID: capTh.ID,
			PromptSuggestion: &protocol.PromptSuggestionDelta{
				ThreadID: capTh.ID,
				Text:     "",
			},
		},
	})
	if _, exists := st.PromptSuggestions[capTh.ID]; exists {
		t.Fatalf("expected empty DeltaPromptSuggestion to clear PromptSuggestions[%s]", capTh.ID)
	}

	st.SetPromptSuggestion(capTh.ID, &protocol.PromptSuggestionDelta{ThreadID: capTh.ID, RunID: "cap_run_2", Text: "Check CI"})
	st.DismissPromptSuggestion(capTh.ID)
	st.ResetForHubSwitch()
	if len(st.PromptSuggestions) != 0 || len(st.DismissedPromptSuggestions) != 0 {
		t.Fatalf("expected ResetForHubSwitch to clear prompt suggestion maps")
	}
}

func TestDockerLocalSandboxHelpersAndCaptainBootstrapDetection(t *testing.T) {
	if !state.SandboxProviderIsLocal(protocol.SandboxProviderDocker) {
		t.Fatal("expected SandboxProviderIsLocal(docker) == true")
	}
	if state.SandboxProviderIsLocal(protocol.SandboxProviderBoat) {
		t.Fatal("expected SandboxProviderIsLocal(boat) == false")
	}
	if got := state.SandboxProviderSubtitle(protocol.SandboxProviderDocker); got != "New local Docker sandbox" {
		t.Fatalf("SandboxProviderSubtitle(docker) = %q, want New local Docker sandbox", got)
	}
	if got := state.SandboxProviderSubtitle(protocol.SandboxProviderBoat); got != "New cloud sandbox" {
		t.Fatalf("SandboxProviderSubtitle(boat) = %q, want New cloud sandbox", got)
	}
	if got := state.SandboxProviderIcon(protocol.SandboxProviderDocker); got != "shippingbox" {
		t.Fatalf("SandboxProviderIcon(docker) = %q, want shippingbox", got)
	}
	if got := state.SandboxProviderIcon(protocol.SandboxProviderBoat); got != "cloud" {
		t.Fatalf("SandboxProviderIcon(boat) = %q, want cloud", got)
	}

	st := state.NewAppState(nil)
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	dockerID := state.CloudProviderHostID(protocol.SandboxProviderDocker)
	if got := st.HostDisplayName(dockerID); got != "Docker" {
		t.Fatalf("HostDisplayName(cloud:docker) alone = %q, want Docker", got)
	}

	// Adding 1 remote cloud provider alongside Docker keeps remote labeled "Cloud" and Docker labeled "Docker".
	st.SandboxProviders = append(st.SandboxProviders, protocol.SandboxProviderInfo{
		ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true},
	})
	boatID := state.CloudProviderHostID(protocol.SandboxProviderBoat)
	if got := st.HostDisplayName(dockerID); got != "Docker" {
		t.Fatalf("HostDisplayName(cloud:docker) with boat = %q, want Docker", got)
	}
	if got := st.HostDisplayName(boatID); got != "Cloud" {
		t.Fatalf("HostDisplayName(cloud:boat) with only 1 remote provider = %q, want Cloud", got)
	}

	// Adding a 2nd remote cloud provider qualifies remote cloud names while Docker stays "Docker".
	st.SandboxProviders = append(st.SandboxProviders, protocol.SandboxProviderInfo{
		ID: protocol.SandboxProviderDaytona, Name: "Daytona", Credentials: protocol.SandboxCredentialStatus{Configured: true},
	})
	if got := st.HostDisplayName(dockerID); got != "Docker" {
		t.Fatalf("HostDisplayName(cloud:docker) with 2 remote providers = %q, want Docker", got)
	}
	if got := st.HostDisplayName(boatID); got != "Cloud · boat.dev" {
		t.Fatalf("HostDisplayName(cloud:boat) with 2 remote providers = %q, want Cloud · boat.dev", got)
	}

	// IsSandboxHost recognizes both virtual cloud:* hosts and running sandbox hosts.
	st.Hosts = append(st.Hosts, protocol.Host{
		ID:      "host-docker-1",
		Name:    "nova-docker",
		Kind:    protocol.HostKindSandbox,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "sb-d1"},
	})
	if !st.IsSandboxHost(dockerID) || !st.IsSandboxHost("host-docker-1") || st.IsSandboxHost("") {
		t.Fatalf("unexpected IsSandboxHost results: docker=%v host=%v local=%v",
			st.IsSandboxHost(dockerID), st.IsSandboxHost("host-docker-1"), st.IsSandboxHost(""))
	}

	// IsCaptainBootstrapMessage detects auto-sent Captain instructions without false positives.
	if !state.IsCaptainBootstrapMessage(protocol.Message{
		Role: protocol.RoleUser,
		Text: "  You have been launched as a Nova Captain to orchestrate work.",
	}) {
		t.Fatal("expected IsCaptainBootstrapMessage == true for Captain bootstrap user message")
	}
	if state.IsCaptainBootstrapMessage(protocol.Message{
		Role: protocol.RoleAssistant,
		Text: "You have been launched as a Nova Captain",
	}) {
		t.Fatal("expected IsCaptainBootstrapMessage == false for assistant message")
	}
	if state.IsCaptainBootstrapMessage(protocol.Message{
		Role: protocol.RoleUser,
		Text: "Please fix the Docker tests",
	}) {
		t.Fatal("expected IsCaptainBootstrapMessage == false for regular user message")
	}
}

func TestDefaultNavPagesAndDriveSectionRoutes(t *testing.T) {
	pages := state.DefaultNavPages()
	if len(pages) != 6 {
		t.Fatalf("expected 6 DefaultNavPages, got %d (%+v)", len(pages), pages)
	}
	foundDrive := false
	for _, pg := range pages {
		if pg.ID == "explore" || pg.Route == state.RouteExplore {
			t.Fatalf("DefaultNavPages must exclude explore, got %+v", pages)
		}
		if pg.ID == "memory" || pg.Route == state.RouteMemory {
			t.Fatalf("DefaultNavPages must exclude memory, got %+v", pages)
		}
		if pg.ID == "drive" && pg.Route == state.RouteDrive {
			foundDrive = true
		}
	}
	if !foundDrive {
		t.Fatalf("expected drive in DefaultNavPages, got %+v", pages)
	}

	titleCases := []struct {
		section string
		want    string
	}{
		{"", "Drive"},
		{"files", "Drive"},
		{"memory", "Drive · Memory"},
		{"skills", "Drive · Skills"},
		{"mcp", "Drive · MCP Servers"},
	}
	for _, tc := range titleCases {
		r := state.Route{Kind: state.RouteDrive, Section: tc.section}
		if got := r.DefaultTitle(); got != tc.want {
			t.Fatalf("RouteDrive{Section:%q}.DefaultTitle() = %q, want %q", tc.section, got, tc.want)
		}
	}

	st := state.NewAppState(nil)
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "files"})
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "memory"})
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "skills"})
	if got := st.ActiveTab().Title; got != "Drive · Skills" {
		t.Fatalf("expected active tab title 'Drive · Skills', got %q", got)
	}
	if !st.Back() || st.ActiveRoute().Section != "memory" {
		t.Fatalf("expected Back() to restore Drive/memory, got %+v", st.ActiveRoute())
	}
	if !st.Back() || st.ActiveRoute().Section != "files" {
		t.Fatalf("expected Back() to restore Drive/files, got %+v", st.ActiveRoute())
	}
}

// Regression for #19: a message steered into a running turn arrives through a
// message.list refresh before the daemon has flushed the turn's streaming
// assistant message. The live slice must stay in created_at order (as after a
// restart) so the user message renders below the turn, not above it.
func TestApplyMessageListKeepsSteeredMessageAfterStreamingTurn(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "th-1", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1"}}
	start := time.Now().Add(-time.Minute)
	user1 := protocol.Message{ID: "u1", ThreadID: "th-1", RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "go", CreatedAt: start, UpdatedAt: start}
	st.ApplyMessageList("th-1", protocol.MessageListResult{Messages: []protocol.Message{user1}})

	delta := func(seq int64, d protocol.DeltaEvent) {
		d.Seq, d.ThreadID, d.RunID = seq, "th-1", "run-1"
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	}
	delta(1, protocol.DeltaEvent{Kind: protocol.DeltaTurnStart, TurnStart: &protocol.TurnStartDelta{TurnID: "t1", MessageID: "a1"}})
	delta(2, protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "a1", Delta: "working"}})

	// Steered user message saved by the daemon at steer time; a1 not flushed yet.
	steerAt := time.Now()
	steered := protocol.Message{ID: "u2", ThreadID: "th-1", RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "also this", CreatedAt: steerAt, UpdatedAt: steerAt}
	st.ApplyMessageList("th-1", protocol.MessageListResult{Messages: []protocol.Message{user1, steered}})

	delta(3, protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "a1", Delta: " still"}})

	assertOrder := func(stage string, want ...string) {
		t.Helper()
		var got []string
		for _, m := range st.ActiveMessages["th-1"] {
			got = append(got, m.ID)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s: message order = %v, want %v", stage, got, want)
		}
	}
	assertOrder("after steer refresh", "u1", "a1", "u2")
	if a1 := st.ActiveMessages["th-1"][1]; a1.Text != "working still" || a1.Status != "streaming" {
		t.Fatalf("streaming text lost across refresh: %+v", a1)
	}

	// The turn's reply to the steer starts a new assistant message after u2.
	delta(4, protocol.DeltaEvent{Kind: protocol.DeltaTurnStart, TurnStart: &protocol.TurnStartDelta{TurnID: "t2", MessageID: "a2"}})
	delta(5, protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "a2", Delta: "ok"}})
	st.ApplyMessageList("th-1", protocol.MessageListResult{Messages: []protocol.Message{user1, steered}})
	assertOrder("after second turn", "u1", "a1", "u2", "a2")
}

// Regression for #54: text deltas without a message ID belong to the
// streaming reply. Minting a message per chunk broke the reply into
// fragments. The daemon sends such deltas with no run ID either, so the reply
// is completed when the next run or turn starts.
func TestTextDeltasWithoutMessageIDJoinStreamingReply(t *testing.T) {
	st := state.NewAppState(nil)
	start := time.Now()
	user := protocol.Message{ID: "u1", ThreadID: "th-1", RunID: "run-1", Role: protocol.RoleUser, Status: "complete", Text: "go", CreatedAt: start, UpdatedAt: start}
	st.ApplyMessageList("th-1", protocol.MessageListResult{Messages: []protocol.Message{user}})

	seq := int64(0)
	apply := func(d protocol.DeltaEvent) {
		seq++
		d.Seq, d.ThreadID = seq, "th-1"
		d.Timestamp = start.Add(time.Duration(seq) * time.Second)
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	}
	for _, chunk := range []string{"never", " confirms steers", ", so the", " hub could"} {
		apply(protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{Delta: chunk}})
	}
	msgs := st.ActiveMessages["th-1"]
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want the prompt and one reply: %+v", len(msgs), msgs)
	}
	if msgs[1].Role != protocol.RoleAssistant || msgs[1].Text != "never confirms steers, so the hub could" || msgs[1].Status != "streaming" {
		t.Fatalf("reply = %+v", msgs[1])
	}

	apply(protocol.DeltaEvent{Kind: protocol.DeltaRunStart, RunID: "run-2", RunStart: &protocol.RunStartDelta{RunID: "run-2"}})
	apply(protocol.DeltaEvent{Kind: protocol.DeltaTurnStart, RunID: "run-2", TurnStart: &protocol.TurnStartDelta{TurnID: "t2", MessageID: "a2"}})
	msgs = st.ActiveMessages["th-1"]
	if len(msgs) != 3 || msgs[1].Status != "complete" || msgs[2].ID != "a2" || msgs[2].Status != "streaming" {
		t.Fatalf("after next run start: %+v", msgs)
	}
}

// A late RunEnd for an earlier run must not end the run now active: no idle
// status, no completion sound.
func TestLateRunEndForEarlierRunIsIgnored(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "th-1", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-2"}}
	d := protocol.DeltaEvent{Seq: 1, Kind: protocol.DeltaRunEnd, ThreadID: "th-1", RunID: "run-1", RunEnd: &protocol.RunEndDelta{RunID: "run-1", Status: protocol.RunStatusCompleted}}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	if th := st.Threads[0]; th.Status != protocol.ThreadStatusWorking || th.ActiveRunID != "run-2" {
		t.Fatalf("late RunEnd ended the active run: %+v", th)
	}

	d = protocol.DeltaEvent{Seq: 2, Kind: protocol.DeltaRunEnd, ThreadID: "th-1", RunID: "run-2", RunEnd: &protocol.RunEndDelta{RunID: "run-2", Status: protocol.RunStatusCompleted}}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	if th := st.Threads[0]; th.Status != protocol.ThreadStatusIdle || th.ActiveRunID != "" {
		t.Fatalf("RunEnd for the active run did not end it: %+v", th)
	}
}

// Live assistant messages take the daemon's event timestamp, so a desktop clock
// behind a remote daemon can't sort the reply above the prompt that started it.
// Messages with equal timestamps keep their incoming (server) order.
func TestLiveMessagesUseDaemonClockAndKeepOrderOnTies(t *testing.T) {
	st := state.NewAppState(nil)
	daemonNow := time.Now().Add(10 * time.Minute) // remote daemon clock ahead of the desktop
	prompt := protocol.Message{ID: "z-user", ThreadID: "th-1", RunID: "run-1", Role: protocol.RoleUser, Status: "complete", CreatedAt: daemonNow, UpdatedAt: daemonNow}
	st.ApplyMessageList("th-1", protocol.MessageListResult{Messages: []protocol.Message{prompt}})

	d := protocol.DeltaEvent{Seq: 1, Kind: protocol.DeltaTextDelta, ThreadID: "th-1", RunID: "run-1", Timestamp: daemonNow.Add(time.Second), Text: &protocol.TextDelta{MessageID: "a-reply", Delta: "hi"}}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	if got := st.ActiveMessages["th-1"]; len(got) != 2 || got[0].ID != "z-user" || got[1].ID != "a-reply" {
		t.Fatalf("reply must sort after its prompt on the daemon clock, got %+v", got)
	}

	same := time.Now()
	tied := []protocol.Message{
		{ID: "b", ThreadID: "th-2", Role: protocol.RoleUser, CreatedAt: same},
		{ID: "a", ThreadID: "th-2", Role: protocol.RoleAssistant, CreatedAt: same},
	}
	st.ApplyMessageList("th-2", protocol.MessageListResult{Messages: tied})
	if got := st.ActiveMessages["th-2"]; got[0].ID != "b" || got[1].ID != "a" {
		t.Fatalf("equal timestamps must keep incoming order, got %s,%s", got[0].ID, got[1].ID)
	}
}

func TestApplyMessageListPreservesLoadedOlderMessagesWhenHasMore(t *testing.T) {
	st := state.NewAppState(nil)
	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	older1 := protocol.Message{ID: "m-1", ThreadID: "th-1", Role: protocol.RoleUser, Status: "complete", CreatedAt: base}
	older2 := protocol.Message{ID: "m-2", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", CreatedAt: base.Add(time.Minute)}
	newer1 := protocol.Message{ID: "m-3", ThreadID: "th-1", Role: protocol.RoleUser, Status: "complete", CreatedAt: base.Add(2 * time.Minute)}
	newer2 := protocol.Message{ID: "m-4", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", CreatedAt: base.Add(3 * time.Minute)}

	st.ApplyMessageList("th-1", protocol.MessageListResult{Messages: []protocol.Message{newer1, newer2}, HasMore: true})
	st.MergeOlderMessages("th-1", []protocol.Message{older1, older2})

	// A follow-up refresh with only the newest page must keep older1 and older2.
	newer2Updated := newer2
	newer2Updated.Text = "updated"
	st.ApplyMessageList("th-1", protocol.MessageListResult{
		Messages: []protocol.Message{newer1, newer2Updated},
		HasMore:  true,
	})
	got := st.ActiveMessages["th-1"]
	if len(got) != 4 || got[0].ID != "m-1" || got[1].ID != "m-2" || got[2].ID != "m-3" || got[3].ID != "m-4" || got[3].Text != "updated" {
		t.Fatalf("ApplyMessageList(HasMore=true) clobbered older messages: %+v", got)
	}

	// Once HasMore=false, incoming is authoritative.
	st.ApplyMessageList("th-1", protocol.MessageListResult{
		Messages: []protocol.Message{newer1, newer2Updated},
		HasMore:  false,
	})
	if got := st.ActiveMessages["th-1"]; len(got) != 2 {
		t.Fatalf("ApplyMessageList(HasMore=false) should replace list, got %+v", got)
	}
}

func TestRemoveAndRestoreProject(t *testing.T) {
	st := &state.AppState{Projects: []protocol.Project{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}, {ID: "c", Name: "C"}}}

	removed, idx, ok := st.RemoveProject("b")
	if !ok || removed.Name != "B" || idx != 1 || len(st.Projects) != 2 {
		t.Fatalf("RemoveProject: got %+v idx=%d ok=%v projects=%v", removed, idx, ok, st.Projects)
	}
	if _, _, ok := st.RemoveProject("missing"); ok {
		t.Fatal("RemoveProject on missing id should report !ok")
	}

	st.RestoreProjectAt(removed, idx)
	if len(st.Projects) != 3 || st.Projects[1].ID != "b" {
		t.Fatalf("RestoreProjectAt: projects=%v", st.Projects)
	}
	// Restoring again must not duplicate, and out-of-range idx is clamped.
	st.RestoreProjectAt(removed, 99)
	if len(st.Projects) != 3 || st.Projects[2].ID != "b" {
		t.Fatalf("RestoreProjectAt clamp/dedupe: projects=%v", st.Projects)
	}

	st.ApplyHint(protocol.HintEvent{Table: protocol.TableProjects, Op: protocol.HintDelete, EntityID: "a"})
	if slices.ContainsFunc(st.Projects, func(p protocol.Project) bool { return p.ID == "a" }) {
		t.Fatalf("project delete hint should prune project, got %v", st.Projects)
	}
}

func TestStickyToastSurvivesStackCapAndExpiry(t *testing.T) {
	st := state.NewAppState(nil)
	sticky := st.PushStickyToastAction(state.ToastError, "Failed to restore project", "offline", "Retry", func() {})
	for i := range 7 {
		st.PushToast(state.ToastInfo, fmt.Sprintf("toast %d", i), "")
	}
	if len(st.Toasts) != 5 {
		t.Fatalf("expected stack capped at 5, got %d", len(st.Toasts))
	}
	if !slices.ContainsFunc(st.Toasts, func(t state.Toast) bool { return t.ID == sticky }) {
		t.Fatalf("sticky toast was evicted by the stack cap: %+v", st.Toasts)
	}
	if last := st.Toasts[len(st.Toasts)-1]; last.Title != "toast 6" {
		t.Fatalf("expected newest toast kept last, got %q", last.Title)
	}
	st.PruneExpiredToasts(time.Now().Add(time.Hour))
	if len(st.Toasts) != 1 || st.Toasts[0].ID != sticky {
		t.Fatalf("expected only the sticky toast after expiry, got %+v", st.Toasts)
	}
}

// A message.list snapshot fetched mid-stream but applied after TurnEnd must not
// send the settled message back to "streaming" (#85).
func TestApplyMessageListKeepsSettledStatusOverStaleSnapshot(t *testing.T) {
	s := state.NewAppState(nil)
	tid := "th-stale"
	s.ActiveMessages[tid] = []protocol.Message{
		{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "complete", Text: "Hello world, done."},
	}
	s.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "streaming", Text: "Hello wor"},
	}})
	got := s.ActiveMessages[tid][0]
	if got.Status != "complete" || got.Text != "Hello world, done." {
		t.Fatalf("stale snapshot regressed message: status=%q text=%q", got.Status, got.Text)
	}

	// A newer snapshot with more text is the daemon's newer truth.
	s.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "streaming", Text: "Hello world, done. And more"},
	}})
	if got := s.ActiveMessages[tid][0]; got.Status != "streaming" {
		t.Fatalf("newer snapshot should apply; status=%q", got.Status)
	}
}

// Mid-turn, a text block the provider marked done locally is still flushed as
// "streaming" by the daemon while tools run: equal text defers to the daemon,
// while a shorter stale snapshot still keeps the settled status.
func TestApplyMessageListMidTurnEqualTextDefersToDaemon(t *testing.T) {
	s := state.NewAppState(nil)
	tid := "th-midturn"
	s.UpsertThread(protocol.Thread{ID: tid, Status: protocol.ThreadStatusWorking})
	const text = "Running the tests now."
	s.ActiveMessages[tid] = []protocol.Message{
		{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "complete", Text: text},
	}

	s.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "streaming", Text: "Running"},
	}})
	if got := s.ActiveMessages[tid][0]; got.Status != "complete" || got.Text != text {
		t.Fatalf("shorter stale snapshot mid-turn regressed message: status=%q text=%q", got.Status, got.Text)
	}

	s.ApplyMessageList(tid, protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "streaming", Text: text},
	}})
	if got := s.ActiveMessages[tid][0]; got.Status != "streaming" {
		t.Fatalf("equal text mid-turn should take the daemon's streaming status; status=%q", got.Status)
	}
}

// A turn's last message settled by TurnEnd must not go back to streaming when
// a message.list snapshot taken before the final flush lands after a stale
// thread.list put the thread back to working (#99).
func TestApplyMessageListKeepsTurnEndStatusDespiteStaleThreadStatus(t *testing.T) {
	for _, tc := range []struct{ outcome, status string }{
		{"settled", "complete"},
		{"aborted", "aborted"},
		{"error", "error"},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			s := state.NewAppState(nil)
			tid := "th-99"
			const text = "All done."
			working := protocol.Thread{ID: tid, Status: protocol.ThreadStatusWorking, ActiveRunID: "r1"}
			s.UpsertThread(working)
			apply := func(d protocol.DeltaEvent) {
				d.ThreadID, d.RunID = tid, "r1"
				s.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
			}
			apply(protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "a1", Delta: text, Done: true}})
			usage := &protocol.TokenUsage{InputTokens: 10, OutputTokens: 5}
			apply(protocol.DeltaEvent{Kind: protocol.DeltaTurnEnd, TurnEnd: &protocol.TurnEndDelta{MessageID: "a1", Outcome: tc.outcome, Usage: usage}})

			stale := protocol.MessageListResult{Messages: []protocol.Message{
				{ID: "a1", ThreadID: tid, RunID: "r1", Role: protocol.RoleAssistant, Status: "streaming", Text: text, ModelID: "m1"},
			}}
			s.Threads = []protocol.Thread{working}
			s.ApplyMessageList(tid, stale)
			got := s.ActiveMessages[tid][0]
			if got.Status != tc.status || got.Usage == nil {
				t.Fatalf("stale snapshot changed a turn-ended message: status=%q (want %q) usage=%v", got.Status, tc.status, got.Usage)
			}
			if got.ModelID != "m1" {
				t.Fatalf("kept settled copy should take the hub's model; got %q", got.ModelID)
			}

			// Removing the thread forgets which of its messages TurnEnd settled.
			s.RemoveThread(tid)
			s.UpsertThread(working)
			s.ActiveMessages[tid] = []protocol.Message{
				{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "complete", Text: text},
			}
			s.ApplyMessageList(tid, stale)
			if got := s.ActiveMessages[tid][0]; got.Status != "streaming" {
				t.Fatalf("RemoveThread should clear turn-ended messages; status=%q", got.Status)
			}
		})
	}
}

type cloudCloneFallbackBackend struct {
	state.BaseBackend
	cloneCalls   []protocol.ProjectCloneParams
	cloneErr     error
	failBranches map[string]bool
	defaultHead  string
	createdProj  protocol.ProjectCreateParams
}

func (b *cloudCloneFallbackBackend) Call(_ context.Context, method string, params any, result any) error {
	if method != protocol.MethodProjectClone {
		return nil
	}
	p, _ := params.(protocol.ProjectCloneParams)
	b.cloneCalls = append(b.cloneCalls, p)
	if b.cloneErr != nil {
		return b.cloneErr
	}
	if p.Branch != "" && b.failBranches[p.Branch] {
		return errors.New("remote branch not found: " + p.Branch)
	}
	br := p.Branch
	if br == "" {
		br = b.defaultHead
	}
	if out, ok := result.(*protocol.ProjectCloneResult); ok {
		*out = protocol.ProjectCloneResult{
			Path: "/workspace/repo",
			Checkout: protocol.CheckoutInfo{
				Path:   "/workspace/repo",
				Branch: br,
			},
		}
	}
	return nil
}

func (b *cloudCloneFallbackBackend) CreateProject(_ context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	b.createdProj = p
	return protocol.Project{
		ID:            "proj-sb-1",
		HostID:        p.HostID,
		Name:          p.Name,
		RootPath:      p.RootPath,
		DefaultBranch: p.DefaultBranch,
	}, nil
}

func TestPrepareCloudSandboxProjectCloneBranchAndFallback(t *testing.T) {
	// 1. Existing remote branch clones directly with --branch.
	bk1 := &cloudCloneFallbackBackend{defaultHead: "main"}
	proj1, err := state.PrepareCloudSandboxProject(context.Background(), bk1, "host-sb-1", protocol.Project{Name: "repo"}, "https://github.com/org/repo.git", "release")
	if err != nil || len(bk1.cloneCalls) != 1 || bk1.cloneCalls[0].Branch != "release" || proj1.DefaultBranch != "release" {
		t.Fatalf("direct branch clone failed: err=%v calls=%+v proj=%+v", err, bk1.cloneCalls, proj1)
	}

	// 2. Missing/unpushed branch falls back to remote default branch instead of dropping to scratch.
	bk2 := &cloudCloneFallbackBackend{
		failBranches: map[string]bool{"main": true},
		defaultHead:  "master",
	}
	proj2, err := state.PrepareCloudSandboxProject(context.Background(), bk2, "host-sb-1", protocol.Project{Name: "repo"}, "https://github.com/org/repo.git", "main")
	if err != nil {
		t.Fatalf("expected fallback clone to succeed, err=%v calls=%+v", err, bk2.cloneCalls)
	}
	if len(bk2.cloneCalls) != 2 || bk2.cloneCalls[0].Branch != "main" || bk2.cloneCalls[1].Branch != "" {
		t.Fatalf("expected [main, \"\"] clone attempts, got %+v", bk2.cloneCalls)
	}
	if proj2.DefaultBranch != "master" || bk2.createdProj.DefaultBranch != "master" {
		t.Fatalf("expected cloned default branch master, got proj=%+v created=%+v", proj2, bk2.createdProj)
	}
}

func TestPrepareCloudSandboxProjectReturnsCloneErrorWithoutRetry(t *testing.T) {
	const gitErr = "git_error: git clone --branch master https://github.com/org/repo.git /tmp/clones/repo (exit 128): fatal: could not read Username for 'https://github.com': terminal prompts disabled"
	bk := &cloudCloneFallbackBackend{cloneErr: errors.New(gitErr)}
	_, err := state.PrepareCloudSandboxProject(context.Background(), bk, "host-sb-1", protocol.Project{Name: "repo"}, "https://github.com/org/repo.git", "master")
	if err == nil || !containsSubstring(err.Error(), "could not read Username") {
		t.Fatalf("expected the git error back, got %v", err)
	}
	if len(bk.cloneCalls) != 1 {
		t.Fatalf("auth failure must not retry without --branch, got calls %+v", bk.cloneCalls)
	}
}

func TestThreadGoneHook(t *testing.T) {
	st := state.NewAppState(nil)
	var gone []string
	st.OnThreadGone = func(id string) { gone = append(gone, id) }
	st.Threads = []protocol.Thread{{ID: "t1"}, {ID: "t2"}}
	st.RemoveThread("t1")
	st.ResetForHubSwitch()
	if len(gone) != 2 || gone[0] != "t1" || gone[1] != "" {
		t.Fatalf("OnThreadGone heard %q, want [t1 \"\"]", gone)
	}
	if st.OnThreadGone == nil {
		t.Fatal("a hub switch dropped the OnThreadGone wiring")
	}
}

func TestGlitchedPresetsApplyAsCleanDefaults(t *testing.T) {
	for _, id := range []string{"glitched-dark", "glitched-light"} {
		preset, ok := theme.FindBuiltInPreset(id)
		if !ok {
			t.Fatalf("missing built-in preset %q", id)
		}

		st := state.NewAppState(nil)
		st.ApplyThemePreset(preset)
		if st.HasCustomThemeColors() {
			t.Fatalf("ApplyThemePreset(%q) set custom colors bg=%v surf=%v", id, st.BackgroundColor, st.SurfaceColor)
		}
		if got := st.ActiveThemePresetID(); got != id {
			t.Fatalf("ApplyThemePreset(%q): ActiveThemePresetID() = %q", id, got)
		}

		st = state.NewAppState(nil)
		if !st.ApplyThemePresetByID(id) {
			t.Fatalf("ApplyThemePresetByID(%q) = false", id)
		}
		if st.HasCustomThemeColors() {
			t.Fatalf("ApplyThemePresetByID(%q) set custom colors bg=%v surf=%v", id, st.BackgroundColor, st.SurfaceColor)
		}
	}
}

func TestLegacyGlitchedPreferenceResolvesToGlitchedDark(t *testing.T) {
	st := state.NewAppState(nil)
	st.ApplyPreferences(protocol.AppPreferences{ThemeMode: "dark", ActiveThemeID: "glitched"})
	if got := st.ActiveThemePresetID(); got != "glitched-dark" {
		t.Fatalf("ActiveThemePresetID() = %q, want glitched-dark", got)
	}
	if st.HasCustomThemeColors() {
		t.Fatalf("expected legacy glitched preference to stay a clean default, bg=%v surf=%v", st.BackgroundColor, st.SurfaceColor)
	}
}

func TestSetThemeModeSwapsGlitchedPresetCard(t *testing.T) {
	st := state.NewAppState(nil)
	if !st.ApplyThemePresetByID("glitched-dark") {
		t.Fatal("ApplyThemePresetByID(glitched-dark) = false")
	}
	st.Preferences.ActiveThemeID = "glitched-dark"

	st.SetThemeMode("light")
	if got := st.ActiveThemePresetID(); got != "glitched-light" {
		t.Fatalf("after SetThemeMode(light): ActiveThemePresetID() = %q, want glitched-light", got)
	}

	st.SetThemeMode("dark")
	if got := st.ActiveThemePresetID(); got != "glitched-dark" {
		t.Fatalf("after SetThemeMode(dark): ActiveThemePresetID() = %q, want glitched-dark", got)
	}
}

func TestUnifiedMachines(t *testing.T) {
	localHub := state.HubProfileView{ID: "local", Name: "Local machine", Kind: "local", HostID: "mac-host-id"}
	vpsHub := state.HubProfileView{ID: "hub-vps", Name: "prod-vps", Kind: "remote", Address: "https://vps.tail.ts.net:28480", HostID: "vps-host-id"}
	boxHub := state.HubProfileView{ID: "hub-box", Name: "box", Kind: "remote", Address: "http://box.lan:28480"}
	activeLocalHost := protocol.Host{ID: "local", Name: "mac", Kind: protocol.HostKindLocal, IsLocal: true, Platform: "darwin", Arch: "arm64", Version: "1.2.3"}
	sandbox := protocol.Host{ID: "sb-1", Name: "sandbox", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{}}

	byKey := func(entries []state.MachineEntry) map[string]state.MachineEntry {
		out := make(map[string]state.MachineEntry, len(entries))
		for _, e := range entries {
			if _, dup := out[e.Key]; dup {
				t.Fatalf("duplicate machine key %q in %+v", e.Key, entries)
			}
			out[e.Key] = e
		}
		return out
	}

	t.Run("local only", func(t *testing.T) {
		st := state.NewAppState(nil)
		st.ApplyHubProfiles([]state.HubProfileView{localHub}, "local")
		st.Connection = state.ConnConnected
		st.Hosts = []protocol.Host{activeLocalHost, sandbox}
		got := state.UnifiedMachines(st)
		if len(got) != 1 {
			t.Fatalf("want only the local machine, got %+v", got)
		}
		e := got[0]
		if e.Key != "local" || !e.IsLocal || !e.IsActiveHub || e.CanSetHub {
			t.Fatalf("unexpected local entry: %+v", e)
		}
		if e.Platform != "darwin" || e.Arch != "arm64" || e.Version != "1.2.3" || e.Status != protocol.HostStatusOnline {
			t.Fatalf("local entry not enriched from active hub host: %+v", e)
		}
	})

	t.Run("remote hubs merge peers by host id and normalized address", func(t *testing.T) {
		st := state.NewAppState(nil)
		st.ApplyHubProfiles([]state.HubProfileView{localHub, vpsHub, boxHub}, "local")
		st.Hosts = []protocol.Host{
			activeLocalHost,
			{ID: "vps-host-id", Name: "vps", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportTailscale, Status: protocol.HostStatusOnline, HTTPURL: "https://vps.tail.ts.net:28480", LatencyMs: 12},
			{ID: "peer-box", Name: "box peer", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportDirect, Status: protocol.HostStatusError, Address: "HTTP://Box.LAN:28480/", LastError: "boom"},
			{ID: "ssh-1", Name: "ssh box", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportSSH, SSH: &protocol.HostSSHConfig{Target: "me@ssh-box"}},
			sandbox,
		}
		got := byKey(state.UnifiedMachines(st))
		if len(got) != 4 {
			t.Fatalf("want local + 2 hubs + 1 ssh peer, got %+v", got)
		}
		vps := got["hub:hub-vps"]
		if vps.HostID != "vps-host-id" || vps.Host == nil || vps.Transport != protocol.HostTransportTailscale || vps.Status != protocol.HostStatusOnline || vps.LatencyMs != 12 || !vps.CanSetHub {
			t.Fatalf("vps not merged by host id: %+v", vps)
		}
		box := got["hub:hub-box"]
		if box.HostID != "peer-box" || box.LastError != "boom" || !box.CanSetHub {
			t.Fatalf("box not merged by normalized address: %+v", box)
		}
		ssh := got["host:ssh-1"]
		if ssh.HubID != "" || ssh.HostID != "ssh-1" || ssh.CanSetHub || ssh.Address != "me@ssh-box" {
			t.Fatalf("ssh-only peer must not be switchable: %+v", ssh)
		}
		if local := got["local"]; !local.IsActiveHub || local.Host != nil {
			t.Fatalf("active local hub must not merge a peer: %+v", local)
		}
	})

	t.Run("unmatched direct peer is switchable", func(t *testing.T) {
		st := state.NewAppState(nil)
		st.ApplyHubProfiles([]state.HubProfileView{localHub}, "local")
		st.Hosts = []protocol.Host{{ID: "peer-only", Name: "peer", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportDirect, HTTPURL: "http://peer:28480"}}
		e := byKey(state.UnifiedMachines(st))["host:peer-only"]
		if e.HubID != "" || !e.CanSetHub || e.Address != "http://peer:28480" {
			t.Fatalf("unexpected peer-only entry: %+v", e)
		}
	})

	t.Run("remote active hub enriches itself and merges paired local machine", func(t *testing.T) {
		st := state.NewAppState(nil)
		st.ApplyHubProfiles([]state.HubProfileView{localHub, vpsHub}, "hub-vps")
		st.HubSwitching = true
		st.Hosts = []protocol.Host{
			{ID: "local", Kind: protocol.HostKindLocal, IsLocal: true, Platform: "linux", Arch: "amd64", Version: "9.9.9"},
			{ID: "mac-host-id", Name: "MacBook", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportTailscale, Status: protocol.HostStatusOnline, HTTPURL: "http://mac.tail.ts.net:28480", Platform: "darwin", Arch: "arm64"},
		}
		got := byKey(state.UnifiedMachines(st))
		if len(got) != 2 {
			t.Fatalf("want local + vps rows only, got %+v", got)
		}
		vps := got["hub:hub-vps"]
		if !vps.IsActiveHub || vps.CanSetHub || vps.Platform != "linux" || vps.Version != "9.9.9" || vps.Status != protocol.HostStatusConnecting {
			t.Fatalf("active remote hub not enriched from st.Hosts[local]: %+v", vps)
		}
		local := got["local"]
		if local.IsActiveHub || !local.CanSetHub || local.HostID != "mac-host-id" || local.Platform != "darwin" || local.Transport != protocol.HostTransportTailscale || local.Address != "http://mac.tail.ts.net:28480" {
			t.Fatalf("paired MacBook peer not merged onto local row: %+v", local)
		}
	})

	t.Run("mobile remote only has no local row", func(t *testing.T) {
		st := state.NewAppState(nil)
		st.ApplyHubProfiles([]state.HubProfileView{vpsHub, boxHub}, "hub-box")
		st.Connection = state.ConnDisconnected
		got := state.UnifiedMachines(st)
		if len(got) != 2 || got[0].IsLocal || got[1].IsLocal {
			t.Fatalf("mobile must not synthesize a local machine: %+v", got)
		}
		m := byKey(got)
		if !m["hub:hub-box"].IsActiveHub || m["hub:hub-box"].Status != protocol.HostStatusOffline || !m["hub:hub-vps"].CanSetHub {
			t.Fatalf("unexpected mobile machines: %+v", got)
		}
	})
	t.Run("distinct hostIDs and distinct proxy paths never merge", func(t *testing.T) {
		st := state.NewAppState(nil)
		st.ApplyHubProfiles([]state.HubProfileView{
			localHub,
			{ID: "hub-a", Name: "Proxy A", Kind: "remote", Address: "https://proxy.example.com/nova-a", HostID: "daemon-a"},
		}, "local")
		st.Hosts = []protocol.Host{
			{ID: "daemon-b", Name: "Proxy B", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportDirect, HTTPURL: "https://proxy.example.com/nova-b"},
			{ID: "daemon-c", Name: "Different ID Same Addr", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportDirect, HTTPURL: "https://proxy.example.com/nova-a"},
		}
		got := byKey(state.UnifiedMachines(st))
		if len(got) != 4 {
			t.Fatalf("expected 4 distinct rows (local + hub-a + daemon-b + daemon-c), got %+v", got)
		}
		if got["hub:hub-a"].HostID != "" {
			t.Fatalf("hub-a must not merge with daemon-b or daemon-c: %+v", got["hub:hub-a"])
		}
	})
}

func TestNormalizeMachineAddress(t *testing.T) {
	for raw, want := range map[string]string{
		"https://VPS.tail.ts.net:28480/":            "vps.tail.ts.net:28480",
		"vps.tail.ts.net:28480":                     "vps.tail.ts.net:28480",
		"ws://100.64.0.1:28480/ws?x=1":              "100.64.0.1:28480",
		"https://proxy.example.com/nova-a/":         "proxy.example.com/nova-a",
		"wss://proxy.example.com/nova-a/ws?token=x": "proxy.example.com/nova-a",
		"https://PROXY.example.com/Nova":            "proxy.example.com/Nova",
		"https://proxy.example.com/nova":            "proxy.example.com/nova",
		"https://proxy.example.com/nova-b":          "proxy.example.com/nova-b",
		"  ":                                        "",
	} {
		if got := state.NormalizeMachineAddress(raw); got != want {
			t.Errorf("NormalizeMachineAddress(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestErrorRecoveryHintGitCloneFailures(t *testing.T) {
	for _, msg := range []string{
		"failed to clone project repository into sandbox",
		"clone repository: git clone (exit 128): Permission denied (publickey)",
		"Host key verification failed.",
		"git clone (exit 128): fatal: could not read Username for 'https://github.com': terminal prompts disabled",
		"clone repository: git clone https://git.example/r.git (exit 128): fatal: unable to access: Connection refused",
	} {
		hint := state.ErrorRecoveryHint(msg)
		if containsSubstring(hint, "Sandbox or host could not be reached") {
			t.Errorf("ErrorRecoveryHint(%q) = %q, must not blame sandbox reachability", msg, hint)
		}
		if !containsSubstring(hint, "Git access") {
			t.Errorf("ErrorRecoveryHint(%q) = %q, want a Git access hint", msg, hint)
		}
		if state.ErrorNeedsModelsSettings(msg) {
			t.Errorf("ErrorNeedsModelsSettings(%q) = true, want false", msg)
		}
	}
	if hint := state.ErrorRecoveryHint("clone repository: dial tcp 127.0.0.1:28480: connection refused"); !containsSubstring(hint, "Sandbox or host could not be reached") {
		t.Errorf("transport failure wrapped as clone repository got %q, want reachability hint", hint)
	}
	for raw, want := range map[string]string{
		"https://ghp_secret@github.com/o/r.git":               "https://xxxxx@github.com/o/r.git",
		"https://ghp_secret:@github.com/o/r.git":              "https://xxxxx:xxxxx@github.com/o/r.git",
		"https://ghp_secret:x-oauth-basic@github.com/o/r.git": "https://xxxxx:xxxxx@github.com/o/r.git",
		"https://x-access-token:pass@github.com/o/r.git":      "https://x-access-token:xxxxx@github.com/o/r.git",
		"git@github.com:Ayvu-io/ayvu.git":                     "git@github.com:Ayvu-io/ayvu.git",
	} {
		if got := state.RedactCloneURL(raw); got != want {
			t.Errorf("RedactCloneURL(%q) = %q, want %q", raw, got, want)
		}
	}
}
