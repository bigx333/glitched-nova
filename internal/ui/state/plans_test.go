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

type refusingPlanBackend struct {
	planBackend
	params chan protocol.RequestResolveParams
	err    error
}

func (b *refusingPlanBackend) ResolveRequest(_ context.Context, p protocol.RequestResolveParams) error {
	b.params <- p
	return b.err
}

func planHosts(caps ...string) []protocol.Host {
	return []protocol.Host{
		{ID: "hub", IsLocal: true, Capabilities: []string{protocol.CapabilityPlanAccess}},
		{ID: "vm", Capabilities: caps},
	}
}

func waitingPlan(st *state.AppState, th protocol.Thread) protocol.RuntimeRequest {
	st.UpsertThread(th)
	req := protocol.RuntimeRequest{ID: "r", ThreadID: th.ID, Kind: protocol.RequestKindPermission, ToolName: protocol.ToolExitPlan, Description: "Do it", RawInput: true, Status: protocol.RequestStatusPending}
	st.ActiveRequests[th.ID] = []protocol.RuntimeRequest{req}
	return req
}

// A card names an access only if the hub and the machine take it with the
// answer, and starts with what the thread would get.
func TestWhichAccessAPlanNames(t *testing.T) {
	const none, plan, ask, edits, full = protocol.PermissionMode(""), protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	knows := protocol.CapabilityPlanAccess
	for name, c := range map[string]struct {
		thread  protocol.Thread
		hosts   []protocol.Host
		problem string
		edits   string // the problem of that access
		pick    protocol.PermissionMode
		want    protocol.PermissionMode
	}{
		"before plan mode":           {thread: protocol.Thread{PermissionMode: plan, AccessAfterPlan: edits}, hosts: planHosts(), want: edits},
		"changed while it waits":     {thread: protocol.Thread{PermissionMode: ask}, hosts: planHosts(), want: ask},
		"picked":                     {thread: protocol.Thread{PermissionMode: plan, AccessAfterPlan: full}, hosts: planHosts(), pick: ask, want: ask},
		"full, which it can't have":  {thread: protocol.Thread{PermissionMode: full}, hosts: planHosts(), problem: "no", want: edits},
		"raised while it runs":       {thread: protocol.Thread{PermissionMode: full}, hosts: planHosts(), problem: "no", edits: "no", want: ask},
		"edits, which it can't have": {thread: protocol.Thread{PermissionMode: ask}, hosts: planHosts(), edits: "no", pick: edits, want: ask},
		"on another machine":         {thread: protocol.Thread{HostID: "vm", PermissionMode: plan, AccessAfterPlan: ask}, hosts: planHosts(knows), want: ask},
		"on an older machine":        {thread: protocol.Thread{HostID: "vm", PermissionMode: ask}, hosts: planHosts("git"), pick: full, want: none},
		"an older hub":               {thread: protocol.Thread{HostID: "vm", PermissionMode: ask}, hosts: []protocol.Host{{ID: "hub", IsLocal: true}, {ID: "vm", Capabilities: []string{knows}}}, want: none},
		"machines aren't known":      {thread: protocol.Thread{PermissionMode: ask}, want: none},
		"what follows isn't known":   {thread: protocol.Thread{PermissionMode: plan}, hosts: planHosts(), want: none},
	} {
		st := state.NewAppState(nil)
		st.Hosts = c.hosts
		c.thread.ID = "t"
		req := waitingPlan(st, c.thread)
		req.FullAccessProblem, req.AutoEditProblem = c.problem, c.edits
		if c.pick != "" {
			st.PickPlanAccess(req, c.pick)
		}
		if got, ok := st.PlanAccess(req); ok != (c.want != "") || ok && got != c.want {
			t.Errorf("%s: %q, %v, want %q", name, got, ok, c.want)
		}
	}
}

// The yes takes along what the card shows, whether or not a change of the
// thread's own access succeeds. That change can't come after it.
func TestAPlanIsSentWithItsAccess(t *testing.T) {
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for _, refused := range []error{nil, errors.New("no")} {
		be := &refusingPlanBackend{planBackend: planBackend{heldBackend: heldBackend{asked: make(chan protocol.ThreadUpdateParams, 1), answer: make(chan error)}}, params: make(chan protocol.RequestResolveParams, 2)}
		st := state.NewAppState(be)
		st.Hosts = planHosts()
		applied := make(chan func(), 4)
		st.SetAsyncDispatchForTest(func(fn func()) { applied <- fn })
		req := waitingPlan(st, protocol.Thread{ID: "t", PermissionMode: plan, AccessAfterPlan: ask})
		mode := full
		st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &mode}, func(func(*protocol.Thread)) {})
		st.PickPlanAccess(req, ask)
		st.AnswerPlan(req, "")
		st.AnswerPlan(req, " ")
		if len(be.params) != 0 {
			t.Fatal("the yes went before the change of the thread")
		}
		<-be.asked
		be.answer <- refused
		(<-applied)()
		if got := <-be.params; got.Resolution.Decision != "allow" || got.Resolution.Access != ask {
			t.Errorf("answer = %+v", got)
		}
		select {
		case got := <-be.params:
			t.Errorf("a second answer: %+v", got)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// If the hub refuses the access, the card is back and says why, until another is
// picked.
func TestAPlanSaysWhyItsAccessWasRefused(t *testing.T) {
	why := protocol.NewRPCError(protocol.ErrCodePrecondition, "Not in the middle of its work.", false)
	be := &refusingPlanBackend{params: make(chan protocol.RequestResolveParams, 1), err: why}
	st := state.NewAppState(be)
	st.Hosts = planHosts()
	req := waitingPlan(st, protocol.Thread{ID: "t", PermissionMode: protocol.PermissionFullAccess})
	st.AnswerPlan(req, "") // Without a window it waits for the hub.
	if len(be.params) != 1 || len(st.PendingRequestsFor("t")) != 1 || st.PlanProblem(req).Peek() != why.Message || len(st.Toasts) != 0 {
		t.Errorf("the card says %q, toasts %+v", st.PlanProblem(req).Peek(), st.Toasts)
	}
	st.PickPlanAccess(req, protocol.PermissionAutoEdit)
	if st.PlanProblem(req).Peek() != "" {
		t.Error("the reason stays with another access")
	}
}
