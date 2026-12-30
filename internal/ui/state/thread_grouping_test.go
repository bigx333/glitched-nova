package state

import (
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestSaveThreadGrouping(t *testing.T) {
	old := protocol.AppPreferences{SidebarGroup: "flat", SidebarThreadOrder: []string{"a", "b"}}
	newer := protocol.AppPreferences{SidebarGroup: "folders", SidebarThreadOrder: []string{"b", "a"}}
	for name, c := range map[string]struct {
		answer    error
		meanwhile bool // the hub's newer preferences come before the answer
		group     string
		order     string
	}{
		"saved":     {nil, false, "projects", "a"},
		"refused":   {errors.New("no"), false, "flat", "a"},
		"overtaken": {nil, true, "folders", "b"},
	} {
		hub := newSlowHub()
		s, _, answers := slowAutomations(hub)
		s.ApplyHubPreferences(old, s.PreferencesSeq())
		asked := s.PreferencesSeq()
		var f InFlight
		var got []error
		s.SaveThreadGrouping(&f, GroupProjects, func(err error) { got = append(got, err) })
		hub.wantAsked(t, protocol.MethodSettingsUpdate)
		if s.Sidebar.ThreadGrouping != GroupFlat {
			t.Errorf("%s: changed before the hub has it", name)
		}
		if c.meanwhile {
			s.ApplyHubPreferences(newer, s.PreferencesSeq())
		}
		hub.answer <- c.answer
		(<-answers)()
		if len(got) != 1 || !errors.Is(got[0], c.answer) {
			t.Errorf("%s: told %v", name, got)
		}
		if string(s.Sidebar.ThreadGrouping) != c.group || s.Preferences.SidebarGroup != c.group || s.Preferences.SidebarThreadOrder[0] != c.order {
			t.Errorf("%s: %q, preferences %q %v", name, s.Sidebar.ThreadGrouping, s.Preferences.SidebarGroup, s.Preferences.SidebarThreadOrder)
		}
		// Preferences the hub was asked for before the save are from before it.
		if s.ApplyHubPreferences(old, asked) || string(s.Sidebar.ThreadGrouping) != c.group {
			t.Errorf("%s: old preferences undo it", name)
		}
		// What another device chooses next is not taken for a change made here.
		s.ApplyHubPreferences(newer, s.PreferencesSeq())
		if s.Sidebar.ThreadGrouping != GroupFolders {
			t.Errorf("%s: the next change of the hub is lost", name)
		}
	}
}
