package shell_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
)

// The row's actions button shows on hover. Its menu opens below the row, so
// the pointer leaves the row on the way to an item and the menu must stay open.
func TestSidebarThreadActionsMenuSurvivesPointerLeavingRow(t *testing.T) {
	st := seedTestState()
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
	}, 1440, 900)
	t.Cleanup(tt.Close)

	row, ok := tt.Find("Native shell foundation")
	if !ok {
		t.Fatalf("thread row not found; texts=%q", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: row.X + row.W/2, Y: row.Y + row.H/2})
	tt.Frame()
	if err := tt.Click("Thread actions"); err != nil {
		t.Fatalf("click thread actions: %v", err)
	}
	if !tt.HasText("Open in New Tab") {
		t.Fatal("thread actions menu did not open")
	}

	tt.MoveTo(ui.Point{X: 1200, Y: 700})
	tt.Frame()
	if !tt.HasText("Open in New Tab") {
		t.Fatal("thread actions menu closed when the pointer left the row")
	}
}
