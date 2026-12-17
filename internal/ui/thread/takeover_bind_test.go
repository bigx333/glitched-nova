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

// The stack's state goes to the composer as the stack shows and is taken
// back as it goes, so no stack gone stays the composer's to ask.
func TestTakeoverStackUnbindsAsItGoes(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "th-bind"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Bind", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{{ID: "req-p", ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow", ToolName: "Bash", CreatedAt: now}}
	var bound *takeoverUIState
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		renderTakeoverStack(st, tid, func() bool { return false }, func() bool { return true }, func(ts *takeoverUIState) { bound = ts })
	}, 900, 600)
	tt.Frame()
	if bound == nil {
		t.Fatal("the stack showing bound no state")
	}
	st.ActiveRequests[tid] = nil
	st.Touch(state.DomainData)
	tt.Frame()
	if bound != nil {
		t.Fatal("the stack gone left its state bound")
	}
}
