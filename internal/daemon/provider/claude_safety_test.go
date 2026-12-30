package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type bufferWriteCloser struct{ bytes.Buffer }

func (*bufferWriteCloser) Close() error { return nil }

// Claude Code asks about a command its safety check can't judge in every mode.
// The user hears why, and "always" allows that command alone.
func TestClaudeSafetyCheckIsAllowedOnce(t *testing.T) {
	const check = `{"type":"control_request","request_id":"%","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"x"},"decision_reason":"Can't read this command.","decision_reason_type":"safetyCheck","suppress_always_allow_rule":true,"permission_suggestions":[{"type":"setMode","mode":"bypassPermissions","destination":"session"}]}}`
	out := &bufferWriteCloser{}
	events := make(chan AgentEvent, 8)
	s := &claudeSession{stdin: out, events: events, allowedTools: map[string]bool{}, pendingRequests: map[string]*claudePendingRequest{}}
	ask := func(id string) {
		t.Helper()
		s.handleLine([]byte(strings.Replace(check, "%", id, 1)))
		select {
		case ev := <-events:
			if r := ev.RuntimeRequest.Request; r.ID != id || r.Reason != "Can't read this command." || !r.OnceOnly {
				t.Fatalf("request = %+v", r)
			}
		default:
			t.Fatalf("%s wasn't asked; wrote %s", id, out)
		}
	}
	answer := func(id string) map[string]any {
		t.Helper()
		out.Reset()
		if err := s.RespondRequest(context.Background(), id, map[string]any{"decision": "always", "rulePattern": "Bash"}); err != nil {
			t.Fatal(err)
		}
		var frame struct {
			Response struct{ Response map[string]any }
		}
		if err := json.Unmarshal(out.Bytes(), &frame); err != nil {
			t.Fatal(err)
		}
		return frame.Response.Response
	}
	ask("r1")
	if res := answer("r1"); res["behavior"] != "allow" || res["updatedPermissions"] != nil || len(s.allowedTools) != 0 {
		t.Fatalf("answer = %v, allowed for the session: %v", res, s.allowedTools)
	}
	// "Always allow" of an ordinary Bash request doesn't cover the check.
	s.allowedTools["Bash"] = true
	ask("r2")
}
