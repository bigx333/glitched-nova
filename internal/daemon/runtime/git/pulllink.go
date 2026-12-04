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
	ThreadID       string
	ParentThreadID string
	Branch         string
	WorktreePath   string
}

// maxLinkCommits caps how many branch-only commits are scanned per candidate.
const maxLinkCommits = 200

// LinkPullsToThreads fills LinkedThreadID on pulls that belong to a candidate
// thread. A thread's revisions are its recorded Branch plus whatever its
// worktree has checked out now (crews often switch or create branches in
// place). A pull matches when its head branch is one of those branch names,
// or when its head commit is among the commits those revisions have on top of
// the long-lived branches: defaultBranch, any PR base that is not itself some
// PR's head, and any base a merged PR landed in unless an open PR still has it
// as head. Open stacked PR bases are therefore not subtracted, and the closest
// thread (fewest commits from its tip) wins; ties stay unlinked.
//
// Two guards keep integration branches (such as develop) from being credited
// to crews cut from them: a SHA match is dropped when the PR's head is already
// in its own base, and a PR whose head branch has merged PRs landed in it
// (develop in a develop->main release PR) only matches a thread's exact tip.
//
// Threads sharing a worktree or branch (side threads and crews inherit their
// parent's) defer to the one whose parent is not in the sharing group; with no
// single such root, a shared branch name is ambiguous and links nothing.
func (r *Runner) LinkPullsToThreads(ctx context.Context, repoPath, defaultBranch string, pulls []protocol.PullRequest, cands []PullLinkCandidate) {
	if len(cands) == 0 || !slices.ContainsFunc(pulls, func(pr protocol.PullRequest) bool { return pr.LinkedThreadID == "" }) {
		return
	}
	cands = slices.Clone(cands)
	slices.SortFunc(cands, func(a, b PullLinkCandidate) int { return strings.Compare(a.ThreadID, b.ThreadID) })

	heads := map[string]bool{}
	openHeads := map[string]bool{}
	for _, pr := range pulls {
		if pr.HeadBranch != "" {
			heads[pr.HeadBranch] = true
			if pr.State == protocol.PullStateOpen || pr.State == protocol.PullStateDraft {
				openHeads[pr.HeadBranch] = true
			}
		}
	}
	longLived := map[string]bool{
		"main":   true,
		"master": true,
	}
	if defaultBranch != "" {
		longLived[defaultBranch] = true
	}
	// integration marks branches merged PRs landed in. They are long-lived
	// unless an open PR still has them as head (an open stack base).
	integration := map[string]bool{}
	for _, pr := range pulls {
		if pr.BaseBranch == "" {
			continue
		}
		if pr.State == protocol.PullStateMerged {
			integration[pr.BaseBranch] = true
			if !openHeads[pr.BaseBranch] {
				longLived[pr.BaseBranch] = true
			}
			continue
		}
		if pr.LinkedThreadID == "" && !heads[pr.BaseBranch] {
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

	// A worktree's live HEAD belongs only to the root of the threads sharing it.
	sharing := map[string][]int{}
	for i, c := range cands {
		if c.WorktreePath != "" {
			path := canonicalPath(c.WorktreePath)
			sharing[path] = append(sharing[path], i)
		}
	}
	var claimOrder []string
	claims := map[string][]int{}
	claim := func(name string, i int) {
		if name == "" || longLived[name] || slices.Contains(claims[name], i) {
			return
		}
		if claims[name] == nil {
			claimOrder = append(claimOrder, name)
		}
		claims[name] = append(claims[name], i)
	}
	for i, c := range cands {
		claim(c.Branch, i)
		if c.WorktreePath == "" {
			continue
		}
		path := canonicalPath(c.WorktreePath)
		wt, ok := worktrees[path]
		if !ok || rootCandidate(cands, sharing[path]) != i {
			continue
		}
		if wt.branch != "" {
			claim(wt.branch, i)
		} else if wt.head != "" {
			revs[i] = append(revs[i], rev{sha: wt.head})
		}
	}
	// A branch name belongs to the root of its claimants. Without a single
	// root it is ambiguous: no name match, and its SHA matches tie.
	byBranch := map[string]string{}
	for _, name := range claimOrder {
		if owner := rootCandidate(cands, claims[name]); owner >= 0 {
			byBranch[name] = cands[owner].ThreadID
			revs[owner] = append(revs[owner], rev{branch: name})
			continue
		}
		for _, i := range claims[name] {
			revs[i] = append(revs[i], rev{branch: name})
		}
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
		h := best[pr.HeadSHA]
		if h == nil || h.ambiguous || (integration[pr.HeadBranch] && h.dist > 0) {
			continue
		}
		if !r.inBranch(ctx, repoPath, pr.HeadSHA, pr.BaseBranch, refs) {
			pr.LinkedThreadID = h.threadID
		}
	}
}

// rootCandidate returns the one index in group whose parent thread is not in
// the group, or -1 when there is no single such root.
func rootCandidate(cands []PullLinkCandidate, group []int) int {
	if len(group) == 1 {
		return group[0]
	}
	ids := map[string]bool{}
	for _, i := range group {
		ids[cands[i].ThreadID] = true
	}
	root := -1
	for _, i := range group {
		if p := cands[i].ParentThreadID; p != "" && ids[p] {
			continue
		}
		if root >= 0 {
			return -1
		}
		root = i
	}
	return root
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
