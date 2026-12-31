package provider

import (
	"context"
	"encoding/json"
	"fmt"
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
			s := &claudeSession{events: make(chan AgentEvent, 2), pendingRequests: map[string]*claudePendingRequest{}}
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
				events: make(chan AgentEvent, 2), pendingRPC: map[int64]chan acpRPCResponse{}, serverRequests: map[string]*acpPendingRequest{}}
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
