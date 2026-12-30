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

// An answer from before a deletion must not bring the thread back.
func TestArchivedCrewAskedAgainAfterADeletion(t *testing.T) {
	be := &crewBackend{list: []protocol.Thread{{ID: "gone", Archived: true}, {ID: "kept", Archived: true}}}
	st := NewAppState(be)
	be.during = func() { // The answer is on its way as the thread is deleted.
		be.during = nil
		st.RemoveThread("gone")
		be.list = be.list[1:]
	}
	st.LoadArchivedCrew("cap", "crew:a", true)
	if got := st.ArchivedCrewOf("cap").List; len(got) != 1 || got[0].ID != "kept" || be.calls != 2 {
		t.Errorf("%d calls, archived crew %v", be.calls, got)
	}
}

type crewBackend struct {
	Backend
	list   []protocol.Thread
	calls  int
	during func()
}

func (b *crewBackend) Call(_ context.Context, _ string, _, result any) error {
	b.calls++
	result.(*protocol.ThreadListResult).Threads = append([]protocol.Thread(nil), b.list...)
	if b.during != nil {
		b.during()
	}
	return nil
}
