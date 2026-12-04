package git

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"glitched-nova/internal/protocol"
)

// PullLinkCandidate is a thread whose local branch may own pull requests.
type PullLinkCandidate struct {
	ThreadID string
	Branch   string
}

// maxLinkCommits caps how many branch-only commits are scanned per candidate.
const maxLinkCommits = 200

// LinkPullsToThreads fills LinkedThreadID on pulls that belong to a candidate
// thread's branch. A pull matches when its head branch equals the thread
// branch, or when its head commit is one of the commits only that branch has
// (not reachable from any PR base branch). The SHA rule covers pushes under a
// different remote name (`git push origin HEAD:other-name`) without linking PRs
// that are already merged into the base. Ambiguous SHA matches stay unlinked.
func (r *Runner) LinkPullsToThreads(ctx context.Context, repoPath string, pulls []protocol.PullRequest, cands []PullLinkCandidate) {
	cands = slices.Clone(cands)
	slices.SortFunc(cands, func(a, b PullLinkCandidate) int { return strings.Compare(a.ThreadID, b.ThreadID) })
	byBranch := make(map[string]string, len(cands))
	for _, c := range cands {
		if c.Branch != "" && byBranch[c.Branch] == "" {
			byBranch[c.Branch] = c.ThreadID
		}
	}

	var pending []int
	bases := map[string]bool{}
	for i := range pulls {
		pr := &pulls[i]
		if pr.LinkedThreadID != "" {
			continue
		}
		if id := byBranch[pr.HeadBranch]; id != "" && pr.HeadBranch != "" {
			pr.LinkedThreadID = id
			continue
		}
		if pr.HeadSHA != "" {
			pending = append(pending, i)
			if pr.BaseBranch != "" {
				bases[pr.BaseBranch] = true
			}
		}
	}
	if len(pending) == 0 || repoPath == "" {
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
		if isBaseRef(ref, bases) {
			excludes = append(excludes, ref)
		}
	}
	excluded := map[string]bool{}
	for _, ref := range excludes {
		excluded[ref] = true
	}

	// Without a base ref to subtract, history is shared with every other
	// branch, so only the branch tip is safe to match.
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
	for _, c := range cands {
		ref := "refs/heads/" + c.Branch
		if c.Branch == "" || byBranch[c.Branch] != c.ThreadID || !refs[ref] || excluded[ref] {
			continue
		}
		args := []string{"rev-list", "--max-count=" + strconv.Itoa(limit), ref}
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
			h := best[sha]
			switch {
			case h == nil || dist < h.dist:
				best[sha] = &hit{threadID: c.ThreadID, dist: dist}
			case dist == h.dist && h.threadID != c.ThreadID:
				h.ambiguous = true
			}
		}
	}
	for _, i := range pending {
		if h := best[pulls[i].HeadSHA]; h != nil && !h.ambiguous {
			pulls[i].LinkedThreadID = h.threadID
		}
	}
}

// isBaseRef reports whether ref is refs/heads/<base> or refs/remotes/<remote>/<base>.
func isBaseRef(ref string, bases map[string]bool) bool {
	if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return bases[name]
	}
	if rest, ok := strings.CutPrefix(ref, "refs/remotes/"); ok {
		if _, name, ok := strings.Cut(rest, "/"); ok {
			return bases[name]
		}
	}
	return false
}
