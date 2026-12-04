package git

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"glitched-nova/internal/protocol"
)

// PullLinkCandidate is a thread whose local branch or worktree may own pull
// requests.
type PullLinkCandidate struct {
	ThreadID     string
	Branch       string
	WorktreePath string
}

// maxLinkCommits caps how many branch-only commits are scanned per candidate.
const maxLinkCommits = 200

// LinkPullsToThreads fills LinkedThreadID on pulls that belong to a candidate
// thread. A thread's revisions are its recorded Branch plus whatever its
// worktree has checked out now (crews often switch or create branches in
// place). A pull matches when its head branch is one of those branch names,
// or when its head commit is among the commits those revisions have on top of
// the long-lived branches: defaultBranch, any PR base that is not itself some
// PR's head, and any base a merged PR landed in (an integration branch such
// as develop). Open stacked PR bases are therefore not subtracted, and the
// closest thread (fewest commits from its tip) wins; ties stay unlinked. A SHA
// match is dropped when the PR's head is already in its own base branch (a PR
// merged into an integration branch that is itself some PR's head, such as
// develop in a develop->main release PR).
func (r *Runner) LinkPullsToThreads(ctx context.Context, repoPath, defaultBranch string, pulls []protocol.PullRequest, cands []PullLinkCandidate) {
	if len(cands) == 0 || !slices.ContainsFunc(pulls, func(pr protocol.PullRequest) bool { return pr.LinkedThreadID == "" }) {
		return
	}
	cands = slices.Clone(cands)
	slices.SortFunc(cands, func(a, b PullLinkCandidate) int { return strings.Compare(a.ThreadID, b.ThreadID) })

	heads := map[string]bool{}
	for _, pr := range pulls {
		if pr.HeadBranch != "" {
			heads[pr.HeadBranch] = true
		}
	}
	longLived := map[string]bool{
		"main":   true,
		"master": true,
	}
	if defaultBranch != "" {
		longLived[defaultBranch] = true
	}
	for _, pr := range pulls {
		if (pr.LinkedThreadID == "" || pr.State == protocol.PullStateMerged) && pr.BaseBranch != "" && (!heads[pr.BaseBranch] || pr.State == protocol.PullStateMerged) {
			longLived[pr.BaseBranch] = true
		}
	}

	worktrees := map[string]worktreeHead{}
	if repoPath != "" {
		worktrees = r.worktreeHeads(ctx, repoPath)
	}
	// revs[i] lists candidate i's branch names and detached HEAD SHAs.
	type rev struct {
		branch string // local branch name, or "" for a detached SHA
		sha    string
	}
	revs := make([][]rev, len(cands))
	byBranch := map[string]string{}
	ambiguousBranch := map[string]bool{}
	for i, c := range cands {
		names := []string{c.Branch}
		if c.WorktreePath != "" {
			if wt, ok := worktrees[canonicalPath(c.WorktreePath)]; ok {
				if wt.branch != "" {
					names = append(names, wt.branch)
				} else if wt.head != "" {
					revs[i] = append(revs[i], rev{sha: wt.head})
				}
			}
		}
		candSeen := map[string]bool{}
		for _, n := range names {
			if n == "" || candSeen[n] {
				continue
			}
			candSeen[n] = true
			if longLived[n] {
				continue
			}
			revs[i] = append(revs[i], rev{branch: n})
			if prev, dup := byBranch[n]; dup && prev != c.ThreadID {
				ambiguousBranch[n] = true
			} else {
				byBranch[n] = c.ThreadID
			}
		}
	}
	for n := range ambiguousBranch {
		delete(byBranch, n)
	}

	var pending []int
	for i := range pulls {
		pr := &pulls[i]
		if pr.LinkedThreadID != "" {
			continue
		}
		if id := byBranch[pr.HeadBranch]; id != "" && pr.HeadBranch != "" {
			pr.LinkedThreadID = id
			continue
		}
		if pr.HeadSHA == "" {
			continue
		}
		pending = append(pending, i)
	}
	if len(pending) == 0 || repoPath == "" {
		return
	}

	// Pre-filter candidate SHAs in one batch so merged/foreign PRs whose commits
	// do not exist locally do not trigger per-candidate rev-list subprocesses.
	var batchIn strings.Builder
	seenSHA := map[string]bool{}
	for _, i := range pending {
		sha := pulls[i].HeadSHA
		if sha != "" && !seenSHA[sha] {
			seenSHA[sha] = true
			batchIn.WriteString(sha)
			batchIn.WriteByte('\n')
		}
	}
	if batchOut, _, batchErr := r.RunWithStdin(ctx, repoPath, PriorityBackground, nil, strings.NewReader(batchIn.String()), "cat-file", "--batch-check"); batchErr == nil {
		presentSHA := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(string(batchOut)), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[1] == "commit" {
				presentSHA[fields[0]] = true
			}
		}
		filtered := pending[:0]
		for _, i := range pending {
			if presentSHA[pulls[i].HeadSHA] {
				filtered = append(filtered, i)
			}
		}
		pending = filtered
	}
	if len(pending) == 0 {
		return
	}

	out, _, err := r.Run(ctx, repoPath, PriorityBackground, nil, "for-each-ref", "--format=%(refname)", "refs/heads", "refs/remotes")
	if err != nil {
		return
	}
	refs := map[string]bool{}
	var excludes []string
	for _, ref := range strings.Fields(string(out)) {
		refs[ref] = true
		if isBranchRef(ref, longLived) {
			excludes = append(excludes, ref)
		}
	}

	// Without a long-lived ref to subtract, history is shared with every
	// other branch, so only revision tips are safe to match.
	limit := maxLinkCommits
	if len(excludes) == 0 {
		limit = 1
	}

	type hit struct {
		threadID  string
		dist      int
		ambiguous bool
	}
	best := map[string]*hit{}
	for i, c := range cands {
		dists := map[string]int{}
		for _, rv := range revs[i] {
			target := rv.sha
			if rv.branch != "" {
				target = "refs/heads/" + rv.branch
				if !refs[target] || longLived[rv.branch] {
					continue
				}
			}
			args := []string{"rev-list", "--max-count=" + strconv.Itoa(limit), target}
			if len(excludes) > 0 {
				args = append(args, "--not")
				args = append(args, excludes...)
			}
			args = append(args, "--")
			out, _, err := r.Run(ctx, repoPath, PriorityBackground, nil, args...)
			if err != nil {
				continue
			}
			for dist, sha := range strings.Fields(string(out)) {
				if d, ok := dists[sha]; !ok || dist < d {
					dists[sha] = dist
				}
			}
		}
		for sha, dist := range dists {
			h := best[sha]
			switch {
			case h == nil || dist < h.dist:
				best[sha] = &hit{threadID: c.ThreadID, dist: dist}
			case dist == h.dist:
				h.ambiguous = true
			}
		}
	}
	for _, i := range pending {
		pr := &pulls[i]
		if h := best[pr.HeadSHA]; h != nil && !h.ambiguous && !r.inBranch(ctx, repoPath, pr.HeadSHA, pr.BaseBranch, refs) {
			pr.LinkedThreadID = h.threadID
		}
	}
}

