package chat

import (
	"context"
	"fmt"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	ArchivedTitle = "This thread is archived"
	Unarchive     = "Unarchive"
	Delete        = "Delete"
)

// ConfirmDelete asks whether to delete the archived thread th, and then runs del
// with what the user agreed to.
func ConfirmDelete(st *state.AppState, th *protocol.Thread, del func(how protocol.ThreadDeleteParams)) {
	if th != nil {
		st.ConfirmDeleteThreads(st.RunAsync, []string{th.ID}, fmt.Sprintf("Delete %q?", th.Title), "Its messages are deleted too.", del)
	}
}

// ArchivedNotice calls draw while the thread of an open chat is archived. The
// button that it draws calls st.BringBack, and is busy while st.BringingBack.
//
// The hub's lists leave archived threads out, so the chat asks for its own
// thread, and again whenever threads change.
func ArchivedNotice(st *state.AppState, threadID string, draw func()) {
	if threadID == "" || state.IsPendingLaunchID(threadID) {
		return
	}
	closed, asking, again := false, false, false
	ui.OnCleanup(func() { closed = true })
	gone := func() bool { return !st.ThreadListed(threadID) && !st.BringingBack(threadID) }
	var ask func()
	ask = func() {
		if asking {
			again = true
			return
		}
		asking, again = true, false
		var th protocol.Thread
		hub, run := st.OnHub(st.RunAsync)
		run(0, func(ctx context.Context) (err error) {
			th, err = hub.GetThread(ctx, threadID)
			return err
		}, func(err error) {
			asking = false
			if closed || !gone() {
				return
			}
			if err == nil && th.ID == threadID {
				st.NoteArchived(th)
			}
			if again {
				ask() // Threads changed meanwhile, so the answer may be old.
			}
		})
	}

	type look struct {
		seq       uint64
		connected bool
		gone      bool
	}
	var last protocol.Thread // as the lists had it
	ui.Watch(func() look {
		st.Track(state.DomainThreads, state.DomainConnection)
		if th, ok := st.KnownThread(threadID); ok && st.ThreadListed(threadID) {
			last = *th
		}
		return look{st.ThreadsSeq, st.Connection == state.ConnConnected, gone()}
	}, func(now, _ look) {
		if !now.gone {
			return
		}
		if _, known := st.KnownThread(threadID); !known && last.Archived {
			st.NoteArchived(last) // It was archived here, and the lists have left it out since.
		}
		if now.connected {
			ask()
		}
	})
	ui.Show(func() bool {
		st.Track(state.DomainThreads)
		th, ok := st.KnownThread(threadID)
		return ok && th.Archived
	}, draw)
}
