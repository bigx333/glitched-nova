package provider

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// collectCodexTurnUsage runs one turn and returns the last UsageUpdate seen
// before turn/completed, which is what the engine records for the run.
func collectCodexTurnUsage(t *testing.T, sess Session, prompt string) *UsageUpdateEvent {
	t.Helper()
	if err := sess.SendTurn(context.Background(), TurnInput{Text: prompt}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}
	var last *UsageUpdateEvent
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-sess.Events():
			if !ok {
				t.Fatalf("codex events closed early")
			}
			switch e.Kind {
			case EventUsageUpdate:
				last = e.UsageUpdate
			case EventTurnCompleted:
				if last == nil {
					t.Fatalf("turn completed without a usage update")
				}
				return last
			}
		case <-deadline:
			t.Fatalf("timeout waiting for codex turn")
		}
	}
}

func TestCodexUsageIsRunScopedNotThreadCumulative(t *testing.T) {
	adapter := helperCodexAdapter(t, "codex")
	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_codex_usage",
		RunID:    "run_codex_usage",
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	// Each "two_responses" turn adds responses (in 1000, out 100) and
	// (in 1300, out 50) to the fake thread's cumulative total.
	run1 := collectCodexTurnUsage(t, sess, "two_responses")
	run2 := collectCodexTurnUsage(t, sess, "two_responses")

	want := protocol.TokenUsage{InputTokens: 2300, CacheReadTokens: 1900, OutputTokens: 150, TotalTokens: 2450}
	if run1.Usage != want {
		t.Fatalf("run 1 usage = %+v, want %+v", run1.Usage, want)
	}
	if run2.Usage != want {
		t.Fatalf("run 2 usage = %+v, want %+v (thread total leaked into the run)", run2.Usage, want)
	}
	// Ledger total for the thread = sum of runs = Codex's final thread total.
	if got := run1.Usage.TotalTokens + run2.Usage.TotalTokens; got != 4900 {
		t.Fatalf("thread ledger total = %d, want 4900", got)
	}

	// Context use is the newest response (1300 in + 50 out), not the
	// thread total.
	for i, u := range []*UsageUpdateEvent{run1, run2} {
		cu := u.ContextUsage
		if cu == nil || cu.UsedTokens != 1350 || cu.LimitTokens != 10000 || math.Abs(cu.PercentUsed-13.5) > 1e-9 {
			t.Fatalf("run %d context usage = %+v, want 1350/10000 (13.5%%)", i+1, cu)
		}
	}
}

func TestCodexUsageDelta(t *testing.T) {
	last := protocol.TokenUsage{InputTokens: 300, OutputTokens: 20, TotalTokens: 320}
	total := protocol.TokenUsage{InputTokens: 90000, OutputTokens: 4000, TotalTokens: 94000}

	// First update after resuming a long thread: no baseline, so only the
	// newest response counts, not the whole history.
	if got := codexUsageDelta(nil, total, last); got != last {
		t.Fatalf("resume delta = %+v, want last %+v", got, last)
	}
	prev := protocol.TokenUsage{InputTokens: 89000, OutputTokens: 3900, TotalTokens: 92900}
	want := protocol.TokenUsage{InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}
	if got := codexUsageDelta(&prev, total, last); got != want {
		t.Fatalf("delta = %+v, want %+v", got, want)
	}
	// A total that went backwards (thread reset/compaction) falls back to last.
	if got := codexUsageDelta(&total, prev, last); got != last {
		t.Fatalf("regressed total delta = %+v, want last %+v", got, last)
	}
}

func TestCodexLastOnlyUsageDoesNotClobberTotalBaseline(t *testing.T) {
	sess := &codexSession{
		activeTurnID: "turn-1",
		events:       make(chan AgentEvent, 8),
	}
	send := func(raw string) UsageUpdateEvent {
		sess.handleUsageNotification(json.RawMessage(raw), []byte(raw))
		ev := <-sess.events
		return *ev.UsageUpdate
	}

	u1 := send(`{"tokenUsage":{"total":{"inputTokens":1000,"outputTokens":100,"totalTokens":1100},"last":{"inputTokens":1000,"outputTokens":100,"totalTokens":1100}}}`)
	if u1.Usage.TotalTokens != 1100 {
		t.Fatalf("first update = %+v, want 1100", u1.Usage)
	}
	// A Last-only frame must not reset usageTotal to zero.
	u2 := send(`{"tokenUsage":{"last":{"inputTokens":200,"outputTokens":10,"totalTokens":210}}}`)
	if u2.Usage.TotalTokens != 1310 {
		t.Fatalf("last-only update = %+v, want 1310", u2.Usage)
	}
	u3 := send(`{"tokenUsage":{"total":{"inputTokens":1500,"outputTokens":150,"totalTokens":1650},"last":{"inputTokens":500,"outputTokens":50,"totalTokens":550}}}`)
	if u3.Usage.TotalTokens != 1860 {
		t.Fatalf("next total update = %+v, want 1860 (preserved 1100 baseline)", u3.Usage)
	}
}

// codexUsageBreakdown builds a TokenUsageBreakdown payload (total = in + out).
func codexUsageBreakdown(in, out int64) map[string]any {
	return map[string]any{
		"inputTokens":           in,
		"cachedInputTokens":     0,
		"outputTokens":          out,
		"reasoningOutputTokens": 0,
		"totalTokens":           in + out,
	}
}

func codexTokenUsagePayload(total, last map[string]any) map[string]any {
	tu := map[string]any{"total": total, "modelContextWindow": 10000}
	if last != nil {
		tu["last"] = last
	}
	return tu
}

