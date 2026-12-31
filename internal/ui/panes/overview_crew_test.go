package panes

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestMergeCaptainCrewIncludesSubagentCrew(t *testing.T) {
	const capID = "thr_cap"
	// Desktop thread cache never carries kind=subagent threads.
	cached := []protocol.Thread{
		{ID: capID, Kind: protocol.ThreadKindCaptain},
		{ID: "thr_plain", CaptainID: capID, Status: protocol.ThreadStatusIdle, Title: "cache-fresh"},
		{ID: "thr_archived", CaptainID: capID, Archived: true},
		{ID: "thr_other", CaptainID: "thr_other_cap"},
		{ID: "thr_cacheonly", CaptainID: capID},
	}
	fetched := []protocol.Thread{
		{ID: "thr_sub", Kind: protocol.ThreadKindSubagent, CaptainID: capID, Status: protocol.ThreadStatusWorking},
		{ID: "thr_plain", CaptainID: capID, Status: protocol.ThreadStatusWorking, Title: "stale"},
		{ID: capID},
	}
	got := mergeCaptainCrew(capID, []string{"thr_plain", "thr_sub", "thr_cacheonly"}, fetched, cached)
	var ids []string
	for _, th := range got {
		ids = append(ids, th.ID)
	}
	want := []string{"thr_sub", "thr_plain", "thr_cacheonly"}
	if len(ids) != len(want) {
		t.Fatalf("crew ids = %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("crew ids = %v, want %v", ids, want)
		}
	}
	if got[1].Title != "cache-fresh" {
		t.Fatalf("expected cache entry to win for thr_plain, got %+v", got[1])
	}
	if !state.CrewWorking(got[0]) || state.CrewWorking(got[1]) {
		t.Fatalf("unexpected active flags: %+v", got)
	}
}

func TestMergeCaptainCrewEmpty(t *testing.T) {
	if got := mergeCaptainCrew("thr_cap", nil, nil, nil); len(got) != 0 {
		t.Fatalf("expected empty crew, got %+v", got)
	}
}

// mergeCaptainCrew resolves crew as the card does.
func mergeCaptainCrew(captainID string, crewIDs []string, fetched, cached []protocol.Thread) []protocol.Thread {
	captain := protocol.Thread{ID: captainID, CaptainMeta: &protocol.CaptainMeta{CrewIDs: crewIDs}}
	crew, _ := state.ResolveCaptainCrew(captain, fetched, cached)
	return crew
}
