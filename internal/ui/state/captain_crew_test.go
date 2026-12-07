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
	st.ApplyCaptainRosters(caps, map[string][]protocol.Thread{"a": {{ID: "a1"}}, "b": {{ID: "b1"}}})
	// b's fetch failed this round; a now has no crew; c was removed.
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}, {ID: "b"}}, map[string][]protocol.Thread{"a": nil})
	if got := st.CaptainRosters["b"]; len(got) != 1 || got[0].ID != "b1" {
		t.Fatalf("b roster = %+v, want kept", got)
	}
	if got, ok := st.CaptainRosters["a"]; !ok || len(got) != 0 {
		t.Fatalf("a roster = %+v (present %v), want emptied", got, ok)
	}
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}}, nil)
	if _, ok := st.CaptainRosters["b"]; ok {
		t.Fatal("roster of a removed Captain was kept")
	}
}

func TestResetForHubSwitchDropsCaptainRosters(t *testing.T) {
	st := state.NewAppState(nil)
	st.ApplyCaptainRosters([]protocol.Thread{{ID: "a"}}, map[string][]protocol.Thread{"a": {{ID: "a1"}}})
	st.ResetForHubSwitch()
	if len(st.CaptainRosters) != 0 {
		t.Fatalf("rosters survived hub switch: %+v", st.CaptainRosters)
	}
}
