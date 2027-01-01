package orchestrator

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The button Continue is for the turn that was cut off, not for the queue.
func TestContinueLeavesTheQueueHeld(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, false)
	if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "first"}); err != nil {
		t.Fatal(err)
	}
	r.waitTurns(1)
	var last protocol.Run
	for i := 0; i < 100 && last.Status != protocol.RunStatusCompleted; i++ {
		time.Sleep(20 * time.Millisecond)
		if runs, err := r.st.ListRuns(ctx, r.th.ID); err == nil && len(runs) > 0 {
			last = runs[len(runs)-1]
		}
	}
	if _, err := r.st.EnqueueMessage(ctx, protocol.QueuedMessage{ID: "q", ThreadID: r.th.ID, Text: "one", StartedBy: protocol.RunByUser}); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.HoldQueues(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: protocol.ContinuePrompt, AfterRun: last.ID, StartedBy: protocol.RunByUser}); err != nil {
		t.Fatal(err)
	}
	r.waitTurns(2)
	time.Sleep(300 * time.Millisecond)
	if turns, _ := r.received(); !slices.Equal(turns, []string{"first", protocol.ContinuePrompt}) {
		t.Errorf("turns = %q", turns)
	}
	if queue, err := r.st.ListQueuedMessages(ctx, r.th.ID); err != nil || len(queue) != 1 || !queue[0].Held {
		t.Errorf("queue = %+v, %v", queue, err)
	}
}

// After a restart the turn that was cut off goes on by itself, and what the user had
// queued waits until they send something. What an agent queued doesn't.
func TestRestartHoldsTheUsersQueue(t *testing.T) {
	ctx := context.Background()
	for name, resume := range map[string]func(r *cardRig, queue []protocol.QueuedMessage) error{
		"Send now": func(r *cardRig, queue []protocol.QueuedMessage) error {
			_, err := r.eng.QueueSendNow(ctx, "", r.th.ID, queue[0].ID)
			return err
		},
		"a new message": func(r *cardRig, _ []protocol.QueuedMessage) error {
			_, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "new", StartedBy: protocol.RunByUser})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCardRig(t, false, provider.MockTurnScript{WaitUntilStopped: true})
			r.start()
			for _, m := range []struct {
				text string
				by   protocol.RunStarter
			}{{"one", protocol.RunByUser}, {"from the Captain", protocol.RunByItself}, {"two", ""}} {
				if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: m.text, Delivery: "queue", StartedBy: m.by}); err != nil {
					t.Fatal(err)
				}
			}
			_ = r.eng.Shutdown(ctx)
			r.mock = provider.NewMockAdapter()
			r.eng = newCardEngine(t, r.st, r.mock)
			if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
				t.Fatal(err)
			}
			if err := r.eng.HoldQueues(ctx); err != nil {
				t.Fatal(err)
			}
			r.eng.StartEffectWorkers(ctx)

			turns := r.waitTurns(2)
			time.Sleep(300 * time.Millisecond)
			if turns, _ = r.received(); !slices.Equal(turns, []string{protocol.ContinuePrompt, "from the Captain"}) {
				t.Fatalf("turns = %q", turns)
			}
			list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID})
			queue := list.Queue
			if err != nil || len(queue) != 2 || queue[0].Text != "one" || !queue[0].Held || !queue[1].Held {
				t.Fatalf("queue = %+v, %v", queue, err)
			}
			if err := resume(r, queue); err != nil {
				t.Fatal(err)
			}
			want := []string{"one", "two"}
			if name == "a new message" {
				want = []string{"new", "one", "two"}
			}
			if turns = r.waitTurns(2 + len(want))[2:]; !slices.Equal(turns, want) {
				t.Errorf("then turns = %q, want %q", turns, want)
			}
		})
	}
}

// closeForDeletion ends an engine as the close of a sandbox does.
func closeForDeletion(e *Engine) ([]protocol.Thread, error) {
	interrupted, err := e.ShutdownForDeletion(context.Background())
	if err == nil {
		err = e.FinishDeletion(context.Background())
	}
	return interrupted, err
}

// A call that came in just before the close can still ask for work.
func TestDeletionWaitsForLateWork(t *testing.T) {
	r := newCardRig(t, false)
	if _, err := r.eng.ShutdownForDeletion(t.Context()); err != nil {
		t.Fatal(err)
	}
	var over atomic.Bool
	r.eng.workersWG.Go(func() { time.Sleep(100 * time.Millisecond); over.Store(true) })
	if err := r.eng.FinishDeletion(t.Context()); err != nil || !over.Load() {
		t.Fatalf("the close was over before the work: %v", err)
	}
}

// Pause after the drain has selected the message, just before it sends it.
func TestDeletionWaitsForQueuedSend(t *testing.T) {
	r := newCardRig(t, false)
	if _, err := r.st.EnqueueMessage(t.Context(), protocol.QueuedMessage{ID: "queued", ThreadID: r.th.ID, Text: "next", StartedBy: protocol.RunByUser}); err != nil {
		t.Fatal(err)
	}
	ready, send := make(chan bool, 1), make(chan struct{})
	r.eng.drainNextQueued(r.th.ID, "", "", 0, false, func(found bool) { ready <- found; <-send })
	if !<-ready {
		close(send)
		t.Fatal("did not select the queued message")
	}
	done := make(chan error, 1)
	go func() { _, err := closeForDeletion(r.eng); done <- err }()
	<-r.eng.closing
	select {
	case err := <-done:
		close(send)
		r.eng.threadLocks.Lock(r.th.ID)()
		t.Fatalf("close returned with a queued send still in progress: %v", err)
	case <-time.After(150 * time.Millisecond):
		close(send)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	queue, err := r.st.ListQueuedMessages(t.Context(), r.th.ID)
	if err != nil || len(queue) != 1 || queue[0].ID != "queued" {
		t.Fatalf("queue after close: %+v, %v", queue, err)
	}
}
