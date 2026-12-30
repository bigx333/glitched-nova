package shell_test

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The main panel keeps its bottom margin, and the sidebar footer controls end
// on the same line as the panel.
func TestMainPanelBottomAlignsWithSidebarFooter(t *testing.T) {
	const height = 800
	st := seedTestState()
	fill := func() ui.Element {
		return ui.Box().Label("panel content").Role(ui.RoleGroup).
			Style(s.Width(s.Fill), s.Grow(1))
	}
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{
			RenderHome:    func(*state.AppState) ui.Element { return fill() },
			RenderThreads: func(*state.AppState) ui.Element { return fill() },
		})
	}, 1280, height)
	t.Cleanup(tt.Close)
	tt.Frame()

	bottom := func(label string) float32 {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("%q not found", label)
		}
		return r.Y + r.H
	}
	const want = height - theme.Space8

	for _, kind := range []state.RouteKind{state.RouteNew, state.RouteThreads} {
		st.Navigate(state.Route{Kind: kind})
		tt.Advance(time.Second)
		if got := bottom("panel content") + theme.HairlineWidth; got != want {
			t.Errorf("route %v: panel bottom %v, want %v", kind, got, want)
		}
		if got := bottom("Settings (⌘,)"); got != want {
			t.Errorf("route %v: sidebar footer bottom %v, want %v", kind, got, want)
		}
	}
}
