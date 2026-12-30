package state

import (
	"context"
	"testing"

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
	for name, change := range map[string]func(*AppState){
		"deleted":      func(st *AppState) { st.RemoveThread("gone") },
		"brought back": func(st *AppState) { st.NoteArchived(protocol.Thread{ID: "gone"}) },
	} {
		t.Run(name, func(t *testing.T) { archivedCrewWithout(t, change) })
	}
}

func archivedCrewWithout(t *testing.T, change func(*AppState)) {
	be := &crewBackend{list: []protocol.Thread{{ID: "gone", Archived: true}, {ID: "kept", Archived: true}}}
	st := NewAppState(be)
	be.during = func() { // The answer is on its way as the thread changes.
		be.during = nil
		change(st)
	}
	st.LoadArchivedCrew("cap", "crew:a", true)
	if got := st.ArchivedCrewOf("cap").List; len(got) != 1 || got[0].ID != "kept" {
		t.Errorf("archived crew %v", got)
	}
}

type crewBackend struct {
	Backend
	list   []protocol.Thread
	during func()
}

func (b *crewBackend) Call(_ context.Context, _ string, _, result any) error {
	result.(*protocol.ThreadListResult).Threads = append([]protocol.Thread(nil), b.list...)
	if b.during != nil {
		b.during()
	}
	return nil
}
