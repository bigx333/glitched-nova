package store

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// --- Projects ---

// CreateProject inserts a new project (local path or Cloud Git URL) and returns it.
func (s *Store) CreateProject(ctx context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	name := strings.TrimSpace(p.Name)
	rootPath := strings.TrimSpace(p.RootPath)
	repoURL := strings.TrimSpace(p.RepoURL)
	if name == "" || (rootPath == "" && repoURL == "") {
		return protocol.Project{}, fmt.Errorf("%w: project name and rootPath or repoUrl are required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	proj := protocol.Project{
		ID:            "proj_" + uuid.NewString(),
		HostID:        strings.TrimSpace(p.HostID),
		Name:          name,
		Code:          strings.ToUpper(strings.TrimSpace(p.Code)),
		Description:   p.Description,
		RootPath:      rootPath,
		RepoIdentity:  repoURL,
		DefaultBranch: p.DefaultBranch,
		Icon:          p.Icon,
		Color:         p.Color,
		LastTouchedAt: &now,
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO projects
			      (id, name, code, description, root_path, repo_identity, default_branch, icon, color, logo_path, archived_at, last_touched_at, created_at, updated_at, host_id)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', NULL, ?, ?, ?, ?)`,
			Args: []any{
				proj.ID, proj.Name, proj.Code, proj.Description, proj.RootPath, proj.RepoIdentity,
				proj.DefaultBranch, proj.Icon, proj.Color, nowNS, nowNS, nowNS, proj.HostID,
			},
		},
	})
	if err != nil {
		return protocol.Project{}, err
	}
	proj.RepoIdentity = protocol.WithoutLogin(proj.RepoIdentity)
	return proj, nil
}

// ProjectCloneAddress returns protocol.ProjectCloneURL as it was saved, so with
// the login that the user may have given with it. Everything else that reads
// projects gets addresses without one.
func (s *Store) ProjectCloneAddress(ctx context.Context, id string) (string, error) {
	rows, err := s.readQuery(ctx, `SELECT p.repo_identity, r.remote_url, r.repo_full_name FROM projects p
		LEFT JOIN project_repos r ON r.project_id = p.id WHERE p.id = ? ORDER BY r.position ASC, r.name ASC`, id)
	if err != nil {
		return "", err
	}
	var proj protocol.Project
	for _, r := range rows.Values {
		proj.RepoIdentity = asString(r[0])
		proj.Repos = append(proj.Repos, protocol.ProjectRepo{RemoteURL: asString(r[1]), RepoFullName: asString(r[2])})
	}
	return protocol.ProjectCloneURL(proj), nil
}

