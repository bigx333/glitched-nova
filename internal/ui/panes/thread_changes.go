package panes

import (
	"cmp"
	"context"
	"errors"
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
	commit    *commitChoice
	PRTitle   *ui.Signal[string]
	PRBody    *ui.Signal[string]
	PRDraft   *ui.Signal[bool]
	suggested PRText // what SuggestPR wrote
	// prFor is what the text in PRTitle and PRBody is about, once SuggestPR has
	// asked, and asked counts those questions: only the last answer is written.
	prFor  diffGitTarget
	prHead string // the branch that the hub found there
	asked  int
	// PRNote says what CreatePR does first, and what the pull request won't have.
	PRNote *ui.Signal[string]
	// Unsent is what GitHub doesn't have of the thread's work, or "". See
	// protocol.GitStatus.Unsent.
	Unsent *ui.Signal[string]
}

// PRText is the title and description of a pull request to be.
type PRText struct{ Title, Body string }

// Suggest puts next into the fields, but not over what the user wrote: only
// where there is nothing, or what was suggested before. It returns what is
// suggested in the fields now, without what is the user's.
func (was PRText) Suggest(title, body *ui.Signal[string], next PRText) PRText {
	if cur := title.Peek(); strings.TrimSpace(cur) == "" || cur == was.Title {
		title.Set(next.Title)
	} else {
		next.Title = ""
	}
	if cur := body.Peek(); strings.TrimSpace(cur) == "" || cur == was.Body {
		body.Set(next.Body)
	} else {
		next.Body = ""
	}
	return next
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
		commit:    newCommitChoice(),
		PRTitle:   ui.NewSignal(""),
		PRBody:    ui.NewSignal(""),
		PRDraft:   ui.NewSignal(false),
		PRNote:    ui.NewSignal(""),
		Unsent:    ui.NewSignal(""),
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
	next.commit.left = s.commit.left
	next.Busy, next.BusyLabel, next.ActionErr, next.onScreen = s.Busy, s.BusyLabel, s.ActionErr, s.onScreen
	if !s.Busy.Peek() {
		s.suggested = s.suggested.Suggest(s.PRTitle, s.PRBody, PRText{}) // There may be other commits by then.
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

// place is t without what doesn't matter for a pull request.
func (t diffGitTarget) place() diffGitTarget {
	t.ThreadTitle = ""
	return t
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
	if s.Loading.Peek() || st.ThreadSandboxStatus(threadID).DeferReads {
		return
	}
	s.Loading.Set(true)
	s.Err.Set("")
	req := s.request(st, threadID)
	var turns protocol.GitTurnsResult
	var diff protocol.GitDiffResult
	unsent := ""
	hub := st.PinHub()
	run(changesTimeout, func(ctx context.Context) error {
		_ = hub.Call(ctx, protocol.MethodGitTurns, protocol.IDParams{ID: req.ThreadID}, &turns)
		unsent, _ = req.status(ctx, hub)
		return hub.Call(ctx, protocol.MethodGitDiff, req.GitDiffParams, &diff)
	}, func(err error) {
		s.Loading.Set(false)
		asleep := st.ThreadSandboxStatus(threadID).DeferReads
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
				s.Err.Set(err.Error())
			}
			return
		}
		s.Loaded.Set(true)
		s.Unsent.Set(unsent)
		if len(turns.Turns) > 0 {
			s.Turns = turns.Turns
		}
		s.Files, s.root, s.top, s.folder = diff.Files, req.WorktreePath, diff.Top, diff.Folder
		if req.Scope == protocol.DiffScopeUncommitted {
			s.counted = diff.DiffStat
			s.commit.show(diff.Files, false)
		}
		if s.OnFiles != nil {
			s.OnFiles()
		}
		s.Bump()
	})
}

// status asks what GitHub doesn't have, and how many files aren't committed.
// Both are empty if the hub doesn't say.
func (r changesRequest) status(ctx context.Context, hub state.Backend) (unsent string, uncommitted int) {
	return gitUnsent(ctx, hub, protocol.GitStatusParams{HostID: r.HostID, WorktreePath: r.WorktreePath, ThreadID: r.ThreadID})
}

func gitUnsent(ctx context.Context, hub state.Backend, p protocol.GitStatusParams) (unsent string, uncommitted int) {
	var now protocol.GitStatus
	if hub.Call(ctx, protocol.MethodGitStatus, p, &now) != nil {
		return "", 0
	}
	return now.Unsent(), now.UncommittedFiles()
}

