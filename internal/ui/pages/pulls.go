package pages

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/diffpatch"
	"glitched-nova/internal/ui/artifacts"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/prcontrols"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type pullFilterTab string

const (
	pullFilterOpen   pullFilterTab = "open"
	pullFilterDraft  pullFilterTab = "draft"
	pullFilterMerged pullFilterTab = "merged"
	pullFilterAll    pullFilterTab = "all"
)

type pullDetailTab string

const (
	pullTabOverview pullDetailTab = "overview"
	pullTabGuide    pullDetailTab = "guide"
	pullTabDiff     pullDetailTab = "diff"
)

type pullsPageState struct {
	FilterTab       *ui.Signal[pullFilterTab]
	Search          *ui.Signal[string]
	SelectedPullID  *ui.Signal[string]
	DetailTab       *ui.Signal[pullDetailTab]
	DiffLayout      *ui.Signal[int] // 0=Split, 1=Unified
	SelectedFileIdx *ui.Signal[int]
	ChatPanelOpen   *ui.Signal[bool]
	drafts          map[string]*pullDrafts // By pull request.

	// Per-PR cached diff files & comments
	DiffFiles     map[string][]protocol.PullDiffFile
	DiffFetched   map[string]bool
	DiffLoading   map[string]bool
	DiffError     map[string]string
	diffRev       *ui.Signal[uint64]
	DetailFetched map[string]bool
	DetailLoading map[string]bool
	Comments      map[string][]protocol.PullComment
	commentsRev   *ui.Signal[uint64]

	// New PR dialog
	NewModalOpen *ui.Signal[bool]
	NewTitle     *ui.Signal[string]
	NewBody      *ui.Signal[string]
	NewHead      *ui.Signal[string]
	NewBase      *ui.Signal[string]
	NewDraft     *ui.Signal[bool]
	NewProject   *ui.Signal[string] // the project the dialog is for
	autoBase     string             // the base the project gave

	ListScroll   *ui.ScrollState
	DetailScroll *ui.ScrollState
	SearchEl     ui.Element

	detailAt      map[string]time.Time // when the detail was last read whole
	detailProblem map[string]string    // why it couldn't be, by pull request

	sending state.InFlight
}

func newPullsPageState() pullsPageState {
	return pullsPageState{
		FilterTab:       ui.NewSignal(pullFilterOpen),
		Search:          ui.NewSignal(""),
		SelectedPullID:  ui.NewSignal(""),
		DetailTab:       ui.NewSignal(pullTabOverview),
		DiffLayout:      ui.NewSignal(0),
		SelectedFileIdx: ui.NewSignal(0),
		ChatPanelOpen:   ui.NewSignal(false),
		DiffFiles:       make(map[string][]protocol.PullDiffFile),
		DiffFetched:     make(map[string]bool),
		DiffLoading:     make(map[string]bool),
		DiffError:       make(map[string]string),
		diffRev:         ui.NewSignal(uint64(0)),
		DetailFetched:   make(map[string]bool),
		DetailLoading:   make(map[string]bool),
		Comments:        make(map[string][]protocol.PullComment),
		commentsRev:     ui.NewSignal(uint64(0)),
		NewModalOpen:    ui.NewSignal(false),
		NewTitle:        ui.NewSignal(""),
		NewBody:         ui.NewSignal(""),
		NewHead:         ui.NewSignal(""),
		NewBase:         ui.NewSignal("main"),
		NewDraft:        ui.NewSignal(false),
		ListScroll:      ui.NewScrollState(),
		DetailScroll:    ui.NewScrollState(),
	}
}

func ensurePullsMaps(ps *pullsPageState) {
	if ps.FilterTab == nil {
		ps.FilterTab = ui.NewSignal(pullFilterOpen)
	}
	if ps.Search == nil {
		ps.Search = ui.NewSignal("")
	}
	if ps.SelectedPullID == nil {
		ps.SelectedPullID = ui.NewSignal("")
	}
	if ps.DetailTab == nil {
		ps.DetailTab = ui.NewSignal(pullTabOverview)
	}
	if ps.DiffLayout == nil {
		ps.DiffLayout = ui.NewSignal(0)
	}
	if ps.SelectedFileIdx == nil {
		ps.SelectedFileIdx = ui.NewSignal(0)
	}
	if ps.ChatPanelOpen == nil {
		ps.ChatPanelOpen = ui.NewSignal(false)
	}
	if ps.DiffFiles == nil {
		ps.DiffFiles = make(map[string][]protocol.PullDiffFile)
	}
	if ps.DiffFetched == nil {
		ps.DiffFetched = make(map[string]bool)
	}
	if ps.DiffLoading == nil {
		ps.DiffLoading = make(map[string]bool)
	}
	if ps.DiffError == nil {
		ps.DiffError = make(map[string]string)
	}
	if ps.diffRev == nil {
		ps.diffRev = ui.NewSignal(uint64(0))
	}
	if ps.DetailFetched == nil {
		ps.DetailFetched = make(map[string]bool)
	}
	if ps.detailAt == nil {
		ps.detailAt, ps.detailProblem = make(map[string]time.Time), make(map[string]string)
	}
	if ps.DetailLoading == nil {
		ps.DetailLoading = make(map[string]bool)
	}
	if ps.Comments == nil {
		ps.Comments = make(map[string][]protocol.PullComment)
	}
	if ps.commentsRev == nil {
		ps.commentsRev = ui.NewSignal(uint64(0))
	}
	if ps.NewModalOpen == nil {
		ps.NewModalOpen = ui.NewSignal(false)
	}
	if ps.NewTitle == nil {
		ps.NewTitle = ui.NewSignal("")
	}
	if ps.NewBody == nil {
		ps.NewBody = ui.NewSignal("")
	}
	if ps.NewHead == nil {
		ps.NewHead = ui.NewSignal("")
	}
	if ps.NewBase == nil {
		ps.NewBase = ui.NewSignal("main")
	}
	if ps.NewProject == nil {
		ps.NewProject = ui.NewSignal("")
	}
	if ps.NewDraft == nil {
		ps.NewDraft = ui.NewSignal(false)
	}
	if ps.ListScroll == nil {
		ps.ListScroll = ui.NewScrollState()
	}
	if ps.DetailScroll == nil {
		ps.DetailScroll = ui.NewScrollState()
	}
}

// pullDrafts is what is being written about one pull request.
type pullDrafts struct {
	Chat, Comment, Review *ui.Signal[string]
	Event                 *ui.Signal[int] // 0=Comment, 1=Approve, 2=Request Changes
}

// Drafts returns what is being written about the pull request prID.
func (ps *pullsPageState) Drafts(prID string) *pullDrafts {
	if ps.drafts == nil {
		ps.drafts = make(map[string]*pullDrafts)
	}
	d := ps.drafts[prID]
	if d == nil {
		d = &pullDrafts{Chat: ui.NewSignal(""), Comment: ui.NewSignal(""), Review: ui.NewSignal(""), Event: ui.NewSignal(0)}
		ps.drafts[prID] = d
	}
	return d
}

// commentPlace names the file and the line a comment is about.
func commentPlace(cm protocol.PullComment) string {
	switch {
	case cm.Path == "":
		return ""
	case cm.Line > 0:
		return fmt.Sprintf(" on %s:%d", cm.Path, cm.Line)
	default:
		return " on " + cm.Path
	}
}

// clearSent empties a draft that was sent, unless more was written since.
func clearSent(draft *ui.Signal[string], sent string) {
	if strings.TrimSpace(draft.Peek()) == sent {
		draft.Set("")
	}
}

// sameRepo compares repository names as GitHub does. A project's identity may
// have a host or "remote:" before the name.
func sameRepo(name, identity string) bool {
	name, identity = strings.ToLower(strings.TrimSpace(name)), strings.ToLower(strings.TrimSpace(identity))
	identity = strings.TrimPrefix(identity, "remote:")
	return name != "" && (identity == name || strings.HasSuffix(identity, "/"+name))
}

const pullRepoMissing = "The repository of this pull request isn't in Nova any more. Add its project again to work on it."

// pullRepo returns the folder that gh works in for pr. gh goes by the folder,
// so without the right one nothing may be asked or changed: ok is false, and
// the user is told.
func pullRepo(st *state.AppState, pr *protocol.PullRequest) (path string, ok bool) {
	if path = repoPathForPull(st, pr); path == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
		st.PushToast(state.ToastError, "Repository not found", pullRepoMissing)
		return "", false
	}
	return path, true
}

// repoPathForPull is the folder of pr's repository, or "" if it isn't here.
// The first project stands in only for a pull request that names neither a
// repository nor a project.
func repoPathForPull(st *state.AppState, pr *protocol.PullRequest) string {
	if st == nil {
		return ""
	}
	if pr != nil {
		if pr.ProjectID != "" {
			for _, proj := range st.Projects {
				if proj.ID == pr.ProjectID {
					if pr.RepoFullName != "" {
						for _, r := range proj.Repos {
							if sameRepo(pr.RepoFullName, r.RepoFullName) && r.LocalPath != "" {
								return r.LocalPath
							}
						}
					}
					if proj.RootPath != "" {
						return proj.RootPath
					}
				}
			}
		}
		if pr.RepoFullName != "" {
			for _, proj := range st.Projects {
				for _, r := range proj.Repos {
					if sameRepo(pr.RepoFullName, r.RepoFullName) && r.LocalPath != "" {
						return r.LocalPath
					}
				}
				if sameRepo(pr.RepoFullName, proj.RepoIdentity) && proj.RootPath != "" {
					return proj.RootPath
				}
			}
		}
		if pr.RepoFullName != "" || pr.ProjectID != "" {
			return ""
		}
	}
	return defaultRepoPath(st)
}

