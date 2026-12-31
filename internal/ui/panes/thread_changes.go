package panes

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// changesTimeout is long: a commit runs the repository's hooks, and a push may too.
const changesTimeout = 10 * time.Minute

// What BusyLabel says while a call is under way.
const (
	GitCommitting    = "Committing…"
	GitCommitPushing = "Committing & pushing…"
	GitPushing       = "Pushing…"
	GitCreatingPR    = "Creating PR…"
)

// Changes is what a thread changed in its folder, and what can be done with
// it: commit, push, and open a pull request. The Diffs pane and the phone
// share it.
type Changes struct {
	Scope   protocol.DiffScope
	TurnIdx int // -1 for uncommitted/pr_preview, 0..N-1 for turns
	Turns   []protocol.TurnDiff
	Files   []protocol.DiffFile
	// Files are those of the folder root, as it was asked for. top is the path
	// of the repository, from which they are named, and folder where root is in it.
	root, top, folder string
	// OnFiles, if any, runs as Files were loaded.
	OnFiles func()

	counted  protocol.DiffStat // of the uncommitted changes that Load read last
	outdated int               // how often Outdate said that what is there is too old
	Loading  *ui.Signal[bool]
	Loaded   *ui.Signal[bool]
	Err      *ui.Signal[string]
	Rev      *ui.Signal[uint64] // of Scope, TurnIdx, Turns and Files

	Busy      *ui.Signal[bool]
	BusyLabel *ui.Signal[string]
	ActionErr *ui.Signal[string]
	// onScreen counts the views that show ActionErr, so that a toast says it
	// only where none does.
	onScreen *int

	CommitMsg *ui.Signal[string]
	PRTitle   *ui.Signal[string]
	PRBody    *ui.Signal[string]
	PRDraft   *ui.Signal[bool]
	suggested string // what SuggestPRTitle wrote
}

func NewChanges() *Changes {
	return &Changes{
		Scope:     protocol.DiffScopeUncommitted,
		TurnIdx:   -1,
		Loading:   ui.NewSignal(false),
		Loaded:    ui.NewSignal(false),
		Err:       ui.NewSignal(""),
		Rev:       ui.NewSignal(uint64(0)),
		Busy:      ui.NewSignal(false),
		BusyLabel: ui.NewSignal(""),
		ActionErr: ui.NewSignal(""),
		onScreen:  new(int),
		CommitMsg: ui.NewSignal(""),
		PRTitle:   ui.NewSignal(""),
		PRBody:    ui.NewSignal(""),
		PRDraft:   ui.NewSignal(false),
	}
}

// File returns the changed file that Files call name.
func (s *Changes) File(name string) (protocol.DiffFile, bool) {
	return s.find(name, func(f protocol.DiffFile) bool { return f.Path == name })
}

// AgentPath returns what the hub would call the file that an agent calls name, by
// its whole path or from the thread's folder, as the hub answered last. It returns
// name and false for one outside the repository.
func (s *Changes) AgentPath(name string) (string, bool) {
	root, whole := s.root, name
	if !path.IsAbs(name) {
		root, whole = "/", "/"+name
	}
	if rest, ok := Below(root, whole); ok {
		return path.Join(s.folder, rest), true
	}
	if rest, ok := Below(s.top, name); ok {
		return rest, true
	}
	return name, false
}

// AgentFile returns the changed file that an agent calls name. Without such a
// file, its Path is that of AgentPath.
func (s *Changes) AgentFile(name string) (protocol.DiffFile, bool) {
	name, _ = s.AgentPath(name)
	if f, ok := s.File(name); ok {
		return f, true
	}
	return s.find(name, func(f protocol.DiffFile) bool { return f.Status == "renamed" && f.OldPath == name })
}

func (s *Changes) find(name string, is func(protocol.DiffFile) bool) (protocol.DiffFile, bool) {
	if i := slices.IndexFunc(s.Files, is); i >= 0 {
		return s.Files[i], true
	}
	return protocol.DiffFile{Path: name}, false
}

func (s *Changes) Bump() { s.Rev.Set(s.Rev.Peek() + 1) }

// Show chooses what Load asks for: a scope, and in Turns which turn. Files of
// another choice are gone.
func (s *Changes) Show(scope protocol.DiffScope, turn int) {
	if s.Scope == scope && s.TurnIdx == turn {
		return
	}
	s.Scope, s.TurnIdx, s.Files = scope, turn, nil
	s.Loaded.Set(false)
	s.Err.Set("")
	s.Bump()
}

