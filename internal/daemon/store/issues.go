package store

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	issueLinkKindThread = "thread"
	issueLinkKindPRURL  = "pr_url"
)

// --- Issue States ---

// ListIssueStates returns all issue workflow states ordered by position ASC.
func (s *Store) ListIssueStates(ctx context.Context) ([]protocol.IssueState, error) {
	var out []protocol.IssueState
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		out, err = listIssueStatesConn(ctx, reader)
		return err
	})
	return out, err
}

func listIssueStatesConn(ctx context.Context, db *sqlite.DB) ([]protocol.IssueState, error) {
	rows, err := db.Query(ctx, `SELECT id, name, category, color, position, is_default
		FROM issue_states ORDER BY position ASC, name ASC`)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.IssueState, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, protocol.IssueState{
			ID:        asString(r[0]),
			Name:      asString(r[1]),
			Category:  protocol.IssueStateCategory(asString(r[2])),
			Color:     asString(r[3]),
			Position:  asInt(r[4]),
			IsDefault: asBool(r[5]),
		})
	}
	return out, nil
}

// UpsertIssueState creates or updates an issue workflow state.
func (s *Store) UpsertIssueState(ctx context.Context, st protocol.IssueState) (protocol.IssueState, error) {
	if strings.TrimSpace(st.Name) == "" {
		return protocol.IssueState{}, fmt.Errorf("%w: issue state name is required", ErrInvalidInput)
	}
	if st.ID == "" {
		st.ID = "state_" + uuid.NewString()
	}
	if st.Category == "" {
		st.Category = protocol.IssueCategoryUnstarted
	}

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		stmts := make([]sqlite.Statement, 0, 2)
		if st.IsDefault {
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE issue_states SET is_default = 0 WHERE id != ?`, Args: []any{st.ID}})
		}
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO issue_states (id, name, category, color, position, is_default)
			      VALUES (?, ?, ?, ?, ?, ?)
			      ON CONFLICT(id) DO UPDATE SET
			        name = excluded.name,
			        category = excluded.category,
			        color = excluded.color,
			        position = excluded.position,
			        is_default = excluded.is_default`,
			Args: []any{st.ID, strings.TrimSpace(st.Name), string(st.Category), st.Color, st.Position, boolToInt(st.IsDefault)},
		})
		_, err := writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return protocol.IssueState{}, err
	}
	return st, nil
}

// DeleteIssueState removes an issue state. Fails with ErrConflict if issues still reference it.
func (s *Store) DeleteIssueState(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM issue_states WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// ReorderIssueStates updates the position of each state ID in the given order.
func (s *Store) ReorderIssueStates(ctx context.Context, stateIDs []string) error {
	stmts := make([]sqlite.Statement, 0, len(stateIDs))
	for i, id := range stateIDs {
		stmts = append(stmts, sqlite.Statement{
			SQL:  `UPDATE issue_states SET position = ? WHERE id = ?`,
			Args: []any{i, id},
		})
	}
	if len(stmts) == 0 {
		return nil
	}
	_, err := s.WriteTx(ctx, stmts)
	return err
}

// --- Issue Labels ---

// ListIssueLabels returns all issue labels ordered by name ASC.
func (s *Store) ListIssueLabels(ctx context.Context) ([]protocol.IssueLabel, error) {
	var out []protocol.IssueLabel
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		out, err = listIssueLabelsConn(ctx, reader)
		return err
	})
	return out, err
}

