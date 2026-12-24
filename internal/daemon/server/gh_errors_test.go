package server

import (
	"fmt"
	"testing"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

// gh failures that retrying cannot fix reach clients as non-retryable
// unavailable, so polls such as the Overview's linked PRs stop; other gh
// failures (network, timeouts) stay git_error.
func TestMapRPCError_GHSetupFailuresAreUnavailable(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"missing":        git.ErrGHNotFound,
		"signed out":     fmt.Errorf("%w: run gh auth login", git.ErrGHNotAuthenticated),
		"no GitHub repo": fmt.Errorf("%w: no git remotes found", git.ErrGHNoGitHubRepo),
	} {
		got := mapRPCError(err)
		if got.Code != protocol.ErrCodeUnavailable || got.Retryable {
			t.Errorf("%s: mapped to %q retryable=%v, want non-retryable %q", name, got.Code, got.Retryable, protocol.ErrCodeUnavailable)
		}
	}
	if got := mapRPCError(&git.GHError{Stderr: "error connecting to api.github.com"}); got.Code != protocol.ErrCodeGitError {
		t.Errorf("gh network failure mapped to %q, want %q", got.Code, protocol.ErrCodeGitError)
	}
}
