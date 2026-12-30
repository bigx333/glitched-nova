package store

import (
	"context"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// GitHubIssueChange is what a sync does to an issue, all of it or nothing.
type GitHubIssueChange struct {
	Link GitHubIssueLink
	// New is an issue that was made on GitHub. The others below are for one
	// that is here. Seen is its UpdatedAt when the change was worked out.
	New         bool
	ProjectID   string
	Seen        time.Time
	Title       string
	Description string
	StateID     string
	LabelIDs    []string
	NewLabels   []protocol.IssueLabel
	// Lost becomes a comment that stays here.
	Lost string
}

// ApplyGitHubIssue changes or makes an issue together with its link. It is
// ErrConflict if somebody changed the issue since Seen.
func (s *Store) ApplyGitHubIssue(ctx context.Context, c GitHubIssueChange) error {
	link, err := saveGitHubIssueLink(c.Link)
	if err != nil {
		return err
	}
	var also []sqlite.Statement
	for _, l := range c.NewLabels {
		also = append(also, sqlite.Statement{SQL: `INSERT INTO issue_labels (id, name, color) VALUES (?, ?, ?)`, Args: []any{l.ID, l.Name, l.Color}})
	}
	for _, id := range c.LabelIDs {
		also = append(also, sqlite.Statement{SQL: `INSERT OR IGNORE INTO issue_label_assignments (issue_id, label_id) VALUES (?, ?)`, Args: []any{c.Link.IssueID, id}})
	}
	also = append(also, link)
	if c.New {
		_, err := s.CreateIssue(context.WithValue(ctx, issueAlsoKey{}, also), protocol.IssueCreateParams{
			ID: c.Link.IssueID, ProjectID: c.ProjectID, Title: c.Title, Description: c.Description, StateID: c.StateID,
		})
		return err
	}
	return s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		now := timeToInt64(nowUTC())
		rows, err := w.Query(ctx, `SELECT updated_at FROM issues WHERE id = ?`, c.Link.IssueID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 || !asTime(rows.Values[0][0]).Equal(c.Seen) {
			return ErrConflict
		}
		stmts := []sqlite.Statement{
			{SQL: `UPDATE issues SET title = ?, description = ?, state_id = ?, ` + issueUpdatedAt + ` WHERE id = ?`, Args: []any{c.Title, c.Description, c.StateID, now, c.Link.IssueID}},
			{SQL: `DELETE FROM issue_label_assignments WHERE issue_id = ?`, Args: []any{c.Link.IssueID}},
		}
		if c.Lost != "" {
			id := "icm_" + uuid.NewString()
			kept, err := saveGitHubCommentLink(GitHubCommentLink{CommentID: id, IssueID: c.Link.IssueID, RepoID: c.Link.RepoID, OnlyHere: true})
			if err != nil {
				return err
			}
			stmts = append(stmts, kept, sqlite.Statement{
				SQL:  `INSERT INTO issue_comments (id, issue_id, author, body, created_at, updated_at) VALUES (?, ?, 'Nova', ?, ?, ?)`,
				Args: []any{id, c.Link.IssueID, c.Lost, now, now},
			})
		}
		_, err = w.Transaction(ctx, append(stmts, also...))
		return err
	})
}
