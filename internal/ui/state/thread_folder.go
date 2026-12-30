package state

import (
	"strings"

	"glitched-nova/internal/protocol"
)

// ThreadFolder is the folder a thread works in, or "" if it isn't known.
// Never another project's: what is written, committed or deleted there would
// be someone else's.
func (s *AppState) ThreadFolder(threadID string) string {
	th, ok := s.AnyThread(threadID)
	if !ok {
		return ""
	}
	if strings.TrimSpace(th.WorktreePath) != "" {
		return th.WorktreePath
	}
	if proj := s.ThreadProject(threadID); proj != nil {
		return proj.RootPath
	}
	return ""
}

// ThreadProject returns the project of a thread, if any.
func (s *AppState) ThreadProject(threadID string) *protocol.Project {
	if th, ok := s.AnyThread(threadID); ok && th.ProjectID != "" {
		for i := range s.Projects {
			if s.Projects[i].ID == th.ProjectID {
				return &s.Projects[i]
			}
		}
	}
	return nil
}
