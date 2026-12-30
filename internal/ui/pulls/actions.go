package pulls

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

// IsOpen says that pr can still be merged or closed.
func IsOpen(pr *protocol.PullRequest) bool {
	return pr.State == protocol.PullStateOpen || pr.State == protocol.PullStateDraft
}

// Busy, Commenting, Reviewing, StartingThread and Creating say that such a
// call is under way.
func (m *State) Busy(prID string) func() bool       { return m.sending.Has("pr-" + prID) }
func (m *State) Commenting(prID string) func() bool { return m.sending.Has("comment-" + prID) }
func (m *State) Reviewing(prID string) func() bool  { return m.sending.Has("review-" + prID) }
func (m *State) StartingThread(prID string) func() bool {
	return m.sending.Has("thread-" + prID)
}
func (m *State) Creating() func() bool { return m.sending.Has("create") }

// Merge squashes and merges a pull request.
func (m *State) Merge(st *state.AppState, prID string) {
	pr := Find(st, prID)
	if pr == nil {
		return
	}
	num := pr.Number
	repoPath, ok := repoFor(st, pr)
	if !ok {
		return
	}
	m.sending.RunOnHub(st, "pr-"+prID, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodPRMerge, protocol.PRMergeParams{
			RepoPath: repoPath,
			Number:   num,
			Method:   "squash",
		}, nil)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Merge failed", err.Error())
			return
		}
		if pr := Find(st, prID); pr != nil {
			pr.State = protocol.PullStateMerged
			pr.Draft = false
			pr.UpdatedAt = time.Now()
			st.Touch(state.DomainData)
		}
		st.PushToast(state.ToastSuccess, "Pull request merged", fmt.Sprintf("#%d merged", num))
	})
}

// Action is a change of a pull request's state.
type Action string

const (
	Ready  Action = "ready"
	Draft  Action = "draft"
	Close  Action = "close"
	Reopen Action = "reopen"
)

// Do makes a pull request ready, a draft, closed or open again.
func (m *State) Do(st *state.AppState, prID string, action Action) {
	pr := Find(st, prID)
	if pr == nil {
		return
	}
	num := pr.Number
	repoPath, ok := repoFor(st, pr)
	if !ok {
		return
	}
	failed := "Action failed"
	switch action {
	case Close:
		failed = "Close failed"
	case Reopen:
		failed = "Reopen failed"
	}
	var updated protocol.PullRequest
	m.sending.RunOnHub(st, "pr-"+prID, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
			RepoPath: repoPath,
			Number:   num,
			Action:   string(action),
		}, &updated)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, failed, err.Error())
			return
		}
		pr := Find(st, prID)
		if pr == nil {
			return
		}
		switch {
		case updated.ID != "":
			mergePullUpdate(pr, updated)
		case action == Ready:
			pr.Draft, pr.State = false, protocol.PullStateOpen
		case action == Draft:
			pr.Draft, pr.State = true, protocol.PullStateDraft
		case action == Close:
			pr.State = protocol.PullStateClosed
		case action == Reopen:
			pr.State = protocol.PullStateOpen
		}
		st.Touch(state.DomainData)
	})
}

// PostComment sends what is written as a comment.
func (m *State) PostComment(st *state.AppState, prID string) {
	draft := m.Drafts(prID).Comment
	if body := strings.TrimSpace(draft.Peek()); body != "" {
		m.comment(st, prID, "comment-"+prID, body, "", func() { clearSent(draft, body) })
	}
}

// FileDraft names what is being written about one file, for Drafts and
// Commenting.
func FileDraft(prID, path string) string { return prID + "?" + path }

// PostFileComment sends what is written about the file path.
func (m *State) PostFileComment(st *state.AppState, prID, path string) {
	draft := m.Drafts(FileDraft(prID, path)).Comment
	if body := strings.TrimSpace(draft.Peek()); body != "" {
		m.comment(st, prID, "comment-"+FileDraft(prID, path), body, path, func() { clearSent(draft, body) })
	}
}

// comment posts body about a pull request, or about its file path.
func (m *State) comment(st *state.AppState, prID, key, body, path string, sent func()) {
	pr := Find(st, prID)
	if pr == nil {
		return
	}
	if path != "" && m.DiffFile(prID, path) == nil {
		st.PushToast(state.ToastWarning, "Comment not sent", path+" is no longer part of this pull request. Your text is still there.")
		return
	}
	num := pr.Number
	repoPath, ok := repoFor(st, pr)
	if !ok {
		return
	}
	var created protocol.PullComment
	m.send(st, key, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodPRComment, protocol.PRCommentParams{
			RepoPath: repoPath,
			Number:   num,
			Body:     body,
			Path:     path,
		}, &created)
	}, sent, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Comment failed", err.Error())
			return
		}
		if created.ID == "" {
			created = protocol.PullComment{
				ID:        fmt.Sprintf("prc-%d", time.Now().UnixNano()),
				Author:    cmp.Or(strings.TrimSpace(st.Preferences.UserName), "local"),
				Body:      body,
				Path:      path,
				CreatedAt: time.Now(),
				UpdatedAt: time.Now(),
			}
		}
		m.Comments[prID] = append(m.Comments[prID], created)
		m.CommentsRev.Set(m.CommentsRev.Peek() + 1)
		where := fmt.Sprintf("#%d", num)
		if path != "" {
			where = path + " on " + where
		}
		st.PushToast(state.ToastSuccess, "Comment posted", where)
	})
}

