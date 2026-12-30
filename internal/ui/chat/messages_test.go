package chat

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// deaf refuses every call.
type deaf struct{ state.BaseBackend }

func (deaf) Call(context.Context, string, any, any) error { return errors.New("no") }

func TestActions(t *testing.T) {
	user := protocol.Message{Role: protocol.RoleUser, Text: "x"}
	versions := func(active, count int) protocol.Message {
		m := user
		m.ActiveVersion, m.VersionCount = active, count
		return m
	}
	for _, c := range []struct {
		thread string
		m      protocol.Message
		want   []Action
	}{
		{tid, user, []Action{Copy, Edit, Retry, Fork}},
		{tid, protocol.Message{Role: protocol.RoleUser}, []Action{Edit, Retry, Fork}},
		{"pending-1", user, []Action{Copy}},
		{tid, versions(1, 1), []Action{Copy, Edit, Retry, Fork}},
		{tid, versions(0, 3), []Action{Copy, Edit, Retry, Fork, NextVersion}},
		{tid, versions(2, 3), []Action{Copy, Edit, Retry, Fork, PreviousVersion, NextVersion}},
		{tid, versions(9, 3), []Action{Copy, Edit, Retry, Fork, PreviousVersion}},
		{tid, protocol.Message{Role: protocol.RoleAssistant, Text: "x"}, []Action{Copy, AddToChat}},
		{tid, protocol.Message{Role: protocol.RoleAssistant, Text: " "}, nil},
	} {
		if got := Actions(c.thread, c.m); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %+v: %q, want %q", c.thread, c.m, got, c.want)
		}
	}
}

// What the hub refuses is undone, also after the messages have moved.
func TestRefusedChangesAreUndone(t *testing.T) {
	for name, do := range map[string]func(*state.AppState, state.RunCall){
		"version": func(st *state.AppState, run state.RunCall) { SwitchVersion(st, run, tid, "m", 1) },
		"edit":    func(st *state.AppState, run state.RunCall) { EditMessage(st, run, tid, "m", " c ") },
	} {
		st := state.NewAppState(deaf{})
		m := protocol.Message{ID: "m", Role: protocol.RoleUser, Text: "b", ActiveVersion: 2, VersionCount: 2,
			Versions: []protocol.MessageVersion{{Index: 1, Text: "a"}, {Index: 2, Text: "b"}}}
		was := m
		st.ActiveMessages[tid] = []protocol.Message{m}
		do(st, func(timeout time.Duration, work func(context.Context) error, done func(error)) {
			if got := st.ActiveMessages[tid][0].Text; got == "b" {
				t.Errorf("%s: nothing shows yet", name)
			}
			st.ActiveMessages[tid] = append([]protocol.Message{{ID: "earlier"}}, st.ActiveMessages[tid]...)
			done(work(context.Background()))
		})
		if got := st.ActiveMessages[tid]; !reflect.DeepEqual(got[1], was) || got[0].Text != "" || len(st.Toasts) != 1 {
			t.Errorf("%s: %+v, toasts %+v", name, got, st.Toasts)
		}
	}
}
