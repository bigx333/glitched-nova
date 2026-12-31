package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readChoices(t *testing.T, env map[string]string, claude, codex string) (AgentSettings, string) {
	t.Helper()
	home := t.TempDir()
	if claude != "" {
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), claude)
	}
	if codex != "" {
		writeFile(t, filepath.Join(home, ".codex", "config.toml"), codex)
	}
	a := ReadAgentSettings(func(k string) string {
		if k == "HOME" {
			return home
		}
		return env[k]
	})
	raw, err := json.Marshal(a.Answer([]string{"claude-opus-5-5", "sonnet", "opus"}))
	if err != nil {
		t.Fatal(err)
	}
	return a, string(raw)
}

// Everything that a hub's settings files may hold beside the choices stays there,
// also where it sits in the place of a choice.
func TestOnlyTheListedSettingsAreReadFromTheHub(t *testing.T) {
	_, got := readChoices(t, map[string]string{"ANTHROPIC_API_KEY": "SECRET"}, `{
		"autoCompactWindow": 400000, "idleCompaction": false, "precomputeCompactionEnabled": true, "alwaysThinkingEnabled": false, "outputStyle": "Concise",
		"modelSettings": {"claude-opus-5-5": {"autoCompactWindow": 500000, "effortLevel": "SECRET"}, "opus": {"autoCompactWindow": "auto"}, "SECRET /bin/x": {"autoCompactWindow": 200000}, "claude-secret": {"autoCompactWindow": 200000}, "claude-opus-99-99": {"autoCompactWindow": 299999}},
		"apiKeyHelper": "/bin/SECRET", "env": {"TOKEN": "SECRET", "PORT": 1}, "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "SECRET"}]}]},
		"permissions": {"allow": ["Bash(SECRET)"], "additionalDirectories": ["/SECRET"], "deny": ["WebFetch"]}, "mcpServers": {"x": {"command": "SECRET"}}, "statusLine": {"command": "SECRET"}, "language": "SECRET"
	}`, `
developer_instructions = """
SECRET
web_search = "live"
"""
model_auto_compact_token_limit = 300_000
model_verbosity = "SECRET"
model_context_window = "SECRET"
model_reasoning_summary = "concise"
web_search = "disabled"
openai_base_url = "https://SECRET"
notify = ["SECRET"]
approval_policy = "never"
[mcp_servers.x]
command = "SECRET"
model_verbosity = "low"
[projects."/SECRET"]
trust_level = "trusted"
`)
	want := `{"claude":{"autoCompactWindow":400000,"askedWindows":[500000,null,0],"idleCompaction":false,"precomputeCompactionEnabled":true,"alwaysThinkingEnabled":false,"outputStyle":"Concise"},` +
		`"codex":{"model_auto_compact_token_limit":300000,"model_reasoning_summary":"concise","web_search":"disabled"},"claudeRules":{"deny":["WebFetch"]}}`
	if got != want {
		t.Errorf("the hub passes on\n%s, want\n%s", got, want)
	}
	for text, want := range map[string]string{
		`{"outputStyle": "SECRET"}`:              `{"claude":{},"codex":{},"claudeRules":{}}`,
		`{"autoCompactWindow": 5}`:               `{"claude":{},"codex":{},"claudeRules":{}}`,
		`{"autoCompactWindow": "400k"}`:          `{"claude":{},"codex":{},"claudeRules":{}}`,
		`{"env": {"DISABLE_AUTO_COMPACT": "1"}}`: `{"claude":{"autoCompactEnabled":false},"codex":{},"claudeRules":{}}`,
		`{`:                                      `{"codex":{},"claudeRules":{},"claudeRulesUnknown":true}`,
	} {
		if _, got := readChoices(t, nil, text, ""); got != want {
			t.Errorf("%s: %s, want %s", text, got, want)
		}
	}
	if _, got := readChoices(t, map[string]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "300k"}, `{"modelSettings":{"opus":{"autoCompactWindow":200000}}}`, "= broken"); got != `{"claude":{"autoCompactWindow":300000},"claudeRules":{}}` {
		t.Errorf("with a variable: %s", got)
	}
}