// GetProject fetches a single project by ID along with its repos and setup.
func (s *Store) GetProject(ctx context.Context, id string) (protocol.Project, error) {
	var proj protocol.Project
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		rows, err := reader.Query(ctx, `SELECT id, name, code, description, root_path, repo_identity, default_branch,
			icon, color, logo_path, archived_at, last_touched_at, created_at, updated_at, host_id
			FROM projects WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		proj = scanProject(rows.Values[0])

		repos, err := listProjectReposConn(ctx, reader, proj.ID)
		if err != nil {
			return err
		}
		proj.Repos = repos

		setup, err := getProjectSetupConn(ctx, reader, proj.ID)
		if err != nil {
			return err
		}
		proj.Setup = setup
		if err := hydrateProjectPlaces(ctx, reader, &proj); err != nil {
			return err
		}
		return hydrateProjectGitHub(ctx, reader, &proj)
	})
	return proj, err
}

// GetProjectByRootPath looks up a project by its unique non-empty root_path.
func (s *Store) GetProjectByRootPath(ctx context.Context, rootPath string) (protocol.Project, error) {
	if strings.TrimSpace(rootPath) == "" {
		return protocol.Project{}, ErrNotFound
	}
	rows, err := s.readQuery(ctx, `SELECT id FROM projects WHERE root_path = ?`, rootPath)
	if err != nil {
		return protocol.Project{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Project{}, ErrNotFound
	}
	return s.GetProject(ctx, asString(rows.Values[0][0]))
}

// ListProjects lists projects ordered by last_touched_at / updated_at DESC.
func (s *Store) ListProjects(ctx context.Context, includeArchived bool) ([]protocol.Project, error) {
	return s.ListProjectsByHost(ctx, protocol.ProjectListParams{IncludeArchived: includeArchived})
}

// ListProjectsByHost lists projects filtered by optional HostID and archive state.
func (s *Store) ListProjectsByHost(ctx context.Context, p protocol.ProjectListParams) ([]protocol.Project, error) {
	var projects []protocol.Project
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var where []string
		var args []any
		if !p.IncludeArchived {
			where = append(where, "archived_at IS NULL")
		}
		if hid := strings.TrimSpace(p.HostID); hid != "" {
			if hid == string(protocol.HostKindLocal) {
				where = append(where, "(host_id = '' OR host_id = 'local')")
			} else {
				where = append(where, "host_id = ?")
				args = append(args, hid)
			}
		}
		query := `SELECT id, name, code, description, root_path, repo_identity, default_branch,
			icon, color, logo_path, archived_at, last_touched_at, created_at, updated_at, host_id
			FROM projects`
		if len(where) > 0 {
			query += " WHERE " + strings.Join(where, " AND ")
		}
		query += ` ORDER BY COALESCE(last_touched_at, updated_at) DESC, name ASC`

		rows, err := reader.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		projects = make([]protocol.Project, 0, len(rows.Values))
		for _, r := range rows.Values {
			proj := scanProject(r)
			if repos, err := listProjectReposConn(ctx, reader, proj.ID); err == nil && len(repos) > 0 {
				proj.Repos = repos
			}
			if setup, err := getProjectSetupConn(ctx, reader, proj.ID); err == nil {
				proj.Setup = setup
			}
			if err := cmp.Or(hydrateProjectGitHub(ctx, reader, &proj), hydrateProjectPlaces(ctx, reader, &proj)); err != nil {
				return err
			}
			projects = append(projects, proj)
		}
		return nil
	})
	return projects, err
}

// UpdateProject applies partial field updates to a project.
func (s *Store) UpdateProject(ctx context.Context, p protocol.ProjectUpdateParams) (protocol.Project, error) {
	if p.ID == "" {
		return protocol.Project{}, fmt.Errorf("%w: project id is required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)

	var updated protocol.Project
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT id, name, code, description, root_path, repo_identity, default_branch,
			icon, color, logo_path, archived_at, last_touched_at, created_at, updated_at, host_id
			FROM projects WHERE id = ?`, p.ID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		proj := scanProject(rows.Values[0])
		if p.Name != nil {
			proj.Name = strings.TrimSpace(*p.Name)
		}
		if p.Code != nil {
			proj.Code = strings.ToUpper(strings.TrimSpace(*p.Code))
		}
		if p.Description != nil {
			proj.Description = *p.Description
		}
		if p.DefaultBranch != nil {
			proj.DefaultBranch = *p.DefaultBranch
		}
		if p.Icon != nil {
			proj.Icon = *p.Icon
		}
		if p.Color != nil {
			proj.Color = *p.Color
		}
		if p.LogoPath != nil {
			proj.LogoPath = *p.LogoPath
		}
		proj.UpdatedAt = now

		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL: `UPDATE projects
				      SET name = ?, code = ?, description = ?, default_branch = ?, icon = ?, color = ?, logo_path = ?, updated_at = ?
				      WHERE id = ?`,
				Args: []any{proj.Name, proj.Code, proj.Description, proj.DefaultBranch, proj.Icon, proj.Color, proj.LogoPath, nowNS, proj.ID},
			},
		})
		if err != nil {
			return err
		}
		updated = proj
		return nil
	})
	if err != nil {
		return protocol.Project{}, err
	}
	return s.GetProject(ctx, updated.ID)
}

