package state_test

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func crewIDs(crew []protocol.Thread) []string {
	ids := make([]string, 0, len(crew))
	for _, t := range crew {
		ids = append(ids, t.ID)
	}
	return ids
}

func TestResolveCaptainCrewUnionsEverySource(t *testing.T) {
	captain := protocol.Thread{ID: "cap", CaptainMeta: &protocol.CaptainMeta{CrewIDs: []string{"meta-only", "loaded-blank", "missing"}}}
	cached := []protocol.Thread{
		{ID: "cap"},
		// In CrewIDs but loaded with an empty CaptainID: its status still counts.
		{ID: "loaded-blank", Status: protocol.ThreadStatusWorking},
		{ID: "by-captainid", CaptainID: "cap"},
		{ID: "other", CaptainID: "cap-2"},
		{ID: "gone", CaptainID: "cap", Archived: true},
	}
	roster := []protocol.Thread{
		{ID: "meta-only", Kind: protocol.ThreadKindSubagent, Status: protocol.ThreadStatusWorking},
		// The roster copy is older than the cache copy.
		{ID: "loaded-blank", Status: protocol.ThreadStatusIdle},
		{ID: "gone"},
	}
	crew, unresolved := state.ResolveCaptainCrew(captain, roster, cached)
	if got, want := crewIDs(crew), []string{"meta-only", "loaded-blank", "by-captainid"}; !slices.Equal(got, want) {
		t.Fatalf("crew = %v, want %v", got, want)
	}
	if unresolved != 1 {
		t.Fatalf("unresolved = %d, want 1 (missing)", unresolved)
	}
	if !state.CrewWorking(crew[0]) || !state.CrewWorking(crew[1]) || state.CrewWorking(crew[2]) {
		t.Fatalf("working flags wrong: %+v", crew)
	}
}

func TestCrewWorkingOnlyWhileWorking(t *testing.T) {
	for _, s := range []protocol.ThreadStatus{protocol.ThreadStatusIdle, protocol.ThreadStatusWaiting, protocol.ThreadStatusError} {
		if state.CrewWorking(protocol.Thread{Status: s}) {
			t.Fatalf("status %q counted as working", s)
		}
	}
}

func TestApplyCaptainRostersKeepsRosterOnFailedFetch(t *testing.T) {
	st := state.NewAppState(nil)
	caps := []protocol.Thread{{ID: "a"}, {ID: "b"}}
	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"a": {{ID: "a1"}}, "b": {{ID: "b1"}}}, st.NextRosterGen(), st.RequestsSeq())
	// b's fetch failed this round; a now has no crew; c was removed.
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}, {ID: "b"}}, map[string][]protocol.Thread{"a": nil}, st.NextRosterGen(), st.RequestsSeq())
	if got := st.CaptainRosters["b"]; len(got) != 1 || got[0].ID != "b1" {
		t.Fatalf("b roster = %+v, want kept", got)
	}
	if got, ok := st.CaptainRosters["a"]; !ok || len(got) != 0 {
		t.Fatalf("a roster = %+v (present %v), want emptied", got, ok)
	}
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}}, nil, st.NextRosterGen(), st.RequestsSeq())
	if _, ok := st.CaptainRosters["b"]; ok {
		t.Fatal("roster of a removed Captain was kept")
	}
}

func TestResetForHubSwitchDropsCaptainRosters(t *testing.T) {
	st := state.NewAppState(nil)
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}}, map[string][]protocol.Thread{"a": {{ID: "a1"}}}, st.NextRosterGen(), st.RequestsSeq())
	st.ResetForHubSwitch()
	if len(st.CaptainRosters) != 0 {
		t.Fatalf("rosters survived hub switch: %+v", st.CaptainRosters)
	}
}

func pendingDelta(st *state.AppState, threadID, reqID string, status protocol.RuntimeRequestStatus) {
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaRuntimeRequest, ThreadID: threadID,
		RuntimeRequest: &protocol.RuntimeRequestDelta{Request: protocol.RuntimeRequest{ID: reqID, ThreadID: threadID, Kind: protocol.RequestKindPermission, Status: status, Title: "Allow Bash"}},
	}})
}

