package provider

import (
	"context"
	"testing"
)

// When the Claude CLI starts a turn on its own (after a background task
// notification), no SendTurn ran: the turn arrives as a system/init frame,
// its output and a result. The orchestrator relies on SessionStarted coming
// first to give the turn a run of its own (#99).
func TestClaudeUnsolicitedTurnEmitsSessionStartedThenTurnCompleted(t *testing.T) {
	sess := &claudeSession{
		adapter:           NewClaudeAdapter(ClaudeConfig{}),
		ctrl:              NewTurnControl(context.Background()),
		events:            make(chan AgentEvent, 32),
		done:              make(chan struct{}),
		blocks:            make(map[int]*claudeBlockState),
		openTools:         make(map[string]*claudeOpenTool),
		pendingRequests:   make(map[string]*claudePendingRequest),
		allowedTools:      make(map[string]bool),
		streamedTextMsgs:  make(map[string]bool),
		streamedThinkMsgs: make(map[string]bool),
		cache:             &claudeCacheState{},
	}

	sess.handleLine([]byte(`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-opus-5-5","cwd":"/tmp"}`))
	sess.handleLine([]byte(`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"A background task finished."}]}}`))
	sess.handleLine([]byte(`{"type":"result","subtype":"success","is_error":false,"result":"A background task finished.","session_id":"sess-1"}`))

	var kinds []AgentEventKind
	var text string
	var completed *TurnCompletedEvent
	for len(sess.events) > 0 {
		ev := <-sess.events
		if ev.RunID != "" {
			t.Fatalf("%s event carries run %q, want none: no SendTurn ran", ev.Kind, ev.RunID)
		}
		switch ev.Kind {
		case EventSessionStarted, EventTextDelta, EventTurnCompleted:
			kinds = append(kinds, ev.Kind)
		}
		if ev.TextDelta != nil {
			text += ev.TextDelta.Delta
		}
		if ev.TurnCompleted != nil {
			completed = ev.TurnCompleted
		}
	}
	want := []AgentEventKind{EventSessionStarted, EventTextDelta, EventTurnCompleted}
	if len(kinds) != len(want) {
		t.Fatalf("events = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("events = %v, want %v", kinds, want)
		}
	}
	if text != "A background task finished." {
		t.Fatalf("text = %q", text)
	}
	if completed.Outcome != "settled" {
		t.Fatalf("outcome = %q, want settled", completed.Outcome)
	}
}
