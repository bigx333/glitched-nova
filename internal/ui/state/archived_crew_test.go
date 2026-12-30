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