func listIssueLabelsConn(ctx context.Context, db *sqlite.DB) ([]protocol.IssueLabel, error) {
	rows, err := db.Query(ctx, `SELECT id, name, color FROM issue_labels ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.IssueLabel, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, protocol.IssueLabel{
			ID:    asString(r[0]),
			Name:  asString(r[1]),
			Color: asString(r[2]),
		})
	}
	return out, nil
}

// UpsertIssueLabel creates or updates an issue label.
func (s *Store) UpsertIssueLabel(ctx context.Context, label protocol.IssueLabel) (protocol.IssueLabel, error) {
	label.Name = strings.TrimSpace(label.Name)
	if label.Name == "" {
		return protocol.IssueLabel{}, fmt.Errorf("%w: label name is required", ErrInvalidInput)
	}
	if label.ID == "" {
		label.ID = "lbl_" + uuid.NewString()
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO issue_labels (id, name, color)
			      VALUES (?, ?, ?)
			      ON CONFLICT(id) DO UPDATE SET name = excluded.name, color = excluded.color`,
			Args: []any{label.ID, label.Name, label.Color},
		},
	})
	if err != nil {
		return protocol.IssueLabel{}, err
	}
	return label, nil
}

// issueUpdatedAt sets when an issue was changed, given the time. It is always
// later than before, also if the clock went back or another change was written
// since the time was taken: the apps tell by it which of two values is newer.
const issueUpdatedAt = `updated_at = MAX(?, updated_at + 1)`

// DeleteIssueLabel deletes an issue label and its assignments.
func (s *Store) DeleteIssueLabel(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE issues SET ` + issueUpdatedAt + ` WHERE id IN (SELECT issue_id FROM issue_label_assignments WHERE label_id = ?)`, Args: []any{timeToInt64(nowUTC()), id}},
		{SQL: `DELETE FROM issue_labels WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) < 2 || results[1].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Issues ---

// CreateIssue inserts a new issue, assigning an auto-incrementing number and
// prefixed code (project code -> settings issuePrefix -> "CAP").
func (s *Store) CreateIssue(ctx context.Context, p protocol.IssueCreateParams) (protocol.Issue, error) {
	title := strings.TrimSpace(p.Title)
	if title == "" {
		return protocol.Issue{}, fmt.Errorf("%w: issue title is required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	id := cmp.Or(p.ID, "iss_"+uuid.NewString())

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		stateID := p.StateID
		if stateID == "" {
			rows, err := writer.Query(ctx, `SELECT id FROM issue_states ORDER BY is_default DESC, position ASC LIMIT 1`)
			if err != nil {
				return err
			}
			if len(rows.Values) == 0 {
				return fmt.Errorf("%w: no issue states configured", ErrConflict)
			}
			stateID = asString(rows.Values[0][0])
		}

		prefix := "CAP"
		if p.ProjectID != "" {
			pRows, err := writer.Query(ctx, `SELECT code FROM projects WHERE id = ?`, p.ProjectID)
			if err == nil && len(pRows.Values) > 0 {
				if c := strings.TrimSpace(asString(pRows.Values[0][0])); c != "" {
					prefix = strings.ToUpper(c)
				}
			}
		}
		if prefix == "CAP" {
			if pref, err := getPreferencesConn(ctx, writer); err == nil && strings.TrimSpace(pref.IssuePrefix) != "" {
				prefix = strings.ToUpper(strings.TrimSpace(pref.IssuePrefix))
			}
		}

		numRows, err := writer.Query(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM issues`)
		if err != nil {
			return err
		}
		number := 1
		if len(numRows.Values) > 0 {
			number = asInt(numRows.Values[0][0])
		}
		code := fmt.Sprintf("%s-%d", prefix, number)

		posRows, err := writer.Query(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM issues WHERE state_id = ?`, stateID)
		if err != nil {
			return err
		}
		pos := 0
		if len(posRows.Values) > 0 {
			pos = asInt(posRows.Values[0][0])
		}

		captainID, remoteCaptainID := p.CaptainID, ""
		if rows, err := writer.Query(ctx, `SELECT 1 FROM remote_captains WHERE captain_id = ?`, p.CaptainID); err != nil {
			return err
		} else if len(rows.Values) > 0 {
			captainID, remoteCaptainID = "", p.CaptainID
		}

		stmts := []sqlite.Statement{
			{
				SQL: `INSERT INTO issues
				      (id, code, number, project_id, captain_id, remote_captain_id, from_host_id, title, description, state_id, priority, assignee, position, due_date, unread, archived_at, created_at, updated_at)
				      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, NULL, ?, ?)`,
				Args: []any{
					id, code, number, nullString(p.ProjectID), nullString(captainID), remoteCaptainID, p.FromHostID,
					title, p.Description, stateID, int(p.Priority), p.Assignee, pos,
					nullTime(p.DueDate), nowNS, nowNS,
				},
			},
		}
		for _, lblID := range p.LabelIDs {
			if lblID == "" {
				continue
			}
			stmts = append(stmts, sqlite.Statement{
				SQL:  `INSERT OR IGNORE INTO issue_label_assignments (issue_id, label_id) VALUES (?, ?)`,
				Args: []any{id, lblID},
			})
		}

		_, err = writer.Transaction(ctx, append(stmts, issueReceipt(ctx)...))
		return err
	})
	if err != nil {
		return protocol.Issue{}, err
	}
	return s.GetIssue(ctx, id)
}