// A reconnect snapshot is fetched, then applied after other fetches finish.
// A card that arrived in between must survive; one the hub dropped before
// the fetch must go.
func TestPendingSnapshotKeepsRequestsNewerThanTheFetch(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "stale"}, {ID: "live"}}
	pendingDelta(st, "stale", "r-stale", protocol.RequestStatusPending)

	token := st.RequestsSeq() // hydrate takes this, then calls request.list
	pendingDelta(st, "live", "r-live", protocol.RequestStatusPending)

	st.ApplyPendingRequestSnapshot(nil, nil, token, st.NextRequestSnapshotGen())
	if n := len(st.PendingRequestsFor("live")); n != 1 {
		t.Fatalf("card that arrived after the fetch was dropped: pending=%d", n)
	}
	if th, _ := st.FindThread("live"); !th.NeedsAttention || th.Status != protocol.ThreadStatusWaiting {
		t.Fatalf("live thread lost needs-you: %+v", *th)
	}
	if n := len(st.PendingRequestsFor("stale")); n != 0 {
		t.Fatalf("request the hub no longer has survived: pending=%d", n)
	}
}

// An older roster fetch finishing late must not overwrite a newer one.
func TestApplyCaptainRostersIgnoresOlderGeneration(t *testing.T) {
	st := state.NewAppState(nil)
	caps := []protocol.Thread{{ID: "a"}}
	older, newer := st.NextRosterGen(), st.NextRosterGen()
	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"a": {{ID: "a1", Status: protocol.ThreadStatusIdle}}}, newer, st.RequestsSeq())
	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"a": {{ID: "a1", Status: protocol.ThreadStatusWorking}}}, older, st.RequestsSeq())
	if got := st.CaptainRosters["a"]; len(got) != 1 || got[0].Status != protocol.ThreadStatusIdle {
		t.Fatalf("older roster overwrote newer: %+v", got)
	}
	// An older fetch must not prune either.
	st.ApplyCaptainRosters(nil, nil, older, st.RequestsSeq())
	if _, ok := st.CaptainRosters["a"]; !ok {
		t.Fatal("older fetch pruned a newer roster")
	}
}

// A fetch started against the previous hub must not land after a switch.
func TestApplyCaptainRostersDropsFetchFromBeforeHubSwitch(t *testing.T) {
	st := state.NewAppState(nil)
	gen := st.NextRosterGen()
	st.ResetForHubSwitch()
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}}, map[string][]protocol.Thread{"a": {{ID: "a1"}}}, gen, st.RequestsSeq())
	if len(st.CaptainRosters) != 0 {
		t.Fatalf("pre-switch roster applied: %+v", st.CaptainRosters)
	}
}

// A sweep's late result for a Captain a newer sweep has already pruned must
// not bring the entry back (an open Overview would trust it and skip its own
// fetch).
func TestApplyCaptainRostersDoesNotResurrectAPrunedCaptain(t *testing.T) {
	st := state.NewAppState(nil)
	older := st.NextRosterGen() // sweep listing "gone"; its call is still out
	newer := st.NextRosterGen()
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "gone"}}, map[string][]protocol.Thread{"gone": {{ID: "g0"}}}, older, st.RequestsSeq())
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "kept"}}, map[string][]protocol.Thread{"kept": nil}, newer, st.RequestsSeq())
	if _, ok := st.CaptainRosters["gone"]; ok {
		t.Fatal("precondition: the newer sweep prunes the unlisted Captain")
	}
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "gone"}}, map[string][]protocol.Thread{"gone": {{ID: "g1"}}}, older, st.RequestsSeq())
	if r, ok := st.CaptainRosters["gone"]; ok {
		t.Fatalf("pruned Captain's roster came back from an older sweep: %v", r)
	}
}

