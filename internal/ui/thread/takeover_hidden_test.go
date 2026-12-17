package thread

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// A permission card kept mounted but hidden must not take the window-wide
// request.allow key: ⌘Enter approves only the card the user can see.
func TestPermissionShortcutOnlyApprovesVisibleCard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hide    func(t *testing.T, st *state.AppState, tt *ui.Tester, tid string)
		approve bool
	}{
		{name: "visible", hide: func(*testing.T, *state.AppState, *ui.Tester, string) {}, approve: true},
		{name: "crew map open", hide: func(t *testing.T, _ *state.AppState, tt *ui.Tester, _ string) {
			if err := tt.Click("Crew"); err != nil {
				t.Fatalf("open crew: %v", err)
			}
		}},
		{name: "overview expanded", hide: func(_ *testing.T, st *state.AppState, _ *ui.Tester, tid string) {
			st.ToggleExpandPane(tid, "side")
		}},
		{name: "other tab active", hide: func(_ *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			st.NewTab(state.Route{Kind: state.RouteThread, ID: "th-other"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			st.Sound.SetMuted(true)
			tid := "th-perm-hidden"
			now := time.Now()
			st.UpsertThread(protocol.Thread{ID: tid, Title: "Captain", Kind: protocol.ThreadKindCaptain, Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
			st.ActiveRequests[tid] = []protocol.RuntimeRequest{{ID: "req-p", ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash", ToolName: "Bash", CreatedAt: now}}
			st.NewTab(state.Route{Kind: state.RouteThread, ID: tid})
			tt := ui.NewTester(func() {
				theme.ApplyTheme(true, s.Color{})
				ThreadWorkspaceView(st, tid, nil)
			}, 1280, 800)
			tt.Frame()
			if !tt.HasText("Allow Bash") {
				t.Fatalf("permission card not shown; texts=%q", tt.Texts())
			}
			tc.hide(t, st, tt, tid)
			tt.Frame()
			tt.Key(ui.Cmd, ui.KeyEnter)
			tt.Frame()
			approved := st.ActiveRequests[tid][0].Status == protocol.RequestStatusResolved
			if approved != tc.approve {
				t.Fatalf("⌘Enter approved=%v, want %v", approved, tc.approve)
			}
		})
	}
}