// DeleteProject soft-archives a project when hard is false, or permanently removes it when hard is true.
func (s *Store) DeleteProject(ctx context.Context, id string, hard bool) error {
	nowNS := timeToInt64(nowUTC())
	var stmts []sqlite.Statement
	if hard {
		stmts = []sqlite.Statement{{SQL: `DELETE FROM projects WHERE id = ?`, Args: []any{id}}}
	} else {
		stmts = []sqlite.Statement{
			{SQL: `UPDATE projects SET archived_at = ?, updated_at = ? WHERE id = ?`, Args: []any{nowNS, nowNS, id}},
			stopGitHubSync(id, "Sync with GitHub was turned off when the project was archived."),
		}
	}
	results, err := s.WriteTx(ctx, stmts)
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// RestoreProject clears archived_at on a soft-deleted project.
func (s *Store) RestoreProject(ctx context.Context, id string) (protocol.Project, error) {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE projects SET archived_at = NULL, updated_at = ? WHERE id = ?`, Args: []any{nowNS, id}},
	})
	if err != nil {
		return protocol.Project{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Project{}, ErrNotFound
	}
	return s.GetProject(ctx, id)
}

// TouchProject updates last_touched_at and optional repo_identity on a project.
func (s *Store) TouchProject(ctx context.Context, id, repoIdentity string) error {
	nowNS := timeToInt64(nowUTC())
	var stmt sqlite.Statement
	if repoIdentity != "" {
		stmt = sqlite.Statement{
			SQL:  `UPDATE projects SET repo_identity = ?, last_touched_at = ?, updated_at = ? WHERE id = ?`,
			Args: []any{repoIdentity, nowNS, nowNS, id},
		}
	} else {
		stmt = sqlite.Statement{
			SQL:  `UPDATE projects SET last_touched_at = ?, updated_at = ? WHERE id = ?`,
			Args: []any{nowNS, nowNS, id},
		}
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{stmt})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func scanProject(r []any) protocol.Project {
	p := protocol.Project{
		ID:            asString(r[0]),
		Name:          asString(r[1]),
		Code:          asString(r[2]),
		Description:   asString(r[3]),
		RootPath:      asString(r[4]),
		RepoIdentity:  asString(r[5]),
		DefaultBranch: asString(r[6]),
		Icon:          asString(r[7]),
		Color:         asString(r[8]),
		LogoPath:      asString(r[9]),
		ArchivedAt:    asTimePtr(r[10]),
		LastTouchedAt: asTimePtr(r[11]),
		CreatedAt:     asTime(r[12]),
		UpdatedAt:     asTime(r[13]),
	}
	if len(r) > 14 {
		p.HostID = asString(r[14])
	}
	p.RepoIdentity = protocol.WithoutLogin(p.RepoIdentity)
	return p
}

// --- Project Repos ---

// UpsertProjectRepo inserts or updates a repository linked to a project.
func (s *Store) UpsertProjectRepo(ctx context.Context, repo protocol.ProjectRepo) (protocol.ProjectRepo, error) {
	if repo.ProjectID == "" || repo.LocalPath == "" {
		return protocol.ProjectRepo{}, fmt.Errorf("%w: projectId and localPath are required", ErrInvalidInput)
	}
	if repo.ID == "" {
		repo.ID = "repo_" + uuid.NewString()
	}
	if repo.Mode == "" {
		repo.Mode = "worktree"
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO project_repos (id, project_id, name, repo_full_name, local_path, remote_url, base_branch, mode, position)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			      ON CONFLICT(id) DO UPDATE SET
			        name = excluded.name,
			        repo_full_name = excluded.repo_full_name,
			        local_path = excluded.local_path,
			        remote_url = excluded.remote_url,
			        base_branch = excluded.base_branch,
			        mode = excluded.mode,
			        position = excluded.position`,
			Args: []any{repo.ID, repo.ProjectID, repo.Name, repo.RepoFullName, repo.LocalPath, repo.RemoteURL, repo.BaseBranch, repo.Mode, repo.Position},
		},
	})
	if err != nil {
		return protocol.ProjectRepo{}, err
	}
	repo.RemoteURL = protocol.WithoutLogin(repo.RemoteURL)
	return repo, nil
}

