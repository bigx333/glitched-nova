package shell_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestAttentionThreadsOrderingAndFiltering(t *testing.T) {
	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Captains = []protocol.Thread{
		{
			ID:             "cap-older",
			Kind:           protocol.ThreadKindCaptain,
			Title:          "Release Captain",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			UpdatedAt:      base.Add(1 * time.Minute),
		},
		{
			ID:             "cap-tie-b",
			Kind:           protocol.ThreadKindCaptain,
			Title:          "Ops Captain B",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			UpdatedAt:      base.Add(5 * time.Minute),
		},
		{
			ID:             "cap-tie-a",
			Kind:           protocol.ThreadKindCaptain,
			Title:          "Ops Captain A",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			UpdatedAt:      base.Add(5 * time.Minute),
		},
		{
			ID:             "cap-archived",
			Kind:           protocol.ThreadKindCaptain,
			Title:          "Archived Captain",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			Archived:       true,
			UpdatedAt:      base.Add(20 * time.Minute),
		},
		{
			ID:        "cap-idle",
			Kind:      protocol.ThreadKindCaptain,
			Title:     "Idle Captain",
			Status:    protocol.ThreadStatusIdle,
			UpdatedAt: base.Add(30 * time.Minute),
		},
	}

	st.Threads = []protocol.Thread{
		// Duplicate copy of cap-older in st.Threads must be deduplicated and still ranked as Captain.
		{
			ID:             "cap-older",
			Kind:           protocol.ThreadKindCaptain,
			Title:          "Release Captain",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			UpdatedAt:      base.Add(1 * time.Minute),
		},
		{
			ID:        "th-newest-pending-req",
			Kind:      protocol.ThreadKindThread,
			Title:     "Prod deploy approval",
			Status:    protocol.ThreadStatusIdle,
			UpdatedAt: base.Add(15 * time.Minute), // newer than all captains, still sorted after captains
		},
		{
			ID:             "th-mid-b",
			Kind:           protocol.ThreadKindThread,
			Title:          "Schema migration B",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			UpdatedAt:      base.Add(10 * time.Minute),
		},
		{
			ID:             "th-mid-a",
			Kind:           protocol.ThreadKindThread,
			Title:          "Schema migration A",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			UpdatedAt:      base.Add(10 * time.Minute),
		},
		{
			ID:        "th-working",
			Kind:      protocol.ThreadKindThread,
			Title:     "Active build",
			Status:    protocol.ThreadStatusWorking,
			UpdatedAt: base.Add(25 * time.Minute),
		},
		{
			ID:        "th-idle",
			Kind:      protocol.ThreadKindThread,
			Title:     "Finished refactor",
			Status:    protocol.ThreadStatusIdle,
			UpdatedAt: base.Add(25 * time.Minute),
		},
		{
			ID:             "th-archived",
			Kind:           protocol.ThreadKindThread,
			Title:          "Archived waiting thread",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			Archived:       true,
			UpdatedAt:      base.Add(50 * time.Minute),
		},
	}

	st.ActiveRequests["th-newest-pending-req"] = []protocol.RuntimeRequest{
		{ID: "req-1", ThreadID: "th-newest-pending-req", Title: "Approve prod rollout", Status: protocol.RequestStatusPending},
	}

	got := shell.AttentionThreads(st)
	gotIDs := make([]string, len(got))
	for i, th := range got {
		gotIDs[i] = th.ID
	}

	wantIDs := []string{
		"cap-tie-a",
		"cap-tie-b",
		"cap-older",
		"th-newest-pending-req",
		"th-mid-a",
		"th-mid-b",
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("AttentionThreads() IDs = %v, want %v", gotIDs, wantIDs)
	}
	if shell.AttentionThreadCount(st) != len(wantIDs) {
		t.Fatalf("AttentionThreadCount() = %d, want %d", shell.AttentionThreadCount(st), len(wantIDs))
	}
}

