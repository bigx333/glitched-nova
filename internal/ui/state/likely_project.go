package state

import (
	"slices"

	"glitched-nova/internal/protocol"
)

// LikelyProject is the project something new is probably for: that of what is
// open beside the dialog, of the last thread, the one used last, or the first
// that can be used.
func (s *AppState) LikelyProject(can func(protocol.Project) bool, beside, last string) string {
	ofThread := ""
	if th, ok := s.FindThread(s.LastThreadID); ok {
		ofThread = th.ProjectID
	}
	for _, id := range []string{beside, ofThread, last} {
		if id != "" && slices.ContainsFunc(s.Projects, func(pr protocol.Project) bool { return pr.ID == id && can(pr) }) {
			return id
		}
	}
	if i := slices.IndexFunc(s.Projects, can); i >= 0 {
		return s.Projects[i].ID
	}
	return ""
}
