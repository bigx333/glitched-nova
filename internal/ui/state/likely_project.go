package state

import (
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// LaunchHostOf is the machine on which a new thread for the project can run:
// hostID, which is chosen now, or else the project's own. It reports false if
// the hub doesn't have the project, or not in a place to run in.
func (s *AppState) LaunchHostOf(projectID, hostID string) (string, bool) {
	i := slices.IndexFunc(s.Projects, func(pr protocol.Project) bool {
		// A new sandbox clones a project that has no folder on any machine.
		return pr.ID == projectID && (strings.TrimSpace(pr.RootPath) != "" || s.IsCloudProviderHost(hostID) && !s.IsRemoteHost(pr.HostID))
	})
	if projectID == "" || i < 0 {
		return hostID, false
	}
	has := func(host string) bool {
		return slices.ContainsFunc(s.ProjectsForHost(host), func(pr protocol.Project) bool { return pr.ID == projectID })
	}
	if !s.HostDisabled(hostID) && has(hostID) {
		return hostID, true
	}
	own := s.NormalizeLaunchHostID(s.Projects[i].HostID)
	return own, has(own)
}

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
