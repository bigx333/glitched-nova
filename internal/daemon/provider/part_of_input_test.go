package provider

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// Of a call that Claude streams, only what the next updates replace is a part.
func TestPartOfInput(t *testing.T) {
	s := newContextTestClaudeSession(SessionRequest{})
	for _, line := range []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"Write"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"file_path\":"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"/a\"}"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"/a"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
	} {
		s.handleLine([]byte(line))
	}
	var parts int
	var kept []AgentEvent
	for _, ev := range drainEvents(s.events) {
		if ev.PartOfInput() {
			parts++
		} else if ev.ToolCallUpdate != nil {
			kept = append(kept, ev)
		}
	}
	if parts != 2 {
		t.Errorf("%d parts, want 2", parts)
	}
	if len(kept) != 4 {
		t.Fatalf("%d other updates, want the start, the input twice and the result: %+v", len(kept), kept)
	}
	if first := kept[0].ToolCallUpdate; first.Phase != protocol.TurnPhaseForming || first.InputJSON != "" {
		t.Errorf("the start = %+v", first)
	}
	if second := kept[1].ToolCallUpdate; second.Phase != protocol.TurnPhaseRunning || second.InputJSON != `{"file_path":"/a"}` {
		t.Errorf("the whole input = %+v", second)
	}

	// What says more than the input, or comes with the agent's own message, is no part.
	for name, change := range map[string]func(*AgentEvent){
		"message": func(ev *AgentEvent) { ev.Raw = []byte(`{}`) },
		"output":  func(ev *AgentEvent) { ev.ToolCallUpdate.OutputPreview = "out" },
		"error":   func(ev *AgentEvent) { ev.ToolCallUpdate.Error = "bad" },
		"running": func(ev *AgentEvent) { ev.ToolCallUpdate.Phase = protocol.TurnPhaseRunning },
	} {
		ev := AgentEvent{Kind: EventToolCallUpdate, ToolCallUpdate: &ToolCallUpdateEvent{Phase: protocol.TurnPhaseForming, InputJSON: "{"}}
		if !ev.PartOfInput() {
			t.Fatal("the input alone is no part")
		}
		change(&ev)
		if ev.PartOfInput() {
			t.Errorf("an update with %s is a part", name)
		}
	}
}
