package timeline

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestADeniedToolDidNotFail(t *testing.T) {
	denied := protocol.TurnItem{Phase: protocol.TurnPhaseFailed, Error: protocol.DeniedByUser}
	failed := protocol.TurnItem{Phase: protocol.TurnPhaseFailed, Error: "no such file"}
	if got, want := Stats([]protocol.TurnItem{denied, failed}).Label(), "Used 2 tools · 1 failed · 1 denied"; got != want {
		t.Errorf("label %q, want %q", got, want)
	}
	denied.Error = protocol.DeniedWithReason + "\n\nUse make instead"
	if !Denied(denied) {
		t.Error("a denial with a reason counts as a failure")
	}
	if ToolFailure(denied) != "" || ToolFailure(failed) == "" {
		t.Errorf("failure of the denied %q, of the failed %q", ToolFailure(denied), ToolFailure(failed))
	}
}
