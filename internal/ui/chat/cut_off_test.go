package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type continueHub struct {
	state.BaseBackend
	sent []protocol.MessageSendParams
	err  error
}

func (h *continueHub) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	h.sent = append(h.sent, p)
	return protocol.MessageSendResult{}, h.err
}

func TestCutOffNotice(t *testing.T) {
	h := &continueHub{}
	st := state.NewAppState(h)
	st.Connection = state.ConnConnected
	th := protocol.Thread{ID: tid, Status: protocol.ThreadStatusIdle, LastRunStatus: protocol.RunStatusAborted, LastRunCutOff: "r1", PermissionMode: protocol.PermissionSupervised}
	show := func(th protocol.Thread) {
		st.ShowThreads([]protocol.Thread{th})
		st.Touch(state.DomainThreads)
	}
	show(th)
	const text = "The hub restarted while the agent was working."
	tt := ui.NewTester(func() {
		ui.Text("chat")
		CutOffNotice(st, tid, func(s string, button bool) {
			ui.Text(s)
			if button {
				ui.Text(Continue)
			}
		})
	}, 400, 100)
	defer tt.Close()
	shows := func(want bool, when string) {
		t.Helper()
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
		if tt.HasText(text) != want {
			t.Errorf("%s: the notice shows: %v, want %v", when, !want, want)
		}
	}
	shows(true, "after the restart")
	if len(h.sent) != 0 {
		t.Fatalf("it went on by itself: %+v", h.sent)
	}

	never := th
	never.LastRunUnsent = true
	show(never)
	shows(false, "before the agent had it")
	if !tt.HasText("The hub restarted before the agent could begin.") || !tt.HasText(Continue) {
		t.Error("the notice doesn't say that the agent hadn't begun")
	}
	show(th)

	for name, change := range map[string]func(*protocol.Thread){
		"stopped by the user": func(th *protocol.Thread) { th.LastRunCutOff = "" },
		"at work again":       func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r" },
		"done since":          func(th *protocol.Thread) { th.LastRunStatus = protocol.RunStatusCompleted },
		"with a card":         func(th *protocol.Thread) { th.Status = protocol.ThreadStatusWaiting },
		"archived":            func(th *protocol.Thread) { th.Archived = true },
	} {
		other := th
		change(&other)
		show(other)
		shows(false, name)
	}
	soon := th
	soon.LastRunCutOff, soon.ContinuesSoon = "", true
	show(soon)
	shows(true, "about to go on")
	if !tt.HasText(text+" This chat continues soon.") || tt.HasText(Continue) {
		t.Errorf("about to go on: %q", tt.Texts())
	}
	soon.LastRunStatus, soon.ContinuesSoon = protocol.RunStatusRunning, false
	show(soon)
	shows(false, "gone on")
	show(th)
	shows(true, "left to the user")
	if !tt.HasText(Continue) {
		t.Error("the user can't have it go on")
	}

	run := func(_ time.Duration, call func(context.Context) error, then func(error)) {
		then(call(context.Background()))
	}
	h.err = errors.New("offline")
	ContinueCutOff(st, run, tid)
	if len(st.Toasts) != 1 || len(h.sent) != 1 {
		t.Fatalf("refused: toasts %+v, sent %+v", st.Toasts, h.sent)
	}
	shows(true, "refused")
	h.err = nil
	ContinueCutOff(st, run, tid)
	if len(h.sent) != 2 || h.sent[1].ThreadID != tid || h.sent[1].Text == "" || h.sent[1].PermissionMode != "" {
		t.Errorf("sent %+v", h.sent)
	}
	if id := protocol.ContinueID("r1"); h.sent[0].CommandID != id || h.sent[1].CommandID != id {
		t.Errorf("the hub can't tell that these are the same: %q, %q", h.sent[0].CommandID, h.sent[1].CommandID)
	}
	shows(false, "sent, but waiting in the queue")
	ContinueCutOff(st, run, tid)
	if len(h.sent) != 2 {
		t.Error("it was sent once more")
	}
}

func TestStoppedLabel(t *testing.T) {
	for want, m := range map[string]protocol.Message{
		"":                     {Status: "complete"},
		"Stopped":              {Status: "aborted"},
		"Cut off by a restart": {Status: "aborted", CutOff: true},
	} {
		if got := StoppedLabel(m); got != want {
			t.Errorf("%+v: %q, want %q", m, got, want)
		}
	}
}
