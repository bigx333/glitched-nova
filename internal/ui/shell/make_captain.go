package shell

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// makeCaptainItem adds Make Captain to the menu of a thread that can become one,
// or of a Captain that the hub has no record of.
func makeCaptainItem(m *ui.Menu, st *state.AppState, threadID string) {
	if th, ok := st.FindThread(threadID); ok && st.CanMakeCaptain(*th) {
		m.Item("Make Captain").OnClick(func() { st.ConfirmMakeCaptain(shellRunCall(st), threadID) })
	}
}
