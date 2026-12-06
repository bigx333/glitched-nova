package pages_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// TestPageToolbarsFitMinimumWindow checks each page bar at the minimum
// window width, with the sidebar open: every control is inside the window
// and none covers another. At a wide window the bar stays one line.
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
	}
	for _, pg := range pagesUnderTest {
		t.Run(pg.name, func(t *testing.T) {
			st := seedPagesTestStateWithBackend(newRecordingBackend())
			routes := newTestPages().RouteRenderer()
			tt := ui.NewTester(func(c *ui.Context) { shell.RootView(c, st, routes) }, 900, 700)
			st.Navigate(pg.route)
			tt.Frame()

			boxes := toolbarBoxes(t, tt, pg.controls)
			for i, a := range boxes {
				if a.W <= 0 || a.X < 0 || a.X+a.W > 900 {
					t.Errorf("900pt: %q is clipped at %+v", pg.controls[i], a)
				}
				for j := i + 1; j < len(boxes); j++ {
					if b := boxes[j]; a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
						t.Errorf("900pt: %q at %+v covers %q at %+v", pg.controls[i], a, pg.controls[j], b)
					}
				}
			}

			tt.SetSize(1440, 900)
			tt.Frame()
			boxes = toolbarBoxes(t, tt, pg.controls)
			for i, b := range boxes {
				if b.Y+b.H/2 != boxes[0].Y+boxes[0].H/2 {
					t.Errorf("1440pt: %q at %+v is not on the line of %q at %+v", pg.controls[i], b, pg.controls[0], boxes[0])
				}
			}
		})
	}
}

func toolbarBoxes(t *testing.T, tt *ui.Tester, names []string) []ui.Rect {
	t.Helper()
	boxes := make([]ui.Rect, len(names))
	for i, n := range names {
		a, ok := tt.Access(n)
		if !ok {
			t.Fatalf("no control named %q", n)
		}
		boxes[i] = a.Bounds
	}
	return boxes
}