// GetIssue returns a fully hydrated issue (labels, links, relations).
func (s *Store) GetIssue(ctx context.Context, id string) (protocol.Issue, error) {
	var issue protocol.Issue
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		rows, err := reader.Query(ctx, `SELECT id, code, number, project_id, COALESCE(captain_id, remote_captain_id), title, description, state_id,
			priority, assignee, position, due_date, unread, archived_at, created_at, updated_at, from_host_id
			FROM issues WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		issue = scanIssue(rows.Values[0])
		return hydrateIssueConn(ctx, reader, &issue)
	})
	return issue, err
}

// ListIssues supports both Kanban board and filterable list queries, returning
// matching issues alongside ordered states and available labels.
func (s *Store) ListIssues(ctx context.Context, p protocol.IssueListParams) (protocol.IssueListResult, error) {
	var res protocol.IssueListResult
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		states, err := listIssueStatesConn(ctx, reader)
		if err != nil {
			return err
		}
		labels, err := listIssueLabelsConn(ctx, reader)
		if err != nil {
			return err
		}

		var where []string
		var args []any
		if p.ProjectID != "" {
			where = append(where, "i.project_id = ?")
			args = append(args, p.ProjectID)
		}
		if p.CaptainID != "" {
			where = append(where, "COALESCE(i.captain_id, i.remote_captain_id) = ?")
			args = append(args, p.CaptainID)
		}
		if p.StateID != "" {
			where = append(where, "i.state_id = ?")
			args = append(args, p.StateID)
		}
		if p.LabelID != "" {
			where = append(where, "EXISTS (SELECT 1 FROM issue_label_assignments ila WHERE ila.issue_id = i.id AND ila.label_id = ?)")
			args = append(args, p.LabelID)
		}
		if p.Priority != nil {
			where = append(where, "i.priority = ?")
			args = append(args, int(*p.Priority))
		}
		if q := strings.TrimSpace(p.Query); q != "" {
			like := escapeLike(q)
			where = append(where, `(i.title LIKE ? ESCAPE '\' OR i.code LIKE ? ESCAPE '\' OR i.description LIKE ? ESCAPE '\')`)
			args = append(args, like, like, like)
		}
		if !p.IncludeArchived {
			where = append(where, "i.archived_at IS NULL")
		}

		query := `SELECT i.id, i.code, i.number, i.project_id, COALESCE(i.captain_id, i.remote_captain_id), i.title, i.description, i.state_id,
			i.priority, i.assignee, i.position, i.due_date, i.unread, i.archived_at, i.created_at, i.updated_at, i.from_host_id
			FROM issues i
			LEFT JOIN issue_states s ON s.id = i.state_id`
		if len(where) > 0 {
			query += " WHERE " + strings.Join(where, " AND ")
		}
		query += " ORDER BY COALESCE(s.position, 999) ASC, i.position ASC, i.number DESC"

		rows, err := reader.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		issues := make([]protocol.Issue, 0, len(rows.Values))
		for _, r := range rows.Values {
			iss := scanIssue(r)
			if err := hydrateIssueConn(ctx, reader, &iss); err != nil {
				return err
			}
			issues = append(issues, iss)
		}

		res = protocol.IssueListResult{
			Issues: issues,
			States: states,
			Labels: labels,
		}
		return nil
	})
	return res, err
}

