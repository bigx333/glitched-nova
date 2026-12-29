package orchestrator

import (
	"crypto/sha256"
	"encoding/json"
	"sync"

	"glitched-nova/internal/protocol"
)

// maxSeenEvents bounds how many events are recognised as copies; one that was
// relayed counts twice. A copy of an older one is passed on once more.
const maxSeenEvents = 32768

type eventKey [sha256.Size]byte

// eventKeyOf is the same for all copies of an event, whichever hubs it passed.
// Its time, in nanoseconds, tells it from others that say the same. Hubs only
// change Seq and HostID, and those of an older version would drop an ID.
func eventKeyOf(ev protocol.RealtimeEvent) eventKey {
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
	raw, _ := json.Marshal(ev)
	return sha256.Sum256(raw)
}

// seenEvents remembers the last maxSeenEvents keys.
type seenEvents struct {
	mu   sync.Mutex
	keys map[eventKey]bool // true for events of this hub itself
	ring []eventKey        // the oldest is at next once it is full
	next int
}

// add reports whether key is new, and otherwise if it is of an own event.
func (s *seenEvents) add(key eventKey, own bool) (isNew, wasOwn bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wasOwn, seen := s.keys[key]; seen {
		return false, wasOwn
	}
	if s.keys == nil {
		s.keys = make(map[eventKey]bool)
	}
	if len(s.ring) < maxSeenEvents {
		s.ring = append(s.ring, key)
	} else {
		delete(s.keys, s.ring[s.next])
		s.ring[s.next] = key
		s.next = (s.next + 1) % maxSeenEvents
	}
	s.keys[key] = own
	return true, false
}

// PublishRelayed publishes an event that came from another hub, unless it was
// here before. Hubs can be connected in circles, or in more than one way.
func (h *EventPubSub) PublishRelayed(ev protocol.RealtimeEvent) {
	var hostID string
	if ev.Hint != nil {
		hostID = ev.Hint.Scopes.HostID
	} else if ev.Delta != nil {
		hostID = ev.Delta.HostID
	}
	key := eventKeyOf(ev)
	// The first copies keep their order only if nothing gets in between.
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	isNew, isOwn := h.seen.add(key, false)
	if isOwn {
		return
	}
	newFromHost, _ := h.seen.add(sha256.Sum256(append(key[:], hostID...)), false)
	switch {
	case isNew:
		h.sendTo(ev, func(EventFilter) bool { return true })
	case newFromHost:
		// Whoever follows only this host didn't get the copy of another one.
		h.sendTo(ev, func(f EventFilter) bool { return f.HostID != "" })
	}
}

// startMergingForHubsLocked has this hub's own pieces of text merged once for
// all other hubs, so that each gets the same events in the same order and can
// recognise copies.
func (h *EventPubSub) startMergingForHubsLocked() {
	if h.forHubs != nil {
		return
	}
	merged := h.newSubscription(0, EventFilter{})
	h.forHubs = merged
	go merged.runCoalescer(0, nil, h.coalesceWindow)
	go func() {
		for ev := range merged.Events() {
			h.seen.add(eventKeyOf(ev), true)
			h.sendTo(ev, func(f EventFilter) bool { return f.ForHub })
		}
		if merged.Err() == nil {
			return // the hub is closed
		}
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
