package hosts

import (
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// routeSilence is how long a route may bring nothing before another one that
// does bring something replaces it.
const routeSilence = 5 * time.Second

// eventRoutes has each hub's events come in on one way only, however the hubs
// are connected: straight from that hub if possible, or else through the host
// that brought them first. Comparing single events would not do, because each
// hub merges pieces of text in its own way.
type eventRoutes struct {
	self string

	mu     sync.Mutex
	direct map[string]bool // hubs whose own event stream is open
	via    map[string]eventRoute
}

type eventRoute struct {
	host string
	last time.Time
}

func newEventRoutes(self string) *eventRoutes {
	return &eventRoutes{self: self, direct: make(map[string]bool), via: make(map[string]eventRoute)}
}

func (r *eventRoutes) setDirect(host string, open bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if open {
		r.direct[host] = true
	} else {
		delete(r.direct, host)
	}
}

// take reports whether to pass on ev, which host sent, and completes its Via.
func (r *eventRoutes) take(host string, ev *protocol.RealtimeEvent, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(ev.Via) == 0 { // the host runs an older version
		from := ""
		switch {
		case ev.Hint != nil:
			from = ev.Hint.Scopes.HostID
		case ev.Delta != nil:
			from = ev.Delta.HostID
		}
		if from != "" && from != LocalHostIDAlias && from != host {
			// It passed this on, and nobody knows who else did before: it may
			// have been here already.
			ev.NoRelay = true
			return from != r.self && !r.direct[from]
		}
		ev.Via = []string{host}
	}
	if slices.Contains(ev.Via, r.self) {
		return false
	}
	origin := ev.Via[0]
	if origin == host {
		return true
	}
	if r.direct[origin] {
		return false
	}
	if cur, ok := r.via[origin]; ok && cur.host != host && now.Sub(cur.last) < routeSilence {
		return false
	}
	r.via[origin] = eventRoute{host: host, last: now}
	return true
}
