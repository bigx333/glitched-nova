package protocol

import (
	"testing"
	"time"
)

func TestCompareStepVersions(t *testing.T) {
	early, late := time.Unix(1, 0), time.Unix(2, 0)
	for _, tc := range []struct {
		name          string
		winner, loser TurnItem
	}{
		{"undated completion", TurnItem{Phase: TurnPhaseDone}, TurnItem{Phase: TurnPhaseRunning, UpdatedAt: late}},
		{"clock skew", TurnItem{Phase: TurnPhaseFailed, UpdatedAt: early}, TurnItem{Phase: TurnPhaseForming, UpdatedAt: late}},
		{"live updates", TurnItem{Phase: TurnPhaseRunning, UpdatedAt: late}, TurnItem{Phase: TurnPhaseRunning, UpdatedAt: early}},
		{"finished updates", TurnItem{Phase: TurnPhaseDone, CreatedAt: late}, TurnItem{Phase: TurnPhaseDone, UpdatedAt: early}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forward, reverse := CompareStepVersions(tc.winner, tc.loser), CompareStepVersions(tc.loser, tc.winner)
			if forward <= 0 || reverse >= 0 {
				t.Fatalf("comparison in both orders returned %d and %d, want positive and negative", forward, reverse)
			}
		})
	}
}

func TestMergeStepsKeepsPositionOnUndatedCompletion(t *testing.T) {
	at := time.Unix(1, 0)
	live := []TurnItem{
		{ID: "z", Phase: TurnPhaseDone, CreatedAt: at, Title: "current"},
		{ID: "a", Phase: TurnPhaseRunning, CreatedAt: at, Ordinal: 1},
	}
	page := MessageListResult{TurnItems: []TurnItem{
		{ID: "z", Phase: TurnPhaseDone, MessageID: "m", Title: "old"},
		{ID: "a", Phase: TurnPhaseDone, MessageID: "m"},
	}}
	page.MergeSteps(live, nil)
	got := page.TurnItems
	if len(got) != 2 || got[0].ID != "z" || got[0].Title != "current" || got[1].Phase != TurnPhaseDone ||
		got[0].MessageID != "m" || got[1].MessageID != "m" {
		t.Fatalf("expected the two completed calls in their original order on m: %+v", got)
	}
}

func TestMergeStepsKeepsPlaceOnSameMessage(t *testing.T) {
	place := &Place{Text: 12, Thought: 3}
	live := TurnItem{ID: "x", Phase: TurnPhaseRunning, MessageID: "m", Place: place}
	for _, tc := range []struct {
		message     string
		place, want *Place
	}{
		{"m", nil, place},
		{"other", nil, nil},
		{"m", &Place{}, &Place{}},
	} {
		done := TurnItem{ID: "x", Phase: TurnPhaseDone, MessageID: tc.message, Place: tc.place}
		page := MessageListResult{TurnItems: []TurnItem{done}}
		page.MergeSteps([]TurnItem{live}, nil)
		if got := page.TurnItems[0]; got.Phase != TurnPhaseDone || !got.AtPlace(tc.message, tc.want) {
			t.Errorf("completion on %q with place %v: got %+v, want place %v", tc.message, tc.place, got, tc.want)
		}
	}
}

func TestMergeStepsBorrowedCreationTimeDoesNotDateFailure(t *testing.T) {
	at := time.Unix(100, 0)
	live := []TurnItem{
		{ID: "z", Phase: TurnPhaseDone, CreatedAt: at},
		{ID: "a", Phase: TurnPhaseRunning, CreatedAt: at, Ordinal: 1},
	}
	failed := MessageListResult{TurnItems: []TurnItem{{ID: "a", Phase: TurnPhaseFailed, Error: "failed"}}}
	failed.MergeSteps(live, nil)
	if got := failed.TurnItems[1]; got.ID != "a" || got.Phase != TurnPhaseFailed || !got.CreatedAt.Equal(at) || got.Ordinal != 1 {
		t.Fatalf("failure lost its position: %+v", failed.TurnItems)
	}
	done := MessageListResult{TurnItems: []TurnItem{{ID: "a", Phase: TurnPhaseDone}}}
	done.MergeSteps(failed.TurnItems, nil)
	if got := done.TurnItems[1]; got.ID != "a" || got.Phase != TurnPhaseDone || got.Error != "" || !got.CreatedAt.Equal(at) || got.Ordinal != 1 {
		t.Fatalf("later undated success should replace the failure in place: %+v", done.TurnItems)
	}
}

func TestEarlierTodosCountByPlace(t *testing.T) {
	var g EarlierItems
	for _, pos := range []int{0, 2, 2, 0} {
		g.Add(TurnItem{ToolName: "update_plan", MessageID: "m", Place: &Place{Text: pos}})
	}
	g.Add(TurnItem{ToolName: "update_plan", MessageID: "other", Place: &Place{Text: 0}})
	if g.Rows != 5 || g.Calls != 4 || !g.Mixed {
		t.Fatalf("only consecutive updates at the same place should collapse: %+v", g)
	}
}
