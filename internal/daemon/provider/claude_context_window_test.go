package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// drainContextUsage returns every ContextUsage emitted since the last drain.
func drainContextUsage(sess *claudeSession) []*protocol.ContextUsage {
	var out []*protocol.ContextUsage
	for len(sess.events) > 0 {
		ev := <-sess.events
		if ev.UsageUpdate != nil && ev.UsageUpdate.ContextUsage != nil {
			out = append(out, ev.UsageUpdate.ContextUsage)
		}
	}
	return out
}

func lastContextUsage(t *testing.T, sess *claudeSession) *protocol.ContextUsage {
	t.Helper()
	all := drainContextUsage(sess)
	if len(all) == 0 {
		t.Fatal("no ContextUsage emitted")
	}
	return all[len(all)-1]
}

func claudeInit(sess *claudeSession, model string) {
	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"` + model + `"}`))
}

// A result's modelUsage lists subagent models too; the window must come from
// the session's own model.
func TestClaudeResultModelUsagePicksMainModelWindow(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{Model: "claude-opus-5-5"})
	claudeInit(sess, "claude-opus-5-5")
	// Realistic shape: the CLI sends one iterations entry.
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":1000,"cache_read_input_tokens":49000,"output_tokens":10,
			"iterations":[{"input_tokens":1000,"cache_read_input_tokens":49000,"output_tokens":10,"type":"message"}]},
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
	claudeInit(next, "claude-opus-5-5")
	next.mergeAndEmitUsageMeta(claudeUsageMeta{PromptTokens: 50000})
	if cu := lastContextUsage(t, next); cu.LimitTokens != 500000 {
		t.Fatalf("new session ContextUsage = %+v, want remembered limit 500000", cu)
	}
}

// When modelUsage only lists other models, none of them is the main model.
func TestClaudeResultModelUsageIgnoresOnlySubagentEntries(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":10,"cache_read_input_tokens":40000,"output_tokens":5,
			"iterations":[{"input_tokens":10,"cache_read_input_tokens":40000,"output_tokens":5}]},
		"modelUsage":{"claude-haiku-5-5":{"contextWindow":200000}}}`))
	if cu := lastContextUsage(t, sess); cu.LimitTokens != 0 || cu.PercentUsed != 0 {
		t.Fatalf("ContextUsage = %+v, want no limit from a subagent model", cu)
	}
}

// With both X and X[1m] in modelUsage, the exact key wins.
func TestClaudeResultModelUsagePrefersExactKey(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  int64
	}{
		{"claude-opus-5-5", 500_000},
		{"claude-opus-5-5[1m]", 1_000_000},
	} {
		sess := newContextTestClaudeSession(SessionRequest{})
		claudeInit(sess, tc.model)
		sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
			"modelUsage":{"claude-opus-5-5":{"contextWindow":500000},"claude-opus-5-5[1m]":{"contextWindow":1000000}}}`))
		if got := sess.contextLimit(); got != tc.want {
			t.Fatalf("model %s: limit = %d, want %d", tc.model, got, tc.want)
		}
	}
}

// With no usable session model, a lone modelUsage entry is the main model.
func TestClaudeResultModelUsageLoneEntryForUnknownOrAliasModel(t *testing.T) {
	for name, initLine := range map[string]string{
		"unknown": `{"type":"system","subtype":"init","session_id":"s"}`,
		"alias":   `{"type":"system","subtype":"init","session_id":"s","model":"opus"}`,
	} {
		t.Run(name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			sess.handleLine([]byte(initLine))
			sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
			if got := sess.contextLimit(); got != 1_000_000 {
				t.Fatalf("limit = %d, want 1000000", got)
			}
		})
	}
}

// Session X matches modelUsage key X[1m] when no exact key exists.
func TestClaudeResultModelUsageCanonicalMatch(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"modelUsage":{"claude-haiku-5-5":{"contextWindow":200000},"claude-opus-5-5[1m]":{"contextWindow":1000000}}}`))
	if got := sess.contextLimit(); got != 1_000_000 {
		t.Fatalf("limit = %d, want 1000000", got)
	}
}