func (t diffGitTarget) status(ctx context.Context, hub state.Backend) (unsent string, uncommitted int) {
	return gitUnsent(ctx, hub, protocol.GitStatusParams{HostID: t.HostID, WorktreePath: t.WorktreePath, ThreadID: t.ThreadID})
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
		case s.Loaded.Peek() && !st.ThreadSandboxStatus(threadID).DeferReads:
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

// fail tells once, in the pane or in a toast. A commit can have succeeded
// even when the push that followed it got no answer.
func (s *Changes) fail(st *state.AppState, epoch uint64, err error, action, failed, committed string, read func()) {
	kind, title, body := st.GitProblem(err, action, failed, func() {
		if epoch == st.HubEpoch() {
			read()
		}
	})
	if committed != "" {
		if kind == state.ToastWarning {
			body = committed + ". " + body
		} else {
			body = committed + ", push failed: " + body
			if epoch == st.HubEpoch() {
				read() // The commit itself is known to have gone through.
			}
		}
	}
	s.ActionErr.Set(body)
	if *s.onScreen == 0 && epoch == st.HubEpoch() {
		st.PushToast(kind, title, body)
	}
}

// reload also invalidates a diff already on its way from before the write.
func (s *Changes) reload(st *state.AppState, run state.RunCall, threadID string) {
	s.Outdate()
	s.Load(st, run, threadID)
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

// Commit commits the chosen files with CommitMsg, and pushes it if push is set. ok
// runs if all of it went well.
func (s *Changes) Commit(st *state.AppState, run state.RunCall, threadID string, push bool, ok func()) {
	msg := strings.TrimSpace(s.CommitMsg.Peek())
	if msg == "" && !s.Busy.Peek() {
		s.ActionErr.Set("Commit message is required.")
		return
	}
	files, deleted := s.commit.chosen()
	if len(files)+len(deleted) == 0 && !s.Busy.Peek() {
		s.ActionErr.Set(cmp.Or(ui.Untrack(s.CommitState), "Choose at least one file."))
		return
	}
	all := !slices.ContainsFunc(s.commit.files, func(f protocol.DiffFile) bool { return !s.commit.takes(f.Path) })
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
		if err := commitFiles(ctx, hub, protocol.GitCommitParams{HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: target.ThreadID, Message: msg, Paths: files, Deleted: deleted}, all, &res); err != nil {
			return err
		}
		if push {
			pushErr = target.push(ctx, hub)
		}
		return nil
	}, func(err error) {
		s.end()
		if err != nil {
			s.fail(st, epoch, err, "commit", "Commit failed", "", func() {
				s.reload(st, run, threadID)
				if s.Scope != protocol.DiffScopeUncommitted {
					s.LoadCommitFiles(st, run, threadID)
				}
			})
			return
		}
		s.CommitMsg.Set("")
		s.commit.done()
		sha := shortCommitSHA(res.SHA)
		if pushErr != nil {
			what := "Commit succeeded"
			if sha != "" {
				what = "Committed " + sha
			}
			s.fail(st, epoch, pushErr, "push", "Push failed", what, func() { s.reload(st, run, threadID) })
			return
		}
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
	target, hub, epoch, tell := diffGitTargetFor(st, threadID), st.PinHub(), st.HubEpoch(), teller(st)
	unsent, uncommitted := "", 0
	run(changesTimeout, func(ctx context.Context) error {
		if err := target.push(ctx, hub); err != nil {
			return err
		}
		unsent, uncommitted = target.status(ctx, hub)
		return nil
	}, func(err error) {
		s.end()
		if err != nil {
			s.fail(st, epoch, err, "push", "Push failed", "", func() { s.reload(st, run, threadID) })
			return
		}
		body := "Pushed current branch to origin"
		if target.Branch != "" {
			body = fmt.Sprintf("Pushed %s to origin", target.Branch)
		}
		if uncommitted > 0 {
			body += " · " + protocol.CountOf(uncommitted, "file") + " uncommitted"
		}
		if st.HubEpoch() == epoch {
			s.Unsent.Set(unsent)
		}
		tell(state.ToastSuccess, "Pushed", body)
	})
}

// SuggestPR writes a title and a description for a pull request from the
// commits it would have, where the user wrote none. Nothing comes from the chat:
// others can read a pull request.
func (s *Changes) SuggestPR(st *state.AppState, run state.RunCall, threadID string) {
	target := diffGitTargetFor(st, threadID)
	hub, run := st.OnHub(run)
	epoch := st.HubEpoch()
	s.asked++
	asked := s.asked
	if s.prFor != target.place() { // What was suggested for the other one goes at once.
		s.suggested = s.suggested.Suggest(s.PRTitle, s.PRBody, PRText{})
		s.PRNote.Set("")
		s.prHead = ""
	}
	s.prFor = target.place()
	var d protocol.PullDraft
	run(0, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodPRDraft, protocol.PullDraftParams{HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: target.ThreadID, HeadBranch: target.Branch, BaseBranch: target.BaseBranch}, &d)
	}, func(err error) {
		if s.Busy.Peek() {
			return // It is being sent as it is.
		}
		if asked != s.asked || st.HubEpoch() != epoch {
			return
		}
		if diffGitTargetFor(st, threadID).place() != s.prFor {
			s.SuggestPR(st, run, threadID) // The thread is on another branch by now.
			return
		}
		s.prHead = d.Branch
		next := PRText{d.Title, d.Body}
		if d.Commits == 0 {
			next.Title = cmp.Or(next.Title, target.Branch) // There is nothing else to go by.
		}
		s.suggested = s.suggested.Suggest(s.PRTitle, s.PRBody, next)
		s.PRNote.Set("")
		if err == nil {
			s.PRNote.Set(PRNoteOf(d))
		}
	})
}

