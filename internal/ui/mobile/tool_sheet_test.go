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
	input  string // the arguments
	err    error
}

func (h *outputHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodThreadReadToolInput && h.err == nil {
		*result.(*protocol.ThreadReadToolInputResult) = protocol.ThreadReadToolInputResult{Input: h.input}
		return nil
	}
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
	tapByLabel(t, tt, "Ran 6 commands · 1 failed")
	changeChat(st, tt, func() { change(&st.ActiveTurnItems[toolsThread][0]) })
	advanceFrames(tt, time.Second)
	return hub, st, sh, tt
}

// A tap on a tool call shows its output, how it ended and its files, as the
// desktop does, and keeps up with it.
func TestToolCallShowsAllOfIt(t *testing.T) {
	exit := 2
	hub, st, sh, tt := toolPhone(t, func(it *protocol.TurnItem) {
		it.ExitCode, it.DurationMs, it.OutputPreview, it.JournalLength = &exit, 2300, "the start...", 4000
		it.TouchedPaths = []string{"internal/ui/row.go"}
	})
	const row = "Step run-0-0, exit 2, 2.3s"
	press(t, tt, row)
	wantTexts(t, tt, "the start", "exit 2", "2.3s", "row.go", "internal/ui", "Load full output")

	changeChat(st, tt, func() {
		st.CommandOutputs = map[state.ItemKey]state.CommandOutput{{ThreadID: toolsThread, ItemID: "run-0-0"}: {Text: "later lines"}}
	})
	wantTexts(t, tt, "later lines")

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
	_, st, sh, tt := toolPhone(t, func(it *protocol.TurnItem) {
		it.Phase, it.OutputPreview, it.JournalLength = protocol.TurnPhaseRunning, "the start...", 4000
	})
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
	st.ActiveTurnItems["th-1"] = []protocol.TurnItem{{ID: "run-0-0", ThreadID: "th-1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, OutputPreview: "elsewhere...", JournalLength: 4000}}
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
	press(t, tt, "Step run-0-2, failed")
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

// A text that is a call's output and its error shows once, two texts both do.
func TestToolCallShowsItsErrorOnce(t *testing.T) {
	const failed = "exit status 1"
	for output, want := range map[string]string{failed: failed, "compiling": "Error: " + failed} {
		_, st, _, tt := toolPhone(t, func(it *protocol.TurnItem) { it.Phase = protocol.TurnPhaseDone })
		changeChat(st, tt, func() { st.ActiveTurnItems[toolsThread][2].OutputPreview = output })
		press(t, tt, "Step run-0-2, failed")
		wantTexts(t, tt, want, output)
		if output == failed && tt.HasText("Error: ") {
			t.Errorf("it shows twice: %q", tt.Texts())
		}
	}
}

// The sheet loads the arguments, shows them without JSON, and as the hub has
// them behind "Raw".
func TestToolCallReadsWithoutJSON(t *testing.T) {
	hub, _, _, tt := toolPhone(t, func(it *protocol.TurnItem) {
		it.Kind, it.ToolName, it.Title, it.DurationMs = protocol.TurnItemMCPTool, "mcp__linear__list_team_members", "mcp__linear__list_team_members", 40
		it.InputSummary, it.OutputPreview = `{"teamId":"[TOKEN]","note":"All of\u2026"}`, `{"members":[{"name":"Ada"}]}`
	})
	hub.input = `{"teamId":"[TOKEN]","note":"All of the text"}`
	press(t, tt, "List team members · linear, 40ms")
	wantTexts(t, tt, "Team", "[TOKEN]", "All of the text", "Result", "• Name: Ada", "40ms")
	if tt.HasText(`{"`) || tt.HasText("mcp__") || tt.HasText("Load full output") {
		t.Errorf("raw data shows: %q", tt.Texts())
	}
	press(t, tt, "Raw")
	wantTexts(t, tt, "mcp__linear__list_team_members", hub.input, `{"members":[{"name":"Ada"}]}`)
	press(t, tt, "Readable")
	wantTexts(t, tt, "All of the text")
}

// A hub that doesn't know the arguments leaves what the list has of them.
func TestToolCallWithoutItsArguments(t *testing.T) {
	hub, st, _, tt := toolPhone(t, func(it *protocol.TurnItem) {
		it.Kind, it.ToolName, it.Title, it.InputSummary = protocol.TurnItemMCPTool, "mcp__x__send", "mcp__x__send", `{"note":"A part of it...`
	})
	hub.err = errors.New("unknown method")
	press(t, tt, "Send · x")
	wantTexts(t, tt, "Note", "A part of it…")
	if len(st.Toasts) > 0 {
		t.Errorf("toasts %+v", st.Toasts)
	}
}

// A stopped call didn't fail, so it says why it ended without "Error:", and
// once if its output is the same text.
func TestStoppedToolCallShowsNoError(t *testing.T) {
	for _, output := range []string{protocol.ToolStopped, "compiling"} {
		_, st, _, tt := toolPhone(t, func(it *protocol.TurnItem) { it.Phase = protocol.TurnPhaseDone })
		changeChat(st, tt, func() {
			it := &st.ActiveTurnItems[toolsThread][2]
			it.OutputPreview, it.Error, it.ExitCode = output, protocol.ToolStopped, nil
		})
		press(t, tt, "Step run-0-2, stopped")
		wantTexts(t, tt, protocol.ToolStopped, output)
		n := 0
		for _, text := range tt.Texts() {
			if text == protocol.ToolStopped {
				n++
			}
		}
		if n != 1 || tt.HasText("Error: ") {
			t.Errorf("output %q: the reason stands there %d times: %q", output, n, tt.Texts())
		}
	}
}
