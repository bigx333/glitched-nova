package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestStreamingRowChanges(t *testing.T) {
	st := NewAppState(nil)
	other := st.TrackThreadRows("other")
	apply := func(d protocol.DeltaEvent, change bool) {
		t.Helper()
		rows, messages, all := st.TrackThreadRows("t"), st.TrackThreadMessages("t"), st.TrackAll()
		d.ThreadID, d.RunID = "t", "r"
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
		if (st.TrackThreadRows("t") != rows) != change {
			t.Errorf("%s changed rows = %v, want %v", d.Kind, !change, change)
		}
		if st.TrackThreadMessages("t") == messages || st.TrackAll() == all || st.TrackThreadRows("other") != other {
			t.Errorf("%s didn't notify just this thread and TrackAll", d.Kind)
		}
	}
	text := func(piece string) protocol.DeltaEvent {
		return protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "m", Delta: piece}}
	}
	thought := func(piece string, at, after int) protocol.DeltaEvent {
		return protocol.DeltaEvent{Kind: protocol.DeltaReasoningDelta, Reasoning: &protocol.ReasoningDelta{
			MessageID: "m", Delta: piece, Thought: &protocol.Thought{At: at, Text: after},
		}}
	}
	apply(thought("Why", 0, 0), true)
	apply(thought("?", 0, 0), false)
	apply(text("\n"), true)
	apply(text("Here"), true)
	apply(text("!"), false)
	apply(thought("How", 4, 6), true)
	apply(thought("?", 4, 6), false)
	apply(text("Next"), true)
	apply(text("."), false)
	call := protocol.DeltaEvent{Kind: protocol.DeltaToolActivity, ToolActivity: &protocol.ToolActivityDelta{
		MessageID: "m", ItemID: "c", Phase: protocol.TurnPhaseRunning, Place: &protocol.Place{Text: 11, Thought: 8},
	}}
	apply(call, true)
	apply(text(" "), true)
	apply(text("Done"), true)
	apply(text("."), false)
	done := text("")
	done.Text.Done = true
	apply(done, true)
	apply(text(" More"), true) // a complete block streams again
	apply(text("."), false)

	for _, wake := range []func(){func() { st.Touch(DomainMessages) }, st.Notify} {
		before := st.TrackThreadRows("t")
		wake()
		if st.TrackThreadRows("t") == before || st.TrackThreadRows("other") == other {
			t.Error("global change missed a row subscriber")
		}
		other = st.TrackThreadRows("other")
	}
}
