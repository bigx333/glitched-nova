package orchestrator

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// Issue #73: a Captain run whose last tool call restarts the hub dies
// mid-stream. RecoverOnBoot aborted the run but left its assistant message
// "streaming" and its in-flight tool item "running", so the UI kept the
// processing indicator forever. Mirrors run fc8837ea in the live DB: user
// message, an earlier assistant segment already completed, a streaming segment
// with text, and a still-running Bash item. A streaming message from an older
// restart (run already aborted) must be healed too.
func TestEngine_RecoverOnBootFinalisesStreamingMessages(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Captain"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	now := time.Now().UTC()
	newRun := func(ordinal int, status protocol.RunStatus) protocol.Run {
		t.Helper()
		run, err := st.CreateRun(ctx, protocol.Run{
			ThreadID: th.ID, Ordinal: ordinal, ProviderID: provider.MockDriverID,
			ModelID: "mock-fast", Status: status, StartedAt: now,
		})
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		return run
	}
	newMsg := func(runID string, role protocol.MessageRole, status, text string) protocol.Message {
		t.Helper()
		m, err := st.CreateMessage(ctx, protocol.Message{
			ThreadID: th.ID, RunID: runID, Role: role, Status: status, Text: text,
		})
		if err != nil {
			t.Fatalf("CreateMessage: %v", err)
		}
		return m
	}

	oldRun := newRun(1, protocol.RunStatusAborted)
	oldStuck := newMsg(oldRun.ID, protocol.RoleAssistant, "streaming", "left by an earlier restart")

	run := newRun(2, protocol.RunStatusRunning)
	if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, run.ID, false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState: %v", err)
	}
	newMsg(run.ID, protocol.RoleUser, "complete", "install the latest and rebase #63 please")
	done := newMsg(run.ID, protocol.RoleAssistant, "complete", "")
	stuck := newMsg(run.ID, protocol.RoleAssistant, "streaming", "Building the app, then checking every crew is idle before restarting.")
	doneItem, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
		ThreadID: th.ID, RunID: run.ID, MessageID: stuck.ID, Ordinal: 25,
		Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, ToolName: "Bash", Title: "Bash",
	})
	if err != nil {
		t.Fatalf("UpsertTurnItem done: %v", err)
	}
	runningItem, err := st.UpsertTurnItem(ctx, protocol.TurnItem{
		ThreadID: th.ID, RunID: run.ID, MessageID: stuck.ID, Ordinal: 26,
		Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseRunning, ToolName: "Bash", Title: "Bash",
	})
	if err != nil {
		t.Fatalf("UpsertTurnItem running: %v", err)
	}

	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	rep, err := eng.RecoverOnBoot(ctx)
	if err != nil {
		t.Fatalf("RecoverOnBoot: %v", err)
	}
	if rep.AbortedRuns != 1 {
		t.Fatalf("AbortedRuns = %d, want 1", rep.AbortedRuns)
	}

	for _, tc := range []struct {
		id, want string
	}{
		{stuck.ID, "aborted"},
		{oldStuck.ID, "aborted"},
		{done.ID, "complete"},
	} {
		got, err := st.GetMessage(ctx, tc.id)
		if err != nil {
			t.Fatalf("GetMessage %s: %v", tc.id, err)
		}
		if got.Status != tc.want {
			t.Fatalf("message %s status = %q, want %q", tc.id, got.Status, tc.want)
		}
	}

	items, err := st.ListTurnItems(ctx, th.ID, run.ID)
	if err != nil {
		t.Fatalf("ListTurnItems: %v", err)
	}
	phases := map[string]protocol.TurnItemPhase{}
	for _, it := range items {
		phases[it.ID] = it.Phase
	}
	if phases[runningItem.ID] != protocol.TurnPhaseFailed {
		t.Fatalf("running item phase = %q, want failed", phases[runningItem.ID])
	}
	if phases[doneItem.ID] != protocol.TurnPhaseDone {
		t.Fatalf("done item phase = %q, want done", phases[doneItem.ID])
	}
}
