package provider

import (
	"encoding/json"
	"testing"

	"glitched-nova/internal/protocol"
)

// The frames are from CLI 2.1.358 and from Codex's app-server, both against a
// server that was overloaded.
func TestProviderRetries(t *testing.T) {
	const text = `{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1"}}}`
	claude := newContextTestClaudeSession(SessionRequest{})
	codex := newFrameCodexSession()
	for _, tc := range []struct {
		name   string
		line   func([]byte)
		events chan AgentEvent
		lines  []string
		want   []*protocol.ProviderRetry
	}{
		{"claude", claude.handleLine, claude.events, []string{
			text,
			`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":509,"error_status":529,"error":"overloaded"}`,
			`{"type":"system","subtype":"api_retry","attempt":2,"max_retries":10,"retry_delay_ms":1022,"error_status":null,"error":"unknown"}`,
			`{"type":"system","subtype":"api_retry","parent_tool_use_id":"toolu_1","attempt":3,"max_retries":10,"error_status":529}`,
			text, text,
		}, []*protocol.ProviderRetry{{Attempt: 1, Of: 10, Status: 529}, {Attempt: 2, Of: 10}, nil}},
		{"codex", func(b []byte) { codex.handleMessage(b) }, codex.events, []string{
			`{"method":"error","params":{"threadId":"own","turnId":"t","willRetry":true,"error":{"message":"Reconnecting... 1/2","codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":503}}}}}`,
			`{"method":"error","params":{"threadId":"own","turnId":"t","willRetry":true,"error":{"message":"Reconnecting","codexErrorInfo":"other"}}}`,
		}, []*protocol.ProviderRetry{{Attempt: 1, Of: 2, Status: 503}, {}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, l := range tc.lines {
				tc.line([]byte(l))
			}
			var got []*protocol.ProviderRetry
			for _, ev := range drainEvents(tc.events) {
				switch ev.Kind {
				case EventProviderRetry:
					got = append(got, ev.ProviderRetry)
				case EventError, EventTurnCompleted:
					t.Errorf("a retry ended the turn: %+v", ev)
				}
			}
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(tc.want)
			if string(g) != string(w) {
				t.Errorf("got %s, want %s", g, w)
			}
		})
	}
}
