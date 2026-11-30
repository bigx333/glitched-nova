package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIdleCompactHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_IDLE_HELPER") != "1" {
		return
	}
	mode := os.Getenv("IDLE_HELPER_MODE")
	args := extractHelperArgs(os.Args)
	switch mode {
	case "claude-resume":
		if p := os.Getenv("IDLE_ARGS_FILE"); p != "" {
			raw, _ := json.Marshal(args)
			_ = os.WriteFile(p, raw, 0o600)
		}
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
		}
	case "acp-resume":
		offersCompact := os.Getenv("ACP_OFFERS_COMPACT")
		model := os.Getenv("ACP_MODEL")
		failLoad := os.Getenv("ACP_FAIL_LOAD") == "1"
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		write := func(v any) {
			b, _ := json.Marshal(v)
			fmt.Println(string(b))
		}
		for sc.Scan() {
			var frame struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			switch frame.Method {
			case "initialize":
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      frame.ID,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentCapabilities": map[string]any{
							"loadSession": true,
						},
					},
				})
			case "session/load":
				if failLoad {
					write(map[string]any{
						"jsonrpc": "2.0",
						"id":      frame.ID,
						"error":   map[string]any{"code": -32002, "message": "session not found"},
					})
					continue
				}
				if offersCompact != "" {
					cmds := []map[string]any{{"name": "help"}}
					if offersCompact == "yes" {
						cmds = append(cmds, map[string]any{"name": "compact"})
					}
					write(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": frame.Params["sessionId"],
							"update": map[string]any{
								"sessionUpdate":     "available_commands_update",
								"availableCommands": cmds,
							},
						},
					})
				}
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      frame.ID,
					"result": map[string]any{
						"sessionId": frame.Params["sessionId"],
						"models": map[string]any{
							"currentModelId": model,
							"availableModels": []map[string]any{
								{"modelId": model, "name": model},
							},
						},
					},
				})
			case "session/resume":
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      frame.ID,
					"error":   map[string]any{"code": -32601, "message": "unsupported"},
				})
			case "session/new":
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      frame.ID,
					"error":   map[string]any{"code": -32000, "message": "session/new must not be called in ResumeOnly mode"},
				})
			case "session/set_model":
				write(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{}})
			case "session/prompt":
				write(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{"stopReason": "end_turn"}})
			}
		}
	}
	os.Exit(0)
}

