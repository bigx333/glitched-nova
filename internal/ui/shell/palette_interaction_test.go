package shell_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func openTestPalette(t *testing.T) (*state.AppState, *ui.Tester) {
	t.Helper()
	st := seedTestState()
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 980, 640)
	t.Cleanup(tt.Close)
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Advance(300 * time.Millisecond)
	if !st.CommandPalette.Open {
		t.Fatal("palette did not open")
	}
	return st, tt
}

func TestPaletteSelectionFollowsKeyboard(t *testing.T) {
	st, tt := openTestPalette(t)
	assertVisible := func() {
		t.Helper()
		for _, a := range tt.AccessAll() {
			if a.Selected && a.Role == ui.RoleListItem {
				if a.Bounds.H < 35 || a.Bounds.Y < 110 || a.Bounds.Y+a.Bounds.H > 515 {
					t.Fatalf("selected result %q at index %d clipped: %+v", a.Name, st.CommandPalette.SelectedIndex, a.Bounds)
				}
				return
			}
		}
		t.Fatalf("no selected result for index %d", st.CommandPalette.SelectedIndex)
	}
	assertVisible()
	tt.Key(0, ui.KeyUp)
	if st.CommandPalette.SelectedIndex < 10 {
		t.Fatal("Up did not wrap to the end of the list")
	}
	assertVisible()
	tt.Key(0, ui.KeyDown)
	if st.CommandPalette.SelectedIndex != 0 {
		t.Fatal("Down did not wrap to the first result")
	}
	assertVisible()
	for range 12 {
		tt.Key(0, ui.KeyDown)
		assertVisible()
	}
	tt.Type("kind:issue")
	assertVisible()
	assertReactiveClean(t, tt)
}

func TestPaletteFiltersFocusAndReplace(t *testing.T) {
	st, tt := openTestPalette(t)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		if got := st.CommandPalette.Query; got != want {
			t.Fatalf("query = %q, want %q", got, want)
		}
	}
	tt.Type("café")
	click("Filter by kind")
	tt.Type("thread")
	check("café kind:thread")
	click("Filter by project")
	tt.Type("nova")
	check("café kind:thread project:nova")
	click("Filter by kind")
	tt.Type("issue")
	check("café kind:issue project:nova")
	click("Clear search")
	check("")
	click("Toggle actions")
	tt.Type("New")
	check("> New")
	click("Toggle actions")
	check("New")
	assertReactiveClean(t, tt)
}
