package orchestrator

import (
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// An app whose connection dropped asks this for what became of its rollback, which may
// still be going.
func TestTheStateWaitsForARollbackThatIsGoing(t *testing.T) {
	eng, st, _ := newMockEngine(t)
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	ended := eng.threadLocks.Lock(th.ID) // as a rollback holds it
	told := make(chan error, 1)
	go func() {
		_, err := eng.RollbackState(t.Context(), th.ID)
		told <- err
	}()
	select {
	case <-told:
		t.Error("it answers during the rollback")
		ended()
		return
	case <-time.After(100 * time.Millisecond):
	}
	ended()
	if err := <-told; err != nil {
		t.Error(err)
	}
}