// UpdateIssue applies partial updates (including label/link replacements when non-nil).
func (s *Store) UpdateIssue(ctx context.Context, p protocol.IssueUpdateParams) (protocol.Issue, error) {
	if p.ID == "" {
		return protocol.Issue{}, fmt.Errorf("%w: issue id is required", ErrInvalidInput)
	}
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		nowNS := timeToInt64(nowUTC())
		rows, err := writer.Query(ctx, `SELECT id, code, number, project_id, COALESCE(captain_id, remote_captain_id), title, description, state_id,
			priority, assignee, position, due_date, unread, archived_at, created_at, updated_at, from_host_id
			FROM issues WHERE id = ?`, p.ID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		iss := scanIssue(rows.Values[0])
		if p.Title != nil {
			iss.Title = strings.TrimSpace(*p.Title)
		}
		if p.Description != nil {
			iss.Description = *p.Description
		}
		if p.StateID != nil {
			iss.StateID = *p.StateID
		}
		if p.Priority != nil {
			iss.Priority = *p.Priority
		}
		if p.Assignee != nil {
			iss.Assignee = *p.Assignee
		}
		if p.DueDate != nil {
			iss.DueDate = p.DueDate
		}
		if p.Unread != nil {
			iss.Unread = *p.Unread
		}

		stmts := []sqlite.Statement{
			{
				SQL: `UPDATE issues
				      SET title = ?, description = ?, state_id = ?, priority = ?, assignee = ?, due_date = ?, unread = ?, ` + issueUpdatedAt + `
				      WHERE id = ?`,
				Args: []any{iss.Title, iss.Description, iss.StateID, int(iss.Priority), iss.Assignee, nullTime(iss.DueDate), boolToInt(iss.Unread), nowNS, iss.ID},
			},
		}

		if p.LabelIDs != nil {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `DELETE FROM issue_label_assignments WHERE issue_id = ?`,
				Args: []any{iss.ID},
			})
			for _, lblID := range p.LabelIDs {
				if lblID == "" {
					continue
				}
				stmts = append(stmts, sqlite.Statement{
					SQL:  `INSERT OR IGNORE INTO issue_label_assignments (issue_id, label_id) VALUES (?, ?)`,
					Args: []any{iss.ID, lblID},
				})
			}
		}

		if p.LinkedThreadIDs != nil {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `DELETE FROM issue_links WHERE issue_id = ? AND kind = ?`,
				Args: []any{iss.ID, issueLinkKindThread},
			})
			for _, tid := range p.LinkedThreadIDs {
				if tid == "" {
					continue
				}
				stmts = append(stmts, sqlite.Statement{
					SQL:  `INSERT OR IGNORE INTO issue_links (id, issue_id, kind, target, created_at) VALUES (?, ?, ?, ?, ?)`,
					Args: []any{"lnk_" + uuid.NewString(), iss.ID, issueLinkKindThread, tid, nowNS},
				})
			}
		}

		if p.LinkedPRURLs != nil {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `DELETE FROM issue_links WHERE issue_id = ? AND kind = ?`,
				Args: []any{iss.ID, issueLinkKindPRURL},
			})
			for _, prURL := range p.LinkedPRURLs {
				if prURL == "" {
					continue
				}
				stmts = append(stmts, sqlite.Statement{
					SQL:  `INSERT OR IGNORE INTO issue_links (id, issue_id, kind, target, created_at) VALUES (?, ?, ?, ?, ?)`,
					Args: []any{"lnk_" + uuid.NewString(), iss.ID, issueLinkKindPRURL, prURL, nowNS},
				})
			}
		}

		_, err = writer.Transaction(ctx, append(stmts, issueReceipt(ctx)...))
		return err
	})
	if err != nil {
		return protocol.Issue{}, err
	}
	return s.GetIssue(ctx, p.ID)
}

