package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (e *Engine) placeFreshSubagent(ctx context.Context, parent protocol.Thread, t *protocol.Thread, d *store.SubagentState, p protocol.SubagentStartParams) (func(), error) {
	if e.git == nil || e.worktrees == nil {
		return nil, errors.New("git worktrees unavailable")
	}
	repo := e.resolveThreadCwd(ctx, parent)
	ident, err := e.git.CheckoutIdentity(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("fresh placement requires a git checkout: %w", err)
	}
	d.RepoFullName = ident.RepoFullName
	base := strings.TrimSpace(p.BaseBranch)
	var ref string
	if p.StackOn != "" {
		if base != "" {
			return nil, fmt.Errorf("%w: choose stackOn or baseBranch", store.ErrInvalidInput)
		}
		sibling, err := e.ResolveSubagent(ctx, parent.ID, p.StackOn)
		if err != nil {
			return nil, err
		}
		if sibling.ID == t.ID || sibling.ParentThreadID != parent.ID || sibling.Subagent.Placement != protocol.SubagentPlacementFresh || sibling.ProjectID != t.ProjectID {
			return nil, fmt.Errorf("%w: stackOn requires a fresh sibling", store.ErrInvalidInput)
		}
		base = sibling.Branch
		sha, err := e.git.ResolveRev(ctx, repo, "refs/heads/"+base)
		if err != nil || base == "" {
			return nil, errors.New("sibling branch is unavailable")
		}
		pushed, err := e.git.ResolveRev(ctx, repo, "refs/remotes/origin/"+base)
		if err != nil || pushed != sha {
			state, err := e.store.GetSubagentState(ctx, sibling.ID)
			if err != nil || state.PushedSHA != sha {
				return nil, errors.New("push the sibling branch before stacking on it")
			}
		}
		d.StackOnThreadID = sibling.ID
		ref = sha
	} else if base == "" {
		if parent.Subagent != nil {
			base = parent.Subagent.BaseBranch
		}
		if base == "" && parent.WorktreePath != "" {
			if wt, err := e.store.GetWorktreeByPath(ctx, parent.WorktreePath); err == nil {
				base = wt.BaseBranch
			}
		}
		if base == "" && parent.ProjectID != "" {
			if project, err := e.store.GetProject(ctx, parent.ProjectID); err == nil {
				base = project.DefaultBranch
			}
		}
		base = firstNonEmpty(base, ident.DefaultBranch, ident.Branch)
	}
	base = strings.TrimPrefix(base, "origin/")
	if base == "" || strings.HasPrefix(base, "-") || strings.ContainsAny(base, "\r\n\x00") {
		return nil, errors.New("invalid base branch")
	}
	if _, err := e.git.RunText(ctx, repo, git.PriorityInteractive, nil, "check-ref-format", "refs/heads/"+base); err != nil {
		return nil, fmt.Errorf("invalid base branch: %w", err)
	}
	if ref == "" {
		ref = "refs/remotes/origin/" + base
		if _, err := e.git.ResolveRev(ctx, repo, ref); err != nil {
			ref = "refs/heads/" + base
			if _, err := e.git.ResolveRev(ctx, repo, ref); err != nil {
				return nil, fmt.Errorf("base branch %q is unavailable", base)
			}
		}
	}
	d.BaseBranch = base
	name := "subagent-" + strings.TrimPrefix(t.ID, "thr_")
	branch := "nova/" + name
	wt, err := e.worktrees.Ensure(ctx, git.EnsureWorktreeParams{RepoPath: ident.Path, ThreadID: t.ID, ProjectID: t.ProjectID, Name: name, Branch: branch, BaseBranch: ref, NoRift: true})
	if err != nil {
		return nil, err
	}
	if wt.Branch != branch || wt.Path == ident.Path {
		return nil, errors.New("unexpected worktree or branch")
	}
	wt.BaseBranch = base
	cleanup := func() {
		if err := e.worktrees.Delete(context.Background(), wt.RepoPath, wt.Path, git.DeleteOptions{Unused: true, DeleteBranch: true}); err == nil {
			_ = e.store.DeleteWorktree(context.Background(), wt.ID)
		}
	}
	if _, err := e.store.UpsertWorktree(ctx, wt); err != nil {
		cleanup()
		return nil, err
	}
	t.WorktreePath = wt.Path
	t.WorktreeMode = "worktree"
	t.Branch = branch
	return cleanup, nil
}