// Subagent entries in modelUsage are not recorded on the adapter.
func TestClaudeResultModelUsageRecordsOnlyMainWindow(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"modelUsage":{"claude-haiku-5-5":{"contextWindow":200000},"claude-opus-5-5":{"contextWindow":1000000}}}`))
	if w := sess.adapter.knownContextWindow("claude-opus-5-5"); w != 1_000_000 {
		t.Fatalf("main window = %d, want 1000000", w)
	}
	if w := sess.adapter.knownContextWindow("claude-haiku-5-5"); w != 0 {
		t.Fatalf("subagent window = %d, want not recorded", w)
	}
}

// The window this session reported wins over the adapter's copy.
func TestClaudeContextLimitPrefersSessionWindow(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
	sess.adapter.recordContextWindows(map[string]int64{"claude-opus-5-5": 400_000})
	if got := sess.contextLimit(); got != 1_000_000 {
		t.Fatalf("limit = %d, want the session's 1000000", got)
	}
}

// A result's top-level usage sums every API call in the turn; the context is
// the last iteration's prompt.
func TestClaudeResultContextFromLastIteration(t *testing.T) {
	for name, iterations := range map[string]string{
		"one": `[{"input_tokens":10,"cache_read_input_tokens":130000,"cache_creation_input_tokens":2000,"output_tokens":300}]`,
		"many": `[
			{"input_tokens":10,"cache_read_input_tokens":110000,"cache_creation_input_tokens":2000,"output_tokens":300},
			{"input_tokens":10,"cache_read_input_tokens":130000,"cache_creation_input_tokens":2000,"output_tokens":300}]`,
	} {
		t.Run(name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			claudeInit(sess, "claude-opus-5-5")
			sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
				"usage":{"input_tokens":30,"cache_read_input_tokens":360000,"cache_creation_input_tokens":6000,"output_tokens":900,
					"iterations":` + iterations + `},
				"modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
			cu := lastContextUsage(t, sess)
			if cu.UsedTokens != 132010 || cu.LimitTokens != 1_000_000 {
				t.Fatalf("ContextUsage = %+v, want used 132010 limit 1000000", cu)
			}
		})
	}
}

// Without iterations, the result's summed usage must not replace the last
// assistant message's context size.
func TestClaudeResultWithoutIterationsKeepsAssistantContext(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":80000,"output_tokens":5}}}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":30,"cache_read_input_tokens":240000,"output_tokens":15},
		"modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
	cu := lastContextUsage(t, sess)
	if cu.UsedTokens != 80010 || cu.LimitTokens != 1_000_000 {
		t.Fatalf("ContextUsage = %+v, want used 80010 limit 1000000", cu)
	}
}

// A result with no token usage (e.g. after a task notification) leaves the
// context and cache TTL alone.
func TestClaudeZeroUsageResultLeavesContextAndTTL(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":80000,"cache_creation_input_tokens":100,"output_tokens":5,"cache_creation":{"ephemeral_1h_input_tokens":100}}}}`))
	_ = lastContextUsage(t, sess)
	if sess.cache.ttl != time.Hour {
		t.Fatalf("setup: cache ttl = %v, want 1h", sess.cache.ttl)
	}
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","total_cost_usd":0.01,
		"usage":{"input_tokens":0,"output_tokens":0,"iterations":[]}}`))
	if got := drainContextUsage(sess); len(got) != 0 {
		t.Fatalf("zero-usage result emitted ContextUsage %+v", got[0])
	}
	if sess.cache.ttl != time.Hour {
		t.Fatalf("cache ttl = %v after zero-usage result, want 1h", sess.cache.ttl)
	}
}

// Usage on frames from a subagent (parent_tool_use_id set) is the subagent's
// own prompt and must not move the session's context size.
func TestClaudeSubagentUsageDoesNotMoveContext(t *testing.T) {
	for name, line := range map[string]string{
		"message_start": `{"type":"stream_event","parent_tool_use_id":"toolu_1","event":{"type":"message_start","message":{"id":"sub1","usage":{"input_tokens":4000,"output_tokens":1}}}}`,
		"message_delta": `{"type":"stream_event","parent_tool_use_id":"toolu_1","event":{"type":"message_delta","usage":{"input_tokens":4000,"output_tokens":20}}}`,
		"assistant":     `{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"id":"sub1","content":[],"usage":{"input_tokens":4000,"output_tokens":20}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			claudeInit(sess, "claude-opus-5-5")
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":5}}}`))
			_ = lastContextUsage(t, sess)
			sess.handleLine([]byte(line))
			if got := drainContextUsage(sess); len(got) != 0 {
				t.Fatalf("subagent usage emitted ContextUsage %+v", got[0])
			}
		})
	}
}

// A different model on a later init, including a switch between X[1m] and
// X, drops the previous model's window; the same model keeps it.
func TestClaudeInitModelChangeClearsWindow(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
		want           int64
	}{
		{"other model", "claude-opus-5-5", "claude-sonnet-5-5", 0},
		{"1m to plain", "claude-opus-5-5[1m]", "claude-opus-5-5", 0},
		{"same model", "claude-opus-5-5", "claude-opus-5-5", 1_000_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			claudeInit(sess, tc.from)
			sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
			claudeInit(sess, tc.to)
			sess.stateMu.Lock()
			got := sess.contextWindow
			sess.stateMu.Unlock()
			if got != tc.want {
				t.Fatalf("session window after %s -> %s = %d, want %d", tc.from, tc.to, got, tc.want)
			}
		})
	}
}

func TestClaudeContextLimitFallbacks(t *testing.T) {
	cases := []struct {
		name      string
		model     string
		known     []protocol.ModelInfo
		wantLimit int64
		wantPct   float64
	}{
		{name: "1m suffix", model: "claude-sonnet-5-5[1m]", wantLimit: 1_000_000, wantPct: 2},
		{name: "adapter window", model: "claude-sonnet-5-5", known: []protocol.ModelInfo{{ID: "claude-sonnet-5-5", ContextWindow: 400_000}}, wantLimit: 400_000, wantPct: 5},
		{name: "unknown model", model: "claude-sonnet-5-5"},
		{name: "no model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{Model: tc.model})
			if tc.known != nil {
				sess.adapter.setCachedModels(tc.known, "")
			}
			sess.mergeAndEmitUsageMeta(claudeUsageMeta{PromptTokens: 20000})
			cu := lastContextUsage(t, sess)
			if cu.UsedTokens != 20000 || cu.LimitTokens != tc.wantLimit || cu.PercentUsed != tc.wantPct {
				t.Fatalf("ContextUsage = %+v, want used 20000 limit %d pct %v", cu, tc.wantLimit, tc.wantPct)
			}
		})
	}
}

