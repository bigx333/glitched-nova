// Package pulls has what the pull request pages of the desktop and the phone
// share: the lists, the details of one pull request, what is written about it
// and what is done with it. How that looks is up to each app.
package pulls

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

// Filter is the tab of the list.
type Filter string

const (
	FilterOpen   Filter = "open"
	FilterDraft  Filter = "draft"
	FilterMerged Filter = "merged"
	FilterAll    Filter = "all"
)

// State is what is known and being written about the pull requests of a hub.
type State struct {
	Filter *ui.Signal[Filter]
	Search *ui.Signal[string]
	drafts map[string]*Drafts // By pull request.

	// Per-PR cached diff files & comments
	DiffFiles     map[string][]protocol.PullDiffFile
	DiffFetched   map[string]bool
	DiffLoading   map[string]bool
	DiffError     map[string]string
	DiffRev       *ui.Signal[uint64]
	DetailFetched map[string]bool
	DetailLoading map[string]bool
	Comments      map[string][]protocol.PullComment
	CommentsRev   *ui.Signal[uint64]

	readAgain     map[string]bool      // a write lost its reply during an earlier read
	detailAt      map[string]time.Time // when the detail was last read whole
	DetailProblem map[string]string    // why it couldn't be, by pull request

	// What a new pull request will be.
	NewTitle    *ui.Signal[string]
	NewBody     *ui.Signal[string]
	NewHead     *ui.Signal[string]
	NewBase     *ui.Signal[string]
	NewDraft    *ui.Signal[bool]
	NewProject  *ui.Signal[string]
	autoBase    string             // the base the project gave
	NewNote     *ui.Signal[string] // what is done first, see panes.PRNoteOf
	suggested   panes.PRText
	suggestedOf [3]string // the folder, branch and base that suggested is of
	// suggestedHead is the branch that was checked out for the suggestion, if none
	// is written: it is what the user read about, whatever is checked out later.
	suggestedHead string
	asking        bool // for a suggestion
	askAgain      bool // as the branches changed since

	sending *state.InFlight
}

func New() *State {
	return &State{
		Filter:        ui.NewSignal(FilterOpen),
		Search:        ui.NewSignal(""),
		DiffFiles:     make(map[string][]protocol.PullDiffFile),
		DiffFetched:   make(map[string]bool),
		DiffLoading:   make(map[string]bool),
		DiffError:     make(map[string]string),
		DiffRev:       ui.NewSignal(uint64(0)),
		DetailFetched: make(map[string]bool),
		DetailLoading: make(map[string]bool),
		Comments:      make(map[string][]protocol.PullComment),
		CommentsRev:   ui.NewSignal(uint64(0)),
		readAgain:     make(map[string]bool),
		detailAt:      make(map[string]time.Time),
		DetailProblem: make(map[string]string),
		NewTitle:      ui.NewSignal(""),
		NewBody:       ui.NewSignal(""),
		NewHead:       ui.NewSignal(""),
		NewBase:       ui.NewSignal("main"),
		NewDraft:      ui.NewSignal(false),
		NewProject:    ui.NewSignal(""),
		NewNote:       ui.NewSignal(""),
		sending:       &state.InFlight{},
	}
}

// OnlyDrafts returns the state without what is known, for when its hub is in use
// again: what is being written and what is on its way. Another hub, which can
// list the same pull request, never gets it. A review keeps its text, but what
// it says is chosen again.
func (m *State) OnlyDrafts() *State {
	next := New()
	next.drafts, next.sending = m.drafts, m.sending
	for _, d := range next.drafts {
		d.Event.Set(0)
	}
	next.NewTitle, next.NewBody, next.NewHead, next.NewBase = m.NewTitle, m.NewBody, m.NewHead, m.NewBase
	next.NewDraft, next.NewProject, next.autoBase, next.suggested, next.suggestedOf, next.suggestedHead = m.NewDraft, m.NewProject, m.autoBase, m.suggested, m.suggestedOf, m.suggestedHead
	return next
}

// call asks the hub on screen. What comes back after a switch to another one
// is dropped.
func call(st *state.AppState, work func(ctx context.Context, hub state.Backend) error, done func(err error)) {
	hub, run := st.OnHub(st.RunAsync)
	run(0, func(ctx context.Context) error { return work(ctx, hub) }, done)
}

