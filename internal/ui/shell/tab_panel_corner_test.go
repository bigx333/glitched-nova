package shell_test

import (
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// The active first tab stands flush on the main panel's top-left corner, so
// that corner is square and the tab's left border runs straight into the
// panel's. Anything else leaves the corner rounded.
func TestFirstTabFlushWithMainPanelCorner(t *testing.T) {
	st := seedTestState()
	st.NewTab(state.Route{Kind: state.RouteThreads})
	st.SelectTab(st.Tabs[0].ID)
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1280, 800)
	tt.Frame()

	handle, ok := tt.Find("Resize sidebar")
	if !ok {
		t.Fatal("sidebar resize handle not found")
	}
	panelTop := int(handle.Y)
	tabY := panelTop - 16 // middle of the active tab, above the seam
	// Below the tab's 2-DIP overlap, inside the 12-DIP corner radius.
	cornerY := panelTop + 4

	type pixels struct{ chrome, edge, corner, tabEdge, beforeTab color.RGBA }
	sample := func(left int) pixels {
		t.Helper()
		tt.Advance(time.Second) // let tab and hover transitions settle
		img := tt.Image()
		at := func(x, y int) color.RGBA { return img.RGBAAt(x, y) }
		return pixels{
			chrome:    at(left, 2),
			edge:      at(left, panelTop+40),
			corner:    at(left, cornerY),
			tabEdge:   at(left, tabY),
			beforeTab: at(left-1, tabY),
		}
	}
	assertFlush := func(name string, left int) {
		t.Helper()
		p := sample(left)
		if p.edge == p.chrome {
			t.Fatalf("%s: no panel border at x=%d (edge %v == chrome)", name, left, p.edge)
		}
		if p.tabEdge != p.edge || p.beforeTab != p.chrome {
			t.Fatalf("%s: first tab left edge not at x=%d: tab %v, x-1 %v, want border %v after chrome %v",
				name, left, p.tabEdge, p.beforeTab, p.edge, p.chrome)
		}
		if p.corner != p.edge {
			t.Fatalf("%s: panel top-left corner not square: (%d,%d)=%v, want border %v",
				name, left, cornerY, p.corner, p.edge)
		}
	}
	assertRounded := func(name string, left int) {
		t.Helper()
		p := sample(left)
		if p.edge == p.chrome {
			t.Fatalf("%s: no panel border at x=%d (edge %v == chrome)", name, left, p.edge)
		}
		if p.corner != p.chrome {
			t.Fatalf("%s: panel top-left corner not rounded: (%d,%d)=%v, want chrome %v",
				name, left, cornerY, p.corner, p.chrome)
		}
	}

	for _, dark := range []bool{false, true} {
		mode := map[bool]string{false: "light", true: "dark"}[dark]
		tt.SetDark(dark)
		st.SetSidebarWidth(240)
		st.SelectTab(st.Tabs[0].ID)
		sw := int(st.Sidebar.Width)

		assertFlush(mode+" first tab active", sw)

		st.SelectTab(st.Tabs[1].ID)
		assertRounded(mode+" second tab active", sw)

		st.SelectTab(st.Tabs[0].ID)
		assertFlush(mode+" first tab reselected", sw)

		st.SetSidebarWidth(300)
		assertFlush(mode+" sidebar resized", int(st.Sidebar.Width))

		st.ToggleSidebar()
		assertRounded(mode+" sidebar closed", 8)

		st.ToggleSidebar()
		assertFlush(mode+" sidebar reopened", int(st.Sidebar.Width))
	}
}
