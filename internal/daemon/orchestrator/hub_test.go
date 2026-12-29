package orchestrator

import (
	"context"
	"errors"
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

// A subscriber that falls too far behind gets everything up to the first event
// it missed, and is then told to reload.
func TestSubscriberFarBehindIsToldToReload(t *testing.T) {
	hub := NewEventPubSub(time.Millisecond)
	defer hub.Close()
	slow := hub.Subscribe(EventFilter{})
	defer slow.Close()

	const sent = 4 * defaultSubBuffer
	for seq := int64(1); seq <= sent; seq++ {
		hub.PublishHint(protocol.HintEvent{Seq: seq, Table: protocol.TableTags})
	}

	var last int64
	for ev := range slow.Events() {
		if ev.Hint.Seq != last+1 {
			t.Fatalf("event %d came after %d", ev.Hint.Seq, last)
		}
		last = ev.Hint.Seq
	}
	if last < defaultSubBuffer || last == sent {
		t.Fatalf("got %d of %d events", last, sent)
	}
	var rpcErr *protocol.RPCError
	if err := slow.Err(); !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeEventsMissed {
		t.Fatalf("Err() = %v, want %s", err, protocol.ErrCodeEventsMissed)
	}
	if n := hub.SubscriberCount(); n != 0 {
		t.Fatalf("%d subscribers left", n)
	}
}
