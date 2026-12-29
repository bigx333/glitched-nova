package orchestrator

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func textPiece(message, text string) protocol.DeltaEvent {
	return protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, ThreadID: "t", Text: &protocol.TextDelta{MessageID: message, Delta: text}}
}

// A hub that gets the text of another one in two ways shows it once, in order,
// even if one of the ways fails in between.
func TestTextThatComesInTwoWaysIsShownOnce(t *testing.T) {
	origin, hub := NewEventPubSub(time.Millisecond), NewEventPubSub(time.Millisecond)
	defer origin.Close()
	defer hub.Close()
	client := hub.Subscribe(EventFilter{})
	ways := []*EventSubscription{origin.Subscribe(EventFilter{ForHub: true}), origin.Subscribe(EventFilter{ForHub: true})}
	for i, way := range ways {
		go func() {
			n := 0
			for ev := range way.Events() {
				d := *ev.Delta
				d.HostID = fmt.Sprint("way ", i)
				ev.Delta = &d
				hub.PublishRelayed(ev)
				if n++; i == 0 && n == 20 {
					way.Close()
				}
			}
		}()
	}

	var want, got [2]strings.Builder
	for i := range 2000 {
		piece := fmt.Sprintf("%d ", i)
		want[i%2].WriteString(piece)
		origin.PublishDelta(textPiece(fmt.Sprint(i%2), piece))
		if i%20 == 0 {
			time.Sleep(time.Millisecond) // let some of it be merged and sent
		}
	}
	origin.PublishDelta(protocol.DeltaEvent{Kind: protocol.DeltaTurnEnd, ThreadID: "t"})
	for ev := range client.Events() {
		if ev.Delta.Kind == protocol.DeltaTurnEnd {
			break
		}
		got[ev.Delta.Text.MessageID[0]-'0'].WriteString(ev.Delta.Text.Delta)
	}
	for i := range want {
		if got[i].String() != want[i].String() {
			t.Errorf("message %d is wrong:\n got %.200q\nwant %.200q", i, got[i].String(), want[i].String())
		}
	}
}

// Too many events since make a copy unknown, so it is passed on: a copy does
// less harm than a lost event.
func TestFullRecordLetsOldCopiesThrough(t *testing.T) {
	var seen seenEvents
	isNew := func(n int) bool {
		isNew, _ := seen.add(eventKeyOf(protocol.RealtimeEvent{Hint: &protocol.HintEvent{EntityID: fmt.Sprint(n)}}), false)
		return isNew
	}
	for n := range maxSeenEvents + 1 {
		if !isNew(n) {
			t.Fatalf("event %d is new", n)
		}
	}
	if isNew(1) || !isNew(0) {
		t.Error("want event 1 known and event 0 forgotten")
	}
	if len(seen.keys) != maxSeenEvents {
		t.Errorf("%d events in the record", len(seen.keys))
	}
}

// Older hubs merge text in their own way. Their copies stay separate pieces,
// so that clients can tell by the offset what they have.
func TestOverlappingTextIsNotMerged(t *testing.T) {
	hub := NewEventPubSub(time.Hour)
	defer hub.Close()
	client := hub.Subscribe(EventFilter{})
	for _, p := range []struct {
		offset int
		text   string
	}{{0, "A"}, {1, "B"}, {1, "B"}, {2, "C"}} {
		piece := textPiece("m", p.text)
		piece.Text.Offset = &p.offset
		hub.PublishDelta(piece)
	}
	hub.PublishDelta(protocol.DeltaEvent{Kind: protocol.DeltaTurnEnd})
	for ev := range client.Events() {
		if ev.Delta.Kind == protocol.DeltaTurnEnd {
			break
		}
		if text, at := ev.Delta.Text.Delta, *ev.Delta.Text.Offset; !strings.HasPrefix("ABC"[at:], text) {
			t.Errorf("got %q at offset %d", text, at)
		}
	}
}

// A client that follows one host gets that host's events, even if they came
// through another one first.
func TestFollowerOfOneHostGetsItsCopy(t *testing.T) {
	hub := NewEventPubSub(time.Millisecond)
	defer hub.Close()
	client := hub.Subscribe(EventFilter{HostID: "c"})
	own := protocol.HintEvent{EntityID: "own", Scopes: protocol.HintScopes{HostID: "c"}, Timestamp: time.Now()}
	hub.PublishHint(own)
	hub.PublishRelayed(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &own}) // comes back
	hint := protocol.HintEvent{EntityID: "x"}
	for _, host := range []string{"b", "c", "c", "b"} {
		h := hint
		h.Scopes.HostID = host
		hub.PublishRelayed(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &h})
	}
	hub.PublishHint(protocol.HintEvent{EntityID: "end", Scopes: protocol.HintScopes{HostID: "c"}})
	for _, want := range []string{"own", "x", "end"} {
		if ev := <-client.Events(); ev.Hint.EntityID != want {
			t.Fatalf("got %s, want %s", ev.Hint.EntityID, want)
		}
	}
}

// The same hint sent twice on purpose is two events: their times differ.
func TestSameHintSentTwiceArrivesTwice(t *testing.T) {
	hub := NewEventPubSub(time.Millisecond)
	defer hub.Close()
	client := hub.Subscribe(EventFilter{})
	first := protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintUpdate, EntityID: "t", Timestamp: time.Now()}
	second := first
	second.Timestamp = first.Timestamp.Add(time.Nanosecond)
	end := protocol.HintEvent{Table: "end", Timestamp: first.Timestamp}
	for _, hint := range []protocol.HintEvent{first, second, first, second, end} {
		hub.PublishRelayed(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &hint})
	}
	for _, want := range []protocol.HintEvent{first, second, end} {
		if got := <-client.Events(); got.Hint.Table != want.Table || !got.Hint.Timestamp.Equal(want.Timestamp) {
			t.Fatalf("got %+v, want %+v", got.Hint, want)
		}
	}
}