func TestJumpToNextNeedsYouRingAndEmptyState(t *testing.T) {
	base := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)

	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)

	// Empty queue returns false and keeps current route.
	if shell.JumpToNextNeedsYou(st) {
		t.Fatal("expected JumpToNextNeedsYou to return false when 0 threads need attention")
	}
	if st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected route to remain RouteNew on empty queue, got %+v", st.ActiveRoute())
	}

	st.Captains = []protocol.Thread{
		{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusWaiting, NeedsAttention: true, UpdatedAt: base.Add(1 * time.Minute)},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-1", Kind: protocol.ThreadKindThread, Title: "Approve DB migration", Status: protocol.ThreadStatusWaiting, NeedsAttention: true, UpdatedAt: base.Add(3 * time.Minute)},
		{ID: "th-2", Kind: protocol.ThreadKindThread, Title: "Pick deploy region", Status: protocol.ThreadStatusWaiting, NeedsAttention: true, UpdatedAt: base.Add(2 * time.Minute)},
		{ID: "th-idle", Kind: protocol.ThreadKindThread, Title: "Idle thread", Status: protocol.ThreadStatusIdle, UpdatedAt: base.Add(4 * time.Minute)},
	}

	// Expected ring order: cap-1 -> th-1 -> th-2 -> cap-1.
	wantOrder := []string{"cap-1", "th-1", "th-2", "cap-1"}
	for i, wantID := range wantOrder {
		if !shell.JumpToNextNeedsYou(st) {
			t.Fatalf("step %d: JumpToNextNeedsYou returned false, want true", i)
		}
		got := st.ActiveRoute()
		if got.Kind != state.RouteThread || got.ID != wantID {
			t.Fatalf("step %d: active route = %+v, want RouteThread(%q)", i, got, wantID)
		}
	}

	// When viewing an unrelated idle thread, JumpToNextNeedsYou jumps to index 0 (cap-1).
	st.OpenOrFocusThread("th-idle")
	if !shell.JumpToNextNeedsYou(st) {
		t.Fatal("expected JumpToNextNeedsYou to return true from unrelated thread")
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-1" {
		t.Fatalf("from unrelated thread: active route = %+v, want RouteThread(%q)", got, "cap-1")
	}
}

