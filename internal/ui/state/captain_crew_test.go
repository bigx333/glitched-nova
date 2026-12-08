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
	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"a": {{ID: "a1"}}, "b": {{ID: "b1"}}}, st.NextRosterGen())
	// b's fetch failed this round; a now has no crew; c was removed.
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}, {ID: "b"}}, map[string][]protocol.Thread{"a": nil}, st.NextRosterGen())
	if got := st.CaptainRosters["b"]; len(got) != 1 || got[0].ID != "b1" {
		t.Fatalf("b roster = %+v, want kept", got)
	}
	if got, ok := st.CaptainRosters["a"]; !ok || len(got) != 0 {
		t.Fatalf("a roster = %+v (present %v), want emptied", got, ok)
	}
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}}, nil, st.NextRosterGen())
	if _, ok := st.CaptainRosters["b"]; ok {
		t.Fatal("roster of a removed Captain was kept")
	}
}

func TestResetForHubSwitchDropsCaptainRosters(t *testing.T) {
	st := state.NewAppState(nil)
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}}, map[string][]protocol.Thread{"a": {{ID: "a1"}}}, st.NextRosterGen())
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

	st.ApplyPendingRequestSnapshot(nil, token)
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
	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"a": {{ID: "a1", Status: protocol.ThreadStatusIdle}}}, newer)
	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"a": {{ID: "a1", Status: protocol.ThreadStatusWorking}}}, older)
	if got := st.CaptainRosters["a"]; len(got) != 1 || got[0].Status != protocol.ThreadStatusIdle {
		t.Fatalf("older roster overwrote newer: %+v", got)
	}
	// An older fetch must not prune either.
	st.ApplyCaptainRosters(nil, nil, older)
	if _, ok := st.CaptainRosters["a"]; !ok {
		t.Fatal("older fetch pruned a newer roster")
	}
}

// A fetch started against the previous hub must not land after a switch.
func TestApplyCaptainRostersDropsFetchFromBeforeHubSwitch(t *testing.T) {
	st := state.NewAppState(nil)
	gen := st.NextRosterGen()
	st.ResetForHubSwitch()
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}}, map[string][]protocol.Thread{"a": {{ID: "a1"}}}, gen)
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
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "gone"}}, map[string][]protocol.Thread{"gone": {{ID: "g0"}}}, older)
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "kept"}}, map[string][]protocol.Thread{"kept": nil}, newer)
	if _, ok := st.CaptainRosters["gone"]; ok {
		t.Fatal("precondition: the newer sweep prunes the unlisted Captain")
	}
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "gone"}}, map[string][]protocol.Thread{"gone": {{ID: "g1"}}}, older)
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
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "kept"}}, map[string][]protocol.Thread{"kept": nil}, newer)
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "new"}, {ID: "kept"}}, map[string][]protocol.Thread{"new": {{ID: "n1"}}}, older)
	if r, ok := st.CaptainRosters["new"]; ok {
		t.Fatalf("unlisted Captain's late first roster stored: %v", r)
	}
}
