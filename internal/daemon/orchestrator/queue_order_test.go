package orchestrator

import (
	"context"
	"fmt"
	"sync"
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

// A steer that is sent again joins the queue without the thread's lock.
func TestQueuePlacesAreTakenOnce(t *testing.T) {
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter())
	defer eng.threadLocks.Lock(th.ID)()
	const each = 40
	var places sync.Map
	var wg sync.WaitGroup
	for name, put := range map[string]func(ctx context.Context, text string) (*protocol.QueuedMessage, error){
		"steer": func(ctx context.Context, text string) (*protocol.QueuedMessage, error) {
			qm, err := st.EnqueueMessage(ctx, protocol.QueuedMessage{ThreadID: th.ID, Text: text})
			return &qm, err
		},
		"message": func(ctx context.Context, text string) (*protocol.QueuedMessage, error) {
			res, err := eng.enqueueMessageLocked(ctx, "", th, protocol.MessageSendParams{ThreadID: th.ID, Text: text})
			return res.Queued, err
		},
		"notification": func(ctx context.Context, text string) (*protocol.QueuedMessage, error) {
			res, err := eng.enqueueNotificationLocked(ctx, th, text, nil, queuedMessageModeNotification)
			return res.Queued, err
		},
	} {
		wg.Go(func() {
			for i := range each {
				qm, err := put(t.Context(), fmt.Sprint(name, i))
				if err != nil {
					t.Error(err)
					return
				}
				if other, taken := places.LoadOrStore(qm.Position, qm.Text); taken {
					t.Errorf("%s and %s both got place %d", other, qm.Text, qm.Position)
				}
			}
		})
	}
	wg.Wait()
	queue, err := st.ListQueuedMessages(t.Context(), th.ID)
	if err != nil || len(queue) != 3*each {
		t.Fatalf("%d messages, %v", len(queue), err)
	}
	for i, qm := range queue {
		if said, _ := places.Load(qm.Position); qm.Position != i || said != qm.Text {
			t.Errorf("%s is at %d, message %d; %v was told that place", qm.Text, qm.Position, i, said)
		}
	}
}