func TestClaudeIdleSettingsPrecedenceAndGates(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	ws := filepath.Join(tmp, "ws")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}

	baseEnv := map[string]string{
		"HOME":                                home,
		"CLAUDE_CONFIG_DIR":                   "",
		"DISABLE_AUTO_COMPACT":                "",
		"DISABLE_COMPACT":                     "",
		"CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS": "",
	}

	// Default: enabled, min 200_000.
	st := claudeIdleSettings(ws, baseEnv)
	if !st.idle || st.min != 200_000 {
		t.Fatalf("default idleSettings = %+v, want idle=true min=200000", st)
	}

	// Floor at 100_000 when CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS is lower.
	lowEnv := map[string]string{
		"HOME":                                home,
		"CLAUDE_CONFIG_DIR":                   "",
		"DISABLE_AUTO_COMPACT":                "",
		"DISABLE_COMPACT":                     "",
		"CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS": "50000",
	}
	st = claudeIdleSettings(ws, lowEnv)
	if st.min != 100_000 {
		t.Fatalf("min floor = %d, want 100000", st.min)
	}

	// ~/.claude.json disables idleCompaction, then workspace settings.local.json re-enables it
	// and sets custom threshold 250000.
	_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"idleCompaction":false}`), 0o600)
	st = claudeIdleSettings(ws, baseEnv)
	if st.idle {
		t.Fatalf("expected ~/.claude.json idleCompaction=false to disable")
	}
	_ = os.WriteFile(filepath.Join(ws, ".claude", "settings.local.json"), []byte(`{
		"idleCompaction": true,
		"env": {"CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS": "250000"}
	}`), 0o600)
	st = claudeIdleSettings(ws, baseEnv)
	if !st.idle || st.min != 250_000 {
		t.Fatalf("expected workspace local override idle=true min=250000, got %+v", st)
	}

	// DISABLE_AUTO_COMPACT / DISABLE_COMPACT env disables idle compaction.
	disEnv := map[string]string{
		"HOME":                 home,
		"CLAUDE_CONFIG_DIR":    "",
		"DISABLE_AUTO_COMPACT": "1",
		"DISABLE_COMPACT":      "",
	}
	if st := claudeIdleSettings(ws, disEnv); st.idle {
		t.Fatalf("expected DISABLE_AUTO_COMPACT=1 to disable idle compaction")
	}
	disEnv2 := map[string]string{
		"HOME":                 home,
		"CLAUDE_CONFIG_DIR":    "",
		"DISABLE_AUTO_COMPACT": "",
		"DISABLE_COMPACT":      "true",
	}
	if st := claudeIdleSettings(ws, disEnv2); st.idle {
		t.Fatalf("expected DISABLE_COMPACT=true to disable idle compaction")
	}

	// CLAUDE_CONFIG_DIR overrides ~/.claude.json and ~/.claude/settings.json.
	customCfg := filepath.Join(tmp, "custom-claude")
	_ = os.MkdirAll(customCfg, 0o755)
	_ = os.WriteFile(filepath.Join(customCfg, "settings.json"), []byte(`{"autoCompactEnabled":false}`), 0o600)
	cfgEnv := map[string]string{
		"HOME":                 home,
		"CLAUDE_CONFIG_DIR":    customCfg,
		"DISABLE_AUTO_COMPACT": "",
		"DISABLE_COMPACT":      "",
	}
	if st := claudeIdleSettings("", cfgEnv); st.idle {
		t.Fatalf("expected CLAUDE_CONFIG_DIR autoCompactEnabled=false to disable")
	}
}

func TestClaudeCacheTTL1hVs5mAndRateLimitGate(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	ad := NewClaudeAdapter(ClaudeConfig{
		Now: func() time.Time { return now },
	})
	cacheSt := &claudeCacheState{idle: true, min: 200_000, limited: &ad.rateLimited}
	sess := &claudeSession{
		adapter: ad,
		events:  make(chan AgentEvent, 32),
		done:    make(chan struct{}),
		cache:   cacheSt,
	}

	drainUsage := func() *UsageUpdateEvent {
		var last *UsageUpdateEvent
		for {
			select {
			case ev := <-sess.events:
				if ev.Kind == EventUsageUpdate && ev.UsageUpdate != nil {
					last = ev.UsageUpdate
				}
			default:
				return last
			}
		}
	}

	// 1. 5-minute cache >= 200k tokens -> must refuse (CacheExpires == zero).
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":10000,"cache_creation_input_tokens":210000,"cache_creation":{"ephemeral_5m_input_tokens":210000}}}}`))
	u := drainUsage()
	if u == nil || !u.CacheExpires.IsZero() {
		t.Fatalf("expected 5m cache to refuse idle compaction (zero CacheExpires), got %+v", u)
	}

	// 2. 1-hour cache below 200k tokens -> must refuse (CacheExpires == zero).
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m2","usage":{"input_tokens":5000,"cache_creation_input_tokens":150000,"cache_creation":{"ephemeral_1h_input_tokens":150000}}}}`))
	u = drainUsage()
	if u == nil || !u.CacheExpires.IsZero() {
		t.Fatalf("expected 1h cache below min tokens to have zero CacheExpires, got %+v", u)
	}

	// 3. 1-hour cache >= 200k tokens -> emits CacheExpires = now + 1h.
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m3","usage":{"input_tokens":10000,"cache_creation_input_tokens":200000,"cache_creation":{"ephemeral_1h_input_tokens":200000}}}}`))
	u = drainUsage()
	wantExp := now.Add(time.Hour)
	if u == nil || !u.CacheExpires.Equal(wantExp) {
		t.Fatalf("expected 1h cache CacheExpires=%v, got %+v", wantExp, u)
	}

	// 4. Pure cache_read_input_tokens > 0 on next turn refreshes active 1h TTL.
	now = now.Add(10 * time.Minute)
	sess.lastPromptTokens = 0
	sess.cacheExpires = time.Time{}
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m4","usage":{"input_tokens":5000,"cache_read_input_tokens":215000}}}`))
	u = drainUsage()
	wantExp2 := now.Add(time.Hour)
	if u == nil || !u.CacheExpires.Equal(wantExp2) {
		t.Fatalf("expected pure cache read to refresh 1h CacheExpires=%v, got %+v", wantExp2, u)
	}

	// 5. Rate-limit warning gates out CacheExpires; allowed restores it.
	sess.handleLine([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning"}}`))
	sess.lastPromptTokens = 0
	sess.cacheExpires = time.Time{}
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"m5","usage":{"input_tokens":5000,"cache_read_input_tokens":220000}}}`))
	u = drainUsage()
	if u == nil || !u.CacheExpires.IsZero() {
		t.Fatalf("expected rate-limited session to emit zero CacheExpires, got %+v", u)
	}
	sess.handleLine([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`))
	if ad.rateLimited.Load() {
		t.Fatalf("expected allowed rate_limit_event to clear rateLimited")
	}
}

