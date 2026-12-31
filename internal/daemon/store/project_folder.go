package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// ProjectFolder is a change of the folder of a project from Was to Is.
type ProjectFolder struct {
	ID, Was, Is string
	// Freed are removed projects that give up the folder.
	Freed []string
	// Worktrees are the project's that have another path or repository now.
	Worktrees []protocol.Worktree
	// Move returns where a path in the old folder is now, or else the path itself.
	Move func(path string) string
	// Gone is set if nothing is at Was any more, or the same folder. Then the
	// threads of other projects that work in it move too.
	Gone bool
}

// ThreadPlaces lists all threads with their ID, code, title, active run and the
// folder that they work in, only.
func (s *Store) ThreadPlaces(ctx context.Context) ([]protocol.Thread, error) {
	rows, err := s.readQuery(ctx, `SELECT t.id, t.code, t.title, t.active_run_id, COALESCE(NULLIF(t.worktree_path, ''), p.root_path, '')
		FROM threads t LEFT JOIN projects p ON p.id = t.project_id ORDER BY t.created_at`)
	if err != nil {
		return nil, err
	}
	var out []protocol.Thread
	for _, r := range rows.Values {
		out = append(out, protocol.Thread{ID: asString(r[0]), Code: asString(r[1]), Title: asString(r[2]), ActiveRunID: asString(r[3]), WorktreePath: asString(r[4])})
	}
	return out, nil
}

// ProjectHolds counts the threads and issues of a project.
func (s *Store) ProjectHolds(ctx context.Context, projectID string) (threads, issues int, err error) {
	rows, err := s.readQuery(ctx, `SELECT (SELECT COUNT(*) FROM threads WHERE project_id = ?1), (SELECT COUNT(*) FROM issues WHERE project_id = ?1)`, projectID)
	if err != nil {
		return 0, 0, err
	}
	return asInt(rows.Values[0][0]), asInt(rows.Values[0][1]), nil
}

// SetProjectFolder changes the folder of a project and every path in it that is
// stored for the project, or nothing.
func (s *Store) SetProjectFolder(ctx context.Context, c ProjectFolder) error {
	now := timeToInt64(nowUTC())
	return s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		var stmts []sqlite.Statement
		for _, id := range c.Freed {
			rows, err := w.Query(ctx, `SELECT 1 FROM projects WHERE id = ? AND archived_at IS NOT NULL
				AND NOT EXISTS (SELECT 1 FROM threads WHERE project_id = projects.id) AND NOT EXISTS (SELECT 1 FROM issues WHERE project_id = projects.id)`, id)
			if err != nil {
				return err
			}
			if len(rows.Values) == 0 {
				return fmt.Errorf("%w: the project that was removed is used again", ErrConflict)
			}
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE projects SET root_path = '', updated_at = ? WHERE id = ?`, Args: []any{now, id}})
		}
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE projects SET root_path = ?, updated_at = ? WHERE id = ?`, Args: []any{c.Is, now, c.ID}})
		for _, wt := range c.Worktrees {
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE worktrees SET path = ?, repo_path = ?, updated_at = ? WHERE id = ?`, Args: []any{wt.Path, wt.RepoPath, now, wt.ID}})
		}
		// A thread keeps its updated_at: it isn't news to the user.
		for _, t := range []struct{ table, column string }{
			{"threads", "worktree_path"}, {"project_repos", "local_path"}, {"mcp_servers", "cwd"}, {"skills", "source_path"}, {"effect_outbox", capturedFolder},
		} {
			where := ` WHERE (project_id = ? OR ?) AND ` + t.column + ` <> ''`
			whose := []any{c.ID, c.Gone && t.table == "threads"}
			set, end := t.column+` = `, ``
			if t.table == "effect_outbox" {
				// A checkpoint is of the folder that it was made in. If that is still
				// there, it isn't the project's new one.
				if !c.Gone {
					continue
				}
				where, whose = ` WHERE kind = ?`, []any{EffectCheckpointCapture}
				set, end = `payload_json = json_set(payload_json, '$.worktreePath', `, `)`
			}
			rows, err := w.Query(ctx, `SELECT DISTINCT `+t.column+` FROM `+t.table+where, whose...)
			if err != nil {
				return err
			}
			// In one statement, as a path may move to where another was.
			var cases strings.Builder
			var args []any
			for _, r := range rows.Values {
				if was := asString(r[0]); c.Move(was) != was {
					cases.WriteString(" WHEN ? THEN ?")
					args = append(args, was, c.Move(was))
				}
			}
			if len(args) > 0 {
				stmts = append(stmts, sqlite.Statement{
					SQL:  `UPDATE ` + t.table + ` SET ` + set + `CASE ` + t.column + cases.String() + ` ELSE ` + t.column + ` END` + end + where,
					Args: append(args, whose...),
				})
			}
		}
		rows, err := w.Query(ctx, `SELECT 1 FROM projects WHERE id = ? AND root_path = ?`, c.ID, c.Was)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return fmt.Errorf("%w: the project's folder was changed meanwhile", ErrConflict)
		}
		_, err = w.Transaction(ctx, stmts)
		return err
	})
}
