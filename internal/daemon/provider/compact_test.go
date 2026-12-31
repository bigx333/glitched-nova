package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/testscript"
)

// fakeCLI writes a shell program that answers each line of its input.
func fakeCLI(t *testing.T, cases string) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "cli"), filepath.Join(dir, "log")
	script := "#!/bin/sh\nwhile IFS= read -r line; do\nprintf '%s\\n' \"$line\" >> '" + log + "'\n" +
		"id=$(printf '%s' \"$line\" | sed -n 's/.*\"id\":\\([0-9]*\\).*/\\1/p')\ncase \"$line\" in\n" + cases + "\nesac\ndone\n"
	testscript.Write(t, bin, script)
	return bin, log
}

func compactWith(t *testing.T, a ProviderAdapter, sessionID, words string) CompactedEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sess, err := a.StartSession(ctx, SessionRequest{ThreadID: "t", ProviderSessionID: sessionID, Cwd: t.TempDir(), ResumeOnly: true, CompactAsked: true}, NewTurnControl(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if err := sess.SendTurn(ctx, TurnInput{Text: words, Compact: true}); err != nil {
		t.Fatal(err)
	}
	var said *CompactedEvent
	for {
		select {
		case <-ctx.Done():
			t.Fatal("the turn doesn't end")
		case ev, open := <-sess.Events():
			if !open {
				t.Fatal("the session ended")
			}
			switch ev.Kind {
			case EventCompacted:
				said = ev.Compacted
			case EventTurnCompleted:
				if said == nil {
					t.Fatal("nothing says how it went")
				}
				return *said
			}
		}
	}
}

// Codex compacts on request with a call of its own, and says so (110).
func TestCodexCompactsOnRequest(t *testing.T) {
	bin, log := fakeCLI(t, `*'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id" ;;
*'"method":"thread/resume"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"thread":{"id":"thr"}}}\n' "$id" ;;
*'"method":"thread/compact/start"'*)
  printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
  printf '{"jsonrpc":"2.0","method":"turn/started","params":{"threadId":"thr","turn":{"id":"turn_c"}}}\n'
  printf '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr","turnId":"turn_c","item":{"type":"contextCompaction","id":"c1"}}}\n'
  printf '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr","turn":{"id":"turn_c","status":"completed"}}}\n' ;;
*'"method":'*'"id":'*|*'"id":'*'"method":'*) printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id" ;;`)
	if got := compactWith(t, NewCodexAdapter(CodexConfig{BinaryPath: bin}), "thr", ""); got.Error != "" {
		t.Fatalf("it failed: %s", got.Error)
	}
	raw, _ := os.ReadFile(log)
	if strings.Contains(string(raw), "turn/start\"") || strings.Contains(string(raw), "thread/start\"") {
		t.Fatalf("Codex was asked for a turn or another thread:\n%s", raw)
	}
}

// Claude Code compacts on request, with the user's words, and says so or why
// not (110).
func TestClaudeCompactsOnRequest(t *testing.T) {
	for want, answer := range map[string]string{
		"":          `{"type":"system","subtype":"compact_boundary","session_id":"s","compact_metadata":{"trigger":"manual","pre_tokens":90000,"post_tokens":9000}}`,
		"too short": `{"type":"system","subtype":"status","session_id":"s","compact_result":"failed","compact_error":"too short"}`,
	} {
		bin, log := fakeCLI(t, `*'"type":"user"'*)
  printf '%s\n' '`+answer+`'
  printf '{"type":"result","subtype":"success","is_error":false,"session_id":"s","result":""}\n' ;;`)
		if got := compactWith(t, NewClaudeAdapter(ClaudeConfig{BinaryPath: bin}), "s", "keep the plan"); got.Error != want {
			t.Errorf("said %q, want %q", got.Error, want)
		}
		if raw, _ := os.ReadFile(log); !strings.Contains(string(raw), "/compact keep the plan") {
			t.Errorf("Claude Code was sent %s", raw)
		}
	}
}

// While a turn runs, the agents tell of their own compactions when they begin and
// when they end, with the size if they know it. Those of their subagents don't count.
func TestAgentsTellOfTheirOwnCompactions(t *testing.T) {
	claude := func(lines ...string) []AgentEvent {
		s := newContextTestClaudeSession(SessionRequest{})
		claudeInit(s, "claude-opus-5-5")
		drainEvents(s.events)
		for _, l := range lines {
			s.handleLine([]byte(l))
		}
		return drainEvents(s.events)
	}
	codex := func(frames ...[2]string) []AgentEvent {
		s := newFrameCodexSession()
		for _, f := range frames {
			s.handleNotification(f[0], json.RawMessage(f[1]), []byte(f[1]))
		}
		return drainEvents(s.events)
	}
	usage := [2]string{"thread/tokenUsage/updated", `{"threadId":"own","turnId":"t","tokenUsage":{"last":{"inputTokens":239000,"outputTokens":1000,"totalTokens":240000},"modelContextWindow":272000}}`}
	counts := func(last, total int) [2]string {
		return [2]string{"thread/tokenUsage/updated", fmt.Sprintf(`{"threadId":"own","turnId":"t","tokenUsage":{"last":{"totalTokens":%d},"total":{"totalTokens":%d},"modelContextWindow":272000}}`, last, total)}
	}
	begins := [2]string{"item/started", `{"threadId":"own","turnId":"t","item":{"type":"contextCompaction","id":"c"}}`}
	ends := [2]string{"item/completed", `{"threadId":"own","turnId":"t","item":{"type":"contextCompaction","id":"c"}}`}
	older := [2]string{"thread/compacted", `{"threadId":"own","turnId":"t"}`}
	const starts, boundary = `{"type":"system","subtype":"status","status":"compacting","session_id":"s"}`, `{"type":"system","subtype":"compact_boundary","session_id":"s","compact_metadata":{"trigger":"auto","pre_tokens":367000,"post_tokens":21000}}`
	inSubagent := strings.NewReplacer(`"session_id":"s"`, `"session_id":"s","parent_tool_use_id":"toolu_1"`)
	for name, tc := range map[string]struct {
		events []AgentEvent
		want   []CompactedEvent // of zero for one that begins
	}{
		"Claude Code":              {claude(starts, `{"type":"system","subtype":"status","status":null,"compact_result":"success","session_id":"s"}`, boundary), []CompactedEvent{{}, {Before: 367_000, After: 21_000}}},
		"Claude Code, failed":      {claude(starts, `{"type":"system","subtype":"status","status":null,"compact_result":"failed","compact_error":"too short","session_id":"s"}`), []CompactedEvent{{}, {Error: "too short"}}},
		"Claude Code's subagent":   {claude(inSubagent.Replace(starts), inSubagent.Replace(boundary)), nil},
		"Claude Code, with a code": {claude(`{"type":"system","subtype":"status","status":null,"compact_result":"failed","compact_error":"too_few_groups","session_id":"s"}`), []CompactedEvent{{Error: "The conversation has too few messages"}}},
		// As codex-cli 0.180.0 sends it: the old size once more, what the summary took, and the new size.
		"Codex, with its size":      {codex(counts(30_000, 39_000), begins, counts(30_000, 39_000), counts(4_000, 43_000), counts(10_450, 43_000), ends), []CompactedEvent{{}, {Before: 30_000, After: 10_450}}},
		"Claude Code, with a login": {claude(`{"type":"system","subtype":"status","status":null,"compact_result":"failed","compact_error":"no access for someone@example.com","session_id":"s"}`), []CompactedEvent{{Error: "no access for [hidden]"}}},
		"Codex, resumed":            {codex(begins, counts(30_000, 39_000), counts(4_000, 43_000), counts(10_450, 43_000), ends), []CompactedEvent{{}, {Before: 30_000, After: 10_450}}},
		"Codex, never counted anew": {codex(counts(30_000, 39_000), begins, counts(30_000, 39_000), counts(4_000, 43_000), ends), []CompactedEvent{{}, {Before: 30_000}}},
		"Codex":                     {codex(usage, begins, ends, older), []CompactedEvent{{}, {Before: 240_000}}},
		"Codex, older":              {codex(usage, older), []CompactedEvent{{Before: 240_000}}},
		"Codex, before it says how": {codex(begins, ends), []CompactedEvent{{}, {}}},
	} {
		var got []CompactedEvent
		for _, ev := range tc.events {
			switch ev.Kind {
			case EventCompacting:
				got = append(got, CompactedEvent{})
			case EventCompacted:
				got = append(got, *ev.Compacted)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s tells %+v, want %+v", name, got, tc.want)
		}
	}
}
