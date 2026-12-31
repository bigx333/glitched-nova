package mobile

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type phoneReadHub struct {
	*mockMobileBackend
	read []string
}

func (h *phoneReadHub) SawThread(_ context.Context, id string, _ *time.Time) error {
	h.read = append(h.read, id)
	return nil
}

func TestOpeningAChatTakesItsMarkAway(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	hub := &phoneReadHub{mockMobileBackend: &mockMobileBackend{}}
	st.Backend = hub
	at := time.Now()
	st.Threads = []protocol.Thread{
		{ID: "t1", Title: "Paste an image", UnreadCount: 1, AnsweredAt: &at, UpdatedAt: at},
		{ID: "t2", Title: "Rename a project", UnreadCount: 1, AnsweredAt: &at, UpdatedAt: at},
	}
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched, sh.ActiveTab = true, true, TabInbox
	tt := newPhoneTester(t, st, sh)
	t.Cleanup(tt.Close)
	check := func(when string, first, calls int) {
		t.Helper()
		advanceFrames(tt, 300*time.Millisecond)
		one, _ := st.FindThread("t1")
		two, _ := st.FindThread("t2")
		if one.UnreadCount != first || two.UnreadCount != 1 || len(hub.read) != calls {
			t.Errorf("%s: %d and %d unread, and the hub heard of %q", when, one.UnreadCount, two.UnreadCount, hub.read)
		}
	}
	if th, _ := st.FindThread("t1"); threadStatus(st, *th) != StatusUnread {
		t.Error("the list shows no mark")
	}
	check("in the list", 1, 0)
	sh.openThread(st, "t1")
	check("opened", 0, 1)
	st.SetAway(true)
	later := at.Add(time.Minute)
	st.UpdateThreadCopies("t1", func(th *protocol.Thread) { th.UnreadCount, th.AnsweredAt = 1, &later })
	st.Touch(state.DomainThreads)
	check("answered while the phone was away", 1, 1)
	st.SetAway(false)
	check("back in the app", 0, 2)
	// LIST-01. A new answer while the chat is in front leaves no mark.
	latest := later.Add(time.Minute)
	st.UpdateThreadCopies("t1", func(th *protocol.Thread) { th.UnreadCount, th.AnsweredAt = 1, &latest })
	check("answered in front of the user", 0, 3)
}
