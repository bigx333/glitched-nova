package githubissues

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
)

// All comments from the app come from the hub's one login on GitHub, so each
// says first who wrote it. What follows it tells it from the text.
const byMark = " <!-- nova-by -->"

var (
	byline     = regexp.MustCompile(`(?:\*\*[^*\n]*\*\* via|Via) Nova:` + byMark)
	notInNames = regexp.MustCompile("[^\\p{L}\\p{N} ._'-]+")
)

// signed returns a comment as it goes to GitHub.
func signed(author, body, id string) string {
	name := strings.Join(strings.Fields(notInNames.ReplaceAllString(author, " ")), " ")
	by := "**" + name + "** via Nova:"
	if name == "" || name == "local" { // The user has no name in the app's settings.
		by = "Via Nova:"
	}
	return by + byMark + "\n\n" + outgoing(body, id)
}

// unsigned returns the text of a comment that signed made, also after an edit
// that put something before it.
func unsigned(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if at := byline.FindStringIndex(body); at != nil {
		above, below := body[:at[0]], body[at[1]:]
		if above == "" || strings.HasSuffix(above, "\n") {
			below = strings.TrimLeft(strings.TrimLeft(below, " \t"), "\n")
		}
		body = above + below
	}
	return strings.Trim(readable(body), "\n")
}

// fromGitHub is the author of a comment here. It can't be mistaken for somebody
// who writes in the app, or for an agent.
func fromGitHub(u *User) string {
	if u == nil {
		return "ghost (GitHub)"
	}
	return u.Login + " (GitHub)"
}

// pullComments brings in what is new in the comments of linked issues.
func (p *pass) pullComments(ctx context.Context) error {
	for _, l := range p.links {
		if l.CommentsDue {
			if err := p.pullOlderComments(ctx, l); err != nil {
				return err
			}
		}
	}
	for more := true; more; {
		list, next, again, err := p.gh.Comments(ctx, p.sync.RepoName, p.sync.Progress.Comments)
		if err != nil {
			return err
		}
		for _, there := range list {
			if link := p.number[there.Issue()]; link != nil {
				if err := p.pullComment(ctx, link, there); err != nil {
					return err
				}
			}
		}
		p.sync.Progress.Comments, more = next, again
		if err := p.store.SaveGitHubProgress(ctx, *p.sync); err != nil {
			return err
		}
	}
	return nil
}

// pullOlderComments reads the comments that an issue had when it was linked.
func (p *pass) pullOlderComments(ctx context.Context, link *store.GitHubIssueLink) error {
	for page, more := 1, true; more && !link.Gone; page++ {
		list, again, err := p.gh.IssueComments(ctx, p.sync.RepoName, link.Number, page)
		if err != nil {
			if err := p.failed(ctx, link, err); err != nil {
				return err
			}
			break
		}
		for _, there := range list {
			if err := p.pullComment(ctx, link, there); err != nil {
				return err
			}
		}
		more = again
	}
	link.CommentsDue = false
	return p.store.SaveGitHubIssueLink(ctx, *link)
}

func (p *pass) pullComment(ctx context.Context, issue *store.GitHubIssueLink, there Comment) error {
	if _, here := p.issues[issue.IssueID]; !here {
		return nil // It was deleted here.
	}
	links, err := p.store.GitHubCommentLinks(ctx, p.sync.RepoID, issue.IssueID)
	if err != nil {
		return err
	}
	for _, l := range links {
		ours := l.GitHubID == 0 && l.Marker != "" && there.User != nil && strings.EqualFold(there.User.Login, l.Author) && strings.Contains(there.Body, markerOf(l.Marker))
		if l.GitHubID != there.ID && !ours {
			continue
		}
		body := readable(there.Body)
		if l.Marker != "" {
			body = unsigned(there.Body)
		}
		same := body == l.Agreed
		l.GitHubID, l.URL, l.Agreed, l.Problem, l.OnlyHere = there.ID, there.URL, body, "", false
		if same {
			if ours {
				return p.store.SaveGitHubCommentLink(ctx, l)
			}
			return nil
		}
		return p.applyComment(ctx, l, "", there)
	}
	for _, l := range links { // One that the hub sent without getting the answer would be here twice.
		if l.GitHubID == 0 && !l.TriedAt.IsZero() && (l.Problem == "" || l.OnlyHere) &&
			there.User != nil && strings.EqualFold(there.User.Login, l.Author) && mayBe(l.TriedAt, there.CreatedAt) {
			return nil
		}
	}
	l := store.GitHubCommentLink{CommentID: "icm_" + uuid.NewString(), IssueID: issue.IssueID, RepoID: p.sync.RepoID, GitHubID: there.ID, URL: there.URL, Agreed: readable(there.Body)}
	return p.applyComment(ctx, l, fromGitHub(there.User), there)
}