// PRNoteOf says what opening the pull request does first, and what it won't
// have.
func PRNoteOf(d protocol.PullDraft) string {
	var out []string
	switch {
	case !d.Local:
	case d.Known && d.Commits == 0:
		out = append(out, fmt.Sprintf("%s has no commits that %s doesn't have.", d.Branch, d.Base))
	default:
		out = append(out, fmt.Sprintf("Pushes %s first.", d.Branch))
	}
	if n := d.Uncommitted; n > 0 {
		out = append(out, protocol.CountOf(n, "file")+" uncommitted, which it won't have.")
	}
	return strings.Join(out, " ")
}

// CreatedPR is the toast about a new pull request.
func CreatedPR(created protocol.PRCreateResult, title string) (head, body string) {
	head, body = "PR created", cmp.Or(strings.TrimSpace(created.Title), title)
	if created.Number > 0 {
		head = fmt.Sprintf("PR #%d created", created.Number)
	}
	if created.Pushed != "" {
		head = "Pushed " + created.Pushed + ", " + head
	}
	if n := created.Uncommitted; n > 0 {
		body += " · " + protocol.CountOf(n, "file") + " uncommitted, not in it"
	}
	if u := strings.TrimSpace(created.URL); u != "" {
		body += " — " + u
	}
	return head, body
}

// PushAndCreatePR opens a pull request. An older Nova wouldn't push first, so it
// isn't asked to.
func PushAndCreatePR(ctx context.Context, hub state.Backend, p protocol.PRCreateParams, created *protocol.PRCreateResult) error {
	err := hub.Call(ctx, protocol.MethodPRPushCreate, p, created)
	if protocol.UnknownMethod(err) {
		return errors.New("the Nova on that machine is too old to push the branch first. Update it")
	}
	return err
}

// CreatePR opens a pull request with PRTitle, PRBody and PRDraft. ok runs if
// that went well.
func (s *Changes) CreatePR(st *state.AppState, run state.RunCall, threadID string, ok func()) {
	title := strings.TrimSpace(s.PRTitle.Peek())
	if title == "" && !s.Busy.Peek() {
		s.ActionErr.Set("Pull request title is required.")
		return
	}
	if now := diffGitTargetFor(st, threadID); s.asked > 0 && now.place() != s.prFor && !s.Busy.Peek() {
		why := fmt.Sprintf("The thread is on %s now, and was on %s.", now.Branch, s.prFor.Branch)
		if now.Branch == s.prFor.Branch {
			why = "The thread's folder or base branch has changed."
		}
		s.SuggestPR(st, run, threadID)
		s.ActionErr.Set(why + " Check the title and description, then create the pull request.")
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
		HeadBranch: cmp.Or(target.Branch, s.prHead),
		Draft:      s.PRDraft.Peek(),
		ThreadID:   target.ThreadID,
	}
	var created protocol.PRCreateResult
	unsent := ""
	run(changesTimeout, func(ctx context.Context) error {
		err := PushAndCreatePR(ctx, hub, params, &created)
		unsent, _ = target.status(ctx, hub) // It may be pushed even so.
		return err
	}, func(err error) {
		s.end()
		if st.HubEpoch() == epoch {
			s.Unsent.Set(unsent)
		}
		if err != nil {
			s.fail(st, epoch, err, "pull request", "Create PR failed", "", func() {
				s.reload(st, run, threadID)
				st.RefreshRepoPulls(params)
			})
			return
		}
		s.PRTitle.Set("")
		s.PRBody.Set("")
		ok()
		if created.ID != "" && st.HubEpoch() == epoch {
			st.AddCreatedPull(created.PullRequest)
		}
		toast, body := CreatedPR(created, title)
		tell(state.ToastSuccess, toast, body)
	})
}
