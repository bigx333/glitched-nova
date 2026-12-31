package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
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
