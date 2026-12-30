package githubissues

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	pollEvery = time.Minute
	// settle is the wait after a change here, so that several go out as one.
	settle = 5 * time.Second
	// GitHub asks for a second between writes and allows about 500 new texts an
	// hour, so a big first export goes slower after a while.
	writePause     = time.Second
	slowWritePause = 8 * time.Second
	quickWrites    = 30
	// batch is how many writes go out before the repository is looked at again.
	batch = 10
	// listedBy is when GitHub surely lists an issue that it made.
	listedBy = 2 * time.Minute

	maxTitle = 256
	maxBody  = 65536
)

// errAgain means that there is more to do right away.
var errAgain = errors.New("more to sync")

// errStopped means that pass.stop says why the sync ends.
var errStopped = errors.New("the sync has to stop")

// Syncer keeps issues here and on GitHub the same, for the projects where the
// user turned that on.
type Syncer struct {
	store *store.Store
	gh    *Client
	hooks Hooks

	kick    chan struct{}
	writes  []time.Time     // of the last hour
	colored map[string]bool // labels that need not be sent, by repository and name
	turn    sync.Mutex      // held while a sync is turned on or off
	stops   map[string]int  // how often, by project
	mu      sync.Mutex
	project string // that is syncing now
	cancel  context.CancelFunc
	ended   chan struct{} // closed when it is done
}

// Hooks connect a Syncer to the daemon.
type Hooks struct {
	// RepoOf returns the owner/name of a project's repository on GitHub, or ""
	// if it has none. The error is a FolderError if the project's folder can't tell.
	RepoOf func(context.Context, protocol.Project) (string, error)
	// Changed is called after a change to a project's sync, or to one of its
	// issues if issueID isn't empty.
	Changed func(projectID, issueID string)
	// Off reports that this daemon must not sync, as it isn't the hub.
	Off func() bool
	// Sleep waits, for tests to replace.
	Sleep func(context.Context, time.Duration)
}

func NewSyncer(st *store.Store, gh *Client, hooks Hooks) *Syncer {
	if hooks.Sleep == nil {
		hooks.Sleep = func(ctx context.Context, d time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
		}
	}
	return &Syncer{store: st, gh: gh, hooks: hooks, kick: make(chan struct{}, 1), colored: map[string]bool{}, stops: map[string]int{}}
}

// Kick has changes here go out soon.
func (y *Syncer) Kick() {
	select {
	case y.kick <- struct{}{}:
	default:
	}
}

// Run syncs until ctx ends.
func (y *Syncer) Run(ctx context.Context) {
	for ctx.Err() == nil {
		wait := pollEvery
		if y.SyncAll(ctx) {
			wait = 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		case <-y.kick:
			y.hooks.Sleep(ctx, settle)
		}
	}
}

// Stop turns the sync of a project off, and returns when nothing more happens. A
// write that is on its way ends first, so that its answer isn't lost.
func (y *Syncer) Stop(ctx context.Context, projectID string) error {
	y.turn.Lock()
	y.stops[projectID]++ // for a Start that is on its way
	err := y.store.StopGitHubSync(ctx, projectID)
	y.turn.Unlock()
	if err != nil {
		return err
	}
	y.drain(projectID)
	return nil
}

// Archive archives a project, which turns its sync off with it. An error means
// that neither happened. Unlike Stop it doesn't wait for a write to GitHub that is
// on its way: that still stores its answer, and Start waits for it.
func (y *Syncer) Archive(ctx context.Context, projectID string) error {
	y.turn.Lock()
	defer y.turn.Unlock()
	if err := y.store.DeleteProject(ctx, projectID, false); err != nil {
		return err
	}
	y.stops[projectID]++ // for a Start that is on its way
	y.end(projectID)
	return nil
}

// drain ends a run over a project and waits for it.
func (y *Syncer) drain(projectID string) {
	if ended := y.end(projectID); ended != nil {
		<-ended
	}
}

// end cancels a run over a project. The channel closes when it is done, and is
// nil if there is none.
func (y *Syncer) end(projectID string) (ended <-chan struct{}) {
	y.mu.Lock()
	defer y.mu.Unlock()
	if y.project != projectID {
		return nil
	}
	y.cancel()
	return y.ended
}

// SyncAll syncs each project once, and reports whether there is more to do.
func (y *Syncer) SyncAll(ctx context.Context) (more bool) {
	if y.hooks.Off != nil && y.hooks.Off() {
		return false
	}
	syncs, err := y.store.EnabledGitHubSyncs(ctx)
	if err != nil {
		slog.Warn("the GitHub issue syncs could not be read", "err", err)
		return false
	}
	for _, g := range syncs {
		if y.gh.now().Before(g.Progress.RetryAt) {
			continue
		}
		if y.syncProject(ctx, g) {
			more = true
		}
	}
	return more
}

