package chat

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/toolview"
)

// The sign of missing steps is right before the call after them, also if that is a
// to-do list with another after it, of which only the last has a line.
func TestStepsBefore(t *testing.T) {
	call := func(id, tool string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ToolName: tool, Phase: protocol.TurnPhaseDone}
	}
	items := []protocol.TurnItem{call("a", "Bash"), call("b", "TodoWrite"), call("c", "TodoWrite"), call("d", "Bash")}
	for before, want := range map[string]string{"a": "a", "b": "c", "c": "c", "d": "d", "elsewhere": "a"} {
		gap := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{FirstID: "x", BeforeItemID: before}}
		got := StepsBefore(items, toolview.MergeTodos(items), []protocol.EarlierItems{gap})
		if len(got) != 1 || len(got[want]) != 1 {
			t.Errorf("steps missing before %s show at %v, not before %s", before, got, want)
		}
	}
}
