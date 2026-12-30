package state

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestWaitsForUserInTheCallThatAsks(t *testing.T) {
	at := time.Unix(1000, 0)
	for _, tc := range []struct {
		name string
		call protocol.TurnItem
		want bool
	}{
		{"its call", protocol.TurnItem{ToolName: "mcp__nova__clarify_questions", CreatedAt: at.Add(-time.Second)}, true},
		{"its call through tool_call", protocol.TurnItem{ToolName: "mcp__nova__tool_call", InputSummary: `{"name":"clarify_questions","arguments":{}}`, CreatedAt: at.Add(-time.Second)}, true},
		{"another call through tool_call", protocol.TurnItem{ToolName: "mcp__nova__tool_call", InputSummary: `{"name":"thread_list"}`, CreatedAt: at.Add(-time.Second)}, false},
		{"tool_call on Codex", protocol.TurnItem{ToolName: "mcp__nova__tool_call", InputSummary: "mcp__nova__tool_call", CreatedAt: at.Add(-time.Second)}, true},
		{"its call, heard of after the card", protocol.TurnItem{ToolName: "clarify_questions", CreatedAt: at.Add(time.Second)}, true},
		{"another tool", protocol.TurnItem{ToolName: "Bash", CreatedAt: at.Add(-time.Second)}, false},
	} {
		st := NewAppState(nil)
		th := protocol.Thread{ID: "t", Status: protocol.ThreadStatusWaiting, ActiveRunID: "r"}
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "q", ThreadID: "t", Status: protocol.RequestStatusPending, ToolName: "clarify_questions", CreatedAt: at}}
		tc.call.Phase = protocol.TurnPhaseRunning
		st.ActiveTurnItems["t"] = []protocol.TurnItem{tc.call}
		if got := st.WaitsForUser(&th); got != tc.want {
			t.Errorf("%s: waits = %v", tc.name, got)
		}
	}
}

// Crew known only from a Captain's roster start and end their runs too.
func TestRunsReachTheRoster(t *testing.T) {
	st := NewAppState(nil)
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "t", Status: protocol.ThreadStatusIdle}}}
	th := &st.CaptainRosters["cap"][0]
	st.applyDelta(&protocol.DeltaEvent{Kind: protocol.DeltaRunStart, ThreadID: "t", RunID: "r2", RunStart: &protocol.RunStartDelta{RunID: "r2"}})
	if th.Status != protocol.ThreadStatusWorking || th.ActiveRunID != "r2" {
		t.Errorf("after the start: %s, run %q", th.Status, th.ActiveRunID)
	}
	st.applyDelta(&protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, ThreadID: "t", RunID: "r1", RunEnd: &protocol.RunEndDelta{RunID: "r1", Status: protocol.RunStatusCompleted}})
	if th.ActiveRunID != "r2" {
		t.Error("the late end of an earlier run ended this one")
	}
	st.applyDelta(&protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, ThreadID: "t", RunID: "r2", RunEnd: &protocol.RunEndDelta{RunID: "r2", Status: protocol.RunStatusCompleted}})
	if th.Status != protocol.ThreadStatusIdle || th.ActiveRunID != "" {
		t.Errorf("after the end: %s, run %q", th.Status, th.ActiveRunID)
	}
}
