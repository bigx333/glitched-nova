package provider

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
)

func newContextTestClaudeSession(req SessionRequest) *claudeSession {
	return &claudeSession{
		adapter:           NewClaudeAdapter(ClaudeConfig{}),
		req:               req,
		ctrl:              NewTurnControl(context.Background()),
		events:            make(chan AgentEvent, 64),
		done:              make(chan struct{}),
		blocks:            make(map[int]*claudeBlockState),
		openTools:         make(map[string]*claudeOpenTool),
		pendingRequests:   make(map[string]*claudePendingRequest),
		allowedTools:      make(map[string]bool),
		streamedTextMsgs:  make(map[string]bool),
		streamedThinkMsgs: make(map[string]bool),
		cache:             &claudeCacheState{},
	}
}

func lastContextUsage(t *testing.T, sess *claudeSession) *protocol.ContextUsage {
	t.Helper()
	var last *protocol.ContextUsage
	for len(sess.events) > 0 {
		ev := <-sess.events
		if ev.UsageUpdate != nil && ev.UsageUpdate.ContextUsage != nil {
			last = ev.UsageUpdate.ContextUsage
		}
	}
	if last == nil {
		t.Fatal("no ContextUsage emitted")
	}
	return last
}

// A result's modelUsage lists subagent models too; the window must come from
// the session's own model.
func TestClaudeResultModelUsagePicksMainModelWindow(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{Model: "claude-opus-5-5[1m]"})
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-opus-5-5[1m]"}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":1000,"cache_read_input_tokens":49000,"output_tokens":10},
		"modelUsage":{
			"claude-haiku-5-5":{"contextWindow":200000,"maxOutputTokens":32000},
			"claude-opus-5-5":{"contextWindow":500000,"maxOutputTokens":64000}
		}}`))
	cu := lastContextUsage(t, sess)
	if cu.UsedTokens != 50000 || cu.LimitTokens != 500000 || cu.PercentUsed != 10 {
		t.Fatalf("ContextUsage = %+v, want used 50000 limit 500000 pct 10", cu)
	}

	// Later usage updates keep the reported window.
	sess.mergeAndEmitUsageMeta(claudeUsageMeta{PromptTokens: 100000})
	if cu := lastContextUsage(t, sess); cu.LimitTokens != 500000 || cu.PercentUsed != 20 {
		t.Fatalf("follow-up ContextUsage = %+v, want limit 500000 pct 20", cu)
	}
}

func TestClaudeContextLimitFallbacks(t *testing.T) {
	cases := []struct {
		name  string
		model string
		known []protocol.ModelInfo
		want  int64
	}{
		{name: "1m suffix", model: "claude-sonnet-5-5[1m]", want: 1_000_000},
		{name: "adapter window", model: "claude-sonnet-5-5", known: []protocol.ModelInfo{{ID: "claude-sonnet-5-5", ContextWindow: 400_000}}, want: 400_000},
		{name: "default", model: "claude-sonnet-5-5", want: claudeDefaultContextWindow},
		{name: "no model", want: claudeDefaultContextWindow},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{Model: tc.model})
			if tc.known != nil {
				sess.adapter.setCachedModels(tc.known, "")
			}
			sess.mergeAndEmitUsageMeta(claudeUsageMeta{PromptTokens: 20000})
			cu := lastContextUsage(t, sess)
			if cu.LimitTokens != tc.want || cu.PercentUsed != float64(20000)/float64(tc.want)*100 {
				t.Fatalf("ContextUsage = %+v, want limit %d", cu, tc.want)
			}
		})
	}
}
