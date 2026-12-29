package state

import (
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func triageIDs(threads []protocol.Thread) []string {
	ids := make([]string, len(threads))
	for i, th := range threads {
		ids[i] = th.ID
	}
	return ids
}

func triageFixture(t *testing.T) (*AppState, time.Time) {
	t.Helper()
	st := NewAppState(nil)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	at := func(min int) time.Time { return now.Add(time.Duration(min) * time.Minute) }
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	st.Threads = []protocol.Thread{
		{ID: "in-a", UpdatedAt: at(-1)},
		{ID: "in-b", UpdatedAt: at(-2)},
		{ID: "in-expired", Disposition: protocol.DispositionSnoozed, SnoozedUntil: &past, UpdatedAt: at(-3)},
		{ID: "wait-old", Status: protocol.ThreadStatusWaiting, UpdatedAt: at(-30)},
		{ID: "wait-new", Status: protocol.ThreadStatusWaiting, UpdatedAt: at(-5)},
		{ID: "needs", NeedsAttention: true, UpdatedAt: at(-10)},
		{ID: "pend", UpdatedAt: at(-10)},
		{ID: "working", Status: protocol.ThreadStatusWorking, UpdatedAt: at(0)},
		{ID: "background", Status: protocol.ThreadStatusBackground, UpdatedAt: at(0)},
		{ID: "running", ActiveRunID: "run-1", UpdatedAt: at(0)},
		{ID: "settled", Disposition: protocol.DispositionSettled, UpdatedAt: at(0)},
		{ID: "settled-legacy", Settled: true, UpdatedAt: at(0)},
		{ID: "snoozed", Disposition: protocol.DispositionSnoozed, SnoozedUntil: &future, UpdatedAt: at(0)},
		{ID: "archived", Archived: true, UpdatedAt: at(0)},
		{ID: "archived-wait", Archived: true, Status: protocol.ThreadStatusWaiting, UpdatedAt: at(0)},
		{ID: "pending-launch-1", UpdatedAt: at(0)},
	}
	st.Captains = []protocol.Thread{
		{ID: "cap", Kind: protocol.ThreadKindCaptain, NeedsAttention: true, UpdatedAt: at(-60)},
		{ID: "cap-idle", Kind: protocol.ThreadKindCaptain, UpdatedAt: at(0)},
	}
	st.ActiveRequests["pend"] = []protocol.RuntimeRequest{{ID: "r1", ThreadID: "pend", Status: protocol.RequestStatusPending}}
	st.Preferences.SidebarThreadOrder = []string{"in-b", "in-a"}
	return st, now
}

func TestTriageQueueOrdersDecisionsBeforeInbox(t *testing.T) {
	st, now := triageFixture(t)
	want := []string{"cap", "wait-new", "needs", "pend", "wait-old", "in-expired", "in-b", "in-a"}
	if got := triageIDs(st.TriageQueue(now)); !slices.Equal(got, want) {
		t.Fatalf("TriageQueue = %v, want %v", got, want)
	}
}

func TestTriageQueueZeroNowUsesCurrentTime(t *testing.T) {
	st := NewAppState(nil)
	past := time.Now().Add(-time.Minute)
	st.Threads = []protocol.Thread{{ID: "woke", Disposition: protocol.DispositionSnoozed, SnoozedUntil: &past}}
	if got := triageIDs(st.TriageQueue(time.Time{})); !slices.Equal(got, []string{"woke"}) {
		t.Fatalf("an expired snooze must be back in the Inbox, got %v", got)
	}
}

func TestNextTriageThreadID(t *testing.T) {
	st, now := triageFixture(t)
	for _, tc := range []struct {
		name, current, want string
	}{
		{"middle of Inbox", "in-b", "in-a"},
		{"from a decision into the Inbox", "wait-old", "in-expired"},
		{"end wraps to the front", "in-a", "cap"},
		{"Home starts at the front", "", "cap"},
		{"working thread starts at the front", "working", "cap"},
		{"settled thread starts at the front", "settled", "cap"},
		{"idle Captain starts at the front", "cap-idle", "cap"},
	} {
		if got := st.NextTriageThreadID(tc.current, now); got != tc.want {
			t.Errorf("%s: NextTriageThreadID(%q) = %q, want %q", tc.name, tc.current, got, tc.want)
		}
	}
}

func TestNextTriageThreadIDNeverReturnsCurrent(t *testing.T) {
	st := NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "only"}, {ID: "busy", Status: protocol.ThreadStatusWorking}}
	now := time.Now()
	if got := st.NextTriageThreadID("only", now); got != "" {
		t.Fatalf("only the current thread is left: got %q, want none", got)
	}
	if got := st.NextTriageThreadID("busy", now); got != "only" {
		t.Fatalf("from a working thread: got %q, want only", got)
	}
	st.Threads = nil
	if got := st.NextTriageThreadID("", now); got != "" {
		t.Fatalf("empty queue: got %q, want none", got)
	}
}

func TestAdvanceToNextTriageThread(t *testing.T) {
	st, _ := triageFixture(t)

	if !st.AdvanceToNextTriageThread("in-a") {
		t.Fatal("advance to an Inbox thread failed")
	}
	if r := st.ActiveRoute(); r.Kind != RouteThread || r.ID != "in-a" {
		t.Fatalf("route after advance = %+v, want thread in-a", r)
	}
	if st.ConsumeComposerFocus("in-b") {
		t.Fatal("focus request belongs to in-a only")
	}
	if !st.ConsumeComposerFocus("in-a") {
		t.Fatal("advancing to a thread without cards must ask for its composer's focus")
	}
	if st.ConsumeComposerFocus("in-a") {
		t.Fatal("a focus request is consumed once")
	}

	if !st.AdvanceToNextTriageThread("pend") {
		t.Fatal("advance to a thread with a pending card failed")
	}
	if r := st.ActiveRoute(); r.ID != "pend" {
		t.Fatalf("route after advance = %+v, want thread pend", r)
	}
	if st.ConsumeComposerFocus("pend") {
		t.Fatal("a pending card keeps the focus: no composer focus request")
	}

	if st.AdvanceToNextTriageThread("") || st.AdvanceToNextTriageThread("gone") {
		t.Fatal("advance to no thread or an unknown one must fail")
	}
	if r := st.ActiveRoute(); r.ID != "pend" {
		t.Fatalf("a failed advance moved the route to %+v", r)
	}
}
