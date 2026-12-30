package state_test

import (
	"testing"

	"glitched-nova/internal/ui/state"
)

func TestChatOnScreen(t *testing.T) {
	st := state.NewAppState(nil)
	want := func(when, id string) {
		t.Helper()
		if got := st.ChatOnScreen(); got != id {
			t.Errorf("%s: %q, want %q", when, got, id)
		}
	}
	want("on the New thread page", "")
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "th"})
	want("beside the side panel", "th")

	l := st.LayoutForThread("th")
	st.ToggleExpandPane("th", "side")
	want("behind an expanded pane", "")
	st.ToggleExpandPane("th", "side")
	st.ToggleExpandPane("th", "main")
	want("expanded itself", "th")
	st.ToggleExpandPane("th", "main")

	chat := l.ChatLeaf()
	chat.Tabs = append(chat.Tabs, state.PaneTab{ID: "file", Kind: state.PaneFile})
	chat.ActiveTabID = "file"
	want("behind another tab", "")
	chat.ActiveTabID = "tab-chat"
	want("in front again", "th")

	st.Navigate(state.Route{Kind: state.RouteSettings})
	want("in Settings", "")
}
