package orchestrator

import (
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// Reports without a visible card must not cut the reply streaming at that
// moment in two.
func TestQuietReportsDoNotSplitStreamingReply(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{
		TextChunks: []string{"Before,", " still before,", " after."},
		StepDelay:  120 * time.Millisecond,
	})
	waitUntil(t, 3*time.Second, func() bool {
		_, text := activeSessionState(eng, th.ID)
		return text != ""
	}, "reply did not start")

	params := buildCrewBatchNotificationParams(th.ID, true, []CrewCompletionSummary{{CrewThreadID: "t-ok", Title: "Docs", Status: "completed", Summary: "done"}})
	params.SkipWake = true
	if _, err := eng.DeliverAgentNotification(ctx, params); err != nil {
		t.Fatalf("DeliverAgentNotification: %v", err)
	}
	if _, err := eng.DeliverAgentNotification(ctx, AgentNotificationParams{
		TargetThreadID: th.ID, FromTitle: "Docs", State: "working", Summary: "halfway", SkipWake: true,
	}); err != nil {
		t.Fatalf("DeliverAgentNotification: %v", err)
	}

	msgs := settledThreadMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 2 || msgs[1].Role != protocol.RoleAssistant || msgs[1].Text != "Before, still before, after." {
		t.Fatalf("reply must stay one message:%s", dumpMessages(msgs))
	}
}
