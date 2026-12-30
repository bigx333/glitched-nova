package githubissues

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// push sends what changed here, oldest issue first.
func (p *pass) push(ctx context.Context) error {
	issues := slices.SortedFunc(maps.Values(p.issues), func(a, b protocol.Issue) int { return a.Number - b.Number })
	for _, iss := range issues {
		link := p.links[iss.ID]
		var err error
		switch {
		case link != nil && link.Gone:
		case link != nil && link.Problem != "" && !iss.UpdatedAt.After(link.TriedAt): // Nothing is different since.
		case link != nil && link.Number > 0:
			if p.differs(iss, link) {
				err = p.update(ctx, link)
			}
		case !p.goesOut(iss):
		case link != nil && link.Problem == "" && p.gh.now().Sub(link.TriedAt) < listedBy:
		case link != nil && link.Problem == "" && !link.TriedAt.IsZero():
			err = p.settle(ctx, iss, link)
		default:
			err = p.create(ctx, iss, link)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// goesOut reports whether the user agreed to publish an issue. One that
// is in another repository has what others wrote there.
func (p *pass) goesOut(iss protocol.Issue) bool {
	return iss.ArchivedAt == nil && !p.elsewhere[iss.ID] && (!iss.CreatedAt.Before(p.sync.StartedAt) || (p.sync.Existing && !closedState(p.category(iss.StateID))))
}

func (p *pass) differs(iss protocol.Issue, link *store.GitHubIssueLink) bool {
	now, was := p.agreedHere(iss), link.Agreed
	return now.Title != was.Title || now.Body != was.Body || now.State != was.State || !sameLabels(now.Labels, was.Labels)
}

// mayWrite waits for the next write, which is about iss. Before the first of a
// batch it checks that the repository is still what the user agreed to.
func (p *pass) mayWrite(ctx context.Context, iss protocol.Issue) error {
	if p.writes++; p.writes > batch {
		return errAgain
	}
	y, now := p.Syncer, p.gh.now()
	y.writes = slices.DeleteFunc(y.writes, func(t time.Time) bool { return now.Sub(t) > time.Hour })
	wait := writePause
	if len(y.writes) > quickWrites {
		wait = slowWritePause
	}
	y.hooks.Sleep(ctx, wait)
	y.writes = append(y.writes, now)
	if p.writes == 1 {
		if ok, err := p.mayRun(ctx); !ok {
			return cmp.Or(err, errStopped)
		}
	}
	// The user may have changed or deleted it in the meantime.
	is, err := p.store.GetIssue(ctx, iss.ID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (!is.UpdatedAt.Equal(iss.UpdatedAt) || !slices.Equal(is.LabelIDs, iss.LabelIDs) || is.ProjectID != iss.ProjectID || (is.ArchivedAt == nil) != (iss.ArchivedAt == nil))) {
		return errAgain
	}
	return cmp.Or(err, ctx.Err())
}

func tooLong(e Edit) string {
	switch {
	case e.Title != nil && utf8.RuneCountInString(*e.Title) > maxTitle:
		return "The title is too long for GitHub, which allows 256 characters."
	case e.Body != nil && utf8.RuneCountInString(*e.Body) > maxBody:
		return "The description is too long for GitHub, which allows 65,536 characters."
	}
	return ""
}

// settle finds out what became of a create that GitHub didn't answer and pull
// didn't recognise: somebody may have taken the marker out. It goes out again
// only if nothing on GitHub can be it.
func (p *pass) settle(ctx context.Context, iss protocol.Issue, link *store.GitHubIssueLink) error {
	maybe := false
	for page, more := 1, true; more; page++ {
		list, again, err := p.gh.NewestIssuesBy(ctx, p.sync.RepoName, link.Author, page)
		if err != nil {
			return err
		}
		for _, there := range list {
			switch known := p.number[there.Number]; {
			case there.IsPull():
			case strings.Contains(there.Body, markerOf(link.Marker)):
				link.Number, link.URL = there.Number, there.URL
				p.number[link.Number] = link
				return p.finish(ctx, link, there)
			case (known == nil || known.Marker == "") && mayBe(link.TriedAt, there.CreatedAt):
				maybe = true
			}
		}
		more = again && list[len(list)-1].CreatedAt.After(link.TriedAt.Add(-listedBy))
	}
	if maybe {
		link.Gone = true
		return p.refused(ctx, link, "GitHub didn't confirm this issue. It may be there with another text, so Nova neither sends it again nor brings that one in. If it isn't there, make a new issue here to send it.")
	}
	return p.create(ctx, iss, link)
}

// mayBeOurs reports whether an issue on GitHub can be one that the hub made
// without getting the answer. It isn't brought in, as it would be here twice.
func (p *pass) mayBeOurs(there Issue) bool {
	for _, l := range p.links {
		if l.Number == 0 && !l.TriedAt.IsZero() && (l.Problem == "" || l.Gone) &&
			there.User != nil && strings.EqualFold(there.User.Login, l.Author) && mayBe(l.TriedAt, there.CreatedAt) {
			return true
		}
	}
	return false
}

// mayBe reports whether what GitHub made at a time can come from a try. The
// clocks may differ.
func mayBe(tried, made time.Time) bool { return made.Sub(tried).Abs() < listedBy }

// create makes an issue on GitHub. Its marker is stored first, so that a create
// whose answer is lost is found by pull.
func (p *pass) create(ctx context.Context, iss protocol.Issue, link *store.GitHubIssueLink) error {
	agreed := p.agreedHere(iss)
	if link == nil {
		link = &store.GitHubIssueLink{IssueID: iss.ID, RepoID: p.sync.RepoID, Marker: uuid.NewString()}
		p.links[iss.ID] = link
	}
	link.Author, link.Problem = p.account, ""
	title, body := disarm(agreed.Title), outgoing(agreed.Body, link.Marker)
	e := Edit{Title: &title, Body: &body, Labels: agreed.Labels}
	if why := tooLong(e); why != "" {
		return p.refused(ctx, link, why)
	}
	if err := p.makeLabels(ctx, iss, nil); err != nil {
		return err
	}
	if err := p.mayWrite(ctx, iss); err != nil {
		return err
	}
	link.TriedAt = p.gh.now().UTC()
	// GitHub makes every issue open.
	link.Agreed = store.GitHubAgreed{Title: agreed.Title, Body: agreed.Body, State: open, Labels: agreed.Labels}
	if err := p.store.SaveGitHubIssueLink(ctx, *link); err != nil {
		return err
	}
	there, err := p.gh.CreateIssue(p.daemon, p.sync.RepoName, e)
	if err != nil {
		if !unsure(err) { // This try left nothing there.
			link.TriedAt = time.Time{}
			if err := p.store.SaveGitHubIssueLink(p.daemon, *link); err != nil {
				return err
			}
		}
		return p.failed(ctx, link, err)
	}
	link.Number, link.URL = there.Number, there.URL
	p.number[link.Number] = link
	if err := p.store.SaveGitHubIssueLink(p.daemon, *link); err != nil {
		return err
	}
	p.hooks.Changed(p.sync.ProjectID, iss.ID)
	return p.finish(ctx, link, there)
}

// update sends the changes to an issue. It looks at GitHub's first, as that may
// have changed since the last poll.
func (p *pass) update(ctx context.Context, link *store.GitHubIssueLink) error {
	there, err := p.gh.Issue(ctx, p.sync.RepoName, link.Number)
	if err != nil {
		return p.failed(ctx, link, err)
	}
	return p.finish(ctx, link, there)
}

// finish merges both sides and sends what GitHub lacks.
func (p *pass) finish(ctx context.Context, link *store.GitHubIssueLink, there Issue) error {
	e, want, err := p.merge(ctx, link, there)
	if err != nil || e == nil {
		return err
	}
	link = p.links[link.IssueID]
	if e.Title != nil {
		title := disarm(want.Title)
		e.Title = &title
	}
	if e.Body != nil {
		body := outgoing(want.Body, link.Marker)
		e.Body = &body
	}
	if e.State != nil && want.State != open {
		state, why := "closed", want.State
		e.State, e.Reason = &state, &why
	}
	if why := tooLong(*e); why != "" {
		return p.refused(ctx, link, why)
	}
	iss := p.issues[link.IssueID]
	if err := p.makeLabels(ctx, iss, there.Labels); err != nil {
		return err
	}
	if err := p.mayWrite(ctx, iss); err != nil {
		return err
	}
	link.Agreed.Trying = &want
	if err := p.store.SaveGitHubIssueLink(ctx, *link); err != nil {
		return err
	}
	if _, err := p.gh.EditIssue(p.daemon, p.sync.RepoName, link.Number, *e); err != nil {
		if !unsure(err) {
			link.Agreed.Trying = nil
			if err := p.store.SaveGitHubIssueLink(p.daemon, *link); err != nil {
				return err
			}
		}
		return p.failed(ctx, link, err)
	}
	// If GitHub made something else of it, that comes in as a change there. It
	// would go out again and again otherwise.
	link.Agreed = want
	if err := p.store.SaveGitHubIssueLink(p.daemon, *link); err != nil {
		return err
	}
	p.hooks.Changed(p.sync.ProjectID, link.IssueID)
	return nil
}

// unsure reports whether GitHub may have done nevertheless what gave err.
func unsure(err error) bool {
	var e *Error
	return !errors.As(err, &e) || e.Unsure
}

var color = regexp.MustCompile(`^[0-9a-fA-F]{6}$`)

// makeLabels adds the labels of an issue to the repository, for their colors.
func (p *pass) makeLabels(ctx context.Context, iss protocol.Issue, there []Label) error {
	for _, id := range iss.LabelIDs {
		l := p.label(id)
		key := fmt.Sprint(p.sync.RepoID, "/", strings.ToLower(l.Name))
		if l.Name == "" || utf8.RuneCountInString(l.Name) > maxLabel || p.colored[key] ||
			slices.ContainsFunc(there, func(t Label) bool { return strings.EqualFold(t.Name, l.Name) }) {
			continue
		}
		if err := p.mayWrite(ctx, iss); err != nil {
			return err
		}
		made := Label{Name: l.Name, Color: strings.TrimPrefix(l.Color, "#")}
		if !color.MatchString(made.Color) {
			made.Color = ""
		}
		var e *Error
		// If GitHub refuses it, it says so again for the issue, where it is shown.
		if err := p.gh.CreateLabel(p.daemon, p.sync.RepoName, made); err != nil && !(errors.As(err, &e) && e.Problem == Refused) {
			return err
		}
		p.colored[key] = true
	}
	return nil
}

// failed handles an error about one issue. It is returned if it is about more
// than that.
func (p *pass) failed(ctx context.Context, link *store.GitHubIssueLink, err error) error {
	var e *Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Problem {
	case Refused:
		return p.refused(ctx, link, "GitHub didn't accept this issue. Change its text or labels to try again.")
	case Gone, NoAccess, Moved:
		if link.Number == 0 {
			return err
		}
		// Is it this one, or the repository?
		r, _, _, repoErr := p.gh.Repo(ctx, p.sync.RepoName, "")
		if repoErr != nil {
			return repoErr
		}
		if r.Name != p.sync.RepoName || usable(r) != nil {
			p.sync.Progress.RepoETag = ""
			return errAgain
		}
		link.Gone = true
		return p.refused(ctx, link, "This issue was deleted or moved on GitHub. It stays here and is no longer synced.")
	}
	return err
}

// refused notes on an issue why it isn't synced, and lets the others go on.
func (p *pass) refused(ctx context.Context, link *store.GitHubIssueLink, why string) error {
	link.Problem = why
	if !link.Gone { // One that is gone isn't tried again, and mayBeOurs needs the time of its try.
		link.TriedAt = p.gh.now().UTC()
	}
	if err := p.store.SaveGitHubIssueLink(ctx, *link); err != nil {
		return err
	}
	p.hooks.Changed(p.sync.ProjectID, link.IssueID)
	return nil
}
