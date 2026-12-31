package provider

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The updates are those of agy 1.6.7.
func TestAntigravityFailedTurns(t *testing.T) {
	text := func(id, s string) string {
		return `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` + s + `"},"messageId":"` + id + `"}`
	}
	const (
		start  = `{"sessionUpdate":"usage_update","used":0,"size":1000000}`
		tokens = `{"sessionUpdate":"usage_update","used":7,"size":1000000,"_meta":{"antigravity":{"turnUsage":{"inputTokens":5,"outputTokens":2,"totalTokens":7}}}}`
		tool   = `{"sessionUpdate":"tool_call","toolCallId":"t1","title":"List","kind":"read","status":"completed"}`
		login  = `\n⚠ UNAUTHENTICATED (code 401): lab message\n`
	)
	for _, tc := range []struct {
		name, mode string
		updates    []string
		outcome    string
		says       string // in the error
		text       string
	}{
		{"login refused", "turn_usage", []string{start, text("step-1", login)}, "error", "sign-in has expired or was refused", ""},
		{"login expired", "turn_usage", []string{start, text("step-1", `\n⚠ agent executor error: generating and executing: request failed: oauth2: token expired and refresh token is not set\n`)}, "error", "agy acp --login", ""},
		{"quota", "turn_usage", []string{start, text("step-1", `\n⚠ You have exhausted your quota on this model.\n`)}, "error", "usage limit is reached", ""},
		{"too many requests", "turn_usage", []string{start, text("step-9", `\n⚠ RESOURCE_EXHAUSTED (code 429): lab message\n`)}, "error", "usage limit is reached", ""},
		{"no models", "turn_usage", []string{text("step-1", `\n⚠ failed to construct executor: plan model not specified; you must specify a valid model\n`)}, "error", "no list of models", ""},
		{"overloaded", "turn_usage", []string{start, text("step-9", `\n⚠ UNAVAILABLE (code 503): lab message\n`)}, "error", "UNAVAILABLE (code 503)", ""},
		{"after a tool", "turn_usage", []string{start, tokens, text("step-1", "Looking first."), tool, text("step-3", login)}, "error", "sign-in", "Looking first."},
		{"a model that writes the same", "turn_usage", []string{start, text("step-1", login), tokens}, "settled", "", "\n⚠ UNAUTHENTICATED (code 401): lab message\n"},
		{"the same, with its tokens first", "turn_usage", []string{start, tokens, text("step-1", login)}, "settled", "", "\n⚠ UNAUTHENTICATED (code 401): lab message\n"},
		{"a model that goes on", "turn_usage", []string{start, text("step-1", login), text("step-1", "is what it said."), tokens}, "settled", "", "\n⚠ UNAUTHENTICATED (code 401): lab message\nis what it said."},
		{"stopped by agy", "turn_usage", []string{start, text("step-1", login), `{"stopReason":"cancelled"}`}, "interrupted", "", "\n⚠ UNAUTHENTICATED (code 401): lab message\n"},
		{"an answer about a 401", "turn_usage", []string{start, text("step-1", "The server said UNAUTHENTICATED (code 401)."), tokens}, "settled", "", "The server said UNAUTHENTICATED (code 401)."},
		{"an agy that doesn't tell tokens", "config_options", []string{start, text("step-1", login)}, "settled", "", "\n⚠ UNAUTHENTICATED (code 401): lab message\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			sess, err := helperAntigravityAdapter(t, tc.mode, nil).StartSession(ctx, SessionRequest{ThreadID: "thr", RunID: "run", Cwd: t.TempDir()}, NewTurnControl(ctx))
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close()
			// A second turn that reuses the message IDs ends the same way.
			for _, turn := range []string{"turn", "again"} {
				if err := sess.SendTurn(ctx, TurnInput{TurnID: turn, MessageID: "msg-" + turn, Text: "updates:[" + strings.Join(tc.updates, ",") + "]"}); err != nil {
					t.Fatal(err)
				}
				got := ""
				var end *TurnCompletedEvent
				for timeout := time.After(10 * time.Second); end == nil; {
					select {
					case ev := <-sess.Events():
						if ev.Kind == EventTextDelta {
							got += ev.TextDelta.Delta
						}
						end = ev.TurnCompleted
					case <-timeout:
						t.Fatal("the turn didn't end")
					}
				}
				if end.Outcome != tc.outcome || !strings.Contains(end.Error, tc.says) || (tc.says == "") != (end.Error == "") {
					t.Errorf("%s: ended as %q with the error %q, want %q with %q", turn, end.Outcome, end.Error, tc.outcome, tc.says)
				}
				if got != tc.text {
					t.Errorf("%s: text = %q, want %q", turn, got, tc.text)
				}
			}
		})
	}
}
