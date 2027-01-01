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
	if items := st.TurnItemsFor("t"); len(items) != 3 || len(st.EarlierSteps["t"]) != 0 {
		t.Fatalf("a changed count evicted real rows: %+v", items)
	}
}

type changingRun struct {
	BaseBackend
	params protocol.MessageListParams
	page   protocol.MessageListResult
}

func (h *changingRun) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	h.params = p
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
	running := protocol.TurnItem{ID: "b", RunID: "r", MessageID: "m1", Phase: protocol.TurnPhaseRunning, UpdatedAt: time.Unix(1, 0)}
	st.ActiveTurnItems["t"] = []protocol.TurnItem{running}
	failed := running
	failed.Phase, failed.UpdatedAt = protocol.TurnPhaseFailed, time.Unix(2, 0)
	gap.Failed = 1
	hub.page = protocol.MessageListResult{Messages: []protocol.Message{{ID: "m1"}}, Earlier: []protocol.EarlierItems{gap}, TurnItems: []protocol.TurnItem{failed}}
	st.applyDelta(&protocol.DeltaEvent{Kind: protocol.DeltaToolActivity, ThreadID: "t", RunID: "r", ToolActivity: &protocol.ToolActivityDelta{ItemID: "a", Phase: protocol.TurnPhaseFailed}})
	if !st.HasEarlierMessages("t") || st.EarlierSteps["t"][0].Failed != 1 || len(st.ActiveMessages["t"]) != 3 {
		t.Fatal("refresh lost the message cursor or left the prefix stale")
	}
	if got := st.ActiveTurnItems["t"]; len(got) != 1 || got[0].Phase != protocol.TurnPhaseFailed {
		t.Fatalf("a shown call stayed running after the refresh: %+v", got)
	}
	st.MergeOlderPage("t", protocol.MessageListResult{TurnItems: []protocol.TurnItem{running}})
	if st.ActiveTurnItems["t"][0].Phase != protocol.TurnPhaseFailed {
		t.Fatal("a late reply undid the failure")
	}
}

func TestOneGapPerRunAcrossPages(t *testing.T) {
	a := protocol.TurnItem{ID: "a", RunID: "r"}
	b := protocol.TurnItem{ID: "b", RunID: "r", MessageID: "older"}
	c := protocol.TurnItem{ID: "c", RunID: "r", MessageID: "newer"}
	var small, large protocol.EarlierItems
	small.Add(a)
	small.BeforeID, small.BeforeItemID = "newer", b.ID
	large.Add(a)
	large.Add(b)
	large.BeforeItemID = c.ID
	older := protocol.MessageListResult{Earlier: []protocol.EarlierItems{small}, TurnItems: []protocol.TurnItem{b}}
	newer := protocol.MessageListResult{Earlier: []protocol.EarlierItems{large}, TurnItems: []protocol.TurnItem{c}}
	for _, pages := range [][]protocol.MessageListResult{{newer, older}, {older, newer}} {
		st := NewAppState(nil)
		for _, p := range pages {
			st.MergeOlderPage("t", p)
		}
		if got := st.EarlierSteps["t"]; len(got) != 1 || got[0] != small || len(st.ActiveTurnItems["t"]) != 2 {
			t.Fatalf("want only the call before b, got %+v", got)
		}
		st.MergeOlderPage("t", protocol.MessageListResult{TurnItems: []protocol.TurnItem{a}})
		st.MergeOlderPage("t", newer)
		if len(st.EarlierSteps["t"]) != 0 || len(st.ActiveTurnItems["t"]) != 3 {
			t.Fatal("a late page reopened a fully loaded run")
		}
	}
}

func TestLoadingEarlierMessagesContinuesOpenRun(t *testing.T) {
	hub := &changingRun{}
	st := NewAppState(hub)
	st.Connection = ConnConnected
	st.ActiveMessages["t"] = []protocol.Message{{ID: "m2", RunID: "r"}}
	gap := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{RunID: "r", FirstID: "b", BeforeItemID: "c", ThroughID: "m2", Limit: 1}, Rows: 1, Calls: 1}
	st.EarlierSteps["t"] = []protocol.EarlierItems{gap}
	st.ActiveTurnItems["t"] = []protocol.TurnItem{{ID: "c", RunID: "r"}}
	older := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{RunID: "r", FirstID: "a", BeforeID: "m2"}, Rows: 1, Calls: 1, NewerMessages: 1}
	hub.page = protocol.MessageListResult{Messages: []protocol.Message{{ID: "m1", RunID: "r"}}, Earlier: []protocol.EarlierItems{older}}
	st.LoadOlderMessages("t", func(busy bool) {
		if !busy { // after the read, before applying its reply
			st.ActiveMessages["t"] = append(st.ActiveMessages["t"], protocol.Message{ID: "m3", RunID: "next"})
		}
	}, func(_ *protocol.MessageListResult, err error) {
		if err != nil {
			t.Error(err)
		}
	})
	if p := hub.params; p.BeforeID != "m2" || p.BeforeRunID != "r" || p.ExtendSteps == nil || p.ExtendSteps.BeforeItemID != "c" || p.ExtendSteps.Limit != 1 {
		t.Fatalf("didn't extend the pending run: %+v", p)
	}
	extended := gap
	extended.FirstID, extended.Rows, extended.Calls, extended.Limit, extended.Mixed = "a", 2, 2, 2, true
	if got := st.EarlierSteps["t"]; len(got) != 1 || got[0] != extended {
		t.Fatalf("wrong prefix after extending: %+v", got)
	}
	if p := st.stepWindow("t", extended.TurnItemCursor); p.BeforeID != "m3" || p.Limit != 2 {
		t.Fatalf("refresh no longer covers m1 and m2: %+v", p)
	}
}