func (e *Engine) managedSubagentWorktree(ctx context.Context, t protocol.Thread) (protocol.Worktree, error) {
	if t.Subagent == nil || t.Subagent.Placement != protocol.SubagentPlacementFresh || t.WorktreeMode != "worktree" || t.WorktreePath == "" || t.Branch == "" || e.git == nil {
		return protocol.Worktree{}, fmt.Errorf("%w: expected a fresh subagent", store.ErrInvalidInput)
	}
	wt, err := e.store.GetWorktreeByPath(ctx, t.WorktreePath)
	if err != nil {
		return wt, err
	}
	if wt.ThreadID != t.ID || wt.Branch != t.Branch || wt.BaseBranch != t.Subagent.BaseBranch || wt.ProjectID != t.ProjectID || wt.Path == wt.RepoPath {
		return wt, errors.New("subagent does not own this worktree")
	}
	return wt, nil
}

func (e *Engine) SubagentDiff(ctx context.Context, p protocol.SubagentDiffParams) (protocol.GitDiffResult, error) {
	t, err := e.ResolveSubagent(ctx, p.ParentThreadID, p.Ref)
	if err != nil {
		return protocol.GitDiffResult{}, err
	}
	wt, err := e.managedSubagentWorktree(ctx, t)
	if err != nil {
		return protocol.GitDiffResult{}, err
	}
	ref := "refs/remotes/origin/" + wt.BaseBranch
	if _, err := e.git.ResolveRev(ctx, wt.Path, ref); err != nil {
		ref = "refs/heads/" + wt.BaseBranch
	}
	base, err := e.git.MergeBase(ctx, wt.Path, ref, "HEAD")
	if err != nil {
		return protocol.GitDiffResult{}, err
	}
	diff, err := e.git.DiffWorkingTree(ctx, wt.Path, base, p.Path)
	diff.Scope = protocol.DiffScopePRPreview
	if p.Path == "" {
		for i := range diff.Files {
			f := &diff.Files[i]
			name := strings.ToLower(filepath.Base(f.Path))
			switch name {
			case "go.sum", "go.work.sum", "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "bun.lockb", "packages.lock.json", "deno.lock", "composer.lock", "yarn.lock":
			default:
				if !strings.HasSuffix(name, ".lock") {
					continue
				}
			}
			f.Patch, f.OldContent, f.NewContent = "", "", ""
			f.Truncated = true
		}
	}
	return diff, err
}

type SubagentPRCreator func(context.Context, protocol.PRCreateParams) (protocol.PullRequest, error)
type SubagentPRDetailer func(context.Context, string, int, string) (protocol.PullRequest, error)

