package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestClaudeEffortHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_CLAUDE_EFFORT_HELPER") != "1" {
		return
	}
	args := extractHelperArgs(os.Args)
	if outPath := os.Getenv("CLAUDE_EFFORT_ARGS_FILE"); outPath != "" {
		raw, _ := json.Marshal(args)
		_ = os.WriteFile(outPath, raw, 0o600)
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
	}
	os.Exit(0)
}

func TestClaudeStartSession_EffortFlag(t *testing.T) {
	cases := []struct {
		name       string
		effort     protocol.ReasoningEffort
		wantEffort string
	}{
		{name: "low", effort: protocol.EffortLow, wantEffort: "low"},
		{name: "medium", effort: protocol.EffortMedium, wantEffort: "medium"},
		{name: "high", effort: protocol.EffortHigh, wantEffort: "high"},
		{name: "xhigh", effort: protocol.EffortXHigh, wantEffort: "xhigh"},
		{name: "max", effort: protocol.EffortMax, wantEffort: "max"},
		{name: "trimmed_uppercase", effort: protocol.ReasoningEffort("  HIGH\t"), wantEffort: "high"},
		{name: "empty", effort: protocol.EffortDefault, wantEffort: ""},
		{name: "whitespace", effort: protocol.ReasoningEffort("   "), wantEffort: ""},
		{name: "instant_unsupported", effort: protocol.EffortInstant, wantEffort: ""},
		{name: "minimal_unsupported", effort: protocol.EffortMinimal, wantEffort: ""},
		{name: "unknown_unsupported", effort: protocol.ReasoningEffort("turbo"), wantEffort: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argsFile := filepath.Join(t.TempDir(), "args.json")
			ad := NewClaudeAdapter(ClaudeConfig{
				BinaryPath: os.Args[0],
				ExtraArgs:  []string{"-test.run=TestClaudeEffortHelperProcess", "--"},
				Env: map[string]string{
					"GO_WANT_CLAUDE_EFFORT_HELPER": "1",
					"CLAUDE_EFFORT_ARGS_FILE":      argsFile,
				},
			})

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			sess, err := ad.StartSession(ctx, SessionRequest{
				ThreadID: "thr_effort",
				Model:    "claude-opus-4-6",
				Effort:   tc.effort,
			}, nil)
			if err != nil {
				t.Fatalf("StartSession: %v", err)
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

			if len(gotArgs) == 0 {
				t.Fatalf("helper process did not record claude argv")
			}

			idx := slices.Index(gotArgs, "--effort")
			if tc.wantEffort == "" {
				if idx >= 0 {
					t.Fatalf("expected --effort to be omitted for %q, got argv %q", tc.effort, strings.Join(gotArgs, " "))
				}
				return
			}
			if idx < 0 || idx+1 >= len(gotArgs) || gotArgs[idx+1] != tc.wantEffort {
				t.Fatalf("expected --effort %s in argv, got %q", tc.wantEffort, strings.Join(gotArgs, " "))
			}
		})
	}
}
