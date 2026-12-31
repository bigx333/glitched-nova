package orchestrator

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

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
