package mobile

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// refusingPhoneHub refuses changes of threads and to send queued messages.
type refusingPhoneHub struct {
	*mockMobileBackend
	queue []protocol.QueuedMessage
}

func (h *refusingPhoneHub) UpdateThread(context.Context, protocol.ThreadUpdateParams) (protocol.Thread, error) {
	return protocol.Thread{}, errors.New("no such worktree")
}

func (h *refusingPhoneHub) Call(ctx context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodMessageQueueNow:
		return errors.New("the queue is locked")
	case protocol.MethodMessageQueueList:
		return copyJSON(protocol.MessageQueueListResult{Items: h.queue}, result)
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func hasToast(st *state.AppState, title string) bool {
	return slices.ContainsFunc(st.Toasts, func(t state.Toast) bool { return t.Title == title && t.Body != "" })
}

func TestPhoneQueueActions(t *testing.T) {
	be, st, _, tt := busyPhone(t, true, "")
	for _, id := range []string{"one", "two", "three", "four"} {
		st.QueuedMessages["th-1"] = append(st.QueuedMessages["th-1"], protocol.QueuedMessage{ID: id, ThreadID: "th-1", Text: id + " of the messages that wait, too long for its row"})
	}
	st.Touch(state.DomainMessages, state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	ids := func() (out []string) {
		for _, q := range st.QueuedMessages["th-1"] {
			out = append(out, q.ID)
		}
		return out
	}
	const rest = " of the messages that wait, too long for its row"
	send, cancel := findRect(t, tt, "Send now: one"+rest), findRect(t, tt, "Cancel queued message: one"+rest)
	for _, r := range []ui.Rect{send, cancel} {
		if r.W < HitMin || r.H < HitMin || r.X+r.W > 320 {
			t.Errorf("a button at %+v is small or clipped", r)
		}
	}
	if send.X+send.W > cancel.X+0.5 {
		t.Errorf("the buttons overlap: %+v, %+v", send, cancel)
	}

	tapByLabel(t, tt, "Cancel queued message: two"+rest)
	advanceFrames(tt, 200*time.Millisecond)
	tapByLabel(t, tt, "Send now: one"+rest)
	advanceFrames(tt, 200*time.Millisecond)
	if got := ids(); !slices.Equal(got, []string{"three", "four"}) {
		t.Errorf("queue %v", got)
	}
	if m := st.ActiveMessages["th-1"]; len(m) != 1 || m[0].Text != "one"+rest {
		t.Errorf("the message sent now is not in the chat: %+v", m)
	}
	var calls []string
	for _, c := range be.rpcCalls {
		if p, ok := c.Params.(protocol.MessageQueueItemParams); ok {
			calls = append(calls, c.Method+" "+p.ItemID)
		}
	}
	if want := []string{protocol.MethodMessageQueueCancel + " two", protocol.MethodMessageQueueNow + " one"}; !slices.Equal(calls, want) {
		t.Errorf("calls %v, want %v", calls, want)
	}

	// One the hub refuses to send is back in the queue, and says so.
	st.Backend = &refusingPhoneHub{be, slices.Clone(st.QueuedMessages["th-1"])}
	tapByLabel(t, tt, "Send now: four"+rest)
	advanceFrames(tt, 200*time.Millisecond)
	if got := ids(); !slices.Equal(got, []string{"three", "four"}) || !hasToast(st, "Could not send queued message") || len(st.ActiveMessages["th-1"]) != 1 {
		t.Errorf("queue %v, toasts %+v", got, st.Toasts)
	}
}

func TestPhoneProjectChangeTheHubRefuses(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	st.Backend = &refusingPhoneHub{mockMobileBackend: be}
	st.Threads[0].ProjectID = "proj-1"
	st.Projects = append(st.Projects, protocol.Project{ID: "proj-2", Name: "other", RootPath: "/srv/other"})
	sh.openThread(st, "th-1")
	advanceFrames(tt, 200*time.Millisecond)
	tapByLabel(t, tt, "Project and host Prod VPS · capy-swarm")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "other, /srv/other")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "New worktree")
	advanceFrames(tt, 600*time.Millisecond)
	if st.Threads[0].ProjectID != "proj-1" || sh.DraftProjectID != "proj-1" || !hasToast(st, "Failed to move thread") {
		t.Errorf("project %q, draft %q, toasts %+v", st.Threads[0].ProjectID, sh.DraftProjectID, st.Toasts)
	}
	findRect(t, tt, "Project and host Prod VPS · capy-swarm")
}