// ListProjectRepos lists repositories linked to a project in position order.
func (s *Store) ListProjectRepos(ctx context.Context, projectID string) ([]protocol.ProjectRepo, error) {
	var out []protocol.ProjectRepo
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		out, err = listProjectReposConn(ctx, reader, projectID)
		return err
	})
	return out, err
}

func listProjectReposConn(ctx context.Context, db *sqlite.DB, projectID string) ([]protocol.ProjectRepo, error) {
	rows, err := db.Query(ctx, `SELECT id, project_id, name, repo_full_name, local_path, remote_url, base_branch, mode, position
		FROM project_repos WHERE project_id = ? ORDER BY position ASC, name ASC`, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.ProjectRepo, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, protocol.ProjectRepo{
			ID:           asString(r[0]),
			ProjectID:    asString(r[1]),
			Name:         asString(r[2]),
			RepoFullName: asString(r[3]),
			LocalPath:    asString(r[4]),
			RemoteURL:    protocol.WithoutLogin(asString(r[5])),
			BaseBranch:   asString(r[6]),
			Mode:         asString(r[7]),
			Position:     asInt(r[8]),
		})
	}
	return out, nil
}

// DeleteProjectRepo removes a repo link from a project.
func (s *Store) DeleteProjectRepo(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM project_repos WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Project Setups ---

// GetProjectSetup returns the setup scripts for a project (or ErrNotFound if not configured).
func (s *Store) GetProjectSetup(ctx context.Context, projectID string) (protocol.ProjectSetup, error) {
	var setup *protocol.ProjectSetup
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		setup, err = getProjectSetupConn(ctx, reader, projectID)
		return err
	})
	if err != nil {
		return protocol.ProjectSetup{}, err
	}
	if setup == nil {
		return protocol.ProjectSetup{}, ErrNotFound
	}
	return *setup, nil
}

func getProjectSetupConn(ctx context.Context, db *sqlite.DB, projectID string) (*protocol.ProjectSetup, error) {
	rows, err := db.Query(ctx, `SELECT project_id, version, hooks_json, install_script, run_script, last_status, last_log, last_run_at, updated_at
		FROM project_setups WHERE project_id = ?`, projectID)
	if err != nil {
		return nil, err
	}
	if len(rows.Values) == 0 {
		return nil, nil
	}
	r := rows.Values[0]
	var hooks []protocol.ProjectSetupHook
	_ = unmarshalJSONString(asString(r[2]), &hooks)
	return &protocol.ProjectSetup{
		ProjectID:     asString(r[0]),
		Version:       asInt(r[1]),
		Hooks:         hooks,
		InstallScript: asString(r[3]),
		RunScript:     asString(r[4]),
		LastStatus:    asString(r[5]),
		LastLog:       asString(r[6]),
		LastRunAt:     asTimePtr(r[7]),
		UpdatedAt:     asTime(r[8]),
	}, nil
}

