package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	sess := newContextTestClaudeSession(SessionRequest{Model: "claude-opus-5-5"})
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-opus-5-5"}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":1000,"cache_read_input_tokens":49000,"output_tokens":10,
			"iterations":[{"input_tokens":1000,"cache_read_input_tokens":49000,"output_tokens":10}]},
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

	// A new session on the same model starts with the remembered window.
	next := newContextTestClaudeSession(SessionRequest{})
	next.adapter = sess.adapter
	next.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s2","model":"claude-opus-5-5"}`))
	next.mergeAndEmitUsageMeta(claudeUsageMeta{PromptTokens: 50000})
	if cu := lastContextUsage(t, next); cu.LimitTokens != 500000 {
		t.Fatalf("new session ContextUsage = %+v, want remembered limit 500000", cu)
	}
}

// A result's top-level usage sums every API call in the turn; the context is
// the last iteration's prompt.
func TestClaudeResultContextFromLastIteration(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-opus-5-5"}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":30,"cache_read_input_tokens":360000,"cache_creation_input_tokens":6000,"output_tokens":900,
			"iterations":[
				{"input_tokens":10,"cache_read_input_tokens":110000,"cache_creation_input_tokens":2000,"output_tokens":300},
				{"input_tokens":10,"cache_read_input_tokens":120000,"cache_creation_input_tokens":2000,"output_tokens":300},
				{"input_tokens":10,"cache_read_input_tokens":130000,"cache_creation_input_tokens":2000,"output_tokens":300}
			]},
		"modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
	cu := lastContextUsage(t, sess)
	if cu.UsedTokens != 132010 || cu.LimitTokens != 1_000_000 {
		t.Fatalf("ContextUsage = %+v, want used 132010 limit 1000000", cu)
	}
}

// Without iterations, the result's summed usage must not replace the last
// assistant message's context size.
func TestClaudeResultWithoutIterationsKeepsAssistantContext(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-opus-5-5"}`))
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":80000,"output_tokens":5}}}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":30,"cache_read_input_tokens":240000,"output_tokens":15},
		"modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
	cu := lastContextUsage(t, sess)
	if cu.UsedTokens != 80010 || cu.LimitTokens != 1_000_000 {
		t.Fatalf("ContextUsage = %+v, want used 80010 limit 1000000", cu)
	}
}

// Usage on frames from a subagent (parent_tool_use_id set) is the subagent's
// own prompt and must not move the session's context size.
func TestClaudeSubagentUsageDoesNotMoveContext(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-opus-5-5"}`))
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":5}}}`))
	_ = lastContextUsage(t, sess)
	sess.handleLine([]byte(`{"type":"stream_event","parent_tool_use_id":"toolu_1","event":{"type":"message_start","message":{"id":"sub1","usage":{"input_tokens":4000,"output_tokens":1}}}}`))
	sess.handleLine([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"id":"sub1","content":[],"usage":{"input_tokens":4000,"output_tokens":20}}}`))
	for len(sess.events) > 0 {
		ev := <-sess.events
		if ev.UsageUpdate != nil && ev.UsageUpdate.ContextUsage != nil {
			t.Fatalf("subagent usage emitted ContextUsage %+v", ev.UsageUpdate.ContextUsage)
		}
	}
	sess.mergeAndEmitUsageMeta(claudeUsageMeta{PromptTokens: 90010})
	if cu := lastContextUsage(t, sess); cu.UsedTokens != 90010 {
		t.Fatalf("ContextUsage = %+v, want used 90010", cu)
	}
}

// A different model on a later init drops the previous model's window.
func TestClaudeInitModelChangeClearsWindow(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-opus-5-5"}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-sonnet-5-5"}`))
	sess.mergeAndEmitUsageMeta(claudeUsageMeta{PromptTokens: 20000})
	if cu := lastContextUsage(t, sess); cu.LimitTokens != claudeDefaultContextWindow {
		t.Fatalf("ContextUsage = %+v, want default limit after model change", cu)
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

// A learned window reaches the provider cache and survives a restart.
func TestClaudeContextWindowPersistsThroughProviderCache(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "provider-models-cache.json")

	sess := newContextTestClaudeSession(SessionRequest{})
	// The registry's rate-limit store makes the session probe after a turn.
	sess.stdin = discardWriteCloser{}
	reg1 := NewRegistry(sess.adapter)
	reg1.SetCachePath(cachePath)
	reg1.mu.Lock()
	reg1.probes[ClaudeDriverID] = protocol.ProviderInfo{ID: ClaudeDriverID, Available: true}
	reg1.mu.Unlock()

	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-opus-5-5"}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))

	deadline := time.Now().Add(3 * time.Second)
	for {
		raw, _ := os.ReadFile(cachePath)
		if strings.Contains(string(raw), `"contextWindow": 1000000`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cache never recorded the window: %s", raw)
		}
		time.Sleep(10 * time.Millisecond)
	}

	restarted := NewClaudeAdapter(ClaudeConfig{})
	reg2 := NewRegistry(restarted)
	reg2.SetCachePath(cachePath)
	if !reg2.LoadCache() {
		t.Fatal("LoadCache() = false")
	}
	if w := restarted.knownContextWindow("claude-opus-5-5"); w != 1_000_000 {
		t.Fatalf("window after restart = %d, want 1000000", w)
	}
}

// The [1m] variant and the plain model keep separate windows.
func TestClaudeContextWindowKeepsOneMVariantApart(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{Model: "claude-sonnet-5-5[1m]"})
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-sonnet-5-5[1m]"}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"claude-sonnet-5-5":{"contextWindow":1000000}}}`))
	if w := sess.adapter.knownContextWindow("claude-sonnet-5-5[1m]"); w != 1_000_000 {
		t.Fatalf("[1m] window = %d, want 1000000", w)
	}
	if w := sess.adapter.knownContextWindow("claude-sonnet-5-5"); w != 0 {
		t.Fatalf("plain window = %d, want unknown", w)
	}
}

type discardWriteCloser struct{}

func (discardWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (discardWriteCloser) Close() error                { return nil }