// The hub keeps managed subagents where they are, so there is nothing to pick.
func TestPhoneSubagentPlacementIsFixed(t *testing.T) {
	_, st, sh, tt := busyPhone(t, true, "")
	th := st.Threads[0]
	th.Kind, th.ProjectID, th.Subagent = protocol.ThreadKindSubagent, "proj-1", &protocol.SubagentSummary{}
	st.Threads, st.Subagents = nil, []protocol.Thread{th}
	sh.openThread(st, "th-1")
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 200*time.Millisecond)
	if tt.HasExactText("Change") {
		t.Error("the composer offers to change what can't be")
	}
	tapByLabel(t, tt, "Project and host Prod VPS · capy-swarm")
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.HasText("they can't be changed here") || !tt.HasExactText("capy-swarm") || tt.HasText("Scratch workspace") || tt.HasExactText("Browse") {
		t.Errorf("texts=%q", tt.Texts())
	}

	st.Subagents[0].HostID = "gone"
	st.MachineDeleted("gone", "blue-box")
	advanceFrames(tt, 200*time.Millisecond)
	if !tt.HasExactText("blue-box") || !tt.HasExactText("Host · Machine deleted") {
		t.Errorf("on a deleted machine: texts=%q", tt.Texts())
	}
}

func TestPhoneMessageWaitsForTheMachine(t *testing.T) {
	be, st, _, tt := busyPhone(t, true, "")
	set := func(reason string) {
		st.QueuedMessages["th-1"] = []protocol.QueuedMessage{{ID: "w", ThreadID: "th-1", Text: "hello", Mode: protocol.QueuedMessageModeWaiting, Error: reason}}
		st.Touch(state.DomainMessages, state.DomainData)
		advanceFrames(tt, 200*time.Millisecond)
	}
	set("")
	if !tt.HasText("Waiting for the machine to wake (1)") || tt.HasText("Queued for after this turn (1)") || tt.HasText("Send now") {
		t.Errorf("texts %q", tt.Texts())
	}
	findRect(t, tt, "Cancel message: hello")

	at := time.Now().Add(2 * time.Hour)
	st.QueuedMessages["th-1"][0].Reason = "boat.dev allows no more starts until " + protocol.UTCMinute(at) + ". Nova tries again then."
	st.Touch(state.DomainMessages, state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	if !tt.HasText("Waiting for the machine to wake (1)") || !tt.HasText("no more starts until "+state.LocalTimes(protocol.UTCMinute(at))+". Nova tries again then.") {
		t.Errorf("held: %q", tt.Texts())
	}
	findRect(t, tt, "Cancel message: hello")

	const reason = "Boat could not resume the machine, because the account has no credits left for this month"
	set(reason)
	if !tt.HasText("Not delivered (1)") || !tt.HasText(reason) {
		t.Errorf("texts %q", tt.Texts())
	}
	retry, discard := findRect(t, tt, "Retry: hello"), findRect(t, tt, "Discard: hello")
	if retry.X+retry.W > discard.X+0.5 || discard.X+discard.W > 320 {
		t.Errorf("Retry at %+v, Discard at %+v", retry, discard)
	}
	tapByLabel(t, tt, "Retry: hello")
	advanceFrames(tt, 200*time.Millisecond)
	if !tt.HasText("Waiting for the machine to wake (1)") {
		t.Errorf("after Retry: %q", tt.Texts())
	}
	tapByLabel(t, tt, "Cancel message: hello")
	advanceFrames(tt, 200*time.Millisecond)
	if n := len(be.rpcCalls); len(st.QueuedMessages["th-1"]) != 0 || n < 2 || be.rpcCalls[n-2].Method != protocol.MethodMessageQueueNow || be.rpcCalls[n-1].Method != protocol.MethodMessageQueueCancel {
		t.Errorf("queue %+v, calls %+v", st.QueuedMessages["th-1"], be.rpcCalls)
	}
}