func TestClaudeContextPercentClampedAt100(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{Model: "claude-sonnet-5-5"})
	sess.adapter.setCachedModels([]protocol.ModelInfo{{ID: "claude-sonnet-5-5", ContextWindow: 200_000}}, "")
	sess.mergeAndEmitUsageMeta(claudeUsageMeta{PromptTokens: 250_000})
	if cu := lastContextUsage(t, sess); cu.PercentUsed != 100 || cu.UsedTokens != 250_000 {
		t.Fatalf("ContextUsage = %+v, want pct clamped to 100", cu)
	}
}

// A learned window reaches the provider cache, survives a restart, and the
// save keeps the full cached model list even though the adapter only knows
// the session's model after a cache load.
func TestClaudeContextWindowPersistsThroughProviderCache(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "provider-models-cache.json")
	cached := []protocol.ModelInfo{
		{ID: "claude-fable-5-2", ProviderID: ClaudeDriverID, Name: "Fable 5.2"},
		{ID: "claude-opus-5-5", ProviderID: ClaudeDriverID, Name: "Opus 5.5"},
		{ID: "claude-sonnet-5-5", ProviderID: ClaudeDriverID, Name: "Sonnet 5.5"},
		{ID: "claude-haiku-5-5", ProviderID: ClaudeDriverID, Name: "Haiku 5.5"},
	}
	if err := writeProviderCacheAtomic(cachePath, []protocol.ProviderInfo{{ID: ClaudeDriverID, Available: true, Models: cached}}); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	sess := newContextTestClaudeSession(SessionRequest{})
	// The registry's rate-limit store makes the session probe after a turn.
	sess.stdin = discardWriteCloser{}
	reg1 := NewRegistry(sess.adapter)
	reg1.SetCachePath(cachePath)
	if !reg1.LoadCache() {
		t.Fatal("reg1.LoadCache() = false")
	}
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))

	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	var cf providerCacheFile
	if err := json.Unmarshal(raw, &cf); err != nil || len(cf.Providers) != 1 {
		t.Fatalf("cache = %s (err %v)", raw, err)
	}
	got := cf.Providers[0].Models
	if len(got) != len(cached) {
		t.Fatalf("cache has %d models, want all %d: %+v", len(got), len(cached), got)
	}
	for i, m := range got {
		want := int64(0)
		if m.ID == "claude-opus-5-5" {
			want = 1_000_000
		}
		if m.ID != cached[i].ID || m.Name != cached[i].Name || m.ContextWindow != want {
			t.Fatalf("cached model %d = %+v, want %s (%s) window %d", i, m, cached[i].ID, cached[i].Name, want)
		}
	}

	restarted := NewClaudeAdapter(ClaudeConfig{})
	reg2 := NewRegistry(restarted)
	reg2.SetCachePath(cachePath)
	if !reg2.LoadCache() {
		t.Fatal("reg2.LoadCache() = false")
	}
	if w := restarted.knownContextWindow("claude-opus-5-5"); w != 1_000_000 {
		t.Fatalf("window after restart = %d, want 1000000", w)
	}
}

// A window save merges the adapter's stub entries into the cached list by
// ID: cached names and models survive and new session models are added.
func TestClaudeContextWindowSaveMergesCachedModels(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "provider-models-cache.json")
	cached := []protocol.ModelInfo{
		{ID: "claude-opus-5-5", ProviderID: ClaudeDriverID, Name: "Opus 5.5"},
		{ID: "claude-sonnet-5-5", ProviderID: ClaudeDriverID, Name: "Sonnet 5.5"},
	}
	if err := writeProviderCacheAtomic(cachePath, []protocol.ProviderInfo{{ID: ClaudeDriverID, Available: true, DefaultModel: "claude-sonnet-5-5", Models: cached}}); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	adapter := NewClaudeAdapter(ClaudeConfig{})
	reg := NewRegistry(adapter)
	reg.SetCachePath(cachePath)
	if !reg.LoadCache() {
		t.Fatal("LoadCache() = false")
	}
	for model, window := range map[string]string{"claude-opus-5-5": "1000000", "claude-haiku-5-5": "200000"} {
		sess := newContextTestClaudeSession(SessionRequest{})
		sess.adapter = adapter
		sess.stdin = discardWriteCloser{}
		claudeInit(sess, model)
		sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"` + model + `":{"contextWindow":` + window + `}}}`))
	}

	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	var cf providerCacheFile
	if err := json.Unmarshal(raw, &cf); err != nil || len(cf.Providers) != 1 {
		t.Fatalf("cache = %s (err %v)", raw, err)
	}
	p := cf.Providers[0]
	if p.DefaultModel != "claude-sonnet-5-5" {
		t.Fatalf("default model = %q, want the cached claude-sonnet-5-5", p.DefaultModel)
	}
	want := []struct {
		id, name string
		window   int64
	}{
		{"claude-opus-5-5", "Opus 5.5", 1_000_000},
		{"claude-sonnet-5-5", "Sonnet 5.5", 0},
		{"claude-haiku-5-5", "claude-haiku-5-5", 200_000},
	}
	if len(p.Models) != len(want) {
		t.Fatalf("cached models = %+v, want %d", p.Models, len(want))
	}
	for i, w := range want {
		m := p.Models[i]
		if m.ID != w.id || m.Name != w.name || m.ContextWindow != w.window {
			t.Fatalf("cached model %d = %+v, want %s (%s) window %d", i, m, w.id, w.name, w.window)
		}
	}
}

// The [1m] variant and the plain model keep separate windows.
func TestClaudeContextWindowKeepsOneMVariantApart(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{Model: "claude-sonnet-5-5[1m]"})
	claudeInit(sess, "claude-sonnet-5-5[1m]")
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","modelUsage":{"claude-sonnet-5-5":{"contextWindow":1000000}}}`))
	if w := sess.adapter.knownContextWindow("claude-sonnet-5-5[1m]"); w != 1_000_000 {
		t.Fatalf("[1m] window = %d, want 1000000", w)
	}
	if w := sess.adapter.knownContextWindow("claude-sonnet-5-5"); w != 0 {
		t.Fatalf("plain window = %d, want unknown", w)
	}
}

