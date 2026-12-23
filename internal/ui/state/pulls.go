package state

import (
	"context"
	"time"

	"glitched-nova/internal/protocol"
)

// PullsGen changes on every hub switch. A pr.list call started under one
// generation must not be applied under another.
func (s *AppState) PullsGen() uint64 { return s.pullsGen }

// ProjectPullsSync is one project's pr.list poll, shared by every Overview
// pane showing a thread of that project. Times are on the UI clock.
type ProjectPullsSync struct {
	Loading   bool
	FetchedAt time.Time // last success
	Failures  int       // consecutive transient failures
	RetryAt   time.Time // no fetch before this after a failure
	Stopped   bool      // a permanent RPC error: no fetch until a hub switch
}

// ProjectPullsSync returns projectID's poll state, creating it on first use.
// A hub switch forgets them all.
func (s *AppState) ProjectPullsSync(projectID string) *ProjectPullsSync {
	if s.projectPulls == nil {
		s.projectPulls = make(map[string]*ProjectPullsSync)
	}
	p, ok := s.projectPulls[projectID]
	if !ok {
		p = &ProjectPullsSync{}
		s.projectPulls[projectID] = p
	}
	return p
}

// AddCreatedPull records a PR this client just created. A pr.list started
// before it may not list it yet, so PullsCreated tells such a list to merge
// rather than replace.
func (s *AppState) AddCreatedPull(pr protocol.PullRequest) {
	s.pullsCreated++
	s.clearStoppedPullsSync(pr.ProjectID)
	if pr.ProjectID == "" && pr.LinkedThreadID != "" {
		if th, ok := s.FindThread(pr.LinkedThreadID); ok && th != nil {
			s.clearStoppedPullsSync(th.ProjectID)
		}
	}
	for _, existing := range s.Pulls {
		if existing.ID == pr.ID {
			return
		}
	}
	s.Pulls = append([]protocol.PullRequest{pr}, s.Pulls...)
	s.Touch(DomainData)
}

func (s *AppState) clearStoppedPullsSync(projectID string) {
	if projectID == "" || s.projectPulls == nil {
		return
	}
	if ps := s.projectPulls[projectID]; ps != nil {
		ps.Stopped = false
		ps.Failures = 0
	}
}

// PullsCreated counts AddCreatedPull calls.
func (s *AppState) PullsCreated() uint64 { return s.pullsCreated }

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
	s.Touch(DomainData)
}

// ReplaceRepoPulls installs a fresh pr.list result for one repo. That repo's
// pulls (matched by the result's RepoFullName values, or tagged with
// projectID) are replaced wholesale, so PRs that dropped out of the list and
// links the hub no longer reports go away. Other repos' pulls stay. Incoming
// pulls without a ProjectID are tagged with projectID.
func (s *AppState) ReplaceRepoPulls(projectID string, in []protocol.PullRequest) {
	s.clearStoppedPullsSync(projectID)
	repos := map[string]bool{}
	for _, pr := range in {
		if pr.RepoFullName != "" {
			repos[pr.RepoFullName] = true
		}
	}
	prevByID := make(map[string]protocol.PullRequest, len(s.Pulls))
	for _, pr := range s.Pulls {
		prevByID[pr.ID] = pr
	}
	out := make([]protocol.PullRequest, 0, len(in)+len(s.Pulls))
	for _, pr := range in {
		// Preserve another local project's link when two projects share the
		// same GitHub repository; same-project unlinked PRs clear normally.
		if pr.LinkedThreadID == "" {
			if prev, ok := prevByID[pr.ID]; ok && prev.ProjectID != "" && prev.ProjectID != projectID && prev.LinkedThreadID != "" {
				pr.LinkedThreadID = prev.LinkedThreadID
				pr.ProjectID = prev.ProjectID
			}
		}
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
	s.Touch(DomainData)
}

// AutopilotState is shared by the PR detail and all overview panes. Responses
// carry a monotonic per-thread revision, so a late get cannot undo a toggle.
type AutopilotState struct {
	Value   protocol.PRAutopilot
	Busy    bool
	Loaded  bool
	loading bool
}

func (s *AppState) PRAutopilot(id string) *AutopilotState {
	if s.prAutopilots == nil {
		s.prAutopilots = make(map[string]*AutopilotState)
	}
	if ap := s.prAutopilots[id]; ap != nil {
		return ap
	}
	ap := &AutopilotState{}
	s.prAutopilots[id] = ap
	return ap
}

// LoadPRAutopilot runs after mounting, outside the rendering binding.
func (s *AppState) LoadPRAutopilot(id string, ap *AutopilotState) {
	if s.prAutopilots[id] == ap && !ap.Loaded && !ap.loading {
		ap.loading = true
		s.refreshPRAutopilot(id, ap)
	}
}

func (s *AppState) refreshPRAutopilot(id string, ap *AutopilotState) {
	s.callPRAutopilot(id, ap, protocol.MethodPRAutopilotGet, protocol.PRAutopilotParams{ThreadID: id})
}

func (s *AppState) ConfigurePRAutopilot(params protocol.PRAutopilotSetParams) {
	s.callPRAutopilot(params.ThreadID, s.PRAutopilot(params.ThreadID), protocol.MethodPRAutopilotSet, params)
}

func (s *AppState) RecheckPRAutopilot(id string) {
	s.callPRAutopilot(id, s.PRAutopilot(id), protocol.MethodPRAutopilotTrigger, protocol.PRAutopilotParams{ThreadID: id})
}

func (s *AppState) callPRAutopilot(id string, ap *AutopilotState, method string, params any) {
	read := method == protocol.MethodPRAutopilotGet
	if !read {
		if ap.Busy {
			return
		}
		ap.Busy = true
		s.Touch(DomainData)
	}
	backend := s.Backend
	var out protocol.PRAutopilot
	s.runAsync(15*time.Second, func(ctx context.Context) error {
		return backend.Call(ctx, method, params, &out)
	}, func(err error) {
		if s.prAutopilots[id] != ap {
			return
		}
		if !read {
			ap.Busy = false
		}
		if err == nil && !out.UpdatedAt.Before(ap.Value.UpdatedAt) {
			ap.Value = out
		}
		if err != nil && !read {
			s.PushToast(ToastError, "PR Autopilot", err.Error())
		}
		ap.Loaded, ap.loading = true, false
		s.Touch(DomainData)
	})
}
