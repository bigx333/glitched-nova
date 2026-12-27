package thread

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// acceptingBackend is a hub that takes every answer.
type acceptingBackend struct{ state.BaseBackend }

func (acceptingBackend) ResolveRequest(context.Context, protocol.RequestResolveParams) error {
	return nil
}

// Answering a Captain's card in the app clears needs-you on the Captain
// list copy the sidebar row renders, not only on the thread list copy.
func TestResolveRuntimeRequestClearsEveryThreadCopy(t *testing.T) {
	st := state.NewAppState(acceptingBackend{})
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

// A reconnect snapshot fetched before an in-app answer (and applied later
// than the 5s resurrect guard) must not bring the card back.
func TestInAppAnswerOutranksAnOlderPendingSnapshot(t *testing.T) {
	st := state.NewAppState(acceptingBackend{})
	st.Threads = []protocol.Thread{{ID: "t", Status: protocol.ThreadStatusWaiting, NeedsAttention: true}}
	pending := protocol.RuntimeRequest{ID: "r1", ThreadID: "t", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending}
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{pending}

	token := st.RequestsSeq() // hydrate fetches request.list here
	resolveRuntimeRequest(st, "t", "r1", protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{})
	aged := time.Now().Add(-10 * time.Second) // the snapshot lands well after the answer
	st.ActiveRequests["t"][0].ResolvedAt = &aged

	st.ApplyPendingRequestSnapshot([]protocol.RuntimeRequest{pending}, nil, token, st.NextRequestSnapshotGen())
	if n := len(st.PendingRequestsFor("t")); n != 0 {
		t.Fatalf("older snapshot resurrected the answered card: pending=%d", n)
	}
}
