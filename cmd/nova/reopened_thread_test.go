package main

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestReopenedThreadWaitsForItsRecord(t *testing.T) {
	st := state.NewAppState(nil)
	st.ActiveHub.ID = "local"
	st.ReopenTabs(state.SavedTabs{Hub: "local", Tabs: []state.SavedTab{{Route: state.Route{Kind: state.RouteThread, ID: "a"}, Title: "Fix the cart"}}})
	built := 0
	tt := ui.NewTester(func() {
		whenKnown(st, "a", func() ui.Element { built++; return ui.Text("the chat") })
	}, 600, 400)
	defer tt.Close()
	tt.Frame()
	if built != 0 || !tt.HasText("Fix the cart") || !tt.HasText("Loading messages…") {
		t.Fatalf("before the hub's answer: %q", tt.Texts())
	}
	st.ShowThreads([]protocol.Thread{{ID: "a", Title: "Fix the cart"}})
	st.Touch(state.DomainThreads)
	tt.Frame()
	if built != 1 || !tt.HasText("the chat") || tt.HasText("Loading messages…") {
		t.Fatalf("after it: built %d times, %q", built, tt.Texts())
	}
}
