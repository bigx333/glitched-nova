package shell_test

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestSidebarNestsSubagentsUnderParentWithLiveStatus(t *testing.T) {
	st, _, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFlat)
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: "sub-1", Kind: protocol.ThreadKindSubagent, ParentThreadID: "a", Title: "Audit sidebar", Subagent: &protocol.SubagentSummary{Path: "1", Status: protocol.SubagentStatusWorking, Placement: protocol.SubagentPlacementFresh}, Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1", CreatedAt: now})
	st.UpsertThread(protocol.Thread{ID: "sub-grand", Kind: protocol.ThreadKindSubagent, ParentThreadID: "sub-1", Title: "Check child tokens", Subagent: &protocol.SubagentSummary{Path: "1.1", Status: protocol.SubagentStatusDone, Placement: protocol.SubagentPlacementShared}, Status: protocol.ThreadStatusIdle, CreatedAt: now.Add(time.Second)})
	st.UpsertThread(protocol.Thread{ID: "sub-gone", Kind: protocol.ThreadKindSubagent, ParentThreadID: "a", Title: "Archived helper", Archived: true, CreatedAt: now})
	tt.Frame()

	assertShown(t, tt, "Alpha task", "Audit sidebar", "Check child tokens", "Bravo task")
	if !tt.HasText("1 · working · fresh") || !tt.HasText("1.1 · done · shared") {
		t.Fatal("missing nested subagent details")
	}
	if tt.HasText("Archived helper") {
		t.Fatalf("archived subagent shows in the sidebar")
	}
	parent, sub, grand := rowBounds(t, tt, "Alpha task"), rowBounds(t, tt, "Audit sidebar"), rowBounds(t, tt, "Check child tokens")
	if sub.X <= parent.X && sub.W >= parent.W {
		t.Fatalf("subagent row %+v is not indented under its parent %+v", sub, parent)
	}
	if grand.X <= sub.X && grand.W >= sub.W {
		t.Fatalf("grandchild subagent row %+v is not indented deeper than %+v", grand, sub)
	}
	if slices.Contains(shell.VisibleSidebarThreadIDs(st, now), "sub-1") {
		t.Fatalf("subagent listed as a top-level sidebar thread")
	}
	if slices.ContainsFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == "sub-1" }) {
		t.Fatalf("subagent copied into the top-level thread list")
	}

	// A live run end updates the nested row in place.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaRunEnd, ThreadID: "sub-1", RunID: "run-1",
		RunEnd: &protocol.RunEndDelta{RunID: "run-1", Status: protocol.RunStatusFailed, Error: "boom"},
	}})
	tt.Frame()
	if !tt.HasText("1 · failed · fresh") {
		t.Fatal("missing updated failure status")
	}
	if th, ok := st.FindThread("sub-1"); !ok || th.Status != protocol.ThreadStatusError {
		t.Fatalf("subagent status not updated by the run end delta")
	}

	if err := tt.Click("Audit sidebar"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if r := st.ActiveRoute(); r.Kind != state.RouteThread || r.ID != "sub-1" {
		t.Fatalf("clicking the subagent row opened %+v", r)
	}
	if info, ok := tt.AccessByRole(ui.RoleButton, "Audit sidebar"); !ok || info.Bounds.W == 0 {
		t.Fatalf("subagent row gone after opening it")
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}
