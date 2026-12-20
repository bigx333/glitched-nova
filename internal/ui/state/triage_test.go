package state_test

import (
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type sentTriage struct {
	next state.TriageState
	done func(protocol.Thread, error)
}

type triageQueue struct {
	sent []sentTriage
}

func (q *triageQueue) send(_ string, next state.TriageState, done func(protocol.Thread, error)) {
	q.sent = append(q.sent, sentTriage{next: next, done: done})
}

// Snooze then Back to inbox before the first RPC finishes: if both fail,
// rollback must restore the last server-confirmed Open state, never the
// unconfirmed Snoozed intermediate.
func TestSaveThreadTriageNeverRestoresRejectedIntermediate(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.UpsertThread(protocol.Thread{ID: "th", Title: "Runner", Status: protocol.ThreadStatusIdle})
	q := &triageQueue{}

	until := time.Unix(2_000_000, 0)
	snoozed := state.TriageState{Disposition: protocol.DispositionSnoozed, SnoozedUntil: &until}
	open := state.TriageState{Disposition: protocol.DispositionOpen}

	st.SaveThreadTriage("th", snoozed, "Failed to snooze thread", func() string {
		return st.PushToastEffect(state.ToastInfo, state.ToastSleep, "Sleeping", "Runner")
	}, q.send)
	st.SaveThreadTriage("th", open, "Failed to reopen thread", func() string { return "" }, q.send)

	if len(q.sent) != 1 {
		t.Fatalf("sent %d saves while one was in flight, want 1", len(q.sent))
	}
	if len(st.Toasts) != 0 {
		t.Fatalf("expected earlier optimistic toast dismissed when superseded, got %+v", st.Toasts)
	}

	// First save fails -> queue flushes the second desired action without rolling back.
	q.sent[0].done(protocol.Thread{}, errors.New("snooze refused"))
	if len(q.sent) != 2 || q.sent[1].next.Disposition != protocol.DispositionOpen {
		t.Fatalf("expected queued Open flush after first failure, got %+v", q.sent)
	}

	// Second save also fails -> must restore confirmed Open (""), NOT Snoozed.
	q.sent[1].done(protocol.Thread{}, errors.New("reopen refused"))
	th, _ := st.FindThread("th")
	if th.Disposition == protocol.DispositionSnoozed || th.SnoozedUntil != nil {
		t.Fatalf("rejected overlapping triage restored snoozed state: %+v", th)
	}
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError || st.Toasts[0].Title != "Failed to reopen thread" {
		t.Fatalf("toasts = %+v, want Failed to reopen thread error", st.Toasts)
	}
}

// Overlapping triage actions serialize strictly in order so the final state
// sent to the daemon is always the user's latest choice.
func TestSaveThreadTriageSerializesInOrder(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.UpsertThread(protocol.Thread{ID: "th", Title: "Runner", Status: protocol.ThreadStatusIdle})
	q := &triageQueue{}

	until := time.Unix(2_000_000, 0)
	snoozed := state.TriageState{Disposition: protocol.DispositionSnoozed, SnoozedUntil: &until}
	settled := state.TriageState{Disposition: protocol.DispositionSettled, Settled: true}

	st.SaveThreadTriage("th", snoozed, "Failed to snooze thread", func() string { return "" }, q.send)
	st.SaveThreadTriage("th", settled, "Failed to settle thread", func() string { return "" }, q.send)

	if len(q.sent) != 1 || q.sent[0].next.Disposition != protocol.DispositionSnoozed {
		t.Fatalf("expected only first save in flight, got %+v", q.sent)
	}
	// First succeeds; second must flush next and local state stays settled.
	q.sent[0].done(protocol.Thread{ID: "th", Disposition: protocol.DispositionSnoozed, SnoozedUntil: &until}, nil)
	if len(q.sent) != 2 || q.sent[1].next.Disposition != protocol.DispositionSettled {
		t.Fatalf("expected settled flushed second, got %+v", q.sent)
	}
	th, _ := st.FindThread("th")
	if th.Disposition != protocol.DispositionSettled || !th.Settled {
		t.Fatalf("intermediate response overwrote newer local triage: %+v", th)
	}
	// Second fails -> rolls back to the server-confirmed Snoozed state from save #1.
	q.sent[1].done(protocol.Thread{}, errors.New("settle refused"))
	th, _ = st.FindThread("th")
	if th.Disposition != protocol.DispositionSnoozed || th.Settled || th.SnoozedUntil == nil || !th.SnoozedUntil.Equal(until) {
		t.Fatalf("rollback after second failure = %+v, want confirmed snoozed state", th)
	}
}