// A sandbox doesn't trust the hub's values either: one wrong value would make
// Claude Code drop all settings of a session.
func TestSettingsOfTheHubAreCheckedAgain(t *testing.T) {
	off := false
	had := AgentSettings{Claude: &ClaudeChoices{IdleCompaction: &off}, Codex: &CodexChoices{"web_search": "disabled"}}
	var news AgentSettings
	if err := json.Unmarshal([]byte(`{"claude":{"autoCompactWindow":5,"modelWindows":{"a b":200000},"askedWindows":[7,null,200000,300000],"outputStyle":"Mine"},"later":1}`), &news); err != nil {
		t.Fatal(err)
	}
	asked := []string{"claude-opus-5-5", "sonnet", "opus"}
	got := had.Updated(news, asked)
	if claude, codex := got.Signature(ClaudeDriverID), got.Signature(CodexDriverID); claude != `{"modelSettings":{"opus":{"autoCompactWindow":200000}}}` || codex != `{"web_search":"disabled"}` {
		t.Errorf("the sandbox takes %s and %s", claude, codex)
	}
	_ = json.Unmarshal([]byte(`{"codex":{"model_verbosity":"loud","model_context_window":1.5,"tool_output_token_limit":9000,"hooks":{}}}`), &news)
	if got := had.Updated(news, nil).Signature(CodexDriverID); got != `{"tool_output_token_limit":9000}` {
		t.Errorf("Codex gets %s", got)
	}
}

// A session may use an alias, and its subagents other models.
func TestTheHubIsAskedForAllModelsOfASession(t *testing.T) {
	a := NewClaudeAdapter(ClaudeConfig{})
	a.setCachedModels([]protocol.ModelInfo{{ID: "claude-opus-6"}, {ID: "claude-haiku-5-5-20261001"}}, "claude-opus-6")
	r := NewRegistry(a)
	want := []string{"claude-next-7", "claude-opus-6", "opus", "claude-haiku-5-5-20261001", "claude-haiku-5-5", "haiku"}
	if got := r.ModelsToAskFor(t.Context(), ClaudeDriverID, "claude-next-7[1m]"); !reflect.DeepEqual(got, want) {
		t.Errorf("asks for %q, want %q", got, want)
	}
	if got := r.ModelsToAskFor(t.Context(), CodexDriverID, "gpt-6"); got != nil {
		t.Errorf("asks for %q for Codex", got)
	}
}

// On the first turn after a start of novad, the model behind an alias is known
// from before, or else from Claude Code itself.
func TestTheHubIsAskedForTheModelBehindAnAliasAtOnce(t *testing.T) {
	hub := AgentSettings{Claude: &ClaudeChoices{ModelWindows: map[string]int64{"claude-opus-6": 400_000}}}
	window := func(r *Registry) string {
		names := r.ModelsToAskFor(t.Context(), ClaudeDriverID, "opus")
		return AgentSettings{}.Updated(hub.Answer(names), names).Signature(ClaudeDriverID)
	}
	const want = `{"modelSettings":{"claude-opus-6":{"autoCompactWindow":400000}}}`

	cache := filepath.Join(t.TempDir(), "cache.json")
	if err := writeProviderCacheAtomic(cache, []protocol.ProviderInfo{{ID: ClaudeDriverID, Models: []protocol.ModelInfo{{ID: "claude-opus-6"}}}}); err != nil {
		t.Fatal(err)
	}
	woken := NewRegistry(NewClaudeAdapter(ClaudeConfig{BinaryPath: "/nonexistent/claude"}))
	woken.SetCachePath(cache)
	if !woken.LoadCache() {
		t.Fatal("the cache wasn't read")
	}
	if got := window(woken); got != want {
		t.Errorf("after waking up: %s", got)
	}

	fake := func(first string) *Registry {
		bin := filepath.Join(t.TempDir(), "claude")
		testscript.Write(t, bin, `#!/bin/sh
read -r line
`+first+`
id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"models":[{"value":"opus","resolvedModel":"claude-opus-6"}]}}}\n' "$id"
cat > /dev/null
`)
		return NewRegistry(NewClaudeAdapter(ClaudeConfig{BinaryPath: bin}))
	}
	if got := window(fake("")); got != want {
		t.Errorf("on a new machine: %s", got)
	}
	started := time.Now()
	if got := window(fake("sleep 5")); got != "{}" || time.Since(started) > aliasWait+2*time.Second {
		t.Errorf("with a slow Claude Code: %s after %s", got, time.Since(started))
	}
}