// OpenSubagentPR is reachable only through the full-scope RPC. All paths,
// refs and the repository identity are derived from the owned placement.
func (e *Engine) OpenSubagentPR(ctx context.Context, p protocol.SubagentOpenPRParams, create SubagentPRCreator, detail SubagentPRDetailer) (protocol.PullRequest, error) {
	var pr protocol.PullRequest
	t, err := e.ResolveSubagent(ctx, p.ParentThreadID, p.Ref)
	if err != nil {
		return pr, err
	}
	unlock := e.threadLocks.Lock(t.ID)
	defer unlock()
	t, err = e.ResolveSubagent(ctx, p.ParentThreadID, t.ID)
	if err != nil {
		return pr, err
	}
	if e.threadBusy(t) || t.ActiveRunID != "" || t.Subagent.Status == protocol.SubagentStatusWaiting {
		return pr, errors.New("wait for the subagent and its children to finish before publishing")
	}
	wt, err := e.managedSubagentWorktree(ctx, t)
	if err != nil {
		return pr, err
	}
	d, err := e.store.GetSubagentState(ctx, t.ID)
	if err != nil {
		return pr, err
	}
	ident, err := e.git.CheckoutIdentity(ctx, wt.Path)
	if err != nil {
		return pr, err
	}
	// Backfill verified repo identity for fresh worktrees adopted by migration v14.
	if d.RepoFullName == "" && ident.RepoFullName != "" && wt.RepoPath != "" {
		if repoIdent, rerr := e.git.CheckoutIdentity(ctx, wt.RepoPath); rerr == nil && strings.EqualFold(repoIdent.RepoFullName, ident.RepoFullName) {
			if serr := e.store.EnsureSubagentPublication(ctx, t.ID, ident.RepoFullName); serr != nil {
				return pr, serr
			}
			d.RepoFullName = ident.RepoFullName
		}
	}
	if d.RepoFullName == "" || ident.RepoFullName != d.RepoFullName || ident.Path != wt.Path || !ident.IsWorktree || ident.Branch != wt.Branch || wt.BaseBranch == wt.Branch {
		return pr, errors.New("cannot verify subagent repository or branch")
	}
	publisher := PRGitPublisher{Runner: e.git}
	a := protocol.PRAutopilot{RepoFullName: d.RepoFullName, HeadBranch: wt.Branch}
	st, err := publisher.status(ctx, wt.Path, a)
	if err != nil {
		return pr, err
	}
	// ls-remote uses the fetch URL, which may differ from the push URL.
	fetchURL, err := e.git.RunText(ctx, wt.Path, git.PriorityInteractive, nil, "remote", "get-url", "--all", "origin")
	if err != nil || !matchesGitHubOrigin(fetchURL, d.RepoFullName) {
		return pr, errors.New("origin does not fetch from this GitHub repository")
	}
	// Use only commits reachable from the actual origin base as the exclusion
	// range. A locally advanced base could conceal unpublished private files.
	remote, err := e.git.RunText(ctx, wt.Path, git.PriorityInteractive, nil, "ls-remote", "--heads", "origin", "refs/heads/"+wt.BaseBranch, "refs/heads/"+wt.Branch)
	if err != nil {
		return pr, err
	}
	var base, head string
	for _, line := range strings.Split(remote, "\n") {
		sha, ref, _ := strings.Cut(line, "\t")
		switch ref {
		case "refs/heads/" + wt.BaseBranch:
			base = sha
		case "refs/heads/" + wt.Branch:
			head = sha
		}
	}
	if !commitID.MatchString(base) {
		return pr, errors.New("base branch is not published on origin")
	}
	if head != "" && head != d.PushedSHA {
		return pr, errors.New("origin branch already exists or changed since the last push")
	}
	if _, err := e.git.MergeBase(ctx, wt.Path, base, "HEAD"); err != nil {
		return pr, errors.New("fetch the verified origin base before publishing")
	}
	// Refuse to publish commits hidden from SubagentDiff when the local or
	// remote-tracking base ref diverges ahead of the verified origin base.
	previewRef := "refs/remotes/origin/" + wt.BaseBranch
	if _, rerr := e.git.ResolveRev(ctx, wt.Path, previewRef); rerr != nil {
		previewRef = "refs/heads/" + wt.BaseBranch
	}
	if previewBase, perr := e.git.ResolveRev(ctx, wt.Path, previewRef); perr == nil && previewBase != base {
		if mb, merr := e.git.MergeBase(ctx, wt.Path, previewBase, "HEAD"); merr == nil && mb != "" {
			if _, ancErr := e.git.RunText(ctx, wt.Path, git.PriorityInteractive, nil, "merge-base", "--is-ancestor", mb, base); ancErr != nil {
				return pr, errors.New("base branch contains unpublished commits not on origin; reconcile base before publishing")
			}
		}
	}
	// Verify any previously linked PR is still open against the expected branches
	// before committing or pushing follow-up work.
	var refreshedPR *protocol.PullRequest
	if existing := t.Subagent.PullRequest; existing != nil {
		if detail == nil {
			return pr, errors.New("cannot refresh linked pull request")
		}
		live, derr := detail(ctx, wt.Path, existing.Number, d.RepoFullName)
		if derr != nil {
			return pr, fmt.Errorf("refresh linked PR #%d: %w", existing.Number, derr)
		}
		if live.Number != existing.Number || (live.RepoFullName != "" && !strings.EqualFold(live.RepoFullName, d.RepoFullName)) {
			return pr, errors.New("linked pull request does not match this repository")
		}
		if live.State != protocol.PullStateOpen && live.State != protocol.PullStateDraft {
			return pr, fmt.Errorf("linked pull request #%d is %s; cannot push follow-up commits", live.Number, live.State)
		}
		if (live.HeadBranch != "" && live.HeadBranch != wt.Branch) || (live.BaseBranch != "" && live.BaseBranch != wt.BaseBranch) {
			return pr, fmt.Errorf("linked pull request #%d targets unexpected branches (%s -> %s)", live.Number, live.HeadBranch, live.BaseBranch)
		}
		refreshedPR = &live
	}
	if err := publisher.rejectForbiddenPaths(ctx, wt.Path, base, ""); err != nil {
		return pr, err
	}
	if err := publisher.rejectForbiddenPaths(ctx, wt.Path, base, ident.HeadSHA); err != nil {
		return pr, err
	}
	sha := ident.HeadSHA
	if !st.Clean {
		sha, err = e.git.Commit(git.Asked(ctx), wt.Path, firstNonEmpty(p.CommitMessage, p.Title, t.Title), nil)
		if err != nil {
			return pr, err
		}
	}
	if !commitID.MatchString(sha) || sha == base {
		return pr, errors.New("no subagent commits to publish")
	}
	if err := publisher.rejectForbiddenPaths(ctx, wt.Path, base, sha); err != nil {
		return pr, err
	}
	checked, err := publisher.status(ctx, wt.Path, a)
	if err != nil {
		return pr, err
	}
	if checked.HeadSHA != sha || checked.Branch != wt.Branch || !checked.Clean {
		return pr, errors.New("worktree changed while preparing publication")
	}
	if head != sha {
		if err := e.git.PushRef(git.Asked(ctx), wt.Path, git.PriorityInteractive, "origin", sha+":refs/heads/"+wt.Branch, "--no-follow-tags"); err != nil {
			return pr, err
		}
		if err := e.store.RecordSubagentPublication(context.WithoutCancel(ctx), t.ID, sha, nil); err != nil {
			return pr, err
		}
	}
	if refreshedPR != nil {
		pr = *refreshedPR
	} else {
		pr, err = create(ctx, protocol.PRCreateParams{VerifiedRepo: d.RepoFullName, ThreadID: t.ID, RepoPath: wt.Path, HeadBranch: wt.Branch, BaseBranch: wt.BaseBranch, Title: firstNonEmpty(p.Title, t.Title), Body: p.Body, Draft: p.Draft})
		if err != nil {
			return pr, err
		}
	}
	pr.HeadSHA = sha
	pr.LinkedThreadID = t.ID
	if err := e.store.RecordSubagentPublication(context.WithoutCancel(ctx), t.ID, sha, &pr); err != nil {
		return pr, err
	}
	scopes := protocol.HintScopes{ThreadID: t.ID, ProjectID: t.ProjectID, PullID: pr.ID}
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, t.ID, scopes)
	e.EmitHint(ctx, protocol.TablePullRequests, protocol.HintUpdate, pr.ID, scopes)
	return pr, nil
}

