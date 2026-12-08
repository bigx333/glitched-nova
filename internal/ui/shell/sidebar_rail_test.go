package shell_test

import (
	"image"
	"image/color"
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

				type span struct{ lo, hi int }
				rows := map[int]span{}
				top, bottom := -1, -1
				for y := int(h.Y) - 4; y < bodyBottom; y++ {
					sp := span{-1, -1}
					for x := sw - 8; x <= sw+8; x++ {
						if lit.RGBAAt(x, y) != idle.RGBAAt(x, y) {
							if sp.lo < 0 {
								sp.lo = x
							}
							sp.hi = x
						}
					}
					if sp.lo < 0 {
						continue
					}
					rows[y] = sp
					if top < 0 {
						top = y
					}
					bottom = y
				}
				if top < 0 {
					t.Fatal("hovering the rail painted nothing")
				}

				mid := (top + bottom) / 2
				t.Run("no notch at overlapping tab", func(t *testing.T) {
					if rows[top] != rows[mid] {
						t.Errorf("indicator top row y=%d spans x=%v, middle row y=%d spans x=%v",
							top, rows[top], mid, rows[mid])
					}
				})

				t.Run("single color", func(t *testing.T) {
					var first color.RGBA
					for x := rows[mid].lo; x <= rows[mid].hi; x++ {
						c := lit.RGBAAt(x, mid)
						if x == rows[mid].lo {
							first = c
						} else if c != first {
							t.Errorf("indicator not one color at y=%d: x=%d is %v, x=%d is %v",
								mid, rows[mid].lo, first, x, c)
							break
						}
					}
				})

				t.Run("stops above chrome margin", func(t *testing.T) {
					if margin := bodyBottom - int(theme.Space8); bottom >= margin {
						t.Errorf("indicator reaches y=%d, into the chrome margin from y=%d", bottom, margin)
					}
				})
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
}
