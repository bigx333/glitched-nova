package chat

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// deaf refuses every call.
type deaf struct{ state.BaseBackend }

func (deaf) Call(context.Context, string, any, any) error { return errors.New("no") }

// away is the backend while the app has no hub.
type away struct{ state.BaseBackend }

func withID(m protocol.Message, id string) protocol.Message {
	m.ID, m.VersionCount = id, 3
	return m
}

func TestActions(t *testing.T) {
	user := protocol.Message{ID: "m", Role: protocol.RoleUser, Text: "x"}
	sending := withID(user, "unsaved-user-1")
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
		{tid, sending, []Action{Copy}},
		{tid, withID(user, ""), []Action{Copy}},
		{tid, protocol.Message{ID: "m", Role: protocol.RoleUser}, []Action{Edit, Retry, Fork}},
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
	version := func(st *state.AppState, run state.RunCall) { SwitchVersion(st, run, tid, "m", 1) }
	edit := func(st *state.AppState, run state.RunCall) { EditMessage(st, run, tid, "m", " c ", nil) }
	for name, c := range map[string]struct {
		do  func(*state.AppState, state.RunCall)
		hub state.Backend
	}{
		"version": {version, deaf{}}, "version without a hub": {version, away{}},
		"edit": {edit, deaf{}}, "edit without a hub": {edit, away{}},
	} {
		st, do := state.NewAppState(c.hub), c.do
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

// Something newer than a change that the hub then refuses stays, and in any
// case the messages are read again.
func TestRefusedChangeLeavesNewerOnes(t *testing.T) {
	st := state.NewAppState(deaf{})
	st.ActiveMessages[tid] = []protocol.Message{{ID: "m", Role: protocol.RoleUser, Text: "a", Status: "queued"}}
	var answers []bool
	refuse := func(meanwhile func(m *protocol.Message)) string {
		gaps := st.TextGaps(tid)
		EditMessage(st, func(_ time.Duration, work func(context.Context) error, done func(error)) {
			meanwhile(&st.ActiveMessages[tid][0])
			done(work(context.Background()))
		}, tid, "m", "b", func(ok bool) { answers = append(answers, ok) })
		if st.TextGaps(tid) == gaps {
			t.Error("the messages aren't read again")
		}
		return st.ActiveMessages[tid][0].Text
	}
	if got := refuse(func(m *protocol.Message) { m.Status = "complete" }); got != "a" || st.ActiveMessages[tid][0].Status != "complete" {
		t.Errorf("shows %q, %+v", got, st.ActiveMessages[tid][0])
	}
	if got := refuse(func(m *protocol.Message) { m.Text, m.UpdatedAt = "newer", time.Now().Add(time.Second) }); got != "newer" {
		t.Errorf("shows %q in place of what is newer", got)
	}
	if !slices.Equal(answers, []bool{false, false}) {
		t.Errorf("told %v of whether the hub took them", answers)
	}
}

// The hub doesn't know a message that is being sent.
func TestNothingIsAskedOfAMessageBeingSent(t *testing.T) {
	st := state.NewAppState(deaf{})
	id := "unsaved-user-1"
	st.ActiveMessages[tid] = []protocol.Message{{ID: id, Role: protocol.RoleUser, Text: "a", VersionCount: 2}}
	run := func(time.Duration, func(context.Context) error, func(error)) { t.Error("the hub is asked") }
	told := false
	EditMessage(st, run, tid, id, "b", func(ok bool) { told = !ok })
	SwitchVersion(st, run, tid, id, 1)
	RetryMessage(st, run, tid, id)
	ForkThread(st, run, tid, id, nil, nil)
	if !told || st.ActiveMessages[tid][0].Text != "a" || len(st.Toasts) == 0 {
		t.Errorf("%+v, toasts %+v", st.ActiveMessages[tid], st.Toasts)
	}
}

// A second retry would stop the first.
func TestOneRetryAtATime(t *testing.T) {
	st := state.NewAppState(deaf{})
	var answer func(error)
	asked := 0
	run := func(_ time.Duration, _ func(context.Context) error, done func(error)) { asked++; answer = done }
	RetryMessage(st, run, tid, "m1")
	RetryMessage(st, run, tid, "m1")
	RetryMessage(st, run, tid, "m2")
	if asked != 1 || st.CanRetry(tid) {
		t.Errorf("asked %d times, another one is offered: %v", asked, st.CanRetry(tid))
	}
	answer(errors.New("no"))
	if RetryMessage(st, run, tid, "m1"); asked != 2 {
		t.Error("it can't be tried again")
	}
	st.ResetForHubSwitch()
	if RetryMessage(st, run, tid, "m1"); asked != 3 {
		t.Error("the retry of another hub is in the way")
	}
	st.SetActiveHub(state.HubProfileView{ID: "one"})
	RetryMessage(st, run, tid, "m1")
	was := asked
	st.SetActiveHub(state.HubProfileView{ID: "two"}) // As the list of hubs arrives.
	if RetryMessage(st, run, tid, "m1"); asked != was+1 {
		t.Error("the retry of the hub before is in the way")
	}
}
