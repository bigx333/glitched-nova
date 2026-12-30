package store

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func syncTestProject(t *testing.T, s *Store, name string) string {
	t.Helper()
	p, err := s.CreateProject(t.Context(), protocol.ProjectCreateParams{Name: name, RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func TestGitHubSyncStartsAndStops(t *testing.T) {
	t.Parallel()
	s, ctx := openTestStore(t), t.Context()
	a, b := syncTestProject(t, s, "a"), syncTestProject(t, s, "b")
	if _, err := s.GitHubSync(ctx, a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a project that never synced: %v", err)
	}
	start := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	want := GitHubSync{
		ProjectID: a, Enabled: true, RepoID: 7, RepoName: "o/r", AgreedPrivate: true, Account: "me", Existing: true, StartedAt: start,
		Progress: GitHubProgress{Issues: GitHubCursor{Since: start, Next: "/n", Began: start, ETag: `"x"`}, Problem: "no", RetryAt: start},
	}
	if err := s.StartGitHubSync(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GitHubSync(ctx, a); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
	other := want
	other.ProjectID = b
	if err := s.StartGitHubSync(ctx, other); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second project with the same repository: %v", err)
	}

	// A run that began before the user turned it off can't change it any more.
	late := want
	late.RepoName, late.Progress.Problem = "o/renamed", ""
	if err := s.StopGitHubSync(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGitHubProgress(ctx, late); err != nil {
		t.Fatal(err)
	}
	got, err := s.GitHubSync(ctx, a)
	if err != nil || got.Enabled || got.RepoName != "o/r" {
		t.Fatalf("after it was turned off: %+v, %v", got, err)
	}
	if err := s.StartGitHubSync(ctx, other); err != nil {
		t.Fatalf("the repository is free again: %v", err)
	}
	if on, err := s.EnabledGitHubSyncs(ctx); err != nil || len(on) != 1 || on[0].ProjectID != b {
		t.Fatalf("on: %+v, %v", on, err)
	}
	other.RepoName = "o/renamed"
	if err := s.SaveGitHubProgress(ctx, other); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GitHubSync(ctx, b); got.RepoName != "o/renamed" {
		t.Fatalf("progress wasn't stored: %+v", got)
	}
	again := other
	again.StartedAt = start.Add(time.Hour)
	if err := s.StartGitHubSync(ctx, again); err != nil {
		t.Fatal(err)
	}
	other.RepoName = "o/old"
	_ = s.SaveGitHubProgress(ctx, other)
	_ = s.EndGitHubSync(ctx, other, "why")
	if got, _ := s.GitHubSync(ctx, b); !got.Enabled || got.RepoName != "o/renamed" || !got.StartedAt.Equal(again.StartedAt) {
		t.Fatalf("a run from before the new start changed it: %+v", got)
	}
}

func TestGitHubLinksOutliveTheirIssue(t *testing.T) {
	t.Parallel()
	s, ctx := openTestStore(t), t.Context()
	var ids []string
	for range 2 {
		iss, err := s.CreateIssue(ctx, protocol.IssueCreateParams{Title: "x"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, iss.ID)
	}
	link := GitHubIssueLink{IssueID: ids[0], RepoID: 7, Marker: "m", TriedAt: time.Unix(5, 0).UTC()}
	if err := s.SaveGitHubIssueLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	// Any number of issues can wait for their number.
	if err := s.SaveGitHubIssueLink(ctx, GitHubIssueLink{IssueID: ids[1], RepoID: 7}); err != nil {
		t.Fatal(err)
	}
	link.Number, link.URL, link.Problem, link.CommentsDue = 3, "u", "p", true
	link.Agreed = GitHubAgreed{Title: "t", Body: "@a", State: "open", Labels: []string{"bug"}}
	if err := s.SaveGitHubIssueLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGitHubIssueLink(ctx, GitHubIssueLink{IssueID: ids[1], RepoID: 7, Number: 3}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("a second issue with the same number: %v", err)
	}
	// The project had another repository for a while.
	if err := s.SaveGitHubIssueLink(ctx, GitHubIssueLink{IssueID: ids[0], RepoID: 8, Number: 1}); err != nil {
		t.Fatal(err)
	}
	c, err := s.AddIssueComment(ctx, protocol.IssueAddCommentParams{IssueID: ids[0], Body: "c"})
	if err != nil {
		t.Fatal(err)
	}
	comment := GitHubCommentLink{CommentID: c.ID, IssueID: ids[0], RepoID: 7, GitHubID: 9, URL: "u", Marker: "m", TriedAt: time.Unix(6, 0).UTC(), Agreed: "c", Problem: "p"}
	if err := s.SaveGitHubCommentLink(ctx, comment); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGitHubCommentLink(ctx, GitHubCommentLink{CommentID: "other", IssueID: ids[0], RepoID: 7, GitHubID: 9}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("a second comment with the same ID: %v", err)
	}
	if err := s.DeleteIssue(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	links, err := s.GitHubIssueLinks(ctx, 7)
	if err != nil || len(links) != 2 || !reflect.DeepEqual(links[1], link) {
		t.Fatalf("links: %+v, %v\nwant %+v", links, err, link)
	}
	comments, err := s.GitHubCommentLinks(ctx, 7, ids[0])
	if err != nil || len(comments) != 1 || comments[0] != comment {
		t.Fatalf("comment links: %+v, %v", comments, err)
	}
}

func TestGitHubSyncEndsWithItsProject(t *testing.T) {
	t.Parallel()
	for _, hard := range []bool{false, true} {
		s, ctx := openTestStore(t), t.Context()
		p, other := syncTestProject(t, s, "a"), syncTestProject(t, s, "b")
		if err := s.StartGitHubSync(ctx, GitHubSync{ProjectID: p, RepoID: 7, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteProject(ctx, p, hard); err != nil {
			t.Fatal(err)
		}
		if on, err := s.EnabledGitHubSyncs(ctx); err != nil || len(on) != 0 {
			t.Fatalf("on: %+v, %v", on, err)
		}
		if err := s.StartGitHubSync(ctx, GitHubSync{ProjectID: other, RepoID: 7, StartedAt: time.Now()}); err != nil {
			t.Fatalf("the repository isn't free: %v", err)
		}
		if hard {
			continue
		}
		if err := s.StartGitHubSync(ctx, GitHubSync{ProjectID: p, RepoID: 9, StartedAt: time.Now()}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("an archived project started to sync: %v", err)
		}
		if _, err := s.RestoreProject(ctx, p); err != nil {
			t.Fatal(err)
		}
		if g, err := s.GitHubSync(ctx, p); err != nil || g.Enabled || g.Progress.Problem == "" {
			t.Fatalf("a restored project: %+v, %v", g, err)
		}
	}
}
