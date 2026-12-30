package store

import (
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// Every change makes UpdatedAt later, also if the clock went back or a change
// with a later time was written first.
func TestIssueUpdatedAtOnlyGrows(t *testing.T) {
	t.Parallel()
	s, ctx := openTestStore(t), t.Context()
	project := syncTestProject(t, s, "p")
	label, err := s.UpsertIssueLabel(ctx, protocol.IssueLabel{Name: "bug"})
	if err != nil {
		t.Fatal(err)
	}
	iss, err := s.CreateIssue(ctx, protocol.IssueCreateParams{Title: "one", ProjectID: project, StateID: "state_todo"})
	if err != nil {
		t.Fatal(err)
	}
	ahead := time.Now().Add(time.Hour)
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE issues SET updated_at = ? WHERE id = ?`, Args: []any{timeToInt64(ahead), iss.ID}}}); err != nil {
		t.Fatal(err)
	}
	last := ahead
	for _, c := range []struct {
		name string
		do   func() error
	}{
		{"update", func() error {
			_, err := s.UpdateIssue(ctx, protocol.IssueUpdateParams{ID: iss.ID, LabelIDs: []string{label.ID}})
			return err
		}},
		{"move", func() error {
			_, err := s.MoveIssue(ctx, protocol.IssueMoveParams{ID: iss.ID, StateID: "state_done"})
			return err
		}},
		{"archive", func() error { _, err := s.ArchiveIssue(ctx, iss.ID, true); return err }},
		{"comment", func() error {
			_, err := s.AddIssueComment(ctx, protocol.IssueAddCommentParams{IssueID: iss.ID, Body: "hello"})
			return err
		}},
		{"label deleted", func() error { return s.DeleteIssueLabel(ctx, label.ID) }},
		{"GitHub", func() error {
			return s.ApplyGitHubIssue(ctx, GitHubIssueChange{Link: GitHubIssueLink{IssueID: iss.ID, RepoID: 7, Number: 1}, Seen: last, Title: "two", StateID: "state_todo"})
		}},
	} {
		if err := c.do(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, err := s.GetIssue(ctx, iss.ID)
		if err != nil || !got.UpdatedAt.After(last) {
			t.Fatalf("%s: from %v to %v, %v", c.name, last, got.UpdatedAt, err)
		}
		last = got.UpdatedAt
	}
	if want := ahead.Add(6 * time.Nanosecond); !last.Equal(want) {
		t.Errorf("six changes led to %v, not %v", last, want)
	}
}
