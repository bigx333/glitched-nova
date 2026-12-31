package state_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type planBackend struct {
	heldBackend
	answered chan protocol.RuntimeRequestResolution
}

func (b *planBackend) ResolveRequest(_ context.Context, p protocol.RequestResolveParams) error {
	b.answered <- p.Resolution
	return nil
}

// Someone who lowers the access and carries out the plan right away counts on
// the lower one. If the hub refuses it, the plan still waits.
func TestAPlanWaitsIfTheAccessWasRefused(t *testing.T) {
	for _, refused := range []error{nil, errors.New("no")} {
		be := &planBackend{heldBackend{asked: make(chan protocol.ThreadUpdateParams, 1), answer: make(chan error)}, make(chan protocol.RuntimeRequestResolution, 2)}
		st := state.NewAppState(be)
		applied := make(chan func(), 3)
		st.SetAsyncDispatchForTest(func(fn func()) { applied <- fn })
		st.UpsertThread(protocol.Thread{ID: "t", PermissionMode: protocol.PermissionPlan})
		req := protocol.RuntimeRequest{ID: "r", ThreadID: "t", ToolName: protocol.ToolExitPlan, Description: "Do it", RawInput: true, Status: protocol.RequestStatusPending}
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{req}
		ask := protocol.PermissionSupervised
		st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &ask}, func(func(*protocol.Thread)) {})
		st.AnswerPlan(req, "")
		if len(be.answered) != 0 || len(st.PendingRequestsFor("t")) != 1 {
			t.Fatal("the answer didn't wait for the access")
		}
		<-be.asked
		be.answer <- refused
		(<-applied)()
		if refused != nil {
			if len(st.PendingRequestsFor("t")) != 1 {
				t.Error("the plan was answered though the access was refused")
			}
			continue
		}
		if got := <-be.answered; got.Decision != "allow" {
			t.Errorf("answer = %+v", got)
		}
	}
}

// The card stays while the access is on its way, so it can be pressed again.
func TestAPlanPressedTwiceIsAnsweredOnce(t *testing.T) {
	be := &planBackend{heldBackend{asked: make(chan protocol.ThreadUpdateParams, 1), answer: make(chan error)}, make(chan protocol.RuntimeRequestResolution, 2)}
	st := state.NewAppState(be)
	applied := make(chan func(), 3)
	st.SetAsyncDispatchForTest(func(fn func()) { applied <- fn })
	st.UpsertThread(protocol.Thread{ID: "t", PermissionMode: protocol.PermissionPlan})
	req := protocol.RuntimeRequest{ID: "r", ThreadID: "t", ToolName: protocol.ToolExitPlan, Description: "Do it", RawInput: true, Status: protocol.RequestStatusPending}
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{req}
	ask := protocol.PermissionSupervised
	st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &ask}, func(func(*protocol.Thread)) {})
	st.AnswerPlan(req, "Skip 1")
	st.AnswerPlan(req, "Skip 1")
	<-be.asked
	be.answer <- nil
	(<-applied)()
	if got := <-be.answered; got.Note != "Skip 1" {
		t.Errorf("answer = %+v", got)
	}
	select {
	case got := <-be.answered:
		t.Errorf("a second answer: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
}