// send is InFlight.RunOnHub for something written. arrived runs once the hub has
// it, also while the drafts wait for that hub: it must not be there to send again.
func (m *State) send(st *state.AppState, key string, work func(ctx context.Context, hub state.Backend) error, arrived func(), done func(err error)) {
	hub, epoch := st.PinHub(), st.HubEpoch()
	m.sending.Run(st, key, func(ctx context.Context) error { return work(ctx, hub) }, func(err error) {
		if err == nil {
			arrived()
		}
		if epoch == st.HubEpoch() {
			done(err)
		}
	})
}

// Find returns the pull request id, or nil if the hub's lists don't have it.
func Find(st *state.AppState, id string) *protocol.PullRequest { return st.PullByID(id) }

// Drafts is what is being written about one pull request.
type Drafts struct {
	Chat, Comment, Review *ui.Signal[string]
	Event                 *ui.Signal[int]    // 0=Comment, 1=Approve, 2=Request Changes
	File                  *ui.Signal[string] // the path of the file that Review is about, on the desktop
}

// Drafts returns what is being written about the pull request prID.
func (m *State) Drafts(prID string) *Drafts {
	if m.drafts == nil {
		m.drafts = make(map[string]*Drafts)
	}
	d := m.drafts[prID]
	if d == nil {
		d = &Drafts{Chat: ui.NewSignal(""), Comment: ui.NewSignal(""), Review: ui.NewSignal(""), Event: ui.NewSignal(0), File: ui.NewSignal("")}
		m.drafts[prID] = d
	}
	return d
}

// CommentPlace names the file and the line a comment is about.
func CommentPlace(cm protocol.PullComment) string {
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

// RepoMissing is what the user is told when RepoPath finds no folder.
const RepoMissing = "The repository of this pull request isn't in Nova any more. Add its project again to work on it."

// repoFor returns the folder that gh works in for pr. gh goes by the folder,
// so without the right one nothing may be asked or changed: ok is false, and
// the user is told.
func repoFor(st *state.AppState, pr *protocol.PullRequest) (path string, ok bool) {
	if path = RepoPath(st, pr); path == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
		st.PushToast(state.ToastError, "Repository not found", RepoMissing)
		return "", false
	}
	return path, true
}

// RepoPath is the folder of pr's repository, or "" if it isn't here.
// The first project stands in only for a pull request that names neither a
// repository nor a project.
func RepoPath(st *state.AppState, pr *protocol.PullRequest) string {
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

// detailMaxAge is how old the details of a pull request may be when it is
// opened again. Reading them costs three runs of gh.
const detailMaxAge = 30 * time.Second

func (m *State) FetchDetail(st *state.AppState, pr protocol.PullRequest, refresh bool) {
	if m.DetailLoading[pr.ID] || (!refresh && m.DetailFetched[pr.ID] && time.Since(m.detailAt[pr.ID]) < detailMaxAge) {
		return
	}
	repoPath := RepoPath(st, &pr)
	if repoPath == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
		m.DetailFetched[pr.ID] = true // The list's own details stay.
		return
	}
	m.DetailLoading[pr.ID] = true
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
	call(st, func(ctx context.Context, hub state.Backend) error {
		getErr := hub.Call(ctx, protocol.MethodPRGet, params, &detail)
		if getErr == nil && (detail.ID != "" || detail.Number > 0) {
			detailOK = true
		}
		if err := hub.Call(ctx, protocol.MethodPRChecks, params, &checksRes); err == nil {
			checksOK = true
		}
		err := hub.Call(ctx, protocol.MethodPRComments, params, &commentsRes)
		if err == nil {
			commentsOK = true
		}
		return cmp.Or(err, getErr)
	}, func(err error) {
		m.DetailLoading[prID] = false
		if m.readAgain[prID] {
			delete(m.readAgain, prID)
			if current := Find(st, prID); current != nil {
				m.FetchDetail(st, *current, true)
			}
			return
		}
		// What failed is asked again as the pull request is opened again.
		m.DetailFetched[prID] = err == nil
		m.DetailProblem[prID] = ""
		if err == nil {
			m.detailAt[prID] = time.Now()
		} else {
			m.DetailProblem[prID] = err.Error()
		}
		m.CommentsRev.Set(m.CommentsRev.Peek() + 1)
		if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
			if detailOK {
				mergePullUpdate(&st.Pulls[idx], detail)
			}
			if checksOK && len(checksRes.Checks) > 0 {
				st.Pulls[idx].Checks = checksRes.Checks
			}
		}
		if commentsOK {
			m.Comments[prID] = commentsRes.Comments
			m.CommentsRev.Set(m.CommentsRev.Peek() + 1)
		}
		st.Touch(state.DomainData)
	})
}

