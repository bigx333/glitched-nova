package pages_test

import (
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func TestSettingsTakeBackKeepRunningInBackground(t *testing.T) {
	mygo.App.SetPath(mygo.PathUserData, t.TempDir())
	t.Cleanup(func() {
		mygo.App.SetPath(mygo.PathUserData, "")
		shell.SetKeepRunningAfterQuit(false)
	})
	shell.SetKeepRunningAfterQuit(true) // the box in the question before quitting
	st := seedPagesTestStateWithBackend(newRecordingBackend())
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1600)
	t.Cleanup(tt.Close)
	click(t, tt, "Toggle Keep running in background")
	if shell.KeepRunningAfterQuit() {
		t.Fatal("still quits without asking")
	}
	shell.SetKeepRunningAfterQuit(true)
	if !shell.LoadShellPrefs(st) || shell.KeepRunningAfterQuit() {
		t.Fatal("the choice wasn't kept")
	}
}
