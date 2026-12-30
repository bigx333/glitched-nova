package pages_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// TestPageToolbarsFitMinimumWindow checks each page bar at the minimum
// window width and at a wide one, with the sidebar open: every control is
// inside the window and none covers another.
func TestPageToolbarsFitMinimumWindow(t *testing.T) {
	pagesUnderTest := []struct {
		name     string
		route    state.Route
		controls []string
	}{
		{"Threads", state.Route{Kind: state.RouteThreads},
			[]string{"Group threads", "Search threads by title, code, branch...", "Project", "Provider", "Tag", "Folder", "New Thread"}},
		{"Issues", state.Route{Kind: state.RouteIssues},
			[]string{"Issues view mode", "Search issues (code, title, assignee)...", "Priority", "State", "Label", "New Issue"}},
		{"Pulls", state.Route{Kind: state.RoutePulls},
			[]string{"Filter PRs by title, branch, repo...", "Refresh", "New PR"}},
		{"Automations", state.Route{Kind: state.RouteAutomations},
			[]string{"Automation status", "Search automations...", "Project", "New Automation"}},
		{"Drive", state.Route{Kind: state.RouteDrive, ID: "vol-user-1"},
			[]string{"User", "Thread", "New Volume", "Refresh", "History", "Upload"}},
		{"Drive skills", state.Route{Kind: state.RouteDrive, Section: "skills"},
			[]string{"Files", "Memory (1)", "Skills (1)", "MCP Servers (1)", "Search skills..."}},
		{"Drive MCP", state.Route{Kind: state.RouteDrive, Section: "mcp"},
			[]string{"Files", "Memory (1)", "Skills (1)", "MCP Servers (1)", "Search MCP servers & templates..."}},
	}
	for _, pg := range pagesUnderTest {
		t.Run(pg.name, func(t *testing.T) {
			st := seedPagesTestStateWithBackend(newRecordingBackend())
			routes := newTestPages().RouteRenderer()
			tt := ui.NewTester(func() { shell.RootView(st, routes) }, 900, 700)
			t.Cleanup(tt.Close)
			st.Navigate(pg.route)
			tt.Frame()

			assertToolbarFits(t, "900pt", 900, pg.controls, toolbarBoxes(t, tt, pg.controls))

			tt.Resize(1440, 900)
			tt.Frame()
			assertToolbarFits(t, "1440pt", 1440, pg.controls, toolbarBoxes(t, tt, pg.controls))
		})
	}
}

// assertToolbarFits reports any control clipped by a window width wide or
// covering another control. Rows may wrap or tier.
func assertToolbarFits(t *testing.T, label string, width float32, names []string, boxes []ui.Rect) {
	t.Helper()
	for i, a := range boxes {
		if a.W <= 0 || a.X < 0 || a.X+a.W > width {
			t.Errorf("%s: %q is clipped at %+v", label, names[i], a)
		}
		for j := i + 1; j < len(boxes); j++ {
			if b := boxes[j]; a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
				t.Errorf("%s: %q at %+v covers %q at %+v", label, names[i], a, names[j], b)
			}
		}
	}
}

func toolbarBoxes(t *testing.T, tt *ui.Tester, names []string) []ui.Rect {
	t.Helper()
	boxes := make([]ui.Rect, len(names))
	for i, n := range names {
		a, ok := tt.AccessNamed(n)
		if !ok {
			t.Fatalf("no control named %q", n)
		}
		boxes[i] = a.Bounds
	}
	return boxes
}

// TestRowCheckShowsUnderKeyboardFocus tabs to a row's selection box while
// no row is selected or hovered: the box and its ring are drawn.
func TestRowCheckShowsUnderKeyboardFocus(t *testing.T) {
	for _, route := range []state.Route{{Kind: state.RouteThreads}, {Kind: state.RouteIssues}} {
		t.Run(string(route.Kind), func(t *testing.T) {
			st := seedPagesTestStateWithBackend(newRecordingBackend())
			routes := newTestPages().RouteRenderer()
			tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 900)
			t.Cleanup(tt.Close)
			st.Navigate(route)
			tt.Frame()

			var header, box ui.Rect
			for range 80 {
				tt.Key(0, ui.KeyTab)
				r, ok := focusedNamed(tt, "Toggle selection")
				if !ok {
					continue
				}
				if header.W == 0 {
					header = r // the list header's select-all comes first
					continue
				}
				box = r
				break
			}
			if box.W == 0 {
				t.Fatal("Tab never reached a row's selection box")
			}
			if n := colorsIn(tt, box); n < 2 {
				t.Errorf("focused row box at %+v is not drawn (%d colors)", box, n)
			}
			tt.Key(0, ui.KeyTab)
			if n := colorsIn(tt, box); n != 1 {
				t.Errorf("row box at %+v still drawn after focus left (%d colors)", box, n)
			}
		})
	}
}

func focusedNamed(tt *ui.Tester, name string) (ui.Rect, bool) {
	for _, a := range tt.AccessAll() {
		if a.Focused && a.Name == name {
			return a.Bounds, true
		}
	}
	return ui.Rect{}, false
}

// colorsIn counts the distinct pixel colors inside r.
func colorsIn(tt *ui.Tester, r ui.Rect) int {
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1440
	seen := map[[4]uint8]bool{}
	for y := int(r.Y * scale); y < int((r.Y+r.H)*scale); y++ {
		for x := int(r.X * scale); x < int((r.X+r.W)*scale); x++ {
			p := img.RGBAAt(x, y)
			seen[[4]uint8{p.R, p.G, p.B, p.A}] = true
		}
	}
	return len(seen)
}
