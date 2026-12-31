package state

import (
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// ItemKey names a tool call. The machines of a hub give out their item IDs on
// their own, so one may be in two threads.
type ItemKey struct{ ThreadID, ItemID string }

// CommandOutput is what the app has of the output of a tool call.
type CommandOutput struct {
	Text string
	Full bool // All of it was loaded.
	Cut  bool // Some of it is missing.
}

// maxCommandOutputs is how many commands' output is kept. For older ones the
// hub's preview shows, and "Load full output" brings all of it back.
const maxCommandOutputs = 200

// maxLiveCommandOutputBytes caps retained live streaming command output per
// item; "Load full output" reads the complete journal from the hub on demand.
const maxLiveCommandOutputBytes = 256 << 10

func appendLiveCommandOutput(cur, chunk string, replace bool) string {
	if replace || len(chunk) >= maxLiveCommandOutputBytes {
		if len(chunk) > maxLiveCommandOutputBytes {
			return strings.Clone(chunk[len(chunk)-maxLiveCommandOutputBytes:])
		}
		return chunk
	}
	if len(chunk) == 0 {
		if len(cur) > maxLiveCommandOutputBytes {
			return strings.Clone(cur[len(cur)-maxLiveCommandOutputBytes:])
		}
		return cur
	}
	keep := maxLiveCommandOutputBytes - len(chunk)
	if len(cur) > keep {
		cur = cur[len(cur)-keep:]
	}
	return cur + chunk
}

// addCommandOutput takes what a running command printed. Once all of its output
// is here, that is nothing new. A piece that starts after the end of what is here
// shows that some is missing: the app joined late, or was away for a while.
func (s *AppState) addCommandOutput(key ItemKey, chunk string, offset int64, replace bool) {
	cur := s.CommandOutputs[key]
	if cur.Full {
		return
	}
	if replace {
		cur = CommandOutput{}
	}
	text := appendLiveCommandOutput(cur.Text, chunk, replace)
	cut := cur.Cut || offset > int64(len(cur.Text)) || len(text) < len(cur.Text)+len(chunk)
	s.keepCommandOutput(key, CommandOutput{Text: text, Cut: cut})
}

// SetFullOutput keeps all that a tool call which has ended has printed.
func (s *AppState) SetFullOutput(key ItemKey, text string) {
	s.keepCommandOutput(key, CommandOutput{Text: text, Full: true})
	s.Touch(DomainData)
}

// DropPartialOutput forgets output that has a gap.
func (s *AppState) DropPartialOutput(key ItemKey) {
	if !s.CommandOutputs[key].Full {
		delete(s.CommandOutputs, key)
	}
}

// keepCommandOutput keeps CommandOutputs from growing for as long as the app
// runs: the oldest go, except what was printed live in threads that are at work
// or open. What was loaded can be loaded again.
func (s *AppState) keepCommandOutput(c ItemKey, out CommandOutput) {
	if s.CommandOutputs == nil {
		s.CommandOutputs = make(map[ItemKey]CommandOutput)
	}
	s.CommandOutputs[c] = out
	if n := len(s.commandOrder); n > 0 && s.commandOrder[n-1] == c {
		return
	}
	s.commandOrder = append(slices.DeleteFunc(s.commandOrder, func(o ItemKey) bool { return o == c }), c)
	extra := len(s.commandOrder) - maxCommandOutputs
	if extra <= 0 {
		return
	}
	s.commandOrder = slices.DeleteFunc(s.commandOrder, func(o ItemKey) bool {
		if extra <= 0 || o == c || !s.CommandOutputs[o].Full && s.threadInUse(o.ThreadID) {
			return false
		}
		extra--
		delete(s.CommandOutputs, o)
		s.TouchThreadMessages(o.ThreadID)
		return true
	})
}

func (s *AppState) threadInUse(threadID string) bool {
	if th, ok := s.FindThread(threadID); ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "") {
		return true
	}
	return slices.ContainsFunc(s.Tabs, func(t Tab) bool { return t.Route.Kind == RouteThread && t.Route.ID == threadID })
}

// ToolInput is what the hub has of the arguments of an opened tool call.
type ToolInput struct {
	JSON  string // "" while it loads, and if the hub has none
	Ended bool   // It was asked for after the call ended, so it is the last.
}

// maxToolInputs is how many calls' arguments are kept. They load again when a
// call is opened.
const maxToolInputs = 200

// SetToolInput keeps the arguments of a tool call.
func (s *AppState) SetToolInput(key ItemKey, in ToolInput) {
	if _, ok := s.ToolInputs[key]; s.ToolInputs == nil || !ok && len(s.ToolInputs) >= maxToolInputs {
		s.ToolInputs = make(map[ItemKey]ToolInput)
	}
	s.ToolInputs[key] = in
	if in.JSON != "" {
		s.Touch(DomainData)
	}
}