func TestClaudeResumeOnlyCompactionGates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tmp := t.TempDir()
	argsFile := filepath.Join(tmp, "args.json")
	ad := NewClaudeAdapter(ClaudeConfig{
		BinaryPath: os.Args[0],
		ExtraArgs:  []string{"-test.run=TestIdleCompactHelperProcess", "--"},
		Env: map[string]string{
			"GO_WANT_IDLE_HELPER": "1",
			"IDLE_HELPER_MODE":    "claude-resume",
			"IDLE_ARGS_FILE":      argsFile,
			"HOME":                tmp,
			"CLAUDE_CONFIG_DIR":   "",
		},
	})

	// 1. Missing session ID -> ErrCompactDeclined.
	if _, err := ad.StartSession(ctx, SessionRequest{ResumeOnly: true}, nil); !errors.Is(err, ErrCompactDeclined) {
		t.Fatalf("expected ErrCompactDeclined without session ID, got %v", err)
	}

	// 2. Disabled via env -> ErrCompactDeclined.
	if _, err := ad.StartSession(ctx, SessionRequest{
		ProviderSessionID: "sess_1",
		ResumeOnly:        true,
		Env:               map[string]string{"DISABLE_AUTO_COMPACT": "1"},
	}, nil); !errors.Is(err, ErrCompactDeclined) {
		t.Fatalf("expected ErrCompactDeclined when DISABLE_AUTO_COMPACT=1, got %v", err)
	}

	// 3. Rate-limited -> ErrCompactDeclined.
	ad.rateLimited.Store(true)
	if _, err := ad.StartSession(ctx, SessionRequest{
		ProviderSessionID: "sess_1",
		ResumeOnly:        true,
	}, nil); !errors.Is(err, ErrCompactDeclined) {
		t.Fatalf("expected ErrCompactDeclined when rate-limited, got %v", err)
	}
	ad.rateLimited.Store(false)

	// 4. Allowed -> launches with --resume sess_1.
	sess, err := ad.StartSession(ctx, SessionRequest{
		ProviderSessionID: "sess_1",
		ResumeOnly:        true,
	}, nil)
	if err != nil {
		t.Fatalf("StartSession resume-only allowed: %v", err)
	}
	var gotArgs []string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if raw, rerr := os.ReadFile(argsFile); rerr == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &gotArgs)
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	_ = sess.Close()

	joined := strings.Join(gotArgs, " ")
	if !strings.Contains(joined, "--resume sess_1") {
		t.Fatalf("expected --resume sess_1 in args, got %q", joined)
	}
}

