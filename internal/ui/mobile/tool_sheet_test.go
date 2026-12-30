package mobile

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// outputHub gives the output of tool calls, or refuses to.
type outputHub struct {
	*mockMobileBackend
	output string
	err    error
}

func (h *outputHub) Call(ctx context.Context, method string, params, result any) error {
	if method != protocol.MethodThreadReadToolOutput {
		return h.mockMobileBackend.Call(ctx, method, params, result)
	}
	if h.err != nil {
		return h.err
	}
	*result.(*protocol.ThreadReadToolOutputResult) = protocol.ThreadReadToolOutputResult{Content: h.output, EOF: true}
	return nil
}

func toolPhone(t *testing.T, change func(*protocol.TurnItem)) (*outputHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	st, sh, tt := toolsChat(t, 320, 1, false)
	hub := &outputHub{mockMobileBackend: st.Backend.(*mockMobileBackend), output: "all of it"}
	st.Backend = hub
	tapByLabel(t, tt, "6 tool actions · 1 failed")
	changeChat(st, tt, func() { change(&st.ActiveTurnItems[toolsThread][0]) })
	advanceFrames(tt, time.Second)
	return hub, st, sh, tt
}

// A tap on a tool call shows its output, how it ended and its files, as the
// desktop does, and keeps up with it.
func TestToolCallShowsAllOfIt(t *testing.T) {
	exit := 2
	hub, st, sh, tt := toolPhone(t, func(it *protocol.TurnItem) {
		it.ExitCode, it.DurationMs, it.OutputPreview = &exit, 2300, "the start"
		it.TouchedPaths = []string{"internal/ui/row.go"}
	})
	const row = "Step run-0-0, go test, exit 2, 2.3s"
	press(t, tt, row)
	wantTexts(t, tt, "the start", "exit 2", "2.3s", "row.go", "internal/ui", "Load full output")

	changeChat(st, tt, func() {
		st.CommandOutputs = map[state.ItemKey]state.CommandOutput{{ThreadID: toolsThread, ItemID: "run-0-0"}: {Text: "the start and more"}}
	})
	wantTexts(t, tt, "the start and more")

	hub.err = errors.New("the machine is away")
	press(t, tt, "Load full output")
	if len(st.Toasts) != 1 || !tt.HasText("Load full output") {
		t.Fatalf("toasts %+v; texts=%q", st.Toasts, tt.Texts())
	}
	hub.err = nil
	press(t, tt, "Load full output")
	if !tt.HasText("all of it") || tt.HasText("Load full output") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	press(t, tt, "Done")
	press(t, tt, row)
	if !tt.HasText("all of it") || tt.HasText("Load full output") {
		t.Fatalf("opened again: texts=%q", tt.Texts())
	}

	press(t, tt, "Open internal/ui/row.go")
	if at := sh.shownFile(); sh.anySheetOpen() || at.path != "internal/ui/row.go" || at.thread != toolsThread {
		t.Fatalf("at %+v", at)
	}
}

// A running command has no more to load than what it prints. Once the app
// forgets what was loaded, it can be loaded again.
func TestToolCallOffersItsOutputOnceItEnded(t *testing.T) {
	_, st, sh, tt := toolPhone(t, func(it *protocol.TurnItem) { it.Phase, it.OutputPreview = protocol.TurnPhaseRunning, "the start" })
	sh.openToolCall(toolsThread, "run-0-0")
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "the start")
	if tt.HasText("Load full output") {
		t.Fatal("offered while it runs")
	}
	changeChat(st, tt, func() { st.ActiveTurnItems[toolsThread][0].Phase = protocol.TurnPhaseDone })
	press(t, tt, "Load full output")
	wantTexts(t, tt, "all of it")

	// The same ID in a thread on another machine.
	st.ActiveTurnItems["th-1"] = []protocol.TurnItem{{ID: "run-0-0", ThreadID: "th-1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, OutputPreview: "elsewhere"}}
	sh.openToolCall("th-1", "run-0-0")
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "elsewhere", "Load full output")

	sh.openToolCall(toolsThread, "run-0-0")
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "all of it")
	for i := range 200 { // Commands of another thread print.
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaCommandOutput, ThreadID: "th-1",
			CommandOutput: &protocol.CommandOutputDelta{ItemID: fmt.Sprint("live", i), Chunk: "x"}}})
	}
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "the start", "Load full output")
}

// A failed call without output shows why, once. A call that goes leaves what
// is being read, and another hub closes it.
func TestToolCallThatFailedOrIsGone(t *testing.T) {
	_, st, sh, tt := toolPhone(t, func(it *protocol.TurnItem) { it.Phase = protocol.TurnPhaseDone })
	press(t, tt, "Step run-0-2, go test, failed")
	wantTexts(t, tt, "exit status 1")
	if tt.HasText("Error: exit status 1") || tt.HasText("(no preview captured yet)") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	changeChat(st, tt, func() { st.ActiveTurnItems[toolsThread] = nil })
	wantTexts(t, tt, "exit status 1")
	st.ResetForHubSwitch()
	advanceFrames(tt, time.Second)
	if sh.anySheetOpen() || sh.tool.pages != nil {
		t.Fatal("still open on another hub")
	}
}
