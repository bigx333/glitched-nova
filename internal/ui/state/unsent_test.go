package state

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type lossyBackend struct {
	BaseBackend
	sent []protocol.MessageSendParams
	res  protocol.MessageSendResult
	err  error
}

func (b *lossyBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.sent = append(b.sent, p)
	return b.res, b.err
}

func TestUnsentMessageKeepsItsCommandID(t *testing.T) {
	be := &lossyBackend{err: context.DeadlineExceeded}
	st := NewAppState(be)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	atts := []protocol.Attachment{{ID: "a1"}}
	st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "one", AttachmentIDs: []string{"a1"}}, atts, false, true)
	st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "one"}, nil, false, true)
	unsent := st.UnsentMessages["th"]
	if len(unsent) != 2 || unsent[0].CommandID == "" || unsent[0].CommandID == unsent[1].CommandID || !unsent[0].MayHaveArrived {
		t.Fatalf("unsent %+v", unsent)
	}

	// The hub had it all the same, and its turn has ended since.
	done := time.Now()
	be.err, be.res = nil, protocol.MessageSendResult{
		Message: &protocol.Message{ID: "m1", ThreadID: "th", Role: protocol.RoleUser, Text: "one"},
		Run:     &protocol.Run{ID: "r1", Status: protocol.RunStatusCompleted, CompletedAt: &done},
	}
	msg, ok := st.TakeUnsentMessage("th", unsent[0].CommandID)
	if !ok || len(st.UnsentMessages["th"]) != 1 {
		t.Fatalf("took %+v %v, left %+v", msg, ok, st.UnsentMessages["th"])
	}
	if _, twice := st.TakeUnsentMessage("th", msg.CommandID); twice {
		t.Fatal("a message was taken twice")
	}
	st.PostMessage(protocol.MessageSendParams{CommandID: msg.CommandID, ThreadID: "th", Text: msg.Text, AttachmentIDs: msg.AttachmentIDs()}, msg.Attachments, false, true)
	if last := be.sent[2]; last.CommandID != be.sent[0].CommandID || len(last.AttachmentIDs) != 1 {
		t.Errorf("sent again as %+v, first as %+v", last, be.sent[0])
	}
	if th, _ := st.FindThread("th"); th.Status != protocol.ThreadStatusIdle {
		t.Errorf("the thread shows %q for a turn that is over", th.Status)
	}
}

// A message without an answer may have arrived, also when the hub refuses it, or
// can't be reached, the next time.
func TestUnsentMessageStaysOneThatMayHaveArrived(t *testing.T) {
	be := &lossyBackend{err: context.DeadlineExceeded}
	st := NewAppState(be)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	atts := []protocol.Attachment{{ID: "a1"}}
	st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "one", AttachmentIDs: []string{"a1"}}, atts, false, true)
	id := be.sent[0].CommandID
	for _, err := range []error{protocol.NewRPCError(protocol.ErrCodeNotFound, "no such thread", false), ErrBackendUnavailable} {
		be.err, st.Toasts = err, nil
		if !st.SendUnsentAgain(protocol.MessageSendParams{ThreadID: "th"}, id, false) {
			t.Fatal("the message is gone")
		}
		unsent := st.Unsent("th")
		if len(unsent) != 1 || !unsent[0].MayHaveArrived || unsent[0].CommandID != id || unsent[0].Text != "one" || len(unsent[0].Attachments) != 1 {
			t.Errorf("%v: unsent %+v", err, unsent)
		}
		if len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Body, protocol.MayHaveArrived) {
			t.Errorf("%v: toasts %+v", err, st.Toasts)
		}
		if last := be.sent[len(be.sent)-1]; last.CommandID != id || last.Text != "one" || len(last.AttachmentIDs) != 1 {
			t.Errorf("%v: sent %+v", err, last)
		}
	}
	if st.SendUnsentAgain(protocol.MessageSendParams{ThreadID: "th"}, "another", false) || len(be.sent) != 3 {
		t.Error("sent a message that isn't there")
	}
}

func TestOnlyMessagesThatTheHubTookAreHeardOf(t *testing.T) {
	be := &lossyBackend{err: context.DeadlineExceeded}
	st := NewAppState(be)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	taken := 0
	st.OnMessageAccepted = func() { taken++ }
	st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "one"}, nil, false, true)
	if taken != 0 {
		t.Fatal("heard of a message that didn't arrive")
	}
	be.err = nil
	st.PostMessage(protocol.MessageSendParams{CommandID: st.UnsentMessages["th"][0].CommandID, ThreadID: "th", Text: "one"}, nil, false, true)
	if taken != 1 {
		t.Fatalf("heard of %d messages after sending again, want 1", taken)
	}
}

// A queued message canceled elsewhere after its answer was lost isn't shown
// again when the hub says that it had it.
func TestUnsentMessageCanceledElsewhere(t *testing.T) {
	st := NewAppState(&lossyBackend{})
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	for _, running := range []bool{false, true} {
		st.PostMessage(protocol.MessageSendParams{CommandID: "c1", ThreadID: "th", Text: "later", Delivery: "queue"}, nil, running, true)
		if len(st.ActiveMessages["th"]) != 0 || len(st.QueuedMessages["th"]) != 0 {
			t.Errorf("running %v: the chat has %+v, the queue %+v", running, st.ActiveMessages["th"], st.QueuedMessages["th"])
		}
	}
}

func TestSendMayHaveArrived(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{ErrBackendUnavailable, false},
		{protocol.NewRPCError(protocol.ErrCodeInternal, "disk full", false), false},
		{protocol.NewRPCError(protocol.ErrCodeInternal, "connection lost. "+protocol.MayHaveArrived, false), true},
		{context.DeadlineExceeded, true},
		{errors.New("connection lost"), true},
	} {
		if got := SendMayHaveArrived(tc.err); got != tc.want {
			t.Errorf("%v: %v, want %v", tc.err, got, tc.want)
		}
	}
}
