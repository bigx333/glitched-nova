package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeAgent writes a program that runs script.
func fakeAgent(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestCodexSaysWhyItQuitAtStart(t *testing.T) {
	const answerFirst = `read -r line; echo '{"jsonrpc":"2.0","id":1,"result":{}}'; read -r line; read -r line; `
	for name, tc := range map[string]struct {
		script    string
		want      []string
		never     string
		early     bool
		temporary bool
	}{
		"with stderr":        {`echo "Error: database is locked" >&2; exit 1`, []string{"codex initialize: ", "exit status 1", "database is locked"}, "", true, true},
		"after the request":  {`read -r line; echo "Error: database is locked" >&2; exit 1`, []string{"codex initialize: ", "exit status 1", "database is locked"}, "", true, true},
		"without output":     {`exit 3`, []string{"exit status 3", "no reason given"}, "", true, true},
		"without an error":   {`exit 0`, []string{"exit status 0", "no reason given"}, "", true, true},
		"killed":             {`kill -9 $$`, []string{"signal: killed"}, "", true, true},
		"wrong flag":         {`echo "error: unexpected argument '--nope' found" >&2; exit 2`, []string{"exit status 2", "'--nope'"}, "", true, false},
		"no login":           {`echo "Not logged in as dev@nova.local. Run codex login" >&2; exit 1`, []string{"Not logged in", "codex login"}, "dev@nova.local", true, false},
		"unreadable config":  {`echo "Error loading config.toml: Permission denied (os error 13)" >&2; exit 1`, []string{"config.toml", "Permission denied"}, "", true, false},
		"refused":            {`read -r line; echo '{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"no"}}'; exit 1`, []string{"codex initialize: ", "no"}, "", true, false},
		"disk full":          {`echo "No space left on device (os error 28)" >&2; exit 1`, []string{"No space left"}, "", true, false},
		"after it had begun": {answerFirst + `echo "state db broke" >&2; exit 1`, []string{"codex thread/start: ", "exit status 1", "state db broke"}, "", false, false},
		"child has stderr":   {`sleep 3 >/dev/null & echo "gone" >&2; exit 1`, []string{"exit status 1", "gone"}, "", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			a := NewCodexAdapter(CodexConfig{BinaryPath: fakeAgent(t, tc.script), Env: map[string]string{"CODEX_HOME": t.TempDir()}})
			_, err := a.StartSession(ctx, SessionRequest{ThreadID: "t", Cwd: t.TempDir()}, NewTurnControl(ctx))
			if name != "refused" && !errors.Is(err, ErrSessionClosed) {
				t.Fatalf("err = %v, want ErrSessionClosed", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %q, lacks %q", err, want)
				}
			}
			if tc.never != "" && strings.Contains(err.Error(), tc.never) {
				t.Errorf("err = %q tells %q", err, tc.never)
			}
			var early *StartError
			if got := errors.As(err, &early); got != tc.early {
				t.Fatalf("a StartError: %v, want %v", got, tc.early)
			}
			if tc.early && early.Temporary != tc.temporary {
				t.Errorf("temporary = %v, want %v", early.Temporary, tc.temporary)
			}
		})
	}
}

func TestACPAndClaudeSayWhyTheyQuit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bin := fakeAgent(t, `echo "Error: database is locked" >&2; exit 1`)
	_, err := NewACPAdapter(ACPConfig{BinaryPath: bin}).StartSession(ctx, SessionRequest{ThreadID: "t", Cwd: t.TempDir()}, NewTurnControl(ctx))
	if err == nil || !strings.Contains(err.Error(), "exit status 1") || strings.Count(err.Error(), "database is locked") != 1 {
		t.Errorf("acp: %v", err)
	}
	sess, err := NewClaudeAdapter(ClaudeConfig{BinaryPath: bin}).StartSession(ctx, SessionRequest{ThreadID: "t", Cwd: t.TempDir()}, NewTurnControl(ctx))
	if err != nil {
		t.Fatal(err)
	}
	<-sess.(*claudeSession).done
	if err := sess.SendTurn(ctx, TurnInput{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "exit status 1") || !strings.Contains(err.Error(), "database is locked") {
		t.Errorf("claude: %v", err)
	}
}

func TestQuitByNovaIsNotTheAgentsFault(t *testing.T) {
	parent, stop := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, stop)
	a := NewCodexAdapter(CodexConfig{BinaryPath: fakeAgent(t, `echo "bye" >&2; read -r line; sleep 20`)})
	_, err := a.StartSession(context.Background(), SessionRequest{ThreadID: "t", Cwd: t.TempDir()}, NewTurnControl(parent))
	var early *StartError
	if err == nil || !strings.Contains(err.Error(), "by Glitched Nova") || errors.As(err, &early) {
		t.Errorf("err = %v", err)
	}
}

