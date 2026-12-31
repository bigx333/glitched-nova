package chat

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
	"glitched-nova/internal/ui/toolview"
)

// textPause is how long no text comes before the chat says again what the agent
// does. Text comes in steps, also while the agent writes on.
const textPause = 1500 * time.Millisecond

// WritesText reports whether text of the agent comes in right now. It says by
// itself that the agent works.
func WritesText(st *state.AppState, threadID string) func() bool {
	c := ui.Current()
	writes := ui.NewSignal(false)
	had := st.TextPieces(threadID)
	ui.Watch(func() uint64 {
		st.TrackThreadMessages(threadID)
		return st.TextPieces(threadID)
	}, func(now, _ uint64) {
		if now == had {
			return // none came yet
		}
		writes.Set(true)
		ui.OnCleanup(c.After(textPause, func() { writes.Set(false) }))
	})
	return writes.Get
}

// ThoughtLines is how many lines of a closed thought show.
const ThoughtLines = 4

// ShowAll is what the button is called that opens a thought with more.
const ShowAll = "Show all"

// SubagentSteps is what the transcript of a subagent is called.
const SubagentSteps = "What it did"

// maxSteps is how many steps of a subagent show at first, the latest.
const maxSteps = 30

// Steps returns the steps of the subagent that the call itemID started, without
// the first ones unless all is set, and how many those are.
func Steps(st *state.AppState, threadID, itemID string, all bool) (steps []protocol.TurnItem, left int) {
	st.TrackThreadMessages(threadID)
	steps = toolview.MergeTodos(timeline.Work(st.TurnItemsFor(threadID), itemID))
	if n := len(steps) - maxSteps; n > 0 {
		left = n
		if !all {
			steps = steps[n:]
		}
	}
	return steps, left
}

// EarlierSteps is what the button is called that shows the first steps of a
// subagent too, or "" without one.
func EarlierSteps(left int, all bool) string {
	switch {
	case left == 0:
		return ""
	case all:
		return "Hide earlier steps"
	}
	return fmt.Sprintf("Show %d earlier steps", left)
}

// FirstLines is a thought as it shows while it is closed, without empty lines. It
// has a line more than there is room for, so that a longer thought ends in "…".
func FirstLines(thought string) string {
	lines := make([]string, 0, ThoughtLines+1)
	for line := range strings.Lines(thought) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		if lines = append(lines, line); len(lines) > ThoughtLines {
			break
		}
	}
	return strings.Join(lines, "\n")
}

// HidesMore reports whether a closed thought is longer than what shows of it, in
// shown. Only a frame tells how a line wraps; more lines are known before it.
func HidesMore(thought func() string, shown ui.Element) func() bool {
	cut := shown.Truncated()
	return func() bool {
		return strings.Count(FirstLines(thought()), "\n") >= ThoughtLines || cut.Get()
	}
}