// OnlyDrafts returns fresh Changes that have what the user wrote and what is
// being done with it, and nothing more. They share it with s, whose late answers
// then show in both.
func (s *Changes) OnlyDrafts() *Changes {
	next := NewChanges()
	next.CommitMsg, next.PRTitle, next.PRBody, next.PRDraft = s.CommitMsg, s.PRTitle, s.PRBody, s.PRDraft
	next.Busy, next.BusyLabel, next.ActionErr, next.onScreen = s.Busy, s.BusyLabel, s.ActionErr, s.onScreen
	if title := s.PRTitle.Peek(); title == s.suggested && !s.Busy.Peek() {
		s.PRTitle.Set("") // The thread may have another name by then.
	}
	return next
}

// TurnName names the turn at i of Turns. It counts them, as the TurnIndex is that
// of the run, and a run can have several turns.
func TurnName(i int) string { return fmt.Sprintf("Turn #%d", i+1) }

// ScopeLabel names what is shown.
func (s *Changes) ScopeLabel() string {
	switch s.Scope {
	case protocol.DiffScopePRPreview:
		return "PR Preview"
	case protocol.DiffScopeTurn:
		if s.TurnIdx >= 0 && s.TurnIdx < len(s.Turns) {
			return TurnName(s.TurnIdx)
		}
		return "Turn"
	}
	return "Uncommitted"
}

type diffGitTarget struct {
	HostID       string
	WorktreePath string
	ThreadID     string
	Branch       string
	BaseBranch   string
	ThreadTitle  string
}

func diffGitTargetFor(st *state.AppState, threadID string) diffGitTarget {
	t := diffGitTarget{
		WorktreePath: workspaceRootForThread(st, threadID),
		ThreadID:     threadID,
	}
	if st == nil {
		return t
	}
	if th, ok := st.KnownThread(threadID); ok && th != nil {
		t.HostID = strings.TrimSpace(th.HostID)
		t.Branch = strings.TrimSpace(th.Branch)
		t.ThreadTitle = strings.TrimSpace(th.Title)
	}
	if proj := projectForThread(st, threadID); proj != nil {
		if t.HostID == "" {
			t.HostID = strings.TrimSpace(proj.HostID)
		}
		if t.BaseBranch == "" {
			t.BaseBranch = strings.TrimSpace(proj.DefaultBranch)
		}
	}
	// What isn't known stays empty: the daemon then goes by the thread, or
	// refuses. Another project's machine or branch would be a wrong guess.
	return t
}

func shortCommitSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Answered reports whether Files are what the hub answered for the choice there
// is, also if there are none.
func (s *Changes) Answered() bool {
	return s.Loaded.Get() && !s.Loading.Get() && s.Err.Get() == ""
}

// Outdate makes the next Load count, not what is there or on its way.
func (s *Changes) Outdate() {
	s.Loaded.Set(false)
	s.outdated++
}

// changesRequest is what a Load asks for. Its answer counts as long as another
// Load would ask for the same.
type changesRequest struct {
	protocol.GitDiffParams
	epoch          uint64 // of the hub
	turn, outdated int
}

func (s *Changes) request(st *state.AppState, threadID string) changesRequest {
	target := diffGitTargetFor(st, threadID)
	p := protocol.GitDiffParams{HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: target.ThreadID, Scope: s.Scope}
	if s.Scope == protocol.DiffScopeTurn && s.TurnIdx >= 0 && s.TurnIdx < len(s.Turns) {
		p.FromSHA, p.ToSHA = s.Turns[s.TurnIdx].FromSHA, s.Turns[s.TurnIdx].ToSHA
	}
	return changesRequest{p, st.HubEpoch(), s.TurnIdx, s.outdated}
}

