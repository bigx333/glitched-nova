package thread

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Answering a Captain's card in the app clears needs-you on the Captain
// list copy the sidebar row renders, not only on the thread list copy.
func TestResolveRuntimeRequestClearsEveryThreadCopy(t *testing.T) {
	st := state.NewAppState(nil)
	capThread := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Status: protocol.ThreadStatusWaiting, NeedsAttention: true}
	st.Threads = []protocol.Thread{capThread}
	st.Captains = []protocol.Thread{capThread}
	st.ActiveRequests["cap"] = []protocol.RuntimeRequest{{ID: "r1", ThreadID: "cap", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending}}

	resolveRuntimeRequest(st, "cap", "r1", protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{})

	for name, th := range map[string]protocol.Thread{"threads": st.Threads[0], "captains": st.Captains[0]} {
		if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting {
			t.Fatalf("%s copy still needs you: %+v", name, th)
		}
	}
}
