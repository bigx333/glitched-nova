package threads

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// seen is what the user has in front of them. Whatever of it changes, they see
// the thread anew; a mark that they set on it themselves changes none of it.
type seen struct {
	id       string
	loaded   bool
	answered int64 // when its last answer came
}

// WatchOpen has the hub note that the user read the thread that shows, as they
// open it, as they come back to the app, and as an answer comes while they look.
// open returns that thread's ID, or "", and tracks what it reads.
func WatchOpen(st *state.AppState, open func() string) {
	active := ui.Current().WindowActive()
	ui.Watch(func() seen {
		_ = st.Track(state.DomainThreads, state.DomainNav, state.DomainConnection)
		id := open()
		if id == "" || !active.Get() || st.Away || st.Connection != state.ConnConnected {
			return seen{}
		}
		now := seen{id: id}
		if th, ok := st.KnownThread(id); ok {
			now.loaded = true
			if th.AnsweredAt != nil {
				now.answered = th.AnsweredAt.UnixNano()
			}
		}
		return now
	}, func(now, _ seen) {
		if th, ok := st.KnownThread(now.id); ok && now.loaded && th.UnreadCount > 0 {
			read(st, now.id)
		}
	})
}

// read is MarkRead for a thread that the user opened, who asked for nothing: if
// the hub can't note it, the mark is back and that's all.
func read(st *state.AppState, id string) {
	th, _ := st.KnownThread(id)
	was := *th
	hub, async := st.OnHub(st.RunAsync)
	st.UpdateThreadCopies(id, func(th *protocol.Thread) { th.UnreadCount = 0 })
	async(15*time.Second, func(ctx context.Context) error { return hub.SawThread(ctx, id, was.AnsweredAt) }, func(err error) {
		if err != nil {
			st.UpdateThreadCopies(id, func(th *protocol.Thread) { undoUnread(th, protocol.Thread{}, was) })
		}
	})
}
