package store

import (
	"context"
	"slices"

	"github.com/egoist/mygo/plugins/sqlite"
)

// IssueChange is a change to the hub's issues that a sandbox keeps until the
// hub has answered it.
type IssueChange struct {
	ID       string
	ThreadID string // of the agent who made it, if one did
	Call     []byte
}

// KeepIssueChange adds a change after those that are already kept.
func (s *Store) KeepIssueChange(ctx context.Context, c IssueChange) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `INSERT INTO issue_outbox (id, thread_id, call_json) VALUES (?, ?, ?)`,
		Args: []any{c.ID, c.ThreadID, string(c.Call)},
	}})
	return err
}

// NextIssueChange returns the oldest change that is kept, or nil.
func (s *Store) NextIssueChange(ctx context.Context) (*IssueChange, error) {
	rows, err := s.readQuery(ctx, `SELECT id, thread_id, call_json FROM issue_outbox ORDER BY seq LIMIT 1`)
	if err != nil || len(rows.Values) == 0 {
		return nil, err
	}
	r := rows.Values[0]
	return &IssueChange{ID: asString(r[0]), ThreadID: asString(r[1]), Call: []byte(asString(r[2]))}, nil
}

// DropIssueChange forgets a change that the hub has answered.
func (s *Store) DropIssueChange(ctx context.Context, id string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM issue_outbox WHERE id = ?`, Args: []any{id}}})
	return err
}

type issueReceiptKey struct{}

// issueAlsoKey holds statements that belong to the next change to an issue.
type issueAlsoKey struct{}

// WithIssueReceipt has the next change to an issue recorded under id, together
// with the change itself. A change with an ID that is on record fails.
func WithIssueReceipt(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, issueReceiptKey{}, id)
}

func issueReceipt(ctx context.Context) []sqlite.Statement {
	also, _ := ctx.Value(issueAlsoKey{}).([]sqlite.Statement)
	id, _ := ctx.Value(issueReceiptKey{}).(string)
	if id == "" {
		return also
	}
	return append(slices.Clone(also), sqlite.Statement{
		SQL:  `INSERT INTO command_receipts (command_id, command_type, accepted_at) VALUES (?, 'issue', ?)`,
		Args: []any{id, timeToInt64(nowUTC())},
	})
}
