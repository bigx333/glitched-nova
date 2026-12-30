package chat

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// What happens between the moment that calls for a step of the jump and the
// step itself counts: Row is asked in both, so its first call is in between.
func TestJumpGoesByHowThingsAreNow(t *testing.T) {
	follow := func(st *state.AppState, hist *History, row int, meanwhile func()) (shown int) {
		st.JumpToMessage(tid, "m9")
		tt := ui.NewTester(func() {
			c, first := ui.Current(), true
			Jump{
				Thread: tid, History: func() *History { return hist },
				Row: func(string) int {
					if first {
						first = false
						c.Post(meanwhile)
					}
					return row
				},
				Show:    func(int) { shown++ },
				Loading: func() bool { return false },
				Older:   func() {},
			}.Watch(st)
			ui.Text("chat")
		}, 100, 100)
		tt.Advance(100 * time.Millisecond)
		return shown
	}

	st, hist := newChat(t, &hub{answers: []answer{{res: page(false, "hello")}}})
	hist.Ensure()
	if n := follow(st, hist, 0, func() { st.ClearPendingMessageJump(tid) }); n != 0 {
		t.Error("a chat that was opened at its end meanwhile still goes to the message")
	}

	// Offline without earlier messages, and back online before the step: the
	// messages are to load first.
	own := page(true, "old")
	st, hist = newChat(t, &hub{own: &own, answers: []answer{{res: page(false, "old", "new")}}})
	st.Connection = state.ConnReconnecting
	hist.Ensure()
	follow(st, hist, -1, func() { st.Connection = state.ConnConnected })
	if st.PendingMessageJumpFor(tid) != "m9" || len(st.Toasts) != 0 {
		t.Errorf("the jump was given up while the messages load: %+v", st.Toasts)
	}
}
