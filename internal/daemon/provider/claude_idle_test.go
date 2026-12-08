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
	st := claudeIdleSettings(ws, nil, baseEnv)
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
	st = claudeIdleSettings(ws, nil, lowEnv)
	if st.min != 100_000 {
		t.Fatalf("min floor = %d, want 100000", st.min)
	}

	// ~/.claude.json disables idleCompaction, then workspace settings.local.json re-enables it
	// and sets custom threshold 250000.
	_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"idleCompaction":false}`), 0o600)
	st = claudeIdleSettings(ws, nil, baseEnv)
	if st.idle {
		t.Fatalf("expected ~/.claude.json idleCompaction=false to disable")
	}
	_ = os.WriteFile(filepath.Join(ws, ".claude", "settings.local.json"), []byte(`{
		"idleCompaction": true,
		"env": {"CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS": "250000"}
	}`), 0o600)
	st = claudeIdleSettings(ws, nil, baseEnv)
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
	if st := claudeIdleSettings(ws, nil, disEnv); st.idle {
		t.Fatalf("expected DISABLE_AUTO_COMPACT=1 to disable idle compaction")
	}
	disEnv2 := map[string]string{
		"HOME":                 home,
		"CLAUDE_CONFIG_DIR":    "",
		"DISABLE_AUTO_COMPACT": "",
		"DISABLE_COMPACT":      "true",
	}
	if st := claudeIdleSettings(ws, nil, disEnv2); st.idle {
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
	if st := claudeIdleSettings("", nil, cfgEnv); st.idle {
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

// compactable must see the context size (the last iterations entry), not the
// result's top-level usage, which sums every API call in the turn.
func TestClaudeResultIdleCompactUsesLastIteration(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		lastPrompt  int64
		wantExpires bool
	}{
		{"last iteration below min", 132_000, false},
		{"last iteration at min", 210_000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := newContextTestClaudeSession(SessionRequest{})
			sess.adapter = NewClaudeAdapter(ClaudeConfig{Now: func() time.Time { return now }})
			sess.cache = &claudeCacheState{idle: true, min: claudeDefaultIdleCompactMinTokens}
			claudeInit(sess, "claude-opus-5-5")
			drainContextUsage(sess)
			sess.handleLine([]byte(fmt.Sprintf(`{"type":"result","subtype":"success","session_id":"s",
				"usage":{"input_tokens":20,"cache_read_input_tokens":360000,"cache_creation_input_tokens":2000,"output_tokens":600,
					"cache_creation":{"ephemeral_1h_input_tokens":2000},
					"iterations":[
						{"input_tokens":10,"cache_read_input_tokens":100000,"cache_creation_input_tokens":1000,"output_tokens":300},
						{"input_tokens":10,"cache_read_input_tokens":%d,"cache_creation_input_tokens":1000,"output_tokens":300}]},
				"modelUsage":{"claude-opus-5-5":{"contextWindow":1000000}}}`, tc.lastPrompt-1010)))
			var last *UsageUpdateEvent
			for len(sess.events) > 0 {
				if ev := <-sess.events; ev.UsageUpdate != nil && ev.UsageUpdate.ContextUsage != nil {
					last = ev.UsageUpdate
				}
			}
			if last == nil || last.ContextUsage.UsedTokens != tc.lastPrompt {
				t.Fatalf("usage update = %+v, want context %d", last, tc.lastPrompt)
			}
			if got := !last.CacheExpires.IsZero(); got != tc.wantExpires {
				t.Fatalf("CacheExpires = %v, want set %v", last.CacheExpires, tc.wantExpires)
			}
		})
	}
}

func TestParseClaudeAutoCompactWindow(t *testing.T) {
	for _, tc := range []struct {
		raw          any
		want         int64
		isAuto, okay bool
	}{
		{" Auto ", 0, true, true},
		{float64(400_000), 400_000, false, true},
		{json.Number("250000"), 250_000, false, true},
		{"400000", 400_000, false, true},
		{"400k", 400_000, false, true},
		{"400K", 400_000, false, true},
		{"1m", 1_000_000, false, true},
		{"1M", 1_000_000, false, true},
		{"0.5m", 500_000, false, true},
		{"1.5k", 100_000, false, true},
		{float64(50_000), 100_000, false, true},
		{float64(0), 0, false, false},
		{float64(-5), 0, false, false},
		{"-400k", 0, false, false},
		{"abc", 0, false, false},
		{"", 0, false, false},
		{nil, 0, false, false},
		{true, 0, false, false},
	} {
		w, isAuto, ok := parseClaudeAutoCompactWindow(tc.raw)
		if w != tc.want || isAuto != tc.isAuto || ok != tc.okay {
			t.Errorf("parse(%#v) = (%d, %v, %v), want (%d, %v, %v)", tc.raw, w, isAuto, ok, tc.want, tc.isAuto, tc.okay)
		}
	}
}

func TestClaudeCompactAtPolicy(t *testing.T) {
	const model = "claude-opus-5-5[1m]"
	for _, tc := range []struct {
		name        string
		user, local string // ~/.claude/settings.json, <ws>/.claude/settings.local.json
		global      string // ~/.claude.json
		flagFile    string // <ws>/flag.json, for --settings flag.json
		env         map[string]string
		args        []string
		limit       int64
		model       string
		want        int64
	}{
		{name: "default 1M", limit: 1_000_000, want: 967_000},
		{name: "default 200k", limit: 200_000, want: 167_000},
		{name: "unknown limit", limit: 0, want: 0},
		{name: "autoCompactWindow", user: `{"autoCompactWindow":400000}`, limit: 1_000_000, want: 367_000},
		{name: "autoCompactWindow string", user: `{"autoCompactWindow":"400k"}`, limit: 1_000_000, want: 367_000},
		{name: "autoCompactWindow above limit", user: `{"autoCompactWindow":400000}`, limit: 200_000, want: 167_000},
		{name: "later file wins", user: `{"autoCompactWindow":400000}`, local: `{"autoCompactWindow":600000}`, limit: 1_000_000, want: 567_000},
		{name: "later top-level auto ignored", user: `{"autoCompactWindow":400000}`, local: `{"autoCompactWindow":"auto"}`, limit: 1_000_000, want: 367_000},
		{name: "later top-level beats earlier modelSettings", user: `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":450000}}}`, local: `{"autoCompactWindow":400000}`, limit: 1_000_000, want: 367_000},
		{name: "later modelSettings auto clears earlier", user: `{"autoCompactWindow":400000}`, local: `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"auto"}}}`, limit: 1_000_000, want: 967_000},
		{name: "env 400k", env: map[string]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "400k"}, limit: 1_000_000, want: 367_000},
		{name: "env 1m", env: map[string]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "1m"}, limit: 1_000_000, want: 967_000},
		{name: "env 50k clamps to 100k", env: map[string]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "50k"}, limit: 1_000_000, want: 67_000},
		{name: "settings env", user: `{"env":{"CLAUDE_CODE_AUTO_COMPACT_WINDOW":"400000"}}`, limit: 1_000_000, want: 367_000},
		{name: "modelSettings beats top level", user: `{"autoCompactWindow":400000,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":300000}}}`, limit: 1_000_000, want: 267_000},
		{name: "modelSettings auto resets", user: `{"autoCompactWindow":400000,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"auto"}}}`, limit: 1_000_000, want: 967_000},
		{name: "modelSettings other model", user: `{"autoCompactWindow":400000,"modelSettings":{"claude-sonnet-5-5":{"autoCompactWindow":300000}}}`, limit: 1_000_000, want: 367_000},
		{name: "env beats settings and arg", user: `{"autoCompactWindow":600000,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":300000}}}`, env: map[string]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "400k"}, args: []string{"--autocompact", "auto"}, limit: 1_000_000, want: 367_000},
		{name: "arg 400k", args: []string{"--autocompact", "400k"}, limit: 1_000_000, want: 367_000},
		{name: "arg auto beats settings", user: `{"autoCompactWindow":400000,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":300000}}}`, args: []string{"--autocompact=auto"}, limit: 1_000_000, want: 967_000},
		{name: "autoCompactEnabled false", user: `{"autoCompactEnabled":false}`, limit: 1_000_000, want: 0},
		{name: "DISABLE_AUTO_COMPACT", env: map[string]string{"DISABLE_AUTO_COMPACT": "1"}, limit: 1_000_000, want: 0},
		{name: "DISABLE_COMPACT", env: map[string]string{"DISABLE_COMPACT": "1"}, limit: 1_000_000, want: 0},
		{name: "DISABLE_COMPACT yes", env: map[string]string{"DISABLE_COMPACT": "yes"}, limit: 1_000_000, want: 0},
		{name: "global top-level autoCompactWindow ignored", global: `{"autoCompactWindow":400000,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":300000}}}`, limit: 1_000_000, want: 967_000},

		// autoCompactWindowsCache: the CLI's cached per-model "auto" window.
		{name: "clientdata auto", global: `{"autoCompactWindowsCache":{"claude-opus-5-5":500000}}`, limit: 1_000_000, want: 467_000},
		{name: "clientdata after modelSettings auto", global: `{"autoCompactWindowsCache":{"claude-opus-5-5":500000}}`, user: `{"autoCompactWindow":400000}`, local: `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"auto"}}}`, limit: 1_000_000, want: 467_000},
		{name: "clientdata after --autocompact=auto", global: `{"autoCompactWindowsCache":{"claude-opus-5-5":500000}}`, user: `{"autoCompactWindow":300000}`, args: []string{"--autocompact=auto"}, limit: 1_000_000, want: 467_000},
		{name: "clientdata beats blanket", global: `{"autoCompactWindowsCache":{"claude-opus-5-5":600000},"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":400000}}}}`, limit: 1_000_000, want: 567_000},
		{name: "clientdata other model", global: `{"autoCompactWindowsCache":{"claude-sonnet-5-5":500000}}`, limit: 1_000_000, want: 967_000},
		{name: "clientdata unexpected shape ignored", global: `{"autoCompactWindowsCache":["x"],"idleCompaction":false,"autoCompactEnabled":false}`, limit: 1_000_000, want: 0},

		// tengu_glimmering_blanket: the feature-flag "auto" window.
		{name: "blanket feature flags model", global: `{"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":400000}}}}`, limit: 1_000_000, want: 367_000},
		{name: "blanket growthbook default", global: `{"cachedGrowthBookFeatures":{"tengu_glimmering_blanket":{"windows":{"claude-sonnet-5-5":300000,"default":400000}}}}`, limit: 1_000_000, want: 367_000},
		{name: "blanket model beats default", global: `{"cachedGrowthBookFeatures":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":500000,"default":400000}}}}`, limit: 1_000_000, want: 467_000},
		{name: "blanket feature flags beat growthbook", global: `{"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":500000}}},"cachedGrowthBookFeatures":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":400000}}}}`, limit: 1_000_000, want: 467_000},
		{name: "blanket other model", global: `{"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-sonnet-5-5":400000}}}}`, limit: 1_000_000, want: 967_000},
		{name: "blanket on 200k model", global: `{"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":400000}}}}`, limit: 200_000, want: 167_000},
		{name: "blanket after modelSettings auto", global: `{"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":400000}}}}`, user: `{"autoCompactWindow":600000,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"auto"}}}`, limit: 1_000_000, want: 367_000},
		{name: "explicit window beats blanket", global: `{"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":400000}}}}`, user: `{"autoCompactWindow":600000}`, limit: 1_000_000, want: 567_000},

		// DISABLE_TELEMETRY: no flags, so "auto" lowers long-context models to 400k.
		{name: "telemetry off 1M", env: map[string]string{"DISABLE_TELEMETRY": "1"}, limit: 1_000_000, want: 367_000},
		{name: "telemetry off 200k", env: map[string]string{"DISABLE_TELEMETRY": "1"}, limit: 200_000, want: 167_000},
		{name: "telemetry off explicit window", env: map[string]string{"DISABLE_TELEMETRY": "1"}, user: `{"autoCompactWindow":600000}`, limit: 1_000_000, want: 567_000},

		// CLAUDE_AUTOCOMPACT_PCT_OVERRIDE: pct of the window less the output reserve.
		{name: "pct 50", env: map[string]string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "50"}, limit: 1_000_000, want: 490_000},
		{name: "pct 99 clamped", env: map[string]string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "99"}, limit: 1_000_000, want: 967_000},
		{name: "pct from settings env", user: `{"env":{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE":"50"}}`, limit: 1_000_000, want: 490_000},
		{name: "pct disables blanket", global: `{"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":400000}}}}`, env: map[string]string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "50"}, limit: 1_000_000, want: 490_000},
		{name: "pct disables telemetry lowering", env: map[string]string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "50", "DISABLE_TELEMETRY": "1"}, limit: 1_000_000, want: 490_000},
		{name: "pct on explicit window", user: `{"autoCompactWindow":400000}`, env: map[string]string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "50"}, limit: 1_000_000, want: 190_000},
		{name: "pct out of range ignored", env: map[string]string{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "150"}, limit: 1_000_000, want: 967_000},

		// modelSettings keys: exact, undated, then family alias.
		{name: "modelSettings opus alias", user: `{"modelSettings":{"opus":{"autoCompactWindow":300000}}}`, limit: 1_000_000, want: 267_000},
		{name: "modelSettings exact beats alias", user: `{"modelSettings":{"opus":{"autoCompactWindow":300000},"claude-opus-5-5":{"autoCompactWindow":500000}}}`, limit: 1_000_000, want: 467_000},
		{name: "modelSettings sonnet alias other model", user: `{"modelSettings":{"sonnet":{"autoCompactWindow":300000}}}`, limit: 1_000_000, want: 967_000},
		{name: "modelSettings sonnet alias", model: "claude-sonnet-5-5", user: `{"modelSettings":{"sonnet":{"autoCompactWindow":300000}}}`, limit: 1_000_000, want: 267_000},
		{name: "dated model undated key", model: "claude-opus-5-5-20261001", user: `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":300000}}}`, limit: 1_000_000, want: 267_000},
		{name: "dated model exact key", model: "claude-opus-5-5-20261001", user: `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":300000},"claude-opus-5-5-20261001":{"autoCompactWindow":250000}}}`, limit: 1_000_000, want: 217_000},
		{name: "dated model alias", model: "claude-opus-5-5-20261001", user: `{"modelSettings":{"opus":{"autoCompactWindow":300000}}}`, limit: 1_000_000, want: 267_000},
		{name: "dated model blanket", model: "claude-opus-5-5-20261001", global: `{"cachedFeatureFlags":{"tengu_glimmering_blanket":{"windows":{"claude-opus-5-5":400000}}}}`, limit: 1_000_000, want: 367_000},

		// --settings: a settings source above the files, below --autocompact and env.
		{name: "--settings inline", args: []string{"--settings", `{"autoCompactWindow":400000}`}, limit: 1_000_000, want: 367_000},
		{name: "--settings= inline beats local", local: `{"autoCompactWindow":600000}`, args: []string{`--settings={"autoCompactWindow":400000}`}, limit: 1_000_000, want: 367_000},
		{name: "--settings modelSettings", user: `{"autoCompactWindow":600000}`, args: []string{"--settings", `{"modelSettings":{"opus":{"autoCompactWindow":300000}}}`}, limit: 1_000_000, want: 267_000},
		{name: "--settings file", flagFile: `{"autoCompactWindow":400000}`, args: []string{"--settings", "flag.json"}, limit: 1_000_000, want: 367_000},
		{name: "--settings env pct", args: []string{"--settings", `{"env":{"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE":"50"}}`}, limit: 1_000_000, want: 490_000},
		{name: "--settings env window", args: []string{"--settings", `{"env":{"CLAUDE_CODE_AUTO_COMPACT_WINDOW":"400k"}}`}, limit: 1_000_000, want: 367_000},
		{name: "--settings env disables", args: []string{"--settings", `{"env":{"DISABLE_COMPACT":"1"}}`}, limit: 1_000_000, want: 0},
		{name: "--settings autoCompactEnabled false", args: []string{"--settings", `{"autoCompactEnabled":false}`}, limit: 1_000_000, want: 0},
		{name: "--autocompact beats --settings", args: []string{"--settings", `{"autoCompactWindow":500000}`, "--autocompact", "300k"}, limit: 1_000_000, want: 267_000},
		{name: "invalid values ignored", user: `{"autoCompactWindow":400000,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"abc"}}}`, local: `{"autoCompactWindow":-5}`, env: map[string]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "-1"}, args: []string{"--autocompact", "bogus"}, limit: 1_000_000, want: 367_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			home := filepath.Join(tmp, "home")
			ws := filepath.Join(tmp, "ws")
			for _, d := range []string{filepath.Join(home, ".claude"), filepath.Join(ws, ".claude")} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.user != "" {
				_ = os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(tc.user), 0o600)
			}
			if tc.local != "" {
				_ = os.WriteFile(filepath.Join(ws, ".claude", "settings.local.json"), []byte(tc.local), 0o600)
			}
			if tc.global != "" {
				_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(tc.global), 0o600)
			}
			if tc.flagFile != "" {
				_ = os.WriteFile(filepath.Join(ws, "flag.json"), []byte(tc.flagFile), 0o600)
			}
			env := map[string]string{
				"HOME":                            home,
				"CLAUDE_CONFIG_DIR":               "",
				"DISABLE_AUTO_COMPACT":            "",
				"DISABLE_COMPACT":                 "",
				"DISABLE_TELEMETRY":               "",
				"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "",
				"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": "",
			}
			st := claudeIdleSettings(ws, tc.args, env, tc.env)
			m := tc.model
			if m == "" {
				m = model
			}
			if got := st.compactAt(tc.limit, m); got != tc.want {
				t.Fatalf("compactAt(%d, %q) = %d, want %d", tc.limit, m, got, tc.want)
			}
		})
	}

	var nilState *claudeCacheState
	if got := nilState.compactAt(200_000, ""); got != 167_000 {
		t.Fatalf("nil compactAt = %d, want 167000", got)
	}
	if got := (&claudeCacheState{}).compactAt(1_000_000, ""); got != 967_000 {
		t.Fatalf("zero-value compactAt = %d, want 967000", got)
	}
}