func defaultRepoPath(st *state.AppState) string {
	if st == nil {
		return ""
	}
	for _, proj := range st.Projects {
		if proj.RootPath != "" {
			return proj.RootPath
		}
	}
	return ""
}

func mergePullUpdate(dst *protocol.PullRequest, src protocol.PullRequest) {
	if src.ID == "" {
		src.ID = dst.ID
	}
	if src.ProjectID == "" {
		src.ProjectID = dst.ProjectID
	}
	if src.LinkedThreadID == "" {
		src.LinkedThreadID = dst.LinkedThreadID
	}
	if len(src.Checks) == 0 && len(dst.Checks) > 0 {
		src.Checks = dst.Checks
	}
	if src.ChangedFiles == 0 && dst.ChangedFiles > 0 {
		src.ChangedFiles = dst.ChangedFiles
	}
	if src.Body == "" && dst.Body != "" {
		src.Body = dst.Body
	}
	*dst = src
}

// pullDetailMaxAge is how old the details of a pull request may be when it is
// opened again. Reading them costs three runs of gh.
const pullDetailMaxAge = 30 * time.Second

func fetchPullDetailAndChecks(st *state.AppState, ps *pullsPageState, pr protocol.PullRequest, refresh bool) {
	ensurePullsMaps(ps)
	if ps.DetailLoading[pr.ID] || (!refresh && ps.DetailFetched[pr.ID] && time.Since(ps.detailAt[pr.ID]) < pullDetailMaxAge) {
		return
	}
	repoPath := repoPathForPull(st, &pr)
	if repoPath == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
		ps.DetailFetched[pr.ID] = true // The list's own details stay.
		return
	}
	ps.DetailLoading[pr.ID] = true
	params := protocol.PRGetParams{
		RepoPath: repoPath,
		RepoFull: pr.RepoFullName,
		Number:   pr.Number,
		Refresh:  refresh,
	}
	prID := pr.ID
	var detail protocol.PullRequest
	var detailOK bool
	var checksRes protocol.PRChecksResult
	var checksOK bool
	var commentsRes protocol.PRCommentsResult
	var commentsOK bool
	runRPC(st, func(ctx context.Context) error {
		getErr := st.Backend.Call(ctx, protocol.MethodPRGet, params, &detail)
		if getErr == nil && (detail.ID != "" || detail.Number > 0) {
			detailOK = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodPRChecks, params, &checksRes); err == nil {
			checksOK = true
		}
		err := st.Backend.Call(ctx, protocol.MethodPRComments, params, &commentsRes)
		if err == nil {
			commentsOK = true
		}
		return cmp.Or(err, getErr)
	}, func(err error) {
		ps.DetailLoading[prID] = false
		// What failed is asked again as the pull request is opened again.
		ps.DetailFetched[prID] = err == nil
		ps.detailProblem[prID] = ""
		if err == nil {
			ps.detailAt[prID] = time.Now()
		} else {
			ps.detailProblem[prID] = err.Error()
		}
		ps.commentsRev.Set(ps.commentsRev.Peek() + 1)
		if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
			if detailOK {
				if detail.ID == "" {
					detail.ID = prID
				}
				if detail.ProjectID == "" {
					detail.ProjectID = st.Pulls[idx].ProjectID
				}
				if detail.LinkedThreadID == "" {
					detail.LinkedThreadID = st.Pulls[idx].LinkedThreadID
				}
				if len(detail.Checks) == 0 && len(st.Pulls[idx].Checks) > 0 {
					detail.Checks = st.Pulls[idx].Checks
				}
				if detail.ChangedFiles == 0 && st.Pulls[idx].ChangedFiles > 0 {
					detail.ChangedFiles = st.Pulls[idx].ChangedFiles
				}
				if detail.Body == "" && st.Pulls[idx].Body != "" {
					detail.Body = st.Pulls[idx].Body
				}
				st.Pulls[idx] = detail
			}
			if checksOK && len(checksRes.Checks) > 0 {
				st.Pulls[idx].Checks = checksRes.Checks
			}
		}
		if commentsOK {
			ps.Comments[prID] = commentsRes.Comments
			ps.commentsRev.Set(ps.commentsRev.Peek() + 1)
		}
		st.Touch(state.DomainData)
	})
}

func fetchPullDiff(st *state.AppState, ps *pullsPageState, pr protocol.PullRequest, refresh bool) {
	ensurePullsMaps(ps)
	if !refresh && (ps.DiffFetched[pr.ID] || ps.DiffLoading[pr.ID]) {
		return
	}
	repoPath := repoPathForPull(st, &pr)
	if repoPath == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
		ps.DiffFetched[pr.ID] = true
		ps.DiffError[pr.ID] = pullRepoMissing
		ps.diffRev.Set(ps.diffRev.Peek() + 1)
		return
	}
	ps.DiffLoading[pr.ID] = true
	ps.DiffError[pr.ID] = ""
	ps.diffRev.Set(ps.diffRev.Peek() + 1)
	params := protocol.PRGetParams{
		RepoPath: repoPath,
		RepoFull: pr.RepoFullName,
		Number:   pr.Number,
		Refresh:  refresh,
	}
	prID := pr.ID
	var res protocol.PRDiffResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPRDiff, params, &res)
	}, func(err error) {
		ps.DiffLoading[prID] = false
		ps.DiffFetched[prID] = true
		if err != nil {
			ps.DiffError[prID] = err.Error()
			if len(ps.DiffFiles[prID]) > 0 {
				st.PushToast(state.ToastError, "The diff was not refreshed", err.Error())
			}
			ps.diffRev.Set(ps.diffRev.Peek() + 1)
			return
		}
		ps.DiffFiles[prID] = res.Files
		ps.diffRev.Set(ps.diffRev.Peek() + 1)
	})
}

// RenderPulls renders Nova's local `gh`-backed Pull Request dashboard and
// 3-tab PR Detail view (Overview, Guide, Diff) with ChatWithNova panel.
func (p *Pages) RenderPulls(st *state.AppState, route state.Route) ui.Element {
	p.ensureMarkdownLinks(st)
	pal := pagePalette(st)
	p.forHub(st)
	ps := &p.Pulls
	ensurePullsMaps(ps)
	ui.Watch(func() string {
		st.Track(state.DomainNav)
		r := st.ActiveRoute()
		if r.Kind == state.RoutePullDetail {
			return r.ID
		}
		return ""
	}, func(id, _ string) {
		if id != "" {
			ps.SelectedPullID.Set(id)
		}
	})

	// Clear SelectedPullID if PR is removed from st.Pulls.
	ui.Watch(func() bool {
		st.Track(state.DomainData)
		sel := ps.SelectedPullID.Get()
		return sel != "" && !slices.ContainsFunc(st.Pulls, func(pr protocol.PullRequest) bool { return pr.ID == sel })
	}, func(gone, _ bool) {
		if gone {
			ps.SelectedPullID.Set("")
		}
	})

	// Fetch detail/checks when a pull request is opened, and again when the
	// hub tells of a change.
	type openPull struct {
		id  string
		rev state.TableRev
	}
	ui.Watch(func() openPull {
		st.Track(state.DomainData)
		sel := ps.SelectedPullID.Get()
		if sel == "" || !slices.ContainsFunc(st.Pulls, func(pr protocol.PullRequest) bool { return pr.ID == sel }) {
			return openPull{}
		}
		return openPull{sel, st.TableRev(protocol.TablePullRequests, protocol.TablePullChecks, protocol.TablePullComments, protocol.TablePullReviews)}
	}, func(cur, prev openPull) {
		if idx := slices.IndexFunc(st.Pulls, func(pr protocol.PullRequest) bool { return pr.ID == cur.id }); cur.id != "" && idx >= 0 {
			fetchPullDetailAndChecks(st, ps, st.Pulls[idx], cur.id == prev.id)
		}
	})

	root := pageShell("page-pulls", pal)
	root.Children(func() {
		ui.DynamicOn(func() string {
			st.Track(state.DomainData)
			sel := ps.SelectedPullID.Get()
			if sel != "" && slices.ContainsFunc(st.Pulls, func(pr protocol.PullRequest) bool { return pr.ID == sel }) {
				return sel
			}
			return ""
		}, func(selID string) {
			if selID != "" {
				p.renderPullDetailView(st, selID, pal)
				return
			}
			p.renderPullListView(st, pal)
		})

		renderNewPRModal(st, ps, pal)
	})

	return root
}

// pullsPerTime is how many projects are listed at once: each is a run of gh.
const pullsPerTime = 3

// pullProjects are the projects whose pull requests the hub can list: those
// with a folder on its own machine.
func pullProjects(st *state.AppState) []string {
	var ids []string
	for _, pr := range st.Projects {
		if pr.RootPath != "" && !st.IsRemoteHost(pr.HostID) {
			ids = append(ids, pr.ID)
		}
	}
	return ids
}

