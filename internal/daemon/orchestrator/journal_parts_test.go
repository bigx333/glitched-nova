package orchestrator

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The journal gets a tool call without the parts of its input, which would each
// repeat what came before. The timeline still shows them as they come.
func TestJournalSkipsPartsOfInput(t *testing.T) {
	const input = `{"file_path":"/a","content":"one two three"}`
	for _, tc := range []struct {
		name string
		end  func(b *blockThread, update func(phase protocol.TurnItemPhase, input, output, err string))
		want []string
	}{
		{"finished", func(b *blockThread, update func(protocol.TurnItemPhase, string, string, string)) {
			update(protocol.TurnPhaseRunning, input, "", "")
			update(protocol.TurnPhaseDone, "", "written", "")
		}, []string{"forming", "running " + input, "done written"}},
		{"interrupted", func(b *blockThread, update func(protocol.TurnItemPhase, string, string, string)) {
			update(protocol.TurnPhaseFailed, "", "", "session exited")
		}, []string{"forming", "failed session exited"}},
		{"crashed", func(b *blockThread, _ func(protocol.TurnItemPhase, string, string, string)) {
			if closed, err := b.st.Journal().CloseUnfinished(b.id, "daemon restarted"); err != nil || !closed {
				b.t.Errorf("close the journal: %v, %v", closed, err)
			}
			if st, err := b.st.Journal().InspectThread(b.id); err != nil || !st.EndedWithDone {
				b.t.Errorf("the closed journal is %+v, %v", st, err)
			}
		}, []string{"forming"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := startBlockThread(t, false, nil)
			update := func(phase protocol.TurnItemPhase, input, output, err string) {
				b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
					ItemID: "write", ToolCallID: "write", Kind: protocol.TurnItemFileEdit, Phase: phase, ToolName: "Write",
					InputJSON: input, InputSummary: input, OutputPreview: output, Error: err,
				}})
			}
			update(protocol.TurnPhaseForming, "", "", "")
			for i := 10; i < len(input); i += 10 {
				update(protocol.TurnPhaseForming, input[:i], "", "")
				item, err := b.st.GetTurnItem(b.ctx, "write")
				if err != nil || item.Phase != protocol.TurnPhaseForming || item.InputSummary != input[:i] {
					t.Fatalf("after %d bytes the timeline has %+v, %v", i, item, err)
				}
			}
			tc.end(b, update)

			entries, _, err := b.st.Journal().ReadEntries(b.id, 0)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				var ev provider.AgentEvent
				if e.Kind != store.JournalKindEvent || json.Unmarshal(e.Payload, &ev) != nil || ev.ToolCallUpdate == nil {
					continue
				}
				u := ev.ToolCallUpdate
				got = append(got, strings.TrimSpace(string(u.Phase)+" "+u.InputJSON+u.OutputPreview+u.Error))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the journal has %q, want %q", got, tc.want)
			}
		})
	}
}
