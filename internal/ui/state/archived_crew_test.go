package state

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// A thread that only a page read can be on a machine that sleeps too.
func TestReadsDeferredForAThreadThatOnlyAPageRead(t *testing.T) {
	st := NewAppState(nil)
	st.Connection = ConnConnected
	st.Sandboxes = []protocol.SandboxInstance{{ID: "sb", HostID: "sb", State: "stopped"}}
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{{ID: "kid", HostID: "sb"}}})
	if !st.ReadsDeferred("kid") || st.ReadsDeferred("parent") {
		t.Error("the page would wake the machine of the child")
	}
}

// An answer from before a thread was deleted or brought back must not list it.
func TestArchivedCrewWithoutThoseThatLeftMeanwhile(t *testing.T) {
	now := time.Now()
	thread := func(archived bool, at time.Duration) protocol.Thread {
		return protocol.Thread{ID: "one", Archived: archived, UpdatedAt: now.Add(at)}
	}
	for name, c := range map[string]struct {
		change func(*AppState)
		listed bool
	}{
		"deleted": {change: func(st *AppState) { st.RemoveThread("one") }},
		"deleted, then a late answer": {change: func(st *AppState) {
			st.RemoveThread("one")
			st.NoteArchived(thread(true, 0))
			st.NoteArchived(thread(false, -time.Minute))
		}},
		"brought back":            {change: func(st *AppState) { st.NoteArchived(thread(false, time.Minute)) }},
		"archived again since":    {change: func(st *AppState) { st.NoteArchived(thread(false, -time.Minute)) }, listed: true},
		"listed by the hub since": {change: func(st *AppState) { st.UpsertThread(thread(false, time.Minute)) }},
		"another is still there":  {change: func(st *AppState) { st.NoteArchived(protocol.Thread{ID: "two", UpdatedAt: now}) }, listed: true},
	} {
		t.Run(name, func(t *testing.T) {
			be := &crewBackend{list: []protocol.Thread{thread(true, 0)}}
			st := NewAppState(be)
			be.during = func() { c.change(st) } // The answer is on its way.
			st.LoadArchivedCrew("cap", "crew:a", true)
			if got := st.ArchivedCrewOf("cap").List; (len(got) == 1) != c.listed {
				t.Errorf("archived crew %v", got)
			}
		})
	}
}

// A late answer about a deleted thread brings it back nowhere, and an older one
// changes nothing.
func TestLateAnswerAboutAnArchivedThread(t *testing.T) {
	st, now := NewAppState(nil), time.Now()
	st.NoteArchived(protocol.Thread{ID: "one", Title: "new", Archived: true, UpdatedAt: now})
	st.NoteArchived(protocol.Thread{ID: "one", Title: "old", UpdatedAt: now.Add(-time.Minute)})
	if len(st.Archived.List) != 1 || st.Archived.List[0].Title != "new" {
		t.Errorf("after an older answer: %+v", st.Archived.List)
	}
	st.RemoveThread("one")
	st.NoteArchived(protocol.Thread{ID: "one", Archived: true, UpdatedAt: now})
	if _, ok := st.KnownThread("one"); ok || len(st.Archived.List) != 0 {
		t.Errorf("the deleted thread is back: %+v", st.Archived.List)
	}
}

// Pages, menus and chats show the latest of what a page read and the lists say.
func TestLatestOfReadAndListedThread(t *testing.T) {
	st, now := NewAppState(nil), time.Now()
	thread := func(title string, archived bool, at time.Duration) protocol.Thread {
		return protocol.Thread{ID: "one", Title: title, Archived: archived, UpdatedAt: now.Add(at)}
	}
	check := func(want string) {
		t.Helper()
		children, _ := st.CrewReadOf("parent")
		th, _ := st.KnownThread("one")
		if len(children) != 1 || children[0].Title != want || th == nil || th.Title != want {
			t.Errorf("want %q: the page has %+v, the chat %+v", want, children, th)
		}
	}
	st.NoteCrewRead("parent", CrewRead{Children: []protocol.Thread{thread("read", true, 0)}})
	check("read")
	if st.ThreadListed("one") {
		t.Error("no list has it")
	}
	st.UpsertThread(thread("listed", false, time.Minute))
	check("listed")
	st.Threads = nil // It is one of too many.
	check("listed")
	st.UpsertThread(thread("behind", false, -time.Minute))
	check("listed")
	if !st.ThreadListed("one") {
		t.Error("a list has it")
	}
}

type crewBackend struct {
	Backend
	list   []protocol.Thread
	during func()
}

func (b *crewBackend) Call(_ context.Context, _ string, _, result any) error {
	result.(*protocol.ThreadListResult).Threads = append([]protocol.Thread(nil), b.list...)
	b.during()
	return nil
}
