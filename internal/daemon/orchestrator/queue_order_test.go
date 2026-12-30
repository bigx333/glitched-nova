package orchestrator

import (
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// Some of the queue has gone by the time a message or a notification joins it.
func TestQueueKeepsItsOrder(t *testing.T) {
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter())
	ctx := t.Context()
	defer eng.threadLocks.Lock(th.ID)()
	put := func(text string) {
		t.Helper()
		if _, err := eng.enqueueMessageLocked(ctx, "", th, protocol.MessageSendParams{ThreadID: th.ID, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(want string) {
		t.Helper()
		queue, err := st.ListQueuedMessages(ctx, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, qm := range queue {
			got += qm.Text
		}
		if got != want {
			t.Fatalf("the queue is %s, want %s", got, want)
		}
	}
	for _, text := range []string{"1", "2", "3", "4", "5"} {
		put(text)
	}
	for range 3 {
		if _, err := st.DequeueNextMessage(ctx, th.ID); err != nil {
			t.Fatal(err)
		}
	}
	put("6")
	want("456")
	if _, err := eng.enqueueNotificationLocked(ctx, th, "7", nil, queuedMessageModeNotification); err != nil {
		t.Fatal(err)
	}
	want("4567")
}
