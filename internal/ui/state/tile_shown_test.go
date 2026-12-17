package state_test

import (
	"testing"

	"glitched-nova/internal/ui/state"
)

func TestFindLeafByActiveKindAndChatPaneShown(t *testing.T) {
	st := state.NewAppState(nil)
	l := st.LayoutForThread("t1")
	if leaf := l.Root.FindLeafByActiveKind(state.PaneChat); leaf == nil || leaf.ID != "main" {
		t.Fatalf("chat leaf = %+v, want main", leaf)
	}
	if leaf := l.Root.FindLeafByActiveKind(state.PaneDiffs); leaf != nil {
		t.Fatalf("Diffs is not an active tab, got leaf %q", leaf.ID)
	}
	if !st.ChatPaneShown("t1") {
		t.Fatal("default layout under the New tab hides Chat")
	}
	st.ToggleExpandPane("t1", "side")
	if st.ChatPaneShown("t1") {
		t.Fatal("Chat shown under an expanded Overview")
	}
	st.ToggleExpandPane("t1", "main")
	if !st.ChatPaneShown("t1") {
		t.Fatal("Chat hidden while its own leaf is expanded")
	}
	st.NewTab(state.Route{Kind: state.RouteThread, ID: "t2"})
	if st.ChatPaneShown("t1") {
		t.Fatal("Chat shown while another thread is the active route")
	}
}
