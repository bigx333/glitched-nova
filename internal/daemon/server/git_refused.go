package server

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

var (
	usedByWorktree = regexp.MustCompile(`'([^'\n]+)' is already (?:used by worktree|checked out) at '([^'\n]+)'`)
	overwrittenBy  = regexp.MustCompile(`(?s)following (?:untracked working tree )?files would be overwritten by \w+:\n(.*?)\nPlease`)
)

// gitRefused says why git didn't commit, push or switch, without the command
// that Nova ran: in a sentence of Nova's where the user can do something about
// it, else in git's own words.
func (s *Server) gitRefused(ctx context.Context, err error) error {
	var failed *git.GitError
	if !errors.As(err, &failed) {
		return err
	}
	said := strings.TrimSpace(failed.Stderr)
	if said == "" {
		return err
	}
	switch {
	case strings.Contains(said, "Please tell me who you are"):
		return refuse(protocol.ErrCodeGitError, "Git doesn't know who commits on %s. Enter your name and email in Settings, under Profile.", s.machineName(ctx, ""))
	case overwrittenBy.MatchString(said):
		files := strings.Split(overwrittenBy.FindStringSubmatch(said)[1], "\n")
		for i := range files {
			files[i] = strings.TrimSpace(files[i])
		}
		return refuse(protocol.ErrCodeGitError, "Uncommitted changes would be lost: %s. Commit them first.", strings.Join(files, ", "))
	case usedByWorktree.MatchString(said):
		m := usedByWorktree.FindStringSubmatch(said)
		return refuse(protocol.ErrCodeGitError, "%s is already checked out in %s.", m[1], m[2])
	case strings.Contains(said, "(fetch first)"), strings.Contains(said, "(non-fast-forward)"):
		return refuse(protocol.ErrCodeGitError, "The branch on the remote has commits that aren't here. Pull them first, then push again.")
	case strings.Contains(said, "'origin' does not appear to be a git repository"):
		return refuse(protocol.ErrCodeGitError, "This repository has no remote to push to.")
	}
	return protocol.NewRPCError(protocol.ErrCodeGitError, strings.TrimPrefix(strings.TrimPrefix(said, "fatal: "), "error: "), false)
}
