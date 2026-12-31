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
		"longer than the app has":  {command, "xx...", strings.Repeat("x", state.MaxLiveCommandOutputBytes), 9000, true},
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
