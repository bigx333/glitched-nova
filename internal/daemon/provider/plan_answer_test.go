package provider

import (
	"bytes"
	"encoding/json"
	"errors"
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

// modeWire is Claude Code's stdin. It answers a set_permission_mode with reply.
type modeWire struct {
	wire
	s     *claudeSession
	reply string
}

func (w *modeWire) Write(p []byte) (int, error) {
	var f struct {
		RequestID string `json:"request_id"`
		Request   struct{ Subtype string }
	}
	if json.Unmarshal(p, &f) == nil && f.Request.Subtype == "set_permission_mode" {
		go w.s.handleLine([]byte(`{"type":"control_response","response":{"request_id":"` + f.RequestID + `",` + w.reply + `}}`))
	}
	return w.wire.Write(p)
}

// A plan with a picked access is let go only once Claude Code has said that it is
// in exactly that mode.
func TestClaudeBeginsAPlanOnlyWithTheConfirmedAccess(t *testing.T) {
	const ask, edits, full = protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	named := func(mode string) string { return `"subtype":"success","response":{"mode":"` + mode + `"}` }
	for _, tc := range []struct {
		picked protocol.PermissionMode
		reply  string
		begins bool
	}{
		{ask, named("default"), true},
		{ask, named("manual"), true},
		{ask, named("acceptEdits"), false},
		{edits, named("acceptEdits"), true},
		{edits, named("default"), false},
		{full, named("bypassPermissions"), true},
		{full, `"subtype":"error","error":"not launched with it"`, false},
		{edits, `"subtype":"success"`, false},
	} {
		s, _ := planSession(protocol.PermissionPlan)
		w := &modeWire{s: s, reply: tc.reply}
		s.stdin = w
		s.ask(t, "1", protocol.ToolExitPlan, planInput)
		s.ctrl = NewTurnControl(t.Context())
		s.req.Access = NewSessionAccess(protocol.PermissionPlan, s.ctrl)
		err := s.req.Access.DeliverPlan(tc.picked, func(mode protocol.PermissionMode) error {
			return s.RespondRequest(t.Context(), "1", map[string]any{"decision": "allow", "access": string(mode), "afterPlan": string(mode)})
		})
		if s.ctrl.StopRequested() == tc.begins || s.req.Access.State().Stopping == tc.begins {
			t.Fatalf("access %s, reply %s, stopped %v", tc.picked, tc.reply, s.ctrl.StopRequested())
		}
		var want error
		if !tc.begins {
			want = ErrPlanAccess
		}
		if begins := strings.Contains(w.String(), `"behavior":"allow"`); begins != tc.begins || !errors.Is(err, want) {
			t.Errorf("%s, answered %s: begins %v, %v", tc.picked, tc.reply, begins, err)
		}
	}
}

// Even without an explicit pick, leaving Plan for the thread's inherited
// access changes what the process can do. Never release it on a refusal.
func TestClaudeInheritedPlanAccessRequiresConfirmation(t *testing.T) {
	s, _ := planSession(protocol.PermissionPlan)
	s.ctrl = NewTurnControl(t.Context())
	s.req.Access = NewSessionAccess(protocol.PermissionPlan, s.ctrl)
	w := &modeWire{s: s, reply: `"subtype":"error","error":"refused"`}
	s.stdin = w
	s.ask(t, "plan", protocol.ToolExitPlan, planInput)
	err := s.req.Access.DeliverPlan(protocol.PermissionSupervised, func(mode protocol.PermissionMode) error {
		return s.RespondRequest(t.Context(), "plan", map[string]any{"decision": "allow", "afterPlan": string(mode)})
	})
	if !errors.Is(err, ErrPlanAccess) || !s.ctrl.StopRequested() || strings.Contains(w.String(), `"behavior":"allow"`) {
		t.Fatalf("refused plan: %v, %s", err, w)
	}
}
