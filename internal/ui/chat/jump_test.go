package chat

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// What happens between the moment that calls for a step of the jump and the
// step itself counts. Here it happens in a post that is made just before that of
// the step, by an effect made before the one of the jump.
func TestJumpGoesByHowThingsAreNow(t *testing.T) {
	type view struct {
		row  int
		list *ui.Signal[*JumpList]
	}
	follow := func(st *state.AppState, hist *History, row int, meanwhile func(*view)) (shown int, v *view, tt *ui.Tester) {
		st.JumpToMessage(tid, "m9")
		v = &view{row: row}
		tt = ui.NewTester(func() {
			c := ui.Current()
			v.list = ui.NewSignal(&JumpList{
				Show:    func(int) { shown++ },
				Loading: func() bool { return false },
				Older:   func() {},
			})
			ui.Effect(func() { c.Post(func() { meanwhile(v) }) })
			Jump{
				Thread: tid, History: func() *History { return hist },
				Row:  func(string) int { return v.row },
				List: v.list.Get,
			}.Watch(st)
			ui.Text("chat")
		}, 100, 100)
		tt.Advance(100 * time.Millisecond)
		return shown, v, tt
	}

	st, hist := newChat(t, &hub{answers: []answer{{res: page(false, "hello")}}})
	hist.Ensure()
	if n, _, _ := follow(st, hist, 0, func(*view) { st.ClearPendingMessageJump(tid) }); n != 0 {
		t.Error("a chat that was opened at its end meanwhile still goes to the message")
	}

	// Offline without earlier messages, and back online before the step: the
	// messages are to load first.
	own := page(true, "old")
	st, hist = newChat(t, &hub{own: &own, answers: []answer{{res: page(false, "old", "new")}}})
	st.Connection = state.ConnReconnecting
	hist.Ensure()
	follow(st, hist, -1, func(*view) { st.Connection = state.ConnConnected })
	if st.PendingMessageJumpFor(tid) != "m9" || len(st.Toasts) != 0 {
		t.Errorf("the jump was given up while the messages load: %+v", st.Toasts)
	}

	// The first messages are here, and their list comes up after the step.
	st, hist = newChat(t, &hub{answers: []answer{{res: page(false, "hello")}}})
	hist.Ensure()
	var list *JumpList
	_, v, tt := follow(st, hist, -1, func(v *view) {
		if list == nil {
			list, v.row = v.list.Peek(), 0
			v.list.Set(nil)
		}
	})
	if st.PendingMessageJumpFor(tid) != "m9" || len(st.Toasts) != 0 {
		t.Errorf("the jump was given up before the list came up: %+v", st.Toasts)
	}
	went := false
	v.list.Set(&JumpList{Show: func(int) { went = true }, Loading: list.Loading, Older: list.Older})
	tt.Advance(100 * time.Millisecond)
	if !went || st.PendingMessageJumpFor(tid) != "" {
		t.Error("the list came up, and doesn't go to the message")
	}
}
