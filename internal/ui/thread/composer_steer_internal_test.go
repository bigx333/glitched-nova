package thread

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestComposerCanSteerUsesRunningProvider(t *testing.T) {
	st := state.NewAppState(nil)
	st.Providers = []protocol.ProviderInfo{
		{ID: "steers", Available: true, Capabilities: protocol.ProviderCapabilities{SteerInFlight: true}},
		{ID: "no-steer", Available: true},
	}
	th := protocol.Thread{ID: "thr_1", ProviderID: "no-steer"}
	st.Threads = []protocol.Thread{th}
	// The composer has another provider picked for the next message.
	cs := newComposerState()
	cs.ProviderID.Set("steers")

	if !composerCanSteer(st, cs, th.ID) {
		t.Fatal("idle thread: composer's provider pick should decide")
	}

	st.Threads[0].ActiveRunID = "run_1"
	st.Threads[0].Status = protocol.ThreadStatusWorking
	if composerCanSteer(st, cs, th.ID) {
		t.Fatal("running thread: the running provider can't steer, so the composer must queue")
	}
	if got := busyDeliveryFor(st, cs, th.ID); got != "queue" {
		t.Fatalf("busyDeliveryFor = %q, want queue", got)
	}

	st.Threads[0].ProviderID = "steers"
	cs.ProviderID.Set("no-steer")
	if !composerCanSteer(st, cs, th.ID) {
		t.Fatal("running thread: the running provider steers, regardless of the composer pick")
	}
}
