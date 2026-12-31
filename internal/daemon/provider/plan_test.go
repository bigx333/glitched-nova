package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/testscript"
)

// plans returns the lists that evs tell, a line each.
func plans(evs []AgentEvent) (out []string) {
	for _, ev := range evs {
		if ev.PlanUpdated != nil {
			var steps []string
			for _, st := range ev.PlanUpdated.Steps {
				steps = append(steps, st.Title+"="+st.Status)
			}
			out = append(out, strings.Join(steps, ","))
		}
	}
	return out
}

func checkPlans(t *testing.T, evs []AgentEvent, want ...string) {
	t.Helper()
	if got := plans(evs); strings.Join(got, "|") != strings.Join(want, "|") || len(got) != len(want) {
		t.Errorf("plans = %q, want %q", got, want)
	}
}

// The frames are as Claude Code 2.1.358 sends them.
func TestClaudePlan(t *testing.T) {
	s := newContextTestClaudeSession(SessionRequest{})
	call := func(id, parent, todos, result string) {
		s.handleLine([]byte(`{"type":"assistant","parent_tool_use_id":` + parent + `,"message":{"id":"m` + id + `","content":[{"type":"tool_use","id":"` + id + `","name":"TodoWrite","input":{"todos":` + todos + `}}]}}`))
		if got := plans(drainEvents(s.events)); len(got) > 0 {
			t.Errorf("%s: a plan before the tool has taken it: %q", id, got)
		}
		s.handleLine([]byte(`{"type":"user","parent_tool_use_id":` + parent + `,"message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `",` + result + `}]}}`))
	}
	const ok = `"content":"Todos have been modified successfully."`
	call("1", "null", `[{"content":"One","status":"in_progress","activeForm":"Doing one"},{"content":"Two","status":"pending","activeForm":"Doing two"}]`, ok)
	checkPlans(t, drainEvents(s.events), "One=in_progress,Two=pending")
	call("2", "null", `[]`, ok)
	checkPlans(t, drainEvents(s.events), "")
	call("3", `"agent"`, `[{"content":"A subagent's","status":"pending"}]`, ok)
	call("4", "null", `[{"content":"Refused","status":"pending"}]`, `"content":"bad input","is_error":true`)
	call("5", "null", `null`, ok)
	checkPlans(t, drainEvents(s.events))
}

// The frames are as Codex 0.180.0 sends them.
func TestCodexPlan(t *testing.T) {
	s := newFrameCodexSession()
	for _, frame := range []string{
		`{"method":"turn/plan/updated","params":{"threadId":"own","turnId":"t","explanation":"why","plan":[{"step":"One","status":"completed"},{"step":"Two","status":"inProgress"},{"step":" ","status":"pending"}]}}`,
		`{"method":"turn/plan/updated","params":{"threadId":"sub","turnId":"st","plan":[{"step":"A subagent's","status":"pending"}]}}`,
		`{"method":"turn/plan/updated","params":{"threadId":"own","turnId":"t"}}`,
	} {
		s.handleMessage([]byte(frame))
	}
	checkPlans(t, drainEvents(s.events), "One=completed,Two=in_progress")
}

func TestACPPlan(t *testing.T) {
	s := &acpSession{adapter: NewAntigravityAdapter(AntigravityConfig{}), activeMessageID: "m",
		openItems: map[string]*acpOpenItem{}, events: make(chan AgentEvent, 64)}
	params, _ := json.Marshal(map[string]any{"sessionId": "s", "update": json.RawMessage(
		`{"sessionUpdate":"plan","entries":[{"content":"One","priority":"high","status":"completed"},{"content":"Two","status":"in_progress"}]}`)})
	s.handleNotification("session/update", params, params)
	checkPlans(t, drainEvents(s.events), "One=completed,Two=in_progress")
}

func TestClaudeGetsItsToDoTool(t *testing.T) {
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "claude"), filepath.Join(dir, "log")
	testscript.Write(t, bin, "#!/bin/sh\necho \"$CLAUDE_CODE_ENABLE_TODO_TOOLS $CLAUDE_CODE_ENABLE_TASKS\" > \"$LOG.part\"\nmv \"$LOG.part\" \"$LOG\"\ncat > /dev/null\n")
	for _, tc := range []struct{ tasks, want string }{{"", "1 0"}, {"1", "1 1"}} {
		env := map[string]string{"LOG": log}
		if tc.tasks != "" {
			env["CLAUDE_CODE_ENABLE_TASKS"] = tc.tasks
		}
		sess, err := NewClaudeAdapter(ClaudeConfig{BinaryPath: bin, Env: env}).StartSession(context.Background(), SessionRequest{ThreadID: "t"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var got []byte
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if got, err = os.ReadFile(log); err == nil {
				break
			}
		}
		_ = sess.Close()
		_ = os.Remove(log)
		if strings.TrimSpace(string(got)) != tc.want {
			t.Errorf("tasks %q: the CLI has %q, want %q", tc.tasks, got, tc.want)
		}
	}
}

// Codex has to start also if it refuses the key for its plan tool.
func TestCodexStartsWithoutPlanTool(t *testing.T) {
	for _, tc := range []struct {
		name, method, session string
		refuses               bool
	}{
		{"start", "thread/start", "", false},
		{"start refused", "thread/start", "", true},
		{"resume", "thread/resume", "old", false},
		{"resume refused", "thread/resume", "old", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin, log := filepath.Join(dir, "codex"), filepath.Join(dir, "log")
			refuse := ""
			if tc.refuses {
				refuse = `*tools.update_plan*) printf '{"id":%s,"error":{"code":-32600,"message":"failed to load configuration"}}\n' "$id" ;;`
			}
			testscript.Write(t, bin, `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in *'"method":"thread/'*) printf '%s\n' "$line" >> "$LOG" ;; esac
  case "$line" in
    `+refuse+`
    *'"method":"initialize"'*) printf '{"id":%s,"result":{}}\n' "$id" ;;
    *'"method":"thread/'*) printf '{"id":%s,"result":{"thread":{"id":"old"}}}\n' "$id" ;;
  esac
done
`)
			sess, err := NewCodexAdapter(CodexConfig{BinaryPath: bin, Env: map[string]string{"LOG": log}}).StartSession(context.Background(), SessionRequest{ThreadID: "t", ProviderSessionID: tc.session}, NewTurnControl(context.Background()))
			if err != nil {
				t.Fatal(err)
			}
			_ = sess.Close()
			raw, _ := os.ReadFile(log)
			calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
			want := 1
			if tc.refuses {
				want = 2
			}
			if len(calls) != want || !strings.Contains(calls[0], `"config":{"tools.update_plan.enabled":true}`) || !strings.Contains(calls[0], tc.method) {
				t.Fatalf("calls = %q", calls)
			}
			if tc.refuses && (strings.Contains(calls[1], "config") || !strings.Contains(calls[1], tc.method)) {
				t.Errorf("the second call is %s", calls[1])
			}
		})
	}
}
