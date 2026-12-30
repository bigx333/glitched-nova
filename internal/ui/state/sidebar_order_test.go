package state

import (
	"context"
	"errors"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

// patchHub notes the settings it is sent.
type patchHub struct {
	*slowHub
	patches chan string
}

func (h *patchHub) Call(ctx context.Context, method string, params, result any) error {
	h.patches <- string(params.(protocol.SettingsUpdateParams).Patch)
	return h.slowHub.Call(ctx, method, params, result)
}

func TestMoveInSidebarOrder(t *testing.T) {
	hub := &patchHub{newSlowHub(), make(chan string, 8)}
	s, _, answers := slowAutomations(hub)
	s.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	s.ApplyHubPreferences(protocol.AppPreferences{SidebarThreadOrder: []string{"a", "b", "c"}}, s.PreferencesSeq())
	var f InFlight
	var failed []error
	move := func(id, target string) {
		s.MoveInSidebarOrder(&f, s.Preferences.SidebarThreadOrder, id, target, DropBefore, false, func(err error) { failed = append(failed, err) })
	}
	shows := func(what string, want ...string) {
		t.Helper()
		if !slices.Equal(s.Preferences.SidebarThreadOrder, want) {
			t.Errorf("%s: %v, want %v", what, s.Preferences.SidebarThreadOrder, want)
		}
	}
	answer := func(err error) {
		t.Helper()
		hub.wantAsked(t, protocol.MethodSettingsUpdate)
		hub.answer <- err
		(<-answers)()
	}

	// Two moves while the first is saved: the hub gets the newest after it.
	move("c", "a")
	shows("at once", "c", "a", "b")
	move("b", "c")
	answer(nil)
	answer(nil)
	shows("both saved", "b", "c", "a")
	for _, want := range []string{`{"sidebarThreadOrder":["c","a","b"]}`, `{"sidebarThreadOrder":["b","c","a"]}`} {
		if got := <-hub.patches; got != want {
			t.Errorf("sent %s, want %s", got, want)
		}
	}
	// The next order of another device isn't taken for a change made here.
	s.ApplyHubPreferences(protocol.AppPreferences{SidebarThreadOrder: []string{"a", "c", "b"}}, s.PreferencesSeq())
	shows("another device", "a", "c", "b")

	move("b", "a")
	no := errors.New("no")
	answer(no)
	shows("refused", "a", "c", "b")
	if len(failed) != 1 || !errors.Is(failed[0], no) {
		t.Errorf("told %v", failed)
	}

	// Before the hub's order is known, nothing goes out in its place.
	<-hub.patches
	s.AwaitHubPreferences()
	move("b", "a")
	shows("not known yet", "a", "c", "b")
	if len(failed) != 2 || len(hub.patches) != 0 {
		t.Errorf("told %v, sent %d", failed, len(hub.patches))
	}
}
