package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/testscript"
)

// Claude Code runs Haiku as Sonnet in plan mode, which costs 40 times as much.
func TestClaudeOneQuestionArgs(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.json")
	ad := NewClaudeAdapter(ClaudeConfig{
		BinaryPath: os.Args[0],
		ExtraArgs:  []string{"-test.run=TestClaudeEffortHelperProcess", "--"},
		Env:        map[string]string{"GO_WANT_CLAUDE_EFFORT_HELPER": "1", "CLAUDE_EFFORT_ARGS_FILE": argsFile},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess, err := ad.StartSession(ctx, SessionRequest{ThreadID: "q", Model: "haiku", PermissionMode: "plan", OneQuestion: true, SystemPrompt: "Write a title."}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	var args []string
	for ctx.Err() == nil && len(args) == 0 {
		if raw, err := os.ReadFile(argsFile); err == nil {
			_ = json.Unmarshal(raw, &args)
		}
		time.Sleep(10 * time.Millisecond)
	}
	after := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return "(none)"
	}
	if after("--permission-mode") != "dontAsk" || after("--tools") != "" || after("--system-prompt") != "Write a title." ||
		!slices.Contains(args, "--no-session-persistence") || slices.Contains(args, "--append-system-prompt") || after("--settings") != `{"alwaysThinkingEnabled":false,"disableAllHooks":true}` {
		t.Fatalf("args %q", args)
	}
}

// The read-only sandbox holds only the shell. MCP servers, apps and plugins of the
// user could act, so a question runs without them or not at all.
func TestCodexOneQuestionHasNoServers(t *testing.T) {
	for name, tc := range map[string]struct {
		read, refuse string
		starts       int
		ok           bool
	}{
		"turned off":   {`"result":{"config":{"mcp_servers":{"docs":{"url":"https://x"},"with.dot":{}}}}`, "", 1, true},
		"unknown":      {`"error":{"code":-32600,"message":"no"}`, "", 0, false},
		"not accepted": {`"result":{"config":{}}`, "mcp_servers", 1, false},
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
      if [ -n "$REFUSE" ]; then echo "{\"id\":$id,\"error\":{\"code\":-32600,\"message\":\"no\"}}"; else echo "{\"id\":$id,\"result\":{\"thread\":{\"id\":\"t\"}}}"; fi ;;
  esac
done
`)
			env := map[string]string{"LOG": log, "READ": tc.read, "REFUSE": tc.refuse}
			sess, err := NewCodexAdapter(CodexConfig{BinaryPath: bin, Env: env}).StartSession(t.Context(), SessionRequest{Cwd: dir, OneQuestion: true}, NewTurnControl(t.Context()))
			if (err == nil) != tc.ok {
				t.Fatalf("started: %v", err)
			}
			if err == nil {
				_ = sess.Close()
			}
			raw, _ := os.ReadFile(log)
			var starts []any
			for line := range strings.Lines(string(raw)) {
				var call struct {
					Method string
					Params struct{ Config map[string]any }
				}
				if json.Unmarshal([]byte(line), &call) == nil && call.Method == "thread/start" {
					starts = append(starts, call.Params.Config["mcp_servers"])
					if f, _ := call.Params.Config["features"].(map[string]any); f["hooks"] != false {
						t.Error("the user's hooks run")
					}
				}
			}
			if len(starts) != tc.starts {
				t.Fatalf("starts %v", starts)
			}
			off := map[string]any{"enabled": false}
			if tc.ok && !reflect.DeepEqual(starts[0], map[string]any{"docs": off, "with.dot": off}) {
				t.Fatalf("servers %v", starts[0])
			}
		})
	}
}