func (m *State) FetchDiff(st *state.AppState, pr protocol.PullRequest, refresh bool) {
	if !refresh && (m.DiffFetched[pr.ID] || m.DiffLoading[pr.ID]) {
		return
	}
	repoPath := RepoPath(st, &pr)
	if repoPath == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
		m.DiffFetched[pr.ID] = true
		m.DiffError[pr.ID] = RepoMissing
		m.DiffRev.Set(m.DiffRev.Peek() + 1)
		return
	}
	m.DiffLoading[pr.ID] = true
	m.DiffError[pr.ID] = ""
	m.DiffRev.Set(m.DiffRev.Peek() + 1)
	params := protocol.PRGetParams{
		RepoPath: repoPath,
		RepoFull: pr.RepoFullName,
		Number:   pr.Number,
		Refresh:  refresh,
	}
	prID := pr.ID
	var res protocol.PRDiffResult
	call(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodPRDiff, params, &res)
	}, func(err error) {
		m.DiffLoading[prID] = false
		m.DiffFetched[prID] = true
		if err != nil {
			m.DiffError[prID] = err.Error()
			if len(m.DiffFiles[prID]) > 0 {
				st.PushToast(state.ToastError, "The diff was not refreshed", err.Error())
			}
			m.DiffRev.Set(m.DiffRev.Peek() + 1)
			return
		}
		m.DiffFiles[prID] = res.Files
		m.DiffRev.Set(m.DiffRev.Peek() + 1)
	})
}

// DiffFile returns the file path as the pull request changes it, or nil if it
// doesn't.
func (m *State) DiffFile(prID, path string) *protocol.PullDiffFile {
	files := m.DiffFiles[prID]
	if i := slices.IndexFunc(files, func(f protocol.PullDiffFile) bool { return f.Path == path }); i >= 0 {
		return &files[i]
	}
	return nil
}

// togglePullFileViewed marks a file as viewed or not, and back if the hub
// refuses.
func (m *State) ToggleViewed(st *state.AppState, prID, path string) {
	find := func() *protocol.PullDiffFile { return m.DiffFile(prID, path) }
	file := find()
	if file == nil {
		return
	}
	viewed := !file.Viewed
	file.Viewed = viewed
	m.DiffRev.Set(m.DiffRev.Peek() + 1)
	call(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodPRMarkViewed, protocol.PRMarkViewedParams{PullID: prID, Path: path, Viewed: viewed}, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if file := find(); file != nil {
			state.Back(&file.Viewed, viewed, !viewed)
			m.DiffRev.Set(m.DiffRev.Peek() + 1)
		}
		st.PushToast(st.GitProblem(err, "change", "File not marked", func() {
			if pr := Find(st, prID); pr != nil {
				m.FetchDiff(st, *pr, true)
			}
		}))
	})
}

// KeepFresh reads the details of the pull request that shown names, as it is
// opened and again when the hub tells of a change.
func (m *State) KeepFresh(st *state.AppState, shown func() string) {
	type openPull struct {
		id  string
		rev state.TableRev
	}
	ui.Watch(func() openPull {
		st.Track(state.DomainData)
		id := shown()
		if id == "" || Find(st, id) == nil {
			return openPull{}
		}
		return openPull{id, st.TableRev(protocol.TablePullRequests, protocol.TablePullChecks, protocol.TablePullComments, protocol.TablePullReviews)}
	}, func(cur, prev openPull) {
		if pr := Find(st, cur.id); cur.id != "" && pr != nil {
			m.FetchDetail(st, *pr, cur.id == prev.id)
		}
	})
}
