package thread_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// editHub keeps the edits it is sent, and answers them with answer.
type editHub struct {
	state.BaseBackend
	texts  []string
	answer  error
	preview protocol.ThreadRollbackPreview
}

func (h *editHub) Call(_ context.Context, method string, params, result any) error {
	if out, ok := result.(*protocol.ThreadRollbackPreview); ok {
		*out = h.preview
	}
	if method != protocol.MethodMessageEdit {
		return nil
	}
	h.texts = append(h.texts, params.(protocol.MessageEditParams).Text)
	return h.answer
}

// A message is edited in the message box, in all panes of its thread. What the hub
// refuses stays there, and the thread's own draft comes back in the end.
func TestEditingAMessageInTwoPanes(t *testing.T) {
	const tid = "th-edit"
	hub := &editHub{answer: errors.New("no")}
	st := state.NewAppState(hub)
	st.Sound.SetMuted(true)
	st.ActiveHub.ID = "a"
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Edits", Status: protocol.ThreadStatusIdle})
	st.ActiveMessages[tid] = []protocol.Message{{ID: "u1", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "First"}}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})
	panes := ui.NewSignal(2)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.DynamicOn(panes.Get, func(n int) {
				for i := range n {
					ui.Column().Key(i).Style(style.Grow(1), style.Basis(0), style.Height(style.Fill)).Children(func() { thread.ChatView(st, tid) })
				}
			})
		})
	}, 1600, 760)
	t.Cleanup(tt.Close)
	settle := func() {
		for range 5 {
			tt.Frame()
		}
	}
	named := func(name string) (all []ui.AccessInfo) {
		for _, n := range tt.AccessAll() {
			if n.Name == name && n.Role != ui.RoleText {
				all = append(all, n)
			}
		}
		return all
	}
	click := func(name string, pane int) {
		t.Helper()
		all := named(name)
		if len(all) <= pane {
			t.Fatalf("%d of %q; texts=%q", len(all), name, tt.Texts())
		}
		b := all[pane].Bounds
		tt.ClickAt(ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2})
		settle()
	}
	box := func() string {
		if st.EditedMessage(tid) != "" {
			return "Message"
		}
		return draftPrompt
	}
	write := func(text string) {
		t.Helper()
		click(box(), 0)
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(text)
		settle()
	}
	shows := func(when, want string, edits bool) {
		t.Helper()
		if got := st.Draft(st.DraftChat(tid)).Text; got != want || (st.EditedMessage(tid) != "") != edits {
			t.Fatalf("%s: the draft is %q, want %q; edits %q", when, got, want, st.EditedMessage(tid))
		}
		for i, b := range named(box()) {
			if b.Value != want {
				t.Fatalf("%s: message box %d has %q, want %q", when, i, b.Value, want)
			}
		}
		if n := len(named("Cancel edit")); (n > 0) != edits {
			t.Fatalf("%s: %d edits can be cancelled", when, n)
		}
	}
	settle()

	write("My own")
	panes.Set(1)
	settle()
	click("Edit", 0)
	shows("after Edit", "First", true)
	tt.Type("!") // The cursor is at its end.
	settle()
	shows("after typing", "First!", true)
	click("Send edited message", 0)
	shows("after the refusal", "First!", true)
	if got := st.ActiveMessages[tid][0].Text; got != "First" || !slices.Equal(hub.texts, []string{"First!"}) {
		t.Fatalf("the message is %q; the hub got %q", got, hub.texts)
	}

	panes.Set(0) // The thread closes.
	settle()
	panes.Set(2)
	settle()
	shows("opened again", "First!", true)
	var refuse func(error)
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		refuse = func(err error) { _ = work; done(err) }
	}
	chat.SendEdit(st, run, tid, state.ComposerDraft{Text: "First!"}, "First!")
	settle()
	if send := named("Send edited message"); len(send) != 2 || !send[0].Disabled {
		t.Fatalf("a second send is offered: %+v", send)
	}
	refuse(errors.New("no"))
	settle()
	hub.answer = nil
	write("First")
	tt.Compose("!", 1)
	click("Send edited message", 0)
	shows("after the hub took it", "My own", false)
	if len(hub.texts) != 2 || st.ActiveMessages[tid][0].Text != "First!" {
		t.Fatalf("the hub got %q", hub.texts)
	}
	click("Edit", 0)
	write("Dropped")
	click("Cancel edit", 0)
	shows("after Cancel", "My own", false)
	click("Edit", 0)
	write(" ")
	if send := named("Send edited message"); len(send) != 2 || !send[0].Disabled {
		t.Fatalf("an empty message can be sent: %+v", send)
	}
}