func TestAntigravityACPResumeOnlyAndGeminiGate(t *testing.T) {
	if !IsAntigravityGeminiModel("gemini-2.5-pro") || !IsAntigravityGeminiModel("  Gemini-3.0-Pro ") {
		t.Fatalf("expected Gemini models to return true")
	}
	if IsAntigravityGeminiModel("claude-opus-4-6") || IsAntigravityGeminiModel("gpt-5.4") || IsAntigravityGeminiModel("") {
		t.Fatalf("expected non-Gemini models to return false")
	}

	newAdapter := func(model, offersCompact string, failLoad bool) *ACPAdapter {
		env := map[string]string{
			"GO_WANT_IDLE_HELPER": "1",
			"IDLE_HELPER_MODE":    "acp-resume",
			"ACP_MODEL":           model,
			"ACP_OFFERS_COMPACT":  offersCompact,
		}
		if failLoad {
			env["ACP_FAIL_LOAD"] = "1"
		}
		return NewAntigravityAdapter(AntigravityConfig{
			BinaryPath: os.Args[0],
			BaseArgs:   []string{"-test.run=TestIdleCompactHelperProcess", "--"},
			Env:        env,
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Missing session ID -> ErrCompactDeclined.
	ad := newAdapter("gemini-2.5-pro", "yes", false)
	if _, err := ad.StartSession(ctx, SessionRequest{ResumeOnly: true, Model: "gemini-2.5-pro"}, nil); !errors.Is(err, ErrCompactDeclined) {
		t.Fatalf("expected ErrCompactDeclined without session ID, got %v", err)
	}

	// 2. Failed session/load -> ErrCompactDeclined (must NOT fall back to session/new).
	adFail := newAdapter("gemini-2.5-pro", "yes", true)
	if _, err := adFail.StartSession(ctx, SessionRequest{ProviderSessionID: "acp_1", ResumeOnly: true, Model: "gemini-2.5-pro"}, nil); !errors.Is(err, ErrCompactDeclined) {
		t.Fatalf("expected ErrCompactDeclined when session/load fails, got %v", err)
	}

	// 3. Non-Gemini model (Claude on Antigravity) -> ErrCompactDeclined.
	adClaude := newAdapter("claude-opus-4-6", "yes", false)
	if _, err := adClaude.StartSession(ctx, SessionRequest{ProviderSessionID: "acp_1", ResumeOnly: true, Model: "claude-opus-4-6"}, nil); !errors.Is(err, ErrCompactDeclined) {
		t.Fatalf("expected ErrCompactDeclined for non-Gemini model on Antigravity, got %v", err)
	}

	// 4. Gemini model where /compact is NOT offered -> ErrCompactDeclined.
	adNoCompact := newAdapter("gemini-2.5-pro", "no", false)
	if _, err := adNoCompact.StartSession(ctx, SessionRequest{ProviderSessionID: "acp_1", ResumeOnly: true, Model: "gemini-2.5-pro"}, nil); !errors.Is(err, ErrCompactDeclined) {
		t.Fatalf("expected ErrCompactDeclined when compact command not offered, got %v", err)
	}

	// 5. Gemini model where /compact IS offered -> succeeds and runs /compact.
	adOK := newAdapter("gemini-2.5-pro", "yes", false)
	sess, err := adOK.StartSession(ctx, SessionRequest{ProviderSessionID: "acp_1", ResumeOnly: true, Model: "gemini-2.5-pro"}, nil)
	if err != nil {
		t.Fatalf("expected Antigravity Gemini ResumeOnly to succeed, got %v", err)
	}
	defer sess.Close()
	if err := sess.SendTurn(ctx, TurnInput{Text: "/compact", Model: "gemini-2.5-pro"}); err != nil {
		t.Fatalf("SendTurn /compact: %v", err)
	}
}
