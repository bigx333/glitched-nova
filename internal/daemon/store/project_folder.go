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
	// Threads are asked for with the worktrees at their old paths.
	Move func(path string) string
}

// ThreadsOfFolder lists the threads of a project that work in its folder or in a
// worktree, with their ID, code, title and active run only.
func (s *Store) ThreadsOfFolder(ctx context.Context, projectID string) ([]protocol.Thread, error) {
	rows, err := s.readQuery(ctx, `SELECT id, code, title, active_run_id FROM threads
		WHERE project_id = ? AND worktree_mode <> 'scratch' ORDER BY created_at`, projectID)
	if err != nil {
		return nil, err
	}
	var out []protocol.Thread
	for _, r := range rows.Values {
		out = append(out, protocol.Thread{ID: asString(r[0]), Code: asString(r[1]), Title: asString(r[2]), ActiveRunID: asString(r[3])})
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
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE projects SET root_path = '', updated_at = ? WHERE id = ? AND archived_at IS NOT NULL
				AND NOT EXISTS (SELECT 1 FROM threads WHERE project_id = projects.id) AND NOT EXISTS (SELECT 1 FROM issues WHERE project_id = projects.id)`, Args: []any{now, id}})
		}
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE projects SET root_path = ?, updated_at = ? WHERE id = ? AND root_path = ?`, Args: []any{c.Is, now, c.ID, c.Was}})
		set := len(stmts) - 1
		for _, wt := range c.Worktrees {
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE worktrees SET path = ?, repo_path = ?, updated_at = ? WHERE id = ?`, Args: []any{wt.Path, wt.RepoPath, now, wt.ID}})
		}
		// A thread keeps its updated_at: it isn't news to the user.
		for _, t := range []struct{ table, column string }{
			{"threads", "worktree_path"}, {"project_repos", "local_path"}, {"mcp_servers", "cwd"}, {"skills", "source_path"},
		} {
			rows, err := w.Query(ctx, `SELECT DISTINCT `+t.column+` FROM `+t.table+` WHERE project_id = ? AND `+t.column+` <> ''`, c.ID)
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
					SQL:  `UPDATE ` + t.table + ` SET ` + t.column + ` = CASE ` + t.column + cases.String() + ` ELSE ` + t.column + ` END WHERE project_id = ?`,
					Args: append(args, c.ID),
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
		results, err := w.Transaction(ctx, stmts)
		if err == nil && results[set].Changes == 0 {
			err = ErrConflict
		}
		return err
	})
}