// MoveIssue moves an issue to a target state and position, re-indexing sibling
// positions cleanly for Kanban drag-and-drop.
func (s *Store) MoveIssue(ctx context.Context, p protocol.IssueMoveParams) (protocol.Issue, error) {
	if p.ID == "" || p.StateID == "" {
		return protocol.Issue{}, fmt.Errorf("%w: issue id and stateId are required", ErrInvalidInput)
	}
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		nowNS := timeToInt64(nowUTC())
		checkRows, err := writer.Query(ctx, `SELECT id FROM issues WHERE id = ?`, p.ID)
		if err != nil {
			return err
		}
		if len(checkRows.Values) == 0 {
			return ErrNotFound
		}

		siblingsRows, err := writer.Query(ctx,
			`SELECT id FROM issues WHERE state_id = ? AND id != ? AND archived_at IS NULL ORDER BY position ASC, number DESC`,
			p.StateID, p.ID)
		if err != nil {
			return err
		}
		ordered := make([]string, 0, len(siblingsRows.Values)+1)
		for _, r := range siblingsRows.Values {
			ordered = append(ordered, asString(r[0]))
		}
		pos := p.Position
		if pos < 0 {
			pos = 0
		}
		if pos > len(ordered) {
			pos = len(ordered)
		}
		ordered = append(ordered, "")
		copy(ordered[pos+1:], ordered[pos:])
		ordered[pos] = p.ID

		stmts := make([]sqlite.Statement, 0, len(ordered))
		for idx, issID := range ordered {
			if issID == p.ID {
				stmts = append(stmts, sqlite.Statement{
					SQL:  `UPDATE issues SET state_id = ?, position = ?, ` + issueUpdatedAt + ` WHERE id = ?`,
					Args: []any{p.StateID, idx, nowNS, issID},
				})
			} else {
				stmts = append(stmts, sqlite.Statement{
					SQL:  `UPDATE issues SET position = ? WHERE id = ?`,
					Args: []any{idx, issID},
				})
			}
		}
		_, err = writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return protocol.Issue{}, err
	}
	return s.GetIssue(ctx, p.ID)
}

// ArchiveIssue archives or unarchives an issue.
func (s *Store) ArchiveIssue(ctx context.Context, id string, archived bool) (protocol.Issue, error) {
	now := nowUTC()
	var archVal any
	if archived {
		archVal = timeToInt64(now)
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE issues SET archived_at = ?, ` + issueUpdatedAt + ` WHERE id = ?`, Args: []any{archVal, timeToInt64(now), id}},
	})
	if err != nil {
		return protocol.Issue{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Issue{}, ErrNotFound
	}
	return s.GetIssue(ctx, id)
}

// DeleteIssue permanently deletes an issue and its cascading relations/comments/links.
func (s *Store) DeleteIssue(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM issues WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Issue Comments, Relations & Links ---

// ListIssueComments returns all comments on an issue ordered chronologically.
func (s *Store) ListIssueComments(ctx context.Context, issueID string) ([]protocol.IssueComment, error) {
	rows, err := s.readQuery(ctx, `SELECT id, issue_id, author, body, created_at, updated_at
		FROM issue_comments WHERE issue_id = ? ORDER BY created_at ASC`, issueID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.IssueComment, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, protocol.IssueComment{
			ID:        asString(r[0]),
			IssueID:   asString(r[1]),
			Author:    asString(r[2]),
			Body:      asString(r[3]),
			CreatedAt: asTime(r[4]),
			UpdatedAt: asTime(r[5]),
		})
	}
	return out, nil
}

// AddIssueComment appends a comment to an issue.
func (s *Store) AddIssueComment(ctx context.Context, p protocol.IssueAddCommentParams) (protocol.IssueComment, error) {
	if p.IssueID == "" || strings.TrimSpace(p.Body) == "" {
		return protocol.IssueComment{}, fmt.Errorf("%w: issueId and body are required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	c := protocol.IssueComment{
		ID:        "icm_" + uuid.NewString(),
		IssueID:   p.IssueID,
		Author:    p.Author,
		Body:      p.Body,
		CreatedAt: now,
		UpdatedAt: now,
	}
	_, err := s.WriteTx(ctx, append([]sqlite.Statement{
		{
			SQL:  `INSERT INTO issue_comments (id, issue_id, author, body, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			Args: []any{c.ID, c.IssueID, c.Author, c.Body, nowNS, nowNS},
		},
		{
			SQL:  `UPDATE issues SET ` + issueUpdatedAt + ` WHERE id = ?`,
			Args: []any{nowNS, c.IssueID},
		},
	}, issueReceipt(ctx)...))
	if err != nil {
		return protocol.IssueComment{}, err
	}
	return c, nil
}

