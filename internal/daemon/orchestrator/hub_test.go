package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestHubSubscribeAfterCloseNoDoubleClosePanic(t *testing.T) {
	evHub := NewEventPubSub(10 * time.Millisecond)
	evHub.Close()

	sub1 := evHub.Subscribe(EventFilter{})
	select {
	case _, ok := <-sub1.Events():
		if ok {
			t.Fatal("expected EventPubSub.Subscribe channel to be closed immediately on closed hub")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for closed EventPubSub.Subscribe channel")
	}
	sub1.Close()
	sub1.Close()

	sub2, err := evHub.SubscribeBeforeSnapshot(context.Background(), EventFilter{}, func(context.Context) (int64, []protocol.RealtimeEvent, error) {
		return 0, nil, nil
	})
	if err != nil {
		t.Fatalf("SubscribeBeforeSnapshot on closed hub: %v", err)
	}
	select {
	case _, ok := <-sub2.Events():
		if ok {
			t.Fatal("expected SubscribeBeforeSnapshot channel to be closed immediately on closed hub")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for closed SubscribeBeforeSnapshot channel")
	}
	sub2.Close()
	sub2.Close()

	cmdHub := NewCommandOutputHub()
	cmdHub.Close()

	cmdSub := cmdHub.Subscribe("thread-1", "item-1")
	select {
	case _, ok := <-cmdSub.Events():
		if ok {
			t.Fatal("expected CommandOutputHub.Subscribe channel to be closed immediately on closed hub")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for closed CommandOutputHub.Subscribe channel")
	}
	cmdSub.Close()
	cmdSub.Close()

	// Allow any erroneously launched coalescer/pump goroutine to run and surface panics.
	time.Sleep(25 * time.Millisecond)
}
