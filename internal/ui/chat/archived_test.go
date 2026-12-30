package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// archiveHub has one thread. Its lists leave it out while it is archived.
type archiveHub struct {
	state.BaseBackend
	th   protocol.Thread
	gets int
	err  error
	// during runs while the hub brings the thread back.
	during func()
}

func (h *archiveHub) GetThread(context.Context, string) (protocol.Thread, error) {
	h.gets++
	return h.th, nil
}

func (h *archiveHub) ArchiveThread(_ context.Context, _ string, archived bool) error {
	if h.during != nil {
		h.during()
	}
	if h.err == nil {
		h.th.Archived = archived
	}
	return h.err
}

func TestArchivedNotice(t *testing.T) {
	h := &archiveHub{th: protocol.Thread{ID: tid, Title: "Old plans", ModelID: "m"}}
	st := state.NewAppState(h)
	st.Connection = state.ConnConnected
	list := func() { // as after any change of threads
		threads := []protocol.Thread{{ID: "other"}}
		if !h.th.Archived {
			threads = append(threads, h.th)
		}
		st.ShowThreads(threads)
		st.Touch(state.DomainThreads)
	}
	list()
	tt := ui.NewTester(func() {
		ui.Text("chat")
		ArchivedNotice(st, tid, func() { ui.Text(ArchivedTitle) })
	}, 300, 100)
	defer tt.Close()
	shows := func(want bool, when string) {
		t.Helper()
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
		if tt.HasText(ArchivedTitle) != want {
			t.Fatalf("%s: the notice shows: %v, want %v", when, !want, want)
		}
	}
	shows(false, "in the lists")
	if h.gets != 0 {
		t.Errorf("asked %d times for a thread that the lists have", h.gets)
	}

	// Another app archives it and brings it back.
	h.th.Archived = true
	list()
	shows(true, "archived elsewhere")
	if th, ok := st.FindThread(tid); !ok || th.Title != "Old plans" || th.ModelID != "m" {
		t.Errorf("the chat lost its thread: %+v", th)
	}
	h.th.Status = protocol.ThreadStatusWorking // a message to it
	list()
	shows(true, "at work")
	if th, _ := st.FindThread(tid); th.Status != protocol.ThreadStatusWorking {
		t.Errorf("its status is still %q", th.Status)
	}
	h.th.Archived = false
	list()
	shows(false, "brought back elsewhere")

	// It is archived here: the notice stays as the lists leave it out, also offline.
	st.UpdateThreadCopies(tid, func(th *protocol.Thread) { th.Archived = true })
	st.Touch(state.DomainThreads)
	shows(true, "archived here")
	h.th.Archived, st.Connection = true, state.ConnDisconnected
	list()
	shows(true, "archived here, and offline")
	st.Connection = state.ConnConnected

	// The hub refuses to bring it back, and then does.
	h.err = errors.New("no space")
	st.BringBack(tid)
	shows(true, "refused")
	if n := len(st.Toasts); n != 1 || st.Toasts[0].Title != "Not unarchived" || st.BringingBack(tid) {
		t.Errorf("toasts %+v, busy %v", st.Toasts, st.BringingBack(tid))
	}
	h.err = nil
	h.during = func() {
		if !st.BringingBack(tid) {
			t.Error("the button isn't busy")
		}
	}
	st.BringBack(tid)
	shows(false, "brought back here")
	if th, ok := st.FindThread(tid); !ok || th.Archived || !st.ThreadListed(tid) || len(st.Archived.List) != 0 {
		t.Errorf("the thread is %+v, archived ones %+v", th, st.Archived.List)
	}
	list()
	shows(false, "in the lists again")
}

// What another app did meanwhile is newer than the hub's answer to Unarchive.
func TestUnarchiveAnsweredLate(t *testing.T) {
	for name, meanwhile := range map[string]func(*state.AppState){
		"archived again": func(st *state.AppState) { st.Threads = nil; st.ThreadsSeq++ },
		"deleted":        func(st *state.AppState) { st.RemoveThread(tid) },
	} {
		h := &archiveHub{th: protocol.Thread{ID: tid, Archived: true}}
		st := state.NewAppState(h)
		st.NoteArchived(h.th)
		h.during = func() { meanwhile(st) }
		st.BringBack(tid)
		if st.ThreadListed(tid) {
			t.Errorf("%s: the thread is back in the lists", name)
		}
	}
}