// UpsertProjectSetup creates or increments-version updates a project's setup hooks and scripts.
func (s *Store) UpsertProjectSetup(ctx context.Context, p protocol.ProjectSetupUpdateParams) (protocol.ProjectSetup, error) {
	if p.ProjectID == "" {
		return protocol.ProjectSetup{}, fmt.Errorf("%w: projectId is required", ErrInvalidInput)
	}
	hooksJSON, err := marshalJSONString(p.Hooks)
	if err != nil {
		return protocol.ProjectSetup{}, err
	}
	if hooksJSON == "" || hooksJSON == "null" {
		hooksJSON = "[]"
	}
	now := nowUTC()
	nowNS := timeToInt64(now)

	_, err = s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO project_setups (project_id, version, hooks_json, install_script, run_script, last_status, last_log, last_run_at, updated_at)
			      VALUES (?, 1, ?, ?, ?, 'idle', '', NULL, ?)
			      ON CONFLICT(project_id) DO UPDATE SET
			        version = project_setups.version + 1,
			        hooks_json = excluded.hooks_json,
			        install_script = excluded.install_script,
			        run_script = excluded.run_script,
			        updated_at = excluded.updated_at`,
			Args: []any{p.ProjectID, hooksJSON, p.InstallScript, p.RunScript, nowNS},
		},
	})
	if err != nil {
		return protocol.ProjectSetup{}, err
	}
	return s.GetProjectSetup(ctx, p.ProjectID)
}

// UpdateProjectSetupRunStatus records the execution outcome of project setup hooks.
func (s *Store) UpdateProjectSetupRunStatus(ctx context.Context, projectID, status, logText string, runAt time.Time) error {
	now := nowUTC()
	if runAt.IsZero() {
		runAt = now
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE project_setups SET last_status = ?, last_log = ?, last_run_at = ?, updated_at = ? WHERE project_id = ?`,
			Args: []any{status, logText, timeToInt64(runAt), timeToInt64(now), projectID},
		},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Environment Variables ---

// ListEnvVars lists env vars for a scope/scopeId, redacting Secret values unless Reveal is true.
func (s *Store) ListEnvVars(ctx context.Context, p protocol.ProjectEnvListParams) ([]protocol.EnvVar, error) {
	rows, err := s.readQuery(ctx, `SELECT id, scope, scope_id, key, value, secret, created_at, updated_at
		FROM env_vars WHERE scope = ? AND scope_id = ? ORDER BY key ASC`, string(p.Scope), p.ScopeID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.EnvVar, 0, len(rows.Values))
	for _, r := range rows.Values {
		ev := protocol.EnvVar{
			ID:        asString(r[0]),
			Scope:     protocol.EnvVarScope(asString(r[1])),
			ScopeID:   asString(r[2]),
			Key:       asString(r[3]),
			Value:     asString(r[4]),
			Secret:    asBool(r[5]),
			CreatedAt: asTime(r[6]),
			UpdatedAt: asTime(r[7]),
		}
		if ev.Secret && !p.Reveal {
			ev.Value = ""
		}
		out = append(out, ev)
	}
	return out, nil
}