func TestClaudeInitModelChangeAwayFromOneMSuffixDropsOneMLimit(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{Model: "claude-opus-5-5[1m]"})
	sess.adapter.SeedContextWindows([]protocol.ModelInfo{{ID: "claude-opus-5-5", ContextWindow: 200_000}})

	// Switching to plain model on system/init must use the plain model's window,
	// never resurrecting 1M from s.req.Model.
	claudeInit(sess, "claude-opus-5-5")
	if got := sess.contextLimit(); got != 200_000 {
		t.Fatalf("switched to plain model: contextLimit = %d, want 200000", got)
	}

	// Switching to an unknown plain model returns 0 rather than 1M.
	claudeInit(sess, "claude-haiku-5-5")
	if got := sess.contextLimit(); got != 0 {
		t.Fatalf("switched to unknown plain model: contextLimit = %d, want 0", got)
	}
}

func TestClaudeUncachedModelsAndProbeApplySeededContextWindows(t *testing.T) {
	ctx := context.Background()

	adapterModels := helperClaudeAdapter(t)
	adapterModels.SeedContextWindows([]protocol.ModelInfo{{ID: "claude-sonnet-5-5", ContextWindow: 200_000}})
	models, err := adapterModels.Models(ctx)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	var gotModelsWindow int64
	for _, m := range models {
		if m.ID == "claude-sonnet-5-5" {
			gotModelsWindow = m.ContextWindow
		}
	}
	if gotModelsWindow != 200_000 {
		t.Fatalf("uncached Models() ContextWindow = %d, want 200000 (models=%+v)", gotModelsWindow, models)
	}

	adapterProbe := helperClaudeAdapter(t)
	adapterProbe.SeedContextWindows([]protocol.ModelInfo{{ID: "claude-sonnet-5-5", ContextWindow: 200_000}})
	info, err := adapterProbe.Probe(ctx)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	var gotProbeWindow int64
	for _, m := range info.Models {
		if m.ID == "claude-sonnet-5-5" {
			gotProbeWindow = m.ContextWindow
		}
	}
	if gotProbeWindow != 200_000 {
		t.Fatalf("uncached Probe() ContextWindow = %d, want 200000 (models=%+v)", gotProbeWindow, info.Models)
	}
}

type discardWriteCloser struct{}

func (discardWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (discardWriteCloser) Close() error                { return nil }

func drainUsageUpdates(sess *claudeSession) []*UsageUpdateEvent {
	var out []*UsageUpdateEvent
	for len(sess.events) > 0 {
		if ev := <-sess.events; ev.UsageUpdate != nil {
			out = append(out, ev.UsageUpdate)
		}
	}
	return out
}

// Assistant and result updates report Claude Code's auto-compact threshold
// next to the window; none when auto-compact is off or the window unknown.
func TestClaudeContextUsageReportsCompactAt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		disabled bool
		want     int64
	}{
		{"enabled", false, 967_000},
		{"disabled", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			sess.cache.auto.disabled = tc.disabled
			claudeInit(sess, "claude-opus-5-5")
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":80000,"output_tokens":5}}}`))
			if cu := lastContextUsage(t, sess); cu.LimitTokens != 0 || cu.CompactAtTokens != 0 {
				t.Fatalf("unknown window: ContextUsage = %+v, want no limit and no threshold", cu)
			}
			sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
				"usage":{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":5,
					"iterations":[{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":5}]},
				"modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
			if cu := lastContextUsage(t, sess); cu.LimitTokens != 1_000_000 || cu.CompactAtTokens != tc.want {
				t.Fatalf("result: ContextUsage = %+v, want limit 1000000 compactAt %d", cu, tc.want)
			}
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m2","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":95000,"output_tokens":5}}}`))
			if cu := lastContextUsage(t, sess); cu.LimitTokens != 1_000_000 || cu.CompactAtTokens != tc.want {
				t.Fatalf("assistant: ContextUsage = %+v, want limit 1000000 compactAt %d", cu, tc.want)
			}
		})
	}
}

// A compact_boundary drops the context to post_tokens at once and clears the
// idle-compaction expiry once the context falls below the minimum.
func TestClaudeCompactBoundaryDropsContext(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	sess.cache.idle, sess.cache.min = true, claudeDefaultIdleCompactMinTokens
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":10,"cache_read_input_tokens":250000,"cache_creation_input_tokens":100,"output_tokens":5,
			"cache_creation":{"ephemeral_1h_input_tokens":100},
			"iterations":[{"input_tokens":10,"cache_read_input_tokens":250000,"cache_creation_input_tokens":100,"output_tokens":5}]},
		"modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
	before := drainUsageUpdates(sess)
	if len(before) == 0 || before[len(before)-1].CacheExpires.IsZero() {
		t.Fatalf("setup: want idle compaction expiry before the boundary, got %+v", before)
	}

	sess.handleLine([]byte(`{"type":"system","subtype":"compact_boundary","session_id":"s","compact_metadata":{"trigger":"auto","pre_tokens":250110,"post_tokens":40000}}`))
	got := drainUsageUpdates(sess)
	if len(got) != 1 || got[0].ContextUsage == nil {
		t.Fatalf("compact_boundary updates = %+v, want one with ContextUsage", got)
	}
	u := got[0]
	cu := u.ContextUsage
	if cu.UsedTokens != 40_000 || cu.LimitTokens != 1_000_000 || cu.PercentUsed != 4 || cu.CompactAtTokens != 967_000 {
		t.Fatalf("ContextUsage = %+v, want used 40000 limit 1000000 pct 4 compactAt 967000", cu)
	}
	if !u.CacheExpires.IsZero() {
		t.Fatalf("CacheExpires = %v, want cleared below the idle minimum", u.CacheExpires)
	}
	if u.Usage != before[len(before)-1].Usage {
		t.Fatalf("Usage = %+v, want unchanged %+v", u.Usage, before[len(before)-1].Usage)
	}
}