// Load asks for the changes of Scope and TurnIdx.
func (s *Changes) Load(st *state.AppState, run state.RunCall, threadID string) {
	if s.Loading.Peek() {
		return
	}
	s.Loading.Set(true)
	s.Err.Set("")
	req := s.request(st, threadID)
	var turns protocol.GitTurnsResult
	var diff protocol.GitDiffResult
	hub := st.PinHub()
	run(changesTimeout, func(ctx context.Context) error {
		_ = hub.Call(ctx, protocol.MethodGitTurns, protocol.IDParams{ID: req.ThreadID}, &turns)
		return hub.Call(ctx, protocol.MethodGitDiff, req.GitDiffParams, &diff)
	}, func(err error) {
		s.Loading.Set(false)
		asleep := st.ThreadBoatStatus(threadID).DeferReads
		if now := s.request(st, threadID); now != req {
			s.Loaded.Set(false)
			// It is read again when its hub is back, or its machine awake.
			if now.epoch == req.epoch && !asleep {
				s.Load(st, run, threadID)
			}
			return
		}
		if err != nil {
			if !asleep {
				s.Loaded.Set(true)
			}
			s.Err.Set(err.Error())
			return
		}
		s.Loaded.Set(true)
		if len(turns.Turns) > 0 {
			s.Turns = turns.Turns
		}
		s.Files, s.root, s.top, s.folder = diff.Files, req.WorktreePath, diff.Top, diff.Folder
		if req.Scope == protocol.DiffScopeUncommitted {
			s.counted = diff.DiffStat
		}
		if s.OnFiles != nil {
			s.OnFiles()
		}
		s.Bump()
	})
}

// FollowUncommitted loads the uncommitted changes that show again when the thread
// has another number of them than those: the two would contradict each other.
func (s *Changes) FollowUncommitted(st *state.AppState, run state.RunCall, threadID string) {
	ui.Watch(func() protocol.DiffStat {
		_ = st.Track(state.DomainThreads, state.DomainData)
		if th, ok := st.KnownThread(threadID); ok && th.DiffStat != nil {
			return *th.DiffStat
		}
		return protocol.DiffStat{}
	}, func(now, was protocol.DiffStat) {
		switch {
		case now == was || now == s.counted || s.Scope != protocol.DiffScopeUncommitted:
		case s.Loading.Peek():
			s.outdated++ // The answer on its way can be from before the change.
		case s.Loaded.Peek() && !st.ThreadBoatStatus(threadID).DeferReads:
			s.Load(st, run, threadID)
		}
	})
}

// start marks a call as under way, unless there is one.
func (s *Changes) start(label string) bool {
	if s.Busy.Peek() {
		return false
	}
	s.Busy.Set(true)
	s.BusyLabel.Set(label)
	s.ActionErr.Set("")
	return true
}

// ShowsErrors notes that a view shows ActionErr from now on, until the function
// that it returns is called.
func (s *Changes) ShowsErrors() (gone func()) {
	n := s.onScreen
	*n++
	return func() { *n-- }
}

// fail tells once that a call failed: where the changes are on screen, or else
// in a toast. why is what ActionErr says, told what the toast does.
func (s *Changes) fail(tell func(kind state.ToastKind, title, body string), title, why, told string) {
	s.ActionErr.Set(why)
	if *s.onScreen == 0 {
		tell(state.ToastError, title, told)
	}
}

func (s *Changes) end() {
	s.Busy.Set(false)
	s.BusyLabel.Set("")
}

// teller returns PushToast for what comes of a call to the hub in use. On
// another one it says nothing, where it would seem to be about that hub.
func teller(st *state.AppState) func(kind state.ToastKind, title, body string) {
	epoch := st.HubEpoch()
	return func(kind state.ToastKind, title, body string) {
		if st.HubEpoch() == epoch {
			st.PushToast(kind, title, body)
		}
	}
}

// Commit commits everything with CommitMsg, and pushes it if push is set. ok
// runs if all of it went well.
func (s *Changes) Commit(st *state.AppState, run state.RunCall, threadID string, push bool, ok func()) {
	msg := strings.TrimSpace(s.CommitMsg.Peek())
	if msg == "" && !s.Busy.Peek() {
		s.ActionErr.Set("Commit message is required.")
		return
	}
	label := GitCommitting
	if push {
		label = GitCommitPushing
	}
	if !s.start(label) {
		return
	}
	target, hub, epoch, tell := diffGitTargetFor(st, threadID), st.PinHub(), st.HubEpoch(), teller(st)
	var res protocol.GitCommitResult
	var pushErr error
	run(changesTimeout, func(ctx context.Context) error {
		if err := hub.Call(ctx, protocol.MethodGitCommit, protocol.GitCommitParams{HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: target.ThreadID, Message: msg}, &res); err != nil {
			return err
		}
		if push {
			pushErr = target.push(ctx, hub)
		}
		return nil
	}, func(err error) {
		s.end()
		if err != nil {
			s.fail(tell, "Commit failed", err.Error(), err.Error())
			return
		}
		s.CommitMsg.Set("")
		sha := shortCommitSHA(res.SHA)
		if pushErr != nil {
			what := "Commit succeeded"
			if sha != "" {
				what = "Committed " + sha
			}
			s.fail(tell, "Push failed", fmt.Sprintf("%s, push failed: %v", what, pushErr), pushErr.Error())
		} else {
			ok()
			if res.Unsigned {
				tell(state.ToastWarning, "This commit isn't signed", "The Nova on that machine can't sign commits yet. Update it there.")
			}
			title, body := "Committed", msg
			if push {
				title = "Committed & pushed"
			}
			if sha != "" {
				body = sha + " — " + msg
			}
			tell(state.ToastSuccess, title, body)
		}
		if st.HubEpoch() == epoch {
			s.Load(st, run, threadID)
		} else {
			s.Loaded.Set(false)
		}
	})
}

