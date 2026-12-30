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

// An app that wasn't connected all the time a command ran has only a part of
// its output. That must not hide the hub's preview, which has all of a short
// output, nor may a preview that is cut hide the last lines.
func TestOutputOfCommandThatRanWhileDisconnected(t *testing.T) {
	const cut = "first line, then many more..."
	for name, tc := range map[string]struct{ live, preview, want string }{
		"connected late":         {"second half\n", "first half, second half", "first half, second half"},
		"lost before the end":    {"first half, ", "first half, second half", "first half, second half"},
		"late, and preview cut":  {"last line", cut, "last line"},
		"connected all the time": {"first line, then many more lines", cut, "first line, then many more lines"},
		"indented":               {"    return 1\n", "return 1", "    return 1\n"},
	} {
		t.Run(name, func(t *testing.T) { testPartialOutput(t, tc.live, tc.preview, tc.want) })
	}
}

func testPartialOutput(t *testing.T, live, preview, want string) {
	const tid = "thr-late"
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
	send(protocol.DeltaEvent{Kind: protocol.DeltaCommandOutput, CommandOutput: &protocol.CommandOutputDelta{ItemID: "cmd", Stream: "stdout", Chunk: live}})

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 920, 900)
	t.Cleanup(tt.Close)
	if !tt.HasText("make all") {
		if err := tt.Click("1 tool action · 1 running"); err != nil {
			t.Fatalf("open the tool actions: %v; texts=%q", err, tt.Texts())
		}
	}
	if err := tt.Click("Output make all"); err != nil {
		t.Fatalf("open the output: %v; texts=%q", err, tt.Texts())
	}
	if !tt.HasText(live) {
		t.Errorf("the output so far isn't shown while the command runs; texts=%q", tt.Texts())
	}

	send(protocol.DeltaEvent{Kind: protocol.DeltaToolActivity, ToolActivity: &protocol.ToolActivityDelta{ItemID: "cmd", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Preview: preview}})
	tt.Frame()
	if !tt.HasText(want) {
		t.Errorf("%q isn't shown after the command ended; texts=%q", want, tt.Texts())
	}
}