// AddIssueRelation links two issues (blocks, blocked_by, related, duplicate).
func (s *Store) AddIssueRelation(ctx context.Context, p protocol.IssueRelationAddParams) (protocol.IssueRelation, error) {
	if p.IssueID == "" || p.TargetIssueID == "" || p.Kind == "" {
		return protocol.IssueRelation{}, fmt.Errorf("%w: issueId, targetIssueId, and kind are required", ErrInvalidInput)
	}
	if p.IssueID == p.TargetIssueID {
		return protocol.IssueRelation{}, fmt.Errorf("%w: cannot relate an issue to itself", ErrInvalidInput)
	}
	now := nowUTC()
	rel := protocol.IssueRelation{
		ID:            "irel_" + uuid.NewString(),
		IssueID:       p.IssueID,
		TargetIssueID: p.TargetIssueID,
		Kind:          p.Kind,
		CreatedAt:     now,
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `INSERT INTO issue_relations (id, issue_id, target_issue_id, kind, created_at) VALUES (?, ?, ?, ?, ?)`,
			Args: []any{rel.ID, rel.IssueID, rel.TargetIssueID, string(rel.Kind), timeToInt64(now)},
		},
	})
	if err != nil {
		return protocol.IssueRelation{}, err
	}
	if target, err := s.readQuery(ctx, `SELECT code, title FROM issues WHERE id = ?`, rel.TargetIssueID); err == nil && len(target.Values) > 0 {
		rel.TargetCode = asString(target.Values[0][0])
		rel.TargetTitle = asString(target.Values[0][1])
	}
	return rel, nil
}

// DeleteIssueRelation removes an issue relation by ID.
func (s *Store) DeleteIssueRelation(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM issue_relations WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// LinkIssueThread attaches a thread ID to an issue.
func (s *Store) LinkIssueThread(ctx context.Context, issueID, threadID string) error {
	return s.addIssueLink(ctx, issueID, issueLinkKindThread, threadID)
}

// UnlinkIssueThread detaches a thread ID from an issue.
func (s *Store) UnlinkIssueThread(ctx context.Context, issueID, threadID string) error {
	return s.removeIssueLink(ctx, issueID, issueLinkKindThread, threadID)
}

// LinkIssuePR attaches a PR URL to an issue.
func (s *Store) LinkIssuePR(ctx context.Context, issueID, prURL string) error {
	return s.addIssueLink(ctx, issueID, issueLinkKindPRURL, prURL)
}

// UnlinkIssuePR detaches a PR URL from an issue.
func (s *Store) UnlinkIssuePR(ctx context.Context, issueID, prURL string) error {
	return s.removeIssueLink(ctx, issueID, issueLinkKindPRURL, prURL)
}

func (s *Store) addIssueLink(ctx context.Context, issueID, kind, target string) error {
	if issueID == "" || target == "" {
		return fmt.Errorf("%w: issueId and target are required", ErrInvalidInput)
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `INSERT OR IGNORE INTO issue_links (id, issue_id, kind, target, created_at) VALUES (?, ?, ?, ?, ?)`,
			Args: []any{"lnk_" + uuid.NewString(), issueID, kind, target, timeToInt64(nowUTC())},
		},
	})
	return err
}