func TestUndatedToolActivityUpdatesSamePhase(t *testing.T) {
	st := NewAppState(nil)
	at := time.Unix(100, 0)
	st.ActiveTurnItems["t"] = []protocol.TurnItem{{
		ID: "x", Phase: protocol.TurnPhaseRunning, UpdatedAt: at, OutputPreview: "first",
	}}
	d := protocol.DeltaEvent{ThreadID: "t", Kind: protocol.DeltaToolActivity,
		ToolActivity: &protocol.ToolActivityDelta{ItemID: "x", Phase: protocol.TurnPhaseRunning, Preview: "second"}}
	st.applyDelta(&d)
	if got := st.ActiveTurnItems["t"][0]; got.OutputPreview != "second" || !got.UpdatedAt.Equal(at) || got.ReceivedAt.IsZero() {
		t.Fatalf("undated preview should update the row and keep its timestamp: %+v", got)
	}
	d.Timestamp, d.ToolActivity.Preview = at.Add(-time.Second), "stale"
	st.applyDelta(&d)
	if got := st.ActiveTurnItems["t"][0]; got.OutputPreview != "second" {
		t.Fatalf("older dated preview overwrote the update: %+v", got)
	}
}

func TestTurnItemVersionsUseDaemonClock(t *testing.T) {
	const tid = "t"
	st := NewAppState(nil)
	start := time.Unix(100, 0)
	d := protocol.DeltaEvent{ThreadID: tid, RunID: "r", Kind: protocol.DeltaToolActivity, Timestamp: start,
		ToolActivity: &protocol.ToolActivityDelta{ItemID: "x", Phase: protocol.TurnPhaseForming}}
	st.applyDelta(&d)
	d.Timestamp, d.ToolActivity.Phase = start.Add(time.Second), protocol.TurnPhaseRunning
	st.applyDelta(&d)
	running := st.ActiveTurnItems[tid][0]
	failed := protocol.TurnItem{ID: "x", RunID: "r", ThreadID: tid, Phase: protocol.TurnPhaseFailed, CreatedAt: start, UpdatedAt: start.Add(2 * time.Second)}
	st.MergeOlderPage(tid, protocol.MessageListResult{TurnItems: []protocol.TurnItem{failed}})
	if got := st.ActiveTurnItems[tid][0]; got.Phase != protocol.TurnPhaseFailed {
		t.Fatalf("the app clock beat a later failure: %+v", got)
	}
	if running.ReceivedAt.IsZero() || !running.CreatedAt.Equal(start) || !running.UpdatedAt.Equal(d.Timestamp) {
		t.Fatalf("expected event times, got %v/%v", running.CreatedAt, running.UpdatedAt)
	}
	for _, at := range []time.Time{d.Timestamp, start.Add(3 * time.Second), {}} {
		d.Timestamp = at
		st.applyDelta(&d)
		if st.ActiveTurnItems[tid][0].Phase != protocol.TurnPhaseFailed {
			t.Errorf("a running delta dated %v undid a failure", at)
		}
	}
}

// Steps that have loaded stay through refreshes. A failed load is told until it
// is tried again, or the hub is back after a break.
func TestLoadEarlierItems(t *testing.T) {
	hub := &changingRun{}
	st := NewAppState(hub)
	item := func(id string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, RunID: "r", ThreadID: "t", MessageID: "m", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone}
	}
	gap := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{RunID: "r", FirstID: "a", BeforeItemID: "c"}, MessageID: "m", Rows: 2, Calls: 2}
	newest := protocol.MessageListResult{Messages: []protocol.Message{{ID: "m", RunID: "r", ThreadID: "t", Role: protocol.RoleAssistant}}, Earlier: []protocol.EarlierItems{gap}, TurnItems: []protocol.TurnItem{item("c")}}
	st.ApplyMessageList("t", newest)
	added := 0
	load := func() { st.LoadEarlierItems("t", "a", func() { added++ }) }

	hub.page = protocol.MessageListResult{} // as of a hub that can't do it
	load()
	if busy, failed := st.EarlierItemsLoad("t", "a"); busy || failed == "" || added != 0 || len(st.EarlierSteps["t"]) != 1 || len(st.Toasts) != 0 {
		t.Fatalf("after a bad answer: busy %v, failed %q, gaps %+v, toasts %+v", busy, failed, st.EarlierSteps["t"], st.Toasts)
	}
	st.NoteEventStreamStarted()
	if _, failed := st.EarlierItemsLoad("t", "a"); failed != "" {
		t.Fatalf("still failed after a break: %q", failed)
	}

	hub.page = protocol.MessageListResult{TurnItems: []protocol.TurnItem{item("a"), item("b")}}
	load()
	if busy, failed := st.EarlierItemsLoad("t", "a"); busy || failed != "" || added != 1 || len(st.EarlierSteps["t"]) != 0 || len(st.TurnItemsFor("t")) != 3 {
		t.Fatalf("after loading: busy %v, failed %q, %d steps", busy, failed, len(st.TurnItemsFor("t")))
	}
	st.ApplyMessageList("t", newest)
	if len(st.EarlierSteps["t"]) != 0 || len(st.TurnItemsFor("t")) != 3 {
		t.Fatalf("a refresh lost steps: %+v, gaps %+v", st.TurnItemsFor("t"), st.EarlierSteps["t"])
	}
}
