package state_test

import (
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A widget whose answer was cut off is still known by its ID, which leads to
// the copy the hub has (222).
func TestCutVisualKeepsItsID(t *testing.T) {
	whole := `{"id":"vis-7","version":12,"kind":"widget_visual","title":"A \"year\"","spec":{"type":"chart","data":[` + strings.Repeat(`{"label":"Month","value":1},`, 60) + `{"label":"Last","value":1}]}}`
	cut := func(s string, n int) string { return s[:n-3] + "..." }
	quoted, _ := json.Marshal(whole[:400])
	for name, output := range map[string]string{
		"cut":                    cut(whole, 500),
		"in an envelope":         cut(`{"tool":"show_visual","result":`+whole, 500),
		"shortened by tool_call": `{"tool":"show_visual","totalChars":20000,"truncatedResult":` + string(quoted) + `,"hint":"more"}`,
		"both":                   cut(`{"tool":"show_visual","totalChars":20000,"truncatedResult":`+string(quoted), 300),
	} {
		vis, ok := state.ParseVisualTurnItem(protocol.TurnItem{ToolName: "mcp__nova__show_visual", OutputPreview: output}, "")
		if !ok || vis.ID != "vis-7" || vis.Version != 12 || vis.Title != `A "year"` {
			t.Errorf("%s: %v %+v", name, ok, vis)
		}
	}
	// A number at the cut may be the start of a longer one.
	if vis, _ := state.ParseVisualTurnItem(protocol.TurnItem{ToolName: "show_visual", OutputPreview: `{"id":"vis-7","kind":"widget_visual","version":1`}, ""); vis.ID != "vis-7" {
		t.Errorf("cut in a number: %+v", vis)
	}
}
