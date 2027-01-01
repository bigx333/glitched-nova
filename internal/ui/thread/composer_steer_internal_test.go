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

	// Managed subagents always queue busy input on the daemon, so the composer must match.
	st.Threads[0].Kind = protocol.ThreadKindSubagent
	st.Threads[0].Subagent = &protocol.SubagentSummary{Path: "1", Status: protocol.SubagentStatusWorking}
	if composerCanSteer(st, cs, th.ID) {
		t.Fatal("managed subagent: composer must not offer Steer")
	}
	if got := busyDeliveryFor(st, cs, th.ID); got != "queue" {
		t.Fatalf("managed subagent busyDeliveryFor = %q, want queue", got)
	}
}

func TestComposerCanSteerAtRunStart(t *testing.T) {
	st := state.NewAppState(nil)
	st.SetProviders([]protocol.ProviderInfo{{ID: "p", Capabilities: protocol.ProviderCapabilities{SteerInFlight: true}}})
	st.UpsertThread(protocol.Thread{ID: "t", PermissionMode: protocol.PermissionSupervised})
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaRunStart, ThreadID: "t", RunID: "r",
		RunStart: &protocol.RunStartDelta{RunID: "r", ProviderID: "p", LivePermissionMode: protocol.PermissionSupervised},
	}})
	th, _ := st.FindThread("t")
	if th.LivePermissionMode != protocol.PermissionSupervised || st.AccessNotice("t") != "" || !composerCanSteer(st, newComposerState(), "t") {
		t.Fatalf("at run start: live %q, notice %q", th.LivePermissionMode, st.AccessNotice("t"))
	}
}
