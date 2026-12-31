package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// Only what changes the rows of a chat wakes what goes through all of them.
func TestStreamedTextWakesTheRowsOnlyAsTheyChange(t *testing.T) {
	event := func(kind protocol.DeltaKind, text string, done bool) protocol.RealtimeEvent {
		d := &protocol.DeltaEvent{Kind: kind, ThreadID: "t", RunID: "r"}
		if kind == protocol.DeltaTextDelta {
			d.Text = &protocol.TextDelta{MessageID: "m", Delta: text, Done: done}
		} else {
			d.Reasoning = &protocol.ReasoningDelta{MessageID: "m", Delta: text, Done: done}
		}
		return protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: d}
	}
	steps := []struct {
		name string
		ev   protocol.RealtimeEvent
		rows bool
	}{
		{"a new reply", event(protocol.DeltaReasoningDelta, "\n", false), true},
		{"its first thought", event(protocol.DeltaReasoningDelta, "Hm", false), true},
		{"more of it", event(protocol.DeltaReasoningDelta, " so", false), false},
		{"blank text", event(protocol.DeltaTextDelta, "\n", false), false},
		{"its first word", event(protocol.DeltaTextDelta, "The", false), true},
		{"more of it", event(protocol.DeltaTextDelta, " end", false), false},
		{"its end", event(protocol.DeltaTextDelta, ".", true), true},
		{"text after it", event(protocol.DeltaTextDelta, " Or", false), true},
	}
	run := func(parts []protocol.ContentPart, always bool) {
		s := NewAppState(nil)
		s.UpsertThread(protocol.Thread{ID: "t", Status: protocol.ThreadStatusWorking, ActiveRunID: "r"})
		for _, step := range steps {
			for i := range s.ActiveMessages["t"] {
				s.ActiveMessages["t"][i].Parts = parts
			}
			all, rows := s.TrackThreadMessages("t"), s.TrackThreadRows("t")
			s.ApplyRealtimeEvent(step.ev)
			if s.TrackThreadMessages("t") == all {
				t.Errorf("%s doesn't wake the messages", step.name)
			}
			if woke := s.TrackThreadRows("t") != rows; woke != (step.rows || always) {
				t.Errorf("%s with parts %v wakes the rows: %v", step.name, parts, woke)
			}
		}
		rows := s.TrackThreadRows("t")
		s.TouchThreadMessages("t")
		s.Touch(DomainMessages)
		s.Notify()
		if got := s.TrackThreadRows("t"); got != rows+3 {
			t.Errorf("three changes of the chat wake the rows %d times", got-rows)
		}
	}
	run(nil, false)
	run([]protocol.ContentPart{{Type: "error"}}, true) // its row has the text
}