// listPulls lists the pull requests of projects, a few at a time, and calls
// done with those that failed.
func listPulls(st *state.AppState, projects []string, now time.Time, refresh bool, done func(failed map[string]error)) {
	started := time.Now()
	failed := make(map[string]error)
	left, queue := len(projects), projects
	var next func()
	next = func() {
		if len(queue) == 0 {
			return
		}
		id := queue[0]
		queue = queue[1:]
		finish := st.StartPullsSync(id)
		var res protocol.PRListResult
		runRPCWithTimeout(st, 30*time.Second, func(ctx context.Context) error {
			var err error
			res, err = st.Backend.ListPulls(ctx, protocol.PRListParams{ProjectID: id, Refresh: refresh})
			return err
		}, func(err error) {
			if !finish(now.Add(time.Since(started)), res, err) {
				return
			}
			if err != nil {
				failed[id] = err
			}
			if left--; left == 0 && done != nil {
				done(failed)
			}
			next()
		})
	}
	for range min(pullsPerTime, len(projects)) {
		next()
	}
}

// loadMissingPulls lists the projects that have no list yet, or whose list
// the hub has told of a change in.
func loadMissingPulls(st *state.AppState, now time.Time) {
	var due []string
	for _, id := range pullProjects(st) {
		sync := st.ProjectPullsSync(id)
		if sync.Loading || now.Before(sync.RetryAt) || (!sync.FetchedAt.IsZero() && !sync.Stale) {
			continue
		}
		due = append(due, id)
	}
	if len(due) > 0 {
		listPulls(st, due, now, false, nil)
	}
}

// refreshPulls lists every project again, with one message at the end.
func refreshPulls(st *state.AppState, now time.Time) {
	projects := pullProjects(st)
	projects = slices.DeleteFunc(projects, func(id string) bool { return st.ProjectPullsSync(id).Loading })
	if len(projects) == 0 {
		return
	}
	listPulls(st, projects, now, true, func(failed map[string]error) {
		if why := pullsListProblem(st, failed); why != "" {
			st.PushToast(state.ToastError, "Some pull requests were not refreshed", why)
			return
		}
		st.PushToast(state.ToastSuccess, "Pull requests synced", "Updated from gh CLI")
	})
}

// pullsListProblem says which projects' lists failed and why. A project that
// isn't on GitHub has none, which is no failure.
func pullsListProblem(st *state.AppState, failed map[string]error) string {
	var out []string
	for _, pr := range st.Projects {
		if err := failed[pr.ID]; err != nil && !strings.Contains(err.Error(), "no GitHub repository") {
			out = append(out, pr.Name+": "+err.Error())
		}
	}
	return strings.Join(out, "\n")
}

func (p *Pages) renderPullListView(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	c := ui.Current()
	ps := &p.Pulls
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData)
	}, func(_, _ uint64) {
		loadMissingPulls(st, c.Now())
	})
	c.Post(func() { loadMissingPulls(st, c.Now()) })
	listState := ui.NewMemo(func() pullsListState {
		st.Track(state.DomainData)
		var ls pullsListState
		failed := make(map[string]error)
		for _, id := range pullProjects(st) {
			sync := st.ProjectPullsSync(id)
			ls.loading = ls.loading || (sync.Loading && sync.FetchedAt.IsZero())
			failed[id] = sync.Err
		}
		ls.problem = pullsListProblem(st, failed)
		return ls
	})
	filtered := ui.NewMemoFunc(func() []protocol.PullRequest {
		st.Track(state.DomainData)
		return filterPulls(st.Pulls, ps)
	}, nil)

	pageToolbar("pulls-toolbar", pal, func() {
		toolbarGroup(func() {
			pageSearch("pr-search", ps.Search, &ps.SearchEl, "Filter PRs by title, branch, repo...", 280)
			ghostActionButton("pr-refresh", "arrow.clockwise", "Refresh", func() {
				refreshPulls(st, c.Now())
			})
		})
		pageAction("pr-new-btn", "plus", "New PR", func() bool {
			return len(filtered.Get()) > 0
		}, func() {
			ps.NewModalOpen.Set(true)
		})
	})

	counts := ui.NewMemo(func() pullCounts {
		st.Track(state.DomainData)
		return countPulls(st.Pulls)
	})
	pageTabRow("pulls-tabs", pal, func() {
		for _, t := range []struct {
			key, label string
			tab        pullFilterTab
			count      func(pullCounts) int
		}{
			{"pr-tab-open", "Open", pullFilterOpen, func(c pullCounts) int { return c.open }},
			{"pr-tab-draft", "Draft", pullFilterDraft, func(c pullCounts) int { return c.draft }},
			{"pr-tab-merged", "Merged", pullFilterMerged, func(c pullCounts) int { return c.merged }},
			{"pr-tab-all", "All", pullFilterAll, func(c pullCounts) int { return c.all }},
		} {
			tab := t.tab
			getCount := t.count
			pageTab(pageTabSpec{
				Key: t.key, Group: "pulls", Label: t.label,
				Count:  func() string { return fmt.Sprintf("%d", getCount(counts.Get())) },
				Active: func() bool { return ps.FilterTab.Get() == tab },
				OnClick: func() {
					ps.FilterTab.Set(tab)
				},
			}, pal)
		}
	})

	ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
		type emptyKey struct {
			hasAny bool
			list   pullsListState
		}
		ui.DynamicOn(func() emptyKey {
			st.Track(state.DomainData)
			return emptyKey{len(st.Pulls) > 0, listState.Get()}
		}, func(k emptyKey) {
			hasAny := k.hasAny
			spec := theme.EmptyStateSpec{
				Icon:  "arrow.triangle.pull",
				Title: "No pull requests",
				Body:  "Pull requests for this project come from the local gh CLI. Refresh to sync them, or open one from a branch.",
				Action: func() {
					primaryActionButton("pr-empty-new", "plus", "New PR", func() {
						ps.NewModalOpen.Set(true)
					})
				},
				Hints: []theme.EmptyHint{
					{Keys: []string{"⌘", "K"}, Text: "Jump to a pull request by number or title"},
					{Keys: []string{"⌘", "N"}, Text: "Start a thread that opens a pull request"},
				},
			}
			if hasAny {
				spec.Title = "No pull requests here"
				spec.Body = "Nothing in this view matches. Try another tab or clear the filter."
				spec.Hints = nil
			}
			switch {
			case k.list.loading:
				spec.Title, spec.Body, spec.Hints = "Loading pull requests…", "The gh CLI is asked about each project.", nil
			case k.list.problem != "":
				spec.Title, spec.Body, spec.Hints = "Couldn't load all pull requests", k.list.problem, nil
			}
			theme.EmptyStateWith(spec)
		})
	}, func() {
		compact := listHeader("pr-list-hdr", "", func() string {
			return fmt.Sprintf("%d pull requests", len(filtered.Get()))
		}, nil, nil, func() {
			columnTitle("Repository / Branch", colWhere)
			columnTitle("Checks", colPriority)
			columnTitle("Changes", colDiff)
			columnTitle("Author", colAssignee)
			columnTitle("Updated", colDate)
		}, pal, 1070)

		pageList("pr-list-scroll", ps.ListScroll).Children(func() {
			ui.Dynamic(func() {
				p := pal.Get()
				list := filtered.Get()
				narrow := compact.Get()
				type prGroup struct {
					key   string
					title string
					dot   s.Color
					items []protocol.PullRequest
				}
				groupOrder := []struct {
					key   string
					title string
					dot   s.Color
				}{
					{"open", "Open", p.Tone(theme.ToneSuccess).Solid},
					{"draft", "Draft", p.TextFaint},
					{"merged", "Merged", p.Complete},
					{"closed", "Closed", p.Tone(theme.ToneDanger).Solid},
				}
				byGroup := make(map[string][]protocol.PullRequest, 4)
				for _, pr := range list {
					switch {
					case pr.State == protocol.PullStateMerged:
						byGroup["merged"] = append(byGroup["merged"], pr)
					case pr.State == protocol.PullStateClosed:
						byGroup["closed"] = append(byGroup["closed"], pr)
					case pr.Draft || pr.State == protocol.PullStateDraft:
						byGroup["draft"] = append(byGroup["draft"], pr)
					default:
						byGroup["open"] = append(byGroup["open"], pr)
					}
				}
				var groups []prGroup
				for _, g := range groupOrder {
					if items := byGroup[g.key]; len(items) > 0 {
						groups = append(groups, prGroup{key: g.key, title: g.title, dot: g.dot, items: items})
					}
				}
				for _, grp := range groups {
					g := grp
					ui.Column().Key("pr-grp-" + g.key).Style(s.Width(s.Fill)).Children(func() {
						groupLabel("pr-grp-hdr-"+g.key, g.title, len(g.items), g.dot)
						ui.Column().Key("pr-grp-rows-" + g.key).Style(s.Width(s.Fill)).Children(func() {
							for _, pr := range g.items {
								renderPullRow(st, ps, pr, pal, narrow)
							}
						})
					})
				}
			})
		})
	})
}

