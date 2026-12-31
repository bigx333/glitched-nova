package state

import (
	"context"
	"errors"
	"slices"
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
	Stale     bool      // the hub told of a change since the last fetch
	Err       error     // why the last fetch failed, or nil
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

// PullsStoppedMinAge is how long a project whose pull requests can't be read
// at all is left alone.
const PullsStoppedMinAge = time.Minute

// PullsRefreshInterval is how old a project's list gets while it is looked at.
const PullsRefreshInterval = time.Minute

// PullsRetryDelay is 5s doubling per consecutive failure, capped at 2m.
func PullsRetryDelay(failures int) time.Duration {
	d := 5 * time.Second
	for i := 1; i < failures && d < 2*time.Minute; i++ {
		d *= 2
	}
	return min(d, 2*time.Minute)
}

// IsPermanentPullsError reports a pr.list failure retrying cannot fix: a
// permanent RPC error, or the hub's non-retryable unavailable for gh missing,
// signed out or without a GitHub repository. Other gh failures arrive as
// git_error and are retried.
func IsPermanentPullsError(err error) bool {
	var rpcErr *protocol.RPCError
	return IsPermanentRPCError(err) ||
		errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeUnavailable && !rpcErr.Retryable
}

// StartPullsSync begins a pr.list of projectID. finish takes the answer, with
// the UI clock's time as it lands, and reports false for one that came after
// a hub switch: it belongs to the old hub.
func (s *AppState) StartPullsSync(projectID string) (finish func(now time.Time, res protocol.PRListResult, err error) bool) {
	ps := s.ProjectPullsSync(projectID)
	ps.Loading, ps.Stale = true, false
	gen, created := s.PullsGen(), s.PullsCreated()
	return func(now time.Time, res protocol.PRListResult, err error) bool {
		if gen != s.PullsGen() {
			return false
		}
		ps.Loading, ps.Err = false, err
		switch {
		case IsPermanentPullsError(err):
			ps.Failures = 0
			ps.Stopped = true
			ps.RetryAt = now.Add(PullsStoppedMinAge)
		case err != nil:
			ps.Failures++
			ps.RetryAt = now.Add(PullsRetryDelay(ps.Failures))
		case created != s.PullsCreated():
			// A PR created meanwhile may be missing from this list: merge
			// to keep it, and leave FetchedAt at the last full list so the
			// next due poll replaces.
			ps.Failures = 0
			s.MergePulls(res.Pulls)
		default:
			ps.Failures = 0
			ps.FetchedAt = now
			s.ReplaceRepoPulls(projectID, res.Pulls)
		}
		s.Touch(DomainData)
		waiting := s.afterPulls[ps]
		delete(s.afterPulls, ps)
		for _, do := range waiting {
			do()
		}
		return true
	}
}

// pullsChanged has the lists read again that a pull request of threadID is
// in: its project's, or all when that isn't known.
func (s *AppState) pullsChanged(threadID string) {
	if th, ok := s.FindThread(threadID); ok && th.ProjectID != "" {
		s.ProjectPullsSync(th.ProjectID).Stale = true
		return
	}
	for _, p := range s.projectPulls {
		p.Stale = true
	}
}

// RefreshRepoPulls checks for a pull request whose creation wasn't
// acknowledged. Merge the result as the path may be a thread's worktree.
func (s *AppState) RefreshRepoPulls(created protocol.PRCreateParams) {
	s.checkCreatedPull(protocol.PRListParams{ThreadID: created.ThreadID, RepoPath: created.RepoPath, Refresh: true})
}

func (s *AppState) checkCreatedPull(params protocol.PRListParams) {
	// Older hubs silently ignore threadId and would list a local checkout.
	if params.ThreadID != "" && (s.DaemonInfo == nil || !slices.Contains(s.DaemonInfo.Capabilities, protocol.CapabilityThreadPulls)) {
		return
	}
	hub, run := s.OnHub(s.RunAsync)
	hostID, seq := s.threadHostID(params.ThreadID), s.ThreadStreamSeq(params.ThreadID)
	var result protocol.PRListResult
	run(30*time.Second, func(ctx context.Context) (err error) {
		result, err = hub.ListPulls(ctx, params)
		return err
	}, func(err error) {
		if err == nil {
			s.MergePulls(result.Pulls)
		} else if s.IsRemoteHost(hostID) && !IsPermanentPullsError(err) {
			retry := func() { s.checkCreatedPull(params) }
			if seq != s.ThreadStreamSeq(params.ThreadID) && !s.hubAway() {
				retry() // Its machine came back during the failed read.
			} else {
				s.gitReads = append(s.gitReads, gitRead{hostID, retry})
			}
		}
	})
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
	retryAt time.Time // no read before this after a failed one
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
	if s.prAutopilots[id] == ap && !ap.Loaded && !ap.loading && !time.Now().Before(ap.retryAt) {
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

// autopilotRetryAfter is the wait before a failed read is tried again.
const autopilotRetryAfter = 5 * time.Second

// after runs fn on the UI thread in d. Without a window nothing waits.
func (s *AppState) after(d time.Duration, fn func()) {
	if s.Window() == nil {
		return
	}
	time.AfterFunc(d, func() { s.Dispatch(fn) })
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
			s.PushToast(s.GitProblem(err, "Autopilot change", "PR Autopilot", func() {
				s.refreshPRAutopilot(id, ap)
			}))
		}
		if read {
			ap.loading = false
		}
		if err == nil || IsPermanentRPCError(err) {
			ap.Loaded = true
		} else if read && !ap.Loaded {
			// What couldn't be read isn't off. It is read again soon.
			ap.retryAt = time.Now().Add(autopilotRetryAfter)
			s.after(autopilotRetryAfter, func() {
				if s.prAutopilots[id] == ap {
					s.LoadPRAutopilot(id, ap)
				}
			})
		}
		s.Touch(DomainData)
	})
}
