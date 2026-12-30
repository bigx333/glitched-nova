package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A draft stays until the hub takes it or the user cancels it. A refused save is
// the draft again, but for what the user typed since.
func TestDraftsOfAMessage(t *testing.T) {
	refused := errors.New("no")
	for _, c := range []struct {
		name   string
		during func(d *state.MessageDraft) // while B is being saved
		answer error
		want   string
	}{
		{"taken", nil, nil, "now"},
		{"refused", nil, refused, "B"},
		{"typed on, taken", func(d *state.MessageDraft) { d.Text.Set("C") }, nil, "C"},
		{"typed on, refused", func(d *state.MessageDraft) { d.Text.Set("C") }, refused, "C"},
		{"cancelled, taken", CancelEdit, nil, "now"},
		{"cancelled, refused", CancelEdit, refused, "B"},
	} {
		st := state.NewAppState(deaf{})
		m := protocol.Message{ID: "m", Role: protocol.RoleUser, Text: "A"}
		st.ActiveMessages[tid] = []protocol.Message{m}
		d := BeginEdit(st, tid, m)
		if d.Text.Peek() != "A" {
			t.Fatalf("%s: begins with %q", c.name, d.Text.Peek())
		}
		d.Text.Set("B")
		d.Edited = true
		var answers []func(error)
		save := func() {
			SaveDraft(st, func(_ time.Duration, _ func(context.Context) error, done func(error)) {
				answers = append(answers, done)
			}, tid, "m")
		}
		save()
		save()
		if len(answers) != 1 || CanSave(d) {
			t.Fatalf("%s: %d saves at once, another offered: %v", c.name, len(answers), CanSave(d))
		}
		if c.during != nil {
			c.during(d)
		}
		answers[0](c.answer)
		m.Text = "now"
		if got := BeginEdit(st, tid, m).Text.Peek(); got != c.want || !CanSave(d) {
			t.Errorf("%s: Edit begins with %q, want %q", c.name, got, c.want)
		}
		st.ResetForHubSwitch()
		if got := BeginEdit(st, tid, m).Text.Peek(); got != "now" {
			t.Errorf("%s: another hub has the draft %q", c.name, got)
		}
	}
}

// The app may learn only after it started that it is on another hub.
func TestDraftsEndWithTheirHubOrThread(t *testing.T) {
	for name, end := range map[string]func(st *state.AppState){
		"hub":    func(st *state.AppState) { st.ApplyHubProfiles([]state.HubProfileView{{ID: "b"}}, "b") },
		"thread": func(st *state.AppState) { st.RemoveThread(tid) },
	} {
		st := state.NewAppState(deaf{})
		st.ActiveHub.ID = "a"
		m := protocol.Message{ID: "m", Role: protocol.RoleUser, Text: "A"}
		d := BeginEdit(st, tid, m)
		d.Text.Set("B")
		d.Edited = true
		end(st)
		if got := BeginEdit(st, tid, m).Text.Peek(); got != "A" {
			t.Errorf("%s: the draft is still %q", name, got)
		}
	}
}