func renderPullRow(st *state.AppState, ps *pullsPageState, item protocol.PullRequest, pal *ui.Memo[theme.Palette], narrow bool) {
	row := theme.ListRow("pr-row-"+item.ID, theme.ListRowSpec{Height: recordHeight(narrow)}).Label(item.Title)
	row.OnClick(func() {
		ps.SelectedPullID.Set(item.ID)
		ps.DetailTab.Set(pullTabOverview)
		ps.SelectedFileIdx.Set(0)
		fetchPullDetailAndChecks(st, ps, item, false)
	})
	row.Children(func() {
		ui.DynamicOn(func() s.Color { return pullStateTone(pal.Get(), item).Solid }, func(c s.Color) {
			theme.Icon("arrow.triangle.pull", theme.IconRow, c)
		})
		code := fmt.Sprintf("#%d", item.Number)
		if !narrow {
			codeCell(code)
		}
		recordLines(narrow, func() {
			rowTitle(item.Title)
			if narrow {
				ui.Spacer()
				dateCell(item.UpdatedAt)
			}
		}, func() {
			if narrow {
				theme.Label(theme.Readout, code, s.Palette.TextMuted).Style(s.SingleLine(true), s.NoShrink(true))
			}
			if !narrow || len(item.Labels) > 0 {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true)).Children(func() {
					ui.DynamicOn(func() s.Color { return pal.Get().Info }, func(c s.Color) {
						hues := make([]s.Color, len(item.Labels))
						for i := range hues {
							hues[i] = c
						}
						dotChips(item.Labels, hues)
					})
				})
			}
			if narrow {
				recordMeta(item.RepoFullName + " · " + item.HeadBranch + " → " + item.BaseBranch)
				ui.Spacer()
			} else {
				ui.Spacer()
				// The head branch gives way first, so the target always shows.
				ui.Row().Style(s.Width(colWhere), s.Justify(s.End), s.Align(s.Center), s.Gap(theme.Space4), s.NoShrink(true)).Children(func() {
					recordMeta(item.RepoFullName + " · " + item.HeadBranch)
					theme.Small.Apply(ui.Text("→ "+item.BaseBranch)).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.NoShrink(true), s.MaxWidth(colWhere/2)).Tooltip(item.BaseBranch)
				})
			}
			if !narrow || len(item.Checks) > 0 {
				attrs := []s.Attr{s.Align(s.Center), s.Justify(s.End), s.Gap(theme.Space6), s.NoShrink(true)}
				if !narrow {
					attrs = append(attrs, s.Width(colPriority))
				}
				ui.Row().Style(attrs...).Children(func() {
					if len(item.Checks) == 0 {
						return
					}
					passed, failed := summarizeChecks(item.Checks)
					if failed > 0 {
						theme.TonalChip(theme.ToneDanger, fmt.Sprintf("%d failed", failed))
						return
					}
					ui.DynamicOn(func() s.Color { return pal.Get().Tone(theme.ToneSuccess).Solid }, func(c s.Color) {
						theme.Icon("checkmark", 12, c)
					})
					theme.Tabular(theme.Readout.Apply(ui.Textf("%d/%d", passed, len(item.Checks)))).Style(s.TextColor(func() s.Color { return pal.Get().TextSecondary }))
				})
			}
			if !narrow || item.Additions > 0 || item.Deletions > 0 {
				attrs := []s.Attr{s.Justify(s.End), s.NoShrink(true)}
				if !narrow {
					attrs = append(attrs, s.Width(colDiff))
				}
				ui.Row().Style(attrs...).Children(func() {
					if item.Additions > 0 || item.Deletions > 0 {
						diffStat(item.Additions, item.Deletions)
					}
				})
			}
			author := ""
			if item.Author != "" {
				author = "@" + item.Author
			}
			if narrow {
				if author != "" {
					recordMeta(author).Style(s.MaxWidth(colAssignee))
				}
			} else {
				cell(theme.Small, author, s.Palette.TextMuted, colAssignee)
				dateCell(item.UpdatedAt)
			}
		})
	})
}

func (p *Pages) renderPullDetailView(st *state.AppState, prID string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Pulls
	findPR := func() *protocol.PullRequest {
		for i := range st.Pulls {
			if st.Pulls[i].ID == prID {
				return &st.Pulls[i]
			}
		}
		return nil
	}
	pr := findPR()
	if pr == nil {
		return
	}

	// Bar: back, state, number and branches; Chat with Nova on the right.
	pageToolbar("pr-detail-toolbar", pal, func() {
		toolbarGroup(func() {
			theme.Button("pr-det-back", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "chevron.left", Tooltip: "Back to Pull requests"}).OnClick(func() {
				ps.SelectedPullID.Set("")
				if st.ActiveRoute().Kind == state.RoutePullDetail {
					st.Navigate(state.Route{Kind: state.RoutePulls})
				}
			})
			ui.Dynamic(func() {
				st.Track(state.DomainData)
				cp := pal.Get()
				cur := findPR()
				if cur == nil {
					return
				}
				theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: pullStateTone(cp, *cur).Solid, Icon: "arrow.triangle.pull", Label: pullStateLabel(*cur)})
				theme.Tabular(theme.Mono.Apply(ui.Textf("#%d", cur.Number))).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
				theme.Mono.Apply(ui.Text(cur.HeadBranch+" → "+cur.BaseBranch)).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1))
			})
		})
		ui.DynamicOn(ps.ChatPanelOpen.Get, func(open bool) {
			theme.Button("pr-chat-nova", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "sparkles", Label: "Chat with Nova", Active: open}).OnClick(func() {
				ps.ChatPanelOpen.Set(!ps.ChatPanelOpen.Peek())
			})
		})
	})
	pageTabRow("pr-detail-tabs", pal, func() {
		pageTab(pageTabSpec{
			Key: "pr-sub-overview", Group: "pr-detail", Icon: "doc.text", Label: "Overview",
			Active:  func() bool { return ps.DetailTab.Get() == pullTabOverview },
			OnClick: func() { ps.DetailTab.Set(pullTabOverview) },
		}, pal)
		pageTab(pageTabSpec{
			Key: "pr-sub-guide", Group: "pr-detail", Icon: "sparkles", Label: "Guide",
			Active:  func() bool { return ps.DetailTab.Get() == pullTabGuide },
			OnClick: func() { ps.DetailTab.Set(pullTabGuide) },
		}, pal)
		diffCount := func() string {
			st.Track(state.DomainData)
			_ = ps.diffRev.Get()
			cur := findPR()
			n := len(ps.DiffFiles[prID])
			if cur != nil {
				n = max(cur.ChangedFiles, n)
			}
			return fmt.Sprintf("%d", n)
		}
		pageTab(pageTabSpec{
			Key: "pr-sub-diff", Group: "pr-detail", Icon: "rectangle.split.2x1", Label: "Diff",
			NameFn: func() string { return "Diff (" + diffCount() + ")" },
			Count:  diffCount,
			Active: func() bool { return ps.DetailTab.Get() == pullTabDiff },
			OnClick: func() {
				ps.DetailTab.Set(pullTabDiff)
				if cur := findPR(); cur != nil {
					fetchPullDiff(st, ps, *cur, false)
				}
			},
		}, pal)
	})

	ui.Row().Key("pr-detail-body").Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip)).Children(func() {
		ui.Column().Key("pr-detail-main").Style(s.Grow(1), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
			ui.DynamicOn(ps.DetailTab.Get, func(tab pullDetailTab) {
				switch tab {
				case pullTabGuide:
					p.renderPullGuideTab(st, prID, pal)
				case pullTabDiff:
					p.renderPullDiffTab(st, prID, pal)
				default:
					p.renderPullOverviewTab(st, prID, pal)
				}
			})
		})

		ui.Show(ps.ChatPanelOpen.Get, func() {
			theme.VerticalDivider()
			renderPullChatWithNovaPanel(st, ps, prID, pal)
		})
	})
}

