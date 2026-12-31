package protocol

import "testing"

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
