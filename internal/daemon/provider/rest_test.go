package provider

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/testscript"
)

// A stand-in for Claude Code that does what the message says. The sleep it
// begins with is a helper of its own, as an MCP server is.
const restingClaude = `#!/bin/sh
cd "$(dirname "$0")"
say() { printf '%s\n' "$1"; }
sys() { say "{\"type\":\"system\",\"session_id\":\"s1\",$1}"; }
tool() { say "{\"type\":\"assistant\",\"session_id\":\"s1\",\"message\":{\"id\":\"m$n\",\"content\":[{\"type\":\"tool_use\",\"id\":\"t$n\",\"name\":\"$1\",\"input\":{}}]}}"; }
ask() { say "{\"type\":\"control_request\",\"request_id\":\"r$n\",\"request\":{\"subtype\":\"can_use_tool\",\"tool_name\":\"$1\",\"input\":{},\"permission_suggestions\":$2}}"; }
result() { say '{"type":"result","subtype":"success","session_id":"s1","result":""}'; }
printf '%s\n' "$*" >> args
# Whether it was told, as it started or by an answer, that Bash is allowed.
bash=ask
case "$*" in *'"permissions":{"allow":["Bash"'*) bash=allowed;; esac
/bin/sleep 60 >/dev/null 2>&1 &
n=0
sys '"subtype":"init","model":"claude-sonnet-4-6","cwd":"."'
while IFS= read -r line; do
  n=$((n + 1))
  case "$line" in *'{"behavior":"allow","destination":"session","rules":[{"toolName":"Bash"}],"type":"addRules"}'*) bash=allowed;; esac
  case "$line" in
  *'"plain"'*) result;;
  *'"task"'*) sys '"subtype":"task_started","task_id":"b1"'; result;;
  *'"task over"'*) sys '"subtype":"background_tasks_changed","tasks":[]'; result;;
  *'"old task"'*) sys '"subtype":"task_started","task_id":"b2"'; result;;
  *'"old task over"'*) sys '"subtype":"task_notification","task_id":"b2","status":"completed"'; result;;
  *'"cron"'*) tool CronCreate; result;;
  *'"cron over"'*) tool CronDelete; result;;
  *'"wakeup"'*) tool ScheduleWakeup; result;;
  *'"server"'*) /bin/sleep 60 >/dev/null 2>&1 & echo $! > server; result;;
  *'"rule"'*) ask Bash null;;
  *'"bash"'*) if [ $bash = allowed ]; then result; continue; fi
    ask Bash '[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"ls:*"}],"behavior":"allow","destination":"session"}]';;
  *'"edit"'*) ask Edit '[{"type":"setMode","mode":"acceptEdits","destination":"session"}]';;
  *'"folder"'*) ask Read '[{"type":"addDirectories","directories":["/x"],"destination":"session"}]';;
  *'"control_response"'*) result;;
  esac
done
`

func startResting(t *testing.T, bin string, req SessionRequest) (Session, *TurnControl) {
	t.Helper()
	ctrl := NewTurnControl(context.Background())
	req.ThreadID, req.Cwd = "t", t.TempDir()
	s, err := NewClaudeAdapter(ClaudeConfig{BinaryPath: bin}).StartSession(context.Background(), req, ctrl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ctrl.Cancel(); _ = s.Close() })
	return s, ctrl
}

// tellResting has the session do something, allows always whatever it asks
// for, and says how often it asked.
func tellResting(t *testing.T, s Session, text string) (asked int) {
	t.Helper()
	if err := s.SendTurn(context.Background(), TurnInput{Text: text}); err != nil {
		t.Fatal(err)
	}
	for limit := time.After(20 * time.Second); ; {
		select {
		case <-limit:
			t.Fatalf("%q doesn't end", text)
		case ev, open := <-s.Events():
			if !open {
				t.Fatalf("%q ends the session", text)
			}
			switch ev.Kind {
			case EventRuntimeRequest:
				asked++
				if err := s.RespondRequest(context.Background(), ev.RuntimeRequest.Request.ID, map[string]any{"decision": "always"}); err != nil {
					t.Fatal(err)
				}
			case EventTurnCompleted:
				return asked
			}
		}
	}
}

func restingCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "claude")
	testscript.Write(t, bin, restingClaude)
	return bin
}

// Claude Code stays while a task or a timer of its own goes on (224).
func TestClaudeSaysWhatKeepsItsProcess(t *testing.T) {
	s, _ := startResting(t, restingCLI(t), SessionRequest{})
	for _, step := range []struct{ text, why string }{
		{"plain", ""}, {"task", whyTask}, {"task over", ""}, {"old task", whyTask}, {"old task over", ""},
		{"cron", whyTimer}, {"cron over", ""}, {"wakeup", whyTimer},
	} {
		tellResting(t, s, step.text)
		if got := s.(Rester).Rest().Why; got != step.why {
			t.Errorf("after %q: %q, want %q", step.text, got, step.why)
		}
	}
}

// What the user allowed for the session goes to the one that resumes it, or
// keeps the process (224).
func TestClaudeRightsGoAlong(t *testing.T) {
	bin := restingCLI(t)
	s, _ := startResting(t, bin, SessionRequest{})
	tellResting(t, s, "bash")
	if n := tellResting(t, s, "bash"); n != 0 {
		t.Error("it asks again in the same session")
	}
	tellResting(t, s, "edit")
	rest := s.(Rester).Rest()
	if want := (Resting{Rights: SessionRights{Allowed: []string{"Bash", "Edit"}, Mode: "acceptEdits"}}); !reflect.DeepEqual(rest, want) {
		t.Fatalf("%+v, want %+v", rest, want)
	}
	next, _ := startResting(t, bin, SessionRequest{ProviderSessionID: "s1", Rights: rest.Rights})
	if n := tellResting(t, next, "bash"); n != 0 {
		t.Error("it asks again for what was allowed")
	}
	if n := tellResting(t, next, "rule"); n != 1 {
		t.Errorf("the user was asked %d times where a rule asks", n)
	}
	args, _ := os.ReadFile(filepath.Join(filepath.Dir(bin), "args"))
	if last := string(args); !strings.Contains(last, "--resume s1") || !strings.Contains(last, "--permission-mode acceptEdits") {
		t.Errorf("it was started with %s", last)
	}
	if tellResting(t, next, "folder"); next.(Rester).Rest().Why != whyGranted {
		t.Error("a folder that only Claude Code knows of would be lost")
	}
}

