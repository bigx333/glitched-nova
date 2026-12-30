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
	answer error
}

func (h *editHub) Call(_ context.Context, method string, params, _ any) error {
	if method != protocol.MethodMessageEdit {
		return nil
	}
	h.texts = append(h.texts, params.(protocol.MessageEditParams).Text)
	return h.answer
}

// Two panes of a thread share one draft and one save of a message, and one of
// them has the editor. What the hub refuses is there again to edit.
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
	write := func(text string) {
		t.Helper()
		click("Edit message", 0)
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(text)
		settle()
	}
	shows := func(when, want string, n int) {
		t.Helper()
		all := named("Edit message")
		if len(all) != n {
			t.Fatalf("%s: %d editors, want %d", when, len(all), n)
		}
		if got := st.MessageEdits(tid).Draft("u1").Text.Peek(); got != want {
			t.Fatalf("%s: the draft is %q, want %q", when, got, want)
		}
	}
	settle()

	click("Edit", 0)
	shows("after Edit in the left pane", "First", 1)
	write("Second")
	click("Edit", 0) // of the right pane
	shows("after Edit in the right pane", "Second", 1)
	write("Third")
	click("Save & Branch", 0)
	shows("after the refusal", "Third", 0)
	if got := st.ActiveMessages[tid][0].Text; got != "First" || !slices.Equal(hub.texts, []string{"Third"}) {
		t.Fatalf("the message is %q; the hub got %q", got, hub.texts)
	}

	click("Edit", 1)
	panes.Set(0) // The thread closes.
	settle()
	panes.Set(2)
	settle()
	shows("opened again", "Third", 0)
	click("Edit", 1)
	shows("after Edit", "Third", 1)
	var refuse func(error)
	chat.SaveDraft(st, func(_ time.Duration, _ func(context.Context) error, done func(error)) { refuse = done }, tid, "u1")
	settle()
	if save := named("Save & Branch"); len(save) != 1 || !save[0].Disabled {
		t.Fatalf("a second save is offered: %+v", save)
	}
	refuse(errors.New("no"))
	settle()
	hub.answer = nil
	click("Save & Branch", 0)
	if len(hub.texts) != 2 {
		t.Fatalf("the hub got %q", hub.texts)
	}
	click("Edit", 0)
	shows("after the hub took it", "Third", 1)
	write("Dropped")
	click("Cancel", 0)
	click("Edit", 0)
	shows("after Cancel", "Third", 1)
	write(" ")
	if save := named("Save & Branch"); len(save) != 1 || !save[0].Disabled {
		t.Fatalf("an empty message can be saved: %+v", save)
	}

	// The app may learn only now which hub it is on, with the thread on screen.
	write("Of hub a")
	st.ApplyHubProfiles([]state.HubProfileView{{ID: "b"}}, "b")
	settle()
	if n := len(named("Edit message")); n != 0 {
		t.Fatalf("%d editors are still open on another hub", n)
	}
	click("Edit", 0)
	shows("on another hub", "Third", 1)
}
