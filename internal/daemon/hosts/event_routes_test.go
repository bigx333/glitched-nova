package hosts

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestEventRoutes(t *testing.T) {
	r := newEventRoutes("me")
	r.setDirect("near", true)
	start := time.Now()
	for _, step := range []struct {
		name    string
		after   time.Duration
		host    string
		via     []string
		hostID  string // what an older host says the event is about
		take    bool
		noRelay bool
	}{
		{name: "own event of a host", host: "near", via: []string{"near"}, take: true},
		{name: "the same through another host", host: "b", via: []string{"near", "b"}},
		{name: "own event that came back", host: "b", via: []string{"me", "b"}},
		{name: "hub further away", host: "b", via: []string{"far", "b"}, take: true},
		{name: "a second way to it", after: time.Second, host: "c", via: []string{"far", "c"}},
		{name: "the second way once the first is silent", after: routeSilence, host: "c", via: []string{"far", "c"}, take: true},
		{name: "the first way again", after: routeSilence, host: "b", via: []string{"far", "b"}},
		{name: "own event of an older host", host: "old", take: true},
		{name: "own event that an older host sends back", host: "old", hostID: "me", noRelay: true},
		{name: "event of a known hub from an older host", host: "old", hostID: "near", noRelay: true},
		{name: "event that an older host passed on", host: "old", hostID: "far", take: true, noRelay: true},
	} {
		for _, ev := range []protocol.RealtimeEvent{
			{Via: step.via, Hint: &protocol.HintEvent{Scopes: protocol.HintScopes{HostID: step.hostID}}},
			{Via: step.via, Delta: &protocol.DeltaEvent{HostID: step.hostID}},
		} {
			if got := r.take(step.host, &ev, start.Add(step.after)); got != step.take || ev.NoRelay != step.noRelay {
				t.Errorf("%s: take = %v, NoRelay = %v", step.name, got, ev.NoRelay)
			}
		}
	}
}
