package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type answersHub struct{ state.BaseBackend }

func (answersHub) Call(_ context.Context, _ string, _, result any) error {
	return json.Unmarshal([]byte(`{"input":"{}"}`), result)
}

// An answer from while the call ran doesn't replace the one from its end.
func TestLateToolInputIsDropped(t *testing.T) {
	st := state.NewAppState(answersHub{})
	var waiting []func()
	inputs := []string{`{"a":"early"}`, `{"a":"last"}`}
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		waiting = append(waiting, func() { done(work(context.Background())) })
	}
	item := protocol.TurnItem{ID: "i", Phase: protocol.TurnPhaseRunning}
	LoadToolInput(st, run, "t", item)
	item.Phase = protocol.TurnPhaseDone
	LoadToolInput(st, run, "t", item)
	if len(waiting) != 2 {
		t.Fatalf("asked %d times", len(waiting))
	}
	key := state.ItemKey{ThreadID: "t", ItemID: "i"}
	waiting[1]()
	st.SetToolInput(key, state.ToolInput{JSON: inputs[1], Ended: true})
	waiting[0]()
	if got := ToolInput(st, "t", "i"); got != inputs[1] {
		t.Errorf("shows %s", got)
	}
}

func TestOffersFullOutputOnlyIfCut(t *testing.T) {
	const command, mcp = protocol.TurnItemCommand, protocol.TurnItemMCPTool
	for name, tc := range map[string]struct {
		kind          protocol.TurnItemKind
		preview, live string
		journal       int64
		want          bool
	}{
		"all of it":                {command, "hi", "", 180, false},
		"nothing printed":          {command, "", "", 0, false},
		"only the hub has it":      {command, "", "", 180, true},
		"cut by the adapter":       {command, "a lot...", "", 9000, true},
		"the end of a long one":    {command, strings.Repeat("x", 4096), "", 9000, true},
		"printed live":             {command, "a lot...", "a lot of text", 9000, false},
		"connected late":           {command, "a lot...", "of text", 9000, true},
		"cut, not journaled":       {command, "a lot...", "", 0, false},
		"an answer, not journaled": {mcp, "a lot...", "", 0, false},
	} {
		st := state.NewAppState(answersHub{})
		item := protocol.TurnItem{ID: "i", Kind: tc.kind, Phase: protocol.TurnPhaseDone, OutputPreview: tc.preview, JournalLength: tc.journal}
		if tc.live != "" {
			st.CommandOutputs = map[state.ItemKey]state.CommandOutput{{ThreadID: "t", ItemID: "i"}: {Text: tc.live}}
		}
		if got := OffersFullOutput(st, "t", item); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// The app keeps the last 256 KB of what is printed live.
func TestOffersFullOutputOfWhatTheAppCut(t *testing.T) {
	for size, want := range map[int]bool{256 << 10: false, 256<<10 + 1: true} {
		st := state.NewAppState(answersHub{})
		for _, chunk := range []string{strings.Repeat("x", 100), strings.Repeat("x", size-100)} {
			st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaCommandOutput, ThreadID: "t", CommandOutput: &protocol.CommandOutputDelta{ItemID: "i", Chunk: chunk}}})
		}
		item := protocol.TurnItem{ID: "i", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, OutputPreview: "xxx...", JournalLength: 9000}
		if got := OffersFullOutput(st, "t", item); got != want {
			t.Errorf("%d bytes: %v", size, got)
		}
	}
}

// "Stopped" is the hub's word for a call the user ended. An output that begins
// and ends with it is still the output.
func TestStoppedCallKeepsItsOutput(t *testing.T) {
	out := "Stopped: waiting\n" + strings.Repeat(" ", maxPreview) + protocol.ToolStopped
	item := protocol.TurnItem{OutputPreview: out[len(out)-maxPreview:], Error: protocol.ToolStopped}
	if both := outputAndError(out, item); both != "" {
		t.Errorf("the output is taken for the reason: %.20q", both)
	}
	if both := outputAndError(protocol.ToolStopped, item); both != protocol.ToolStopped {
		t.Errorf("the same text twice is %q", both)
	}
}