func (y *Syncer) syncProject(ctx context.Context, g store.GitHubSync) (more bool) {
	daemon := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan struct{})
	y.mu.Lock()
	y.project, y.cancel, y.ended = g.ProjectID, cancel, ended
	y.mu.Unlock()
	defer func() {
		y.mu.Lock()
		y.project = ""
		y.mu.Unlock()
		close(ended)
	}()
	// Stop may have come between the list and here.
	if now, err := y.store.GitHubSync(ctx, g.ProjectID); err != nil || !now.Enabled || !now.StartedAt.Equal(g.StartedAt) {
		return false
	}
	before := g.Progress
	p := &pass{Syncer: y, sync: &g, gh: y.gh.As(g.Account), daemon: daemon}
	err := p.run(ctx)
	if ctx.Err() != nil {
		return false
	}
	known := (*Error)(nil)
	g.Progress.Problem, g.Progress.RetryAt = "", time.Time{}
	switch {
	case p.stop != "":
		err = y.store.EndGitHubSync(ctx, g, p.stop)
		y.hooks.Changed(g.ProjectID, "")
		if err != nil {
			slog.Warn("a GitHub issue sync could not be stopped", "err", err)
		}
		return false
	case err == nil, errors.Is(err, errAgain):
		g.Progress.SyncedAt = y.gh.now().UTC()
	case errors.As(err, &known):
		g.Progress.Problem, g.Progress.RetryAt = known.Message, known.RetryAt
		switch known.Problem {
		case Unreachable:
			g.Progress.Problem += " Nova tries again by itself."
		case RateLimited:
			g.Progress.Problem += " Nova goes on by itself."
		}
	default:
		slog.Warn("syncing issues with GitHub failed", "project", g.ProjectID, "err", err)
		g.Progress.Problem = "Nova couldn't store what came from GitHub. It tries again by itself."
	}
	if err := y.store.SaveGitHubProgress(ctx, g); err != nil {
		slog.Warn("the progress of a GitHub issue sync could not be stored", "err", err)
	}
	if before.Problem != g.Progress.Problem || before.SyncedAt.IsZero() {
		y.hooks.Changed(g.ProjectID, "")
	}
	return errors.Is(err, errAgain)
}

// pass is one run over a project.
type pass struct {
	*Syncer
	gh *Client // only as the account that the user agreed to
	// daemon ends with the daemon. Writes use it, as Stop waits for the answer.
	daemon  context.Context
	sync    *store.GitHubSync
	stop    string // why the user has to agree again
	writes  int
	account string

	board
	issues map[string]protocol.Issue
	links  map[string]*store.GitHubIssueLink // by issue ID
	number map[int]*store.GitHubIssueLink
	// elsewhere are the issues that are in another repository.
	elsewhere map[string]bool
}

func (p *pass) run(ctx context.Context) error {
	if ok, err := p.mayRun(ctx); !ok {
		return err
	}
	if err := p.load(ctx); err != nil {
		return err
	}
	// Everything new on GitHub comes first, so that an issue made without an
	// answer is found before it is made again.
	for more := true; more; {
		list, next, again, err := p.gh.Issues(ctx, p.sync.RepoName, p.sync.Progress.Issues)
		if err != nil {
			return err
		}
		for _, there := range list {
			if err := p.pull(ctx, there); err != nil {
				return err
			}
		}
		p.sync.Progress.Issues, more = next, again
		if err := p.store.SaveGitHubProgress(ctx, *p.sync); err != nil {
			return err
		}
	}
	if err := p.pullComments(ctx); err != nil {
		return err
	}
	if err := p.push(ctx); err != nil {
		return err
	}
	return p.pushComments(ctx)
}

