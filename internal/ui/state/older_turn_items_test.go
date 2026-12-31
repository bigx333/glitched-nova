package state

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestMergeOlderPageAndRefreshPreserveScopedTurnItems(t *testing.T) {
	st := NewAppState(nil)
	const tid = "thr-paged"
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	m1 := protocol.Message{ID: "m1", ThreadID: tid, RunID: "r1", Role: protocol.RoleUser, Text: "u1", CreatedAt: at(1)}
	m2 := protocol.Message{ID: "m2", ThreadID: tid, RunID: "r1", Role: protocol.RoleAssistant, Status: "complete", Text: "a1", CreatedAt: at(2)}
	m3 := protocol.Message{ID: "m3", ThreadID: tid, RunID: "r2", Role: protocol.RoleUser, Text: "u2", CreatedAt: at(10)}
	m4 := protocol.Message{ID: "m4", ThreadID: tid, RunID: "r2", Role: protocol.RoleAssistant, Status: "complete", Text: "a2", CreatedAt: at(11)}

	ti0 := protocol.TurnItem{ID: "ti0", ThreadID: tid, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone, Title: "before first", CreatedAt: at(0)}
	ti1 := protocol.TurnItem{ID: "ti1", ThreadID: tid, RunID: "r1", MessageID: "m2", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "cmd1", CreatedAt: at(1)}
	ti2 := protocol.TurnItem{ID: "ti2", ThreadID: tid, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone, Title: "ntf1", CreatedAt: at(5)}
	ti3 := protocol.TurnItem{ID: "ti3", ThreadID: tid, RunID: "r2", MessageID: "m4", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "cmd2", CreatedAt: at(10)}
	ti4 := protocol.TurnItem{ID: "ti4", ThreadID: tid, RunID: "r2", MessageID: "m4", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "cmd3", CreatedAt: at(12)}

	// Initial latest page carries only the latest page's turn items.
	st.ApplyMessageList(tid, protocol.MessageListResult{
		Messages:  []protocol.Message{m3, m4},
		TurnItems: []protocol.TurnItem{ti3},
		HasMore:   true,
	})

	// Loading an older page merges its page-scoped turn items without duplicates.
	st.MergeOlderPage(tid, protocol.MessageListResult{
		Messages:  []protocol.Message{m1, m2},
		TurnItems: []protocol.TurnItem{ti0, ti1, ti2, ti3},
		HasMore:   false,
	})

	idsOf := func(items []protocol.TurnItem) []string {
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = it.ID
		}
		return out
	}

	if got := idsOf(st.TurnItemsFor(tid)); !slices.Equal(got, []string{"ti0", "ti1", "ti2", "ti3"}) {
		t.Fatalf("after MergeOlderPage TurnItems = %v, want [ti0 ti1 ti2 ti3]", got)
	}

	// A subsequent partial latest-page refresh preserves older paged-in turn items,
	// including unlinked notifications before the very first message.
	st.ApplyMessageList(tid, protocol.MessageListResult{
		Messages:  []protocol.Message{m3, m4},
		TurnItems: []protocol.TurnItem{ti3, ti4},
		HasMore:   true,
	})

	if got := idsOf(st.TurnItemsFor(tid)); !slices.Equal(got, []string{"ti0", "ti1", "ti2", "ti3", "ti4"}) {
		t.Fatalf("after partial refresh TurnItems = %v, want [ti0 ti1 ti2 ti3 ti4]", got)
	}
}

func TestRefreshKeepsOpenedSteps(t *testing.T) {
	st := NewAppState(nil)
	m := protocol.Message{ID: "m", ThreadID: "t", Role: protocol.RoleAssistant, RunID: "r", Text: "Done"}
	call := func(id string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ThreadID: "t", RunID: "r", MessageID: "m", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone}
	}
	first, second, third := call("a"), call("b"), call("c")
	var summary protocol.EarlierItems
	summary.Add(first)
	summary.Add(second)
	summary.BeforeItemID = third.ID
	st.ActiveTurnItems["t"] = []protocol.TurnItem{first, second, third}
	page := protocol.MessageListResult{Messages: []protocol.Message{m}, TurnItems: []protocol.TurnItem{third}, Earlier: []protocol.EarlierItems{summary}}
	st.ApplyMessageList("t", page)
	if items := st.TurnItemsFor("t"); len(items) != 3 || len(st.EarlierSteps["t"]) != 0 || items[1].ID != "b" {
		t.Fatalf("lost loaded steps: %+v", items)
	}
	page.Earlier[0].Failed++
	st.ApplyMessageList("t", page)
	if items := st.TurnItemsFor("t"); len(items) != 1 || len(st.EarlierSteps["t"]) != 1 || st.EarlierSteps["t"][0].Failed != 1 {
		t.Fatalf("lost changed status: %+v", items)
	}
}

