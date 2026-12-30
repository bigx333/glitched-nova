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
	reads   int // of the preferences, asked for on the UI thread
}

func (h *patchHub) RefreshPreferences() { h.reads++ }

func (h *patchHub) Call(ctx context.Context, method string, params, result any) error {
	h.patches <- string(params.(protocol.SettingsUpdateParams).Patch)
	return h.slowHub.Call(ctx, method, params, result)
}

func TestMoveInSidebarOrder(t *testing.T) {
	hub := &patchHub{slowHub: newSlowHub(), patches: make(chan string, 8)}
	s, _, answers := slowAutomations(hub)
	s.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	s.ApplyHubPreferences(protocol.AppPreferences{SidebarThreadOrder: []string{"a", "b", "c"}}, s.PreferencesSeq())
	var failed []error
	move := func(id, target string) {
		s.MoveInSidebarOrder(s.Preferences.SidebarThreadOrder, id, target, DropBefore, false, func(err error) { failed = append(failed, err) })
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
	if hub.reads != 0 {
		t.Error("read the preferences before the last save")
	}
	answer(nil)
	shows("both saved", "b", "c", "a")
	if hub.reads != 1 {
		t.Errorf("read the preferences %d times after the last save", hub.reads)
	}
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

// The hub's preferences are read while an order is saved, before and after the
// hub has it. The order here stays until the save is through. From then on the
// hub's is shown, also one of another device.
func TestSidebarOrderOfAnotherDeviceDuringASave(t *testing.T) {
	hub := &patchHub{slowHub: newSlowHub(), patches: make(chan string, 8)}
	s, _, answers := slowAutomations(hub)
	s.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	read := func(what string, has, want []string) {
		t.Helper()
		s.ApplyHubPreferences(protocol.AppPreferences{SidebarThreadOrder: has}, s.PreferencesSeq())
		if got := s.Preferences.SidebarThreadOrder; !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	first, mine, others, last := []string{"a", "b", "c"}, []string{"c", "a", "b"}, []string{"b", "a", "c"}, []string{"a", "c", "b"}
	read("at first", first, first)
	s.MoveInSidebarOrder(first, "c", "a", DropBefore, false, func(err error) { t.Error(err) })
	hub.wantAsked(t, protocol.MethodSettingsUpdate)
	read("the hub has it", mine, mine)
	read("another device's after it", others, mine)
	hub.answer <- nil
	(<-answers)()
	if hub.reads != 1 {
		t.Fatalf("read the preferences %d times after the save", hub.reads)
	}
	read("after the save", others, others)
	read("the next one", last, last)
}

// Another setting was changed just before a move, and is saved after it. The hub
// isn't sent the order that it was saved with, so that isn't what the hub has.
func TestOlderPreferencesDoNotUndoTheOrder(t *testing.T) {
	s := NewAppState(prefsHub{})
	order := func(ids ...string) protocol.AppPreferences { return protocol.AppPreferences{SidebarThreadOrder: ids} }
	s.ApplyHubPreferences(order("b", "a"), s.PreferencesSeq())
	s.SavePreferences(order("a", "b")) // what waited
	s.ApplyHubPreferences(order("c", "b", "a"), s.PreferencesSeq())
	if got := s.Preferences.SidebarThreadOrder; !slices.Equal(got, []string{"c", "b", "a"}) {
		t.Errorf("another device's order isn't taken: %v", got)
	}
}

// A save that is dropped by a switch of hubs doesn't hold the order of the next.
func TestSidebarOrderAfterASwitchDuringASave(t *testing.T) {
	hub := &patchHub{slowHub: newSlowHub(), patches: make(chan string, 8)}
	s, _, _ := slowAutomations(hub)
	s.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}}
	s.ApplyHubPreferences(protocol.AppPreferences{SidebarThreadOrder: []string{"a", "b"}}, s.PreferencesSeq())
	s.MoveInSidebarOrder([]string{"a", "b"}, "b", "a", DropBefore, false, func(err error) { t.Error(err) })
	hub.wantAsked(t, protocol.MethodSettingsUpdate)
	s.SwitchToHub(HubProfileView{ID: "other"})
	for _, want := range [][]string{{"x", "y"}, {"y", "x"}} {
		s.ApplyHubPreferences(protocol.AppPreferences{SidebarThreadOrder: want}, s.PreferencesSeq())
		if got := s.Preferences.SidebarThreadOrder; !slices.Equal(got, want) {
			t.Errorf("%v, want %v", got, want)
		}
	}
	hub.answer <- nil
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
		{"unknown first", []string{"?", "a", "b", "c", "x"}, []string{"?", "a", "c", "b", "x"}},
		{"unknown between and last", []string{"a", "?", "b", "??", "c", "x", "???"}, []string{"a", "?", "c", "b", "??", "x", "???"}},
		{"unknown, others not named", []string{"?", "b", "c"}, []string{"a", "?", "c", "b"}},
		{"only unknown", []string{"?"}, []string{"a", "c", "b", "?"}},
	} {
		hub := newSlowHub()
		s, _, answers := slowAutomations(hub)
		s.Sidebar.ThreadGrouping = GroupProjects
		s.Projects = []protocol.Project{{ID: "p"}, {ID: "q"}}
		s.Threads = []protocol.Thread{{ID: "a", ProjectID: "p", Status: protocol.ThreadStatusWorking}, {ID: "b", ProjectID: "p"}, {ID: "x", ProjectID: "q"}, {ID: "c", ProjectID: "p"}}
		s.Preferences.SidebarThreadOrder = tc.order
		s.MoveInSidebarOrder([]string{"b", "c"}, "c", "b", DropBefore, false, func(err error) { t.Error(err) })
		hub.answer <- nil
		(<-answers)()
		if !slices.Equal(s.Preferences.SidebarThreadOrder, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, s.Preferences.SidebarThreadOrder, tc.want)
		}
	}
}
