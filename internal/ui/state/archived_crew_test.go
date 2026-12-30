package state

import (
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