type changingRun struct {
	BaseBackend
	page protocol.MessageListResult
}

func (h *changingRun) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	return h.page, nil
}

func TestHiddenStepDelta(t *testing.T) {
	hub := &changingRun{}
	st := NewAppState(hub)
	gap := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{RunID: "r", FirstID: "a", BeforeItemID: "c"}, MessageID: "m", Rows: 2, Calls: 2}
	hub.page = protocol.MessageListResult{Messages: []protocol.Message{{ID: "m", RunID: "r", ThreadID: "t", Role: protocol.RoleAssistant}}, Earlier: []protocol.EarlierItems{gap}, TurnItems: []protocol.TurnItem{{ID: "c", RunID: "r", ThreadID: "t", MessageID: "m", Phase: protocol.TurnPhaseDone}}}
	st.ApplyMessageList("t", hub.page)
	gap.Failed = 1
	hub.page.Earlier = []protocol.EarlierItems{gap}
	d := protocol.DeltaEvent{ThreadID: "t", RunID: "r", Kind: protocol.DeltaToolActivity, ToolActivity: &protocol.ToolActivityDelta{ItemID: "b", MessageID: "m", Phase: protocol.TurnPhaseFailed}}
	st.applyDelta(&d)
	if len(st.ActiveTurnItems["t"]) != 1 || st.EarlierSteps["t"][0].Failed != 1 {
		t.Fatal("hidden failure counted twice or stale")
	}
	hub.page.TurnItems = append([]protocol.TurnItem{{ID: "b", ThreadID: "t", RunID: "r", MessageID: "m", Phase: protocol.TurnPhaseRunning}}, hub.page.TurnItems...)
	gap.Rows, gap.Calls, gap.Failed = 1, 1, 0
	hub.page.Earlier = []protocol.EarlierItems{gap}
	d.ToolActivity.Phase = protocol.TurnPhaseRunning
	st.applyDelta(&d)
	if items := st.ActiveTurnItems["t"]; len(items) != 2 || items[0].ID != "b" || items[0].Phase != protocol.TurnPhaseRunning || st.EarlierSteps["t"][0].Calls != 1 {
		t.Fatalf("running row missing or double counted: %+v", items)
	}
}

func TestEarlierStepDeltaKeepsMessageCursor(t *testing.T) {
	hub := &changingRun{}
	st := NewAppState(hub)
	st.ActiveMessages["t"] = []protocol.Message{{ID: "m0"}, {ID: "m1"}, {ID: "m2"}}
	gap := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{FirstID: "a", BeforeItemID: "b", BeforeID: "m2", RunID: "r"}, MessageID: "m1", Rows: 1, Calls: 1}
	st.EarlierSteps["t"] = []protocol.EarlierItems{gap}
	st.NoteEarlierMessages("t")
	gap.Failed = 1
	hub.page = protocol.MessageListResult{Messages: []protocol.Message{{ID: "m1"}}, Earlier: []protocol.EarlierItems{gap}}
	st.applyDelta(&protocol.DeltaEvent{Kind: protocol.DeltaToolActivity, ThreadID: "t", RunID: "r", ToolActivity: &protocol.ToolActivityDelta{ItemID: "a", Phase: protocol.TurnPhaseFailed}})
	if !st.HasEarlierMessages("t") || st.EarlierSteps["t"][0].Failed != 1 || len(st.ActiveMessages["t"]) != 3 {
		t.Fatal("refresh lost the message cursor or left the prefix stale")
	}
}
