// Package changes holds what a thread changed in its folder, and what can be
// done with it: commit, push, and open a pull request. The desktop's Diffs
// pane and the phone share it.
package changes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// timeout is long: a commit runs the repository's hooks, and a push may too.
const timeout = 10 * time.Minute

// What BusyLabel says while a call is under way.
const (
	Committing        = "Committing…"
	CommittingPushing = "Committing & pushing…"
	Pushing           = "Pushing…"
	CreatingPR        = "Creating PR…"
)

// State is one view of a thread's changes.
type State struct {
	Scope   protocol.DiffScope
	TurnIdx int // -1 for uncommitted/pr_preview, 0..N-1 for turns
	Turns   []protocol.TurnDiff
	Files   []protocol.DiffFile
	// OnFiles, if any, runs as Files were loaded.
	OnFiles func()

	RetryAfterLoad bool
	Loading        *ui.Signal[bool]
	Loaded         *ui.Signal[bool]
	Err            *ui.Signal[string]
	Rev            *ui.Signal[uint64] // of Scope, TurnIdx, Turns and Files

	Busy      *ui.Signal[bool]
	BusyLabel *ui.Signal[string]
	ActionErr *ui.Signal[string]

	CommitMsg *ui.Signal[string]
	PRTitle   *ui.Signal[string]
	PRBody    *ui.Signal[string]
	PRDraft   *ui.Signal[bool]
}

func New() *State {
	return &State{
		Scope:     protocol.DiffScopeUncommitted,
		TurnIdx:   -1,
		Loading:   ui.NewSignal(false),
		Loaded:    ui.NewSignal(false),
		Err:       ui.NewSignal(""),
		Rev:       ui.NewSignal(uint64(0)),
		Busy:      ui.NewSignal(false),
		BusyLabel: ui.NewSignal(""),
		ActionErr: ui.NewSignal(""),
		CommitMsg: ui.NewSignal(""),
		PRTitle:   ui.NewSignal(""),
		PRBody:    ui.NewSignal(""),
		PRDraft:   ui.NewSignal(false),
	}
}

func (s *State) Bump() { s.Rev.Set(s.Rev.Peek() + 1) }

// ScopeLabel names what is shown.
func (s *State) ScopeLabel() string {
	switch s.Scope {
	case protocol.DiffScopePRPreview:
		return "PR Preview"
	case protocol.DiffScopeTurn:
		if s.TurnIdx >= 0 && s.TurnIdx < len(s.Turns) {
			return fmt.Sprintf("Turn #%d", s.Turns[s.TurnIdx].TurnIndex)
		}
		return "Turn"
	}
	return "Uncommitted"
}

// Target is where a thread's changes are.
type Target struct {
	HostID       string
	WorktreePath string
	ThreadID     string
	Branch       string
	BaseBranch   string
	ThreadTitle  string
}

func TargetOf(st *state.AppState, threadID string) Target {
	t := Target{ThreadID: threadID}
	if st == nil {
		return t
	}
	t.WorktreePath = st.ThreadFolder(threadID)
	if th, ok := st.AnyThread(threadID); ok {
		t.HostID = strings.TrimSpace(th.HostID)
		t.Branch = strings.TrimSpace(th.Branch)
		t.ThreadTitle = strings.TrimSpace(th.Title)
	}
	if proj := st.ThreadProject(threadID); proj != nil {
		if t.HostID == "" {
			t.HostID = strings.TrimSpace(proj.HostID)
		}
		t.BaseBranch = strings.TrimSpace(proj.DefaultBranch)
	}
	// What isn't known stays empty: the daemon then goes by the thread, or
	// refuses. Another project's machine or branch would be a wrong guess.
	return t
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	return sha[:min(len(sha), 7)]
}

// Load asks for the changes of Scope and TurnIdx.
func (s *State) Load(st *state.AppState, run state.RunCall, threadID string) {
	if s.Loading.Peek() {
		return
	}
	s.Loading.Set(true)
	s.RetryAfterLoad = false
	s.Err.Set("")
	target := TargetOf(st, threadID)
	params := protocol.GitDiffParams{HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: target.ThreadID, Scope: s.Scope}
	if s.Scope == protocol.DiffScopeTurn && s.TurnIdx >= 0 && s.TurnIdx < len(s.Turns) {
		params.FromSHA, params.ToSHA = s.Turns[s.TurnIdx].FromSHA, s.Turns[s.TurnIdx].ToSHA
	}
	var turns protocol.GitTurnsResult
	var diff protocol.GitDiffResult
	hub := st.PinHub()
	run(timeout, func(ctx context.Context) error {
		_ = hub.Call(ctx, protocol.MethodGitTurns, protocol.GitStatusParams{HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: target.ThreadID}, &turns)
		return hub.Call(ctx, protocol.MethodGitDiff, params, &diff)
	}, func(err error) {
		s.Loading.Set(false)
		retry := s.RetryAfterLoad
		s.RetryAfterLoad = false
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			if retry {
				s.Load(st, run, threadID)
				return
			}
			if !st.ThreadBoatStatus(threadID).DeferReads {
				s.Loaded.Set(true)
			}
			s.Err.Set(err.Error())
			return
		}
		s.Loaded.Set(true)
		if len(turns.Turns) > 0 {
			s.Turns = turns.Turns
		}
		if err == nil || len(s.Files) == 0 {
			s.Files = diff.Files
			if s.OnFiles != nil {
				s.OnFiles()
			}
		}
		s.Bump()
	})
}

