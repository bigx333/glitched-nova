package state_test

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestOnlyCrewThatMerelyFinishedIsQuiet(t *testing.T) {
	st := state.NewAppState(nil)
	st.Captains = []protocol.Thread{{ID: "cap", Kind: protocol.ThreadKindCaptain}}
	st.Threads = []protocol.Thread{{ID: "own"}, {ID: "crew", CaptainID: "cap"}}
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "listed", Kind: protocol.ThreadKindSubagent}}}
	for id, quiet := range map[string]bool{"own": false, "cap": false, "crew": true, "listed": true, "unknown": false} {
		if got := st.QuietRunEnd(id, protocol.RunEndDelta{Status: protocol.RunStatusCompleted}); got != quiet {
			t.Errorf("%s finished: quiet %v, want %v", id, got, quiet)
		}
		if st.QuietRunEnd(id, protocol.RunEndDelta{Status: protocol.RunStatusFailed}) {
			t.Errorf("%s failed: quiet", id)
		}
	}
}
