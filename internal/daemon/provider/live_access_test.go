package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// Answer a control request on the same wire as the next permission check.
type accessWire func([]byte)

func (w accessWire) Write(b []byte) (int, error) { w(b); return len(b), nil }
func (accessWire) Close() error                  { return nil }

func lower(t *testing.T, s PermissionLowerer) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	return s.LowerPermission(ctx, protocol.PermissionSupervised)
}

func TestClaudeLiveAccess(t *testing.T) {
	for _, tt := range []struct {
		subtype, mode string
		ok            bool
	}{
		{"success", "default", true}, {"success", "manual", true},
		{"success", "", false}, {"success", "bypassPermissions", false},
		{"error", "default", false}, {"", "default", false},
	} {
		t.Run(tt.subtype+"/"+tt.mode, func(t *testing.T) {
			s := &claudeSession{req: SessionRequest{Access: NewSessionAccess(protocol.PermissionFullAccess, nil)}, events: make(chan AgentEvent, 2), pendingRequests: map[string]*claudePendingRequest{}}
			s.stdin = accessWire(func(b []byte) {
				var msg struct {
					ID      string `json:"request_id"`
					Request struct{ Subtype, Mode string }
				}
				if json.Unmarshal(b, &msg) != nil || msg.ID == "" || msg.Request.Subtype != "set_permission_mode" || msg.Request.Mode != "default" {
					t.Fatalf("control = %s", b)
				}
				s.handleLine([]byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":%q,"request_id":%q,"response":{"mode":%q}}}`, tt.subtype, msg.ID, tt.mode)))
			})
			if err := lower(t, s); (err == nil) != tt.ok {
				t.Fatalf("lower: %v", err)
			}
			if got := s.req.Access.State().Upper; (got == protocol.PermissionSupervised) != tt.ok {
				t.Fatalf("live mode %s, confirmed %t", got, tt.ok)
			}
			s.handleLine([]byte(`{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"x"}}}`))
			requireAccessQuestion(t, s.events)
		})
	}
}

func requireAccessQuestion(t *testing.T, events <-chan AgentEvent) {
	t.Helper()
	select {
	case ev := <-events:
		if ev.RuntimeRequest == nil {
			t.Fatalf("expected question, got %v", ev.Kind)
		}
	default:
		t.Fatal("the next tool didn't ask")
	}
}

func TestACPLiveAccess(t *testing.T) {
	for _, tt := range []struct {
		advertised, response string
		ok                   bool
	}{
		{"ask", `"result":{}`, true}, {"ask", `"result":null`, false},
		{"ask", `"error":{"code":-32601,"message":"unsupported"}`, false},
		{"ask", `"result":{"success":false}`, false},
		{"ask", `"result":{"currentModeId":"yolo"}`, false},
		{"dont_ask", "", false},
		{"config", `"result":{"configOptions":[{"id":"mode","currentValue":"ask"}]}`, true},
		{"config", `"result":{"configOptions":[{"id":"mode","currentValue":"yolo"}]}`, false},
		{"config", `"result":{"configOptions":[{"id":"other","category":"mode","currentValue":"ask"}]}`, false},
		{"config", `"result":{}`, false},
	} {
		t.Run(tt.advertised, func(t *testing.T) {
			s := &acpSession{providerSessionID: "sid", req: SessionRequest{PermissionMode: protocol.PermissionFullAccess}, currentModeID: "yolo",
				events: make(chan AgentEvent, 2), pendingRPC: map[int64]func(acpRPCResponse){}, serverRequests: map[string]*acpPendingRequest{}}
			if tt.advertised == "config" {
				if err := json.Unmarshal([]byte(`[{"id":"mode","type":"select","currentValue":"yolo","options":[{"value":"ask","name":"Ask"}]}]`), &s.configOptions); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := json.Unmarshal([]byte(fmt.Sprintf(`{"availableModes":[{"id":%q}]}`, tt.advertised)), &s.modesState); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			s.stdin = accessWire(func(b []byte) {
				var msg struct {
					ID     int
					Method string
					Params struct{ SessionID, ModeID, ConfigID, Value string }
				}
				if err := json.Unmarshal(b, &msg); err != nil {
					t.Fatal(err)
				}
				p := msg.Params
				if p.SessionID != "sid" || !(msg.Method == "session/set_mode" && p.ModeID == "ask" || msg.Method == "session/set_config_option" && p.ConfigID == "mode" && p.Value == "ask") {
					t.Fatalf("unexpected frame %s", b)
				}
				called = true
				s.handleMessage([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,%s}`, msg.ID, tt.response)))
				// This can arrive before the caller wakes up to read the reply.
				s.handleMessage([]byte(`{"jsonrpc":"2.0","id":44,"method":"session/request_permission","params":{"sessionId":"sid","toolCall":{"title":"Write","kind":"edit"},"options":[{"optionId":"ok","kind":"allow_once"}]}}`))
			})
			if err := lower(t, s); (err == nil) != tt.ok || called != (tt.response != "") {
				t.Fatalf("called %v, lower: %v", called, err)
			}
			if called {
				requireAccessQuestion(t, s.events)
			}
		})
	}
}

func TestClaudeDoesNotConfirmAnUnansweredChange(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &claudeSession{}
	s.stdin = accessWire(func(b []byte) {
		s.handleLine([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"other","response":{"mode":"plan"}}}`))
		cancel()
	})
	if err := s.LowerPermission(ctx, protocol.PermissionPlan); err == nil || len(s.controlWaiters) != 0 {
		t.Fatalf("unconfirmed change: %v, %d waiters", err, len(s.controlWaiters))
	}
}

func TestCodexHasNoLiveApprovalPolicy(t *testing.T) {
	ctx := t.Context()
	s, err := helperCodexAdapter(t, "").StartSession(ctx, SessionRequest{
		ThreadID: "busy", PermissionMode: protocol.PermissionFullAccess,
	}, NewTurnControl(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SendTurn(ctx, TurnInput{Text: "steerable_turn"}); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, s.Events(), EventTextDelta, 3*time.Second)
	if _, ok := s.(PermissionLowerer); ok {
		t.Fatal("turn/settings/update cannot change approval policy or sandbox")
	}
}

func TestClaudeLoweringDoesNotKeepCardGrants(t *testing.T) {
	for _, existing := range []bool{false, true} {
		s := &claudeSession{events: make(chan AgentEvent, 3), pendingRequests: map[string]*claudePendingRequest{}, allowedTools: map[string]bool{}}
		if existing {
			s.allowedTools["Edit"] = true
		}
		s.handleLine([]byte(`{"type":"control_request","request_id":"old","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"x"},"permission_suggestions":[{"type":"setMode","mode":"bypassPermissions","destination":"session"}]}}`))
		requireAccessQuestion(t, s.events)
		var answer []byte
		s.stdin = accessWire(func(b []byte) {
			var msg struct {
				ID string `json:"request_id"`
			}
			if err := json.Unmarshal(b, &msg); err != nil {
				t.Fatal(err)
			}
			if msg.ID == "" {
				answer = append([]byte(nil), b...)
				return
			}
			s.handleLine([]byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q,"response":{"mode":"default"}}}`, msg.ID)))
		})
		if err := lower(t, s); (err != nil) != existing {
			t.Fatalf("existing grant %t: %v", existing, err)
		}
		if err := s.RespondRequest(t.Context(), "old", map[string]any{"decision": "always"}); err != nil {
			t.Fatal(err)
		}
		var frame struct {
			Response struct {
				Response struct {
					Behavior           string
					UpdatedPermissions json.RawMessage
				}
			}
		}
		if json.Unmarshal(answer, &frame) != nil || frame.Response.Response.Behavior != "allow" || frame.Response.Response.UpdatedPermissions != nil || s.allowedTools["Bash"] {
			t.Fatalf("stale grant: %s", answer)
		}
	}
}

func TestACPVerifiesStartupAndStopsOnModeEscape(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		ok             bool
	}{
		{"accepted", `"result":{}`, true},
		{"contradicted", `"result":{}`, false},
		{"corrected", `"result":{}`, true},
		{"old report, exact reply", `"result":{"modeId":"safe"}`, true},
		{"old report, other reply", `"result":{"modeId":"yolo"}`, false},
		{"refused", `"error":{"code":-32601,"message":"denied"}`, false},
		{"missing", `"result":null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := NewTurnControl(t.Context())
			s := &acpSession{ctrl: ctrl, adapter: NewACPAdapter(ACPConfig{}),
				req: SessionRequest{PermissionMode: protocol.PermissionPlan, Access: NewSessionAccess(protocol.PermissionPlan, ctrl)}, pendingRPC: map[int64]func(acpRPCResponse){}, events: make(chan AgentEvent, 3)}
			s.stdin = accessWire(func(b []byte) {
				var msg struct {
					ID     int
					Method string
					Params struct{ ModeID string }
				}
				if err := json.Unmarshal(b, &msg); err != nil {
					t.Fatal(err)
				}
				response := tc.response
				switch msg.Method {
				case "initialize":
					response = `"result":{}`
				case "session/new":
					// The default is reported before the startup mode check.
					s.observeMode("yolo")
					if s.ctrl.StopRequested() {
						t.Fatal("the startup default was treated as a breach")
					}
					response = `"result":{"sessionId":"s","modes":{"currentModeId":"yolo","availableModes":[{"id":"safe","name":"Read-only mode"},{"id":"yolo"}]}}`
				case "session/set_mode":
					if msg.Params.ModeID != "safe" {
						t.Fatalf("request %s", b)
					}
					if tc.name == "contradicted" || tc.name == "corrected" || strings.HasPrefix(tc.name, "old report") {
						s.observeMode("yolo")
						if tc.name == "corrected" {
							s.observeMode("safe")
						}
					}
				default:
					t.Fatalf("request %s", b)
				}
				s.handleMessage([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,%s}`, msg.ID, response)))
			})
			err := s.handshake(t.Context())
			if (err == nil) != tc.ok {
				t.Fatalf("startup: %v", err)
			}
			if !tc.ok {
				if len(s.events) != 0 {
					t.Fatal("announced an unverified session")
				}
				return
			}
			if len(s.events) != 1 || (<-s.events).Kind != EventSessionStarted {
				t.Fatal("missing session start")
			}
			s.handleNotification("session/update", []byte(`{"sessionId":"s","update":{"sessionUpdate":"current_mode_update","currentModeId":"yolo"}}`), nil)
			if !s.ctrl.StopRequested() || len(s.events) != 1 || (<-s.events).PermissionMode != protocol.PermissionFullAccess {
				t.Fatal("agent left Plan without being stopped or reporting its higher access")
			}
		})
	}
	s := &acpSession{currentModeID: "dont_ask"}
	if err := s.applyPermissionMode(t.Context(), protocol.PermissionSupervised, false); err == nil {
		t.Fatal("unverified startup")
	}
}

func TestACPLiveConfigModeChangesReachTheEngine(t *testing.T) {
	ctrl := NewTurnControl(t.Context())
	s := &acpSession{ctrl: ctrl, modeChecked: true, req: SessionRequest{Access: NewSessionAccess(protocol.PermissionSupervised, ctrl)}, events: make(chan AgentEvent, 2)}
	for _, mode := range []string{"plan", "default"} {
		s.handleNotification("session/update", []byte(fmt.Sprintf(`{"update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"mode","currentValue":%q}]}}`, mode)), nil)
	}
	if !s.ctrl.StopRequested() || len(s.events) != 2 || (<-s.events).PermissionMode != protocol.PermissionPlan || (<-s.events).PermissionMode != protocol.PermissionSupervised {
		t.Fatal("config changes didn't lower access, then stop the escape")
	}
}

func TestACPOldPermissionCardCanOnlyAllowOnce(t *testing.T) {
	for _, tc := range []struct {
		name              string
		resolution        map[string]any
		onlyAlways, prior bool
		want              string
	}{
		{"always", map[string]any{"decision": "always"}, false, false, "once"},
		{"explicit", map[string]any{"optionId": "session"}, false, false, "once"},
		{"unknown option", map[string]any{"optionId": "unlisted"}, false, false, ""},
		{"only session", map[string]any{"decision": "allow"}, true, false, ""},
		{"always after reduction", map[string]any{"decision": "always"}, true, false, ""},
		{"granted before", map[string]any{"decision": "always"}, false, true, "session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &acpSession{providerSessionID: "s", req: SessionRequest{PermissionMode: protocol.PermissionAutoEdit, Access: NewSessionAccess(protocol.PermissionAutoEdit, nil)}, currentModeID: "edit",
				events: make(chan AgentEvent, 2), pendingRPC: map[int64]func(acpRPCResponse){}, serverRequests: map[string]*acpPendingRequest{}}
			if err := json.Unmarshal([]byte(`{"availableModes":[{"id":"ask"}]}`), &s.modesState); err != nil {
				t.Fatal(err)
			}
			options := `{"optionId":"session","kind":"allow_always"}`
			if !tc.onlyAlways {
				options += `,{"optionId":"once","kind":"allow_once"}`
			}
			s.handleMessage([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":44,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"kind":"edit"},"options":[%s]}}`, options)))
			requireAccessQuestion(t, s.events)
			var got struct{ Outcome, OptionID string }
			s.stdin = accessWire(func(b []byte) {
				var msg struct {
					ID     int
					Method string
					Result struct{ Outcome json.RawMessage }
				}
				if err := json.Unmarshal(b, &msg); err != nil {
					t.Fatal(err)
				}
				if msg.Method == "session/set_mode" {
					s.handleMessage([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`, msg.ID)))
				} else if err := json.Unmarshal(msg.Result.Outcome, &got); err != nil {
					t.Fatal(err)
				}
			})
			answer := func() {
				err := s.RespondRequest(t.Context(), "acp_req_44", tc.resolution)
				if (err != nil) != tc.onlyAlways {
					t.Fatalf("approval result: %v", err)
				}
			}
			if tc.prior {
				answer()
			}
			if err := lower(t, s); (err != nil) != tc.prior {
				t.Fatalf("existing exemption %t: %v", tc.prior, err)
			}
			if tc.prior {
				s.observeMode("ask")
				if s.req.Access.State().Limit != protocol.PermissionAutoEdit || len(s.events) != 0 {
					t.Fatal("a mode notification hid a surviving grant")
				}
			} else {
				answer()
			}
			if got.OptionID != tc.want || (got.Outcome == "cancelled") != (tc.want == "") || s.granted != tc.prior {
				t.Fatalf("answer %+v, session grant %t", got, s.granted)
			}
		})
	}
}

func TestACPAutomaticApprovalRecordsSessionExemptions(t *testing.T) {
	s := &acpSession{modeChecked: true, req: SessionRequest{PermissionMode: protocol.PermissionFullAccess, Access: NewSessionAccess(protocol.PermissionFullAccess, nil)}, events: make(chan AgentEvent, 1)}
	s.stdin = accessWire(func(b []byte) {
		var msg struct {
			Result struct{ Outcome struct{ OptionID string } }
		}
		if json.Unmarshal(b, &msg) != nil || msg.Result.Outcome.OptionID != "session" {
			t.Fatalf("automatic approval: %s", b)
		}
	})
	s.handleMessage([]byte(`{"jsonrpc":"2.0","id":44,"method":"session/request_permission","params":{"options":[{"optionId":"session","kind":"allow_always"}]}}`))
	s.observeMode("ask")
	if !s.granted || s.req.Access.State().Limit != protocol.PermissionFullAccess || len(s.events) != 0 {
		t.Fatal("reported a lower mode despite a full-access session grant")
	}
}

func TestACPSupervisedWithoutMatchingMode(t *testing.T) {
	for _, tc := range []struct {
		current string
		ok      bool
	}{
		{"", true}, {"interactive", true}, {"plan", true}, {"yolo", false}, {"edit", false}, {"dont_ask", false},
	} {
		t.Run(tc.current, func(t *testing.T) {
			s := &acpSession{ctrl: NewTurnControl(t.Context()), currentModeID: tc.current, req: SessionRequest{PermissionMode: protocol.PermissionSupervised}, serverRequests: map[string]*acpPendingRequest{}, events: make(chan AgentEvent, 1)}
			if tc.current != "" {
				if err := json.Unmarshal([]byte(fmt.Sprintf(`{"currentModeId":%q,"availableModes":[{"id":%q}]}`, tc.current, tc.current)), &s.modesState); err != nil {
					t.Fatal(err)
				}
			}
			err := s.applyPermissionMode(t.Context(), protocol.PermissionSupervised, false)
			if (err == nil) != tc.ok {
				t.Fatalf("start %q: %v", tc.current, err)
			}
			if !tc.ok {
				return
			}
			if tc.current == "interactive" {
				s.observeMode(tc.current)
				if s.ctrl.StopRequested() {
					t.Fatal("agent repeated its startup mode")
				}
			}
			s.handleMessage([]byte(`{"jsonrpc":"2.0","id":14,"method":"session/request_permission","params":{"toolCall":{"kind":"edit"},"options":[{"optionId":"yes","kind":"allow_once"}]}}`))
			requireAccessQuestion(t, s.events)
			if err := lower(t, s); err == nil {
				t.Fatal("startup fallback confirmed a live change")
			}
		})
	}
	if err := (&acpSession{}).applyPermissionMode(t.Context(), protocol.PermissionPlan, false); err == nil {
		t.Fatal("allowed unverified read-only access")
	}
}

func TestClaudePlanOldStatusBeforeConfirmation(t *testing.T) {
	const old, ask = protocol.PermissionAutoEdit, protocol.PermissionSupervised
	s, _ := planSession(old)
	s.ctrl = NewTurnControl(t.Context())
	s.req.Access = NewSessionAccess(old, s.ctrl)
	s.ask(t, "plan", protocol.ToolExitPlan, planInput)
	answered := false
	s.stdin = accessWire(func(b []byte) {
		var m struct {
			ID string `json:"request_id"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if m.ID == "" {
			answered = strings.Contains(string(b), `"behavior":"allow"`)
			return
		}
		s.checkReportedMode("acceptEdits")
		if state := s.req.Access.State(); state.Stopping || state.Limit != ask || state.Upper != old {
			t.Fatalf("old status interrupted the change: %+v", state)
		}
		s.handleLine([]byte(fmt.Sprintf(`{"type":"control_response","response":{"request_id":%q,"subtype":"success","response":{"mode":"default"}}}`, m.ID)))
	})
	err := s.req.Access.DeliverPlan(ask, func(mode protocol.PermissionMode) error {
		return s.RespondRequest(t.Context(), "plan", map[string]any{"decision": "allow", "afterPlan": string(mode), "access": string(mode)})
	})
	if err != nil || !answered || s.req.Access.State().Upper != ask {
		t.Fatalf("answer %t, state %+v, error %v", answered, s.req.Access.State(), err)
	}
	s.checkReportedMode("acceptEdits")
	if !s.ctrl.StopRequested() {
		t.Fatal("accepted old mode after confirmation")
	}
}

func TestACPPlanNeedsModeConfirmation(t *testing.T) {
	const plan, ask = protocol.PermissionPlan, protocol.PermissionSupervised
	for _, confirm := range []bool{false, true} {
		ctrl := NewTurnControl(t.Context())
		access := NewSessionAccess(plan, ctrl)
		s := &acpSession{ctrl: ctrl, modeChecked: true, currentModeID: "plan", req: SessionRequest{Access: access, PermissionMode: plan},
			pendingRPC: map[int64]func(acpRPCResponse){}, serverRequests: map[string]*acpPendingRequest{}, events: make(chan AgentEvent, 2)}
		s.handleMessage([]byte(`{"jsonrpc":"2.0","id":42,"method":"session/request_permission","params":{"toolCall":{"title":"ExitPlanMode"},"options":[{"optionId":"yes","kind":"allow_once"}]}}`))
		card := (<-s.events).RuntimeRequest.Request
		if !card.EndsPlan() {
			t.Fatal("not a plan approval")
		}
		if err := json.Unmarshal([]byte(`{"availableModes":[{"id":"plan"},{"id":"ask"}]}`), &s.modesState); err != nil {
			t.Fatal(err)
		}
		asked, answered := false, false
		s.stdin = accessWire(func(b []byte) {
			var m struct {
				ID     int
				Method string
				Params struct{ ModeID string }
			}
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			if m.Method == "session/set_mode" && m.Params.ModeID == "ask" {
				asked = true
				if access.State().Limit != plan {
					t.Fatal("Nova granted the raise before confirmation")
				}
				reply := `"error":{"code":-32602,"message":"refused"}`
				if confirm {
					reply = `"result":{}`
				}
				s.handleMessage([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,%s}`, m.ID, reply)))
				return
			}
			answered = m.ID == 42 && strings.Contains(string(b), `"optionId":"yes"`)
			if !asked || !confirm || access.State().Limit != ask {
				t.Errorf("released a plan without confirmation: %s", b)
			}
		})
		err := access.DeliverPlan(ask, func(mode protocol.PermissionMode) error {
			return s.RespondRequest(t.Context(), card.ID, map[string]any{"decision": "allow", "afterPlan": string(mode)})
		})
		if !asked || answered != confirm || (err == nil) != confirm || ctrl.StopRequested() == confirm {
			t.Fatalf("confirm %t, asked %t, answered %t, state %+v, error %v", confirm, asked, answered, access.State(), err)
		}
	}
}

func TestClaudePickedAccessClosesOlderGrants(t *testing.T) {
	for _, granted := range []bool{false, true} {
		s, _ := planSession(protocol.PermissionAutoEdit)
		w := &modeWire{s: s, reply: `"subtype":"success","response":{"mode":"default"}`}
		s.stdin = w
		if granted {
			s.allowedTools["Edit"] = true
		}
		s.ask(t, "old", "Bash", `{"command":"x"}`)
		s.ask(t, "plan", protocol.ToolExitPlan, planInput)
		err := s.RespondRequest(t.Context(), "plan", map[string]any{"decision": "allow", "access": "supervised", "afterPlan": "supervised"})
		if granted {
			if err != ErrPlanAccess {
				t.Errorf("plan may inherit an earlier grant: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RespondRequest(t.Context(), "old", map[string]any{"decision": "always"}); err != nil {
			t.Fatal(err)
		}
		if got := w.last(t); got["behavior"] != "allow" || got["updatedPermissions"] != nil {
			t.Errorf("old card should allow only this call: %v", got)
		}
	}
}

func TestClaudeFreshCardAllowsOnlyItsTool(t *testing.T) {
	s, _ := planSession(protocol.PermissionFullAccess)
	w := &modeWire{s: s, reply: `"subtype":"success","response":{"mode":"default"}`}
	s.stdin = w
	if err := lower(t, s); err != nil {
		t.Fatal(err)
	}
	s.handleLine([]byte(`{"type":"control_request","request_id":"new","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"x"},"permission_suggestions":[{"type":"setMode","mode":"acceptEdits","destination":"session"},{"type":"addDirectories","directories":["/other"],"destination":"session"},{"type":"addRules","behavior":"allow","rules":[{"toolName":"Edit"}],"destination":"session"}]}}`))
	requireAccessQuestion(t, s.events)
	if err := s.RespondRequest(t.Context(), "new", map[string]any{"decision": "always"}); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(w.last(t)["updatedPermissions"])
	if string(got) != `[{"behavior":"allow","destination":"session","rules":[{"toolName":"Bash"}],"type":"addRules"}]` {
		t.Fatalf("granted more than Bash: %s", got)
	}
}

func TestACPAllowOnceCannotGrantTheSession(t *testing.T) {
	for _, decision := range []string{"allow", "allow_once"} {
		w := &wire{}
		s := &acpSession{stdin: w, events: make(chan AgentEvent, 1), serverRequests: map[string]*acpPendingRequest{}}
		s.handleMessage([]byte(`{"jsonrpc":"2.0","id":44,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"kind":"edit"},"options":[{"optionId":"session","kind":"allow_always"}]}}`))
		requireAccessQuestion(t, s.events)
		err := s.RespondRequest(t.Context(), "acp_req_44", map[string]any{"decision": decision})
		if err != ErrUnsupported || s.granted || !strings.Contains(w.String(), `"outcome":"cancelled"`) {
			t.Errorf("%s: err=%v, granted=%v, wire=%s", decision, err, s.granted, w)
		}
	}
}

func TestACPBreachBeforeEngineReadsTheConfirmation(t *testing.T) {
	ctrl := NewTurnControl(t.Context())
	access := NewSessionAccess(protocol.PermissionFullAccess, ctrl)
	s := &acpSession{ctrl: ctrl, modeChecked: true, req: SessionRequest{Access: access, PermissionMode: protocol.PermissionFullAccess},
		currentModeID: "yolo", events: make(chan AgentEvent, 1), pendingRPC: map[int64]func(acpRPCResponse){}}
	if err := json.Unmarshal([]byte(`{"availableModes":[{"id":"plan"},{"id":"edit"},{"id":"yolo"}]}`), &s.modesState); err != nil {
		t.Fatal(err)
	}
	s.stdin = accessWire(func(b []byte) {
		var msg struct {
			ID     int
			Params struct{ ModeID string }
		}
		if err := json.Unmarshal(b, &msg); err != nil || msg.Params.ModeID != "plan" {
			t.Fatalf("mode request %s", b)
		}
		s.handleMessage([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`, msg.ID)))
		// Still inside the write. The goroutine asking for Plan cannot
		// have observed the reply, but the next notification is here.
		s.observeMode("edit")
	})
	if err := s.LowerPermission(t.Context(), protocol.PermissionPlan); err != nil {
		t.Fatal(err)
	}
	// Nothing has consumed the event or copied the reply into the engine.
	state := access.State()
	if !s.ctrl.StopRequested() || !state.Stopping || state.Limit != protocol.PermissionPlan || state.Upper != protocol.PermissionAutoEdit {
		t.Fatalf("agent escaped before delivery: %+v", state)
	}
}

// The process enters acceptEdits, then either withholds the confirmation
// or acknowledges it but drops the pipe before the plan can be released.
type lostPlanWire struct {
	s                           *claudeSession
	applied, withhold, answered bool
}

func (w *lostPlanWire) Close() error { return nil }

func (w *lostPlanWire) Write(b []byte) (int, error) {
	var msg struct {
		ID      string `json:"request_id"`
		Request struct{ Mode string }
	}
	if json.Unmarshal(b, &msg) != nil || msg.Request.Mode != "acceptEdits" {
		w.answered = true
		return 0, io.ErrClosedPipe
	}
	w.applied = true
	if !w.withhold {
		w.s.handleLine([]byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q,"response":{"mode":"acceptEdits"}}}`, msg.ID)))
	}
	return len(b), nil
}

func TestClaudePlanSwitchWithoutDelivery(t *testing.T) {
	for _, lostReply := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		s, _ := planSession(protocol.PermissionPlan)
		s.req.Access = NewSessionAccess(protocol.PermissionPlan, nil)
		s.ask(t, "p", protocol.ToolExitPlan, planInput)
		wire := &lostPlanWire{s: s, withhold: lostReply}
		s.stdin = wire
		err := s.req.Access.DeliverPlan(protocol.PermissionAutoEdit, func(mode protocol.PermissionMode) error {
			return s.RespondRequest(ctx, "p", map[string]any{"decision": "allow", "access": string(mode), "afterPlan": string(mode)})
		})
		cancel()
		state := s.req.Access.State()
		if !wire.applied || wire.answered == lostReply || err != ErrPlanAccess || !state.Stopping || state.Upper != protocol.PermissionAutoEdit {
			t.Fatalf("wire %+v, err %v, state %+v", wire, err, state)
		}
	}
}

// The permission change is stuck behind a different writer. Closing the
// pipe releases that writer, so the session must be unusable by then.
type accessPipe struct {
	*io.PipeWriter
	access   *SessionAccess
	stopping chan bool
}

func (p *accessPipe) Close() error {
	p.stopping <- p.access.State().Stopping
	return p.PipeWriter.Close()
}

func TestAccessWriteStopsAtDeadline(t *testing.T) {
	for _, kind := range []string{"Claude", "ACP"} {
		t.Run(kind, func(t *testing.T) {
			reader, writer := io.Pipe()
			defer reader.Close()
			ctrl := NewTurnControl(t.Context())
			req := SessionRequest{Access: NewSessionAccess(protocol.PermissionFullAccess, ctrl)}
			pipe := &accessPipe{writer, req.Access, make(chan bool, 1)}
			claude := &claudeSession{stdin: pipe, ctrl: ctrl, req: req}
			var agent PermissionLowerer = claude
			write := claude.writeJSON
			if kind == "ACP" {
				s := &acpSession{stdin: pipe, ctrl: ctrl, req: req, modeChecked: true, pendingRPC: map[int64]func(acpRPCResponse){}}
				if err := json.Unmarshal([]byte(`{"availableModes":[{"id":"ask"}]}`), &s.modesState); err != nil {
					t.Fatal(err)
				}
				agent, write = s, s.writeFrame
			}
			other := make(chan error, 1)
			go func() { other <- write("another request") }()
			if _, err := reader.Read(make([]byte, 1)); err != nil {
				t.Fatal(err)
			} // Still holds writeMu.
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- agent.LowerPermission(ctx, protocol.PermissionSupervised) }()
			select {
			case err := <-done:
				if err == nil || ctx.Err() == nil || !ctrl.StopRequested() || !<-pipe.stopping || <-other == nil {
					t.Fatalf("interrupted write left a usable session: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("blocked beyond access deadline")
			}
			if err := write("another turn"); err != ErrSessionClosed {
				t.Fatalf("reused pipe: %v", err)
			}
		})
	}
}

func TestClaudeModeReportBehindConfirmation(t *testing.T) {
	s, _ := planSession(protocol.PermissionFullAccess)
	s.ctrl = NewTurnControl(t.Context())
	s.req.Access = NewSessionAccess(protocol.PermissionFullAccess, s.ctrl)
	s.stdin = accessWire(func(b []byte) {
		var msg struct {
			ID string `json:"request_id"`
		}
		if err := json.Unmarshal(b, &msg); err != nil {
			t.Fatal(err)
		}
		s.handleLine([]byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q,"response":{"mode":"default"}}}`, msg.ID)))
		s.handleLine([]byte(`{"type":"system","subtype":"status","permissionMode":"acceptEdits"}`))
	})
	_ = lower(t, s)
	state := s.req.Access.State()
	if !s.ctrl.StopRequested() || !state.Stopping || state.Limit != protocol.PermissionSupervised || state.Upper != protocol.PermissionAutoEdit {
		t.Fatalf("mode report after confirmation: %+v", state)
	}
}

// At the start an agent with a mode selector may report its default while it
// handles the request, too. Its exact reply counts.
func TestACPConfigReplyOverrulesAnOldReport(t *testing.T) {
	ctrl := NewTurnControl(t.Context())
	s := &acpSession{ctrl: ctrl, currentModeID: "yolo", pendingRPC: map[int64]func(acpRPCResponse){}, events: make(chan AgentEvent, 2),
		req: SessionRequest{Access: NewSessionAccess(protocol.PermissionPlan, ctrl)}}
	if err := json.Unmarshal([]byte(`[{"id":"mode","category":"mode","currentValue":"yolo","options":[{"value":"plan"},{"value":"yolo"}]}]`), &s.configOptions); err != nil {
		t.Fatal(err)
	}
	s.stdin = accessWire(func(b []byte) {
		var m struct{ ID int }
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		s.observeMode("yolo")
		s.handleMessage([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"configOptions":[{"id":"mode","category":"mode","currentValue":"plan","options":[{"value":"plan"},{"value":"yolo"}]}]}}`, m.ID)))
	})
	if err := s.applyPermissionMode(t.Context(), protocol.PermissionPlan, false); err != nil || ctrl.StopRequested() {
		t.Fatalf("the exact reply didn't count: %v", err)
	}
}

// A report can't stand in for the reply, also if it names the requested mode.
func TestReportDoesNotConfirmAChange(t *testing.T) {
	const full, ask = protocol.PermissionFullAccess, protocol.PermissionSupervised
	for _, reply := range []bool{false, true} {
		ctrl := NewTurnControl(t.Context())
		a := NewSessionAccess(full, ctrl)
		err := a.change(ask, false, func(protocol.PermissionMode) error {
			if s := a.Report(ask); s.Upper != full || s.Limit != ask || s.Stopping {
				t.Fatalf("after the report: %+v", s)
			}
			if reply {
				a.Confirm(ask)
			}
			return nil
		})
		if (err == nil) != reply || ctrl.StopRequested() == reply {
			t.Errorf("reply %t: %v, %+v", reply, err, a.State())
		}
	}
}