func (s *Store) removeIssueLink(ctx context.Context, issueID, kind, target string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `DELETE FROM issue_links WHERE issue_id = ? AND kind = ? AND target = ?`,
			Args: []any{issueID, kind, target},
		},
	})
	return err
}

func scanIssue(r []any) protocol.Issue {
	return protocol.Issue{
		ID:          asString(r[0]),
		Code:        asString(r[1]),
		Number:      asInt(r[2]),
		ProjectID:   asString(r[3]),
		CaptainID:   asString(r[4]),
		Title:       asString(r[5]),
		Description: asString(r[6]),
		StateID:     asString(r[7]),
		Priority:    protocol.IssuePriority(asInt(r[8])),
		Assignee:    asString(r[9]),
		Position:    asInt(r[10]),
		DueDate:     asTimePtr(r[11]),
		Unread:      asBool(r[12]),
		ArchivedAt:  asTimePtr(r[13]),
		CreatedAt:   asTime(r[14]),
		UpdatedAt:   asTime(r[15]),
		FromHostID:  asString(r[16]),
	}
}

func hydrateIssueConn(ctx context.Context, db *sqlite.DB, iss *protocol.Issue) error {
	if err := hydrateIssueGitHub(ctx, db, iss); err != nil {
		return err
	}
	lblRows, err := db.Query(ctx, `SELECT label_id FROM issue_label_assignments WHERE issue_id = ? ORDER BY label_id ASC`, iss.ID)
	if err != nil {
		return err
	}
	if len(lblRows.Values) > 0 {
		iss.LabelIDs = make([]string, 0, len(lblRows.Values))
		for _, r := range lblRows.Values {
			iss.LabelIDs = append(iss.LabelIDs, asString(r[0]))
		}
	}

	lnkRows, err := db.Query(ctx, `SELECT kind, target FROM issue_links WHERE issue_id = ? ORDER BY created_at ASC`, iss.ID)
	if err != nil {
		return err
	}
	for _, r := range lnkRows.Values {
		switch asString(r[0]) {
		case issueLinkKindThread:
			iss.LinkedThreadIDs = append(iss.LinkedThreadIDs, asString(r[1]))
		case issueLinkKindPRURL:
			iss.LinkedPRURLs = append(iss.LinkedPRURLs, asString(r[1]))
		}
	}

	relRows, err := db.Query(ctx, `SELECT r.id, r.issue_id, r.target_issue_id, COALESCE(t.code, ''), COALESCE(t.title, ''), r.kind, r.created_at
		FROM issue_relations r
		LEFT JOIN issues t ON t.id = r.target_issue_id
		WHERE r.issue_id = ? ORDER BY r.created_at ASC`, iss.ID)
	if err != nil {
		return err
	}
	if len(relRows.Values) > 0 {
		iss.Relations = make([]protocol.IssueRelation, 0, len(relRows.Values))
		for _, r := range relRows.Values {
			iss.Relations = append(iss.Relations, protocol.IssueRelation{
				ID:            asString(r[0]),
				IssueID:       asString(r[1]),
				TargetIssueID: asString(r[2]),
				TargetCode:    asString(r[3]),
				TargetTitle:   asString(r[4]),
				Kind:          protocol.IssueRelationKind(asString(r[5])),
				CreatedAt:     asTime(r[6]),
			})
		}
	}
	return nil
}
