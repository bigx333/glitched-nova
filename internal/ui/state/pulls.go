package state

import "glitched-nova/internal/protocol"

// MergePulls upserts pulls into s.Pulls by ID. Pulls from other repos stay, and
// a known LinkedThreadID or ProjectID survives when the incoming copy has none.
func (s *AppState) MergePulls(in []protocol.PullRequest) {
	idx := make(map[string]int, len(s.Pulls))
	for i, pr := range s.Pulls {
		idx[pr.ID] = i
	}
	for _, pr := range in {
		i, ok := idx[pr.ID]
		if !ok {
			idx[pr.ID] = len(s.Pulls)
			s.Pulls = append(s.Pulls, pr)
			continue
		}
		if pr.LinkedThreadID == "" {
			pr.LinkedThreadID = s.Pulls[i].LinkedThreadID
		}
		if pr.ProjectID == "" {
			pr.ProjectID = s.Pulls[i].ProjectID
		}
		s.Pulls[i] = pr
	}
}
