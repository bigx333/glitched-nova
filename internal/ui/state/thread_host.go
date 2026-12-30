package state

import (
	"cmp"
	"slices"

	"glitched-nova/internal/protocol"
)

// KnowsThread reports whether threadID is among the threads, Captains, subagents
// and crew of the hub on screen.
func (s *AppState) KnowsThread(threadID string) bool {
	if _, ok := s.FindThread(threadID); ok {
		return true
	}
	for _, roster := range s.CaptainRosters {
		if slices.ContainsFunc(roster, func(th protocol.Thread) bool { return th.ID == threadID }) {
			return true
		}
	}
	return false
}

// ThreadHost returns the machine of threadID and what to call it.
func (s *AppState) ThreadHost(threadID string) (id, name string) {
	id = s.threadHostID(threadID)
	return id, cmp.Or(s.HostDisplayName(id), "The machine")
}