// A compact_boundary without post_tokens, or from a subagent, changes nothing.
func TestClaudeCompactBoundaryIgnoredWithoutMainPostTokens(t *testing.T) {
	for name, line := range map[string]string{
		"no metadata":    `{"type":"system","subtype":"compact_boundary","session_id":"s"}`,
		"no post_tokens": `{"type":"system","subtype":"compact_boundary","session_id":"s","compact_metadata":{"trigger":"manual","pre_tokens":90000}}`,
		"subagent":       `{"type":"system","subtype":"compact_boundary","session_id":"s","parent_tool_use_id":"toolu_1","compact_metadata":{"post_tokens":4000}}`,
	} {
		t.Run(name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			claudeInit(sess, "claude-opus-5-5")
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":5}}}`))
			drainUsageUpdates(sess)
			sess.handleLine([]byte(line))
			if got := drainUsageUpdates(sess); len(got) != 0 {
				t.Fatalf("compact_boundary emitted %+v", got[0])
			}
			if got := sess.lastPromptTokens; got != 90010 {
				t.Fatalf("context = %d, want 90010", got)
			}
		})
	}
}

// captureWriteCloser records the control requests a session writes to the CLI.
type captureWriteCloser struct {
	mu    sync.Mutex
	lines []map[string]any
}

func (c *captureWriteCloser) Write(p []byte) (int, error) {
	var m map[string]any
	if json.Unmarshal(p, &m) == nil {
		c.mu.Lock()
		c.lines = append(c.lines, m)
		c.mu.Unlock()
	}
	return len(p), nil
}

func (c *captureWriteCloser) Close() error { return nil }

// contextUsageRequests returns the request IDs of get_context_usage requests.
func (c *captureWriteCloser) contextUsageRequests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for _, m := range c.lines {
		req, _ := m["request"].(map[string]any)
		if m["type"] == "control_request" && req["subtype"] == "get_context_usage" {
			ids = append(ids, m["request_id"].(string))
		}
	}
	return ids
}

func contextUsageResponse(id, body string) []byte {
	return []byte(`{"type":"control_response","response":{"subtype":"success","request_id":"` + id + `","response":` + body + `}}`)
}