func TestNeedsYouPillVisibilityPopoverAndClickJump(t *testing.T) {
	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Threads = []protocol.Thread{
		{ID: "th-idle", Kind: protocol.ThreadKindThread, Title: "Working thread", Status: protocol.ThreadStatusWorking, UpdatedAt: base},
	}

	view := func() {
		shell.RootView(st, shell.RouteRenderer{})
	}
	tt := ui.NewTester(view, 1440, 900)
	t.Cleanup(tt.Close)

	// 1. Hidden when 0 threads need attention.
	if tt.HasText("Needs you") {
		t.Fatalf("expected NeedsYouPill to be hidden when 0 waiting; texts=%q", tt.Texts())
	}

	// 2. Add 2 waiting items (1 Captain + 1 Thread) with distinct ask titles; navigate to unrelated RouteThread.
	st.Captains = []protocol.Thread{
		{
			ID:              "cap-rel",
			Kind:            protocol.ThreadKindCaptain,
			Title:           "Release Captain",
			Status:          protocol.ThreadStatusWaiting,
			NeedsAttention:  true,
			AttentionReason: "Confirm tag v0.11.0",
			UpdatedAt:       base.Add(2 * time.Minute),
		},
	}
	st.Threads = append(st.Threads, protocol.Thread{
		ID:             "th-mig",
		Kind:           protocol.ThreadKindThread,
		Title:          "Migration Runner",
		Status:         protocol.ThreadStatusWaiting,
		NeedsAttention: true,
		UpdatedAt:      base.Add(5 * time.Minute),
	})
	st.ActiveRequests["th-mig"] = []protocol.RuntimeRequest{
		{ID: "req-mig", ThreadID: "th-mig", Title: "Approve prod schema drop", Status: protocol.RequestStatusPending},
	}
	st.Touch(state.DomainThreads, state.DomainData)
	st.OpenOrFocusThread("th-idle")
	tt.Frame()

	// Pill must be visible on RouteThread with exact count label.
	if !tt.HasText("2 Needs you") {
		t.Fatalf("expected '2 Needs you' pill on RouteThread; texts=%q", tt.Texts())
	}

	// 3. Click the pill to open the popover menu and verify both items + exact ask titles appear.
	if err := tt.Click("2 Needs you"); err != nil {
		t.Fatalf("failed to click NeedsYouPill: %v", err)
	}
	if !tt.HasText("Confirm tag v0.11.0") || !tt.HasText("Approve prod schema drop") {
		t.Fatalf("expected popover to display exact ask titles; texts=%q", tt.Texts())
	}
	if !tt.HasText("Jump to next") {
		t.Fatalf("expected popover to include 'Jump to next' item; texts=%q", tt.Texts())
	}

	// 4. Click "Migration Runner" in the popover and confirm it jumps immediately.
	if err := tt.Click("Migration Runner"); err != nil {
		t.Fatalf("failed to click waiting item in popover: %v", err)
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "th-mig" {
		t.Fatalf("after clicking popover item: active route = %+v, want RouteThread(th-mig)", got)
	}

	// 5. Reopen popover and click "Jump to next" -> wraps to Release Captain.
	if err := tt.Click("2 Needs you"); err != nil {
		t.Fatalf("failed to reopen NeedsYouPill: %v", err)
	}
	if err := tt.Click("Jump to next"); err != nil {
		t.Fatalf("failed to click 'Jump to next': %v", err)
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-rel" {
		t.Fatalf("after clicking 'Jump to next': active route = %+v, want RouteThread(cap-rel)", got)
	}

	// 6. Exercise disappearance & reappearance across frames (2 -> 0 -> 1).
	st.Captains[0].NeedsAttention = false
	st.Captains[0].Status = protocol.ThreadStatusIdle
	st.Threads[1].NeedsAttention = false
	st.Threads[1].Status = protocol.ThreadStatusIdle
	delete(st.ActiveRequests, "th-mig")
	st.Touch(state.DomainThreads, state.DomainData)
	tt.Frame()
	if tt.HasText("Needs you") {
		t.Fatalf("expected NeedsYouPill to disappear when queue empties; texts=%q", tt.Texts())
	}

	st.Captains[0].NeedsAttention = true
	st.Captains[0].Status = protocol.ThreadStatusWaiting
	st.Touch(state.DomainThreads, state.DomainData)
	tt.Frame()
	if !tt.HasText("1 Needs you") {
		t.Fatalf("expected '1 Needs you' pill after queue reappears; texts=%q", tt.Texts())
	}
}

func TestCmdShiftUShortcutCyclingOverlayGuardAndEmptyToast(t *testing.T) {
	base := time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC)

	// Verify default shortcut binding registration & parsing.
	defaults := shell.DefaultShortcutBindings()
	spec, ok := defaults["thread.nextNeedsYou"]
	if !ok {
		t.Fatal("missing default shortcut binding for thread.nextNeedsYou")
	}
	mods, key, parsed := shell.ParseShortcut(spec)
	if !parsed || mods != (ui.Cmd|ui.Shift) || key != ui.KeyU {
		t.Fatalf("ParseShortcut(%q) = (%v, %v, %v), want (%v, %v, true)", spec, mods, key, parsed, ui.Cmd|ui.Shift, ui.KeyU)
	}

	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	view := func() {
		shell.RootView(st, shell.RouteRenderer{})
	}
	tt := ui.NewTester(view, 1440, 900)
	t.Cleanup(tt.Close)

	// 1. With 0 waiting threads, Cmd+Shift+U pushes quiet info toast.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "All caught up — no threads need you" {
		t.Fatalf("expected caught-up info toast on empty Cmd+Shift+U, got toasts=%+v", st.Toasts)
	}

	// 2. Seed 2 waiting threads and cycle via Cmd+Shift+U.
	st.Captains = []protocol.Thread{
		{ID: "cap-a", Kind: protocol.ThreadKindCaptain, Title: "Captain A", Status: protocol.ThreadStatusWaiting, NeedsAttention: true, UpdatedAt: base},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-b", Kind: protocol.ThreadKindThread, Title: "Thread B", Status: protocol.ThreadStatusWaiting, NeedsAttention: true, UpdatedAt: base.Add(time.Minute)},
	}
	tt.Frame()

	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-a" {
		t.Fatalf("first Cmd+Shift+U route = %+v, want cap-a", got)
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "th-b" {
		t.Fatalf("second Cmd+Shift+U route = %+v, want th-b", got)
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-a" {
		t.Fatalf("third Cmd+Shift+U route = %+v, want wrap to cap-a", got)
	}

	// 3. While Command Palette is open, Cmd+Shift+U must be skipped.
	st.ToggleCommandPalette(state.CmdModeSearch)
	tt.Frame()
	tt.Key(ui.Cmd|ui.Shift, ui.KeyU)
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-a" {
		t.Fatalf("Cmd+Shift+U while palette open changed route to %+v, want cap-a", got)
	}
}