// A Captain's first-ever fetch can outlive a newer sweep that no longer
// lists it; with no entry to prune there is nothing to mark, but its late
// result must still be dropped.
func TestApplyCaptainRostersDropsALateFirstRosterForAnUnlistedCaptain(t *testing.T) {
	st := state.NewAppState(nil)
	older := st.NextRosterGen() // sweep A: first call for "new", hangs
	newer := st.NextRosterGen() // sweep B: "new" no longer listed
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "kept"}}, map[string][]protocol.Thread{"kept": nil}, newer, st.RequestsSeq())
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "new"}, {ID: "kept"}}, map[string][]protocol.Thread{"new": {{ID: "n1"}}}, older, st.RequestsSeq())
	if r, ok := st.CaptainRosters["new"]; ok {
		t.Fatalf("unlisted Captain's late first roster stored: %v", r)
	}
}

// A hub-wide list holds nothing for a remote host the hub could not ask, so
// a snapshot must not drop the cached cards of that host's threads.
func TestPendingSnapshotKeepsRequestsOfUnreachableHosts(t *testing.T) {
	st := state.NewAppState(nil)
	st.Hosts = []protocol.Host{
		{ID: "down", Status: protocol.HostStatusOffline, Enabled: true},
		{ID: "flaky", Status: protocol.HostStatusOnline, Enabled: true},
		{ID: "up", Status: protocol.HostStatusOnline, Enabled: true},
	}
	st.Threads = []protocol.Thread{{ID: "t-down", HostID: "down"}, {ID: "t-flaky", HostID: "flaky"}, {ID: "t-up", HostID: "up"}}
	for _, tid := range []string{"t-down", "t-flaky", "t-up"} {
		pendingDelta(st, tid, "r-"+tid, protocol.RequestStatusPending)
	}

	st.ApplyPendingRequestSnapshot(nil, []string{"flaky"}, st.RequestsSeq(), st.NextRequestSnapshotGen())

	for _, tid := range []string{"t-down", "t-flaky"} {
		if n := len(st.PendingRequestsFor(tid)); n != 1 {
			t.Fatalf("%s: card on an unreachable host was dropped: pending=%d", tid, n)
		}
		if th, _ := st.FindThread(tid); !th.NeedsAttention {
			t.Fatalf("%s lost needs-you: %+v", tid, *th)
		}
	}
	if n := len(st.PendingRequestsFor("t-up")); n != 0 {
		t.Fatalf("card the reachable host no longer has survived: pending=%d", n)
	}
}

// Two hydrates can take the same token. Applying the first must not block
// the second; an older snapshot, or one predating a local answer, must
// still be dropped.
func TestPendingSnapshotOrdering(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "th"}}
	req := protocol.RuntimeRequest{ID: "r1", ThreadID: "th", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash"}

	token := st.RequestsSeq() // both hydrates start here
	st.ApplyPendingRequestSnapshot([]protocol.RuntimeRequest{req}, nil, token, st.NextRequestSnapshotGen())
	if n := len(st.PendingRequestsFor("th")); n != 1 {
		t.Fatalf("first snapshot: pending=%d, want 1", n)
	}
	st.ApplyPendingRequestSnapshot(nil, nil, token, st.NextRequestSnapshotGen())
	if n := len(st.PendingRequestsFor("th")); n != 0 {
		t.Fatalf("second same-token snapshot was blocked by the first: pending=%d", n)
	}

	// A local change after the snapshot fetch keeps its state.
	pendingDelta(st, "th", "r2", protocol.RequestStatusPending)
	older := st.NextRequestSnapshotGen()
	st.ApplyPendingRequestSnapshot(nil, nil, st.RequestsSeq(), st.NextRequestSnapshotGen())
	if n := len(st.PendingRequestsFor("th")); n != 0 {
		t.Fatalf("newer snapshot did not clear: pending=%d", n)
	}
	other := protocol.RuntimeRequest{ID: "r3", ThreadID: "other", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending}
	st.ApplyPendingRequestSnapshot([]protocol.RuntimeRequest{other}, nil, token, older)
	if n := len(st.PendingRequestsFor("other")); n != 0 {
		t.Fatalf("older snapshot overwrote a newer one: pending=%d", n)
	}

	token = st.RequestsSeq()
	gen := st.NextRequestSnapshotGen()
	st.NoteRequestsChanged("th") // in-app answer after the fetch began
	st.ApplyPendingRequestSnapshot([]protocol.RuntimeRequest{req}, nil, token, gen)
	if n := len(st.PendingRequestsFor("th")); n != 0 {
		t.Fatalf("snapshot from before a local answer restored the card: pending=%d", n)
	}
}

