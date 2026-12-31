package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

// withLead puts lead before the message of err. Wrapping alone doesn't: of an
// error with a code, only its own message reaches the app.
func withLead(lead string, err error) error {
	var coded *protocol.RPCError
	if !errors.As(err, &coded) {
		return fmt.Errorf("%s%w", lead, err)
	}
	e := *coded
	e.Message = lead + e.Message
	return &e
}

// pushForPR pushes the branch of a pull request that is to be opened. GitHub
// only has what was pushed, so without this it would open one without the
// newest commits, or none. If the push fails, no pull request is opened.
func (s *Server) pushForPR(ctx context.Context, p *protocol.PRCreateParams) (pushed string, uncommitted int, err error) {
	dir, err := s.resolveWorktreePath(ctx, p.RepoPath, p.ThreadID)
	if err != nil {
		return "", 0, err
	}
	p.RepoPath = dir // gh works in the same folder.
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
	remote, repo, head, err := s.pulls.PullHead(ctx, dir, d.Branch)
	if err != nil {
		return "", 0, withLead("nothing was pushed, and no pull request was created: ", err)
	}
	p.VerifiedRepo, p.HeadBranch = repo, head
	if err := s.git.PushForPull(git.Asked(ctx), dir, remote, d); err != nil {
		return "", 0, withLead(fmt.Sprintf("no pull request was created, as pushing %s failed: ", d.Branch), s.gitRefused(ctx, err))
	}
	return d.Branch, d.Uncommitted, nil
}
