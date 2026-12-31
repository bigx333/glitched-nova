package state

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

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
// All others, and issues, open in the browser. If the project's list isn't there
// yet, it is loaded first, and nothing opens if here then says that the user has
// left the chat. It reports whether dest is such a link.
func (s *AppState) FollowPullLink(now time.Time, threadID, dest string, here func() bool, show, browse func(string)) bool {
	return s.followPullLink(threadID, dest, func(projectID string, then func()) bool {
		return s.loadPullsFor(now, projectID, func() {
			if here() {
				then()
			}
		})
	}, show, browse)
}

// loadPullsFor calls then once a project's first list has come or failed. It
// reports false if there is none to wait for.
func (s *AppState) loadPullsFor(now time.Time, projectID string, then func()) bool {
	list := s.ProjectPullsSync(projectID)
	i := slices.IndexFunc(s.Projects, func(p protocol.Project) bool { return p.ID == projectID })
	// The hub only lists projects with a folder on its own machine.
	if !list.Loading && (!list.FetchedAt.IsZero() || list.Err != nil || i < 0 || s.Projects[i].RootPath == "" || s.IsRemoteHost(s.Projects[i].HostID)) {
		return false
	}
	if s.afterPulls == nil {
		s.afterPulls = make(map[*ProjectPullsSync][]func())
	}
	s.afterPulls[list] = append(s.afterPulls[list], then)
	s.PushToast(ToastInfo, "Opening the link", "The project's pull requests are loading.")
	if list.Loading {
		return true
	}
	started, hub, finish := time.Now(), s.PinHub(), s.StartPullsSync(projectID)
	var res protocol.PRListResult
	s.RunAsync(30*time.Second, func(ctx context.Context) (err error) {
		res, err = hub.ListPulls(ctx, protocol.PRListParams{ProjectID: projectID})
		return err
	}, func(err error) { finish(now.Add(time.Since(started)), res, err) })
	return true
}

func (s *AppState) followPullLink(threadID, dest string, load func(projectID string, then func()) bool, show, browse func(string)) bool {
	id, ok := s.ParsePullLink(threadID, dest)
	if !ok {
		return false
	}
	repo, number, _ := strings.Cut(id, "#")
	if repo == "" {
		s.PushToast(ToastInfo, "Can't open "+id, "Nova doesn't know which repository this chat is about.")
		return true
	}
	projectID := ""
	if th, ok := s.KnownThread(threadID); ok {
		projectID = th.ProjectID
	}
	own := projectID != "" && strings.EqualFold(repo, s.projectPullRepo(projectID))
	pr := s.PullByID(id)
	switch {
	case pr != nil && (own || projectID != "" && pr.ProjectID == projectID):
		show(pr.ID)
	case pr != nil && pr.URL != "":
		browse(pr.URL)
	case own && load != nil && load(projectID, func() { s.followPullLink(threadID, dest, nil, show, browse) }):
	default:
		browse(s.projectWebHost(projectID) + "/" + repo + "/issues/" + number) // GitHub leads on to a pull request.
	}
	return true
}

// projectWebHost is where the repositories that a project's chat names are on
// the web: github.com, or the server of a company that the project is from.
func (s *AppState) projectWebHost(projectID string) string {
	i := slices.IndexFunc(s.Projects, func(p protocol.Project) bool { return p.ID == projectID })
	if projectID != "" && i >= 0 {
		host := ProjectCloneURL(s.Projects[i])
		if _, rest, ok := strings.Cut(host, "://"); ok {
			host, _, _ = strings.Cut(rest, "/")
		}
		host = host[strings.LastIndex(host, "@")+1:]
		host, _, _ = strings.Cut(host, ":")
		// A name without a dot is one from the user's SSH settings.
		if strings.Contains(host, ".") && !strings.EqualFold(host, "ssh.github.com") {
			return "https://" + host
		}
	}
	return "https://github.com"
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