// After /autocompact 600k, whose result reports no prompt tokens, the session
// asks Claude Code for its live threshold and reports it against the model's
// own window, not the compaction window in maxTokens.
func TestClaudeAutocompactCommandUpdatesCompactAtAfterTurn(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	w := &captureWriteCloser{}
	sess.stdin = w
	claudeInit(sess, "claude-opus-5-5")
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s",
		"usage":{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":5,
			"iterations":[{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":5}]},
		"modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`))
	if cu := lastContextUsage(t, sess); cu.CompactAtTokens != 967_000 {
		t.Fatalf("setup: ContextUsage = %+v, want compactAt 967000", cu)
	}
	before := len(w.contextUsageRequests())

	if err := sess.SendTurn(context.Background(), TurnInput{TurnID: "t2", MessageID: "m2", Text: "/autocompact 600k"}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}
	drainContextUsage(sess)
	sess.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"s","result":"Auto-compact window for Opus 5.5 set to 600k tokens",
		"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}}`))
	if got := drainContextUsage(sess); len(got) != 0 {
		t.Fatalf("zero-usage result emitted ContextUsage %+v", got[0])
	}
	ids := w.contextUsageRequests()
	if len(ids) != before+1 || !strings.HasPrefix(ids[len(ids)-1], "ctx_") {
		t.Fatalf("get_context_usage requests = %v (before %d), want one more ctx_* request", ids, before)
	}

	sess.handleLine(contextUsageResponse(ids[len(ids)-1], `{"totalTokens":90010,"maxTokens":600000,"rawMaxTokens":600000,"autocompactSource":"settings","autoCompactThreshold":567000,"isAutoCompactEnabled":true,"apiUsage":null}`))
	cu := lastContextUsage(t, sess)
	if cu.CompactAtTokens != 567_000 || cu.LimitTokens != 1_000_000 || cu.UsedTokens != 90_010 {
		t.Fatalf("ContextUsage = %+v, want compactAt 567000 limit 1000000 used 90010", cu)
	}

	// The same answer again changes nothing, so it emits nothing.
	sess.handleLine(contextUsageResponse("ctx_again", `{"autoCompactThreshold":567000,"isAutoCompactEnabled":true}`))
	if got := drainContextUsage(sess); len(got) != 0 {
		t.Fatalf("unchanged answer emitted ContextUsage %+v", got[0])
	}
	// Later turns keep the live threshold.
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m2","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":95000,"output_tokens":5}}}`))
	if cu := lastContextUsage(t, sess); cu.CompactAtTokens != 567_000 {
		t.Fatalf("next turn ContextUsage = %+v, want compactAt 567000", cu)
	}
}

func TestClaudeLiveContextUsageThreshold(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		pct  float64
		want int64
	}{
		{name: "threshold", body: `{"autoCompactThreshold":367000,"isAutoCompactEnabled":true}`, want: 367_000},
		{name: "window ahead before latch", body: `{"autoCompactThreshold":967000,"autoWindowAhead":400000,"isAutoCompactEnabled":true}`, want: 367_000},
		{name: "window ahead above limit", body: `{"autoCompactThreshold":967000,"autoWindowAhead":2000000,"isAutoCompactEnabled":true}`, want: 967_000},
		{name: "threshold at limit", body: `{"autoCompactThreshold":1000000,"isAutoCompactEnabled":true}`, want: 967_000},
		{name: "disabled", body: `{"autoCompactThreshold":967000,"isAutoCompactEnabled":false}`, want: 0},
		{name: "pct on top", body: `{"autoCompactThreshold":967000,"isAutoCompactEnabled":true}`, pct: 50, want: 490_000},
		{name: "pct ignores window ahead", body: `{"autoCompactThreshold":967000,"autoWindowAhead":400000,"isAutoCompactEnabled":true}`, pct: 50, want: 490_000},
		{name: "pct on settings threshold", body: `{"autoCompactThreshold":367000,"isAutoCompactEnabled":true}`, pct: 50, want: 190_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			sess.cache.auto.pctOverride = tc.pct
			claudeInit(sess, "claude-opus-5-5[1m]")
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":80000,"output_tokens":5}}}`))
			drainContextUsage(sess)
			settings := sess.cache.compactAt(1_000_000, "claude-opus-5-5[1m]")
			sess.handleLine(contextUsageResponse("ctx_1", tc.body))
			// The answer emits only when it moves the threshold.
			if got := drainContextUsage(sess); (len(got) > 0) != (tc.want != settings) || (len(got) > 0 && got[len(got)-1].CompactAtTokens != tc.want) {
				t.Fatalf("answer emitted %+v, want an update to %d only if it differs from %d", got, tc.want, settings)
			}
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m2","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":85000,"output_tokens":5}}}`))
			if cu := lastContextUsage(t, sess); cu.CompactAtTokens != tc.want || cu.LimitTokens != 1_000_000 {
				t.Fatalf("ContextUsage = %+v, want compactAt %d limit 1000000", cu, tc.want)
			}
		})
	}
}

// A resumed session has no prompt size before its first turn; the answer's
// apiUsage supplies one so /autocompact can still show a context.
func TestClaudeLiveContextUsageSeedsResumedPromptTokens(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{ProviderSessionID: "s"})
	claudeInit(sess, "claude-opus-5-5[1m]")
	sess.handleLine(contextUsageResponse("ctx_1", `{"maxTokens":600000,"autoCompactThreshold":567000,"isAutoCompactEnabled":true,
		"apiUsage":{"input_tokens":10,"cache_creation_input_tokens":2000,"cache_read_input_tokens":120000,"output_tokens":50}}`))
	cu := lastContextUsage(t, sess)
	if cu.UsedTokens != 122_010 || cu.LimitTokens != 1_000_000 || cu.CompactAtTokens != 567_000 {
		t.Fatalf("ContextUsage = %+v, want used 122010 limit 1000000 compactAt 567000", cu)
	}
}

// An error answer, or one from a CLI without isAutoCompactEnabled, leaves the
// settings estimate in place.
func TestClaudeLiveContextUsageFallsBackToSettings(t *testing.T) {
	for name, line := range map[string]string{
		"error":  `{"type":"control_response","response":{"subtype":"error","request_id":"ctx_1","error":"Unsupported control request subtype: get_context_usage"}}`,
		"legacy": `{"type":"control_response","response":{"subtype":"success","request_id":"ctx_1","response":{"autoCompactThreshold":367000}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			claudeInit(sess, "claude-opus-5-5[1m]")
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":80000,"output_tokens":5}}}`))
			drainContextUsage(sess)
			sess.handleLine([]byte(line))
			if got := drainContextUsage(sess); len(got) != 0 {
				t.Fatalf("answer emitted ContextUsage %+v", got[0])
			}
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m2","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":85000,"output_tokens":5}}}`))
			if cu := lastContextUsage(t, sess); cu.CompactAtTokens != 967_000 {
				t.Fatalf("ContextUsage = %+v, want settings compactAt 967000", cu)
			}
		})
	}
}