// start marks a call as under way, unless there is one.
func (s *State) start(label string) bool {
	if s.Busy.Peek() {
		return false
	}
	s.Busy.Set(true)
	s.BusyLabel.Set(label)
	s.ActionErr.Set("")
	return true
}

func (s *State) end() {
	s.Busy.Set(false)
	s.BusyLabel.Set("")
}

// Commit commits everything with CommitMsg, and pushes it if push is set. ok
// runs if all of it went well.
func (s *State) Commit(st *state.AppState, run state.RunCall, threadID string, push bool, ok func()) {
	msg := strings.TrimSpace(s.CommitMsg.Peek())
	if msg == "" && !s.Busy.Peek() {
		s.ActionErr.Set("Commit message is required.")
		return
	}
	label := Committing
	if push {
		label = CommittingPushing
	}
	if !s.start(label) {
		return
	}
	target, hub, epoch := TargetOf(st, threadID), st.PinHub(), st.HubEpoch()
	var res protocol.GitCommitResult
	var pushErr error
	run(timeout, func(ctx context.Context) error {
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
			s.ActionErr.Set(err.Error())
			st.PushToast(state.ToastError, "Commit failed", err.Error())
			return
		}
		s.CommitMsg.Set("")
		sha := shortSHA(res.SHA)
		if pushErr != nil {
			what := "Commit succeeded"
			if sha != "" {
				what = "Committed " + sha
			}
			s.ActionErr.Set(fmt.Sprintf("%s, push failed: %v", what, pushErr))
			st.PushToast(state.ToastError, "Push failed", pushErr.Error())
		} else {
			ok()
			if res.Unsigned {
				st.PushToast(state.ToastWarning, "This commit isn't signed", "The Nova on that machine can't sign commits yet. Update it there.")
			}
			title, body := "Committed", msg
			if push {
				title = "Committed & pushed"
			}
			if sha != "" {
				body = sha + " — " + msg
			}
			st.PushToast(state.ToastSuccess, title, body)
		}
		if st.HubEpoch() == epoch {
			s.Load(st, run, threadID)
		} else {
			s.Loaded.Set(false) // It is read again when its hub is back.
		}
	})
}

func (t Target) push(ctx context.Context, hub state.Backend) error {
	var res protocol.OKResult
	return hub.Call(ctx, protocol.MethodGitPush, protocol.GitPushParams{HostID: t.HostID, WorktreePath: t.WorktreePath, ThreadID: t.ThreadID, Branch: t.Branch, SetUpstream: true}, &res)
}

// Push pushes the thread's branch.
func (s *State) Push(st *state.AppState, run state.RunCall, threadID string) {
	if !s.start(Pushing) {
		return
	}
	target, hub := TargetOf(st, threadID), st.PinHub()
	run(timeout, func(ctx context.Context) error { return target.push(ctx, hub) }, func(err error) {
		s.end()
		if err != nil {
			s.ActionErr.Set(err.Error())
			st.PushToast(state.ToastError, "Push failed", err.Error())
			return
		}
		body := "Pushed current branch to origin"
		if target.Branch != "" {
			body = fmt.Sprintf("Pushed %s to origin", target.Branch)
		}
		st.PushToast(state.ToastSuccess, "Pushed", body)
	})
}

// SuggestPRTitle writes a title for a pull request, if there is none.
func (s *State) SuggestPRTitle(st *state.AppState, threadID string) {
	if strings.TrimSpace(s.PRTitle.Peek()) != "" {
		return
	}
	target := TargetOf(st, threadID)
	if target.ThreadTitle != "" {
		s.PRTitle.Set(target.ThreadTitle)
	} else if target.Branch != "" {
		s.PRTitle.Set(target.Branch)
	}
}

// CreatePR opens a pull request with PRTitle, PRBody and PRDraft. ok runs if
// that went well.
func (s *State) CreatePR(st *state.AppState, run state.RunCall, threadID string, ok func()) {
	title := strings.TrimSpace(s.PRTitle.Peek())
	if title == "" && !s.Busy.Peek() {
		s.ActionErr.Set("Pull request title is required.")
		return
	}
	if !s.start(CreatingPR) {
		return
	}
	target, hub, epoch := TargetOf(st, threadID), st.PinHub(), st.HubEpoch()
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
	run(timeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodPRCreate, params, &created)
	}, func(err error) {
		s.end()
		if err != nil {
			s.ActionErr.Set(err.Error())
			st.PushToast(state.ToastError, "Create PR failed", err.Error())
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
		st.PushToast(state.ToastSuccess, toast, body)
	})
}
