package shell_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

// The app's first frames, the shell around Home, read no signal outside a
// binding and make no Watch that follows nothing, in each sidebar mode.
func TestStartupShellWithHomeIsReactiveClean(t *testing.T) {
	for _, mode := range []state.SidebarMode{state.SidebarHybrid, state.SidebarSplit, state.SidebarModeActivity} {
		st := seedTestState()
		st.Sidebar.Mode = mode
		st.ThemeMode = "system"
		tt := ui.NewTester(func() {
			ui.Current().SetMenuPresentation(ui.PopoverMenus)
			shell.RootView(st, shell.RouteRenderer{RenderHome: thread.HomeView})
		}, 1440, 900)
		t.Cleanup(tt.Close)
		tt.Advance(500 * time.Millisecond)
		tt.SetDark(true)
		tt.Advance(500 * time.Millisecond)
		if u := tt.Untracked(); len(u) > 0 {
			t.Errorf("%s: untracked reads: %v", mode, u)
		}
		if se := tt.StaticEffects(); len(se) > 0 {
			t.Errorf("%s: static effects: %v", mode, se)
		}
	}
}