// A compact_boundary asks for the live threshold again.
func TestClaudeCompactBoundaryProbesContextUsage(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	w := &captureWriteCloser{}
	sess.stdin = w
	claudeInit(sess, "claude-opus-5-5[1m]")
	sess.handleLine([]byte(`{"type":"system","subtype":"compact_boundary","session_id":"s","compact_metadata":{"trigger":"auto","pre_tokens":400000,"post_tokens":40000}}`))
	if ids := w.contextUsageRequests(); len(ids) != 1 {
		t.Fatalf("get_context_usage requests = %v, want one", ids)
	}
}

// The startup answer arrives before the first init and survives it; a
// later model switch drops it.
func TestClaudeLiveContextUsageSurvivesFirstInitNotModelSwitch(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	w := &captureWriteCloser{}
	sess.stdin = w
	sess.handleLine(contextUsageResponse("ctx_1", `{"autoCompactThreshold":567000,"isAutoCompactEnabled":true}`))
	claudeInit(sess, "claude-opus-5-5[1m]")
	if ids := w.contextUsageRequests(); len(ids) != 0 {
		t.Fatalf("first init get_context_usage requests = %v, want none", ids)
	}
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":80000,"output_tokens":5}}}`))
	if cu := lastContextUsage(t, sess); cu.CompactAtTokens != 567_000 {
		t.Fatalf("first turn ContextUsage = %+v, want live compactAt 567000", cu)
	}
	claudeInit(sess, "claude-sonnet-5-5[1m]")
	if ids := w.contextUsageRequests(); len(ids) != 1 {
		t.Fatalf("model switch get_context_usage requests = %v, want one", ids)
	}
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m2","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":85000,"output_tokens":5}}}`))
	if cu := lastContextUsage(t, sess); cu.CompactAtTokens != 967_000 {
		t.Fatalf("after model switch ContextUsage = %+v, want settings compactAt 967000", cu)
	}
}

const claudeFullContextUsageBody = `{"autoCompactThreshold":967000,"isAutoCompactEnabled":true,
	"categories":[
		{"id":"system_prompt","name":"System prompt","tokens":2508,"kind":"used"},
		{"id":"system_tools","name":"System tools","tokens":11267,"kind":"used"},
		{"id":"mcp_instructions","name":"MCP server instructions","tokens":315,"kind":"used"},
		{"id":"mcp_tools","name":"MCP tools","tokens":1200,"kind":"used"},
		{"id":"mcp_tools_deferred","name":"MCP tools (deferred)","tokens":9455,"isDeferred":true,"kind":"deferred"},
		{"id":"system_tools_deferred","name":"System tools (deferred)","tokens":15732,"isDeferred":true,"kind":"deferred"},
		{"id":"memory_files","name":"Memory files","tokens":1947,"kind":"used"},
		{"id":"skills","name":"Skills","tokens":5718,"kind":"used"},
		{"id":"custom_agents","name":"Custom agents","tokens":400,"kind":"used"},
		{"id":"messages","name":"Messages","tokens":50000,"kind":"used"},
		{"id":"autocompact_buffer","name":"Autocompact buffer","tokens":33000,"kind":"buffer"},
		{"id":"free_space","name":"Free space","tokens":900000,"kind":"free"}],
	"messageBreakdown":{"toolCallTokens":12000,"toolResultTokens":18000,"attachmentTokens":73,
		"assistantMessageTokens":10000,"userMessageTokens":9000,"redirectedContextTokens":0,"unattributedTokens":927}}`

var claudeFullContextSegments = []protocol.ContextSegment{
	{ID: "system_prompt", Label: "System prompt", Tokens: 2508},
	{ID: "tools", Label: "Tools", Tokens: 12782},
	{ID: "memory", Label: "Memory files", Tokens: 1947},
	{ID: "skills", Label: "Skills & subagents", Tokens: 6118},
	{ID: "tool_calls", Label: "Tool calls & results", Tokens: 30000},
	{ID: "messages", Label: "Messages", Tokens: 20000},
}

func parseTestCategories(t *testing.T, body string) ([]claudeContextCategory, *claudeMessageBreakdown) {
	t.Helper()
	var r struct {
		Categories       []claudeContextCategory `json:"categories"`
		MessageBreakdown *claudeMessageBreakdown `json:"messageBreakdown"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return r.Categories, r.MessageBreakdown
}

func TestParseClaudeContextSegments(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []protocol.ContextSegment
	}{
		{name: "full answer", body: claudeFullContextUsageBody, want: claudeFullContextSegments},
		{
			name: "tool tokens above messages clamp",
			body: `{"categories":[{"id":"messages","name":"Messages","tokens":5000,"kind":"used"}],
				"messageBreakdown":{"toolCallTokens":4000,"toolResultTokens":3000}}`,
			want: []protocol.ContextSegment{{ID: "tool_calls", Label: "Tool calls & results", Tokens: 5000}},
		},
		{
			name: "no breakdown keeps messages whole",
			body: `{"categories":[{"id":"messages","name":"Messages","tokens":5000,"kind":"used"},{"id":"skills","name":"Skills","tokens":700,"kind":"used"}]}`,
			want: []protocol.ContextSegment{{ID: "skills", Label: "Skills", Tokens: 700}, {ID: "messages", Label: "Messages", Tokens: 5000}},
		},
		{
			name: "older CLI without kind",
			body: `{"categories":[{"name":"System prompt","tokens":2000},{"name":"MCP tools (deferred)","tokens":900},
				{"name":"Autocompact buffer","tokens":33000},{"name":"Free space","tokens":800000},{"name":"Plugins","tokens":300}]}`,
			want: []protocol.ContextSegment{{ID: "system_prompt", Label: "System prompt", Tokens: 2000}, {ID: "other", Label: "Other", Tokens: 300}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cats, mb := parseTestCategories(t, tc.body)
			if got := parseClaudeContextSegments(cats, mb); !slices.Equal(got, tc.want) {
				t.Fatalf("segments = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// startLiveContextSession returns a session past its first turn on a known
// 1M window with the settings threshold already emitted.
func startLiveContextSession(t *testing.T) *claudeSession {
	t.Helper()
	sess := newContextTestClaudeSession(SessionRequest{})
	sess.stdin = &captureWriteCloser{}
	claudeInit(sess, "claude-opus-5-5[1m]")
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":80000,"output_tokens":5}}}`))
	if cu := lastContextUsage(t, sess); cu.CompactAtTokens != 967_000 || len(cu.Segments) != 0 {
		t.Fatalf("setup ContextUsage = %+v, want settings compactAt and no segments", cu)
	}
	return sess
}

