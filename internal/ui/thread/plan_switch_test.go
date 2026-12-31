package thread_test

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func planSwitch(tt *ui.Tester) (ui.AccessInfo, bool) {
	return tt.AccessByRole(ui.AccessRole(ui.RoleSwitch), thread.PlanModeName)
}

func clickPlanSwitch(t *testing.T, tt *ui.Tester, on bool) {
	t.Helper()
	sw, ok := planSwitch(tt)
	if !ok || sw.Checked != on {
		t.Fatalf("the switch is %+v, %v; want checked %v", sw, ok, on)
	}
	tt.ClickAt(ui.Point{X: sw.Bounds.X + sw.Bounds.W/2, Y: sw.Bounds.Y + sw.Bounds.H/2})
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
}

// The access picker of the message field turns plan mode on and off, and the
// button says which it is. The access from before comes back.
func TestAccessPickerSwitchesPlanMode(t *testing.T) {
	for name, tid := range map[string]string{"start page": "", "chat": "t"} {
		t.Run(name, func(t *testing.T) {
			st := state.NewAppState(&mockBackend{})
			st.Sound.SetMuted(true)
			st.Preferences.DefaultPermissions = protocol.PermissionAutoEdit
			if tid != "" {
				st.UpsertThread(protocol.Thread{ID: tid, Title: "Plan it", PermissionMode: protocol.PermissionAutoEdit, CreatedAt: time.Now(), UpdatedAt: time.Now()})
			}
			tt := ui.NewTester(func() {
				theme.ApplyTheme(true, s.Color{})
				if tid == "" {
					thread.HomeView(st)
				} else {
					thread.ChatView(st, tid)
				}
			}, 1280, 840)
			t.Cleanup(tt.Close)
			if err := tt.Click("Access: Auto-accept edits"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			clickPlanSwitch(t, tt, false)
			if _, ok := tt.AccessNamed("Access: Plan"); !ok {
				t.Fatalf("the button doesn't show plan mode; texts=%q", tt.Texts())
			}
			clickPlanSwitch(t, tt, true)
			if tid == "" {
				if _, ok := tt.AccessNamed("Access: Auto-accept edits"); !ok {
					t.Errorf("the access from before didn't come back; texts=%q", tt.Texts())
				}
			}
			if sw, ok := planSwitch(tt); !ok || sw.Checked {
				t.Errorf("after it the switch is %+v, %v", sw, ok)
			}
			if st.Preferences.DefaultPermissions != protocol.PermissionAutoEdit {
				t.Errorf("the default is now %q", st.Preferences.DefaultPermissions)
			}
		})
	}
}

// A Captain can't begin plan mode, so it has no switch.
func TestACaptainHasNoPlanSwitch(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "t", Kind: protocol.ThreadKindCaptain, Title: "Captain", PermissionMode: protocol.PermissionFullAccess, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, "t")
	}, 1280, 840)
	t.Cleanup(tt.Close)
	if err := tt.Click("Access: Full access"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := planSwitch(tt); ok || !tt.HasText("Supervised") {
		t.Errorf("switch %v; texts=%q", ok, tt.Texts())
	}
}
