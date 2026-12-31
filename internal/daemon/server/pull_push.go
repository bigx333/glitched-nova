package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

// pushForPR pushes the branch of a pull request that is to be opened. GitHub
// only has what was pushed, so without this it would open one without the
// newest commits, or none. If the push fails, no pull request is opened.
func (s *Server) pushForPR(ctx context.Context, p *protocol.PRCreateParams) (pushed string, uncommitted int, err error) {
	dir, err := s.resolveWorktreePath(ctx, p.RepoPath, p.ThreadID)
	if err != nil {
		return "", 0, err
	}
	d, err := s.git.PullDraft(ctx, dir, p.HeadBranch, p.BaseBranch)
	var failed *git.GitError
	if errors.As(err, &failed) && strings.Contains(failed.Stderr, "not a git repository") {
		return "", 0, nil // gh says what it needs.
	}
	if err != nil {
		return "", 0, s.gitRefused(ctx, err)
	}
	p.HeadBranch = d.Branch
	if !d.Local {
		return "", 0, nil
	}
	if d.Branch == d.Base {
		return "", 0, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("Nothing was pushed: %s is the branch that the pull request would go into. Commit to a branch of its own first.", d.Base), false)
	}
	if d.Known && d.Commits == 0 {
		why := fmt.Sprintf("Nothing was pushed: %s has no commits that %s doesn't have.", d.Branch, d.Base)
		if d.Uncommitted > 0 {
			why += " " + protocol.CountOf(d.Uncommitted, "file") + " uncommitted. Commit first."
		}
		return "", 0, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, why, false)
	}
	if err := s.git.PushForPull(git.Asked(ctx), dir, d); err != nil {
		return "", 0, fmt.Errorf("no pull request was created, as pushing %s failed: %w", d.Branch, s.gitRefused(ctx, err))
	}
	return d.Branch, d.Uncommitted, nil
}
