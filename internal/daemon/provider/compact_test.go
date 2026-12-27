package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeCLI writes a shell program that answers each line of its input.
func fakeCLI(t *testing.T, cases string) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "cli"), filepath.Join(dir, "log")
	script := "#!/bin/sh\nwhile IFS= read -r line; do\nprintf '%s\\n' \"$line\" >> '" + log + "'\n" +
		"id=$(printf '%s' \"$line\" | sed -n 's/.*\"id\":\\([0-9]*\\).*/\\1/p')\ncase \"$line\" in\n" + cases + "\nesac\ndone\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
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
