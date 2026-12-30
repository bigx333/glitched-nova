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
	has     protocol.AppPreferences // set before the answer that it is read after
}

func (h *patchHub) GetSettings(context.Context) (protocol.AppPreferences, error) { return h.has, nil }

func (h *patchHub) Call(ctx context.Context, method string, params, result any) error {
	h.patches <- string(params.(protocol.SettingsUpdateParams).Patch)
	return h.slowHub.Call(ctx, method, params, result)
}

func TestMoveInSidebarOrder(t *testing.T) {
	hub := &patchHub{slowHub: newSlowHub(), patches: make(chan string, 8)}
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
	hub.has.SidebarThreadOrder = []string{"b", "c", "a"}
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

// Another device saves its order after this one, and the app learns of both
// before its own save is through. The hub's order wins, also from then on.
func TestSidebarOrderOfAnotherDeviceDuringASave(t *testing.T) {
	hub := &patchHub{slowHub: newSlowHub(), patches: make(chan string, 8)}
	s, _, answers := slowAutomations(hub)
	s.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	prefs := func(ids ...string) protocol.AppPreferences { return protocol.AppPreferences{SidebarThreadOrder: ids} }
	s.ApplyHubPreferences(prefs("a", "b", "c"), s.PreferencesSeq())
	var f InFlight
	s.MoveInSidebarOrder(&f, []string{"a", "b", "c"}, "c", "a", DropBefore, false, func(err error) { t.Error(err) })
	hub.wantAsked(t, protocol.MethodSettingsUpdate)
	s.ApplyHubPreferences(prefs("b", "a", "c"), s.PreferencesSeq())
	if got := s.Preferences.SidebarThreadOrder; !slices.Equal(got, []string{"c", "a", "b"}) {
		t.Errorf("while it is saved: %v", got)
	}
	hub.has = prefs("b", "a", "c")
	hub.answer <- nil
	(<-answers)()
	if got := s.Preferences.SidebarThreadOrder; !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Errorf("after the save: %v", got)
	}
	s.ApplyHubPreferences(prefs("a", "c", "b"), s.PreferencesSeq())
	if got := s.Preferences.SidebarThreadOrder; !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Errorf("the next one: %v", got)
	}
}

// A list that shows only some threads of a group moves none of the others.
func TestSidebarOrderKeepsThreadsThatAreNotShown(t *testing.T) {
	for _, tc := range []struct {
		name        string
		order, want []string
	}{
		{"all named", []string{"a", "b", "c", "x"}, []string{"a", "c", "b", "x"}},
		{"none named", nil, []string{"a", "c", "b"}},
		{"between them", []string{"b", "a", "c"}, []string{"c", "b", "a"}},
	} {
		hub := newSlowHub()
		s, _, answers := slowAutomations(hub)
		s.Sidebar.ThreadGrouping = GroupProjects
		s.Projects = []protocol.Project{{ID: "p"}, {ID: "q"}}
		s.Threads = []protocol.Thread{{ID: "a", ProjectID: "p", Status: protocol.ThreadStatusWorking}, {ID: "b", ProjectID: "p"}, {ID: "x", ProjectID: "q"}, {ID: "c", ProjectID: "p"}}
		s.Preferences.SidebarThreadOrder = tc.order
		var f InFlight
		s.MoveInSidebarOrder(&f, []string{"b", "c"}, "c", "b", DropBefore, false, func(err error) { t.Error(err) })
		hub.answer <- nil
		(<-answers)()
		if !slices.Equal(s.Preferences.SidebarThreadOrder, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, s.Preferences.SidebarThreadOrder, tc.want)
		}
	}
}