// inBranch reports whether sha is reachable from any local or remote-tracking
// ref named branch.
func (r *Runner) inBranch(ctx context.Context, repoPath, sha, branch string, refs map[string]bool) bool {
	if branch == "" {
		return false
	}
	names := map[string]bool{branch: true}
	for ref := range refs {
		if !isBranchRef(ref, names) {
			continue
		}
		out, _, err := r.Run(ctx, repoPath, PriorityBackground, nil, "merge-base", sha, ref)
		if err == nil && strings.TrimSpace(string(out)) == sha {
			return true
		}
	}
	return false
}

type worktreeHead struct {
	branch string
	head   string
}

// worktreeHeads maps each worktree path (canonical) to its checked-out branch
// and HEAD, from one `git worktree list --porcelain`.
func (r *Runner) worktreeHeads(ctx context.Context, repoPath string) map[string]worktreeHead {
	res := map[string]worktreeHead{}
	out, _, err := r.Run(ctx, repoPath, PriorityBackground, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return res
	}
	var path string
	var cur worktreeHead
	flush := func() {
		if path != "" {
			res[path] = cur
		}
		path, cur = "", worktreeHead{}
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "worktree "):
			flush()
			path = canonicalPath(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "HEAD "):
			cur.head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		}
	}
	flush()
	return res
}

// isBranchRef reports whether ref is refs/heads/<name> or
// refs/remotes/<remote>/<name> for a name in names.
func isBranchRef(ref string, names map[string]bool) bool {
	if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return names[name]
	}
	if rest, ok := strings.CutPrefix(ref, "refs/remotes/"); ok {
		if _, name, ok := strings.Cut(rest, "/"); ok {
			return names[name]
		}
	}
	return false
}
