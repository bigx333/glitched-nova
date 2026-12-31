package thread

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestStreamingPreviewKeepsContents(t *testing.T) {
	st := state.NewAppState(nil)
	entries, msgs := tocTestTimeline(6)
	last := &msgs[len(msgs)-1]
	last.Status = "streaming"
	st.ActiveMessages["t"] = msgs
	builds := 0
	tt := ui.NewTester(func() {
		renderChatTOC(st, newChatViewState(), "t", func() []timelineEntry {
			builds++
			return entries
		}, func() float32 { return 900 })
	}, 900, 600)
	defer tt.Close()
	tt.Frame()
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaTextDelta, ThreadID: "t", Text: &protocol.TextDelta{MessageID: last.ID, Delta: " continues"},
	}})
	tt.Frame()
	if _, ok := tt.Find("Agent: message 5 continues"); !ok {
		t.Error("the last tick didn't get the new text")
	}
	if builds != 1 {
		t.Errorf("built the contents %d times, want once", builds)
	}
}