// SubagentWorkLoss says what would go with a subagent's own worktree here. It
// is empty for one that has none.
func (e *Engine) SubagentWorkLoss(ctx context.Context, t protocol.Thread) (protocol.WorkLoss, error) {
	if t.Subagent == nil || t.Subagent.Placement != protocol.SubagentPlacementFresh {
		return protocol.WorkLoss{}, nil
	}
	wt, err := e.managedSubagentWorktree(ctx, t)
	if err != nil {
		return protocol.WorkLoss{}, err
	}
	return e.worktrees.WorkLoss(ctx, wt.RepoPath, wt.Path)
}

// Archiving is reversible, including uncommitted review edits. Deletion uses
// the managed worktree record and never removes a shared workspace. It is refused
// if work would go that isn't in loseWork (protocol.WorkLoss).
func (e *Engine) CleanupSubagentWorktree(ctx context.Context, t protocol.Thread, remove bool, loseWork []string) error {
	if t.Subagent == nil || t.Subagent.Placement != protocol.SubagentPlacementFresh {
		return nil
	}
	wt, err := e.managedSubagentWorktree(ctx, t)
	if err != nil {
		return err
	}
	if remove {
		if err := e.worktrees.Delete(ctx, wt.RepoPath, wt.Path, git.DeleteOptions{LoseWork: loseWork}); err != nil {
			return err
		}
		return e.store.DeleteWorktree(ctx, wt.ID)
	}
	if err := e.worktrees.Archive(ctx, wt.Path); err != nil {
		return err
	}
	_, err = e.store.ArchiveWorktree(ctx, wt.ID)
	return err
}
