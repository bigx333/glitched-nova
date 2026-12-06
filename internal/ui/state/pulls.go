package state

import "glitched-nova/internal/protocol"

// PullsGen changes on every hub switch. A pr.list call started under one
// generation must not be applied under another.
func (s *AppState) PullsGen() uint64 { return s.pullsGen }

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

// ReplaceRepoPulls installs a fresh pr.list result for one repo. That repo's
// pulls (matched by the result's RepoFullName values, or tagged with
// projectID) are replaced wholesale, so PRs that dropped out of the list and
// links the hub no longer reports go away. Other repos' pulls stay. Incoming
// pulls without a ProjectID are tagged with projectID.
func (s *AppState) ReplaceRepoPulls(projectID string, in []protocol.PullRequest) {
	repos := map[string]bool{}
	for _, pr := range in {
		if pr.RepoFullName != "" {
			repos[pr.RepoFullName] = true
		}
	}
	out := make([]protocol.PullRequest, 0, len(in)+len(s.Pulls))
	for _, pr := range in {
		if pr.ProjectID == "" {
			pr.ProjectID = projectID
		}
		out = append(out, pr)
	}
	for _, pr := range s.Pulls {
		if repos[pr.RepoFullName] || (projectID != "" && pr.ProjectID == projectID) {
			continue
		}
		out = append(out, pr)
	}
	s.Pulls = out
}