func (p *Pages) renderPullOverviewTab(st *state.AppState, prID string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Pulls
	findPR := func() *protocol.PullRequest {
		for i := range st.Pulls {
			if st.Pulls[i].ID == prID {
				return &st.Pulls[i]
			}
		}
		return nil
	}

	ui.ScrollView().Key("pr-overview-scroll").
		TrackScroll(ps.DetailScroll).
		Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space20, theme.Space24, theme.Space32, theme.Space24), s.Align(s.Center)).
		Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingWidth), s.Gap(theme.Space24)).Children(func() {
				theme.Heading.Apply(ui.Text(func() string {
					st.Track(state.DomainData)
					if pr := findPR(); pr != nil {
						return pr.Title
					}
					return ""
				})).Style(s.TextColor(s.Palette.Text), s.LineHeight(1.3), s.Width(s.Fill))

				ui.Dynamic(func() {
					st.Track(state.DomainData)
					if pr := findPR(); pr != nil && (pr.State == protocol.PullStateOpen || pr.State == protocol.PullStateDraft) {
						prcontrols.Render(st, "pr-auto-"+prID, pr.LinkedThreadID, *pr)
					}
				})

				// Properties
				ui.Dynamic(func() {
					st.Track(state.DomainData)
					cp := pal.Get()
					pr := findPR()
					if pr == nil {
						return
					}
					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						propRow("Repository", func() {
							theme.Mono.Apply(ui.Text(pr.RepoFullName)).Style(s.TextColor(cp.TextSecondary))
						})
						propRow("Branch", func() {
							theme.Mono.Apply(ui.Text(pr.HeadBranch + " → " + pr.BaseBranch)).Style(s.TextColor(cp.TextSecondary))
						})
						if pr.Author != "" {
							propRow("Author", func() {
								theme.Body.Apply(ui.Text("@" + pr.Author)).Style(s.TextColor(cp.TextSecondary))
							})
						}
						if len(pr.Reviewers) > 0 {
							propRow("Reviewers", func() {
								for _, rev := range pr.Reviewers {
									theme.NeutralChip("@" + rev)
								}
							})
						}
						if pr.Mergeable != "" {
							propRow("Mergeable", func() {
								theme.Body.Apply(ui.Text(pr.Mergeable)).Style(s.TextColor(cp.TextSecondary))
							})
						}
						propRow("Changes", func() {
							diffStat(pr.Additions, pr.Deletions)
							theme.Tabular(theme.Small.Apply(ui.Textf("in %d files", pr.ChangedFiles))).Style(s.TextColor(s.Palette.TextMuted))
						})
						if len(pr.Labels) > 0 {
							propRow("Labels", func() {
								for _, lb := range pr.Labels {
									theme.DotChip(cp.Info, lb)
								}
							})
						}
					})
				})

				// Description
				detailSection("pr-desc-card", "Description", -1, nil, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainData)
						pr := findPR()
						if pr == nil || strings.TrimSpace(pr.Body) == "" {
							theme.Body.Apply(ui.Text("No pull request description provided.")).Style(s.TextColor(func() s.Color { return pal.Get().TextFaint }))
						} else {
							markdown.View(pr.Body, &p.MarkdownOpts).Key("pr-body-md-" + pr.ID).Style(s.Width(s.Fill))
						}
					})
				})

				ui.DynamicOn(func() protocol.ArtifactListParams {
					st.Track(state.DomainData)
					if pr := findPR(); pr != nil {
						if pr.ProjectID != "" {
							return protocol.ArtifactListParams{ProjectID: pr.ProjectID, PRNumber: pr.Number, PRURL: pr.URL}
						}
						return protocol.ArtifactListParams{ThreadID: pr.LinkedThreadID, PRNumber: pr.Number, PRURL: pr.URL}
					}
					return protocol.ArtifactListParams{}
				}, func(q protocol.ArtifactListParams) {
					if q.PRNumber > 0 && (q.ThreadID != "" || q.ProjectID != "") {
						artifacts.Section(st, "pr-artifacts-"+prID, q)
					}
				})

				// CI checks
				detailSection("pr-checks-card", "CI Checks", -1, nil, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainData)
						cp := pal.Get()
						pr := findPR()
						if pr == nil || len(pr.Checks) == 0 {
							theme.Small.Apply(ui.Text("No CI checks reported for this pull request.")).Style(s.TextColor(cp.TextFaint))
							return
						}
						el := theme.CardSurface(ui.Column(), cp).Style(s.Width(s.Fill)).Children(func() {
							for i, chk := range pr.Checks {
								tone, icon := checkTone(chk)
								ui.Row().Key(fmt.Sprintf("pr-chk-%d", i)).
									Style(s.Width(s.Fill), s.Height(theme.RowHeightPage), s.Padding(0, theme.Space12), s.Align(s.Center), s.Gap(theme.Space8)).
									Children(func() {
										theme.Icon(icon, theme.IconControl, cp.Tone(tone).Solid)
										theme.Body.Apply(ui.Text(chk.Name)).Style(s.TextColor(s.Palette.Text), s.SingleLine(true), s.Grow(1))
										statusText := chk.Conclusion
										if statusText == "" {
											statusText = chk.Status
										}
										if tone == theme.ToneDanger {
											theme.TonalChip(tone, statusText)
										} else {
											theme.Small.Apply(ui.Text(statusText)).Style(s.TextColor(s.Palette.TextMuted))
										}
									})
							}
						})
						el.Dividers(s.Rule{Width: theme.HairlineWidth, Color: cp.Hairline})
					})
				})

				// MergeControls card (Merge / Draft / Ready / Close / Reopen)
				detailSection("pr-merge-controls", "Merge & Lifecycle Controls", -1, nil, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainData)
						cp := pal.Get()
						pr := findPR()
						if pr == nil {
							return
						}
						busy := ps.sending.Has("pr-" + prID)
						repoPath := repoPathForPull(st, pr)
						if repoPath == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
							theme.Small.Apply(ui.Text(pullRepoMissing)).Style(s.TextColor(cp.TextMuted))
							return
						}
						ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(theme.Space8), s.Align(s.Center)).Children(func() {
							if pr.State == protocol.PullStateOpen || pr.State == protocol.PullStateDraft {
								num := pr.Number
								isDraft := pr.Draft
								primaryActionButton("pr-ctrl-merge", "checkmark", "Squash & Merge", func() {
									ps.sending.Run(st, "pr-"+prID, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodPRMerge, protocol.PRMergeParams{
											RepoPath: repoPath,
											Number:   num,
											Method:   "squash",
										}, nil)
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, "Merge failed", err.Error())
											return
										}
										if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
											st.Pulls[idx].State = protocol.PullStateMerged
											st.Pulls[idx].Draft = false
											st.Pulls[idx].UpdatedAt = time.Now()
											st.Touch(state.DomainData)
										}
										st.PushToast(state.ToastSuccess, "Pull request merged", fmt.Sprintf("#%d merged", num))
									})
								}).Disabled(busy)
								if isDraft {
									subtleActionButton("pr-ctrl-ready", "checkmark", "Mark Ready for Review", false, func() {
										var updated protocol.PullRequest
										ps.sending.Run(st, "pr-"+prID, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
												RepoPath: repoPath,
												Number:   num,
												Action:   "ready",
											}, &updated)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Action failed", err.Error())
												return
											}
											if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
												if updated.ID != "" {
													mergePullUpdate(&st.Pulls[idx], updated)
												} else {
													st.Pulls[idx].Draft = false
													st.Pulls[idx].State = protocol.PullStateOpen
												}
												st.Touch(state.DomainData)
											}
										})
									}).Disabled(busy)
								} else {
									subtleActionButton("pr-ctrl-draft", "doc.text", "Convert to Draft", false, func() {
										var updated protocol.PullRequest
										ps.sending.Run(st, "pr-"+prID, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
												RepoPath: repoPath,
												Number:   num,
												Action:   "draft",
											}, &updated)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Action failed", err.Error())
												return
											}
											if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
												if updated.ID != "" {
													mergePullUpdate(&st.Pulls[idx], updated)
												} else {
													st.Pulls[idx].Draft = true
													st.Pulls[idx].State = protocol.PullStateDraft
												}
												st.Touch(state.DomainData)
											}
										})
									}).Disabled(busy)
								}
								subtleActionButton("pr-ctrl-close", "xmark", "Close PR", true, func() {
									var updated protocol.PullRequest
									ps.sending.Run(st, "pr-"+prID, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
											RepoPath: repoPath,
											Number:   num,
											Action:   "close",
										}, &updated)
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, "Close failed", err.Error())
											return
										}
										if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
											if updated.ID != "" {
												mergePullUpdate(&st.Pulls[idx], updated)
											} else {
												st.Pulls[idx].State = protocol.PullStateClosed
											}
											st.Touch(state.DomainData)
										}
									})
								}).Disabled(busy)
							} else if pr.State == protocol.PullStateClosed {
								num := pr.Number
								primaryActionButton("pr-ctrl-reopen", "arrow.clockwise", "Reopen PR", func() {
									var updated protocol.PullRequest
									ps.sending.Run(st, "pr-"+prID, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
											RepoPath: repoPath,
											Number:   num,
											Action:   "reopen",
										}, &updated)
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, "Reopen failed", err.Error())
											return
										}
										if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
											if updated.ID != "" {
												mergePullUpdate(&st.Pulls[idx], updated)
											} else {
												st.Pulls[idx].State = protocol.PullStateOpen
											}
											st.Touch(state.DomainData)
										}
									})
								}).Disabled(busy)
							} else {
								theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: cp.Complete, Icon: "checkmark", Label: "Merged"})
							}
						})
					})
				})

				// PR Comments card (wired to pr.comments & pr.comment with RepoPath)
				detailSection("pr-comments-card", "Comments", -1, nil, func() {
					ui.Dynamic(func() {
						_ = ps.commentsRev.Get()
						comments := ps.Comments[prID]
						if why := ps.detailProblem[prID]; why != "" {
							theme.Small.Apply(ui.Text("Couldn't load everything about this pull request: "+why)).Style(s.TextColor(func() s.Color { return pal.Get().DangerInk }), s.Width(s.Fill))
						}
						if len(comments) == 0 && ps.detailProblem[prID] == "" {
							theme.Small.Apply(ui.Text("No comments yet.")).Style(s.TextColor(func() s.Color { return pal.Get().TextFaint }))
						} else {
							for _, cm := range comments {
								commentCard("pr-cm-"+cm.ID, nonEmpty(cm.Author, "reviewer")+commentPlace(cm), cm.CreatedAt, func() {
									markdown.View(cm.Body, &p.MarkdownOpts).Key("pr-cm-md-" + cm.ID).Style(s.Width(s.Fill))
								})
							}
						}
					})
					prCur := findPR()
					prNum := 0
					if prCur != nil {
						prNum = prCur.Number
					}
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
						theme.Field(ps.Drafts(prID).Comment, theme.FieldSpec{}).
							Placeholder("Add a comment on #" + fmt.Sprintf("%d", prNum) + "...").
							Key("pr-cm-draft").
							Style(s.Grow(1))
						subtleActionButton("pr-cm-post", "checkmark", "Comment", false, func() {
							body := strings.TrimSpace(ps.Drafts(prID).Comment.Peek())
							if body == "" {
								return
							}
							cur := findPR()
							if cur == nil {
								return
							}
							num := cur.Number
							rp, ok := pullRepo(st, cur)
							if !ok {
								return
							}
							var created protocol.PullComment
							ps.sending.Run(st, "comment-"+prID, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodPRComment, protocol.PRCommentParams{
									RepoPath: rp,
									Number:   num,
									Body:     body,
								}, &created)
							}, func(err error) {
								if err != nil {
									st.PushToast(state.ToastError, "Comment failed", err.Error())
									return
								}
								if created.ID == "" {
									created = protocol.PullComment{
										ID:        nextLocalID("prc"),
										Author:    nonEmpty(st.Preferences.UserName, "local"),
										Body:      body,
										CreatedAt: time.Now(),
										UpdatedAt: time.Now(),
									}
								}
								ps.Comments[prID] = append(ps.Comments[prID], created)
								ps.commentsRev.Set(ps.commentsRev.Peek() + 1)
								clearSent(ps.Drafts(prID).Comment, body)
								st.PushToast(state.ToastSuccess, "Comment posted", fmt.Sprintf("#%d", num))
							})
						}).Disabled(ps.sending.Has("comment-" + prID))
					})
				})
			})
		})
}