// SetEnvVar upserts an environment variable by (scope, scopeId, key).
func (s *Store) SetEnvVar(ctx context.Context, p protocol.ProjectEnvSetParams) (protocol.EnvVar, error) {
	key := strings.TrimSpace(p.Key)
	if p.Scope == "" || key == "" {
		return protocol.EnvVar{}, fmt.Errorf("%w: env scope and key are required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	id := "env_" + uuid.NewString()

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO env_vars (id, scope, scope_id, key, value, secret, created_at, updated_at)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			      ON CONFLICT(scope, scope_id, key) DO UPDATE SET
			        value = excluded.value,
			        secret = excluded.secret,
			        updated_at = excluded.updated_at`,
			Args: []any{id, string(p.Scope), p.ScopeID, key, p.Value, boolToInt(p.Secret), nowNS, nowNS},
		},
	})
	if err != nil {
		return protocol.EnvVar{}, err
	}

	rows, err := s.readQuery(ctx, `SELECT id, scope, scope_id, key, value, secret, created_at, updated_at
		FROM env_vars WHERE scope = ? AND scope_id = ? AND key = ?`, string(p.Scope), p.ScopeID, key)
	if err != nil {
		return protocol.EnvVar{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.EnvVar{}, ErrNotFound
	}
	r := rows.Values[0]
	return protocol.EnvVar{
		ID:        asString(r[0]),
		Scope:     protocol.EnvVarScope(asString(r[1])),
		ScopeID:   asString(r[2]),
		Key:       asString(r[3]),
		Value:     asString(r[4]),
		Secret:    asBool(r[5]),
		CreatedAt: asTime(r[6]),
		UpdatedAt: asTime(r[7]),
	}, nil
}

// DeleteEnvVar deletes an environment variable by (scope, scopeId, key).
func (s *Store) DeleteEnvVar(ctx context.Context, p protocol.ProjectEnvDeleteParams) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `DELETE FROM env_vars WHERE scope = ? AND scope_id = ? AND key = ?`,
			Args: []any{string(p.Scope), p.ScopeID, p.Key},
		},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// ResolveEnvVars returns merged unredacted key->value env vars applying precedence:
// global < project < thread.
func (s *Store) ResolveEnvVars(ctx context.Context, projectID, threadID string) (map[string]string, error) {
	return s.envVars(ctx, projectID, threadID, true)
}

// PlainEnvVars is ResolveEnvVars without the variables that are marked as secret.
func (s *Store) PlainEnvVars(ctx context.Context, projectID, threadID string) (map[string]string, error) {
	return s.envVars(ctx, projectID, threadID, false)
}

func (s *Store) envVars(ctx context.Context, projectID, threadID string, secrets bool) (map[string]string, error) {
	merged := make(map[string]string)
	scopes := []struct {
		scope   protocol.EnvVarScope
		scopeID string
	}{
		{protocol.EnvScopeGlobal, ""},
	}
	if projectID != "" {
		scopes = append(scopes, struct {
			scope   protocol.EnvVarScope
			scopeID string
		}{protocol.EnvScopeProject, projectID})
	}
	if threadID != "" {
		scopes = append(scopes, struct {
			scope   protocol.EnvVarScope
			scopeID string
		}{protocol.EnvScopeThread, threadID})
	}
	for _, sc := range scopes {
		vars, err := s.ListEnvVars(ctx, protocol.ProjectEnvListParams{
			Scope:   sc.scope,
			ScopeID: sc.scopeID,
			Reveal:  true,
		})
		if err != nil {
			return nil, err
		}
		for _, v := range vars {
			if v.Secret && !secrets {
				delete(merged, v.Key)
				continue
			}
			merged[v.Key] = v.Value
		}
	}
	return merged, nil
}

// --- Worktrees ---

// UpsertWorktree inserts or updates a Nova-managed git worktree record.
func (s *Store) UpsertWorktree(ctx context.Context, wt protocol.Worktree) (protocol.Worktree, error) {
	if wt.Path == "" || wt.RepoPath == "" {
		return protocol.Worktree{}, fmt.Errorf("%w: worktree path and repoPath are required", ErrInvalidInput)
	}
	now := nowUTC()
	if wt.ID == "" {
		wt.ID = "wt_" + uuid.NewString()
	}
	if wt.CreatedAt.IsZero() {
		wt.CreatedAt = now
	}
	wt.UpdatedAt = now

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO worktrees
			      (id, project_id, thread_id, name, path, repo_path, branch, base_branch, head_sha, dirty, disk_bytes, archived_at, created_at, updated_at, host_id)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			      ON CONFLICT(path) DO UPDATE SET
			        project_id = excluded.project_id,
			        thread_id = excluded.thread_id,
			        name = excluded.name,
			        repo_path = excluded.repo_path,
			        branch = excluded.branch,
			        base_branch = excluded.base_branch,
			        head_sha = excluded.head_sha,
			        dirty = excluded.dirty,
			        disk_bytes = excluded.disk_bytes,
			        archived_at = excluded.archived_at,
			        updated_at = excluded.updated_at,
			        host_id = excluded.host_id`,
			Args: []any{
				wt.ID, nullString(wt.ProjectID), wt.ThreadID, wt.Name, wt.Path, wt.RepoPath,
				wt.Branch, wt.BaseBranch, wt.HeadSHA, boolToInt(wt.Dirty), wt.DiskBytes,
				nullTime(wt.ArchivedAt), timeToInt64(wt.CreatedAt), timeToInt64(wt.UpdatedAt), strings.TrimSpace(wt.HostID),
			},
		},
	})
	if err != nil {
		return protocol.Worktree{}, err
	}
	return s.GetWorktreeByPath(ctx, wt.Path)
}

