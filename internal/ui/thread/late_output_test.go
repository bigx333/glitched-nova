package thread_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// An app that connects while a command runs gets only the rest of its output.
// It must not hide the start, which the hub's preview has once the command ends.
func TestOutputOfCommandThatRanBeforeConnecting(t *testing.T) {
	const tid, rest, whole = "thr-late", "second half", "first half, second half"
	st := state.NewAppState(nil)
	now := time.Now()
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, RunID: "r1", Role: protocol.RoleUser, Status: "complete", Text: "go", CreatedAt: now, UpdatedAt: now},
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{
		ID: "cmd", ThreadID: tid, RunID: "r1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseRunning,
		ToolName: "bash", Title: "make all", CreatedAt: now, UpdatedAt: now,
	}}
	send := func(d protocol.DeltaEvent) {
		d.ThreadID, d.RunID, d.Timestamp = tid, "r1", now
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	}
	send(protocol.DeltaEvent{Kind: protocol.DeltaCommandOutput, CommandOutput: &protocol.CommandOutputDelta{ItemID: "cmd", Stream: "stdout", Chunk: rest, Offset: 12}})

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 920, 900)
	if !tt.HasText("make all") {
		if err := tt.Click("1 tool action · 1 running"); err != nil {
			t.Fatalf("open the tool actions: %v; texts=%q", err, tt.Texts())
		}
	}
	if err := tt.Click("Output make all"); err != nil {
		t.Fatalf("open the output: %v; texts=%q", err, tt.Texts())
	}
	if !tt.HasText(rest) {
		t.Errorf("the output so far isn't shown while the command runs; texts=%q", tt.Texts())
	}

	send(protocol.DeltaEvent{Kind: protocol.DeltaToolActivity, ToolActivity: &protocol.ToolActivityDelta{ItemID: "cmd", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Preview: whole}})
	tt.Frame()
	if !tt.HasText(whole) {
		t.Errorf("the start of the output is missing after the command ended; texts=%q", tt.Texts())
	}
}