func (p *Pages) renderPullGuideTab(st *state.AppState, prID string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Pulls
	findPR := func() *protocol.PullRequest {
		for i := range st.Pulls {
			if st.Pulls[i].ID == prID {
				return &st.Pulls[i]
			}
		}
		return nil
	}
	pr := findPR()
	if pr == nil {
		return
	}
	guide := strings.TrimSpace(pr.GuideSummary)
	if guide == "" {
		guide = fmt.Sprintf(
			"## Walkthrough Guide for #%d\n\n"+
				"- **Branch:** `%s` → `%s`\n"+
				"- **Change footprint:** `+%d` / `-%d` across `%d` file(s)\n"+
				"- **Checks:** %d reported\n\n"+
				"### Review Checklist\n"+
				"1. Inspect the modified files in the **Diff** tab and check off each file as viewed.\n"+
				"2. Verify CI checks pass in **Overview**.\n"+
				"3. Use **Chat with Nova** to ask for targeted edge-case or regression analysis.",
			pr.Number, pr.HeadBranch, pr.BaseBranch, pr.Additions, pr.Deletions, pr.ChangedFiles, len(pr.Checks),
		)
	}

	ui.ScrollView().Key("pr-guide-scroll").
		TrackScroll(ps.DetailScroll).
		Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space20, theme.Space24, theme.Space32, theme.Space24), s.Align(s.Center)).
		Children(func() {
			cardBox("pr-guide-card").Style(s.MaxWidth(theme.ReadingWidth)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
					theme.Icon("sparkles", theme.IconRow, s.Palette.TextMuted)
					theme.Title.Apply(ui.Text("Structured PR Walkthrough")).Style(s.TextColor(func() s.Color { return pal.Get().Text }))
				})
				markdown.View(guide, &p.MarkdownOpts).Key("pr-guide-md-" + pr.ID).Style(s.Width(s.Fill))
			})
		})
}

func (p *Pages) renderPullDiffTab(st *state.AppState, prID string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Pulls
	ensurePullsMaps(ps)
	findPR := func() *protocol.PullRequest {
		for i := range st.Pulls {
			if st.Pulls[i].ID == prID {
				return &st.Pulls[i]
			}
		}
		return nil
	}
	pr := findPR()
	if pr == nil {
		return
	}
	if !ps.DiffFetched[prID] && !ps.DiffLoading[prID] {
		ui.Current().Post(func() {
			if cur := findPR(); cur != nil {
				fetchPullDiff(st, ps, *cur, false)
			}
		})
	}

	ui.Show(func() bool {
		_ = ps.diffRev.Get()
		return len(ps.DiffFiles[prID]) == 0
	}, func() {
		ui.Column().Key("pr-diff-empty").Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space12, theme.Space16), s.Gap(theme.Space8)).Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Changed Files", Trailing: func() {
				ghostActionButton("pr-diff-refresh-empty", "arrow.clockwise", "Refresh Diff", func() {
					if cur := findPR(); cur != nil {
						fetchPullDiff(st, ps, *cur, true)
					}
				})
			}})
			ui.Dynamic(func() {
				_ = ps.diffRev.Get()
				switch {
				case ps.DiffLoading[prID]:
					theme.EmptyState("rectangle.split.2x1", "Loading pull request diff...", "Fetching real patch from gh CLI.", nil)
				case ps.DiffError[prID] != "":
					theme.EmptyState("exclamationmark.triangle", "Unable to load PR diff", ps.DiffError[prID], func() {
						primaryActionButton("pr-diff-retry", "arrow.clockwise", "Retry", func() {
							if cur := findPR(); cur != nil {
								fetchPullDiff(st, ps, *cur, true)
							}
						})
					})
				default:
					theme.EmptyState("rectangle.split.2x1", "No changed files", "No diff files were returned for this pull request.", func() {
						primaryActionButton("pr-diff-reload", "arrow.clockwise", "Refresh Diff", func() {
							if cur := findPR(); cur != nil {
								fetchPullDiff(st, ps, *cur, true)
							}
						})
					})
				}
			})
		})
	}, func() {
		type diffKey struct {
			rev    uint64
			idx    int
			layout int
		}
		currentFile := func() (protocol.PullDiffFile, int, []protocol.PullDiffFile) {
			_ = ps.diffRev.Get()
			files := ps.DiffFiles[prID]
			if len(files) == 0 {
				return protocol.PullDiffFile{}, 0, nil
			}
			idx := ps.SelectedFileIdx.Get()
			if idx < 0 || idx >= len(files) {
				idx = 0
			}
			return files[idx], idx, files
		}

		ui.Row().Key("pr-diff-layout").Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip)).Children(func() {
			// Left file list with per-file Viewed checkboxes
			ui.Column().Key("pr-diff-files").
				Style(s.Width(272), s.Height(s.Fill), s.Background(func() s.Color { return pal.Get().Panel }), s.Padding(theme.Space8), s.Gap(theme.Space6), s.NoShrink(true)).
				Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space6), s.Padding(0, 0, 0, theme.Space4)).Children(func() {
						theme.Segmented(ps.DiffLayout, "Split", "Unified").Key("pr-diff-mode").Label("Diff view layout")
						theme.Button("pr-diff-refresh", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "arrow.clockwise", Tooltip: "Refresh diff"}).OnClick(func() {
							if cur := findPR(); cur != nil {
								fetchPullDiff(st, ps, *cur, true)
							}
						})
					})

					theme.SectionLabel(theme.SectionLabelSpec{Title: "Changed Files"})
					ui.ScrollView().Key("pr-diff-files-scroll").Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
						ui.Dynamic(func() {
							_ = ps.diffRev.Get()
							files := ps.DiffFiles[prID]
							selIdx := ps.SelectedFileIdx.Get()
							if selIdx < 0 || selIdx >= len(files) {
								selIdx = 0
							}
							for i := range files {
								idx := i
								f := files[idx]
								isSel := func() bool { return ps.SelectedFileIdx.Get() == idx }
								row := ui.Row().Key(fmt.Sprintf("pr-df-%d", idx)).
									Style(
										s.Width(s.Fill), s.Padding(0, theme.Space8), s.Align(s.Center), s.Gap(theme.Space8),
										s.Height(theme.RowHeight), s.Radius(theme.RowRadius), theme.RowFade,
										s.Dynamic(func() s.Attr {
											cp := pal.Get()
											if isSel() {
												return s.Background(cp.Active)
											}
											return s.Of(s.Background(s.Transparent), s.Hover(s.Background(cp.Hover)))
										}),
									)
								row.Children(func() {
									renderCheckToggle(fmt.Sprintf("pr-df-viewed-%d", idx), func() bool {
										_ = ps.diffRev.Get()
										fl := ps.DiffFiles[prID]
										return idx < len(fl) && fl[idx].Viewed
									}, func() {
										if fl := ps.DiffFiles[prID]; idx < len(fl) {
											togglePullFileViewed(st, ps, prID, fl[idx].Path)
										}
									}, pal)
									selBtn := ui.ButtonBase().Key(fmt.Sprintf("pr-df-sel-%d", idx)).
										Style(s.Grow(1), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space6), s.Cursor(s.CursorPointer)).
										Label(f.Path)
									selBtn.OnClick(func() {
										ps.SelectedFileIdx.Set(idx)
									})
									selBtn.Children(func() {
										theme.Small.Apply(ui.Text(f.Path)).Style(
											s.TextColor(func() s.Color {
												cp := pal.Get()
												if isSel() {
													return cp.Text
												}
												return cp.TextSecondary
											}),
											s.SingleLine(true), s.Shrink(1),
										)
										diffStat(f.Additions, f.Deletions)
									})
								})
							}
						})
					})
				})

			theme.VerticalDivider()

			// Right DiffView + Review Comment Composer (persistent composer!)
			ui.Column().Key("pr-diff-viewer-col").Style(s.Grow(1), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Height(theme.RowHeightPage), s.Padding(0, theme.Space16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Background(func() s.Color { return pal.Get().Panel }), s.NoShrink(true)).Children(func() {
					theme.Mono.Apply(ui.Text(func() string {
						cur, _, _ := currentFile()
						return cur.Path
					})).Style(s.TextColor(s.Palette.Text), s.SingleLine(true), s.Shrink(1))
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true)).Children(func() {
						ui.Dynamic(func() {
							cur, _, _ := currentFile()
							if cur.Path != "" {
								diffStat(cur.Additions, cur.Deletions)
							}
						})
						renderCheckToggle("pr-cur-viewed", func() bool {
							cur, _, _ := currentFile()
							return cur.Viewed
						}, func() {
							if cur, _, _ := currentFile(); cur.Path != "" {
								togglePullFileViewed(st, ps, prID, cur.Path)
							}
						}, pal)
						theme.Small.Apply(ui.Text("Viewed")).Style(s.TextColor(s.Palette.TextMuted))
					})
				})
				theme.Divider()

				ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip)).Children(func() {
					ui.DynamicOn(func() diffKey {
						return diffKey{
							rev:    ps.diffRev.Get(),
							idx:    ps.SelectedFileIdx.Get(),
							layout: ps.DiffLayout.Get(),
						}
					}, func(k diffKey) {
						files := ps.DiffFiles[prID]
						if len(files) == 0 {
							return
						}
						idx := k.idx
						if idx < 0 || idx >= len(files) {
							idx = 0
						}
						cur := files[idx]
						// A DiffState per mount: DynamicOn makes this view before
						// the old one's cleanup clears the DiffState it was given.
						d := &editor.DiffState{
							Old:        editor.NewBuffer(cur.OldContent),
							New:        editor.NewBuffer(cur.NewContent),
							Font:       editor.Font{Family: "monospace", Size: max(st.Preferences.CodeFontSize, 12)},
							LineHeight: 1.45,
							Wrap:       true,
						}
						if lang := editor.LanguageFor(cur.Path); lang != nil {
							d.Old.SetLanguage(lang)
							d.New.SetLanguage(lang)
						}
						if cur.Patch != "" {
							parsed, err := diffpatch.Parse(cur.Patch)
							if err != nil || len(parsed) == 0 {
								wrapped := fmt.Sprintf("--- a/%s\n+++ b/%s\n%s", cur.Path, cur.Path, cur.Patch)
								parsed, err = diffpatch.Parse(wrapped)
							}
							if err == nil && len(parsed) > 0 {
								if cur.OldContent != "" || cur.NewContent != "" {
									_ = d.SetPatchFiles(parsed[0], cur.OldContent, cur.NewContent)
								} else {
									d.SetPatch(parsed[0])
								}
							} else if cur.OldContent == "" && cur.NewContent == "" {
								d.New = editor.NewBuffer(cur.Patch)
							}
						}
						if k.layout == 1 {
							d.Layout = editor.DiffUnified
						} else {
							d.Layout = editor.DiffSplit
						}
						editor.DiffView(d).Key("pr-diff-view-"+prID).Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill))
					})
				})

				theme.Divider()
				// Review comment composer
				ui.Column().Key("pr-review-composer").Style(s.Width(s.Fill), s.Padding(theme.Space12, theme.Space16), s.Gap(theme.Space8), s.Background(func() s.Color { return pal.Get().Panel }), s.NoShrink(true)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						theme.Caption.Apply(ui.Text("Review & Comment")).Style(s.TextColor(s.Palette.TextMuted))
						theme.Segmented(ps.Drafts(prID).Event, "Comment", "Approve", "Request Changes").Key("pr-rev-event").Label("Review action")
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
						theme.Field(ps.Drafts(prID).Review, theme.FieldSpec{}).
							Placeholder(func() string {
								cur, _, _ := currentFile()
								return "Leave a review comment on " + cur.Path + "..."
							}).
							Key("pr-rev-draft").
							Style(s.Grow(1))
						primaryActionButton("pr-rev-submit", "checkmark", "Submit Review", func() {
							body := strings.TrimSpace(ps.Drafts(prID).Review.Peek())
							events := []string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}
							ev := events[ps.Drafts(prID).Event.Peek()]
							if body == "" && ev == "COMMENT" {
								return
							}
							curPR := findPR()
							if curPR == nil {
								return
							}
							num := curPR.Number
							rp, ok := pullRepo(st, curPR)
							if !ok {
								return
							}
							files := ps.DiffFiles[prID]
							idx := ps.SelectedFileIdx.Peek()
							filePath := ""
							if idx >= 0 && idx < len(files) {
								filePath = files[idx].Path
							}
							if ev == "COMMENT" {
								var created protocol.PullComment
								ps.sending.Run(st, "review-"+prID, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodPRComment, protocol.PRCommentParams{
										RepoPath: rp,
										Number:   num,
										Body:     body,
										Path:     filePath,
									}, &created)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Comment failed", err.Error())
										return
									}
									if created.ID == "" {
										created = protocol.PullComment{
											ID:        nextLocalID("prc"),
											Author:    nonEmpty(st.Preferences.UserName, "local"),
											Body:      body,
											Path:      filePath,
											CreatedAt: time.Now(),
											UpdatedAt: time.Now(),
										}
									}
									ps.Comments[prID] = append(ps.Comments[prID], created)
									ps.commentsRev.Set(ps.commentsRev.Peek() + 1)
									clearSent(ps.Drafts(prID).Review, body)
									st.PushToast(state.ToastSuccess, "Comment posted", fmt.Sprintf("%s on #%d", filePath, num))
								})
								return
							}
							var rev protocol.PullReview
							ps.sending.Run(st, "review-"+prID, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodPRReview, protocol.PRReviewParams{
									RepoPath: rp,
									Number:   num,
									Event:    ev,
									Body:     body,
								}, &rev)
							}, func(err error) {
								if err != nil {
									st.PushToast(state.ToastError, "Review failed", err.Error())
									return
								}
								if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 && rev.ID != "" {
									st.Pulls[idx].Reviews = append(st.Pulls[idx].Reviews, rev)
									st.Touch(state.DomainData)
								}
								clearSent(ps.Drafts(prID).Review, body)
								ps.Drafts(prID).Event.Set(0)
								st.PushToast(state.ToastSuccess, "Review submitted", fmt.Sprintf("%s on #%d", ev, num))
							})
						}).Disabled(ps.sending.Has("review-" + prID))
					})
				})
			})
		})
	})
}