func (p *pass) applyComment(ctx context.Context, l store.GitHubCommentLink, author string, there Comment) error {
	if err := p.store.ApplyGitHubComment(ctx, l, author, there.CreatedAt); err != nil {
		return err
	}
	p.hooks.Changed(p.sync.ProjectID, l.IssueID)
	return nil
}

// pushComments sends the comments that GitHub lacks. The app can't edit or
// delete a comment, so that is all.
func (p *pass) pushComments(ctx context.Context) error {
	list, err := p.store.GitHubCommentsToSend(ctx, p.sync.RepoID)
	if err != nil {
		return err
	}
	for _, c := range list {
		issue, l := p.links[c.Comment.IssueID], c.Link
		if issue == nil || issue.Gone || p.issues[c.Comment.IssueID].ID == "" {
			continue // The issue is new, or it is another project's by now.
		}
		if l == nil {
			l = &store.GitHubCommentLink{CommentID: c.Comment.ID, IssueID: c.Comment.IssueID, RepoID: p.sync.RepoID, Marker: uuid.NewString()}
		} else if l.Problem != "" || p.gh.now().Sub(l.TriedAt) < listedBy {
			continue
		} else if !l.TriedAt.IsZero() {
			if again, err := p.settleComment(ctx, issue, l); err != nil {
				return err
			} else if !again {
				continue
			}
		}
		body := signed(c.Comment.Author, c.Comment.Body, l.Marker)
		l.Author, l.Agreed = p.account, unsigned(body)
		if utf8.RuneCountInString(body) > maxBody {
			l.Problem = "This comment is too long for GitHub, which allows 65,536 characters."
			if err := p.store.SaveGitHubCommentLink(ctx, *l); err != nil {
				return err
			}
			p.hooks.Changed(p.sync.ProjectID, l.IssueID)
			continue
		}
		if err := p.mayWrite(ctx, p.issues[c.Comment.IssueID]); err != nil {
			return err
		}
		l.TriedAt = p.gh.now().UTC()
		if err := p.store.SaveGitHubCommentLink(ctx, *l); err != nil {
			return err
		}
		there, err := p.gh.CreateComment(p.daemon, p.sync.RepoName, issue.Number, body)
		var e *Error
		switch {
		case errors.As(err, &e) && e.Problem == Refused:
			l.Problem = "GitHub didn't accept this comment."
		case err != nil:
			if !unsure(err) { // This try left nothing there.
				l.TriedAt = time.Time{}
				if err := p.store.SaveGitHubCommentLink(p.daemon, *l); err != nil {
					return err
				}
			}
			if err := p.failed(ctx, issue, err); err != nil {
				return err
			}
			continue
		default:
			l.GitHubID, l.URL = there.ID, there.URL
		}
		if err := p.store.SaveGitHubCommentLink(p.daemon, *l); err != nil {
			return err
		}
		if l.Problem != "" {
			p.hooks.Changed(p.sync.ProjectID, l.IssueID)
		}
	}
	return nil
}

// settleComment is settle for a comment. It reads all comments on the issue, as
// the changes that pull reads can lack one. It reports whether to send it again.
func (p *pass) settleComment(ctx context.Context, issue *store.GitHubIssueLink, l *store.GitHubCommentLink) (bool, error) {
	links, err := p.store.GitHubCommentLinks(ctx, p.sync.RepoID, l.IssueID)
	if err != nil {
		return false, err
	}
	maybe := false
	for page, more := 1, true; more; page++ {
		list, again, err := p.gh.IssueComments(ctx, p.sync.RepoName, issue.Number, page)
		if err != nil {
			return false, p.failed(ctx, issue, err)
		}
		for _, there := range list {
			if there.User == nil || !strings.EqualFold(there.User.Login, l.Author) {
				continue
			}
			if strings.Contains(there.Body, markerOf(l.Marker)) {
				return false, p.pullComment(ctx, issue, there)
			}
			known := slices.ContainsFunc(links, func(k store.GitHubCommentLink) bool { return k.GitHubID == there.ID && k.Marker != "" })
			maybe = maybe || (!known && mayBe(l.TriedAt, there.CreatedAt))
		}
		more = again
	}
	if !maybe {
		return true, nil
	}
	begins, _, _ := strings.Cut(l.Agreed, "\n")
	if r := []rune(begins); len(r) > 40 {
		begins = string(r[:40]) + "…"
	}
	l.OnlyHere, l.Problem = true, "GitHub didn't confirm the comment “"+begins+"”. It may be there with another text, so Nova neither sends it again nor brings that one in. If it isn't there, write it here once more to send it."
	if err := p.store.SaveGitHubCommentLink(ctx, *l); err != nil {
		return false, err
	}
	p.hooks.Changed(p.sync.ProjectID, l.IssueID)
	return false, nil
}