// mayRun checks that everything is still as the user agreed to it.
func (p *pass) mayRun(ctx context.Context) (bool, error) {
	account, err := p.gh.Account(ctx)
	if err != nil {
		return false, err
	}
	if p.account = account; !strings.EqualFold(account, p.sync.Account) {
		p.stop = "Sync stopped because the hub is signed in to GitHub as " + account + " now, not as " + p.sync.Account + ". Turn it on again to go on with that account."
		return false, nil
	}
	proj, err := p.store.GetProject(ctx, p.sync.ProjectID)
	if err != nil {
		return false, err
	}
	// Without the folder it goes on with the repository that the user agreed to.
	// The address that Nova knows may be an older one.
	name, err := p.repoOf(ctx, proj, func(*FolderError) (string, error) { return p.sync.RepoName, nil })
	if err != nil {
		return false, err
	}
	if name == "" {
		p.stop = "Sync stopped because the project has no repository on GitHub any more."
		return false, nil
	}
	r, tag, changed, err := p.gh.Repo(ctx, name, p.sync.Progress.RepoETag)
	if err != nil || !changed { // The tag is only stored when all was well.
		return err == nil, err
	}
	switch {
	case r.ID != p.sync.RepoID:
		p.stop = "Sync stopped because the project belongs to another repository now, " + r.Name + ". Turn it on again to sync with that one."
	case !r.Private && p.sync.AgreedPrivate:
		p.stop = "Sync stopped because " + r.Name + " is public now. Turn it on again if everybody may read these issues."
	}
	if p.stop != "" {
		return false, nil
	}
	if err := usable(r); err != nil {
		return false, err
	}
	p.sync.RepoName, p.sync.Progress.RepoETag = r.Name, tag
	return true, nil
}

// usable returns why issues can't be synced with r.
func usable(r Repo) error {
	switch {
	case !r.HasIssues:
		return &Error{Problem: IssuesOff, Message: "Issues are turned off in " + r.Name + " on GitHub."}
	case r.Archived:
		return &Error{Problem: NoAccess, Message: r.Name + " is archived on GitHub, so its issues can't be changed."}
	case !r.Can.Push:
		return &Error{Problem: NoAccess, Message: "The hub's GitHub login can read " + r.Name + " but not write to it."}
	}
	return nil
}

func (p *pass) load(ctx context.Context) error {
	list, err := p.store.ListIssues(ctx, protocol.IssueListParams{ProjectID: p.sync.ProjectID, IncludeArchived: true})
	if err != nil {
		return err
	}
	links, err := p.store.GitHubIssueLinks(ctx, p.sync.RepoID)
	if err != nil {
		return err
	}
	if p.elsewhere, err = p.store.GitHubIssuesElsewhere(ctx, p.sync.RepoID); err != nil {
		return err
	}
	p.states, p.labels = list.States, list.Labels
	p.issues, p.links, p.number = map[string]protocol.Issue{}, map[string]*store.GitHubIssueLink{}, map[int]*store.GitHubIssueLink{}
	for _, i := range list.Issues {
		p.issues[i.ID] = i
	}
	for i := range links {
		p.links[links[i].IssueID] = &links[i]
		if links[i].Number > 0 {
			p.number[links[i].Number] = &links[i]
		}
	}
	return nil
}

// pull brings in what changed on GitHub.
func (p *pass) pull(ctx context.Context, there Issue) error {
	if there.IsPull() {
		return nil
	}
	link, found := p.number[there.Number], false
	if link == nil {
		link = p.unanswered(there)
		found = link != nil
	}
	if link != nil {
		if _, here := p.issues[link.IssueID]; !here {
			return nil // It was deleted here.
		}
		_, _, err := p.merge(ctx, link, there)
		if found && err == nil {
			p.hooks.Changed(p.sync.ProjectID, link.IssueID)
		}
		return err
	}
	if p.mayBeOurs(there) || (there.CreatedAt.Before(p.sync.StartedAt) && !(p.sync.Existing && there.State == open)) {
		return nil
	}
	agreed := p.agreedOf(there)
	l := store.GitHubIssueLink{IssueID: "iss_" + uuid.NewString(), RepoID: p.sync.RepoID, Number: there.Number, URL: there.URL, Author: "ghost", Agreed: agreed, CommentsDue: there.Comments > 0}
	if there.User != nil {
		l.Author = there.User.Login
	}
	c := store.GitHubIssueChange{Link: l, New: true, ProjectID: p.sync.ProjectID, Title: agreed.Title, Description: agreed.Body, StateID: p.stateFor(agreed.State, "")}
	c.LabelIDs, c.NewLabels = p.labelIDs(there.Labels, agreed.Labels)
	return p.apply(ctx, c)
}

// unanswered finds the link of an issue that the hub made without getting the
// answer. Others can copy a marker, so the author counts too.
func (p *pass) unanswered(there Issue) *store.GitHubIssueLink {
	if there.User == nil || !strings.Contains(there.Body, "nova-sync:") {
		return nil
	}
	for _, l := range p.links {
		if l.Number == 0 && l.Marker != "" && strings.EqualFold(there.User.Login, l.Author) && strings.Contains(there.Body, markerOf(l.Marker)) {
			l.Number, l.URL = there.Number, there.URL
			p.number[l.Number] = l
			return l
		}
	}
	return nil
}

