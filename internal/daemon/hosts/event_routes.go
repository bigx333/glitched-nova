package hosts

import (
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// routeCheckAfter is how long a route may take to bring an event that came in
// on another one.
const routeCheckAfter = 5 * time.Second

// eventRoutes has each hub's events come in through one host only, however the
// hubs are connected: from that hub itself if possible, or else through the
// host that brought them first. Leaving out copies one by one would not do,
// because each hub merges pieces of text in its own way.
type eventRoutes struct {
	self   string
	missed func(hostID string) // has clients reload

	mu     sync.Mutex
	routes map[string]*eventRoute // by the daemon that events are from
}

type eventRoute struct {
	host     string // Host.ID, as one daemon can be connected as several hosts
	direct   bool
	first, n int64 // the first and the highest RealtimeEvent.N that it brought
	last     time.Time
	skipped  *skippedEvents
}

// skippedEvents came in on another route, and still have to be compared with
// what this one brings.
type skippedEvents struct {
	host     string
	first, n int64
	at       time.Time
}

func newEventRoutes(self string, missed func(hostID string)) *eventRoutes {
	return &eventRoutes{self: self, missed: missed, routes: make(map[string]*eventRoute)}
}

// open makes host the route for daemon's own events, now that it sends them.
func (r *eventRoutes) open(host, daemon string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur := r.routes[daemon]; cur == nil || !cur.direct {
		r.routes[daemon] = &eventRoute{host: host, direct: true, last: time.Now()}
	}
}

// close ends the routes through host, which sends nothing anymore.
func (r *eventRoutes) close(host string) {
	var missed []string
	r.mu.Lock()
	for daemon, cur := range r.routes {
		if cur.host != host {
			continue
		}
		delete(r.routes, daemon)
		if s := cur.skipped; s != nil && !cur.brought(s.n, s.at) {
			missed = append(missed, r.replaceLocked(daemon, s))
		}
	}
	r.mu.Unlock()
	for _, host := range missed {
		r.missed(host)
	}
}

// replaced reports whether daemon's events come through another host now.
func (r *eventRoutes) replaced(host, daemon string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.routes[daemon]
	return cur != nil && cur.host != host
}

// take reports whether to pass on ev, which daemon sent as host, and completes
// its Via.
func (r *eventRoutes) take(host, daemon string, ev *protocol.RealtimeEvent) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(ev.Via) == 0 { // the daemon runs an older version
		from, seq := "", int64(0)
		switch {
		case ev.Hint != nil:
			from, seq = ev.Hint.Scopes.HostID, ev.Hint.Seq
		case ev.Delta != nil:
			from, seq = ev.Delta.HostID, ev.Delta.Seq
		}
		// Events that it passes on have lost their number, but name a host.
		if seq == 0 && from != "" && from != LocalHostIDAlias && from != daemon {
			// Nobody knows who else passed it on: it may have been here.
			ev.NoRelay = true
			cur := r.routes[from]
			return from != r.self && (cur == nil || !cur.direct)
		}
		ev.Via = []string{daemon}
	}
	if slices.Contains(ev.Via, r.self) {
		return false
	}
	origin := ev.Via[0]
	cur := r.routes[origin]
	if cur == nil {
		cur = &eventRoute{host: host, direct: origin == daemon}
		r.routes[origin] = cur
	}
	if cur.host == host {
		if cur.first == 0 {
			cur.first = ev.N
		}
		cur.n, cur.last = max(cur.n, ev.N), time.Now()
		return true
	}
	r.skipLocked(origin, cur, host, ev.N)
	return false
}

func (r *eventRoutes) skipLocked(origin string, cur *eventRoute, host string, n int64) {
	if cur.skipped == nil {
		cur.skipped = &skippedEvents{host: host, first: n, at: time.Now()}
		time.AfterFunc(routeCheckAfter, func() { r.check(origin, cur) })
	}
	cur.skipped.n = max(cur.skipped.n, n)
}

// check replaces a route that didn't bring what came in on another one.
func (r *eventRoutes) check(origin string, cur *eventRoute) {
	r.mu.Lock()
	s := cur.skipped
	cur.skipped = nil
	if r.routes[origin] != cur {
		r.mu.Unlock()
		return
	}
	if cur.brought(s.first, s.at) {
		if !cur.brought(s.n, s.at) { // the rest may be on its way
			r.skipLocked(origin, cur, s.host, s.n)
		}
		r.mu.Unlock()
		return
	}
	host := r.replaceLocked(origin, s)
	r.mu.Unlock()
	r.missed(host)
}

func (r *eventRoutes) replaceLocked(origin string, s *skippedEvents) string {
	r.routes[origin] = &eventRoute{host: s.host, first: s.n, n: s.n, last: time.Now()}
	return s.host
}

// brought reports whether event n came in on this route as well. Events of an
// older version have no number: then the time has to do.
func (r *eventRoute) brought(n int64, at time.Time) bool {
	if n == 0 {
		return r.last.After(at.Add(-routeCheckAfter))
	}
	return r.first > 0 && r.first <= n && n <= r.n
}
