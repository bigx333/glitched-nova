package store

import (
	"context"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// projectCopiesVersion is the migration since which copies are recorded when they
// are made.
const projectCopiesVersion = 34

// ProjectCopy says that a machine has a copy of a project of the hub, which that
// machine knows under an ID of its own.
type ProjectCopy struct {
	HostID, CopyID, ProjectID, RootPath string
}

// LinkProjectCopy records a copy. What the hub keeps of the machine's threads then
// names the hub's project too. It fails if the machine has another copy of the project,
// or the copy is of another project.
func (s *Store) LinkProjectCopy(ctx context.Context, c ProjectCopy) error {
	was, is := `"projectId":"`+c.CopyID+`"`, `"projectId":"`+c.ProjectID+`"`
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO project_copies (host_id, copy_id, project_id, root_path, created_at) SELECT ?1, ?2, ?3, ?4, ?5
			WHERE NOT EXISTS (SELECT 1 FROM project_copies WHERE host_id = ?1 AND copy_id = ?2 AND project_id = ?3)`,
		Args: []any{c.HostID, c.CopyID, c.ProjectID, c.RootPath, timeToInt64(nowUTC())},
	}, {
		SQL:  `UPDATE hosts SET sandbox_json = replace(sandbox_json, ?, ?) WHERE id = ?`,
		Args: []any{was, is, c.HostID},
	}, {
		SQL:  `UPDATE remote_threads_replica SET thread_json = replace(thread_json, ?, ?) WHERE host_id = ?`,
		Args: []any{was, is, c.HostID},
	}})
	return err
}

// ownSandboxProjects reads sandbox_json of hosts without the projects that are copies.
// The hub's list has those, and the machine's list can be older than the link.
const ownSandboxProjects = `CASE WHEN json_valid(sandbox_json) AND json_type(sandbox_json, '$.cachedProjects') = 'array'
	THEN json_set(sandbox_json, '$.cachedProjects', (SELECT json_group_array(json(p.value)) FROM json_each(sandbox_json, '$.cachedProjects') p
		WHERE NOT EXISTS (SELECT 1 FROM project_copies c WHERE c.host_id = hosts.id AND json_extract(p.value, '$.id') IN (c.copy_id, c.project_id))))
	ELSE sandbox_json END`

// ProjectCopiesOn lists the copies that a machine has.
func (s *Store) ProjectCopiesOn(ctx context.Context, hostID string) ([]ProjectCopy, error) {
	return s.projectCopies(ctx, `host_id = ?`, hostID)
}

// ProjectCopiesNamed lists the copies with an ID. There are several if a machine was
// made from a snapshot of another.
func (s *Store) ProjectCopiesNamed(ctx context.Context, copyID string) ([]ProjectCopy, error) {
	return s.projectCopies(ctx, `copy_id = ?`, copyID)
}

func (s *Store) projectCopies(ctx context.Context, where string, args ...any) ([]ProjectCopy, error) {
	rows, err := s.readQuery(ctx, `SELECT host_id, copy_id, project_id, root_path FROM project_copies WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	var out []ProjectCopy
	for _, r := range rows.Values {
		out = append(out, ProjectCopy{asString(r[0]), asString(r[1]), asString(r[2]), asString(r[3])})
	}
	return out, nil
}

// ProjectCopiesSince is when this hub began to record copies as it makes them.
func (s *Store) ProjectCopiesSince(ctx context.Context) (time.Time, error) {
	rows, err := s.readQuery(ctx, `SELECT applied_at FROM schema_migrations WHERE version = ?`, projectCopiesVersion)
	if err != nil {
		return time.Time{}, err
	}
	if len(rows.Values) == 0 {
		return time.Time{}, ErrNotFound
	}
	return asTime(rows.Values[0][0]), nil
}

func hydrateProjectPlaces(ctx context.Context, db *sqlite.DB, p *protocol.Project) error {
	rows, err := db.Query(ctx, `SELECT host_id, root_path FROM project_copies WHERE project_id = ? ORDER BY created_at, host_id`, p.ID)
	if err != nil {
		return err
	}
	for _, r := range rows.Values {
		p.Places = append(p.Places, protocol.ProjectPlace{HostID: asString(r[0]), RootPath: asString(r[1])})
	}
	return nil
}
