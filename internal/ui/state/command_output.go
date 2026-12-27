package state

import (
	"slices"

	"glitched-nova/internal/protocol"
)

type commandOf struct{ threadID, itemID string }

// maxCommandOutputs is how many commands' output is kept. For older ones the
// hub's preview shows, and "Load full output" brings all of it back.
const maxCommandOutputs = 200

// noteCommandOutput keeps CommandOutputs from growing for as long as the app
// runs: the oldest go, except those of threads that are at work or open.
func (s *AppState) noteCommandOutput(threadID, itemID string) {
	c := commandOf{threadID, itemID}
	if n := len(s.commandOrder); n > 0 && s.commandOrder[n-1] == c {
		return
	}
	s.commandOrder = append(slices.DeleteFunc(s.commandOrder, func(o commandOf) bool { return o == c }), c)
	extra := len(s.commandOrder) - maxCommandOutputs
	if extra <= 0 {
		return
	}
	s.commandOrder = slices.DeleteFunc(s.commandOrder, func(o commandOf) bool {
		if extra <= 0 || o == c || s.threadInUse(o.threadID) {
			return false
		}
		extra--
		delete(s.CommandOutputs, o.itemID)
		return true
	})
}

func (s *AppState) threadInUse(threadID string) bool {
	if th, ok := s.FindThread(threadID); ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "") {
		return true
	}
	return slices.ContainsFunc(s.Tabs, func(t Tab) bool { return t.Route.Kind == RouteThread && t.Route.ID == threadID })
}
