package orchestrator

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestMixedCrewBatchCardShowsOnlyFailuresButReportsAll(t *testing.T) {
	items := []CrewCompletionSummary{
		{CrewThreadID: "t-ok", Title: "Docs", Status: "completed", Summary: "Docs published"},
		{CrewThreadID: "t-bad", Title: "Sign bundle", Status: "failed", Error: "Keystore rejected"},
	}
	p := buildCrewBatchNotificationParams("cap", true, items)
	if p.Title != "Crew failed: Sign bundle" || p.FromThreadID != "t-bad" || strings.Contains(p.Preview+p.Summary, "Docs") {
		t.Errorf("card must show only the failure: %+v", p)
	}
	if p.WakePrompt != formatCrewWakePrompt(items) || !strings.Contains(p.WakePrompt, "Docs published") {
		t.Errorf("the Captain must still get the full report, got:\n%s", p.WakePrompt)
	}
	if sub := buildCrewBatchNotificationParams("th", false, items); sub.Title != "2 subagent runs finished (1 completed, 1 failed)" {
		t.Errorf("subagent batches must not change, got %q", sub.Title)
	}
}

// A successful crew run has no visible card, so it must not cut the reply
// streaming at that moment in two.
func TestSuccessfulCrewRunDoesNotSplitStreamingReply(t *testing.T) {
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

	msgs := settledThreadMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 2 || msgs[1].Role != protocol.RoleAssistant || msgs[1].Text != "Before, still before, after." {
		t.Fatalf("reply must stay one message:%s", dumpMessages(msgs))
	}
}
