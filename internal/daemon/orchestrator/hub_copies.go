package orchestrator

import (
	"crypto/sha256"
	"encoding/json"
	"sync"

	"glitched-nova/internal/protocol"
)

// maxSeenEvents bounds how many events are recognised as copies. A copy of an
// older one is passed on once more.
const maxSeenEvents = 16384

type eventKey [sha256.Size]byte

// eventKeyOf is the same for all copies of an event, whichever hubs it passed.
// Its time, in nanoseconds, tells it from others that say the same. Hubs only
// change Seq and HostID, and those of an older version would drop an ID.
func eventKeyOf(ev protocol.RealtimeEvent) (eventKey, bool) {
	switch {
	case ev.Hint != nil:
		h := *ev.Hint
		h.Seq, h.Scopes.HostID = 0, ""
		ev.Hint = &h
	case ev.Delta != nil:
		d := *ev.Delta
		d.Seq, d.HostID = 0, ""
		ev.Delta = &d
	}
	raw, err := json.Marshal(ev)
	return sha256.Sum256(raw), err == nil
}

// seenEvents remembers the last maxSeenEvents events.
type seenEvents struct {
	mu   sync.Mutex
	keys map[eventKey]struct{}
	ring []eventKey // the oldest is at next once it is full
	next int
}

// add reports whether ev is new.
func (s *seenEvents) add(ev protocol.RealtimeEvent) bool {
	key, ok := eventKeyOf(ev)
	if !ok {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, seen := s.keys[key]; seen {
		return false
	}
	if s.keys == nil {
		s.keys = make(map[eventKey]struct{})
	}
	if len(s.ring) < maxSeenEvents {
		s.ring = append(s.ring, key)
	} else {
		delete(s.keys, s.ring[s.next])
		s.ring[s.next] = key
		s.next = (s.next + 1) % maxSeenEvents
	}
	s.keys[key] = struct{}{}
	return true
}

// PublishRelayed publishes an event that came from another hub, unless it was
// here before. Hubs can be connected in circles, or in more than one way.
func (h *EventPubSub) PublishRelayed(ev protocol.RealtimeEvent) {
	// The first copies keep their order only if nothing gets in between.
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	if h.seen.add(ev) {
		h.publish(ev, false)
	}
}

// startMergingForHubs has this hub's own pieces of text merged once for all
// other hubs, so that each gets the same events and can recognise copies.
func (h *EventPubSub) startMergingForHubs() {
	if h.forHubs != nil {
		return
	}
	merged := h.newSubscriberLocked(EventFilter{HostID: "local"})
	h.forHubs = merged
	go merged.runCoalescer(0, nil, h.coalesceWindow)
	go func() {
		for ev := range merged.Events() {
			h.seen.add(ev)
			for _, sub := range h.matching(ev) {
				if sub.filter.ForHub {
					sub.send(ev)
				}
			}
		}
		if merged.Err() == nil {
			return
		}
		merged.Close()
		h.mu.Lock()
		h.forHubs = nil
		var hubs []*EventSubscription
		for _, sub := range h.subs {
			if sub.filter.ForHub {
				hubs = append(hubs, sub)
			}
		}
		h.mu.Unlock()
		for _, sub := range hubs {
			sub.end("the events for other hubs fell behind")
		}
	}()
}
