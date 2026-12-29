package state

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func (b *lossyBackend) Call(context.Context, string, any, any) error { return b.err }

func TestMessageThatWaitsForTheMachine(t *testing.T) {
	waits := protocol.QueuedMessage{ID: "c1", ThreadID: "th", Text: "hello", Mode: protocol.QueuedMessageModeWaiting, CreatedAt: time.Now()}
	be := &lossyBackend{res: protocol.MessageSendResult{Queued: &waits}}
	st := NewAppState(be)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle, HostID: "unknown-box"})
	if got := st.MessageTimeout("th", time.Second); got != BoatWakeTimeout {
		t.Errorf("a machine not known yet gets %v", got)
	}
	st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "hello"}, nil, false, true)
	if th, _ := st.FindThread("th"); th.Status != protocol.ThreadStatusIdle {
		t.Errorf("the thread shows %q while the message waits", th.Status)
	}
	if len(st.WaitingMessages("th")) != 1 || len(st.QueuedFollowUps("th")) != 0 || len(st.ActiveMessages["th"]) != 0 || len(st.UnsentMessages["th"]) != 0 {
		t.Fatalf("queue %+v, chat %+v, unsent %+v", st.QueuedMessages["th"], st.ActiveMessages["th"], st.UnsentMessages["th"])
	}

	st.QueuedMessages["th"][0].Error = "out of credits"
	be.err = errors.New("no connection")
	st.RetryWaiting("th", "c1")
	if title, reason := WaitingTitle(st.WaitingMessages("th")); title != "Not delivered (1)" || reason != "out of credits" || len(st.Toasts) == 0 {
		t.Errorf("after a failed retry: %q, %q", title, reason)
	}
	be.err = nil
	st.RetryWaiting("th", "c1")
	if title, reason := WaitingTitle(st.WaitingMessages("th")); title != "Waiting for the machine to wake (1)" || reason != "" {
		t.Errorf("after a retry: %q, %q", title, reason)
	}
}