// Two hydrates take the same token; the hub clears the card between their
// fetches. When the older snapshot lands second it must not restore the card.
func TestPendingSnapshotSameTokenOlderLandsLast(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "th"}}
	pendingDelta(st, "th", "r1", protocol.RequestStatusPending)
	req := st.PendingRequestsFor("th")[0]

	token := st.RequestsSeq()
	gen1 := st.NextRequestSnapshotGen() // hub still lists r1
	gen2 := st.NextRequestSnapshotGen() // hub has cleared r1
	st.ApplyPendingRequestSnapshot(nil, nil, token, gen2)
	if n := len(st.PendingRequestsFor("th")); n != 0 {
		t.Fatalf("newer snapshot did not clear: pending=%d", n)
	}
	st.ApplyPendingRequestSnapshot([]protocol.RuntimeRequest{req}, nil, token, gen1)
	if n := len(st.PendingRequestsFor("th")); n != 0 {
		t.Fatalf("older same-token snapshot restored the cleared card: pending=%d", n)
	}
}

// A roster fetched before the user answered a roster-only subagent must not
// bring back its "Needs you" when it lands.
func TestLateRosterDoesNotRestoreAnsweredAttention(t *testing.T) {
	st := state.NewAppState(nil)
	caps := []protocol.Thread{{ID: "cap"}}
	waiting := protocol.Thread{ID: "sub", NeedsAttention: true, Status: protocol.ThreadStatusWaiting}
	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"cap": {waiting}}, st.NextRosterGen(), st.RequestsSeq())
	pendingDelta(st, "sub", "r1", protocol.RequestStatusPending)

	gen, reqs := st.NextRosterGen(), st.RequestsSeq() // sweep starts; hub still says waiting
	pendingDelta(st, "sub", "r1", protocol.RequestStatusResolved)
	if got := st.CaptainRosters["cap"][0]; got.NeedsAttention {
		t.Fatalf("precondition: answer clears the roster copy: %+v", got)
	}

	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"cap": {waiting}}, gen, reqs)
	if got := st.CaptainRosters["cap"][0]; st.NeedsYou(got) {
		t.Fatalf("late roster restored needs-you after the answer: %+v", got)
	}
}

func TestCrewInBackgroundIsBusy(t *testing.T) {
	if got := (state.CrewGrouper{}).Of(protocol.Thread{Status: protocol.ThreadStatusBackground}); got != state.CrewBusy {
		t.Fatalf("group = %v, want CrewBusy", got)
	}
}

// Crew that finished work on as long as a subagent of theirs does.
func TestCrewWorkWhileTheirSubagentsDo(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "crew", CaptainID: "cap", Status: protocol.ThreadStatusIdle, LastRunStatus: protocol.RunStatusCompleted}}
	sub := protocol.Thread{ID: "sub", Kind: protocol.ThreadKindSubagent, CaptainID: "cap", ParentThreadID: "crew", Status: protocol.ThreadStatusIdle}
	captain := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain}
	st.Captains = []protocol.Thread{captain}
	for name, tc := range map[string]struct {
		change func(*protocol.Thread)
		want   int
	}{
		"idle":               {func(*protocol.Thread) {}, 0},
		"works":              {func(t *protocol.Thread) { t.Status = protocol.ThreadStatusWorking }, 1},
		"message on its way": {func(t *protocol.Thread) { t.WaitingMessage = protocol.MessageComing }, 1},
	} {
		s := sub
		tc.change(&s)
		st.Subagents = []protocol.Thread{s}
		if crew, working, _ := st.CaptainCrewStats(captain); crew != 1 || working != tc.want || st.AgentsAtWork() != tc.want {
			t.Errorf("%s: %d crew, %d working, badge %d", name, crew, working, st.AgentsAtWork())
		}
	}
}
