package shell_test

import (
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestSidebarResizeRail(t *testing.T) {
	st := seedTestState()
	st.NewTab(state.Route{Kind: state.RouteThreads})
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()

	find := func() ui.Rect {
		t.Helper()
		r, ok := tt.Find("Resize sidebar")
		if !ok {
			t.Fatal("sidebar resize handle not found")
		}
		return r
	}
	shot := func(p ui.Point) *image.RGBA {
		tt.MoveTo(p)
		tt.Advance(time.Second)
		return tt.Image()
	}

	for _, dark := range []bool{false, true} {
		mode := map[bool]string{false: "light", true: "dark"}[dark]
		for tab := range 2 {
			tabName := map[int]string{0: "first tab active", 1: "second tab active"}[tab]
			t.Run(mode+"/"+tabName, func(t *testing.T) {
				tt.SetDark(dark)
				st.SetSidebarWidth(theme.SidebarDefaultWidth)
				st.SelectTab(st.Tabs[tab].ID)
				tt.Advance(time.Second)

				h := find()
				sw := int(st.Sidebar.Width)
				bodyBottom := int(h.Y + h.H)
				idle := shot(ui.Point{X: float32(sw + 400), Y: 400})
				lit := shot(h.Center())

				changed := false
				for y := int(h.Y) - 4; y < bodyBottom && !changed; y++ {
					for x := sw - 8; x <= sw+8; x++ {
						if lit.RGBAAt(x, y) != idle.RGBAAt(x, y) {
							changed = true
							break
						}
					}
				}
				if !changed {
					t.Fatal("hovering the rail painted nothing")
				}
			})
		}
	}

	t.Run("drag resizes", func(t *testing.T) {
		st.SetSidebarWidth(theme.SidebarDefaultWidth)
		tt.Advance(time.Second)
		h := find()
		tt.Drag(h.Center(), ui.Point{X: h.Center().X + 40, Y: h.Center().Y})
		if got, want := st.Sidebar.Width, theme.SidebarDefaultWidth+40; got != want {
			t.Fatalf("sidebar width %v, want %v", got, want)
		}
	})

	t.Run("double click resets", func(t *testing.T) {
		tt.ClickCount(find().Center(), 2)
		if got, want := st.Sidebar.Width, theme.SidebarDefaultWidth; got != want {
			t.Fatalf("sidebar width %v, want %v", got, want)
		}
	})

	t.Run("drag shut and back open", func(t *testing.T) {
		st.SetSidebarWidth(theme.SidebarDefaultWidth)
		tt.Advance(time.Second)
		start := find().Center()
		at := func(x float32) ui.Point { return ui.Point{X: x, Y: start.Y} }

		tt.Press(start, 0)
		tt.MoveTo(at(60))
		tt.Frame()
		if st.Sidebar.Open {
			t.Fatal("dragging to 60px left the sidebar open")
		}
		tt.MoveTo(at(300))
		tt.Frame()
		if want := theme.SidebarDefaultWidth + 300 - start.X; !st.Sidebar.Open || st.Sidebar.Width != want {
			t.Fatalf("dragged back: open=%v width=%v, want open at %v", st.Sidebar.Open, st.Sidebar.Width, want)
		}

		tt.MoveTo(at(60))
		tt.Release(at(60))
		tt.Frame()
		if st.Sidebar.Open {
			t.Fatal("letting go at 60px left the sidebar open")
		}
		if _, ok := tt.Find("Resize sidebar"); ok {
			t.Fatal("the rail stayed after the drag closed the sidebar")
		}
	})
}