// SubmitReview sends the review that is written. One that is only a comment
// is about the file path, if there is one.
func (m *State) SubmitReview(st *state.AppState, prID, path string) {
	drafts := m.Drafts(prID)
	body := strings.TrimSpace(drafts.Review.Peek())
	ev := []string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}[drafts.Event.Peek()]
	if ev == "COMMENT" && body == "" {
		return
	}
	if ev == "COMMENT" && path != "" {
		m.comment(st, prID, "review-"+prID, body, path, func() { clearSent(drafts.Review, body) })
		return
	}
	pr := Find(st, prID)
	if pr == nil {
		return
	}
	num := pr.Number
	repoPath, ok := repoFor(st, pr)
	if !ok {
		return
	}
	var rev protocol.PullReview
	m.send(st, "review-"+prID, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodPRReview, protocol.PRReviewParams{
			RepoPath: repoPath,
			Number:   num,
			Event:    ev,
			Body:     body,
		}, &rev)
	}, func() { clearSent(drafts.Review, body) }, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Review failed", err.Error())
			return
		}
		if pr := Find(st, prID); pr != nil && rev.ID != "" {
			pr.Reviews = append(pr.Reviews, rev)
			st.Touch(state.DomainData)
		}
		drafts.Event.Set(0)
		st.PushToast(state.ToastSuccess, "Review submitted", fmt.Sprintf("%s on #%d", ev, num))
	})
}

// StartThread starts a thread on the pull request, with what is written to
// Nova as its prompt, and calls open with it.
func (m *State) StartThread(st *state.AppState, prID string, open func(threadID string)) {
	cur := Find(st, prID)
	if cur == nil {
		return
	}
	draft := m.Drafts(prID).Chat
	written := strings.TrimSpace(draft.Peek())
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
	m.send(st, "thread-"+prID, func(ctx context.Context, hub state.Backend) error {
		var err error
		created, err = hub.CreateThread(ctx, params)
		return err
	}, func() {
		if created.ID != "" {
			clearSent(draft, written)
		}
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Failed to start thread", err.Error())
			return
		}
		if created.ID == "" {
			st.PushToast(state.ToastError, "Failed to start thread", "daemon returned empty thread ID")
			return
		}
		st.UpsertThread(created)
		if pr := Find(st, prID); pr != nil && pr.LinkedThreadID == "" {
			// A thread that made the pull request stays its own.
			pr.LinkedThreadID = created.ID
			st.Touch(state.DomainData)
		}
		open(created.ID)
	})
}

// Create opens the pull request that is written, and calls done with its id,
// or with "" if the hub gave none.
func (m *State) Create(st *state.AppState, done func(prID string)) {
	title := strings.TrimSpace(m.NewTitle.Peek())
	if title == "" {
		return
	}
	projectID, repoPath := m.NewProject.Peek(), ""
	for _, pr := range st.Projects {
		if pr.ID == projectID && NoPullsFrom(st, pr) == "" {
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
		Body:       m.NewBody.Peek(),
		HeadBranch: cmp.Or(strings.TrimSpace(m.NewHead.Peek()), "HEAD"),
		BaseBranch: cmp.Or(strings.TrimSpace(m.NewBase.Peek()), "main"),
		Draft:      m.NewDraft.Peek(),
	}
	var created protocol.PullRequest
	var refreshed protocol.PRListResult
	var refreshedOK bool
	m.send(st, "create", func(ctx context.Context, hub state.Backend) error {
		if err := hub.Call(ctx, protocol.MethodPRCreate, params, &created); err != nil {
			return err
		}
		if res, err := hub.ListPulls(ctx, protocol.PRListParams{RepoPath: repoPath, Refresh: true}); err == nil {
			refreshed = res
			refreshedOK = true
		}
		return nil
	}, func() {
		clearSent(m.NewTitle, title)
		clearSent(m.NewBody, strings.TrimSpace(params.Body))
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
		}
		done(created.ID)
		st.Touch(state.DomainData)
		st.PushToast(state.ToastSuccess, "Pull request created", cmp.Or(strings.TrimSpace(created.ID), title))
	})
}

// NoPullsFrom says why no pull request can be opened from a project, or "".
func NoPullsFrom(st *state.AppState, pr protocol.Project) string {
	switch {
	case st.IsRemoteHost(pr.HostID):
		return "on another machine"
	case pr.RootPath == "":
		return "has no folder"
	}
	return ""
}

// ChooseNewProject takes the base branch of a project, but not over one
// that was typed.
func (m *State) ChooseNewProject(st *state.AppState, id string) {
	m.NewProject.Set(id)
	base := "main"
	if i := slices.IndexFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == id }); i >= 0 {
		base = cmp.Or(strings.TrimSpace(st.Projects[i].DefaultBranch), base)
	}
	if cur := strings.TrimSpace(m.NewBase.Peek()); cur == "" || cur == cmp.Or(strings.TrimSpace(m.autoBase), "main") {
		m.NewBase.Set(base)
	}
	m.autoBase = base
}

// Guide returns the walkthrough of pr in Markdown.
func Guide(pr *protocol.PullRequest) string {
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
	return guide
}
