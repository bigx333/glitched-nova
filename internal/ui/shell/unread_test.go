package shell_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type readHub struct {
	state.BaseBackend
	read []string
	fail error
}

func (h *readHub) SawThread(_ context.Context, id string, answeredAt *time.Time) error {
	if answeredAt != nil {
		h.read = append(h.read, id)
	}
	return h.fail
}

func TestOpeningAThreadTakesItsMarkAway(t *testing.T) {
	st, _, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFlat)
	hub := &readHub{}
	st.Backend, st.Connection = hub, state.ConnConnected
	answer := func(id string) { // as the hub's list says it
		at := time.Now()
		st.UpdateThreadCopies(id, func(th *protocol.Thread) { th.UnreadCount, th.AnsweredAt = 1, &at })
		tt.Frame()
	}
	check := func(when, id string, unread, calls int) {
		t.Helper()
		if th, _ := st.FindThread(id); th.UnreadCount != unread || len(hub.read) != calls {
			t.Errorf("%s: %s has %d unread, and the hub heard of %q", when, id, th.UnreadCount, hub.read)
		}
	}
	answer("a")
	answer("b")
	check("in the list", "a", 1, 0)
	st.OpenOrFocusThread("a")
	tt.Frame()
	check("opened", "a", 0, 1)
	check("another opened", "b", 1, 1)
	answer("a")
	check("answered while it shows", "a", 0, 2)

	tt.SetWindowActive(false)
	answer("a")
	check("answered behind another app", "a", 1, 2)
	tt.SetWindowActive(true)
	tt.Frame()
	check("back in the app", "a", 0, 3)

	st.UpdateThreadCopies("a", func(th *protocol.Thread) { th.UnreadCount = 1 })
	tt.Frame()
	check("marked unread by the user", "a", 1, 3)

	hub.fail = errors.New("no hub")
	st.OpenOrFocusThread("b")
	tt.Advance(time.Second)
	check("the hub can't note it", "b", 1, 4)
	hub.fail = nil
	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	tt.Frame()
	st.Connection = state.ConnConnected
	st.Touch(state.DomainConnection)
	tt.Frame()
	check("connected again", "b", 0, 5)
}
