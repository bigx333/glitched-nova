package githubissues

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// countPages is how many pages of open issues are counted for the user.
const countPages = 10

// FolderError is what Hooks.RepoOf returns when a project's folder can't tell
// which repository it belongs to.
type FolderError struct {
	Known  string // the owner/name that Nova knows without the folder, or ""
	Reason string // for the user, with what to do about it
	Err    error
}

func (e *FolderError) Error() string { return fmt.Sprintf("%s (%v)", e.Reason, e.Err) }
func (e *FolderError) Unwrap() error { return e.Err }

// repoOf returns the present name of a project's repository, or "". If its
// folder can't tell, that is what instead returns.
func (y *Syncer) repoOf(ctx context.Context, proj protocol.Project, instead func(*FolderError) (string, error)) (string, error) {
	name, err := y.hooks.RepoOf(ctx, proj)
	if err == nil {
		return name, nil
	}
	if folder := (*FolderError)(nil); errors.As(err, &folder) {
		return instead(folder)
	}
	slog.Warn("the GitHub repository of a project can't be told", "project", proj.ID, "err", err)
	return "", &Error{Problem: Unreachable, Message: "Nova can't tell now which repository the project belongs to."}
}

// find returns the repository that a project would sync with, and the account.
func (y *Syncer) find(ctx context.Context, proj protocol.Project) (Repo, string, error) {
	account, err := y.gh.Account(ctx)
	if err != nil {
		return Repo{}, "", err
	}
	name, err := y.repoOf(ctx, proj, func(e *FolderError) (string, error) {
		slog.Warn("a project's folder can't tell its GitHub repository", "project", proj.ID, "known", e.Known, "err", e.Err)
		if e.Known == "" {
			return "", &Error{Problem: NoAccess, Message: e.Reason}
		}
		return e.Known, nil
	})
	if err != nil {
		return Repo{}, "", err
	}
	if name == "" {
		return Repo{}, "", &Error{Problem: NoAccess, Message: "This project has no repository on GitHub. Nova goes by the Git remote called origin in its folder. Give that an address with github.com in it, then check again."}
	}
	r, _, _, err := y.gh.As(account).Repo(ctx, name, "")
	if err != nil {
		return Repo{}, "", err
	}
	if err := usable(r); err != nil {
		return Repo{}, "", err
	}
	syncs, err := y.store.EnabledGitHubSyncs(ctx)
	for _, g := range syncs {
		if g.RepoID == r.ID && g.ProjectID != proj.ID {
			return Repo{}, "", taken(r)
		}
	}
	return r, account, err
}

// SyncsWith asks GitHub whether name is the repository of a sync, which may have
// another name since. It returns the present one too.
func (y *Syncer) SyncsWith(ctx context.Context, g store.GitHubSync, name string) (bool, string, error) {
	if strings.EqualFold(name, g.RepoName) {
		return true, name, nil
	}
	r, _, _, err := y.gh.As(g.Account).Repo(ctx, name, "")
	return err == nil && r.ID == g.RepoID, r.Name, err
}

func taken(r Repo) error {
	return &Error{Problem: Refused, Message: "Another project in Nova syncs its issues with " + r.Name + " already."}
}

// Offer looks at both sides, for the user to decide. It changes nothing.
func (y *Syncer) Offer(ctx context.Context, proj protocol.Project) (protocol.GitHubSyncOffer, error) {
	var o protocol.GitHubSyncOffer
	r, account, err := y.find(ctx, proj)
	if err != nil {
		return o, err
	}
	o.Repo, o.RepoID, o.Private, o.Account = r.Name, r.ID, r.Private, account
	p := &pass{Syncer: y, gh: y.gh.As(account), sync: &store.GitHubSync{ProjectID: proj.ID, RepoID: r.ID, Existing: true, StartedAt: y.gh.now()}}
	if err := p.load(ctx); err != nil {
		return o, err
	}
	comments, err := y.store.GitHubCommentCounts(ctx, r.ID)
	if err != nil {
		return o, err
	}
	for id, iss := range p.issues {
		switch l := p.links[id]; {
		case l != nil && l.Number > 0:
			if !l.Gone {
				o.Linked++
			}
		case p.goesOut(iss):
			o.IssuesHere++
			o.CommentsHere += comments[id]
		}
	}
	o.MoreThere = true
	for page := 1; page <= countPages && o.MoreThere; page++ {
		list, more, err := p.gh.OpenIssues(ctx, r.Name, page)
		if err != nil {
			return o, err
		}
		for _, i := range list {
			if i.State == open && !i.IsPull() && p.number[i.Number] == nil {
				o.IssuesThere++
				o.CommentsThere += i.Comments
			}
		}
		o.MoreThere = more
	}
	return o, nil
}

// Start turns the sync on, if everything is still as the user was shown and
// nobody turns it off in the meantime.
func (y *Syncer) Start(ctx context.Context, agreed protocol.GitHubSyncStartParams) error {
	y.turn.Lock()
	stops := y.stops[agreed.ProjectID]
	y.turn.Unlock()
	was, err := y.store.GitHubSync(ctx, agreed.ProjectID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	on := &Error{Problem: Refused, Message: "The sync is on already."}
	if was.Enabled {
		return on
	}
	y.drain(agreed.ProjectID) // It may just have been turned off.
	proj, err := y.store.GetProject(ctx, agreed.ProjectID)
	if err != nil {
		return err
	}
	r, account, err := y.find(ctx, proj)
	if err != nil {
		return err
	}
	if r.ID != agreed.RepoID || r.Private != agreed.Private || !strings.EqualFold(account, agreed.Account) {
		return &Error{Problem: Refused, Message: "The repository or the hub's GitHub login has changed since you looked. Check it again before you turn the sync on."}
	}
	g := store.GitHubSync{ProjectID: proj.ID, RepoID: r.ID, RepoName: r.Name, AgreedPrivate: r.Private, Account: account, Existing: agreed.Existing, StartedAt: y.gh.now().UTC()}
	links, err := y.store.GitHubIssueLinks(ctx, r.ID)
	if err != nil {
		return err
	}
	y.turn.Lock()
	defer y.turn.Unlock()
	if y.stops[proj.ID] != stops {
		return &Error{Problem: Refused, Message: "The sync was turned off again before it started."}
	}
	// The run that drain ended may have got further.
	if was, err = y.store.GitHubSync(ctx, proj.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if was.Enabled {
		return on
	}
	// Issues that were synced before go on from where they were, so what changed
	// on GitHub since then has to be read.
	switch {
	case was.RepoID == r.ID:
		g.Progress.Issues, g.Progress.Comments = was.Progress.Issues, was.Progress.Comments
	case len(links) == 0:
		from := g.StartedAt.Add(-time.Minute) // The clocks may differ.
		g.Progress.Issues.Since, g.Progress.Comments.Since = from, from
	}
	if g.Existing {
		g.Progress.Issues = store.GitHubCursor{}
	}
	if err := y.store.StartGitHubSync(ctx, g); errors.Is(err, store.ErrConflict) {
		return taken(r)
	} else if err != nil {
		return err
	}
	y.Kick()
	return nil
}
