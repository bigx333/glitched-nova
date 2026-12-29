package hosts

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"glitched-nova/internal/protocol"
)

// routeSteps feeds events to a hub called "me". Each daemon is its own host.
type routeSteps struct {
	t      *testing.T
	r      *eventRoutes
	missed []string
}

func newRouteSteps(t *testing.T) *routeSteps {
	s := &routeSteps{t: t}
	s.r = newEventRoutes("me", func(host string) { s.missed = append(s.missed, host) })
	return s
}

// event has host send event n of the hub that via starts with.
func (s *routeSteps) event(n int64, want bool, via ...string) {
	s.t.Helper()
	host := via[len(via)-1]
	if got := s.r.take(host, host, &protocol.RealtimeEvent{Via: via, N: n}); got != want {
		s.t.Errorf("event %d via %v: take = %v", n, via, got)
	}
}

func (s *routeSteps) reloads(want ...string) {
	s.t.Helper()
	synctest.Wait()
	if !slices.Equal(s.missed, want) {
		s.t.Errorf("reloads: %v, want %v", s.missed, want)
	}
	s.missed = nil
}

func TestEventRouteThatWorksIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRouteSteps(t)
		s.r.open("near", "near")
		s.event(1, false, "me", "b")

		s.event(5, false, "near", "b") // faster than the hub itself
		s.event(5, true, "near")
		s.event(7, true, "far", "b")
		s.event(7, false, "far", "c")
		time.Sleep(2 * routeCheckAfter)
		s.reloads()
		s.event(8, false, "far", "c")
		s.event(8, true, "far", "b")
	})
}

func TestEventRouteThatFailsIsReplaced(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(s *routeSteps)
	}{
		{"it brings nothing more", func(*routeSteps) { time.Sleep(2 * routeCheckAfter) }},
		{"its host is gone", func(s *routeSteps) { s.r.close("b") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newRouteSteps(t)
				s.event(1, true, "far", "b")
				s.event(1, false, "far", "c")
				s.event(2, false, "far", "c") // b never brings this one
				tc.fail(s)
				s.reloads("c")
				s.event(3, true, "far", "c")
				time.Sleep(2 * routeCheckAfter)
				s.reloads()
			})
		})
	}
}

func TestEventsThatAnOlderHubPassedOn(t *testing.T) {
	r := newEventRoutes("me", nil)
	r.open("near", "near")
	for _, tc := range []struct {
		name, hostID  string
		seq           int64
		take, noRelay bool
	}{
		{"its own", "", 0, true, false},
		{"its own about a host", "near", 7, true, false},
		{"one that was here", "me", 0, false, true},
		{"one that comes here directly", "near", 0, false, true},
		{"one of a hub further away", "far", 0, true, true},
	} {
		for _, ev := range []protocol.RealtimeEvent{
			{Hint: &protocol.HintEvent{Seq: tc.seq, Scopes: protocol.HintScopes{HostID: tc.hostID}}},
			{Delta: &protocol.DeltaEvent{Seq: tc.seq, HostID: tc.hostID}},
		} {
			if got := r.take("old", "old", &ev); got != tc.take || ev.NoRelay != tc.noRelay {
				t.Errorf("%s: take = %v, NoRelay = %v", tc.name, got, ev.NoRelay)
			}
		}
	}
}