// togglePullFileViewed marks a file as viewed or not, and back if the hub
// refuses.
func togglePullFileViewed(st *state.AppState, ps *pullsPageState, prID, path string) {
	find := func() *protocol.PullDiffFile {
		files := ps.DiffFiles[prID]
		if i := slices.IndexFunc(files, func(f protocol.PullDiffFile) bool { return f.Path == path }); i >= 0 {
			return &files[i]
		}
		return nil
	}
	file := find()
	if file == nil {
		return
	}
	viewed := !file.Viewed
	file.Viewed = viewed
	ps.diffRev.Set(ps.diffRev.Peek() + 1)
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPRMarkViewed, protocol.PRMarkViewedParams{PullID: prID, Path: path, Viewed: viewed}, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if file := find(); file != nil {
			back(&file.Viewed, viewed, !viewed)
			ps.diffRev.Set(ps.diffRev.Peek() + 1)
		}
		st.PushToast(state.ToastError, "File not marked", err.Error())
	})
}

func renderPullChatWithNovaPanel(st *state.AppState, ps *pullsPageState, prID string, pal *ui.Memo[theme.Palette]) {
	findPR := func() *protocol.PullRequest {
		for i := range st.Pulls {
			if st.Pulls[i].ID == prID {
				return &st.Pulls[i]
			}
		}
		return nil
	}
	pr := findPR()
	if pr == nil {
		return
	}
	ui.Column().Key("pr-nova-panel").
		Style(s.Width(340), s.Height(s.Fill), s.Background(func() s.Color { return pal.Get().Panel }), s.Padding(theme.Space12, theme.Space16), s.Gap(theme.Space12), s.NoShrink(true)).
		Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
					theme.Icon("sparkles", theme.IconRow, s.Palette.TextMuted)
					theme.Title.Apply(ui.Text("Chat with Nova")).Style(s.TextColor(s.Palette.Text))
				})
				theme.Button("pr-nova-close", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "xmark", Tooltip: "Close panel"}).OnClick(func() {
					ps.ChatPanelOpen.Set(false)
				})
			})
			ui.Text(func() string {
				st.Track(state.DomainData)
				cur := findPR()
				if cur == nil {
					return ""
				}
				return fmt.Sprintf("Context attached: #%d %s (%s → %s)", cur.Number, cur.Title, cur.HeadBranch, cur.BaseBranch)
			}).Style(s.FontSize(theme.Small.Spec().Size), s.TextColor(s.Palette.TextMuted))

			ui.Show(func() bool {
				st.Track(state.DomainData)
				cur := findPR()
				return cur != nil && cur.LinkedThreadID != ""
			}, func() {
				subtleActionButton("pr-open-linked-thread", "bubble.left.and.bubble.right", "Open Linked Thread", false, func() {
					if cur := findPR(); cur != nil && cur.LinkedThreadID != "" {
						st.OpenOrFocusThread(cur.LinkedThreadID)
					}
				})
			})

			ui.TextArea(ps.Drafts(prID).Chat).
				Placeholder("Ask Nova to review diffs, explain changes, or fix failing checks...").
				Key("pr-nova-prompt").
				Style(s.Width(s.Fill), s.Height(110))

			primaryActionButton("pr-nova-launch", "sparkles", "Open in Thread", func() {
				cur := findPR()
				if cur == nil {
					return
				}
				written := strings.TrimSpace(ps.Drafts(prID).Chat.Peek())
				prompt := written
				if prompt == "" {
					prompt = fmt.Sprintf("Review PR #%d: %s", cur.Number, cur.Title)
				}
				params := thread.NewThreadParams(st, protocol.ThreadCreateParams{
					ProjectID:     cur.ProjectID,
					Title:         fmt.Sprintf("PR #%d: %s", cur.Number, cur.Title),
					BaseBranch:    cur.BaseBranch,
					InitialPrompt: prompt,
					Pull:          &protocol.PullHead{Repo: cur.RepoFullName, Number: cur.Number, Branch: cur.HeadBranch, Fork: cur.Fork},
				}, thread.ProjectGit{})
				var created protocol.Thread
				hub, epoch := st.PinHub(), st.HubEpoch()
				ps.sending.Run(st, "thread-"+prID, func(ctx context.Context) error {
					var err error
					created, err = hub.CreateThread(ctx, params)
					return err
				}, func(err error) {
					if epoch != st.HubEpoch() {
						return
					}
					if err != nil {
						st.PushToast(state.ToastError, "Failed to start thread", err.Error())
						return
					}
					if created.ID == "" {
						st.PushToast(state.ToastError, "Failed to start thread", "daemon returned empty thread ID")
						return
					}
					st.UpsertThread(created)
					if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 && st.Pulls[idx].LinkedThreadID == "" {
						// A thread that made the pull request stays its own.
						st.Pulls[idx].LinkedThreadID = created.ID
						st.Touch(state.DomainData)
					}
					clearSent(ps.Drafts(prID).Chat, written)
					st.OpenOrFocusThread(created.ID)
				})
			}).Disabled(ps.sending.Has("thread-" + prID))
		})
}

