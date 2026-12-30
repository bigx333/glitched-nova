package state

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched-nova/internal/protocol"
)

// pullLinkScheme starts the destination of a pull request that text names.
const pullLinkScheme = "pr:"

// PullLink makes #123 and owner/repo#5 in the text of a chat links.
func PullLink(in parser.Inline) (dest string, ok bool) {
	repo, num := in.Ref()
	if num <= 0 {
		// Somebody named leads nowhere here, so the name is only text.
		return "", false
	}
	return fmt.Sprintf("%s%s#%d", pullLinkScheme, repo, num), true
}

// ParsePullLink returns the ID of the pull request that a link of PullLink names
// in the chat of a thread. #123 is of the thread's repository. If that isn't known,
// the ID is the number alone, which PullByID doesn't find.
func (s *AppState) ParsePullLink(threadID, dest string) (id string, ok bool) {
	ref, ok := strings.CutPrefix(dest, pullLinkScheme)
	if !ok {
		return "", false
	}
	repo, number, _ := strings.Cut(ref, "#")
	if repo != "" {
		if pr := s.PullByID(ref); pr != nil {
			return pr.ID, true
		}
		return ref, true
	}
	th, ok := s.KnownThread(threadID)
	if !ok || th.ProjectID == "" {
		return ref, true
	}
	n, _ := strconv.Atoi(number)
	if i := slices.IndexFunc(s.Projects, func(p protocol.Project) bool { return p.ID == th.ProjectID }); i >= 0 {
		if repo := NormalizeRepoRef(ProjectCloneURL(s.Projects[i])); repo != "" {
			id := fmt.Sprintf("%s#%d", repo, n)
			if pr := s.PullByID(id); pr != nil {
				return pr.ID, true
			}
			return id, true
		}
	}
	// A project may have no remote of its own on record, but its list has.
	if i := slices.IndexFunc(s.Pulls, func(pr protocol.PullRequest) bool { return pr.ProjectID == th.ProjectID && pr.Number == n }); i >= 0 {
		return s.Pulls[i].ID, true
	}
	return ref, true
}

// PullByID returns the pull request id, or nil if the hub's lists don't have it.
// As on GitHub, upper and lower case are the same.
func (s *AppState) PullByID(id string) *protocol.PullRequest {
	if i := slices.IndexFunc(s.Pulls, func(pr protocol.PullRequest) bool { return strings.EqualFold(pr.ID, id) }); i >= 0 {
		return &s.Pulls[i]
	}
	return nil
}
