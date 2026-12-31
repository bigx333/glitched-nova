package provider

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

type wire struct{ bytes.Buffer }

func (*wire) Close() error { return nil }

// last is the answer that the agent got last.
func (w *wire) last(t *testing.T) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(w.String()), "\n")
	var frame struct {
		Response struct {
			Response map[string]any `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &frame); err != nil {
		t.Fatal(err)
	}
	return frame.Response.Response
}

func planSession(launched protocol.PermissionMode) (*claudeSession, *wire) {
	w := &wire{}
	return &claudeSession{
		req: SessionRequest{ThreadID: "t", PermissionMode: launched}, stdin: w, events: make(chan AgentEvent, 32), done: make(chan struct{}),
		pendingRequests: map[string]*claudePendingRequest{}, allowedTools: map[string]bool{},
	}, w
}

func (s *claudeSession) ask(t *testing.T, id, tool, input string) (protocol.RuntimeRequest, bool) {
	t.Helper()
	s.handleControlRequest(id, json.RawMessage(`{"subtype":"can_use_tool","tool_name":"`+tool+`","tool_use_id":"call-`+id+`","input":`+input+`}`), nil)
	select {
	case ev := <-s.events:
		return ev.RuntimeRequest.Request, true
	default:
		return protocol.RuntimeRequest{}, false
	}
}

const planInput = `{"plan":"## Do X\n\n1. Now","planFilePath":"/p.md"}`

func TestPlanGoesWithTheRequest(t *testing.T) {
	s, _ := planSession(protocol.PermissionPlan)
	if req, _ := s.ask(t, "1", protocol.ToolExitPlan, planInput); req.Plan() != "## Do X\n\n1. Now" || !req.OnceOnly || req.ToolCallID != "call-1" {
		t.Errorf("request = %+v", req)
	}
	if req, _ := s.ask(t, "2", protocol.ToolExitPlan, `{}`); req.Plan() != "" || req.Description == "" || !req.EndsPlan() {
		t.Errorf("request without a plan = %+v", req)
	}
}

// After its plan was allowed, the agent has the access that the hub names, and
// never more.
func TestAllowedPlanGivesTheNamedAccess(t *testing.T) {
	for _, c := range []struct {
		launched, after protocol.PermissionMode
		fullAfter       bool   // FullAfterPlan, as it was launched
		mode            string // "" if it stays in plan mode
	}{
		{protocol.PermissionPlan, protocol.PermissionSupervised, false, "default"},
		{protocol.PermissionPlan, protocol.PermissionSupervised, true, "default"}, // Lowered meanwhile.
		{protocol.PermissionPlan, protocol.PermissionAutoEdit, false, "acceptEdits"},
		{protocol.PermissionPlan, protocol.PermissionFullAccess, false, "acceptEdits"}, // It can't switch to bypassPermissions.
		{protocol.PermissionPlan, protocol.PermissionFullAccess, true, "bypassPermissions"},
		{protocol.PermissionFullAccess, protocol.PermissionFullAccess, false, "bypassPermissions"},
		{protocol.PermissionFullAccess, protocol.PermissionSupervised, false, "default"},
		{protocol.PermissionPlan, protocol.PermissionPlan, true, ""},
		{protocol.PermissionPlan, "", true, ""}, // The hub always names one.
		{protocol.PermissionPlan, "unknown", true, ""},
	} {
		s, w := planSession(c.launched)
		s.req.FullAfterPlan = c.fullAfter
		s.ask(t, "1", protocol.ToolExitPlan, planInput)
		if err := s.RespondRequest(t.Context(), "1", map[string]any{"decision": "allow", "afterPlan": string(c.after)}); err != nil {
			t.Fatal(err)
		}
		got := w.last(t)
		if c.mode == "" {
			if got["behavior"] != "deny" || got["updatedPermissions"] != nil || got["message"] != planReadOnlyText {
				t.Errorf("%q: answer = %v, want it to stay in plan mode", c.after, got)
			}
		} else {
			raw, _ := json.Marshal(got["updatedPermissions"])
			if want := `[{"destination":"session","mode":"` + c.mode + `","type":"setMode"}]`; got["behavior"] != "allow" || string(raw) != want {
				t.Errorf("%q: answer = %v, want mode %s", c.after, got, c.mode)
			}
		}
		if s.grantedMode != "" {
			t.Errorf("%q: the next process would start with %s", c.after, s.grantedMode)
		}
		// With full access, Claude Code only asks where a rule says so.
		if _, asks := s.ask(t, "2", "Bash", `{"command":"git push"}`); !asks {
			t.Errorf("%q: Nova answered for the user", c.after)
		}
		if _, asks := s.ask(t, "3", "AskUserQuestion", `{"questions":[{"question":"A or B?"}]}`); !asks {
			t.Errorf("%q: a question was answered without the user", c.after)
		}
	}
}

// Only a yes ends plan mode.
func TestAPlanNeedsAYes(t *testing.T) {
	s, w := planSession(protocol.PermissionPlan)
	s.ask(t, "1", protocol.ToolExitPlan, planInput)
	if err := s.RespondRequest(t.Context(), "1", map[string]any{"decision": "maybe", "afterPlan": string(protocol.PermissionFullAccess)}); err != nil {
		t.Fatal(err)
	}
	if got := w.last(t); got["behavior"] != "deny" || got["updatedPermissions"] != nil {
		t.Errorf("answer = %v", got)
	}
}

// Claude takes a bare note for the error of its tool, and may do the opposite.
func TestPlanChangesAreTheUsersWords(t *testing.T) {
	s, w := planSession(protocol.PermissionPlan)
	s.ask(t, "1", protocol.ToolExitPlan, planInput)
	if err := s.RespondRequest(t.Context(), "1", map[string]any{"decision": "deny", "note": "Skip step 1"}); err != nil {
		t.Fatal(err)
	}
	if got := w.last(t); got["behavior"] != "deny" || got["message"] != planChangesText+"Skip step 1" {
		t.Errorf("answer = %v", got)
	}
}

// Claude Code can only go to full access if it was started for that.
func TestClaudeSaysWhichAccessAPlanCanHave(t *testing.T) {
	for _, launched := range []bool{false, true} {
		s, _ := planSession(protocol.PermissionPlan)
		s.req.FullAfterPlan = launched
		if got := s.PlanAccessProblem(protocol.PermissionFullAccess); (got == "") != launched {
			t.Errorf("started for it %v: %q", launched, got)
		}
		if got := s.PlanAccessProblem(protocol.PermissionAutoEdit); got != "" {
			t.Errorf("to accept edits: %q", got)
		}
	}
}

// If Claude Code says that it went on with more than it was told, it is stopped.
func TestClaudeIsStoppedIfItGoesOnFromAPlanWithMore(t *testing.T) {
	const ask, edits, full = protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	for _, tc := range []struct {
		picked protocol.PermissionMode
		modes  []string
		over   bool
	}{
		{ask, []string{"plan", "default"}, false},
		{ask, []string{"plan", "acceptEdits"}, true},
		{ask, []string{"bypassPermissions"}, true},
		{ask, []string{"auto"}, true},
		{edits, []string{"default"}, false},
		{edits, []string{"acceptEdits"}, false},
		{edits, []string{"bypassPermissions"}, true},
		{full, []string{"bypassPermissions"}, false},
		{ask, []string{"default", "acceptEdits"}, false}, // The user allowed that later.
	} {
		s, _ := planSession(protocol.PermissionPlan)
		s.req.FullAfterPlan = true
		s.ask(t, "1", protocol.ToolExitPlan, planInput)
		if err := s.RespondRequest(t.Context(), "1", map[string]any{"decision": "allow", "afterPlan": string(tc.picked)}); err != nil {
			t.Fatal(err)
		}
		for _, mode := range tc.modes {
			s.handleLine([]byte(`{"type":"system","subtype":"status","status":null,"permissionMode":"` + mode + `"}`))
		}
		over := false
		for len(s.events) > 0 {
			ev := <-s.events
			over = over || ev.Notice == PlanAccessOver
		}
		if over != tc.over {
			t.Errorf("%s, then %v: stopped %v", tc.picked, tc.modes, over)
		}
	}
}
