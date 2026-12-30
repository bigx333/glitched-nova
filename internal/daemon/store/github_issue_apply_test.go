package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestApplyGitHubIssue(t *testing.T) {
	t.Parallel()
	s, ctx := openTestStore(t), t.Context()
	project := syncTestProject(t, s, "p")
	made := GitHubIssueChange{
		New: true, ProjectID: project, Title: "one", Description: "text", StateID: "state_todo", LabelIDs: []string{"lbl_x"},
		Link:      GitHubIssueLink{IssueID: "iss_x", RepoID: 7, Number: 1},
		NewLabels: []protocol.IssueLabel{{ID: "lbl_x", Name: "bug", Color: "#ff0000"}},
	}
	if err := s.ApplyGitHubIssue(ctx, made); err != nil {
		t.Fatal(err)
	}
	// The same issue again, as after a second poll at the same time.
	again := made
	again.Link.IssueID, again.LabelIDs = "iss_y", []string{"lbl_y"}
	again.NewLabels = []protocol.IssueLabel{{ID: "lbl_y", Name: "other"}}
	if err := s.ApplyGitHubIssue(ctx, again); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("GitHub's issue is here twice: %v", err)
	}
	iss, err := s.GetIssue(ctx, "iss_x")
	if err != nil || iss.Title != "one" || iss.ProjectID != project || len(iss.LabelIDs) != 1 || iss.Code == "" {
		t.Fatalf("%+v, %v", iss, err)
	}
	if _, err := s.GetIssue(ctx, "iss_y"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an issue without its link: %v", err)
	}
	if l, err := s.ListIssues(ctx, protocol.IssueListParams{}); err != nil || slices.ContainsFunc(l.Labels, func(l protocol.IssueLabel) bool { return l.Name == "other" }) {
		t.Fatalf("a label of an issue that didn't come in: %+v, %v", l.Labels, err)
	}

	change := GitHubIssueChange{Link: made.Link, Seen: iss.UpdatedAt.Add(-time.Second), Title: "two", Description: "new", StateID: "state_done", Lost: "text"}
	if err := s.ApplyGitHubIssue(ctx, change); !errors.Is(err, ErrConflict) {
		t.Fatalf("it overwrote a newer change: %v", err)
	}
	change.Seen = iss.UpdatedAt
	if err := s.ApplyGitHubIssue(ctx, change); err != nil {
		t.Fatal(err)
	}
	iss, _ = s.GetIssue(ctx, "iss_x")
	comments, _ := s.ListIssueComments(ctx, "iss_x")
	if iss.Title != "two" || iss.StateID != "state_done" || len(iss.LabelIDs) != 0 || len(comments) != 1 || !strings.Contains(comments[0].Body, "text") {
		t.Fatalf("%+v, %+v", iss, comments)
	}
	// It stays here for every repository.
	for _, repo := range []int64{7, 8} {
		if l, err := s.GitHubCommentLinks(ctx, repo, "iss_x"); err != nil || len(l) != 1 || !l[0].OnlyHere {
			t.Fatalf("the lost text could go to repository %d: %+v, %v", repo, l, err)
		}
	}
}