// codexUsageScript is a prompt the fake app-server answers by sending the
// during payloads, turn/completed, then the after payloads.
func codexUsageScript(t *testing.T, during, after []map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"during": during, "after": after})
	if err != nil {
		t.Fatal(err)
	}
	return "usage_script:" + string(b)
}

func startCodexUsageSession(t *testing.T) Session {
	t.Helper()
	sess, err := helperCodexAdapter(t, "codex").StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_codex_usage",
		RunID:    "run_codex_usage",
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)
	return sess
}

// runCodexTurnUsages runs one turn and returns every UsageUpdate emitted
// before turn/completed.
func runCodexTurnUsages(t *testing.T, sess Session, prompt string) []UsageUpdateEvent {
	t.Helper()
	if err := sess.SendTurn(context.Background(), TurnInput{Text: prompt}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}
	var out []UsageUpdateEvent
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-sess.Events():
			if !ok {
				t.Fatalf("codex events closed early")
			}
			switch e.Kind {
			case EventUsageUpdate:
				out = append(out, *e.UsageUpdate)
			case EventTurnCompleted:
				return out
			}
		case <-deadline:
			t.Fatalf("timeout waiting for codex turn")
		}
	}
}

func TestCodexUsageDuplicateNotificationNotDoubleCounted(t *testing.T) {
	sess := startCodexUsageSession(t)
	n := codexTokenUsagePayload(codexUsageBreakdown(1000, 100), codexUsageBreakdown(1000, 100))
	ups := runCodexTurnUsages(t, sess, codexUsageScript(t, []map[string]any{n, n}, nil))
	if len(ups) != 2 {
		t.Fatalf("got %d usage updates, want 2", len(ups))
	}
	want := protocol.TokenUsage{InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}
	if got := ups[1].Usage; got != want {
		t.Fatalf("usage after duplicate = %+v, want %+v", got, want)
	}
}

func TestCodexUsageWithNoActiveTurnIsNotEmitted(t *testing.T) {
	sess := startCodexUsageSession(t)
	// Run 1 reports 1100; a late update after turn/completed moves the
	// thread total to 1500 but belongs to no turn.
	run1 := codexUsageScript(t,
		[]map[string]any{codexTokenUsagePayload(codexUsageBreakdown(1000, 100), codexUsageBreakdown(1000, 100))},
		[]map[string]any{codexTokenUsagePayload(codexUsageBreakdown(1350, 150), codexUsageBreakdown(350, 50))},
	)
	if ups := runCodexTurnUsages(t, sess, run1); len(ups) != 1 || ups[0].Usage.TotalTokens != 1100 {
		t.Fatalf("run 1 usage updates = %+v, want one with 1100", ups)
	}

	run2 := codexUsageScript(t,
		[]map[string]any{codexTokenUsagePayload(codexUsageBreakdown(2350, 250), codexUsageBreakdown(1000, 100))},
		nil,
	)
	// The late update must not surface as a stale UsageUpdate before run 2's,
	// and must not count toward run 2.
	ups := runCodexTurnUsages(t, sess, run2)
	if len(ups) != 1 {
		t.Fatalf("run 2 got %d usage updates (%+v), want 1", len(ups), ups)
	}
	want := protocol.TokenUsage{InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}
	if got := ups[0].Usage; got != want {
		t.Fatalf("run 2 usage = %+v, want %+v", got, want)
	}
}

func TestCodexUsageResumeWithoutBaselineUsesLast(t *testing.T) {
	sess := startCodexUsageSession(t)
	// First update in this process on a long resumed thread.
	ups := runCodexTurnUsages(t, sess, codexUsageScript(t, []map[string]any{
		codexTokenUsagePayload(codexUsageBreakdown(90000, 4000), codexUsageBreakdown(1000, 100)),
	}, nil))
	if len(ups) != 1 {
		t.Fatalf("got %d usage updates, want 1", len(ups))
	}
	want := protocol.TokenUsage{InputTokens: 1000, OutputTokens: 100, TotalTokens: 1100}
	if got := ups[0].Usage; got != want {
		t.Fatalf("resumed usage = %+v, want last %+v", got, want)
	}
	if cu := ups[0].ContextUsage; cu == nil || cu.UsedTokens != 1100 {
		t.Fatalf("resumed context = %+v, want 1100 from last", cu)
	}
}

func TestCodexUsageWithoutLast(t *testing.T) {
	sess := startCodexUsageSession(t)
	ups := runCodexTurnUsages(t, sess, codexUsageScript(t, []map[string]any{
		codexTokenUsagePayload(codexUsageBreakdown(1000, 100), nil),
		codexTokenUsagePayload(codexUsageBreakdown(2300, 150), nil),
	}, nil))
	if len(ups) != 2 {
		t.Fatalf("got %d usage updates, want 2", len(ups))
	}
	// No baseline and no last: the total is all there is, but it may be the
	// whole thread, so no context reading.
	if ups[0].Usage.TotalTokens != 1100 || ups[0].ContextUsage != nil {
		t.Fatalf("first update = %+v, want usage 1100 and no context", ups[0])
	}
	// With a baseline, the delta stands in for last.
	if ups[1].Usage.TotalTokens != 2450 {
		t.Fatalf("second update usage = %+v, want 2450", ups[1].Usage)
	}
	if cu := ups[1].ContextUsage; cu == nil || cu.UsedTokens != 1350 {
		t.Fatalf("second update context = %+v, want 1350 (delta)", cu)
	}
}