func TestAProjectsClaudeSettingsBeatTheHubs(t *testing.T) {
	on := true
	hub := &ClaudeChoices{AutoCompactWindow: 400_000, ModelWindows: map[string]int64{"claude-opus-5-5": 500_000, "sonnet": 0}, IdleCompaction: &on, OutputStyle: "Concise"}
	for name, tc := range map[string]struct{ shared, local, want string }{
		"nothing": {``, ``, `{"autoCompactWindow":400000,"idleCompaction":true,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":500000},"sonnet":{"autoCompactWindow":"auto"}},"outputStyle":"Concise"}`},
		"all":     {`{"autoCompactWindow":200000,"idleCompaction":false}`, `{"outputStyle":"Mine"}`, `{}`},
		"one model": {`{"modelSettings":{"claude-opus-5-5-20261101":{"autoCompactWindow":200000}}}`, ``,
			`{"autoCompactWindow":400000,"idleCompaction":true,"modelSettings":{"claude-opus-5-5-20261101":{"autoCompactWindow":200000},"sonnet":{"autoCompactWindow":"auto"}},"outputStyle":"Concise"}`},
		"a family": {`{"modelSettings":{"opus":{"autoCompactWindow":200000}}}`, ``,
			`{"autoCompactWindow":400000,"idleCompaction":true,"modelSettings":{"opus":{"autoCompactWindow":200000},"sonnet":{"autoCompactWindow":"auto"}},"outputStyle":"Concise"}`},
		"broken": {`{`, `{"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"auto"}},"idleCompaction":true}`,
			`{"autoCompactWindow":400000,"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"auto"},"sonnet":{"autoCompactWindow":"auto"}},"outputStyle":"Concise"}`},
	} {
		t.Run(name, func(t *testing.T) {
			main, tree := t.TempDir(), t.TempDir()
			writeFile(t, filepath.Join(main, ".git", "worktrees", "w", "HEAD"), "")
			writeFile(t, filepath.Join(tree, ".git"), "gitdir: "+filepath.Join(main, ".git", "worktrees", "w")+"\n")
			if tc.shared != "" {
				writeFile(t, filepath.Join(tree, ".claude", "settings.json"), tc.shared)
			}
			if tc.local != "" { // Claude Code keeps it in the main checkout.
				writeFile(t, filepath.Join(main, ".claude", "settings.local.json"), tc.local)
			}
			if got, _ := json.Marshal(claudeHubSettings(hub, tree)); string(got) != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
	if len(hub.ModelWindows) != 2 {
		t.Error("the hub's settings themselves changed")
	}
}

// Nova's own estimate of the compaction mark and its idle check go by the same.
func TestTheHubsClaudeSettingsHoldInNovasEstimate(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	off := false
	settings := claudeSessionSettings(false, nil, claudeHubSettings(&ClaudeChoices{ModelWindows: map[string]int64{"claude-opus-5-5": 400_000}, IdleCompaction: &off}, t.TempDir()))
	st := claudeIdleSettings(t.TempDir(), []string{"--settings", settings})
	if st.idle || st.compactAt(1_000_000, "claude-opus-5-5") != 367_000 {
		t.Errorf("idle compaction %t, at %d", st.idle, st.compactAt(1_000_000, "claude-opus-5-5"))
	}
}

func TestCodexGetsTheHubsSettings(t *testing.T) {
	hub := CodexChoices{"web_search": "disabled", "model_verbosity": "high"}
	const plan = "tools.update_plan.enabled" // Nova's own, always there
	const layers = `{"layers":[{"name":{"type":"project"},"disabledReason":"not trusted","config":{"model_verbosity":"low"}},{"name":{"type":"user"},"config":{"web_search":"live"}}]}`
	for name, tc := range map[string]struct {
		hub    *CodexChoices
		read   string // the rest of the answer to config/read
		resume string
		refuse string // what Codex refuses in a start
		want   []any  // the config of each start
	}{
		"project first":     {&hub, `"result":` + layers, "", "", []any{map[string]any{"web_search": "disabled", plan: true}}},
		"resumed":           {&hub, `"result":` + layers, "old", "", []any{map[string]any{"web_search": "disabled", plan: true}}},
		"older Codex":       {&hub, `"error":{"code":-32601,"message":"no such method"}`, "", "", []any{map[string]any{plan: true}}},
		"no layers":         {&hub, `"result":{}`, "", "", []any{map[string]any{plan: true}}},
		"refuses the value": {&hub, `"result":` + layers, "", "web_search", []any{map[string]any{"web_search": "disabled", plan: true}, map[string]any{plan: true}}},
		"refuses the plan":  {&hub, `"result":` + layers, "", plan, []any{map[string]any{"web_search": "disabled", plan: true}, map[string]any{plan: true}, map[string]any{"web_search": "disabled"}}},
		"refuses all":       {&hub, `"result":` + layers, "", `"config":`, []any{map[string]any{"web_search": "disabled", plan: true}, map[string]any{plan: true}, map[string]any{"web_search": "disabled"}, nil}},
		"nothing chosen":    {&CodexChoices{}, `"result":{}`, "", "", []any{map[string]any{plan: true}}},
		"no hub":            {nil, `"result":{}`, "", "", []any{map[string]any{plan: true}}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin, log := filepath.Join(dir, "codex"), filepath.Join(dir, "log")
			testscript.Write(t, bin, `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$LOG"
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*) echo "{\"id\":$id,\"result\":{}}" ;;
    *'"method":"config/read"'*) printf '{"id":%s,%s}\n' "$id" "$READ" ;;
    *'"method":"thread/'*)
      if [ -n "$REFUSE" ]; then case "$line" in *"$REFUSE"*) echo "{\"id\":$id,\"error\":{\"code\":-32600,\"message\":\"failed to load configuration\"}}"; continue ;; esac; fi
      echo "{\"id\":$id,\"result\":{\"thread\":{\"id\":\"t\"}}}" ;;
  esac
done
`)
			env := map[string]string{"LOG": log, "READ": tc.read, "REFUSE": tc.refuse}
			sess, err := NewCodexAdapter(CodexConfig{BinaryPath: bin, Env: env}).StartSession(t.Context(), SessionRequest{Cwd: dir, ProviderSessionID: tc.resume, Hub: AgentSettings{Codex: tc.hub}}, NewTurnControl(t.Context()))
			if err != nil {
				t.Fatal(err)
			}
			_ = sess.Close()
			raw, _ := os.ReadFile(log)
			var got []any
			for line := range strings.Lines(string(raw)) {
				var call struct {
					Method string
					Params map[string]any
				}
				if json.Unmarshal([]byte(line), &call) == nil && (call.Method == "thread/start" || call.Method == "thread/resume") {
					got = append(got, call.Params["config"])
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Codex got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTheHubsChoicesGoOverTheSandboxsOwn(t *testing.T) {
	own := protocol.AppPreferences{KeepAwake: true, GlobalInstructions: "own", CaptainPrompt: "own", CrewPrompt: "own", PromptSuggestions: new(true)}
	if got := (*NovaChoices)(nil).Over(own); !reflect.DeepEqual(got, own) {
		t.Errorf("without a word of the hub: %+v", got)
	}
	got := (&NovaChoices{PromptSuggestions: new(false), AutoResumeAfterLimit: new(false), GlobalInstructions: new("hub's"), CaptainPrompt: new("")}).Over(own)
	want := own
	want.PromptSuggestions, want.AutoResumeAfterLimit, want.GlobalInstructions, want.CaptainPrompt = new(false), new(false), "hub's", ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if !own.PromptSuggestionsEnabled() || own.GlobalInstructions != "own" {
		t.Errorf("the sandbox's own changed: %+v", own)
	}
}