// GetWorktree returns a worktree by ID.
func (s *Store) GetWorktree(ctx context.Context, id string) (protocol.Worktree, error) {
	rows, err := s.readQuery(ctx, `SELECT id, project_id, thread_id, name, path, repo_path, branch, base_branch, head_sha, dirty, disk_bytes, archived_at, created_at, updated_at, host_id
		FROM worktrees WHERE id = ?`, id)
	if err != nil {
		return protocol.Worktree{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Worktree{}, ErrNotFound
	}
	return scanWorktree(rows.Values[0]), nil
}

// GetWorktreeByPath returns a worktree by its unique path.
func (s *Store) GetWorktreeByPath(ctx context.Context, path string) (protocol.Worktree, error) {
	rows, err := s.readQuery(ctx, `SELECT id, project_id, thread_id, name, path, repo_path, branch, base_branch, head_sha, dirty, disk_bytes, archived_at, created_at, updated_at, host_id
		FROM worktrees WHERE path = ?`, path)
	if err != nil {
		return protocol.Worktree{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Worktree{}, ErrNotFound
	}
	return scanWorktree(rows.Values[0]), nil
}

// ListWorktrees lists managed worktrees filtered by host, project, and archive state.
func (s *Store) ListWorktrees(ctx context.Context, p protocol.WorktreeListParams) ([]protocol.Worktree, error) {
	var where []string
	var args []any
	if hid := strings.TrimSpace(p.HostID); hid != "" {
		if hid == string(protocol.HostKindLocal) {
			where = append(where, "(host_id = '' OR host_id = 'local')")
		} else {
			where = append(where, "host_id = ?")
			args = append(args, hid)
		}
	}
	if p.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, p.ProjectID)
	}
	if !p.IncludeArchived {
		where = append(where, "archived_at IS NULL")
	}
	query := `SELECT id, project_id, thread_id, name, path, repo_path, branch, base_branch, head_sha, dirty, disk_bytes, archived_at, created_at, updated_at, host_id FROM worktrees`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY updated_at DESC"

	rows, err := s.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Worktree, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanWorktree(r))
	}
	return out, nil
}

// ArchiveWorktree marks a worktree archived.
func (s *Store) ArchiveWorktree(ctx context.Context, id string) (protocol.Worktree, error) {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE worktrees SET archived_at = ?, updated_at = ? WHERE id = ?`, Args: []any{nowNS, nowNS, id}},
	})
	if err != nil {
		return protocol.Worktree{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Worktree{}, ErrNotFound
	}
	return s.GetWorktree(ctx, id)
}

// RestoreWorktree unarchives a worktree.
func (s *Store) RestoreWorktree(ctx context.Context, id string) (protocol.Worktree, error) {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE worktrees SET archived_at = NULL, updated_at = ? WHERE id = ?`, Args: []any{nowNS, id}},
	})
	if err != nil {
		return protocol.Worktree{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Worktree{}, ErrNotFound
	}
	return s.GetWorktree(ctx, id)
}

// DeleteWorktree permanently removes a worktree record.
func (s *Store) DeleteWorktree(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM worktrees WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func scanWorktree(r []any) protocol.Worktree {
	wt := protocol.Worktree{
		ID:         asString(r[0]),
		ProjectID:  asString(r[1]),
		ThreadID:   asString(r[2]),
		Name:       asString(r[3]),
		Path:       asString(r[4]),
		RepoPath:   asString(r[5]),
		Branch:     asString(r[6]),
		BaseBranch: asString(r[7]),
		HeadSHA:    asString(r[8]),
		Dirty:      asBool(r[9]),
		DiskBytes:  asInt64(r[10]),
		ArchivedAt: asTimePtr(r[11]),
		CreatedAt:  asTime(r[12]),
		UpdatedAt:  asTime(r[13]),
	}
	if len(r) > 14 {
		wt.HostID = asString(r[14])
	}
	return wt
}
