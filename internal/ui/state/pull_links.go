package state

import (
	"cmp"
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
	if repo := s.projectPullRepo(th.ProjectID); repo != "" {
		id := fmt.Sprintf("%s#%d", repo, n)
		if pr := s.PullByID(id); pr != nil {
			return pr.ID, true
		}
		return id, true
	}
	return ref, true
}

// FollowPullLink follows a link of PullLink in the chat of a thread. show opens a
// pull request in the app, which only has those of the thread's own project.
// All others, and issues, open in the browser. One that may be in a list that is
// still to come opens in the app; loads says that show asks for that list. It
// reports whether dest is such a link.
func (s *AppState) FollowPullLink(threadID, dest string, loads bool, show, browse func(string)) bool {
	id, ok := s.ParsePullLink(threadID, dest)
	if !ok {
		return false
	}
	repo, number, _ := strings.Cut(id, "#")
	if repo == "" {
		s.PushToast(ToastInfo, "Can't open "+id, "Nova doesn't know which repository this chat is about.")
		return true
	}
	th, known := s.KnownThread(threadID)
	known = known && th.ProjectID != ""
	own := known && strings.EqualFold(repo, s.projectPullRepo(th.ProjectID))
	pr := s.PullByID(id)
	if pr == nil {
		if own {
			list := s.ProjectPullsSync(th.ProjectID)
			if list.Loading || loads && list.FetchedAt.IsZero() && list.Err == nil {
				show(id)
				return true
			}
		}
		browse("https://github.com/" + repo + "/issues/" + number) // GitHub leads on to a pull request.
		return true
	}
	if own || known && pr.ProjectID == th.ProjectID {
		show(pr.ID)
	} else {
		browse(cmp.Or(pr.URL, "https://github.com/"+repo+"/pull/"+number))
	}
	return true
}

// projectPullRepo is the repository that a number in a project's chat is of:
// the one its pull requests are from, as it may have changed since the project
// was added, or else the one on record.
func (s *AppState) projectPullRepo(projectID string) string {
	recorded, from := "", ""
	if i := slices.IndexFunc(s.Projects, func(p protocol.Project) bool { return p.ID == projectID }); i >= 0 {
		recorded = NormalizeRepoRef(ProjectCloneURL(s.Projects[i]))
	}
	for _, pr := range s.Pulls {
		switch {
		case pr.ProjectID != projectID:
		case strings.EqualFold(pr.RepoFullName, recorded):
			return recorded
		case from == "":
			from = pr.RepoFullName
		}
	}
	return cmp.Or(from, recorded)
}

// PullByID returns the pull request id, or nil if the hub's lists don't have it.
// As on GitHub, upper and lower case are the same.
func (s *AppState) PullByID(id string) *protocol.PullRequest {
	if i := slices.IndexFunc(s.Pulls, func(pr protocol.PullRequest) bool { return strings.EqualFold(pr.ID, id) }); i >= 0 {
		return &s.Pulls[i]
	}
	return nil
}