func TestCommandPaletteNeedsYouSectionAndJumpAction(t *testing.T) {
	base := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)

	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Captains = []protocol.Thread{
		{
			ID:              "cap-ops",
			Kind:            protocol.ThreadKindCaptain,
			Title:           "Ops Captain",
			Status:          protocol.ThreadStatusWaiting,
			NeedsAttention:  true,
			AttentionReason: "Approve cluster scale-up",
			UpdatedAt:       base.Add(1 * time.Minute),
		},
	}
	st.Threads = []protocol.Thread{
		{
			ID:             "th-sec",
			Kind:           protocol.ThreadKindThread,
			Title:          "Rotate staging token",
			Status:         protocol.ThreadStatusWaiting,
			NeedsAttention: true,
			UpdatedAt:      base.Add(2 * time.Minute),
		},
	}
	st.ActiveRequests["th-sec"] = []protocol.RuntimeRequest{
		{ID: "req-sec", ThreadID: "th-sec", Title: "Confirm key rotation", Status: protocol.RequestStatusPending},
	}

	view := func() {
		shell.RootView(st, shell.RouteRenderer{})
	}
	tt := ui.NewTester(view, 1440, 900)
	t.Cleanup(tt.Close)

	// 1. Open Command Palette with empty query -> dedicated "Needs you" category + ask subtitles + action count subtitle.
	tt.Key(ui.Cmd, ui.KeyK)
	if !st.CommandPalette.Open {
		t.Fatal("expected Cmd+K to open Command Palette")
	}
	if !tt.HasText("Needs you") {
		t.Fatalf("expected 'Needs you' category in Command Palette; texts=%q", tt.Texts())
	}
	if !tt.HasText("Approve cluster scale-up") || !tt.HasText("Confirm key rotation") {
		t.Fatalf("expected attention labels in Command Palette; texts=%q", tt.Texts())
	}
	if !tt.HasText("Jump to Next Needs You") || !tt.HasText("2 threads waiting for input") {
		t.Fatalf("expected 'Jump to Next Needs You' action with count subtitle; texts=%q", tt.Texts())
	}

	// 2. Filter to the action in ">" mode and execute via Enter -> jumps to cap-ops (first in ring).
	st.CommandPalette.Query = ">Jump to Next Needs You"
	st.CommandPalette.SelectedIndex = 0
	st.Touch(state.DomainPalette)
	tt.Frame()
	if err := tt.Click("Jump to Next Needs You"); err != nil {
		t.Fatalf("failed to execute 'Jump to Next Needs You' palette action: %v", err)
	}
	if st.CommandPalette.Open {
		t.Fatal("expected Command Palette to close after executing action")
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-ops" {
		t.Fatalf("after palette action: active route = %+v, want RouteThread(cap-ops)", got)
	}

	// 3. Reopen palette and execute action again -> cycles to th-sec.
	st.ToggleCommandPalette(state.CmdModeActions)
	st.CommandPalette.Query = ">Jump to Next Needs You"
	st.Touch(state.DomainPalette)
	tt.Frame()
	if err := tt.Click("Jump to Next Needs You"); err != nil {
		t.Fatalf("failed to execute second 'Jump to Next Needs You' action: %v", err)
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "th-sec" {
		t.Fatalf("after second palette action: active route = %+v, want RouteThread(th-sec)", got)
	}

	// 4. Open palette in search mode and click waiting Captain directly from "Needs you" category.
	st.ToggleCommandPalette(state.CmdModeSearch)
	st.CommandPalette.Query = "cluster scale-up"
	st.Touch(state.DomainPalette)
	tt.Frame()
	if err := tt.Click("Ops Captain"); err != nil {
		t.Fatalf("failed to click waiting Captain from Needs you palette category: %v", err)
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != "cap-ops" {
		t.Fatalf("after clicking Needs you palette row: active route = %+v, want RouteThread(cap-ops)", got)
	}

	// 5. When 0 pending, action subtitle shows "No pending requests".
	st.Captains[0].NeedsAttention = false
	st.Captains[0].Status = protocol.ThreadStatusIdle
	st.Threads[0].NeedsAttention = false
	st.Threads[0].Status = protocol.ThreadStatusIdle
	delete(st.ActiveRequests, "th-sec")
	st.Touch(state.DomainThreads, state.DomainData)
	st.ToggleCommandPalette(state.CmdModeActions)
	st.CommandPalette.Query = ">Jump to Next Needs You"
	st.Touch(state.DomainPalette)
	tt.Frame()
	if !tt.HasText("No pending requests") {
		t.Fatalf("expected 'No pending requests' subtitle when queue empty; texts=%q", tt.Texts())
	}
}