// A get_context_usage answer with categories emits the breakdown at once,
// even when the threshold is unchanged, and later turns keep carrying it.
func TestClaudeLiveContextUsageEmitsSegments(t *testing.T) {
	sess := startLiveContextSession(t)
	sess.handleLine(contextUsageResponse("ctx_1", claudeFullContextUsageBody))
	cu := lastContextUsage(t, sess)
	if !slices.Equal(cu.Segments, claudeFullContextSegments) || cu.CompactAtTokens != 967_000 {
		t.Fatalf("ContextUsage = %+v, want the live breakdown", cu)
	}

	// The same answer again emits nothing; a minimal one keeps the breakdown.
	sess.handleLine(contextUsageResponse("ctx_2", claudeFullContextUsageBody))
	sess.handleLine(contextUsageResponse("ctx_3", `{"autoCompactThreshold":967000,"isAutoCompactEnabled":true}`))
	if got := drainContextUsage(sess); len(got) != 0 {
		t.Fatalf("unchanged answers emitted %+v", got)
	}

	// A changed breakdown with the same threshold emits.
	changed := strings.Replace(claudeFullContextUsageBody, `"tokens":2508`, `"tokens":2600`, 1)
	sess.handleLine(contextUsageResponse("ctx_4", changed))
	if cu := lastContextUsage(t, sess); cu.Segments[0].Tokens != 2600 {
		t.Fatalf("changed breakdown ContextUsage = %+v, want system prompt 2600", cu)
	}

	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m2","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":85000,"output_tokens":5}}}`))
	if cu := lastContextUsage(t, sess); len(cu.Segments) != len(claudeFullContextSegments) {
		t.Fatalf("next turn ContextUsage = %+v, want the breakdown kept", cu)
	}
}

// A compaction or a model switch drops the old breakdown, even when a
// compact_boundary omits post_tokens.
func TestClaudeLiveContextSegmentsClearedOnCompactAndModelSwitch(t *testing.T) {
	for name, line := range map[string]string{
		"compact_boundary":         `{"type":"system","subtype":"compact_boundary","session_id":"s","compact_metadata":{"trigger":"auto","pre_tokens":400000,"post_tokens":40000}}`,
		"compact_boundary no post": `{"type":"system","subtype":"compact_boundary","session_id":"s","compact_metadata":{"trigger":"manual","pre_tokens":400000}}`,
		"model switch":             `{"type":"system","subtype":"init","session_id":"s","model":"claude-sonnet-5-5[1m]"}`,
	} {
		t.Run(name, func(t *testing.T) {
			sess := startLiveContextSession(t)
			sess.handleLine(contextUsageResponse("ctx_1", claudeFullContextUsageBody))
			drainContextUsage(sess)
			sess.handleLine([]byte(line))
			drainContextUsage(sess)
			sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m2","content":[],"usage":{"input_tokens":10,"cache_read_input_tokens":45000,"output_tokens":5}}}`))
			if cu := lastContextUsage(t, sess); len(cu.Segments) != 0 {
				t.Fatalf("ContextUsage = %+v, want no stale segments", cu)
			}
		})
	}
}

// Before turn 1, a get_context_usage answer with categories and totalTokens
// publishes the startup breakdown when the model window is already known.
func TestClaudeLiveContextUsagePublishesStartupBreakdownFromTotalTokens(t *testing.T) {
	sess := newContextTestClaudeSession(SessionRequest{})
	claudeInit(sess, "claude-opus-5-5[1m]")
	body := strings.Replace(claudeFullContextUsageBody, `"autoCompactThreshold":967000,`, `"totalTokens":73355,"autoCompactThreshold":967000,"apiUsage":null,`, 1)
	sess.handleLine(contextUsageResponse("ctx_startup", body))
	cu := lastContextUsage(t, sess)
	if cu.UsedTokens != 73_355 || cu.LimitTokens != 1_000_000 || !slices.Equal(cu.Segments, claudeFullContextSegments) {
		t.Fatalf("ContextUsage = %+v, want startup breakdown with 73355 used", cu)
	}
}
