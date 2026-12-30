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
