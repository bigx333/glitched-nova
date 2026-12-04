package panes

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func threadIDs(ts []protocol.Thread) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.ID)
	}
	return out
}

func TestOverviewSubagentsSkipsArchived(t *testing.T) {
	const parent = "thr_parent"
	cached := []protocol.Thread{
		{ID: parent},
		{ID: "thr_live_cached", ParentThreadID: parent},
		{ID: "thr_archived_cached", ParentThreadID: parent, Archived: true},
		{ID: "thr_unarchived", ParentThreadID: parent, Archived: true},
		{ID: "thr_other", ParentThreadID: "thr_elsewhere"},
	}
	fetched := []protocol.Thread{
		{ID: "thr_live_fetched", ParentThreadID: parent},
		{ID: "thr_archived_fetched", ParentThreadID: parent, Archived: true},
		// Fetched data wins over the cache: this one was unarchived since.
		{ID: "thr_unarchived", ParentThreadID: parent},
		{ID: "thr_grand_live", ParentThreadID: "thr_live_fetched"},
		{ID: "thr_grand_archived", ParentThreadID: "thr_live_fetched", Archived: true},
	}
	roots, childrenOf := overviewSubagents(parent, nil, nil, cached, fetched)

	want := []string{"thr_live_cached", "thr_live_fetched", "thr_unarchived"}
	if got := threadIDs(roots); !slices.Equal(got, want) {
		t.Fatalf("roots = %v, want %v", got, want)
	}
	if len(roots) != 3 {
		t.Fatalf("badge count = %d, want 3", len(roots))
	}
	if got := threadIDs(childrenOf("thr_live_fetched")); !slices.Equal(got, []string{"thr_grand_live"}) {
		t.Fatalf("grandchildren = %v, want [thr_grand_live]", got)
	}
}

func TestOverviewSubagentsAllArchivedIsEmpty(t *testing.T) {
	cached := []protocol.Thread{{ID: "thr_a", ParentThreadID: "thr_p", Archived: true}}
	fetched := []protocol.Thread{{ID: "thr_b", ParentThreadID: "thr_p", Archived: true}}
	if roots, _ := overviewSubagents("thr_p", nil, nil, cached, fetched); len(roots) != 0 {
		t.Fatalf("expected no roots, got %v", threadIDs(roots))
	}
}

func TestOverviewSubagentsHidesCaptainCrew(t *testing.T) {
	const capID = "thr_cap"
	cached := []protocol.Thread{
		{ID: capID, Kind: protocol.ThreadKindCaptain},
		{ID: "thr_side", ParentThreadID: capID, Kind: protocol.ThreadKindSideThread},
		{ID: "thr_crew_meta", ParentThreadID: capID},
		{ID: "thr_crew_captainid", ParentThreadID: capID, CaptainID: capID},
	}
	fetched := []protocol.Thread{
		{ID: "thr_crew_roster", ParentThreadID: capID, Kind: protocol.ThreadKindSubagent},
		{ID: "thr_task", ParentThreadID: capID, Kind: protocol.ThreadKindSubagent},
	}
	roster := []protocol.Thread{{ID: "thr_crew_roster"}}
	roots, _ := overviewSubagents(capID, []string{"thr_crew_meta"}, roster, cached, fetched)
	if got, want := threadIDs(roots), []string{"thr_side", "thr_task"}; !slices.Equal(got, want) {
		t.Fatalf("roots = %v, want %v", got, want)
	}
}

func TestMergeCaptainCrewSkipsArchived(t *testing.T) {
	const capID = "thr_cap"
	cached := []protocol.Thread{
		{ID: "thr_live", CaptainID: capID},
		{ID: "thr_archived_cache", CaptainID: capID, Archived: true},
	}
	fetched := []protocol.Thread{
		{ID: "thr_live", CaptainID: capID},
		{ID: "thr_archived_fetched", CaptainID: capID, Kind: protocol.ThreadKindSubagent, Archived: true},
		// Roster fetched before the archive hint; the cache knows better.
		{ID: "thr_archived_cache", CaptainID: capID},
	}
	got := mergeCaptainCrew(capID, []string{"thr_live", "thr_archived_fetched", "thr_archived_cache"}, fetched, cached)
	if ids := threadIDs(got); !slices.Equal(ids, []string{"thr_live"}) {
		t.Fatalf("crew = %v, want [thr_live]", ids)
	}
}