// noPullsFrom says why no pull request can be opened from a project, or "".
func noPullsFrom(st *state.AppState, pr protocol.Project) string {
	switch {
	case st.IsRemoteHost(pr.HostID):
		return "on another machine"
	case pr.RootPath == "":
		return "has no folder"
	}
	return ""
}

// chooseNewPullProject takes the base branch of a project, but not over one
// that was typed.
func (ps *pullsPageState) chooseNewPullProject(st *state.AppState, id string) {
	ps.NewProject.Set(id)
	base := "main"
	if i := slices.IndexFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == id }); i >= 0 {
		base = nonEmpty(st.Projects[i].DefaultBranch, base)
	}
	if cur := strings.TrimSpace(ps.NewBase.Peek()); cur == "" || cur == nonEmpty(ps.autoBase, "main") {
		ps.NewBase.Set(base)
	}
	ps.autoBase = base
}

func renderNewPRModal(st *state.AppState, ps *pullsPageState, pal *ui.Memo[theme.Palette]) {
	can := func(pr protocol.Project) bool { return noPullsFrom(st, pr) == "" }
	projectOfNew(st, ps.NewModalOpen, func() {
		beside := ""
		for _, pr := range st.Pulls {
			if pr.ID == ps.SelectedPullID.Peek() {
				beside = pr.ProjectID
			}
		}
		ps.chooseNewPullProject(st, likelyProject(st, can, beside, ps.NewProject.Peek()))
	})
	ui.DialogBase(ps.NewModalOpen, func(backdrop, panel ui.Element) {
		backdrop.Style(s.Background(func() s.Color { return pal.Get().Scrim }), s.Align(s.Center), s.Justify(s.Center), s.Padding(theme.Space24))
		theme.ModalSurface(panel, theme.Palette{}).
			Key("new-pr-modal").
			Style(
				s.Width(520),
				s.Padding(theme.Space20),
				s.Gap(theme.Space12),
				theme.Enter(theme.EnterPop),
			)

		theme.Heading.Apply(ui.Text("New Pull Request")).Style(s.TextColor(s.Palette.Text))
		renderProjectChoice(st, "new-pr-project", ps.NewProject, func(pr protocol.Project) string { return noPullsFrom(st, pr) }, "", func(id string) {
			ps.chooseNewPullProject(st, id)
		}, pal)
		theme.Field(ps.NewTitle, theme.FieldSpec{}).
			Placeholder("Pull request title...").
			Key("new-pr-title").
			Style(s.Width(s.Fill))
		ui.Row().Style(s.Width(s.Fill), s.Gap(theme.Space8)).Children(func() {
			theme.Field(ps.NewHead, theme.FieldSpec{Mono: true}).
				Placeholder("Head branch (e.g. feat/ui)").
				Key("new-pr-head").
				Style(s.Grow(1))
			theme.Field(ps.NewBase, theme.FieldSpec{Mono: true}).
				Placeholder("Base branch (e.g. main)").
				Key("new-pr-base").
				Style(s.Grow(1))
		})
		ui.TextArea(ps.NewBody).
			Placeholder("Summary & test plan...").
			Key("new-pr-body").
			Style(s.Width(s.Fill), s.Height(100))
		ui.Checkbox(ps.NewDraft, "Open as Draft PR").Key("new-pr-draft")

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(theme.Space8)).Children(func() {
			ghostActionButton("new-pr-cancel", "", "Cancel", func() {
				ps.NewModalOpen.Set(false)
			})
			primaryActionButton("new-pr-submit", "arrow.triangle.pull", "Create PR", func() {
				title := strings.TrimSpace(ps.NewTitle.Peek())
				if title == "" {
					return
				}
				projectID, repoPath := ps.NewProject.Peek(), ""
				for _, pr := range st.Projects {
					if pr.ID == projectID && can(pr) {
						repoPath = pr.RootPath
					}
				}
				if repoPath == "" {
					st.PushToast(state.ToastWarning, "Choose a project", "A pull request is opened from a project's folder on this hub's machine.")
					return
				}
				params := protocol.PRCreateParams{
					RepoPath:   repoPath,
					Title:      title,
					Body:       ps.NewBody.Peek(),
					HeadBranch: nonEmpty(ps.NewHead.Peek(), "HEAD"),
					BaseBranch: nonEmpty(ps.NewBase.Peek(), "main"),
					Draft:      ps.NewDraft.Peek(),
				}
				var created protocol.PullRequest
				var refreshed protocol.PRListResult
				var refreshedOK bool
				ps.sending.Run(st, "create", func(ctx context.Context) error {
					if err := st.Backend.Call(ctx, protocol.MethodPRCreate, params, &created); err != nil {
						return err
					}
					if res, err := st.Backend.ListPulls(ctx, protocol.PRListParams{RepoPath: repoPath, Refresh: true}); err == nil {
						refreshed = res
						refreshedOK = true
					}
					return nil
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Create PR failed", err.Error())
						return
					}
					if refreshedOK && len(refreshed.Pulls) > 0 {
						st.ReplaceRepoPulls(projectID, refreshed.Pulls)
					}
					if created.ID != "" {
						if !slices.ContainsFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == created.ID }) {
							st.Pulls = append([]protocol.PullRequest{created}, st.Pulls...)
						}
						ps.SelectedPullID.Set(created.ID)
					}
					ps.NewTitle.Set("")
					ps.NewBody.Set("")
					ps.NewModalOpen.Set(false)
					st.Touch(state.DomainData)
					st.PushToast(state.ToastSuccess, "Pull request created", nonEmpty(created.ID, title))
				})
			}).Disabled(ps.sending.Has("create"))
		})
	})
}

// pullsListState is how the lists behind the page stand.
type pullsListState struct {
	loading bool
	problem string
}

type pullCounts struct {
	open, draft, merged, all int
}

func countPulls(pulls []protocol.PullRequest) pullCounts {
	var c pullCounts
	c.all = len(pulls)
	for _, pr := range pulls {
		switch {
		case pr.State == protocol.PullStateMerged:
			c.merged++
		case pr.Draft || pr.State == protocol.PullStateDraft:
			c.draft++
		case pr.State == protocol.PullStateOpen:
			c.open++
		}
	}
	return c
}

func filterPulls(pulls []protocol.PullRequest, ps *pullsPageState) []protocol.PullRequest {
	filterTab := ps.FilterTab.Get()
	search := ps.Search.Get()
	out := make([]protocol.PullRequest, 0, len(pulls))
	for _, pr := range pulls {
		switch filterTab {
		case pullFilterOpen:
			if pr.State != protocol.PullStateOpen || pr.Draft {
				continue
			}
		case pullFilterDraft:
			if !pr.Draft && pr.State != protocol.PullStateDraft {
				continue
			}
		case pullFilterMerged:
			if pr.State != protocol.PullStateMerged {
				continue
			}
		}
		if !matchesQuery(search, pr.Title, pr.RepoFullName, pr.HeadBranch, pr.BaseBranch, pr.Author) {
			continue
		}
		out = append(out, pr)
	}
	return out
}

// pullStateTone returns the tone of a pull request's state: success while
// open, the complete hue once merged, danger once closed, neutral as draft.
func pullStateTone(pal theme.Palette, pr protocol.PullRequest) theme.ToneColors {
	switch {
	case pr.State == protocol.PullStateMerged:
		return pal.Tint(pal.Complete)
	case pr.State == protocol.PullStateClosed:
		return pal.Tone(theme.ToneDanger)
	case pr.Draft || pr.State == protocol.PullStateDraft:
		return pal.Tone(theme.ToneNeutral)
	}
	return pal.Tone(theme.ToneSuccess)
}

func pullStateLabel(pr protocol.PullRequest) string {
	switch {
	case pr.State == protocol.PullStateMerged:
		return "Merged"
	case pr.State == protocol.PullStateClosed:
		return "Closed"
	case pr.Draft || pr.State == protocol.PullStateDraft:
		return "Draft"
	}
	return "Open"
}

func summarizeChecks(checks []protocol.PullCheck) (passed, failed int) {
	for _, chk := range checks {
		switch strings.ToLower(chk.Conclusion) {
		case "success", "neutral", "skipped":
			passed++
		case "failure", "timed_out", "action_required":
			failed++
		}
	}
	return passed, failed
}

// checkTone returns the tone and icon of a CI check.
func checkTone(chk protocol.PullCheck) (theme.Tone, string) {
	switch strings.ToLower(chk.Conclusion) {
	case "success":
		return theme.ToneSuccess, "checkmark"
	case "failure":
		return theme.ToneDanger, "xmark"
	}
	return theme.ToneWarning, "clock"
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}
