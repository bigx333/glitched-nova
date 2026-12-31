package timeline

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestADeniedToolDidNotFail(t *testing.T) {
	denied := protocol.TurnItem{Phase: protocol.TurnPhaseFailed, Error: protocol.DeniedByUser}
	failed := protocol.TurnItem{Phase: protocol.TurnPhaseFailed, Error: "no such file"}
	if got, want := Stats([]protocol.TurnItem{denied, failed}).Label(), "2 tool actions · 1 failed · 1 denied"; got != want {
		t.Errorf("label %q, want %q", got, want)
	}
	if ToolFailure(denied) != "" || ToolFailure(failed) == "" {
		t.Errorf("failure of the denied %q, of the failed %q", ToolFailure(denied), ToolFailure(failed))
	}
}
