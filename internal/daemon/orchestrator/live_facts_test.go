package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func liveFacts(eng *Engine, threadID string) protocol.Thread {
	th := protocol.Thread{ID: threadID}
	eng.AddLiveFacts(&th)
	return th
}

func TestThreadSaysThatItsProviderRetries(t *testing.T) {
	ctx, _, eng, th := startInterleaveThread(t, provider.MockTurnScript{WaitUntilStopped: true})
	awaitTurnSent(t, eng, th.ID)
	as := eng.liveSession(th.ID)
	send := func(ev provider.AgentEvent) { eng.handleProviderEvent(ctx, as, ev) }
	retry := provider.AgentEvent{Kind: provider.EventProviderRetry, ProviderRetry: &protocol.ProviderRetry{Attempt: 2, Of: 10, Status: 529}}
	retries := func() bool { return liveFacts(eng, th.ID).Retry != nil }

	send(retry)
	if r := liveFacts(eng, th.ID).Retry; r == nil || *r != *retry.ProviderRetry {
		t.Fatalf("retry = %+v, want %+v", r, retry.ProviderRetry)
	}
	send(provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
		ItemID: "sub", ParentID: "task", Kind: protocol.TurnItemCommand, ToolName: "Bash", Phase: protocol.TurnPhaseRunning}})
	if !retries() {
		t.Error("the step of a subagent counts as an answer of the provider")
	}
	send(provider.AgentEvent{Kind: provider.EventProviderRetry})
	if retries() {
		t.Error("the thread still retries after the provider answered")
	}
	send(retry)
	send(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{BlockID: "t1", Delta: "Hi."}})
	if retries() {
		t.Error("the thread still retries as its text comes in")
	}
	send(retry)
	send(turnEndEvent(nil))
	waitUntil(t, 10*time.Second, func() bool { return !eng.hasActiveRun(th.ID) }, "the turn did not end")
	send(retry)
	if retries() {
		t.Error("the thread retries without a turn")
	}
}

// What the user stops hasn't failed, whether the provider ends the call itself
// or leaves it open.
func TestStoppedCallsHaveNotFailed(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{WaitUntilStopped: true})
	awaitTurnSent(t, eng, th.ID)
	as := eng.liveSession(th.ID)
	call := func(id string, phase protocol.TurnItemPhase, exit *int) {
		eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
			ItemID: id, Kind: protocol.TurnItemCommand, ToolName: "Bash", Phase: phase, ExitCode: exit}})
	}
	code := 137
	call("before", protocol.TurnPhaseFailed, &code)
	call("ends", protocol.TurnPhaseRunning, nil)
	call("open", protocol.TurnPhaseRunning, nil)
	as.markStop(false)
	call("ends", protocol.TurnPhaseFailed, &code)
	if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, func() bool {
		it, err := st.GetTurnItem(ctx, "open")
		return err == nil && it.Phase == protocol.TurnPhaseFailed
	}, "the open call did not end")
	for _, id := range []string{"ends", "open"} {
		if it, err := st.GetTurnItem(ctx, id); err != nil || it.Error != protocol.ToolStopped || it.ExitCode != nil {
			t.Errorf("%s: error %q, exit code %v (%v), want stopped", id, it.Error, it.ExitCode, err)
		}
	}
	if it, err := st.GetTurnItem(ctx, "before"); err != nil || it.Error == protocol.ToolStopped || it.ExitCode == nil {
		t.Errorf("a call that failed before the stop: error %q, exit code %v (%v)", it.Error, it.ExitCode, err)
	}
}

func TestThreadNamesItsBackgroundWork(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	c.send("start suite")
	c.awaitStatus(protocol.ThreadStatusBackground)
	work := liveFacts(c.eng, c.id).Background
	if len(work) != 1 || work[0].Name != "full suite" || work[0].StartedAt.IsZero() {
		t.Fatalf("background = %+v, want the full suite", work)
	}
	if err := c.eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: c.id}); err != nil {
		t.Fatal(err)
	}
	if left := liveFacts(c.eng, c.id).Background; len(left) != 1 || left[0] != work[0] {
		t.Fatalf("lost the live task before confirmation: %+v", left)
	}
	// The remaining button still works after the wait ended.
	if err := c.eng.StopBackground(t.Context(), protocol.ThreadStopBackgroundParams{ThreadID: c.id, StopID: work[0].StopID}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(c.dir, "stops")); err != nil || string(raw) != "suite\nsuite\n" {
		t.Fatalf("stops = %q, %v", raw, err)
	}
	c.cue("drop suite")
	waitUntil(t, 5*time.Second, func() bool { return len(liveFacts(c.eng, c.id).Background) == 0 }, "the finished task is still listed")
}