// The agent's own helpers don't keep it, but what its tools started does (224).
func TestWhatToolsStartedKeepsTheProcess(t *testing.T) {
	bin := restingCLI(t)
	s, ctrl := startResting(t, bin, SessionRequest{})
	tellResting(t, s, "plain")
	time.Sleep(toolStartSlack + 1100*time.Millisecond)
	first := time.Now()
	if left, err := ctrl.LeftRunning(context.Background(), first); left || err != nil {
		t.Fatalf("with its own helper: %v, %v", left, err)
	}
	tellResting(t, s, "server")
	if left, err := ctrl.LeftRunning(context.Background(), first); !left || err != nil {
		t.Fatalf("with a server: %v, %v", left, err)
	}
	raw, _ := os.ReadFile(filepath.Join(filepath.Dir(bin), "server"))
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("no server: %q", raw)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for i := 0; ; i++ {
		left, err := ctrl.LeftRunning(context.Background(), first)
		if err == nil && !left {
			break
		}
		if i == 50 {
			t.Fatalf("without it: %v, %v", left, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// In doubt it stays: a list that can't be read says so.
	for _, list := range []string{"", "1 2 3\n", "7 1 7 S Fri Foo 25 14:59:33 2026\n"} {
		if _, err := leftRunning([]byte(list), 7, 7, first); err == nil {
			t.Errorf("%q is taken for a list", list)
		}
	}
}

// Codex and ACP agents keep what is allowed for the session to themselves (224).
func TestOnlyALastingYesKeepsAnACPAgent(t *testing.T) {
	for decision, keeps := range map[string]bool{"allow": false, "always": true} {
		s := &acpSession{stdin: nopWriteCloser{}, serverRequests: map[string]*acpPendingRequest{"r": {Options: []acpPermissionOption{{OptionID: "a", Kind: "allow_once"}, {OptionID: "b", Kind: "allow_always"}}}}}
		if err := s.RespondRequest(context.Background(), "r", map[string]any{"decision": decision}); err != nil {
			t.Fatal(err)
		}
		if got := s.Rest().Why != ""; got != keeps {
			t.Errorf("%s: stays %v", decision, got)
		}
		c := &codexSession{stdin: nopWriteCloser{}, serverRequests: map[string]*codexPendingRequest{"r": {Method: "item/commandExecution/requestApproval"}}}
		if err := c.RespondRequest(context.Background(), "r", map[string]any{"decision": decision}); err != nil {
			t.Fatal(err)
		}
		if got := c.Rest().Why != ""; got != keeps {
			t.Errorf("Codex, %s: stays %v", decision, got)
		}
	}
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

func TestClaudeTaskRuns(t *testing.T) {
	s := &claudeSession{events: make(chan AgentEvent, 16), canStopTask: true}
	send := func(frame string) { s.followTask([]byte(frame)) }
	send(`{"subtype":"task_started","task_id":"same","run_id":"01","description":"first"}`)
	first := s.tasks["same"]
	send(`{"subtype":"background_tasks_changed","tasks":[{"task_id":"same","run_id":"02","description":"resumed"}]}`)
	second := s.tasks["same"]
	if first.StopID == "" || second.StopID == "" || first.StopID == second.StopID || second.Name != "resumed" {
		t.Fatalf("resume did not replace the task: %+v -> %+v", first, second)
	}
	if err := s.StopBackground(t.Context(), first.StopID); err != nil {
		t.Fatal(err)
	}
	send(`{"subtype":"task_started","task_id":"same","run_id":"01"}`)
	send(`{"subtype":"task_updated","task_id":"same","run_id":"01","patch":{"status":"completed"}}`)
	send(`{"subtype":"task_notification","task_id":"same","run_id":"01","status":"completed"}`)
	send(`{"subtype":"background_tasks_changed","tasks":[{"task_id":"same","run_id":"01"}]}`)
	if s.tasks["same"] != second || len(s.events) != 2 {
		t.Fatalf("late events changed the resumed task: %+v", s.tasks)
	}
	send(`{"subtype":"task_started","task_id":"same","run_id":"03","description":"again"}`)
	third := s.tasks["same"]
	send(`{"subtype":"task_notification","task_id":"same","run_id":"02","status":"stopped"}`)
	if third.StopID == "" || third.StopID == second.StopID || s.tasks["same"] != third {
		t.Fatalf("start did not replace the handle: %+v", s.tasks)
	}
	send(`{"subtype":"task_updated","task_id":"same","run_id":"03","patch":{"status":"completed"}}`)
	if len(s.tasks) != 0 {
		t.Fatalf("still running: %+v", s.tasks)
	}
}

func TestClaudeTaskRestartWithoutRunID(t *testing.T) {
	s := &claudeSession{events: make(chan AgentEvent, 12), canStopTask: true}
	send := func(frame string) { s.followTask([]byte(frame)) }
	start := `{"subtype":"task_started","task_id":"same","description":"run"}`
	send(start)
	first := s.tasks["same"].StopID
	send(start)
	second := s.tasks["same"].StopID
	if second == "" || first == second || taskID(s.tasks, first) != "" {
		t.Fatalf("a new start kept the old button: %q -> %q", first, second)
	}
	// A snapshot can supply a missing run ID. It is not another start.
	send(`{"subtype":"background_tasks_changed","tasks":[{"task_id":"same","run_id":"02"}]}`)
	if got := s.tasks["same"]; got.StopID != second || got.runID != "02" {
		t.Fatalf("snapshot changed the button or lost its run: %+v", got)
	}
	send(start)
	if got := s.tasks["same"]; got.StopID == second || got.StopID == "" || got.runID != "" {
		t.Fatalf("ignored an unnumbered start after a numbered run: %+v", got)
	}
	send(`{"subtype":"task_started","task_id":"same","run_id":"03"}`)
	send(`{"subtype":"task_notification","task_id":"same","status":"completed"}`)
	if len(s.tasks) != 0 {
		t.Fatalf("ignored unnumbered completion: %+v", s.tasks)
	}
}