func (t diffGitTarget) push(ctx context.Context, hub state.Backend) error {
	var res protocol.OKResult
	return hub.Call(ctx, protocol.MethodGitPush, protocol.GitPushParams{HostID: t.HostID, WorktreePath: t.WorktreePath, ThreadID: t.ThreadID, Branch: t.Branch, SetUpstream: true}, &res)
}

// Push pushes the thread's branch.
func (s *Changes) Push(st *state.AppState, run state.RunCall, threadID string) {
	if !s.start(GitPushing) {
		return
	}
	target, hub, tell := diffGitTargetFor(st, threadID), st.PinHub(), teller(st)
	run(changesTimeout, func(ctx context.Context) error { return target.push(ctx, hub) }, func(err error) {
		s.end()
		if err != nil {
			s.fail(tell, "Push failed", err.Error(), err.Error())
			return
		}
		body := "Pushed current branch to origin"
		if target.Branch != "" {
			body = fmt.Sprintf("Pushed %s to origin", target.Branch)
		}
		tell(state.ToastSuccess, "Pushed", body)
	})
}

// SuggestPRTitle writes a title for a pull request, if there is none.
func (s *Changes) SuggestPRTitle(st *state.AppState, threadID string) {
	if strings.TrimSpace(s.PRTitle.Peek()) != "" {
		return
	}
	target := diffGitTargetFor(st, threadID)
	if target.ThreadTitle != "" {
		s.PRTitle.Set(target.ThreadTitle)
	} else if target.Branch != "" {
		s.PRTitle.Set(target.Branch)
	}
	s.suggested = s.PRTitle.Peek()
}

// CreatePR opens a pull request with PRTitle, PRBody and PRDraft. ok runs if
// that went well.
func (s *Changes) CreatePR(st *state.AppState, run state.RunCall, threadID string, ok func()) {
	title := strings.TrimSpace(s.PRTitle.Peek())
	if title == "" && !s.Busy.Peek() {
		s.ActionErr.Set("Pull request title is required.")
		return
	}
	if !s.start(GitCreatingPR) {
		return
	}
	target, hub, epoch, tell := diffGitTargetFor(st, threadID), st.PinHub(), st.HubEpoch(), teller(st)
	params := protocol.PRCreateParams{
		RepoPath:   target.WorktreePath,
		Title:      title,
		Body:       strings.TrimSpace(s.PRBody.Peek()),
		BaseBranch: target.BaseBranch,
		HeadBranch: target.Branch,
		Draft:      s.PRDraft.Peek(),
		ThreadID:   target.ThreadID,
	}
	var created protocol.PullRequest
	run(changesTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodPRCreate, params, &created)
	}, func(err error) {
		s.end()
		if err != nil {
			s.fail(tell, "Create PR failed", err.Error(), err.Error())
			return
		}
		s.PRTitle.Set("")
		s.PRBody.Set("")
		ok()
		if created.ID != "" && st.HubEpoch() == epoch {
			st.AddCreatedPull(created)
		}
		toast, body := "PR created", strings.TrimSpace(created.Title)
		if created.Number > 0 {
			toast = fmt.Sprintf("PR #%d created", created.Number)
		}
		if body == "" {
			body = title
		}
		if u := strings.TrimSpace(created.URL); u != "" {
			body += " — " + u
		}
		tell(state.ToastSuccess, toast, body)
	})
}
