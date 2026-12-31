package provider

import (
	"encoding/json"
	"testing"

	"glitched-nova/internal/protocol"
)

// An update without the arguments repeats those from before. If they are from a
// call that was still coming in, it says so.
func TestACPSaysThatACallWasPending(t *testing.T) {
	for first, want := range map[string]bool{"pending": true, "in_progress": false} {
		s := &acpSession{events: make(chan AgentEvent, 8), openItems: map[string]*acpOpenItem{}}
		s.handleToolCallUpdate(json.RawMessage(`{"toolCallId":"c","title":"Run","status":"`+first+`","rawInput":{"command":"ls"}}`), nil, true)
		s.handleToolCallUpdate(json.RawMessage(`{"toolCallId":"c","status":"failed"}`), nil, false)
		<-s.events
		if tc := (<-s.events).ToolCallUpdate; tc.Formed != want || tc.Phase != protocol.TurnPhaseFailed || tc.InputJSON != `{"command":"ls"}` {
			t.Errorf("%s: %+v", first, tc)
		}
	}
}
