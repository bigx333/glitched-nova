package shell_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Snoozes end on time in every sidebar mode, one after another, with nothing
// else happening.
func TestSnoozesEndOnTimeInEverySidebarMode(t *testing.T) {
	for _, mode := range []state.SidebarMode{state.SidebarHybrid, state.SidebarSplit, state.SidebarModeActivity} {
		t.Run(string(mode), func(t *testing.T) {
			st := seedTestState()
			st.Sidebar.Mode = mode
			st.Sidebar.CollapsedGroups = map[string]bool{"activity-snoozed": false}
			start := time.Unix(1_000_000, 0)
			st.Threads = nil
			for i := range 3 {
				until := start.Add(time.Duration(i+1)*10*time.Minute + 30*time.Second) // Between two looks at the clock.
				st.Threads = append(st.Threads, protocol.Thread{ID: fmt.Sprint("th-", i), Title: fmt.Sprint("Nap ", i), Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionSnoozed, SnoozedUntil: &until})
			}
			tt := ui.NewTester(func() { theme.ApplyTheme(true, style.Color{}); shell.RootView(st, shell.RouteRenderer{}) }, 1280, 1000) // So high that the menu covers the row, whose buttons have the same names.
			t.Cleanup(tt.Close)
			tt.Advance(40 * time.Second)
			for i := range 3 {
				// The menu is open as the snooze ends, and follows it.
				if err := tt.RightClick(fmt.Sprint("Nap ", i)); err != nil {
					t.Fatal(err)
				}
				if !tt.HasText("Back to inbox") {
					t.Fatalf("Nap %d is not snoozed; texts=%q", i, tt.Texts())
				}
				tt.Advance(10 * time.Minute)
				if !tt.HasText("Mark settled") || tt.HasText("Back to inbox") {
					t.Fatalf("the menu of Nap %d says it is snoozed after its time; texts=%q", i, tt.Texts())
				}
				tt.Key(0, ui.KeyEscape)
				tt.Frame()
				if mode != state.SidebarModeActivity {
					continue
				}
				if section, ok := tt.Find("Snoozed"); ok != (i < 2) {
					t.Fatalf("after %d snoozes ended: Snoozed section shown = %v", i+1, ok)
				} else if row, _ := tt.Find(fmt.Sprint("Nap ", i)); ok && row.Y > section.Y {
					t.Fatalf("Nap %d is still under Snoozed", i)
				}
			}
		})
	}
}