func (p *pass) apply(ctx context.Context, c store.GitHubIssueChange) error {
	if err := p.store.ApplyGitHubIssue(ctx, c); err != nil {
		if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrAlreadyExists) {
			return errAgain // Somebody was faster with the issue, or with a label.
		}
		return err
	}
	p.labels = append(p.labels, c.NewLabels...)
	iss, err := p.store.GetIssue(ctx, c.Link.IssueID)
	if err != nil {
		return err
	}
	// What goes out was worked out from this, so nobody may have changed it since.
	if !c.New && (iss.Title != c.Title || iss.Description != c.Description || iss.StateID != c.StateID || !sameLabels(iss.LabelIDs, c.LabelIDs)) {
		return errAgain
	}
	link := c.Link
	p.issues[iss.ID], p.links[iss.ID], p.number[link.Number] = iss, &link, &link
	p.hooks.Changed(p.sync.ProjectID, iss.ID)
	return nil
}

// merge brings what changed on GitHub to the issue here, and returns what has
// to change there, with what both sides will have agreed on then. A field that
// changed on both sides is GitHub's, as others may have read it already.
func (p *pass) merge(ctx context.Context, link *store.GitHubIssueLink, there Issue) (*Edit, store.GitHubAgreed, error) {
	iss := p.issues[link.IssueID]
	base, now, gh := link.Agreed, p.agreedHere(iss), p.agreedOf(there)
	// GitHub may have made a change without its answer getting here.
	if try := base.Trying; try != nil {
		for _, f := range [][3]*string{{&base.Title, &try.Title, &gh.Title}, {&base.Body, &try.Body, &gh.Body}, {&base.State, &try.State, &gh.State}} {
			if *f[1] == *f[2] {
				*f[0] = *f[2]
			}
		}
		var labels []string
		for _, n := range slices.Concat(base.Labels, try.Labels, gh.Labels) {
			is := hasLabel(gh.Labels, n)
			if is != hasLabel(try.Labels, n) {
				is = hasLabel(base.Labels, n)
			}
			if is && !hasLabel(labels, n) {
				labels = append(labels, n)
			}
		}
		base.Labels = labels
		base.Trying = nil
	}
	want := base // when all is done
	in := now    // what the issue here becomes
	var e Edit
	var lost []string
	field := func(name string, base, now, gh string, in, want *string, out **string) {
		switch {
		case gh != base || now == gh:
			if *in, *want = gh, gh; now != base && now != gh && name != "" {
				lost = append(lost, "The "+name+" was changed here and on GitHub at the same time. GitHub's was kept. This was the one from here:\n\n"+cmp.Or(now, "(empty)"))
			}
		case now != base:
			*want, *out = now, &now
		}
	}
	field("title", base.Title, now.Title, gh.Title, &in.Title, &want.Title, &e.Title)
	field("description", base.Body, now.Body, gh.Body, &in.Body, &want.Body, &e.Body)
	field("", base.State, now.State, gh.State, &in.State, &want.State, &e.State)
	want.Labels = mergeLabels(base.Labels, now.Labels, gh.Labels)
	in.Labels = want.Labels

	// What comes in is agreed from now on, what goes out only after it did.
	link.Agreed = store.GitHubAgreed{Title: gh.Title, Body: gh.Body, State: gh.State, Labels: gh.Labels}
	link.Gone, link.Problem = false, ""
	c := store.GitHubIssueChange{Link: *link, Seen: iss.UpdatedAt, Title: iss.Title, Description: iss.Description, StateID: iss.StateID, LabelIDs: iss.LabelIDs, Lost: strings.Join(lost, "\n\n---\n\n")}
	changed := false
	if in.Title != now.Title {
		c.Title, changed = in.Title, true
	}
	if in.Body != now.Body {
		c.Description, changed = in.Body, true
	}
	if in.State != now.State {
		c.StateID, changed = p.stateFor(in.State, iss.StateID), true
	}
	if !sameLabels(in.Labels, now.Labels) {
		c.LabelIDs, c.NewLabels = p.labelIDs(there.Labels, in.Labels)
		for _, id := range iss.LabelIDs { // GitHub can't have these.
			if l := p.label(id); utf8.RuneCountInString(l.Name) > maxLabel {
				c.LabelIDs = append(c.LabelIDs, id)
			}
		}
		changed = true
	}
	var err error
	if changed {
		err = p.apply(ctx, c)
	} else {
		err = p.store.SaveGitHubIssueLink(ctx, *link)
	}
	if err != nil {
		return nil, want, err
	}
	if !sameLabels(want.Labels, gh.Labels) {
		e.Labels = append([]string{}, want.Labels...)
	}
	if e.Title == nil && e.Body == nil && e.State == nil && e.Labels == nil {
		return nil, want, nil
	}
	return &e, want, nil
}