// A secret that Nova knows is hidden before the line is cut in its middle.
func TestQuitHidesKnownSecretsBeforeItCuts(t *testing.T) {
	ctx, ctrl := context.Background(), NewTurnControl(nil)
	ctrl.Redact = func(s string) string { return strings.ReplaceAll(s, "correct horse battery", "[PHRASE]") }
	line := strings.Repeat("x ", 70) + "correct horse battery"
	_, err := NewCodexAdapter(CodexConfig{BinaryPath: fakeAgent(t, `echo "`+line+`" >&2; exit 1`)}).StartSession(ctx, SessionRequest{ThreadID: "t", Cwd: t.TempDir()}, ctrl)
	if err == nil || strings.Contains(err.Error(), "correct") || !strings.Contains(err.Error(), "[PHRASE]") {
		t.Errorf("err = %v", err)
	}
}

// A stop may come before the process is known to its TurnControl.
func TestCloseEndsABlockedWrite(t *testing.T) {
	ctx := context.Background()
	sess, err := NewClaudeAdapter(ClaudeConfig{BinaryPath: fakeAgent(t, `exec sleep 60`)}).StartSession(ctx, SessionRequest{ThreadID: "t", Cwd: t.TempDir()}, NewTurnControl(ctx))
	if err != nil {
		t.Fatal(err)
	}
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		_ = sess.(*claudeSession).writeJSON(strings.Repeat("x", 1<<20))
	}()
	time.Sleep(200 * time.Millisecond)
	closed := make(chan struct{})
	go func() { defer close(closed); _ = sess.Close() }()
	for _, ch := range []chan struct{}{wrote, closed} {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal("the write or the close still blocks")
		}
	}
}

func TestLaunchErrors(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		dir       string
		err       error
		temporary bool
		want      string
	}{
		{dir, syscall.ETXTBSY, true, "text file busy"},
		{dir, syscall.ENOENT, true, "no such file"},
		{dir, syscall.EACCES, false, "permission denied"},
		{filepath.Join(dir, "gone"), syscall.ENOENT, false, "gone doesn't exist"},
	} {
		var early *StartError
		if err := launchError("start", tc.dir, tc.err); !errors.As(err, &early) || early.Temporary != tc.temporary || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("launchError(%v) = %v, %+v", tc.err, err, early)
		}
	}
}

func TestLastWords(t *testing.T) {
	const id = "0199f3a2-7c1b-7d10-9a51-3f2d8c9b1a77"
	for _, tc := range []struct{ said, want string }{
		{"", ""},
		{"one\ntwo\n\nthree\nfour\n", "two\nthree\nfour"},
		{"\x1b[31mError:\x1b[0m bad", "Error: bad"},
		{"Error: Cannot find module 'x'\n    at load (node:internal:1)\n    at run (a.js:2)\n\nNode.js v22.1.0", "Error: Cannot find module 'x'"},
		{"boom\nHOME=/home/me\nexport GH=1\n  ^\n", "boom"},
		{"no rollout found for thread " + id, "no rollout found for thread " + id},
		{"key sk-abcDEF1234567890 refused", "key [hidden] refused"},
		{"Authorization: Bearer abc.def", "Authorization: [hidden] [hidden]"},
		{`{"access_token": "abc def", "x": 1}`, `{"access_token": [hidden], "x": 1}`},
		{"OPENAI_API_KEY=abc123 was refused", ""},
		{"refresh token: abcdefghijklmnopqrst", "refresh token: [hidden]"},
		{"refresh token: expired", "refresh token: expired"},
		{"API key: correcthorse", "API key: [hidden]"},
		{"password: correcthorse", "password: [hidden]"},
		{"GET https://me:pw@host/x failed", "GET https://[hidden]@host/x failed"},
		{"for me.too@example.co.uk now", "for [hidden] now"},
		{"saw 0123456789abcdef0123456789abcdef01", "saw [hidden]"},
		{"start\n-----BEGIN PRIVATE KEY-----\nabc/def\n-----END PRIVATE KEY-----\nend", "start\n[hidden]\nend"},
		{strings.Repeat("word ", 40), strings.TrimSpace(strings.Repeat("word ", 32)) + "…"},
		{strings.Repeat("x", 400), "…"},
	} {
		if got := lastWords(HideSecrets(tc.said)); got != tc.want {
			t.Errorf("lastWords(%q) = %q, want %q", tc.said, got, tc.want)
		}
	}
}
