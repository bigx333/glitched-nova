package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

var threadSelectCols = `
	t.id, t.code, t.kind, t.project_id,
	COALESCE(t.parent_thread_id, (SELECT NULLIF(c.parent_thread_id, '') FROM crew_captains c WHERE c.thread_id = t.id)),
	COALESCE(t.captain_id, (SELECT c.captain_id FROM crew_captains c WHERE c.thread_id = t.id)), t.automation_id,
	t.title, t.title_custom, t.captain_meta_json, t.folder_id, t.pinned, t.settled, t.archived,
	t.unread_count, t.needs_attention, t.status, t.active_run_id, t.provider_id, t.model_id,
	t.effort, t.permission_mode, t.worktree_path, t.worktree_mode, t.branch,
	t.diff_stat_json, t.context_usage_json, t.todos_json, t.pane_layout_json,
	t.last_message_at, t.archived_at, t.created_at, t.updated_at, t.host_id,
	t.speed, t.disposition, t.snoozed_until, t.cache_expires, t.last_turn_ended_at, t.access_before_plan,
	COALESCE((SELECT NULLIF(json_extract(value_json, '$.defaultPermissions'), '') FROM settings WHERE key = '` + settingKeyPreferences + `'), 'supervised'),
	COALESCE((SELECT r.status || ' ' || r.started_at || ' ' || CASE WHEN r.status = 'aborted' AND r.error = '` + protocol.RunErrorRestarted + `' AND r.continues NOT IN ('autopilot', '` + protocol.ContinuesStopped + `') THEN CASE r.continues WHEN '' THEN 'soon' ELSE r.id END || CASE WHEN r.id IN (SELECT json_extract(payload_json, '$.runId') FROM effect_outbox WHERE thread_id = r.thread_id` + unsentStart + `) THEN ' unsent' ELSE '' END ELSE '' END FROM runs r WHERE r.thread_id = t.id ORDER BY r.ordinal DESC LIMIT 1), ''),
	EXISTS (SELECT 1 FROM queued_messages q WHERE q.thread_id = t.id), t.answered_at,
	(SELECT CASE WHEN ` + limitRun + ` THEN runs.id || ' ' || COALESCE(runs.limit_resets_at, 0) || ' ' || ` + limitThen + ` END FROM runs WHERE runs.thread_id = t.id ORDER BY runs.ordinal DESC LIMIT 1)`

// --- Threads ---

// CreateThread creates a new thread (or captain/side_thread/subagent/automation),
// assigns optional folder membership and tags atomically, and returns it.
func (s *Store) CreateThread(ctx context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	return s.createThread(ctx, p, nil, nil)
}

func (s *Store) createThread(ctx context.Context, p protocol.ThreadCreateParams, draft *SubagentState, crew *newCrew) (protocol.Thread, error) {
	now := nowUTC()
	nowNS := timeToInt64(now)

	kind := p.Kind
	if kind == "" {
		kind = protocol.ThreadKindThread
	}
	title := ThreadTitle(strings.TrimSpace(p.Title))
	if title == "" {
		title = "New Thread"
	}
	if draft != nil {
		p.ID = draft.ThreadID
	}
	id := cmp.Or(p.ID, "thr_"+uuid.NewString())
	captainMetaJSON, err := marshalOptionalJSON(p.CaptainMeta)
	if err != nil {
		return protocol.Thread{}, err
	}

	beforePlan := ""
	if before := p.AccessBeforePlan; p.PermissionMode == protocol.PermissionPlan && before != "" && before.Valid() {
		beforePlan = string(before) + " " + uuid.NewString()
	}

	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		if crew == nil {
			// Crew on this machine starting more crew.
			captain, err := captainElsewhere(ctx, writer, p.CaptainID)
			if err != nil {
				return err
			}
			if captain != nil {
				crew, p.CaptainID = &newCrew{captain: *captain}, ""
			}
		}
		var code string
		if p.ProjectID != "" {
			pRows, err := writer.Query(ctx, `SELECT code FROM projects WHERE id = ?`, p.ProjectID)
			if err == nil && len(pRows.Values) > 0 {
				if prefix := strings.TrimSpace(asString(pRows.Values[0][0])); prefix != "" {
					// On from the highest number in use, wherever the thread
					// is by now: a count gives one that is taken after a
					// thread was deleted or moved.
					prefix = strings.ToUpper(prefix) + "-"
					cRows, err := writer.Query(ctx, `SELECT COALESCE(MAX(CAST(substr(code, length(?1) + 1) AS INTEGER)), 0) + 1
						FROM threads WHERE substr(code, 1, length(?1)) = ?1 AND substr(code, length(?1) + 1) NOT GLOB '*[^0-9]*'`, prefix)
					if err != nil {
						return err
					}
					code = fmt.Sprintf("%s%d", prefix, asInt(cRows.Values[0][0]))
				}
			}
		}

		stmts := []sqlite.Statement{
			{
				SQL: `INSERT INTO threads (
					id, code, kind, project_id, parent_thread_id, captain_id, automation_id,
					title, title_custom, captain_meta_json, folder_id, pinned, settled, archived,
					unread_count, needs_attention, status, active_run_id, provider_id, model_id,
					effort, permission_mode, worktree_path, worktree_mode, branch,
					diff_stat_json, context_usage_json, todos_json, pane_layout_json,
					last_message_at, archived_at, created_at, updated_at, host_id,
					speed, disposition, snoozed_until, access_before_plan
				) VALUES (
					?, ?, ?, ?, ?, ?, '',
					?, ?, ?, ?, 0, 0, 0,
					0, 0, ?, '', ?, ?,
					?, ?, ?, ?, ?,
					NULL, NULL, NULL, NULL,
					NULL, NULL, ?, ?, ?,
					?, ?, NULL, ?
				)`,
				Args: []any{
					id, code, string(kind), nullString(p.ProjectID), nullString(p.ParentThreadID), nullString(p.CaptainID),
					title, boolToInt(p.Title != "" && title != "New Thread"), captainMetaJSON, nullString(p.FolderID),
					string(protocol.ThreadStatusIdle), p.ProviderID, p.ModelID,
					string(p.Effort), string(p.PermissionMode), p.WorktreePath, p.WorktreeMode, p.BaseBranch,
					nowNS, nowNS, strings.TrimSpace(p.HostID),
					string(p.Speed), string(protocol.DispositionOpen), beforePlan,
				},
			},
		}

		if crew != nil {
			stmts = append(stmts, setCrewCaptain(id, crew.captain))
		}
		if draft != nil {
			projection, err := draftProjection(ctx, writer, id, *draft, nowNS)
			if err != nil {
				return err
			}
			stmts = append(stmts, projection)
			if draft.ThreadID == "" {
				stmts = append(stmts, sqlite.Statement{SQL: `UPDATE threads SET subagent_last_index=subagent_last_index+1 WHERE id=?`, Args: []any{draft.ParentThreadID}})
			}
			if draft.Remote {
				stmts = append(stmts, sqlite.Statement{SQL: `INSERT INTO subagent_peers(thread_id,project_id) VALUES(?,?)`, Args: []any{id, draft.RemoteProjectID}})
			}
		}
		if p.FolderID != "" {
			posRows, err := writer.Query(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM folder_items WHERE folder_id = ?`, p.FolderID)
			pos := 0
			if err == nil && len(posRows.Values) > 0 {
				pos = asInt(posRows.Values[0][0])
			}
			stmts = append(stmts, sqlite.Statement{
				SQL:  `INSERT OR IGNORE INTO folder_items (folder_id, thread_id, position) VALUES (?, ?, ?)`,
				Args: []any{p.FolderID, id, pos},
			})
		}

		for _, tagID := range p.Tags {
			if tagID == "" {
				continue
			}
			stmts = append(stmts, sqlite.Statement{
				SQL:  `INSERT OR IGNORE INTO thread_tags (thread_id, tag_id, created_at) VALUES (?, ?, ?)`,
				Args: []any{id, tagID, nowNS},
			})
		}

		if _, err := writer.Transaction(ctx, stmts); err != nil {
			return err
		}
		// It may have come back.
		delete(s.deletedThreads, [2]string{strings.TrimSpace(p.HostID), id})
		delete(s.deletedThreads, [2]string{"", id})
		return nil
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	s.journal.restore(id)
	return s.GetThread(ctx, id)
}

// GetThread returns a single hydrated Thread by ID.
func (s *Store) GetThread(ctx context.Context, id string) (protocol.Thread, error) {
	var thr protocol.Thread
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		rows, err := reader.Query(ctx, `SELECT `+threadSelectCols+` FROM threads t WHERE t.id = ?`, id)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		thr = scanThread(rows.Values[0])
		return hydrateThreadConn(ctx, reader, &thr)
	})
	return thr, err
}

// threadListQuery is which threads t a list has, and in what order and part.
func threadListQuery(p protocol.ThreadListParams) (clause string, args []any, page string, pageArgs []any) {
	var where []string

	if hid := strings.TrimSpace(p.HostID); hid != "" {
		if hid == string(protocol.HostKindLocal) {
			where = append(where, "(t.host_id = '' OR t.host_id = 'local')")
		} else {
			where = append(where, "t.host_id = ?")
			args = append(args, hid)
		}
	}
	if p.ProjectID != "" {
		where = append(where, "t.project_id = ?")
		args = append(args, p.ProjectID)
	}
	if p.FolderID != "" {
		where = append(where, "t.folder_id = ?")
		args = append(args, p.FolderID)
	}
	if p.TagID != "" {
		where = append(where, "EXISTS (SELECT 1 FROM thread_tags tt WHERE tt.thread_id = t.id AND tt.tag_id = ?)")
		args = append(args, p.TagID)
	}
	if p.CaptainID != "" {
		where = append(where, "(t.captain_id = ? OR t.id IN (SELECT thread_id FROM crew_captains WHERE captain_id = ?))")
		args = append(args, p.CaptainID, p.CaptainID)
	}
	if p.Kind != "" {
		where = append(where, "t.kind = ?")
		args = append(args, string(p.Kind))
	} else if !p.IncludeSubagent {
		where = append(where, "t.kind != 'subagent'")
	}
	if p.Status != "" {
		where = append(where, "t.status = ?")
		args = append(args, string(p.Status))
	}
	if !p.IncludeArchived {
		where = append(where, "t.archived = 0")
	}
	if q := strings.TrimSpace(p.Query); q != "" {
		like := escapeLike(q)
		where = append(where, `(t.title LIKE ? ESCAPE '\' OR t.code LIKE ? ESCAPE '\' OR t.branch LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}

	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	page = ` ORDER BY t.pinned DESC, COALESCE(t.last_message_at, t.updated_at) DESC, t.created_at DESC, t.id`

	if p.Limit > 0 {
		page += ` LIMIT ?`
		pageArgs = append(pageArgs, p.Limit)
		if p.Offset > 0 {
			page += ` OFFSET ?`
			pageArgs = append(pageArgs, p.Offset)
		}
	} else if p.Offset > 0 {
		page += ` LIMIT -1 OFFSET ?`
		pageArgs = append(pageArgs, p.Offset)
	}
	return clause, args, page, pageArgs
}

// pickFrom has the threads of a JSON array where the query of a list expects
// those of this machine.
const pickFrom = `WITH given AS (SELECT value AS v FROM json_each(?)),
	threads AS (SELECT v->>'id' AS id, v->>'project' AS project_id, v->>'folder' AS folder_id, v->>'captain' AS captain_id,
		v->>'kind' AS kind, v->>'status' AS status, v->>'archived' AS archived, v->>'pinned' AS pinned,
		v->>'title' AS title, v->>'code' AS code, v->>'branch' AS branch,
		v->>'lastMessage' AS last_message_at, v->>'updated' AS updated_at, v->>'created' AS created_at FROM given),
	thread_tags AS (SELECT v->>'id' AS thread_id, tag.value AS tag_id FROM given, json_each(v, '$.tags') tag),
	crew_captains AS (SELECT '' AS thread_id, '' AS captain_id WHERE 0) `

// PickThreads answers a list from given threads of another machine, as that
// machine's ListThreads would.
func (s *Store) PickThreads(ctx context.Context, from []protocol.Thread, p protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	var res protocol.ThreadListResult
	if len(from) == 0 {
		return res, nil
	}
	p.HostID = ""
	byID := make(map[string]protocol.Thread, len(from))
	given := make([]map[string]any, len(from))
	for i, th := range from {
		byID[th.ID] = th
		given[i] = map[string]any{"id": th.ID, "project": th.ProjectID, "folder": th.FolderID, "captain": th.CaptainID,
			"kind": th.Kind, "status": th.Status, "archived": th.Archived, "pinned": th.Pinned,
			"title": th.Title, "code": th.Code, "branch": th.Branch, "tags": th.Tags,
			"updated": timeToInt64(th.UpdatedAt), "created": timeToInt64(th.CreatedAt)}
		if th.LastMessageAt != nil {
			given[i]["lastMessage"] = timeToInt64(*th.LastMessageAt)
		}
	}
	raw, err := json.Marshal(given)
	if err != nil {
		return res, err
	}
	where, args, page, pageArgs := threadListQuery(p)
	args = append([]any{string(raw)}, args...)
	count, err := s.readQuery(ctx, pickFrom+`SELECT COUNT(*) FROM threads t`+where, args...)
	if err != nil {
		return res, err
	}
	rows, err := s.readQuery(ctx, pickFrom+`SELECT t.id FROM threads t`+where+page, append(args, pageArgs...)...)
	if err != nil {
		return res, err
	}
	res.Total = asInt(count.Values[0][0])
	for _, r := range rows.Values {
		res.Threads = append(res.Threads, byID[asString(r[0])])
	}
	return res, nil
}

// ListThreads queries threads with rich filtering, search, pagination, and total count.
func (s *Store) ListThreads(ctx context.Context, p protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	var res protocol.ThreadListResult
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		whereClause, args, page, pageArgs := threadListQuery(p)
		countRows, err := reader.Query(ctx, `SELECT COUNT(*) FROM threads t`+whereClause, args...)
		if err != nil {
			return err
		}
		total := 0
		if len(countRows.Values) > 0 {
			total = asInt(countRows.Values[0][0])
		}

		rows, err := reader.Query(ctx, `SELECT `+threadSelectCols+` FROM threads t`+whereClause+page, append(args, pageArgs...)...)
		if err != nil {
			return err
		}
		threads := make([]protocol.Thread, 0, len(rows.Values))
		for _, r := range rows.Values {
			thr := scanThread(r)
			if err := hydrateThreadConn(ctx, reader, &thr); err != nil {
				return err
			}
			threads = append(threads, thr)
		}

		res = protocol.ThreadListResult{
			Threads: threads,
			Total:   total,
		}
		return nil
	})
	return res, err
}

// ListThreadChildren returns side threads and subagents spawned from parentThreadID.
func (s *Store) ListThreadChildren(ctx context.Context, parentThreadID string) ([]protocol.Thread, error) {
	var out []protocol.Thread
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		rows, err := reader.Query(ctx, `SELECT `+threadSelectCols+`
			FROM threads t WHERE t.parent_thread_id = ? ORDER BY t.created_at ASC`, parentThreadID)
		if err != nil {
			return err
		}
		out = make([]protocol.Thread, 0, len(rows.Values))
		for _, r := range rows.Values {
			thr := scanThread(r)
			if err := hydrateThreadConn(ctx, reader, &thr); err != nil {
				return err
			}
			out = append(out, thr)
		}
		return nil
	})
	return out, err
}

// accessOfConn is the access of a thread whose row says mode: the default if
// it names none.
func accessOfConn(ctx context.Context, db *sqlite.DB, mode protocol.PermissionMode) (protocol.PermissionMode, error) {
	if mode != "" {
		return mode, nil
	}
	prefs, err := getPreferencesConn(ctx, db)
	return cmp.Or(prefs.DefaultPermissions, protocol.PermissionSupervised), err
}

// followedDefault is in access_before_plan for a thread that had no access of
// its own. An ID follows the access there, new each time that plan mode begins.
// Empty means that nothing is known.
const followedDefault protocol.PermissionMode = "default"

// accessAfterPlan is what thr goes back to as its plan mode ends. beforePlan is
// its access_before_plan.
func accessAfterPlan(thr protocol.Thread, beforePlan string) protocol.PermissionMode {
	before, _, _ := strings.Cut(beforePlan, " ")
	mode := cmp.Or(protocol.PermissionMode(before), protocol.PermissionSupervised)
	follows := mode == followedDefault
	if thr.Kind == protocol.ThreadKindCaptain || follows && thr.DefaultAccess == protocol.PermissionPlan {
		return protocol.PermissionSupervised
	} else if follows {
		return ""
	}
	return mode
}

// AccessAfterPlan returns what the thread runs with once its plan mode ends, or
// what it has if it isn't in plan mode, and the ID of that plan mode.
func (s *Store) AccessAfterPlan(ctx context.Context, threadID string) (mode protocol.PermissionMode, entry string, err error) {
	rows, err := s.readQuery(ctx, `SELECT `+threadSelectCols+` FROM threads t WHERE t.id = ?`, threadID)
	if err != nil {
		return "", "", err
	}
	if len(rows.Values) == 0 {
		return "", "", ErrNotFound
	}
	thr := scanThread(rows.Values[0])
	return cmp.Or(thr.AccessAfterPlan, thr.PermissionMode, thr.DefaultAccess, protocol.PermissionSupervised).OrPlan(), thr.PlanEntry, nil
}

// SetAccessAfterPlan gives the thread the access mode, picked for its plan,
// unless somebody changed the access since it was as was says. The later change
// counts then.
func (s *Store) SetAccessAfterPlan(ctx context.Context, was protocol.Thread, mode protocol.PermissionMode) (protocol.Thread, error) {
	return s.updateThread(ctx, protocol.ThreadUpdateParams{ID: was.ID, LeavePlan: &was.PlanEntry}, func(now *protocol.Thread) {
		if now.PermissionMode == was.PermissionMode && now.PlanEntry == was.PlanEntry {
			now.PermissionMode, now.PlanEntry = mode, ""
		}
	})
}

// UpdateThread applies partial updates to a thread's mutable fields.
func (s *Store) UpdateThread(ctx context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	return s.updateThread(ctx, p, func(*protocol.Thread) {})
}

// UpdateThreadForTurn stores p and, unless the thread's settings aren't those of
// was any more, what a turn runs with where p doesn't say it.
func (s *Store) UpdateThreadForTurn(ctx context.Context, p protocol.ThreadUpdateParams, was protocol.Thread, providerID, modelID string, effort protocol.ReasoningEffort) (protocol.Thread, error) {
	return s.updateThread(ctx, p, func(now *protocol.Thread) {
		if now.ProviderID == was.ProviderID && now.ModelID == was.ModelID && now.Effort == was.Effort {
			now.ProviderID, now.ModelID, now.Effort = providerID, modelID, effort
		}
	})
}

// updateThread has first change the thread before it applies p, in the same write.
func (s *Store) updateThread(ctx context.Context, p protocol.ThreadUpdateParams, first func(*protocol.Thread)) (protocol.Thread, error) {
	if p.ID == "" {
		return protocol.Thread{}, fmt.Errorf("%w: thread id is required", ErrInvalidInput)
	}
	nowNS := timeToInt64(nowUTC())

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT `+threadSelectCols+` FROM threads t WHERE t.id = ?`, p.ID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		thr := scanThread(rows.Values[0])
		if thr.Kind == protocol.ThreadKindSubagent && thr.CaptainID == "" && p.PermissionMode != nil && *p.PermissionMode != protocol.PermissionPlan {
			rows, err := writer.Query(ctx, `SELECT 1 FROM subagent_states WHERE thread_id=? AND placement='shared'`, thr.ID)
			if err != nil {
				return err
			}
			if len(rows.Values) > 0 {
				return fmt.Errorf("%w: shared subagents are read-only", ErrInvalidInput)
			}
		}
		oldFolderID := thr.FolderID
		first(&thr)

		if p.Title != nil {
			thr.Title = strings.TrimSpace(*p.Title)
		}
		if p.TitleCustom != nil {
			thr.TitleCustom = *p.TitleCustom
		} else if p.Title != nil {
			thr.TitleCustom = true // Whoever names a thread has chosen the name.
		}
		if p.FolderID != nil {
			thr.FolderID = *p.FolderID
		}
		if p.ProjectID != nil {
			thr.ProjectID = strings.TrimSpace(*p.ProjectID)
		}
		if p.WorktreePath != nil {
			thr.WorktreePath = strings.TrimSpace(*p.WorktreePath)
		}
		if p.WorktreeMode != nil {
			thr.WorktreeMode = strings.TrimSpace(*p.WorktreeMode)
		}
		if thr.Kind == protocol.ThreadKindCaptain {
			if (p.ProjectID != nil && thr.ProjectID == "") || (p.WorktreeMode != nil && thr.WorktreeMode == "scratch") {
				return fmt.Errorf("%w: Captains must remain attached to a project", ErrInvalidInput)
			}
		}
		if p.Branch != nil {
			thr.Branch = strings.TrimSpace(*p.Branch)
		}
		if p.ProviderID != nil {
			thr.ProviderID = *p.ProviderID
		}
		if p.ModelID != nil {
			thr.ModelID = *p.ModelID
		}
		if p.Effort != nil {
			thr.Effort = *p.Effort
		}
		if p.Speed != nil {
			thr.Speed = *p.Speed
		}
		beforePlan := asString(rows.Values[0][39])
		if p.PermissionMode != nil || p.LeavePlan != nil {
			was, now := thr.PermissionMode, cmp.Or(thr.PermissionMode, thr.DefaultAccess)
			switch {
			case p.LeavePlan != nil && (now != protocol.PermissionPlan || *p.LeavePlan != thr.PlanEntry): // Somebody else ended it.
			case p.LeavePlan != nil:
				thr.PermissionMode = accessAfterPlan(thr, beforePlan)
			case !p.KeepLowerAccess || !now.AllowsLess(*p.PermissionMode):
				thr.PermissionMode = *p.PermissionMode
			}
			if thr.PermissionMode != protocol.PermissionPlan {
				beforePlan = ""
			} else if was != protocol.PermissionPlan {
				id := uuid.NewString()
				if p.PlanEntry != nil {
					id = cmp.Or(*p.PlanEntry, id)
				}
				beforePlan = string(cmp.Or(was, followedDefault)) + " " + id
			}
		}
		if p.Disposition != nil {
			d := *p.Disposition
			if d == "" {
				d = protocol.DispositionOpen
			}
			thr.Disposition = d
			thr.Settled = d == protocol.DispositionSettled
			if d != protocol.DispositionSnoozed {
				thr.SnoozedUntil = nil
			}
		}
		if p.SnoozedUntil != nil {
			ts := p.SnoozedUntil.UTC()
			thr.SnoozedUntil = &ts
			if p.Disposition == nil {
				thr.Disposition = protocol.DispositionSnoozed
				thr.Settled = false
			}
		}
		if p.ClearSnooze {
			thr.SnoozedUntil = nil
			if p.Disposition == nil && thr.Disposition == protocol.DispositionSnoozed {
				thr.Disposition = protocol.DispositionOpen
			}
		}
		if p.CompactAt != nil {
			if thr.ContextUsage == nil {
				thr.ContextUsage = &protocol.ContextUsage{}
			}
			thr.ContextUsage.CompactAtTokens = *p.CompactAt
		}
		if p.Todos != nil {
			thr.Todos = *p.Todos
		}
		if len(p.PaneLayoutJSON) > 0 {
			thr.PaneLayoutJSON = p.PaneLayoutJSON
		}

		ctxUsageJSON, err := marshalOptionalJSON(thr.ContextUsage)
		if err != nil {
			return err
		}
		todosJSON, err := marshalOptionalJSON(thr.Todos)
		if err != nil {
			return err
		}
		var paneJSON any
		if len(thr.PaneLayoutJSON) > 0 && string(thr.PaneLayoutJSON) != "null" {
			paneJSON = string(thr.PaneLayoutJSON)
		}

		stmts := []sqlite.Statement{
			{
				SQL: `UPDATE threads
				      SET title = ?, title_custom = ?, folder_id = ?, project_id = ?,
				          worktree_path = ?, worktree_mode = ?, branch = ?,
				          provider_id = ?, model_id = ?, effort = ?, speed = ?, permission_mode = ?, access_before_plan = ?,
				          settled = ?, disposition = ?, snoozed_until = ?,
				          context_usage_json = ?, todos_json = ?, pane_layout_json = ?, updated_at = ?
				      WHERE id = ?`,
				Args: []any{
					ThreadTitle(thr.Title), boolToInt(thr.TitleCustom), nullString(thr.FolderID), nullString(thr.ProjectID),
					thr.WorktreePath, thr.WorktreeMode, thr.Branch,
					thr.ProviderID, thr.ModelID, string(thr.Effort), string(thr.Speed), string(thr.PermissionMode), beforePlan,
					boolToInt(thr.Settled), string(thr.Disposition), nullTimeText(thr.SnoozedUntil),
					ctxUsageJSON, todosJSON, paneJSON, nowNS, thr.ID,
				},
			},
		}

		if p.FolderID != nil && *p.FolderID != oldFolderID {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `DELETE FROM folder_items WHERE thread_id = ?`,
				Args: []any{thr.ID},
			})
			if thr.FolderID != "" {
				posRows, _ := writer.Query(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM folder_items WHERE folder_id = ?`, thr.FolderID)
				pos := 0
				if len(posRows.Values) > 0 {
					pos = asInt(posRows.Values[0][0])
				}
				stmts = append(stmts, sqlite.Statement{
					SQL:  `INSERT OR IGNORE INTO folder_items (folder_id, thread_id, position) VALUES (?, ?, ?)`,
					Args: []any{thr.FolderID, thr.ID, pos},
				})
			}
		}

		_, err = writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	return s.GetThread(ctx, p.ID)
}

// UpdateThreadRuntimeState updates execution status, active run ID, and attention flag.
func (s *Store) UpdateThreadRuntimeState(ctx context.Context, threadID string, status protocol.ThreadStatus, activeRunID string, needsAttention bool) error {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE threads SET status = ?, active_run_id = ?, needs_attention = ?, updated_at = ? WHERE id = ?`,
			Args: []any{string(status), activeRunID, boolToInt(needsAttention), nowNS, threadID},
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

// UpdateThreadRuntimeStateIfRun updates execution status, active run ID, and
// attention flag only when the thread's active_run_id matches expectedRunID or
// is empty. With no activeRunID, the answers that expectedRunID's tool calls
// haven't collected are owed from then on, and no call waits for its cards.
func (s *Store) UpdateThreadRuntimeStateIfRun(ctx context.Context, threadID, expectedRunID string, status protocol.ThreadStatus, activeRunID string, needsAttention bool) error {
	_, err := s.WriteTx(ctx, threadRuntimeStateIfRun(threadID, expectedRunID, status, activeRunID, needsAttention))
	return err
}

func threadRuntimeStateIfRun(threadID, expectedRunID string, status protocol.ThreadStatus, activeRunID string, needsAttention bool) []sqlite.Statement {
	nowNS := timeToInt64(nowUTC())
	stmts := []sqlite.Statement{
		{
			SQL:  `UPDATE threads SET status = ?, active_run_id = ?, needs_attention = ?, updated_at = ? WHERE id = ? AND (active_run_id = ? OR active_run_id = '')`,
			Args: []any{string(status), activeRunID, boolToInt(needsAttention), nowNS, threadID, expectedRunID},
		},
	}
	if activeRunID == "" {
		stmts = append(stmts, sqlite.Statement{
			SQL: `UPDATE runtime_requests SET answer_state = CASE status WHEN 'pending' THEN '' ELSE 'owed' END
				WHERE thread_id = ? AND run_id = ? AND run_id != '' AND answer_state = 'awaited'`,
			Args: []any{threadID, expectedRunID},
		})
	}
	return stmts
}

// UpdateThreadWorktree updates a thread's worktree path, mode, and branch.
func (s *Store) UpdateThreadWorktree(ctx context.Context, threadID, worktreePath, worktreeMode, branch string) error {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE threads SET worktree_path = ?, worktree_mode = ?, branch = ?, updated_at = ? WHERE id = ?`,
			Args: []any{worktreePath, worktreeMode, branch, nowNS, threadID},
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

// RetitleThread gives a thread a title that nobody chose, if its title hasn't
// changed since th was read, nor who chose it. It reports whether it did.
func (s *Store) RetitleThread(ctx context.Context, th protocol.Thread, title string) (bool, error) {
	results, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE threads SET title = ?, title_custom = 0, updated_at = ? WHERE id = ? AND title = ? AND title_custom = ?`,
		Args: []any{ThreadTitle(title), timeToInt64(nowUTC()), th.ID, th.Title, boolToInt(th.TitleCustom)},
	}})
	if err != nil {
		return false, err
	}
	return len(results) > 0 && results[0].Changes > 0, nil
}

// UpdateThreadBranch records the branch of the folder that th works in. It returns
// ErrNotFound if the thread has moved to another folder since th was read.
func (s *Store) UpdateThreadBranch(ctx context.Context, th protocol.Thread, branch string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE threads SET branch = ?, updated_at = ?
		      WHERE id = ? AND worktree_path = ? AND COALESCE(project_id, '') = ?`,
		Args: []any{branch, timeToInt64(nowUTC()), th.ID, th.WorktreePath, th.ProjectID},
	}})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// otherUncommitted is of the threads of this machine that work in the folder ?2,
// their own or their project's, and have another diff stat than ?1. No thread
// without one, which ?3 stands for, has another if nothing changed.
const otherUncommitted = `(worktree_path = ?2 OR worktree_path = '' AND project_id IN (SELECT id FROM projects WHERE root_path = ?2))
	AND id NOT IN (SELECT thread_id FROM subagent_peers) AND COALESCE(diff_stat_json, ?3) != ?1`

// SetUncommitted stores how much is uncommitted in the folder dir for its threads. It
// reports whether that is news for any of them.
func (s *Store) SetUncommitted(ctx context.Context, dir string, stat protocol.DiffStat) (bool, error) {
	raw, err := marshalOptionalJSON(&stat)
	if err != nil || dir == "" {
		return false, err
	}
	// The times stay: the threads didn't do anything.
	results, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE threads SET diff_stat_json = ?1 WHERE ` + otherUncommitted,
		Args: []any{raw, dir, noDiffStat},
	}})
	if err != nil {
		return false, err
	}
	return len(results) > 0 && results[0].Changes > 0, nil
}

// UncommittedIs reports whether all threads of the folder dir have stat.
func (s *Store) UncommittedIs(ctx context.Context, dir string, stat protocol.DiffStat) (bool, error) {
	raw, err := marshalOptionalJSON(&stat)
	if err != nil {
		return false, err
	}
	rows, err := s.readQuery(ctx, `SELECT 1 FROM threads WHERE `+otherUncommitted+` LIMIT 1`, raw, dir, noDiffStat)
	return err == nil && len(rows.Values) == 0, err
}

// noDiffStat is a diff_stat_json that counts nothing, as a thread without one.
var noDiffStat = func() string { raw, _ := json.Marshal(protocol.DiffStat{}); return string(raw) }()

// UpdateThreadContextUsage stores context window consumption metadata on a thread.
func (s *Store) UpdateThreadContextUsage(ctx context.Context, threadID string, usage *protocol.ContextUsage) error {
	raw, err := marshalOptionalJSON(usage)
	if err != nil {
		return err
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE threads SET context_usage_json = ?, updated_at = ? WHERE id = ?`, Args: []any{raw, timeToInt64(nowUTC()), threadID}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateThreadCacheExpires stores or clears the prompt cache expiration timestamp on a thread.
func (s *Store) UpdateThreadCacheExpires(ctx context.Context, threadID string, expires *time.Time) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE threads SET cache_expires = ?, updated_at = ? WHERE id = ?`,
			Args: []any{nullTimeText(expires), timeToInt64(nowUTC()), threadID},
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

// UpdateThreadLastTurnEndedAt stores the completion timestamp of a thread's most recent turn.
func (s *Store) UpdateThreadLastTurnEndedAt(ctx context.Context, threadID string, endedAt time.Time) error {
	t := endedAt.UTC()
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE threads SET last_turn_ended_at = ?, updated_at = ? WHERE id = ?`,
			Args: []any{nullTimeText(&t), timeToInt64(nowUTC()), threadID},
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

// ListIdleCompactCandidates returns non-archived, non-settled root threads backed
// by providers that support automatic idle compaction before cache expiry.
func (s *Store) ListIdleCompactCandidates(ctx context.Context) ([]protocol.Thread, error) {
	var out []protocol.Thread
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		rows, err := reader.Query(ctx, `SELECT `+threadSelectCols+`
			FROM threads t
			WHERE t.archived = 0
			  AND t.settled = 0
			  AND t.disposition != 'settled'
			  AND t.kind NOT IN ('subagent', 'side_thread')
			  AND (t.parent_thread_id IS NULL OR t.parent_thread_id = '')
			  AND t.provider_id IN ('claude', 'antigravity')
			ORDER BY t.updated_at DESC`)
		if err != nil {
			return err
		}
		out = make([]protocol.Thread, 0, len(rows.Values))
		for _, r := range rows.Values {
			thr := scanThread(r)
			if err := hydrateThreadConn(ctx, reader, &thr); err != nil {
				return err
			}
			out = append(out, thr)
		}
		return nil
	})
	return out, err
}

// UpdateThreadTodos stores agent-tracked todo items on a thread.
func (s *Store) UpdateThreadTodos(ctx context.Context, threadID string, todos []protocol.TodoItem) error {
	raw, err := marshalOptionalJSON(todos)
	if err != nil {
		return err
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE threads SET todos_json = ?, updated_at = ? WHERE id = ?`, Args: []any{raw, timeToInt64(nowUTC()), threadID}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// SetThreadArchived toggles archived state and archived_at timestamp.
func (s *Store) SetThreadArchived(ctx context.Context, id string, archived bool) (protocol.Thread, error) {
	now := nowUTC()
	var archAt any
	if archived {
		archAt = timeToInt64(now)
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		archiveThreadProjection(id, archived, archAt, timeToInt64(now)),
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Thread{}, ErrNotFound
	}
	return s.GetThread(ctx, id)
}

// ArchiveOnlyThread archives a thread and leaves its subagents as they are.
func (s *Store) ArchiveOnlyThread(ctx context.Context, id string) error {
	now := timeToInt64(nowUTC())
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET archived=1,archived_at=?,updated_at=? WHERE id=?`, Args: []any{now, now, id}}})
	return err
}

// SetThreadPinned toggles pinned state.
func (s *Store) SetThreadPinned(ctx context.Context, id string, pinned bool) (protocol.Thread, error) {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE threads SET pinned = ?, updated_at = ? WHERE id = ?`, Args: []any{boolToInt(pinned), timeToInt64(nowUTC()), id}},
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Thread{}, ErrNotFound
	}
	return s.GetThread(ctx, id)
}

// SetThreadSettled toggles settled state and synchronizes thread disposition.
func (s *Store) SetThreadSettled(ctx context.Context, id string, settled bool) (protocol.Thread, error) {
	disp := protocol.DispositionOpen
	if settled {
		disp = protocol.DispositionSettled
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE threads SET settled = ?, disposition = ?, snoozed_until = NULL, updated_at = ? WHERE id = ?`,
			Args: []any{boolToInt(settled), string(disp), timeToInt64(nowUTC()), id},
		},
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Thread{}, ErrNotFound
	}
	return s.GetThread(ctx, id)
}

// DeleteThread permanently removes a thread, see deleteThreads.
func (s *Store) DeleteThread(ctx context.Context, id string) error {
	n, err := s.deleteThreads(ctx, []string{id})
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// deleteThreads removes the threads and their managed subagents in one
// transaction and returns how many went. With them go their cascading
// runs/messages/items, and their events, queued effects, environment variables
// and journals, which no foreign key ties to them.
func (s *Store) deleteThreads(ctx context.Context, ids []string) (int64, error) {
	gone := make(map[string]string) // Their hosts.
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		// First all of them: a deletion changes who belongs to whom.
		var stmts []sqlite.Statement
		for _, id := range ids {
			rows, err := writer.Query(ctx, `SELECT id, host_id FROM threads WHERE id IN (`+managedThreadIDs+`)`, id)
			if err != nil {
				return err
			}
			for _, row := range rows.Values {
				tid := asString(row[0])
				if _, ok := gone[tid]; ok {
					continue
				}
				gone[tid] = asString(row[1])
				stmts = append(stmts,
					// Clients go by the number of the newest event, so that row stays, empty.
					sqlite.Statement{SQL: `UPDATE events SET payload_json='{}' WHERE thread_id=? AND seq=(SELECT MAX(seq) FROM events)`, Args: []any{tid}},
					sqlite.Statement{SQL: `DELETE FROM events WHERE thread_id=? AND seq<(SELECT MAX(seq) FROM events)`, Args: []any{tid}},
					sqlite.Statement{SQL: `DELETE FROM effect_outbox WHERE thread_id=?`, Args: []any{tid}},
					freeCrew(`captain_id = ?`, tid),
					sqlite.Statement{SQL: `DELETE FROM env_vars WHERE scope=? AND scope_id=?`, Args: []any{string(protocol.EnvScopeThread), tid}},
					sqlite.Statement{SQL: `DELETE FROM thread_reads WHERE thread_id=?`, Args: []any{tid}},
					sqlite.Statement{SQL: `DELETE FROM threads WHERE id=?`, Args: []any{tid}},
				)
			}
		}
		if len(gone) == 0 {
			return nil
		}
		if _, err := writer.Transaction(ctx, stmts); err != nil {
			return err
		}
		if s.deletedThreads == nil {
			s.deletedThreads = make(map[[2]string]bool)
		}
		for tid, hostID := range gone {
			s.deletedThreads[[2]string{hostID, tid}] = true
			s.deletedThreads[[2]string{"", tid}] = true // What names no host is about this row too.
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for tid := range gone {
		if err := s.journal.Delete(tid); err != nil {
			slog.Warn("delete thread journal", "thread", tid, "err", err)
		}
	}
	return int64(len(gone)), nil
}

// ThreadDeleted reports whether a thread here was deleted since the start.
func (s *Store) ThreadDeleted(id string) bool {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.deletedThreads[[2]string{"", id}]
}

// BulkArchiveThreads archives or unarchives multiple threads in one transaction.
func (s *Store) BulkArchiveThreads(ctx context.Context, ids []string, archived bool) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	now := nowUTC()
	var archAt any
	if archived {
		archAt = timeToInt64(now)
	}
	stmts := make([]sqlite.Statement, 0, len(ids))
	for _, id := range ids {
		stmts = append(stmts, archiveThreadProjection(id, archived, archAt, timeToInt64(now)))
	}
	results, err := s.WriteTx(ctx, stmts)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, r := range results {
		total += r.Changes
	}
	return total, nil
}

// BulkDeleteThreads deletes multiple threads in one transaction, see
// deleteThreads.
func (s *Store) BulkDeleteThreads(ctx context.Context, ids []string) (int64, error) {
	return s.deleteThreads(ctx, ids)
}

// BulkAssignFolder assigns multiple threads to a folder (or clears folder when folderID == "").
func (s *Store) BulkAssignFolder(ctx context.Context, folderID string, threadIDs []string) error {
	if len(threadIDs) == 0 {
		return nil
	}
	nowNS := timeToInt64(nowUTC())
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		pos := 0
		if folderID != "" {
			rows, _ := writer.Query(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM folder_items WHERE folder_id = ?`, folderID)
			if len(rows.Values) > 0 {
				pos = asInt(rows.Values[0][0])
			}
		}
		stmts := make([]sqlite.Statement, 0, len(threadIDs)*3)
		for _, tid := range threadIDs {
			stmts = append(stmts,
				sqlite.Statement{SQL: `DELETE FROM folder_items WHERE thread_id = ?`, Args: []any{tid}},
				sqlite.Statement{SQL: `UPDATE threads SET folder_id = ?, updated_at = ? WHERE id = ?`, Args: []any{nullString(folderID), nowNS, tid}},
			)
			if folderID != "" {
				stmts = append(stmts, sqlite.Statement{
					SQL:  `INSERT OR IGNORE INTO folder_items (folder_id, thread_id, position) VALUES (?, ?, ?)`,
					Args: []any{folderID, tid, pos},
				})
				pos++
			}
		}
		_, err := writer.Transaction(ctx, stmts)
		return err
	})
}

// ForkThread clones a thread and its active messages up to FromMessageID (inclusive)
// into a new child thread in a single transaction.
func (s *Store) ForkThread(ctx context.Context, p protocol.ThreadForkParams) (protocol.Thread, error) {
	if p.ThreadID == "" {
		return protocol.Thread{}, fmt.Errorf("%w: threadId is required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	newID := "thr_" + uuid.NewString()
	// The copy has no journal to find them in.
	breaks := s.missingBreaks(ctx, p.ThreadID)

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT `+threadSelectCols+` FROM threads t WHERE t.id = ?`, p.ThreadID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		orig := scanThread(rows.Values[0])
		captain, err := captainElsewhere(ctx, writer, orig.CaptainID)
		if err != nil {
			return err
		}
		if captain != nil {
			orig.CaptainID = ""
		}

		title := ThreadTitle(strings.TrimSpace(p.Title))
		if title == "" {
			const fork = " (Fork)"
			title = cutTitle(orig.Title, MaxThreadTitle-len(fork)) + fork
		}

		msgRows, err := writer.Query(ctx, `SELECT id, run_id, role, status, text, reasoning, parts_json, attachments_json, model_id, usage_json, created_at, thoughts_json
			FROM messages WHERE thread_id = ? AND is_active = 1 ORDER BY created_at ASC, rowid ASC`, p.ThreadID)
		if err != nil {
			return err
		}

		var toCopy [][]any
		for _, r := range msgRows.Values {
			if asString(r[3]) == "streaming" {
				// No run writes the copy, so nothing would ever end it.
				if strings.TrimSpace(asString(r[4])) == "" && asString(r[0]) != p.FromMessageID {
					continue
				}
				r[3] = "aborted"
			}
			toCopy = append(toCopy, r)
			if p.FromMessageID != "" && asString(r[0]) == p.FromMessageID {
				break
			}
		}

		var lastMsgAt any
		if len(toCopy) > 0 {
			lastMsgAt = nowNS
		}

		stmts := []sqlite.Statement{
			{
				SQL: `INSERT INTO threads (
					id, code, kind, project_id, parent_thread_id, captain_id, automation_id,
					title, title_custom, captain_meta_json, folder_id, pinned, settled, archived,
					unread_count, needs_attention, status, active_run_id, provider_id, model_id,
					effort, permission_mode, worktree_path, worktree_mode, branch,
					last_message_at, archived_at, created_at, updated_at, host_id,
					speed, disposition, snoozed_until
				) VALUES (
					?, '', ?, ?, ?, ?, '',
					?, 1, NULL, ?, 0, 0, 0,
					0, 0, ?, '', ?, ?,
					?, ?, ?, ?, ?,
					?, NULL, ?, ?, ?,
					?, ?, NULL
				)`,
				Args: []any{
					newID, string(protocol.ThreadKindThread), nullString(orig.ProjectID), orig.ID, nullString(orig.CaptainID),
					title, nullString(orig.FolderID),
					string(protocol.ThreadStatusIdle), orig.ProviderID, orig.ModelID,
					string(orig.Effort), string(orig.PermissionMode), orig.WorktreePath, orig.WorktreeMode, orig.Branch,
					lastMsgAt, nowNS, nowNS, orig.HostID,
					string(orig.Speed), string(protocol.DispositionOpen),
				},
			},
		}

		if captain != nil {
			stmts = append(stmts, setCrewCaptain(newID, *captain))
		}

		var prevNewMsgID string
		for idx, r := range toCopy {
			b := breaks[asString(r[0])]
			text, reasoning := s.joined.apart(asString(r[4]), b.text), s.joined.apart(asString(r[5]), b.reasoning)
			clonedMsgID := "msg_" + uuid.NewString()
			ts := nowNS + int64(idx)
			stmts = append(stmts, sqlite.Statement{
				SQL: `INSERT INTO messages (
					id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
					parent_id, edit_of_message_id, version_group_id, version_index, is_active, branch_id,
					model_id, usage_json, created_at, updated_at, thoughts_json
				) VALUES (?, ?, '', ?, ?, ?, ?, ?, ?, ?, '', ?, 1, 1, 'main', ?, ?, ?, ?, ?)`,
				Args: []any{
					clonedMsgID, newID, asString(r[2]), asString(r[3]), text, reasoning,
					r[6], r[7], prevNewMsgID, clonedMsgID, asString(r[8]), r[9], ts, ts, asString(r[11]),
				},
			})
			prevNewMsgID = clonedMsgID
		}

		_, err = writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	return s.GetThread(ctx, newID)
}

// --- Captains & Crew ---

// ListCaptains returns all non-archived captain threads hydrated with their CrewIDs.
func (s *Store) ListCaptains(ctx context.Context) ([]protocol.Thread, error) {
	res, err := s.ListThreads(ctx, protocol.ThreadListParams{
		Kind: protocol.ThreadKindCaptain,
	})
	if err != nil {
		return nil, err
	}
	return res.Threads, nil
}

// CreateCaptain creates a new captain thread with CaptainMeta, forwarding full
// execution settings (host, project, workspace, provider, model, effort, speed,
// permission mode) and deriving a clean default title when omitted.
func (s *Store) CreateCaptain(ctx context.Context, p protocol.CaptainCreateParams) (protocol.Thread, error) {
	projectID := strings.TrimSpace(p.ProjectID)
	if projectID == "" {
		return protocol.Thread{}, fmt.Errorf("%w: projectId is required for a Captain", ErrInvalidInput)
	}
	worktreeMode := strings.TrimSpace(p.WorktreeMode)
	if worktreeMode == "scratch" {
		return protocol.Thread{}, fmt.Errorf("%w: scratch mode is not allowed for a Captain", ErrInvalidInput)
	}
	if worktreeMode == "" {
		worktreeMode = "worktree"
	}

	title := strings.TrimSpace(p.Title)
	if title == "" {
		if proj, err := s.GetProject(ctx, projectID); err == nil && strings.TrimSpace(proj.Name) != "" {
			title = strings.TrimSpace(proj.Name) + " Captain"
		}
		if title == "" {
			title = "Captain"
		}
	}
	perm := p.PermissionMode
	if perm == "" {
		perm = protocol.PermissionFullAccess
	}
	meta := p.Meta
	return s.CreateThread(ctx, protocol.ThreadCreateParams{
		ID:             p.ID,
		HostID:         p.HostID,
		Kind:           protocol.ThreadKindCaptain,
		Title:          title,
		ProjectID:      projectID,
		WorktreeMode:   worktreeMode,
		WorktreePath:   p.WorktreePath,
		BaseBranch:     p.Branch,
		ProviderID:     p.ProviderID,
		ModelID:        p.ModelID,
		Effort:         p.Effort,
		Speed:          p.Speed,
		PermissionMode: perm,
		CaptainMeta:    &meta,
	})
}

// UpdateCaptain updates a captain's title and CaptainMeta.
func (s *Store) UpdateCaptain(ctx context.Context, p protocol.CaptainUpdateParams) (protocol.Thread, error) {
	if p.ID == "" {
		return protocol.Thread{}, fmt.Errorf("%w: captain id is required", ErrInvalidInput)
	}
	metaJSON, err := marshalOptionalJSON(&p.Meta)
	if err != nil {
		return protocol.Thread{}, err
	}
	nowNS := timeToInt64(nowUTC())

	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT title FROM threads WHERE id = ? AND kind = 'captain'`, p.ID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		title := asString(rows.Values[0][0])
		if p.Title != nil {
			title = strings.TrimSpace(*p.Title)
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL:  `UPDATE threads SET title = ?, captain_meta_json = ?, updated_at = ? WHERE id = ?`,
				Args: []any{ThreadTitle(title), metaJSON, nowNS, p.ID},
			},
		})
		return err
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	return s.GetThread(ctx, p.ID)
}

// PromoteThreadToCaptain promotes a regular thread into a captain with CaptainMeta.
func (s *Store) PromoteThreadToCaptain(ctx context.Context, p protocol.CaptainPromoteThreadParams) (protocol.Thread, error) {
	if p.ThreadID == "" {
		return protocol.Thread{}, fmt.Errorf("%w: threadId is required", ErrInvalidInput)
	}
	metaJSON, err := marshalOptionalJSON(&p.Meta)
	if err != nil {
		return protocol.Thread{}, err
	}
	nowNS := timeToInt64(nowUTC())
	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT project_id FROM threads WHERE id = ?`, p.ThreadID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		if strings.TrimSpace(asString(rows.Values[0][0])) == "" {
			return fmt.Errorf("%w: a project is required to promote a thread to a Captain", ErrInvalidInput)
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL:  `UPDATE threads SET kind = ?, captain_id = NULL, captain_meta_json = ?, updated_at = ? WHERE id = ?`,
				Args: []any{string(protocol.ThreadKindCaptain), metaJSON, nowNS, p.ThreadID},
			},
			dropCrewCaptain(p.ThreadID),
		})
		return err
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	return s.GetThread(ctx, p.ThreadID)
}

// freeCrew makes crew that an agent started a normal thread as it loses its
// Captain. Of the kind subagent it would be in no list any more. Managed
// subagents have a parent of their own and stay.
func freeCrew(where string, args ...any) sqlite.Statement {
	return sqlite.Statement{
		SQL: `UPDATE threads SET kind = 'thread' WHERE kind = 'subagent'
			AND id NOT IN (SELECT thread_id FROM subagent_states) AND ` + where,
		Args: args,
	}
}

// DemoteCaptain demotes a captain back to a normal thread and unassigns its crew.
func (s *Store) DemoteCaptain(ctx context.Context, id string) (protocol.Thread, error) {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		freeCrew(`captain_id = ?`, id),
		{
			SQL:  `UPDATE threads SET captain_id = NULL, updated_at = ? WHERE captain_id = ?`,
			Args: []any{nowNS, id},
		},
		{
			SQL:  `UPDATE threads SET kind = ?, captain_meta_json = NULL, updated_at = ? WHERE id = ? AND kind = 'captain'`,
			Args: []any{string(protocol.ThreadKindThread), nowNS, id},
		},
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	if len(results) < 3 || results[2].Changes == 0 {
		return protocol.Thread{}, ErrNotFound
	}
	return s.GetThread(ctx, id)
}

// ListCaptainCrew lists all crew threads assigned to captainID.
func (s *Store) ListCaptainCrew(ctx context.Context, captainID string) ([]protocol.Thread, error) {
	// Crew spawned via the subagent path keep kind='subagent'; include them so
	// captain.crew.list agrees with CaptainMeta.CrewIDs (which has no kind filter).
	res, err := s.ListThreads(ctx, protocol.ThreadListParams{
		CaptainID:       captainID,
		IncludeSubagent: true,
	})
	if err != nil {
		return nil, err
	}
	return res.Threads, nil
}

// AddCaptainCrew assigns a thread to a captain's crew, under the condition of setCaptain.
func (s *Store) AddCaptainCrew(ctx context.Context, captainID, threadID string, from ...string) error {
	if captainID == "" {
		return fmt.Errorf("%w: captainId is required", ErrInvalidInput)
	}
	return s.setCaptain(ctx, threadID, captainID, nil, from)
}

// RemoveCaptainCrew detaches a crew thread from captainID.
func (s *Store) RemoveCaptainCrew(ctx context.Context, captainID, threadID string) error {
	err := s.setCaptain(ctx, threadID, "", nil, []string{captainID})
	if captainID == "" || errors.Is(err, ErrConflict) {
		return ErrNotFound
	}
	return err
}

// MoveCaptainCrew moves a crew thread from one captain to another atomically.
func (s *Store) MoveCaptainCrew(ctx context.Context, p protocol.CaptainCrewMoveParams) error {
	var from []string
	if p.FromCaptainID != "" {
		from = []string{p.FromCaptainID}
	}
	err := s.AddCaptainCrew(ctx, p.ToCaptainID, p.ThreadID, from...)
	if errors.Is(err, ErrConflict) {
		return ErrNotFound
	}
	return err
}

// --- Folders & Tags ---

// ListFolders returns all folders in display order hydrated with ordered ThreadIDs.
func (s *Store) ListFolders(ctx context.Context) ([]protocol.Folder, error) {
	var folders []protocol.Folder
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		rows, err := reader.Query(ctx, `SELECT id, name, icon, color, position, collapsed, created_at, updated_at
			FROM folders ORDER BY position ASC, name ASC`)
		if err != nil {
			return err
		}
		folders = make([]protocol.Folder, 0, len(rows.Values))
		for _, r := range rows.Values {
			f := protocol.Folder{
				ID:        asString(r[0]),
				Name:      asString(r[1]),
				Icon:      asString(r[2]),
				Color:     asString(r[3]),
				Position:  asInt(r[4]),
				Collapsed: asBool(r[5]),
				CreatedAt: asTime(r[6]),
				UpdatedAt: asTime(r[7]),
			}
			itemRows, err := reader.Query(ctx, `SELECT thread_id FROM folder_items WHERE folder_id = ? ORDER BY position ASC`, f.ID)
			if err != nil {
				return err
			}
			if len(itemRows.Values) > 0 {
				f.ThreadIDs = make([]string, 0, len(itemRows.Values))
				for _, ir := range itemRows.Values {
					f.ThreadIDs = append(f.ThreadIDs, asString(ir[0]))
				}
			}
			folders = append(folders, f)
		}
		return nil
	})
	return folders, err
}

// CreateFolder creates a new sidebar folder at the next position.
func (s *Store) CreateFolder(ctx context.Context, p protocol.FolderCreateParams) (protocol.Folder, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return protocol.Folder{}, fmt.Errorf("%w: folder name is required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	f := protocol.Folder{
		ID:        "fld_" + uuid.NewString(),
		Name:      name,
		Icon:      p.Icon,
		Color:     p.Color,
		CreatedAt: now,
		UpdatedAt: now,
	}
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM folders`)
		if err != nil {
			return err
		}
		if len(rows.Values) > 0 {
			f.Position = asInt(rows.Values[0][0])
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL:  `INSERT INTO folders (id, name, icon, color, position, collapsed, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
				Args: []any{f.ID, f.Name, f.Icon, f.Color, f.Position, nowNS, nowNS},
			},
		})
		return err
	})
	return f, err
}

// UpdateFolder updates folder name, icon, color, or collapsed state.
func (s *Store) UpdateFolder(ctx context.Context, p protocol.FolderUpdateParams) (protocol.Folder, error) {
	if p.ID == "" {
		return protocol.Folder{}, fmt.Errorf("%w: folder id is required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	var updated protocol.Folder
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT id, name, icon, color, position, collapsed, created_at, updated_at FROM folders WHERE id = ?`, p.ID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		r := rows.Values[0]
		f := protocol.Folder{
			ID:        asString(r[0]),
			Name:      asString(r[1]),
			Icon:      asString(r[2]),
			Color:     asString(r[3]),
			Position:  asInt(r[4]),
			Collapsed: asBool(r[5]),
			CreatedAt: asTime(r[6]),
			UpdatedAt: now,
		}
		if p.Name != nil {
			f.Name = strings.TrimSpace(*p.Name)
		}
		if p.Icon != nil {
			f.Icon = *p.Icon
		}
		if p.Color != nil {
			f.Color = *p.Color
		}
		if p.Collapsed != nil {
			f.Collapsed = *p.Collapsed
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL:  `UPDATE folders SET name = ?, icon = ?, color = ?, collapsed = ?, updated_at = ? WHERE id = ?`,
				Args: []any{f.Name, f.Icon, f.Color, boolToInt(f.Collapsed), nowNS, f.ID},
			},
		})
		if err != nil {
			return err
		}
		updated = f
		return nil
	})
	return updated, err
}

// DeleteFolder removes a folder (threads remain intact with folder_id set NULL).
func (s *Store) DeleteFolder(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM folders WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// ReorderFolders updates folder positions in the given ID sequence.
func (s *Store) ReorderFolders(ctx context.Context, folderIDs []string) error {
	nowNS := timeToInt64(nowUTC())
	stmts := make([]sqlite.Statement, 0, len(folderIDs))
	for i, id := range folderIDs {
		stmts = append(stmts, sqlite.Statement{
			SQL:  `UPDATE folders SET position = ?, updated_at = ? WHERE id = ?`,
			Args: []any{i, nowNS, id},
		})
	}
	if len(stmts) == 0 {
		return nil
	}
	_, err := s.WriteTx(ctx, stmts)
	return err
}

// AssignThreadToFolder assigns a thread into a folder at the requested position.
func (s *Store) AssignThreadToFolder(ctx context.Context, p protocol.FolderThreadParams) error {
	if p.FolderID == "" || p.ThreadID == "" {
		return fmt.Errorf("%w: folderId and threadId are required", ErrInvalidInput)
	}
	nowNS := timeToInt64(nowUTC())
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT thread_id FROM folder_items WHERE folder_id = ? AND thread_id != ? ORDER BY position ASC`, p.FolderID, p.ThreadID)
		if err != nil {
			return err
		}
		ordered := make([]string, 0, len(rows.Values)+1)
		for _, r := range rows.Values {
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
		ordered[pos] = p.ThreadID

		stmts := []sqlite.Statement{
			{SQL: `DELETE FROM folder_items WHERE thread_id = ?`, Args: []any{p.ThreadID}},
			{SQL: `UPDATE threads SET folder_id = ?, updated_at = ? WHERE id = ?`, Args: []any{p.FolderID, nowNS, p.ThreadID}},
		}
		for idx, tid := range ordered {
			stmts = append(stmts, sqlite.Statement{
				SQL: `INSERT INTO folder_items (folder_id, thread_id, position) VALUES (?, ?, ?)
				      ON CONFLICT(folder_id, thread_id) DO UPDATE SET position = excluded.position`,
				Args: []any{p.FolderID, tid, idx},
			})
		}
		_, err = writer.Transaction(ctx, stmts)
		return err
	})
}

// UnassignThreadFromFolder removes a thread from its folder.
func (s *Store) UnassignThreadFromFolder(ctx context.Context, folderID, threadID string) error {
	nowNS := timeToInt64(nowUTC())
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM folder_items WHERE folder_id = ? AND thread_id = ?`, Args: []any{folderID, threadID}},
		{SQL: `UPDATE threads SET folder_id = NULL, updated_at = ? WHERE id = ? AND folder_id = ?`, Args: []any{nowNS, threadID, folderID}},
	})
	return err
}

// ListTags returns all tags ordered by name ASC.
func (s *Store) ListTags(ctx context.Context) ([]protocol.Tag, error) {
	rows, err := s.readQuery(ctx, `SELECT id, name, color, created_at, updated_at FROM tags ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Tag, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, protocol.Tag{
			ID:        asString(r[0]),
			Name:      asString(r[1]),
			Color:     asString(r[2]),
			CreatedAt: asTime(r[3]),
			UpdatedAt: asTime(r[4]),
		})
	}
	return out, nil
}

// CreateTag inserts a new thread tag.
func (s *Store) CreateTag(ctx context.Context, p protocol.TagCreateParams) (protocol.Tag, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return protocol.Tag{}, fmt.Errorf("%w: tag name is required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	tag := protocol.Tag{
		ID:        "tag_" + uuid.NewString(),
		Name:      name,
		Color:     p.Color,
		CreatedAt: now,
		UpdatedAt: now,
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `INSERT INTO tags (id, name, color, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			Args: []any{tag.ID, tag.Name, tag.Color, nowNS, nowNS},
		},
	})
	return tag, err
}

// UpdateTag updates a tag's name or color.
func (s *Store) UpdateTag(ctx context.Context, p protocol.TagUpdateParams) (protocol.Tag, error) {
	if p.ID == "" {
		return protocol.Tag{}, fmt.Errorf("%w: tag id is required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	var updated protocol.Tag
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT id, name, color, created_at, updated_at FROM tags WHERE id = ?`, p.ID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		r := rows.Values[0]
		tag := protocol.Tag{
			ID:        asString(r[0]),
			Name:      asString(r[1]),
			Color:     asString(r[2]),
			CreatedAt: asTime(r[3]),
			UpdatedAt: now,
		}
		if p.Name != nil {
			tag.Name = strings.TrimSpace(*p.Name)
		}
		if p.Color != nil {
			tag.Color = *p.Color
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{SQL: `UPDATE tags SET name = ?, color = ?, updated_at = ? WHERE id = ?`, Args: []any{tag.Name, tag.Color, nowNS, tag.ID}},
		})
		if err != nil {
			return err
		}
		updated = tag
		return nil
	})
	return updated, err
}

// DeleteTag removes a tag and its thread_tags assignments.
func (s *Store) DeleteTag(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM tags WHERE id = ?`, Args: []any{id}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// AssignTagToThread links a tag to a thread.
func (s *Store) AssignTagToThread(ctx context.Context, tagID, threadID string) error {
	if tagID == "" || threadID == "" {
		return fmt.Errorf("%w: tagId and threadId are required", ErrInvalidInput)
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `INSERT OR IGNORE INTO thread_tags (thread_id, tag_id, created_at) VALUES (?, ?, ?)`, Args: []any{threadID, tagID, timeToInt64(nowUTC())}},
	})
	return err
}

// UnassignTagFromThread removes a tag from a thread.
func (s *Store) UnassignTagFromThread(ctx context.Context, tagID, threadID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM thread_tags WHERE thread_id = ? AND tag_id = ?`, Args: []any{threadID, tagID}},
	})
	return err
}

// --- Runs ---

// CreateRun inserts a new execution run for a thread.
func (s *Store) CreateRun(ctx context.Context, run protocol.Run) (protocol.Run, error) {
	if run.ThreadID == "" {
		return protocol.Run{}, fmt.Errorf("%w: threadId is required", ErrInvalidInput)
	}
	if run.ID == "" {
		run.ID = "run_" + uuid.NewString()
	}
	if run.Status == "" {
		run.Status = protocol.RunStatusStarting
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = nowUTC()
	}
	usageJSON, err := marshalOptionalJSON(run.Usage)
	if err != nil {
		return protocol.Run{}, err
	}

	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		if run.Ordinal <= 0 {
			rows, err := writer.Query(ctx, `SELECT COALESCE(MAX(ordinal), 0) + 1 FROM runs WHERE thread_id = ?`, run.ThreadID)
			if err != nil {
				return err
			}
			run.Ordinal = 1
			if len(rows.Values) > 0 {
				run.Ordinal = asInt(rows.Values[0][0])
			}
		}
		_, err := writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL: `INSERT INTO runs (id, thread_id, ordinal, provider_id, provider_session_id, model_id, status, error, usage_json, started_at, completed_at, started_by)
				      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				Args: []any{
					run.ID, run.ThreadID, run.Ordinal, run.ProviderID, run.ProviderSessionID, run.ModelID,
					string(run.Status), run.Error, usageJSON, timeToInt64(run.StartedAt), nullTime(run.CompletedAt), string(run.StartedBy),
				},
			},
			{
				SQL:  `UPDATE threads SET status = ?, active_run_id = ?, updated_at = ? WHERE id = ?`,
				Args: []any{string(protocol.ThreadStatusWorking), run.ID, timeToInt64(run.StartedAt), run.ThreadID},
			},
		})
		return err
	})
	return run, err
}

// GetRun returns a single run by ID.
func (s *Store) GetRun(ctx context.Context, id string) (protocol.Run, error) {
	rows, err := s.readQuery(ctx, `SELECT `+runColumns+`
		FROM runs WHERE id = ?`, id)
	if err != nil {
		return protocol.Run{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Run{}, ErrNotFound
	}
	return scanRun(rows.Values[0]), nil
}

// ListRuns lists all runs for a thread ordered by ordinal ASC.
func (s *Store) ListRuns(ctx context.Context, threadID string) ([]protocol.Run, error) {
	rows, err := s.readQuery(ctx, `SELECT `+runColumns+`
		FROM runs WHERE thread_id = ? ORDER BY ordinal ASC`, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Run, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanRun(r))
	}
	return out, nil
}

// RunOfShownMessage returns the run that a message belongs to, or "" if its chat doesn't
// show it, such as another version of it.
func (s *Store) RunOfShownMessage(ctx context.Context, id string) (string, error) {
	rows, err := s.readQuery(ctx, `SELECT run_id FROM messages WHERE id = ? AND is_active = 1`, id)
	if err != nil || len(rows.Values) == 0 {
		return "", err
	}
	return asString(rows.Values[0][0]), nil
}

// RunIsByUser notes that the user's words have come into a run.
func RunIsByUser(runID string) sqlite.Statement {
	return sqlite.Statement{SQL: `UPDATE runs SET started_by = ? WHERE id = ?`, Args: []any{string(protocol.RunByUser), runID}}
}

// InstructionsTold is what the conversation Session of a provider was last told: a
// fingerprint of each section of Nova's instructions by its name.
type InstructionsTold struct {
	Session  string            `json:"session"`
	Sections map[string]string `json:"sections"`
}

// SetInstructionsTold keeps told with the run runID, or without one with the last
// run of that conversation.
func (s *Store) SetInstructionsTold(ctx context.Context, threadID, runID string, told InstructionsTold) error {
	raw, err := json.Marshal(told)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE runs SET instructions_told = ? WHERE id = COALESCE(NULLIF(?, ''),
			(SELECT id FROM runs WHERE thread_id = ? AND ? IN (provider_session_id, instructions_told ->> '$.session') ORDER BY ordinal DESC LIMIT 1))`,
		Args: []any{string(raw), runID, threadID, told.Session},
	}})
	return err
}

// InstructionsTold returns what the conversation sessionID was last told, or nil if
// that isn't known.
func (s *Store) InstructionsTold(ctx context.Context, threadID, sessionID string) (map[string]string, error) {
	rows, err := s.readQuery(ctx, `SELECT instructions_told FROM runs WHERE thread_id = ? AND instructions_told ->> '$.session' = ?
		ORDER BY ordinal DESC LIMIT 1`, threadID, sessionID)
	if err != nil || len(rows.Values) == 0 {
		return nil, err
	}
	var told InstructionsTold
	err = json.Unmarshal([]byte(asString(rows.Values[0][0])), &told)
	return told.Sections, err
}

// MoveConversation has the thread go on in the conversation to, a copy of from: every
// run of from, and what it was told, is then of to.
func (s *Store) MoveConversation(ctx context.Context, threadID, from, to string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE runs SET provider_session_id = ? WHERE thread_id = ? AND provider_session_id = ?`, Args: []any{to, threadID, from}},
		{SQL: `UPDATE runs SET instructions_told = json_set(instructions_told, '$.session', ?) WHERE thread_id = ? AND instructions_told ->> '$.session' = ?`, Args: []any{to, threadID, from}},
	})
	return err
}

func runIsOver(status protocol.RunStatus) bool {
	switch status {
	case protocol.RunStatusInterrupted, protocol.RunStatusAborted, protocol.RunStatusCompleted, protocol.RunStatusFailed:
		return true
	}
	return false
}

// ReopenRun sets a run that has ended going again, for a follow-up turn that
// belongs to it.
func (s *Store) ReopenRun(ctx context.Context, id string) error {
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		_, err := writer.Execute(ctx, `UPDATE runs SET status = ?, completed_at = NULL
			WHERE id = ? AND NOT EXISTS(SELECT 1 FROM subagent_states WHERE thread_id=runs.thread_id)`, string(protocol.RunStatusRunning), id)
		return err
	})
}

// UpdateRunStatus updates a run's lifecycle status, optional error, usage, and completed_at.
// With texts, which need a status that isn't running, it also stores those, or neither.
func (s *Store) UpdateRunStatus(ctx context.Context, id string, status protocol.RunStatus, providerSessionID, errMsg string, usage *protocol.TokenUsage, completedAt *time.Time, texts ...protocol.Message) error {
	_, err := s.EventSink().Commit(ctx, CommitRequest{RunUpdate: &RunUpdate{
		ID: id, Status: status, ProviderSessionID: providerSessionID, Error: errMsg, Usage: usage, CompletedAt: completedAt, Texts: texts,
	}})
	return err
}

// RunUpdate applies the same lifecycle changes as UpdateRunStatus in the
// transaction that records a turn's events. ThreadStatus, if set, also
// releases the turn's pending requests and sets the thread's attention flag.
type RunUpdate struct {
	ID                string
	Status            protocol.RunStatus
	ProviderSessionID string
	Error             string
	Usage             *protocol.TokenUsage
	Answer            string
	TurnEndedAt       *time.Time
	CacheExpires      *time.Time
	CompletedAt       *time.Time
	Texts             []protocol.Message
	ThreadStatus      protocol.ThreadStatus
	NeedsAttention    bool
	Checkpoint        *EffectInput
	ThreadHint        *protocol.HintEvent
}

const EffectCheckpointCapture = "checkpoint.capture"

// setRun is the only write that ends a run, including on restart. Record
// its event from the same values, while the writer still owns the run.
func (req *CommitRequest) setRun(run protocol.Run, u RunUpdate) sqlite.Statement {
	if u.Checkpoint != nil {
		req.Effects = append(req.Effects, *u.Checkpoint)
	}
	if runIsOver(u.Status) {
		now := nowUTC()
		if u.CompletedAt != nil {
			now = *u.CompletedAt
		}
		end := protocol.RunEndDelta{RunID: run.ID, Status: u.Status, Error: u.Error, StartedBy: run.StartedBy,
			Answer: cmp.Or(u.Answer, run.Answer), Usage: cmp.Or(u.Usage, run.Usage)}
		raw, _ := json.Marshal(protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, ThreadID: run.ThreadID, RunID: run.ID, Timestamp: now, RunEnd: &end})
		req.Events = append(req.Events, EventInput{ThreadID: run.ThreadID, RunID: run.ID, EventType: string(protocol.RealtimeDelta), Payload: raw, OccurredAt: now})
	}
	if h := u.ThreadHint; h != nil {
		raw, _ := json.Marshal(h)
		req.Events = append(req.Events, EventInput{ThreadID: run.ThreadID, RunID: run.ID, EventType: string(protocol.RealtimeHint), Payload: raw, OccurredAt: h.Timestamp})
	}
	usage, _ := marshalOptionalJSON(u.Usage)
	return sqlite.Statement{
		SQL:  `UPDATE runs SET status = ?, provider_session_id = ?, error = ?, usage_json = COALESCE(?, usage_json), completed_at = ? WHERE id = ?`,
		Args: []any{string(u.Status), cmp.Or(u.ProviderSessionID, run.ProviderSessionID), u.Error, usage, nullTime(u.CompletedAt), run.ID},
	}
}

// Read the current run under the same writer lock as the eventual commit.
func (u RunUpdate) statements(ctx context.Context, writer *sqlite.DB, req *CommitRequest) ([]sqlite.Statement, error) {
	id := u.ID
	stmts, err := messageUpdates(u.Texts)
	if err != nil {
		return nil, err
	}
	rows, err := writer.Query(ctx, `SELECT `+runColumns+`, EXISTS(SELECT 1 FROM subagent_states WHERE thread_id=runs.thread_id) FROM runs WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(rows.Values) == 0 {
		return nil, ErrNotFound
	}
	row := rows.Values[0]
	run, managed := scanRun(row), asBool(row[len(row)-1])
	threadID := run.ThreadID
	if runIsOver(run.Status) && (managed || u.Status == protocol.RunStatusRunning || u.ThreadHint != nil) {
		// Late session starts and stops cannot reopen a run or end it twice.
		// The store can still correct the end of an unmanaged run.
		req.Events = nil
		if !managed && u.Status == protocol.RunStatusRunning && u.ProviderSessionID != "" {
			stmts = append(stmts, sqlite.Statement{SQL: "UPDATE runs SET provider_session_id = ? WHERE id = ?", Args: []any{u.ProviderSessionID, id}})
		}
		return stmts, nil
	}
	if u.TurnEndedAt != nil {
		stmts = append(stmts, sqlite.Statement{
			SQL: `UPDATE threads SET last_turn_ended_at = ?, cache_expires = ?
				WHERE id = ? AND (active_run_id = ? OR active_run_id = '')`,
			Args: []any{nullTimeText(u.TurnEndedAt), nullTimeText(u.CacheExpires), threadID, id},
		})
	}
	if u.Answer != "" {
		stmts = append(stmts, sqlite.Statement{SQL: "UPDATE runs SET answer = ? WHERE id = ?", Args: []any{u.Answer, id}})
	}
	if run.Error == runStopped {
		if !runIsOver(u.Status) {
			u.Error = runStopped // It can only just have begun.
		} else if u.Error == protocol.RunErrorRestarted {
			u.Status, u.Error = protocol.RunStatusInterrupted, ""
		}
	}
	stmts = append(stmts, req.setRun(run, u))
	status, errMsg, completedAt := u.Status, u.Error, u.CompletedAt
	if runIsOver(status) {
		thrStatus := protocol.ThreadStatusIdle
		if status == protocol.RunStatusFailed {
			thrStatus = protocol.ThreadStatusError
		}
		nowNS := nowUTC().UnixNano()
		stmts = append(stmts, sqlite.Statement{
			SQL: `UPDATE threads
					SET status = CASE WHEN active_run_id = ? OR active_run_id = '' THEN ? ELSE status END,
					    active_run_id = CASE WHEN active_run_id = ? THEN '' ELSE active_run_id END,
					    updated_at = ?
					WHERE id = ?`,
			Args: []any{id, string(thrStatus), id, nowNS, threadID},
		})
		if managed {
			stmts = append(stmts, subagentRunEnd(threadID, id, status, errMsg, nowNS)...)
		} else if status == protocol.RunStatusCompleted || status == protocol.RunStatusFailed {
			answeredAt := nowNS
			if completedAt != nil {
				answeredAt = completedAt.UnixNano()
			}
			stmts = append(stmts, untoldRunEnd(threadID, id, nowNS), threadAnswered(threadID, id, answeredAt))
		}
	}

	if u.ThreadStatus != "" {
		stmts = append(stmts, threadRuntimeStateIfRun(threadID, id, u.ThreadStatus, "", u.NeedsAttention)...)
	}
	return stmts, nil
}

// AbortActiveRuns marks any starting/running/waiting runs as aborted on startup
// crash recovery. It also finalises what the dead process would have settled:
// streaming messages and open tool items of every run that is no longer active.
// Sweeping all terminal runs, not just the ones aborted here, also heals rows
// left behind by earlier restarts.
//
// Nothing says when the process died, so such a run ended after the last that it left.
func (s *Store) AbortActiveRuns(ctx context.Context, reason string) (int64, error) {
	_, n, err := s.RecoverActiveRuns(ctx, reason, nil)
	return n, err
}

// RecoverActiveRuns is AbortActiveRuns that also returns the committed ends, for
// live subscribers. checkpoint makes the request for a checkpoint of the folder that
// a turn was cut off in, or nil.
func (s *Store) RecoverActiveRuns(ctx context.Context, reason string, checkpoint func(run protocol.Run, folder string) *EffectInput) ([]StoredEvent, int64, error) {
	if reason == "" {
		reason = "daemon restarted while run was active"
	}
	nowNS := timeToInt64(nowUTC())
	const lastSign = `MAX(started_at, COALESCE((SELECT MAX(m.updated_at) FROM messages m WHERE m.thread_id = runs.thread_id AND m.run_id = runs.id), 0), COALESCE((SELECT MAX(i.updated_at) FROM turn_items i WHERE i.thread_id = runs.thread_id AND i.run_id = runs.id), 0))`
	const inactiveRuns = `SELECT id FROM runs WHERE status NOT IN ('starting', 'running', 'waiting')`
	const reply = `COALESCE((SELECT id FROM messages m WHERE m.thread_id = runs.thread_id AND m.run_id = runs.id AND m.role = 'assistant' ORDER BY m.created_at DESC, m.rowid DESC LIMIT 1), '')`
	// The folder of the turn, see NoteTurnFolder. A turn that the provider began has no
	// start of its own: it goes on in the session of the last one.
	const starts = `FROM effect_outbox e WHERE e.thread_id = runs.thread_id AND e.kind = '` + EffectTurnStart + `'`
	const folder = `COALESCE((SELECT json_extract(s.payload_json, '$.folder') FROM effect_outbox s
		WHERE s.id = COALESCE((SELECT MAX(e.id) ` + starts + ` AND json_extract(e.payload_json, '$.runId') = runs.id), (SELECT MAX(e.id) ` + starts + `))), '')`
	var res CommitResult
	var aborted int64
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT `+runColumns+`, `+reply+`, `+folder+`, `+lastSign+` + 1 FROM runs WHERE status IN ('starting', 'running', 'waiting') ORDER BY ordinal`)
		if err != nil {
			return err
		}
		aborted = int64(len(rows.Values))
		var req CommitRequest
		for _, row := range rows.Values {
			run, more := scanRun(row), row[len(row)-3:]
			ended := asTime(more[2])
			u := RunUpdate{ID: run.ID, Status: protocol.RunStatusAborted, Error: reason, CompletedAt: &ended}
			switch {
			case run.Error == runStopped:
				u.Status, u.Error = protocol.RunStatusInterrupted, ""
			case run.LimitLogin != "":
				u.Status, u.Error = protocol.RunStatusFailed, "Usage limit reached"
			}
			// One that starts has no turn yet, and that of one that waits has ended.
			if run.Status == protocol.RunStatusStarting {
				req.ProjectionStatements = append(req.ProjectionStatements, sqlite.Statement{ // See LatestCheckpointStatus.
					SQL:  `UPDATE effect_outbox SET payload_json = json_set(payload_json, '$.neverBegan', 1) WHERE thread_id = ? AND kind = ? AND json_extract(payload_json, '$.runId') = ?`,
					Args: []any{run.ThreadID, EffectTurnStart, run.ID},
				})
			}
			if run.Status == protocol.RunStatusRunning {
				req.cutTurn(run, asString(more[0]), ended)
				if dir := asString(more[1]); dir != "" && checkpoint != nil {
					u.Checkpoint = checkpoint(run, dir)
				}
			}
			req.ProjectionStatements = append(req.ProjectionStatements, req.setRun(run, u))
			if u.Status != protocol.RunStatusFailed { // A limited run's report is still due.
				req.ProjectionStatements = append(req.ProjectionStatements, sqlite.Statement{SQL: `UPDATE subagent_states SET rest_state='idle',deferred_report_at=NULL,report_at=NULL,updated_at=? WHERE thread_id=?`, Args: []any{nowNS, run.ThreadID}})
			}
		}
		req.ProjectionStatements = append(req.ProjectionStatements, []sqlite.Statement{
			{
				SQL:  `UPDATE messages SET status = 'aborted', updated_at = ? WHERE status = 'streaming' AND run_id IN (` + inactiveRuns + `)`,
				Args: []any{nowNS},
			},
			{
				SQL: `UPDATE turn_items SET phase = ?, error = CASE WHEN error = '' THEN ? ELSE error END, updated_at = ?
				WHERE phase IN (?, ?) AND run_id IN (` + inactiveRuns + `)`,
				Args: []any{string(protocol.TurnPhaseFailed), reason, nowNS, string(protocol.TurnPhaseForming), string(protocol.TurnPhaseRunning)},
			},
			{
				SQL:  `UPDATE threads SET status = ?, active_run_id = '', updated_at = ? WHERE status IN ('working', 'waiting', 'background') AND id NOT IN (SELECT thread_id FROM subagent_peers)`,
				Args: []any{string(protocol.ThreadStatusIdle), nowNS},
			},
		}...)
		res, err = s.EventSink().commitLocked(ctx, req)
		return err
	})
	return res.Events, aborted, err
}

// NoteTurnFolder adds the folder that a turn works in to its start, for a restart:
// the thread can move to another one meanwhile. A turn in a folder of its own has none
// there, as it gets no checkpoint.
func (s *Store) NoteTurnFolder(ctx context.Context, startID int64, folder string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE effect_outbox SET payload_json = json_set(payload_json, '$.folder', ?) WHERE id = ?`, Args: []any{folder, startID},
	}})
	return err
}

// cutTurn ends the turn of a run that a restart cut off, before the run's own end.
// Its usage is lost: only the dead process knew it.
func (req *CommitRequest) cutTurn(run protocol.Run, messageID string, ended time.Time) {
	raw, _ := json.Marshal(protocol.DeltaEvent{Kind: protocol.DeltaTurnEnd, ThreadID: run.ThreadID, RunID: run.ID, Timestamp: ended,
		TurnEnd: &protocol.TurnEndDelta{MessageID: messageID, Outcome: "aborted"}})
	req.Events = append(req.Events, EventInput{ThreadID: run.ThreadID, RunID: run.ID, EventType: string(protocol.RealtimeDelta), Payload: raw, OccurredAt: ended})
	req.ProjectionStatements = append(req.ProjectionStatements, sqlite.Statement{
		SQL: `UPDATE threads SET last_turn_ended_at = ?, cache_expires = NULL WHERE id = ?`, Args: []any{nullTimeText(&ended), run.ThreadID},
	})
}

// runStopped is the error of a run that the user has stopped until it has ended.
const runStopped = "stopped by the user"

// RestThread makes a thread idle, unless it has a run that is yet to end.
func (s *Store) RestThread(ctx context.Context, threadID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE threads SET status = 'idle', active_run_id = '', needs_attention = 0, updated_at = ?
			WHERE id = ? AND NOT EXISTS (SELECT 1 FROM runs WHERE id = threads.active_run_id AND status IN ('starting', 'running', 'waiting'))`,
		Args: []any{timeToInt64(nowUTC()), threadID},
	}})
	return err
}

// StoppedRunsLeft reports whether a run of the thread that the user has stopped
// has yet to end.
func (s *Store) StoppedRunsLeft(ctx context.Context, threadID string) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM runs WHERE thread_id = ? AND error = ? AND status IN ('starting', 'running', 'waiting') LIMIT 1`, threadID, runStopped)
	return err == nil && len(rows.Values) > 0, err
}

// StopRuns notes that the user stops the thread's run, in case the daemon ends
// before the run does. One that was cut off and has yet to go on doesn't then, and what
// the agent never got isn't sent, also if the thread has gone on since.
func StopRuns(threadID string) []sqlite.Statement {
	return []sqlite.Statement{
		{SQL: `UPDATE runs SET error = ?, limit_choice = 'waits' WHERE thread_id = ? AND status IN ('starting', 'running', 'waiting')`, Args: []any{runStopped, threadID}},
		{SQL: `UPDATE runs SET continues = '` + protocol.ContinuesStopped + `' WHERE thread_id = ? AND ` + cutOffRun, Args: []any{threadID}},
		{SQL: `UPDATE runs SET continues = '` + protocol.ContinuesStopped + `' WHERE thread_id = ? AND status = 'aborted' AND error = '` + protocol.RunErrorRestarted + `'
			AND id IN (SELECT json_extract(payload_json, '$.runId')` + unsent + `)`, Args: []any{threadID, threadID}},
		{SQL: `UPDATE runs SET continues = '` + protocol.ContinuesStopped + `' WHERE thread_id = ? AND ` + limitRun + ` AND NOT ` + goneOn, Args: []any{threadID}},
		// The provider may have yet to say that a limit ended it.
		{SQL: `UPDATE runs SET limit_choice = 'waits' WHERE thread_id = ? AND status = 'failed' AND NOT ` + goneOn, Args: []any{threadID}},
	}
}

// GoesOnWithin is how long after it was cut off a run may still go on by itself, see
// cutLongAgo.
const GoesOnWithin = 12 * time.Hour

const (
	// A run that was cut off goes on by itself while its continues is empty. That is
	// the run it went on with, or why it doesn't: the user decides ("user"), the PR
	// Autopilot checks its own work ("autopilot"), or the user stopped the thread.
	cutOffRun = `status = 'aborted' AND error = '` + protocol.RunErrorRestarted + `' AND continues = ''`

	// It ended more than 12 hours ago, or nobody knows when. This is for a cutOffRun
	// only: a limitRun can wait longer for its reset.
	cutLongAgo = `COALESCE(runs.completed_at, 0) NOT BETWEEN (strftime('%s', 'now') - 12 * 3600) * 1000000000 AND (strftime('%s', 'now') + 60) * 1000000000`

	ofAutopilot = `EXISTS (SELECT 1 FROM pr_autopilot a WHERE a.thread_id = runs.thread_id AND (runs.id IN (a.automatic_run_id, a.stopped_run_id) OR a.needs_user = 1))`

	goneOn = `EXISTS (SELECT 1 FROM runs later WHERE later.thread_id = runs.thread_id AND later.ordinal > runs.ordinal)`

	// Its thread is archived, has gone on or waits for an answer.
	rests = `(NOT EXISTS (SELECT 1 FROM threads t WHERE t.id = runs.thread_id AND t.archived = 0)
		OR runs.thread_id IN (SELECT thread_id FROM subagent_peers)
		OR ` + goneOn + `
		OR EXISTS (SELECT 1 FROM runtime_requests q WHERE q.thread_id = runs.thread_id AND q.status = 'pending'))`

	// The same, or it works elsewhere than on ?1.
	forUser = `(` + rests + ` OR NOT EXISTS (SELECT 1 FROM threads t WHERE t.id = runs.thread_id AND t.host_id IN ('', 'local', ?1)))`

	limitRun = `(runs.status = 'failed' AND runs.limit_login <> '')`
)

var (
	// limitThen is the protocol.LimitThen of a limitRun. Its limit_choice is the user's
	// ("continues" or "waits"), or empty: then their setting decides, also if they
	// change it until the limit resets. What holds then is stored, see LeaveLimited.
	limitThen = `CASE
		WHEN runs.limit_login = '` + protocol.LimitLoginUnknown + `' OR runs.limit_choice = 'login' THEN 'login'
		WHEN ` + ofAutopilot + ` OR ` + rests + ` OR NOT EXISTS (SELECT 1 FROM threads t WHERE t.id = runs.thread_id AND t.provider_id = runs.provider_id AND t.model_id = runs.model_id) THEN 'user'
		WHEN runs.limit_choice <> '' THEN runs.limit_choice
		WHEN COALESCE((SELECT json_extract(value_json, '$.autoResumeAfterLimit') FROM settings WHERE key = '` + settingKeyPreferences + `'), ` + fmt.Sprint(protocol.AutoResumeAfterLimitDefault) + `) THEN 'continues'
		ELSE 'waits' END`

	continuesAtReset = limitRun + ` AND runs.limit_resets_at IS NOT NULL AND ` + limitThen + ` = 'continues' AND NOT ` + forUser

	mayContinue = `(` + cutOffRun + ` AND NOT (` + cutLongAgo + `) AND NOT ` + ofAutopilot + ` AND NOT ` + forUser + ` OR ` + continuesAtReset + `)
		AND COALESCE((SELECT NULLIF(MAX(json_extract(value_json, '$.maxConcurrentAgents'), 0), 0) FROM settings WHERE key = '` + settingKeyPreferences + `'), 1000000)
			> (SELECT COUNT(DISTINCT thread_id) FROM runs busy WHERE busy.status IN ('starting', 'running', 'waiting'))`
)

// SetLocalHost tells the store the ID of its own machine, which its threads can
// have instead of "local". Call it before anything else uses the store.
func (s *Store) SetLocalHost(id string) { s.localHost = id }

// ShowCutOff gives each run that was cut off and has yet to go on an answer that
// ended with it, for the chat to say so under. It may have ended before the agent
// wrote any, or after one that is whole. It returns the threads of all these runs, also
// of those that got one before a start that didn't come to its end.
func (s *Store) ShowCutOff(ctx context.Context) ([]string, error) {
	const unseen = cutOffRun + ` AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.run_id = runs.id AND m.role = 'assistant' AND m.status = 'aborted')`
	rows, err := s.readQuery(ctx, `SELECT DISTINCT thread_id FROM runs WHERE `+cutOffRun)
	if err != nil || len(rows.Values) == 0 {
		return nil, err
	}
	out := make([]string, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, asString(r[0]))
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{SQL: `INSERT INTO messages (id, thread_id, run_id, role, status, text, reasoning, version_group_id, version_index, is_active, branch_id, model_id, created_at, updated_at)
		SELECT '` + protocol.CutOffNote + `' || id, thread_id, id, 'assistant', 'aborted', '', '', '` + protocol.CutOffNote + `' || id, 1, 1, 'main', model_id, COALESCE(completed_at, started_at), COALESCE(completed_at, started_at) FROM runs WHERE ` + unseen}})
	return out, err
}

// SortCutOff settles which of the runs that were cut off don't go on by themselves.
// That can change until they go on.
func (s *Store) SortCutOff(ctx context.Context) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE runs SET continues = 'autopilot' WHERE ` + cutOffRun + ` AND ` + ofAutopilot},
		{SQL: `UPDATE runs SET continues = 'user' WHERE ` + cutOffRun + ` AND (` + forUser + ` OR ` + cutLongAgo + `)`, Args: []any{s.localHost}},
	})
	return err
}

// AdmitContinuation makes the transaction that has a run go on by itself fail if by
// now it may not: MayContinue. It comes before what stores the new run.
func (s *Store) AdmitContinuation(runID string) sqlite.Statement {
	return sqlite.Statement{SQL: `UPDATE runs SET continues = CASE WHEN ` + mayContinue + ` THEN continues END WHERE id = ?2`, Args: []any{s.localHost, runID}} // It can't be NULL.
}

// MayContinue reports whether a run that was cut off may go on by itself now: it
// still does so, and fewer agents work, or are about to, than the user allows.
func (s *Store) MayContinue(ctx context.Context, runID string) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM runs WHERE id = ?2 AND `+mayContinue, s.localHost, runID)
	return err == nil && len(rows.Values) > 0, err
}

// LeaveCutOff leaves it to the user whether a run that was cut off goes on.
func (s *Store) LeaveCutOff(ctx context.Context, runID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE runs SET continues = 'user' WHERE id = ? AND ` + cutOffRun, Args: []any{runID}}})
	return err
}

// RunsToContinue returns the runs that were cut off and go on by themselves.
func (s *Store) RunsToContinue(ctx context.Context) ([]protocol.Run, error) {
	if err := s.SortCutOff(ctx); err != nil {
		return nil, err
	}
	rows, err := s.readQuery(ctx, `SELECT `+runColumns+` FROM runs WHERE `+cutOffRun+` ORDER BY started_at`)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Run, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanRun(r))
	}
	return out, nil
}

// NoteRunLimit stores that a usage limit ended the last run of a thread, whose
// login it was and when the limit resets, if the provider said so. waits has the run
// wait for the user whatever the setting says. What was known before stays.
func (s *Store) NoteRunLimit(ctx context.Context, runID, login string, resetsAt *time.Time, waits bool) (bool, error) {
	choice := ""
	if waits {
		choice = string(protocol.LimitWaits)
	}
	res, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE runs SET limit_login = CASE limit_login WHEN '' THEN ? ELSE limit_login END, limit_resets_at = ?,
			limit_choice = CASE limit_choice WHEN '' THEN ? ELSE limit_choice END
			WHERE id = ? AND limit_resets_at IS NULL AND NOT ` + goneOn,
		Args: []any{login, nullTime(resetsAt), choice, runID},
	}})
	return err == nil && len(res) > 0 && res[0].Changes > 0, err
}

// ChooseAtLimitReset stores whether the user wants a run that ended at a usage limit
// to go on by itself when that resets. It fails if the thread has gone on.
func (s *Store) ChooseAtLimitReset(ctx context.Context, threadID, runID string, goOn bool) error {
	choice := protocol.LimitWaits
	if goOn {
		choice = protocol.LimitContinues
	}
	res, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE runs SET limit_choice = ? WHERE id = ? AND thread_id = ? AND limit_choice <> 'login' AND ` + limitRun + ` AND NOT ` + goneOn,
		Args: []any{string(choice), runID, threadID},
	}})
	if err == nil && (len(res) == 0 || res[0].Changes == 0) {
		return fmt.Errorf("%w: the thread no longer waits for this usage limit", ErrConflict)
	}
	return err
}

// LeaveLimited leaves it to the user whether a run goes on whose usage limit has reset.
// Nothing that changes later starts it.
// The user's choice stays if they made it after run was read.
func (s *Store) LeaveLimited(ctx context.Context, run protocol.Run, why protocol.LimitThen) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE runs SET limit_choice = ? WHERE id = ? AND limit_choice = ? AND ` + limitRun, Args: []any{string(why), run.ID, string(run.LimitChoice)}}})
	return err
}

// RunsAtLimitReset returns the runs for which it is open whether they go on by
// themselves when a usage limit resets, and has the next first.
func (s *Store) RunsAtLimitReset(ctx context.Context) ([]protocol.Run, error) {
	rows, err := s.readQuery(ctx, `SELECT `+runColumns+` FROM runs WHERE limit_login <> '' AND `+limitRun+` AND limit_resets_at IS NOT NULL
		AND limit_choice IN ('', 'continues') AND NOT `+goneOn+`
		AND EXISTS (SELECT 1 FROM threads t WHERE t.id = runs.thread_id AND t.host_id IN ('', 'local', ?1))
		ORDER BY limit_resets_at, started_at`, s.localHost)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Run, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanRun(r))
	}
	return out, nil
}

// ThreadsWithRuns returns the thread of each run that isn't over, also of those
// whose agent has yet to start.
func (s *Store) ThreadsWithRuns(ctx context.Context) ([]string, error) {
	rows, err := s.readQuery(ctx, `SELECT DISTINCT thread_id FROM runs WHERE status IN ('starting', 'running', 'waiting')`)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, asString(r[0]))
	}
	return out, nil
}

// markCutOff tells the answers that a restart cut off from those that the user stopped.
func markCutOff(ctx context.Context, db *sqlite.DB, messages []protocol.Message) error {
	for i, m := range messages {
		if m.Status != "aborted" || m.RunID == "" {
			continue
		}
		rows, err := db.Query(ctx, `SELECT 1 FROM runs WHERE id = ? AND status = 'aborted' AND error = ?`, m.RunID, protocol.RunErrorRestarted)
		if err != nil {
			return err
		}
		messages[i].CutOff = len(rows.Values) > 0
	}
	return nil
}

// ClearLeftAttention takes the threads that wait for nobody out of "Needs you": an
// agent that asked has ended with the Nova before. A card that is still open and an
// autopilot that needs the user keep theirs. It also heals what earlier
// restarts left.
func (s *Store) ClearLeftAttention(ctx context.Context) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE threads SET needs_attention = 0 WHERE needs_attention = 1 AND active_run_id = ''
			AND id NOT IN (SELECT thread_id FROM subagent_peers)
			AND NOT EXISTS (SELECT 1 FROM runtime_requests q WHERE q.thread_id = threads.id AND q.status = 'pending')
			AND NOT EXISTS (SELECT 1 FROM pr_autopilot a WHERE a.thread_id = threads.id AND a.needs_user = 1)`,
	}})
	return err
}

const runColumns = `id, thread_id, ordinal, provider_id, provider_session_id, model_id, status, error, usage_json, started_at, completed_at, started_by, answer, continues, limit_login, limit_resets_at, limit_choice`

func scanRun(r []any) protocol.Run {
	run := protocol.Run{
		ID:                asString(r[0]),
		ThreadID:          asString(r[1]),
		Ordinal:           asInt(r[2]),
		ProviderID:        asString(r[3]),
		ProviderSessionID: asString(r[4]),
		ModelID:           asString(r[5]),
		Status:            protocol.RunStatus(asString(r[6])),
		Error:             asString(r[7]),
		StartedAt:         asTime(r[9]),
		CompletedAt:       asTimePtr(r[10]),
		StartedBy:         protocol.RunStarter(asString(r[11])),
		Continues:         asString(r[13]),
		Answer:            asString(r[12]),
		LimitLogin:        asString(r[14]),
		LimitResetsAt:     asTimePtr(r[15]),
		LimitChoice:       protocol.LimitThen(asString(r[16])),
	}
	if u := asString(r[8]); u != "" {
		var tu protocol.TokenUsage
		if unmarshalJSONString(u, &tu) == nil {
			run.Usage = &tu
		}
	}
	return run
}

// --- Messages & Version Branching ---

// CreateMessage appends a new active message to a thread timeline.
func (s *Store) CreateMessage(ctx context.Context, msg protocol.Message) (protocol.Message, error) {
	if msg.ThreadID == "" || msg.Role == "" {
		return protocol.Message{}, fmt.Errorf("%w: threadId and role are required", ErrInvalidInput)
	}
	now := nowUTC()
	if msg.ID == "" {
		msg.ID = "msg_" + uuid.NewString()
	}
	if msg.Status == "" {
		msg.Status = "complete"
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = now
	}
	if msg.UpdatedAt.IsZero() {
		msg.UpdatedAt = msg.CreatedAt
	}
	if msg.BranchID == "" {
		msg.BranchID = "main"
	}
	versionGroupID := msg.EditOfMessageID
	if versionGroupID == "" {
		versionGroupID = msg.ID
	}
	versionIdx := msg.ActiveVersion
	if versionIdx <= 0 {
		versionIdx = 1
	}

	partsJSON, err := marshalOptionalJSON(msg.Parts)
	if err != nil {
		return protocol.Message{}, err
	}
	attJSON, err := marshalOptionalJSON(msg.Attachments)
	if err != nil {
		return protocol.Message{}, err
	}
	usageJSON, err := marshalOptionalJSON(msg.Usage)
	if err != nil {
		return protocol.Message{}, err
	}

	thoughts, err := thoughtsJSON(msg.Thoughts)
	if err != nil {
		return protocol.Message{}, err
	}

	nowNS := timeToInt64(msg.CreatedAt)
	_, err = s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO messages (
				id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
				parent_id, edit_of_message_id, version_group_id, version_index, is_active, branch_id,
				model_id, usage_json, created_at, updated_at, thoughts_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)`,
			Args: []any{
				msg.ID, msg.ThreadID, msg.RunID, string(msg.Role), msg.Status, msg.Text, msg.Reasoning, partsJSON, attJSON,
				msg.ParentMessageID, msg.EditOfMessageID, versionGroupID, versionIdx, msg.BranchID,
				msg.ModelID, usageJSON, nowNS, timeToInt64(msg.UpdatedAt), thoughts,
			},
		},
		{
			SQL:  `UPDATE threads SET last_message_at = ?, updated_at = ? WHERE id = ?`,
			Args: []any{nowNS, nowNS, msg.ThreadID},
		},
	})
	if err != nil {
		return protocol.Message{}, err
	}
	return s.GetMessage(ctx, msg.ID)
}

// GetMessage returns a single message hydrated with its version group history.
func (s *Store) GetMessage(ctx context.Context, id string) (protocol.Message, error) {
	var msg protocol.Message
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		rows, err := reader.Query(ctx, `SELECT id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
			parent_id, edit_of_message_id, version_group_id, version_index, is_active, branch_id, model_id, usage_json, created_at, updated_at, thoughts_json
			FROM messages WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		var groupID string
		msg, groupID = scanMessage(rows.Values[0])
		return hydrateMessageVersionsConn(ctx, reader, &msg, groupID)
	})
	if err == nil {
		one := []protocol.Message{msg}
		s.separateBlocks(ctx, msg.ThreadID, one)
		msg = one[0]
	}
	return msg, err
}

func messageUpdate(msg protocol.Message) (sqlite.Statement, error) {
	if msg.ID == "" {
		return sqlite.Statement{}, fmt.Errorf("%w: message id is required", ErrInvalidInput)
	}
	partsJSON, err := marshalOptionalJSON(msg.Parts)
	if err != nil {
		return sqlite.Statement{}, err
	}
	attJSON, err := marshalOptionalJSON(msg.Attachments)
	if err != nil {
		return sqlite.Statement{}, err
	}
	usageJSON, err := marshalOptionalJSON(msg.Usage)
	if err != nil {
		return sqlite.Statement{}, err
	}
	thoughts, err := thoughtsJSON(msg.Thoughts)
	if err != nil {
		return sqlite.Statement{}, err
	}
	return sqlite.Statement{
		SQL: `UPDATE messages
		      SET status = ?, text = ?, reasoning = ?, thoughts_json = ?, parts_json = ?, attachments_json = ?, model_id = ?, usage_json = ?, updated_at = ?
		      WHERE id = ? AND (status = 'streaming' OR ? != 'streaming')`,
		Args: []any{msg.Status, msg.Text, msg.Reasoning, thoughts, partsJSON, attJSON, msg.ModelID, usageJSON, timeToInt64(nowUTC()), msg.ID, msg.Status},
	}, nil
}

// UpdateMessage updates mutable streaming/final fields on an existing message.
//
// A message that has ended stays as it is if msg is still streaming: that is
// an older state of it, written late. The result is ErrNotFound then.
func (s *Store) UpdateMessage(ctx context.Context, msg protocol.Message) (protocol.Message, error) {
	update, err := messageUpdate(msg)
	if err != nil {
		return protocol.Message{}, err
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{update})
	if err != nil {
		return protocol.Message{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.Message{}, ErrNotFound
	}
	return s.GetMessage(ctx, msg.ID)
}

// StoreTexts is UpdateMessage for several messages: all of them or none. Those
// that are deleted meanwhile are left out.
func (s *Store) StoreTexts(ctx context.Context, msgs []protocol.Message) error {
	if len(msgs) == 0 {
		return nil
	}
	updates, err := messageUpdates(msgs)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, updates)
	return err
}

func messageUpdates(msgs []protocol.Message) ([]sqlite.Statement, error) {
	var updates []sqlite.Statement
	for _, msg := range msgs {
		update, err := messageUpdate(msg)
		if err != nil {
			return nil, err
		}
		updates = append(updates, update)
	}
	return updates, nil
}

func thoughtsJSON(thoughts []protocol.Thought) (string, error) {
	if len(thoughts) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(thoughts)
	return string(raw), err
}

// LastEdit finds the version of a message that an edit accepted at the given
// time has made.
func (s *Store) LastEdit(ctx context.Context, threadID, messageID string, at time.Time) (*protocol.Message, error) {
	rows, err := s.readQuery(ctx, `SELECT id FROM messages WHERE thread_id = ? AND created_at <= ? AND edit_of_message_id =
		COALESCE((SELECT NULLIF(version_group_id, '') FROM messages WHERE id = ?), ?) ORDER BY version_index DESC LIMIT 1`,
		threadID, timeToInt64(at), messageID, messageID)
	if err != nil {
		return nil, err
	}
	if len(rows.Values) == 0 {
		return nil, ErrNotFound
	}
	msg, err := s.GetMessage(ctx, asString(rows.Values[0][0]))
	return &msg, err
}

// UserMessageAround finds the message of the user that a command stored which
// was accepted at the given time: the last one up to then or, with laterText,
// the first one with that text from then on. It returns nil if there is none.
func (s *Store) UserMessageAround(ctx context.Context, threadID string, at time.Time, laterText string) (*protocol.Message, error) {
	query := `SELECT id FROM messages WHERE thread_id = ? AND role = 'user' AND created_at <= ? ORDER BY created_at DESC, rowid DESC LIMIT 1`
	args := []any{threadID, timeToInt64(at)}
	if laterText != "" {
		query = `SELECT id FROM messages WHERE thread_id = ? AND role = 'user' AND created_at >= ? AND trim(text) = ? ORDER BY created_at, rowid LIMIT 1`
		args = append(args, laterText)
	}
	rows, err := s.readQuery(ctx, query, args...)
	if err != nil || len(rows.Values) == 0 {
		return nil, err
	}
	msg, err := s.GetMessage(ctx, asString(rows.Values[0][0]))
	if err != nil {
		return nil, err
	}
	return &msg, nil
}

// EditMessageVersion creates a new branched version of a message in the same
// version_group_id, deactivates previous versions and their downstream subtrees,
// and activates the new edited version.
func (s *Store) EditMessageVersion(ctx context.Context, p protocol.MessageEditParams) (VersionShown, error) {
	if p.ThreadID == "" || p.MessageID == "" {
		return VersionShown{}, fmt.Errorf("%w: threadId and messageId are required", ErrInvalidInput)
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	newID := "msg_" + uuid.NewString()
	newBranchID := "br_" + uuid.NewString()
	var out VersionShown

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT id, role, parent_id, version_group_id, model_id, attachments_json
			FROM messages WHERE id = ? AND thread_id = ?`, p.MessageID, p.ThreadID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		role := asString(rows.Values[0][1])
		var parentID string
		groupID := asString(rows.Values[0][3])
		if groupID == "" {
			groupID = p.MessageID
		}
		modelID := asString(rows.Values[0][4])

		idxRows, err := writer.Query(ctx, `SELECT COALESCE(MAX(version_index), 0) + 1 FROM messages WHERE thread_id = ? AND version_group_id = ?`, p.ThreadID, groupID)
		if err != nil {
			return err
		}
		nextIndex := 1
		if len(idxRows.Values) > 0 {
			nextIndex = asInt(idxRows.Values[0][0])
		}

		parentID, err = linkShownMessagesConn(ctx, writer, p.ThreadID, groupID)
		if err != nil {
			return err
		}

		// Collect all messages in this version group and their descendants so we deactivate them cleanly.
		toDeactivate, err := collectGroupAndDescendantsConn(ctx, writer, p.ThreadID, groupID)
		if err != nil {
			return err
		}

		stmts, err := out.moveCardsConn(ctx, writer, p.ThreadID, groupID, toDeactivate, nil)
		if err != nil {
			return err
		}
		for _, deactivateID := range toDeactivate {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `UPDATE messages SET is_active = 0 WHERE id = ?`,
				Args: []any{deactivateID},
			})
		}

		stmts = append(stmts,
			sqlite.Statement{
				SQL: `INSERT INTO messages (
					id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
					parent_id, edit_of_message_id, version_group_id, version_index, is_active, branch_id,
					model_id, usage_json, created_at, updated_at
				) VALUES (?, ?, '', ?, 'complete', ?, '', NULL, ?, ?, ?, ?, ?, 1, ?, ?, NULL, ?, ?)`,
				Args: []any{
					newID, p.ThreadID, role, p.Text, rows.Values[0][5], parentID, groupID, groupID, nextIndex, newBranchID, modelID, nowNS, nowNS,
				},
			},
			sqlite.Statement{
				SQL:  `UPDATE threads SET last_message_at = ?, updated_at = ? WHERE id = ?`,
				Args: []any{nowNS, nowNS, p.ThreadID},
			},
		)

		_, err = writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return VersionShown{}, err
	}
	out.Message, err = s.GetMessage(ctx, newID)
	return out, err
}

// SwitchMessageVersion activates the specified 1-based version within a message's
// version group, deactivating sibling branches and restoring the chosen branch's
// downstream conversation chain.
func (s *Store) SwitchMessageVersion(ctx context.Context, p protocol.MessageSwitchVersionParams) (VersionShown, error) {
	if p.ThreadID == "" || p.MessageID == "" || p.Version <= 0 {
		return VersionShown{}, fmt.Errorf("%w: threadId, messageId, and positive version are required", ErrInvalidInput)
	}
	var targetID string
	var out VersionShown
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT version_group_id FROM messages WHERE id = ? AND thread_id = ?`, p.MessageID, p.ThreadID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		groupID := asString(rows.Values[0][0])
		if groupID == "" {
			groupID = p.MessageID
		}

		verRows, err := writer.Query(ctx, `SELECT id FROM messages WHERE thread_id = ? AND version_group_id = ? AND version_index = ?`, p.ThreadID, groupID, p.Version)
		if err != nil {
			return err
		}
		if len(verRows.Values) == 0 {
			return ErrNotFound
		}
		targetID = asString(verRows.Values[0][0])

		if _, err := linkShownMessagesConn(ctx, writer, p.ThreadID, groupID); err != nil {
			return err
		}
		toDeactivate, err := collectGroupAndDescendantsConn(ctx, writer, p.ThreadID, groupID)
		if err != nil {
			return err
		}
		toActivate, err := collectActiveChainFromConn(ctx, writer, p.ThreadID, targetID)
		if err != nil {
			return err
		}

		stmts, err := out.moveCardsConn(ctx, writer, p.ThreadID, groupID, toDeactivate, toActivate)
		if err != nil {
			return err
		}
		for _, id := range toDeactivate {
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE messages SET is_active = 0 WHERE id = ?`, Args: []any{id}})
		}
		for _, id := range toActivate {
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE messages SET is_active = 1 WHERE id = ?`, Args: []any{id}})
		}
		_, err = writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return VersionShown{}, err
	}
	out.Message, err = s.GetMessage(ctx, targetID)
	return out, err
}

// linkShownMessagesConn writes down which of the messages that are shown follows
// which. Messages are stored without that, and without it an edit wouldn't
// know what came after the old version. All versions of a message follow the
// same one; it returns the one before groupID.
func linkShownMessagesConn(ctx context.Context, db *sqlite.DB, threadID, groupID string) (before string, err error) {
	rows, err := db.Query(ctx, `SELECT id, version_group_id, parent_id FROM messages
		WHERE thread_id = ? AND is_active = 1 ORDER BY created_at ASC, rowid ASC`, threadID)
	if err != nil {
		return "", err
	}
	var stmts []sqlite.Statement
	type shown struct{ id, group, parent string }
	msgs := make([]shown, 0, len(rows.Values))
	for _, r := range rows.Values {
		msgs = append(msgs, shown{asString(r[0]), asString(r[1]), asString(r[2])})
	}
	// An edited message has the time of its edit, and is where the old one
	// was: before what has it for a parent already.
	known := make(map[string]bool, len(msgs))
	for _, m := range msgs {
		known[m.id] = true
	}
	prev := ""
	for _, m := range msgs {
		if m.parent == "" || !known[m.parent] {
			if m.parent != prev {
				stmts = append(stmts, sqlite.Statement{
					SQL:  `UPDATE messages SET parent_id = ? WHERE thread_id = ? AND (id = ? OR (version_group_id != '' AND version_group_id = ?))`,
					Args: []any{prev, threadID, m.id, m.group},
				})
			}
			m.parent = prev
		}
		if m.group == groupID || m.id == groupID {
			before = m.parent
		}
		prev = m.id
	}
	if len(stmts) > 0 {
		if _, err := db.Transaction(ctx, stmts); err != nil {
			return "", err
		}
	}
	return before, nil
}

func collectGroupAndDescendantsConn(ctx context.Context, db *sqlite.DB, threadID, groupID string) ([]string, error) {
	allRows, err := db.Query(ctx, `SELECT id, parent_id, version_group_id FROM messages WHERE thread_id = ?`, threadID)
	if err != nil {
		return nil, err
	}
	childrenByParent := make(map[string][]string)
	var queue []string
	seen := make(map[string]bool)

	for _, r := range allRows.Values {
		id := asString(r[0])
		parent := asString(r[1])
		gid := asString(r[2])
		if parent != "" {
			childrenByParent[parent] = append(childrenByParent[parent], id)
		}
		if gid == groupID {
			if !seen[id] {
				seen[id] = true
				queue = append(queue, id)
			}
		}
	}

	var result []string
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		result = append(result, curr)
		for _, child := range childrenByParent[curr] {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	return result, nil
}

func collectActiveChainFromConn(ctx context.Context, db *sqlite.DB, threadID, rootID string) ([]string, error) {
	allRows, err := db.Query(ctx, `SELECT id, parent_id, version_group_id, version_index, created_at
		FROM messages WHERE thread_id = ? ORDER BY created_at ASC`, threadID)
	if err != nil {
		return nil, err
	}
	type node struct {
		id           string
		parentID     string
		versionGroup string
		versionIndex int
	}
	children := make(map[string][]node)
	for _, r := range allRows.Values {
		n := node{
			id:           asString(r[0]),
			parentID:     asString(r[1]),
			versionGroup: asString(r[2]),
			versionIndex: asInt(r[3]),
		}
		if n.parentID != "" {
			children[n.parentID] = append(children[n.parentID], n)
		}
	}

	result := []string{rootID}
	queue := []string{rootID}
	seen := map[string]bool{rootID: true}
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		// Group direct children by version_group_id, picking the latest version per group.
		bestByGroup := make(map[string]node)
		var groupOrder []string
		for _, ch := range children[curr] {
			g := ch.versionGroup
			if g == "" {
				g = ch.id
			}
			prev, ok := bestByGroup[g]
			if !ok {
				groupOrder = append(groupOrder, g)
				bestByGroup[g] = ch
			} else if ch.versionIndex >= prev.versionIndex {
				bestByGroup[g] = ch
			}
		}
		for _, g := range groupOrder {
			chosen := bestByGroup[g]
			if !seen[chosen.id] {
				seen[chosen.id] = true
				result = append(result, chosen.id)
				queue = append(queue, chosen.id)
			}
		}
	}
	return result, nil
}

// ListMessages returns the active timeline for a thread (with cursor pagination),
// plus TurnItems, pending/recent RuntimeRequests, QueuedMessages, and HighSeq.
func (s *Store) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if p.ThreadID == "" {
		return protocol.MessageListResult{}, fmt.Errorf("%w: threadId is required", ErrInvalidInput)
	}
	if c := p.BeforeItems; c != nil {
		p.BeforeID, p.Limit, p.SinceSeq, p.PageTurnItems = c.BeforeID, c.Limit, 0, true
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 200
	}

	// A caller's copy from before the messages got their breaks is out of date,
	// though nothing has happened in the thread since.
	if p.SinceSeq > 0 && p.SinceSeq <= s.joined.seq && len(s.missingBreaks(ctx, p.ThreadID)) > 0 {
		p.SinceSeq = 0
	}

	var res protocol.MessageListResult
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		// Read globalMaxSeq BEFORE querying messages/turn items/requests/queue so
		// HighSeq is always a safe lower bound on the payload returned. A concurrent
		// turn commit cannot tag an older payload with the newer turn's HighSeq.
		// (Read-only connections forbid BEGIN under plugins/sqlite's authorizer.)
		var globalMaxSeq int64
		if seqRows, err := reader.Query(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`); err == nil && len(seqRows.Values) > 0 {
			globalMaxSeq = asInt64(seqRows.Values[0][0])
		}

		// Incremental sync fast-path: if the caller already has a snapshot at
		// SinceSeq, the DB hasn't been reset, the thread is not actively running,
		// and no thread-scoped event occurred after SinceSeq, return Unchanged.
		if p.SinceSeq > 0 && p.BeforeID == "" && globalMaxSeq > 0 && p.SinceSeq <= globalMaxSeq {
			thRows, thErr := reader.Query(ctx, `SELECT status, COALESCE(active_run_id, '') FROM threads WHERE id = ?`, p.ThreadID)
			if thErr == nil && len(thRows.Values) > 0 {
				status := asString(thRows.Values[0][0])
				activeRun := strings.TrimSpace(asString(thRows.Values[0][1]))
				if status != string(protocol.ThreadStatusWorking) && activeRun == "" {
					evRows, evErr := reader.Query(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events WHERE thread_id = ?`, p.ThreadID)
					if evErr == nil && len(evRows.Values) > 0 {
						threadMaxSeq := asInt64(evRows.Values[0][0])
						if threadMaxSeq > 0 && threadMaxSeq <= p.SinceSeq {
							hasMore := false
							if moreRows, merr := reader.Query(ctx, `SELECT 1 FROM messages WHERE thread_id = ? AND is_active = 1 LIMIT 1 OFFSET ?`, p.ThreadID, limit); merr == nil && len(moreRows.Values) > 0 {
								hasMore = true
							}
							res = protocol.MessageListResult{
								HasMore:   hasMore,
								HighSeq:   globalMaxSeq,
								Unchanged: true,
							}
							return nil
						}
					}
				}
			}
		}

		var beforeCreated, beforeRow int64
		hasBefore := false
		if p.BeforeID != "" {
			bRows, err := reader.Query(ctx, `SELECT created_at, rowid FROM messages WHERE id = ? AND thread_id = ?`, p.BeforeID, p.ThreadID)
			if err != nil {
				return err
			}
			if len(bRows.Values) > 0 {
				beforeCreated, beforeRow = asInt64(bRows.Values[0][0]), asInt64(bRows.Values[0][1])
				hasBefore = true
			}
		}

		// Query newest N+1 messages, then reverse into chronological ASC order.
		var msgRows sqlite.Rows
		var err error
		if hasBefore {
			msgRows, err = reader.Query(ctx, `SELECT id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
				parent_id, edit_of_message_id, version_group_id, version_index, is_active, branch_id, model_id, usage_json, created_at, updated_at, thoughts_json
				FROM messages
				WHERE thread_id = ? AND is_active = 1 AND (created_at < ? OR (created_at = ? AND rowid < ?))
				ORDER BY created_at DESC, rowid DESC LIMIT ?`, p.ThreadID, beforeCreated, beforeCreated, beforeRow, limit+1)
		} else {
			query := `SELECT id, thread_id, run_id, role, status, text, reasoning, parts_json, attachments_json,
				parent_id, edit_of_message_id, version_group_id, version_index, is_active, branch_id, model_id, usage_json, created_at, updated_at, thoughts_json
				FROM messages WHERE thread_id = ? AND is_active = 1`
			args := []any{p.ThreadID}
			if c := p.BeforeItems; c != nil && c.ThroughID != "" {
				query += ` AND (created_at, rowid) <= (SELECT created_at, rowid FROM messages WHERE thread_id = ? AND id = ?)`
				args = append(args, p.ThreadID, c.ThroughID)
			}
			msgRows, err = reader.Query(ctx, query+` ORDER BY created_at DESC, rowid DESC LIMIT ?`, append(args, limit+1)...)
		}
		if err != nil {
			return err
		}

		hasMore := len(msgRows.Values) > limit
		rawRows := msgRows.Values
		if hasMore {
			rawRows = rawRows[:limit]
		}

		messages := make([]protocol.Message, len(rawRows))
		for i := range rawRows {
			// Reverse into chronological order.
			r := rawRows[len(rawRows)-1-i]
			m, groupID := scanMessage(r)
			if err := hydrateMessageVersionsConn(ctx, reader, &m, groupID); err != nil {
				return err
			}
			messages[i] = m
		}
		if err := markCutOff(ctx, reader, messages); err != nil {
			return err
		}

		var activeRunID string
		if !hasBefore {
			if thRows, thErr := reader.Query(ctx, `SELECT COALESCE(active_run_id, '') FROM threads WHERE id = ?`, p.ThreadID); thErr == nil && len(thRows.Values) > 0 {
				activeRunID = strings.TrimSpace(asString(thRows.Values[0][0]))
			}
		}

		var turnItems []protocol.TurnItem
		if p.AllTurnItems && !p.PageTurnItems {
			turnItems, err = listTurnItemsConn(ctx, reader, p.ThreadID, "")
		} else {
			turnItems, err = listTurnItemsForPageConn(ctx, reader, p.ThreadID, messages, hasBefore, beforeCreated, beforeRow, hasMore, activeRunID, p)
		}
		if err != nil {
			return err
		}
		if turnItems, err = shownTurnItemsConn(ctx, reader, p.ThreadID, turnItems); err != nil {
			return err
		}
		var lastRun *protocol.Run
		if !hasBefore {
			rows, err := reader.Query(ctx, `SELECT `+runColumns+` FROM runs WHERE thread_id = ? AND completed_at IS NOT NULL ORDER BY ordinal DESC LIMIT 1`, p.ThreadID)
			if err != nil {
				return err
			}
			if len(rows.Values) > 0 {
				run := scanRun(rows.Values[0])
				lastRun = &run
			}
		}
		requests, err := listRuntimeRequestsConn(ctx, reader, protocol.RequestListParams{ThreadID: p.ThreadID})
		if err != nil {
			return err
		}
		queue, err := listQueuedMessagesConn(ctx, reader, p.ThreadID)
		if err != nil {
			return err
		}
		s.markHeld(queue)
		replyActions, err := listActiveReplyActionsConn(ctx, reader, p.ThreadID)
		if err != nil {
			return err
		}
		attachReplyActions(messages, replyActions)

		res = protocol.MessageListResult{
			Messages:     messages,
			TurnItems:    turnItems,
			Requests:     requests,
			Queue:        queue,
			ReplyActions: replyActions,
			ActiveRunID:  activeRunID,
			HasMore:      hasMore,
			HighSeq:      globalMaxSeq,
			LastRun:      lastRun,
		}
		if p.PageTurnItems {
			return pageTurnItems(ctx, reader, &res, p)
		}
		return nil
	})
	if err == nil && p.BeforeItems == nil {
		s.separateBlocks(ctx, p.ThreadID, res.Messages)
	}
	return res, err
}

func scanMessage(r []any) (protocol.Message, string) {
	msg := protocol.Message{
		ID:              asString(r[0]),
		ThreadID:        asString(r[1]),
		RunID:           asString(r[2]),
		Role:            protocol.MessageRole(asString(r[3])),
		Status:          asString(r[4]),
		Text:            asString(r[5]),
		Reasoning:       asString(r[6]),
		ParentMessageID: asString(r[9]),
		EditOfMessageID: asString(r[10]),
		ActiveVersion:   asInt(r[12]),
		BranchID:        asString(r[14]),
		ModelID:         asString(r[15]),
		CreatedAt:       asTime(r[17]),
		UpdatedAt:       asTime(r[18]),
	}
	if p := asString(r[7]); p != "" {
		_ = unmarshalJSONString(p, &msg.Parts)
	}
	if a := asString(r[8]); a != "" {
		_ = unmarshalJSONString(a, &msg.Attachments)
	}
	if u := asString(r[16]); u != "" {
		var tu protocol.TokenUsage
		if unmarshalJSONString(u, &tu) == nil {
			msg.Usage = &tu
		}
	}
	if t := asString(r[19]); t != "" {
		_ = unmarshalJSONString(t, &msg.Thoughts)
	}
	groupID := asString(r[11])
	if groupID == "" {
		groupID = msg.ID
	}
	return msg, groupID
}

func hydrateMessageVersionsConn(ctx context.Context, db *sqlite.DB, msg *protocol.Message, groupID string) error {
	rows, err := db.Query(ctx, `SELECT id, version_index, text, parts_json, created_at
		FROM messages WHERE thread_id = ? AND version_group_id = ? ORDER BY version_index ASC`, msg.ThreadID, groupID)
	if err != nil {
		return err
	}
	msg.VersionCount = len(rows.Values)
	if len(rows.Values) <= 1 {
		if msg.VersionCount == 0 {
			msg.VersionCount = 1
		}
		return nil
	}
	versions := make([]protocol.MessageVersion, 0, len(rows.Values))
	for _, r := range rows.Values {
		mv := protocol.MessageVersion{
			VersionID: asString(r[0]),
			Index:     asInt(r[1]),
			Text:      asString(r[2]),
			CreatedAt: asTime(r[4]),
		}
		if p := asString(r[3]); p != "" {
			_ = unmarshalJSONString(p, &mv.Parts)
		}
		versions = append(versions, mv)
	}
	msg.Versions = versions
	return nil
}

// --- Turn Items ---

// UpsertTurnItem inserts or updates a render-only tool/command/edit activity item.
func (s *Store) UpsertTurnItem(ctx context.Context, item protocol.TurnItem, with ...sqlite.Statement) (protocol.TurnItem, error) {
	return s.UpsertToolCall(ctx, item, "", with...)
}

// UpsertToolCall is UpsertTurnItem for a call with its arguments, as JSON. ""
// leaves those that are stored. The transaction has the statements in with too.
func (s *Store) UpsertToolCall(ctx context.Context, item protocol.TurnItem, input string, with ...sqlite.Statement) (protocol.TurnItem, error) {
	if item.ThreadID == "" || item.Kind == "" {
		return protocol.TurnItem{}, fmt.Errorf("%w: threadId and kind are required", ErrInvalidInput)
	}
	now := nowUTC()
	if item.ID == "" {
		item.ID = "ti_" + uuid.NewString()
	}
	if item.Phase == "" {
		item.Phase = protocol.TurnPhaseForming
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	item.UpdatedAt = now

	stmt, err := TurnItemProjection(item)
	if err != nil {
		return protocol.TurnItem{}, err
	}
	stmts := append([]sqlite.Statement{stmt}, with...)
	if input != "" {
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE turn_items SET input_json = ? WHERE id = ?`, Args: []any{input, item.ID}})
	}
	_, err = s.WriteTx(ctx, stmts)
	return item, err
}

// TurnItemProjection persists a fully initialized item in a larger transaction.
func TurnItemProjection(item protocol.TurnItem) (sqlite.Statement, error) {
	touchedJSON, err := marshalOptionalJSON(item.TouchedPaths)
	if err != nil {
		return sqlite.Statement{}, err
	}
	var metaJSON any
	if len(item.Meta) > 0 && string(item.Meta) != "null" {
		metaJSON = string(item.Meta)
	}

	var textAt, thoughtAt any
	if item.Place != nil {
		textAt, thoughtAt = item.Place.Text, item.Place.Thought
	}

	return sqlite.Statement{
		SQL: `INSERT INTO turn_items (
				id, thread_id, run_id, message_id, ordinal, kind, phase, tool_call_id, tool_name,
				title, input_summary, output_preview, touched_paths_json, sub_thread_id, exit_code,
				duration_ms, error, journal_offset, journal_length, meta_json, created_at, updated_at,
				text_at, thought_at, parent_item_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				message_id = excluded.message_id,
				ordinal = excluded.ordinal,
				phase = excluded.phase,
				tool_call_id = excluded.tool_call_id,
				tool_name = excluded.tool_name,
				title = excluded.title,
				input_summary = excluded.input_summary,
				output_preview = excluded.output_preview,
				touched_paths_json = excluded.touched_paths_json,
				sub_thread_id = excluded.sub_thread_id,
				exit_code = excluded.exit_code,
				duration_ms = excluded.duration_ms,
				error = excluded.error,
				journal_offset = excluded.journal_offset,
				journal_length = excluded.journal_length,
				meta_json = excluded.meta_json,
				updated_at = excluded.updated_at,
				text_at = excluded.text_at,
				thought_at = excluded.thought_at,
				parent_item_id = excluded.parent_item_id`,
		Args: []any{
			item.ID, item.ThreadID, item.RunID, item.MessageID, item.Ordinal, string(item.Kind), string(item.Phase),
			item.ToolCallID, item.ToolName, item.Title, item.InputSummary, item.OutputPreview, touchedJSON,
			item.SubThreadID, nullInt(item.ExitCode), item.DurationMs, item.Error, item.JournalOffset, item.JournalLength,
			metaJSON, timeToInt64(item.CreatedAt), timeToInt64(item.UpdatedAt),
			textAt, thoughtAt, item.ParentID,
		},
	}, nil
}

// GetTurnItem retrieves a TurnItem by ID.
func (s *Store) GetTurnItem(ctx context.Context, id string) (protocol.TurnItem, error) {
	rows, err := s.readQuery(ctx, `SELECT id, thread_id, run_id, message_id, ordinal, kind, phase, tool_call_id, tool_name,
		title, input_summary, output_preview, touched_paths_json, sub_thread_id, exit_code, duration_ms, error,
		journal_offset, journal_length, meta_json, created_at, updated_at, text_at, thought_at, parent_item_id
		FROM turn_items WHERE id = ?`, id)
	if err != nil {
		return protocol.TurnItem{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.TurnItem{}, ErrNotFound
	}
	return scanTurnItem(rows.Values[0]), nil
}

// ListTurnItems lists TurnItems for a thread (and optional runID) ordered by ordinal ASC.
func (s *Store) ListTurnItems(ctx context.Context, threadID, runID string) ([]protocol.TurnItem, error) {
	var out []protocol.TurnItem
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		out, err = listTurnItemsConn(ctx, reader, threadID, runID)
		return err
	})
	return out, err
}

const turnItemSelectCols = `id, thread_id, run_id, message_id, ordinal, kind, phase, tool_call_id, tool_name,
	title, input_summary, output_preview, touched_paths_json, sub_thread_id, exit_code, duration_ms, error,
	journal_offset, journal_length, meta_json, created_at, updated_at, text_at, thought_at, parent_item_id`

func listTurnItemsConn(ctx context.Context, db *sqlite.DB, threadID, runID string) ([]protocol.TurnItem, error) {
	var rows sqlite.Rows
	var err error
	if runID != "" {
		rows, err = db.Query(ctx, `SELECT `+turnItemSelectCols+`
			FROM turn_items WHERE thread_id = ? AND run_id = ? ORDER BY ordinal ASC, created_at ASC`, threadID, runID)
	} else {
		rows, err = db.Query(ctx, `SELECT `+turnItemSelectCols+`
			FROM turn_items WHERE thread_id = ? ORDER BY created_at ASC, ordinal ASC`, threadID)
	}
	if err != nil {
		return nil, err
	}
	out := make([]protocol.TurnItem, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanTurnItem(r))
	}
	return out, nil
}

const turnItemQueryChunkSize = 400

// listTurnItemsForPageConn scopes turn_items to the messages and runs in the
// returned page (plus the active run and live/forming items on the latest page,
// and unlinked items whose timestamp falls within the page's time window).
func listTurnItemsForPageConn(
	ctx context.Context,
	db *sqlite.DB,
	threadID string,
	messages []protocol.Message,
	hasBefore bool,
	beforeCreated, beforeRow int64,
	hasMore bool,
	activeRunID string,
	p protocol.MessageListParams,
) ([]protocol.TurnItem, error) {
	paged := p.PageTurnItems
	cols := turnItemSelectCols
	if paged {
		cols = turnItemHeaderCols
	}
	if len(messages) == 0 {
		if hasBefore {
			return []protocol.TurnItem{}, nil
		}
		if !paged {
			return listTurnItemsConn(ctx, db, threadID, "")
		}
		rows, err := db.Query(ctx, `SELECT `+cols+` FROM turn_items WHERE thread_id = ? ORDER BY created_at, ordinal, id`, threadID)
		if err != nil {
			return nil, err
		}
		items := make([]protocol.TurnItem, len(rows.Values))
		for i, row := range rows.Values {
			items[i] = scanTurnItem(row)
		}
		return items, nil
	}

	msgIDs := make([]string, 0, len(messages))
	msgSeen := make(map[string]struct{}, len(messages))
	runIDs := make([]string, 0, len(messages)+1)
	runSeen := make(map[string]struct{}, len(messages)+1)
	var oldestCreated int64
	for i, m := range messages {
		ts := timeToInt64(m.CreatedAt)
		if i == 0 || ts < oldestCreated {
			oldestCreated = ts
		}
		if m.ID != "" {
			if _, ok := msgSeen[m.ID]; !ok {
				msgSeen[m.ID] = struct{}{}
				msgIDs = append(msgIDs, m.ID)
			}
		}
		if m.RunID != "" {
			if _, ok := runSeen[m.RunID]; !ok {
				runSeen[m.RunID] = struct{}{}
				runIDs = append(runIDs, m.RunID)
			}
		}
	}

	seen := make(map[string]struct{})
	out := make([]protocol.TurnItem, 0)
	appendRows := func(rows sqlite.Rows) {
		for _, r := range rows.Values {
			it := scanTurnItem(r)
			if _, ok := seen[it.ID]; ok {
				continue
			}
			seen[it.ID] = struct{}{}
			out = append(out, it)
		}
	}

	queryInChunks := func(extraWhere, col string, ids []string) error {
		for chunk := range slices.Chunk(ids, turnItemQueryChunkSize) {
			placeholders := strings.Repeat("?,", len(chunk))
			placeholders = placeholders[:len(placeholders)-1]
			args := make([]any, 0, len(chunk)+1)
			args = append(args, threadID)
			for _, id := range chunk {
				args = append(args, id)
			}
			rows, err := db.Query(ctx, `SELECT `+cols+`
				FROM turn_items WHERE thread_id = ? `+extraWhere+`AND `+col+` IN (`+placeholders+`)`, args...)
			if err != nil {
				return err
			}
			appendRows(rows)
		}
		return nil
	}

	// Give message_id links precedence so a split run across multiple assistant
	// messages does not pull older messages' tool items onto a newer page.
	if err := queryInChunks("", "message_id", msgIDs); err != nil {
		return nil, err
	}
	// A call without a message belongs to the newest page mentioning its
	// run. Otherwise it can be hidden (and counted) on both sides of a cut.
	if paged && hasBefore && len(runIDs) > 0 {
		newer, err := db.Query(ctx, `SELECT DISTINCT run_id FROM messages
			WHERE thread_id = ? AND is_active = 1 AND (created_at, rowid) >= (?, ?)`, threadID, beforeCreated, beforeRow)
		if err != nil {
			return nil, err
		}
		runIDs = slices.DeleteFunc(runIDs, skipUnlinked(p, newer))
	}
	if err := queryInChunks("AND message_id = '' ", "run_id", runIDs); err != nil {
		return nil, err
	}

	if !hasBefore {
		if activeRunID != "" {
			scope := ""
			if paged {
				scope = " AND message_id = ''"
			}
			activeRows, err := db.Query(ctx, `SELECT `+cols+`
				FROM turn_items WHERE thread_id = ? AND run_id = ?`+scope, threadID, activeRunID)
			if err != nil {
				return nil, err
			}
			appendRows(activeRows)
		}
		liveRows, err := db.Query(ctx, `SELECT `+cols+`
			FROM turn_items WHERE thread_id = ? AND phase IN ('forming', 'running')`, threadID)
		if err != nil {
			return nil, err
		}
		appendRows(liveRows)
	}

	unlinkedSQL := `SELECT ` + cols + `
		FROM turn_items
		WHERE thread_id = ?
		  AND message_id = ''
		  AND (run_id = '' OR NOT EXISTS (
			SELECT 1 FROM messages m
			WHERE m.thread_id = turn_items.thread_id AND m.run_id = turn_items.run_id
		  ))`
	unlinkedArgs := []any{threadID}
	switch {
	case !hasBefore && hasMore:
		unlinkedSQL += ` AND created_at >= ?`
		unlinkedArgs = append(unlinkedArgs, oldestCreated)
	case hasBefore && hasMore:
		unlinkedSQL += ` AND created_at >= ? AND created_at < ?`
		unlinkedArgs = append(unlinkedArgs, oldestCreated, beforeCreated)
	case hasBefore && !hasMore:
		unlinkedSQL += ` AND created_at < ?`
		unlinkedArgs = append(unlinkedArgs, beforeCreated)
	}
	unlinkedRows, err := db.Query(ctx, unlinkedSQL, unlinkedArgs...)
	if err != nil {
		return nil, err
	}
	appendRows(unlinkedRows)

	slices.SortFunc(out, protocol.CompareTurnItems)
	return out, nil
}

// shownTurnItemsConn leaves out the steps of answers that belong to a version
// of a message that isn't shown.
func shownTurnItemsConn(ctx context.Context, db *sqlite.DB, threadID string, items []protocol.TurnItem) ([]protocol.TurnItem, error) {
	if len(items) == 0 {
		return items, nil
	}
	rows, err := db.Query(ctx, `SELECT id, run_id, is_active FROM messages WHERE thread_id = ?`, threadID)
	if err != nil {
		return nil, err
	}
	hiddenMsg, shownRun, anyRun := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, r := range rows.Values {
		id, run, active := asString(r[0]), asString(r[1]), asBool(r[2])
		hiddenMsg[id] = !active
		if run != "" {
			anyRun[run] = true
			shownRun[run] = shownRun[run] || active
		}
	}
	return slices.DeleteFunc(items, func(it protocol.TurnItem) bool {
		if it.MessageID != "" && hiddenMsg[it.MessageID] {
			return true
		}
		return anyRun[it.RunID] && !shownRun[it.RunID]
	}), nil
}

func scanTurnItem(r []any) protocol.TurnItem {
	ti := protocol.TurnItem{
		ID:            asString(r[0]),
		ThreadID:      asString(r[1]),
		RunID:         asString(r[2]),
		MessageID:     asString(r[3]),
		Ordinal:       asInt(r[4]),
		Kind:          protocol.TurnItemKind(asString(r[5])),
		Phase:         protocol.TurnItemPhase(asString(r[6])),
		ToolCallID:    asString(r[7]),
		ToolName:      asString(r[8]),
		Title:         asString(r[9]),
		InputSummary:  asString(r[10]),
		OutputPreview: asString(r[11]),
		SubThreadID:   asString(r[13]),
		ExitCode:      asIntPtr(r[14]),
		DurationMs:    asInt64(r[15]),
		Error:         asString(r[16]),
		JournalOffset: asInt64(r[17]),
		JournalLength: asInt64(r[18]),
		CreatedAt:     asTime(r[20]),
		UpdatedAt:     asTime(r[21]),
	}
	if tp := asString(r[12]); tp != "" {
		_ = unmarshalJSONString(tp, &ti.TouchedPaths)
	}
	if m := asString(r[19]); m != "" {
		ti.Meta = json.RawMessage(m)
	}
	if at := asIntPtr(r[22]); at != nil {
		ti.Place = &protocol.Place{Text: *at, Thought: asInt(r[23])}
	}
	ti.ParentID = asString(r[24])
	return ti
}

// --- Runtime Requests (Takeover Prompts) ---

// CreateRuntimeRequest records a pending clarify/permission/env_request takeover card.
func (s *Store) CreateRuntimeRequest(ctx context.Context, req protocol.RuntimeRequest) (protocol.RuntimeRequest, error) {
	return s.CreateRuntimeRequestAs(ctx, req, AnswerNone)
}

// CreateRuntimeRequestAs is CreateRuntimeRequest with the first state of the
// card's answer.
func (s *Store) CreateRuntimeRequestAs(ctx context.Context, req protocol.RuntimeRequest, answer AnswerState) (protocol.RuntimeRequest, error) {
	if req.ThreadID == "" || req.Kind == "" {
		return protocol.RuntimeRequest{}, fmt.Errorf("%w: threadId and kind are required", ErrInvalidInput)
	}
	if req.ID == "" {
		req.ID = "req_" + uuid.NewString()
	}
	if req.Status == "" {
		req.Status = protocol.RequestStatusPending
	}
	if req.CreatedAt.IsZero() {
		req.CreatedAt = nowUTC()
	}
	qJSON, err := marshalOptionalJSON(req.Questions)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	envJSON, err := marshalOptionalJSON(req.EnvFields)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	resJSON, err := marshalOptionalJSON(req.Resolution)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	filesJSON, err := marshalOptionalJSON(req.Files)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}

	_, err = s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO runtime_requests (
				id, thread_id, run_id, tool_call_id, kind, status, title, description,
				tool_name, command, target_path, env_file, questions_json, env_fields_json, resolution_json,
				created_at, resolved_at, answer_state, reason, once_only, raw_input, files_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			Args: []any{
				req.ID, req.ThreadID, req.RunID, req.ToolCallID, string(req.Kind), string(req.Status),
				req.Title, req.Description, req.ToolName, req.Command, req.TargetPath, req.EnvFile,
				qJSON, envJSON, resJSON, timeToInt64(req.CreatedAt), nullTime(req.ResolvedAt), string(answer), req.Reason, boolToInt(req.OnceOnly), boolToInt(req.RawInput), filesJSON,
			},
		},
		{
			SQL:  `UPDATE threads SET needs_attention = 1, status = ?, updated_at = ? WHERE id = ?`,
			Args: []any{string(protocol.ThreadStatusWaiting), timeToInt64(req.CreatedAt), req.ThreadID},
		},
	})
	return req, err
}

// GetRuntimeRequest returns a single runtime request by ID.
func (s *Store) GetRuntimeRequest(ctx context.Context, id string) (protocol.RuntimeRequest, error) {
	rows, err := s.readQuery(ctx, `SELECT `+requestColumns+` FROM runtime_requests WHERE id = ?`, id)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.RuntimeRequest{}, ErrNotFound
	}
	return scanRuntimeRequest(rows.Values[0]), nil
}

// ListRuntimeRequests lists runtime requests optionally filtered by threadId and status.
func (s *Store) ListRuntimeRequests(ctx context.Context, p protocol.RequestListParams) ([]protocol.RuntimeRequest, error) {
	var out []protocol.RuntimeRequest
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		out, err = listRuntimeRequestsConn(ctx, reader, p)
		return err
	})
	return out, err
}

func listRuntimeRequestsConn(ctx context.Context, db *sqlite.DB, p protocol.RequestListParams) ([]protocol.RuntimeRequest, error) {
	var where []string
	var args []any
	if p.ThreadID != "" {
		where = append(where, "thread_id = ?")
		args = append(args, p.ThreadID)
	}
	if p.Status != "" {
		where = append(where, "status = ?")
		args = append(args, string(p.Status))
	}
	query := `SELECT ` + requestColumns + ` FROM runtime_requests`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at ASC"

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.RuntimeRequest, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanRuntimeRequest(r))
	}
	return out, nil
}

// ResolveRuntimeRequest records a user resolution for a pending request.
func (s *Store) ResolveRuntimeRequest(ctx context.Context, p protocol.RequestResolveParams) (protocol.RuntimeRequest, error) {
	if p.ID == "" {
		return protocol.RuntimeRequest{}, fmt.Errorf("%w: request id is required", ErrInvalidInput)
	}
	resJSON, err := marshalOptionalJSON(&p.Resolution)
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	now := nowUTC()
	nowNS := timeToInt64(now)
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE runtime_requests SET status = ?, resolution_json = ?, resolved_at = ? WHERE id = ?`,
			Args: []any{string(protocol.RequestStatusResolved), resJSON, nowNS, p.ID},
		},
	})
	if err != nil {
		return protocol.RuntimeRequest{}, err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return protocol.RuntimeRequest{}, ErrNotFound
	}
	return s.GetRuntimeRequest(ctx, p.ID)
}

// NoteAccessGiven notes that the agent took the access that was picked with its plan.
func (s *Store) NoteAccessGiven(ctx context.Context, requestID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE runtime_requests SET resolution_json = json_set(resolution_json, '$.accessGiven', json('true')) WHERE id = ?`, Args: []any{requestID},
	}})
	return err
}

// DismissRuntimeRequest marks a runtime request dismissed by Nova itself: the
// agent isn't told.
func (s *Store) DismissRuntimeRequest(ctx context.Context, id string) error {
	return s.DismissRuntimeRequestAs(ctx, id, AnswerNone)
}

// DismissRuntimeRequestAs marks a pending runtime request dismissed, and says how the
// agent is to hear of it, as AnswerProjection does. One that the user has answered
// meanwhile keeps the answer: ErrNotFound.
func (s *Store) DismissRuntimeRequestAs(ctx context.Context, id string, answer AnswerState) error {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		SetAsideAnswer(id),
		{SQL: `UPDATE runtime_requests SET status = ?, resolution_json = NULL, resolved_at = ?, answer_state = ` + answerStateValue + ` WHERE id = ? AND status = 'pending'`, Args: []any{string(protocol.RequestStatusDismissed), nowNS, string(answer), string(answer), id}},
	})
	if err != nil {
		return err
	}
	if len(results) < 2 || results[1].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// WithdrawRuntimeRequest dismisses a request that nobody has answered yet, and
// ends its thread's wait if it was the last one. It reports false, and changes
// nothing, if the request was answered first.
func (s *Store) WithdrawRuntimeRequest(ctx context.Context, id, threadID string) (bool, error) {
	nowNS := timeToInt64(nowUTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE runtime_requests SET status = 'dismissed', resolved_at = ? WHERE id = ? AND status = 'pending'`, Args: []any{nowNS, id}},
		{
			SQL: `UPDATE threads SET needs_attention = 0, updated_at = ?,
				status = CASE WHEN status != 'waiting' THEN status WHEN active_run_id != '' THEN 'working' ELSE 'idle' END
				WHERE id = ? AND needs_attention = 1 AND NOT EXISTS (SELECT 1 FROM runtime_requests WHERE thread_id = ? AND status = 'pending')
				AND EXISTS (SELECT 1 FROM runtime_requests WHERE id = ? AND status = 'dismissed' AND resolved_at = ?)`,
			Args: []any{nowNS, threadID, threadID, id, nowNS},
		},
	})
	if err != nil {
		return false, err
	}
	return len(results) > 0 && results[0].Changes > 0, nil
}

// SetRequestResolution changes what is kept of an answer, which stays answered.
func (s *Store) SetRequestResolution(ctx context.Context, id string, res protocol.RuntimeRequestResolution) error {
	raw, err := marshalOptionalJSON(&res)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE runtime_requests SET resolution_json = ? WHERE id = ?`, Args: []any{raw, id}}})
	return err
}

func scanRuntimeRequest(r []any) protocol.RuntimeRequest {
	req := protocol.RuntimeRequest{
		ID:          asString(r[0]),
		ThreadID:    asString(r[1]),
		RunID:       asString(r[2]),
		ToolCallID:  asString(r[3]),
		Kind:        protocol.RuntimeRequestKind(asString(r[4])),
		Status:      protocol.RuntimeRequestStatus(asString(r[5])),
		Title:       asString(r[6]),
		Description: asString(r[7]),
		ToolName:    asString(r[8]),
		Command:     asString(r[9]),
		TargetPath:  asString(r[10]),
		EnvFile:     asString(r[11]),
		CreatedAt:   asTime(r[15]),
		ResolvedAt:  asTimePtr(r[16]),
		Reason:      asString(r[17]),
		OnceOnly:    asBool(r[18]),
		RawInput:    asBool(r[19]),
		ProviderID:  asString(r[21]),
	}
	if q := asString(r[12]); q != "" {
		_ = unmarshalJSONString(q, &req.Questions)
	}
	if ef := asString(r[13]); ef != "" {
		_ = unmarshalJSONString(ef, &req.EnvFields)
	}
	if req.Status == protocol.RequestStatusPending {
		req.ResolvedAt = nil // It is of a withdrawn answer.
	} else if res := asString(r[14]); res != "" {
		var rr protocol.RuntimeRequestResolution
		if unmarshalJSONString(res, &rr) == nil {
			req.Resolution = &rr
		}
	}
	// Nobody decides on an answered one any more, and a thread can have many.
	if f := asString(r[20]); f != "" && req.Status == protocol.RequestStatusPending {
		_ = unmarshalJSONString(f, &req.Files)
	}
	return req
}

// --- Queued Messages ---

// EnqueueMessage appends a follow-up message to a thread's queue. Enqueueing
// an ID that is already queued is a no-op.
func (s *Store) EnqueueMessage(ctx context.Context, qm protocol.QueuedMessage) (protocol.QueuedMessage, error) {
	return s.enqueueMessage(ctx, qm, "")
}

// EnqueueMessageForRun is EnqueueMessage, but only while runID is still the
// thread's active run; otherwise it returns ErrConflict. Turn settlement
// clears the active run before it dequeues, so a retry gated this way can't
// re-add an item that settlement already consumed.
func (s *Store) EnqueueMessageForRun(ctx context.Context, qm protocol.QueuedMessage, runID string) (protocol.QueuedMessage, error) {
	if runID == "" {
		return protocol.QueuedMessage{}, fmt.Errorf("%w: runId is required", ErrInvalidInput)
	}
	return s.enqueueMessage(ctx, qm, runID)
}

func (s *Store) enqueueMessage(ctx context.Context, qm protocol.QueuedMessage, requireActiveRunID string) (protocol.QueuedMessage, error) {
	if qm.ThreadID == "" {
		return protocol.QueuedMessage{}, fmt.Errorf("%w: threadId is required", ErrInvalidInput)
	}
	if strings.TrimSpace(qm.Text) == "" && len(qm.Attachments) == 0 {
		return protocol.QueuedMessage{}, fmt.Errorf("%w: text or attachment is required", ErrInvalidInput)
	}
	if qm.ID == "" {
		qm.ID = "qm_" + uuid.NewString()
	}
	if qm.Mode == "" {
		qm.Mode = "queue"
	}
	if qm.CreatedAt.IsZero() {
		qm.CreatedAt = nowUTC()
	}
	attJSON, err := marshalOptionalJSON(qm.Attachments)
	if err != nil {
		return protocol.QueuedMessage{}, err
	}

	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		if requireActiveRunID != "" {
			rows, err := writer.Query(ctx, `SELECT active_run_id FROM threads WHERE id = ?`, qm.ThreadID)
			if err != nil {
				return err
			}
			if len(rows.Values) == 0 || asString(rows.Values[0][0]) != requireActiveRunID {
				return fmt.Errorf("%w: run %s is no longer active", ErrConflict, requireActiveRunID)
			}
		}
		rows, err := writer.Query(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM queued_messages WHERE thread_id = ?`, qm.ThreadID)
		if err != nil {
			return err
		}
		if len(rows.Values) > 0 {
			qm.Position = asInt(rows.Values[0][0])
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				// ON CONFLICT(id) DO NOTHING: callers with a deterministic ID can retry
				// without double-queueing while still surfacing FK/constraint errors.
				SQL:  `INSERT INTO queued_messages (id, thread_id, text, attachments_json, mode, position, created_at, started_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
				Args: []any{qm.ID, qm.ThreadID, qm.Text, attJSON, qm.Mode, qm.Position, timeToInt64(qm.CreatedAt), string(qm.StartedBy)},
			},
		})
		return err
	})
	return qm, err
}

// ListQueuedMessages lists queued messages for a thread ordered by position ASC.
func (s *Store) ListQueuedMessages(ctx context.Context, threadID string) ([]protocol.QueuedMessage, error) {
	var out []protocol.QueuedMessage
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		out, err = listQueuedMessagesConn(ctx, reader, threadID)
		return err
	})
	s.markHeld(out)
	return out, err
}

func listQueuedMessagesConn(ctx context.Context, db *sqlite.DB, threadID string) ([]protocol.QueuedMessage, error) {
	rows, err := db.Query(ctx, `SELECT `+queuedMessageColumns+`
		FROM queued_messages WHERE thread_id = ? ORDER BY position ASC, created_at ASC`, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.QueuedMessage, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, queuedMessageOf(r))
	}
	return out, nil
}

const queuedMessageColumns = `id, thread_id, text, attachments_json, mode, position, created_at, settings_json, started_by, edit_id, edit_due`

func queuedMessageOf(r []any) protocol.QueuedMessage {
	qm := protocol.QueuedMessage{
		ID:        asString(r[0]),
		ThreadID:  asString(r[1]),
		Text:      asString(r[2]),
		Mode:      asString(r[4]),
		Position:  asInt(r[5]),
		CreatedAt: asTime(r[6]),
		StartedBy: protocol.RunStarter(asString(r[8])),
		EditID:    asString(r[9]),
		EditDue:   asInt(r[10]) != 0,
	}
	if a := asString(r[3]); a != "" {
		_ = unmarshalJSONString(a, &qm.Attachments)
	}
	if own := asString(r[7]); own != "" {
		_ = unmarshalJSONString(own, &qm.Settings)
	}
	return qm
}

// DequeueNextMessage atomically pops and returns the earliest queued message for a thread.
func (s *Store) DequeueNextMessage(ctx context.Context, threadID string) (*protocol.QueuedMessage, error) {
	var popped *protocol.QueuedMessage
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT `+queuedMessageColumns+`
			FROM queued_messages WHERE thread_id = ? ORDER BY position ASC, created_at ASC LIMIT 1`, threadID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return nil
		}
		qm := queuedMessageOf(rows.Values[0])
		if _, err := writer.Transaction(ctx, []sqlite.Statement{
			{SQL: `DELETE FROM queued_messages WHERE id = ?`, Args: []any{qm.ID}},
		}); err != nil {
			return err
		}
		popped = &qm
		return nil
	})
	return popped, err
}

// DeleteQueuedMessage removes a specific queued message.
func (s *Store) DeleteQueuedMessage(ctx context.Context, threadID, itemID string) error {
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM queued_messages WHERE id = ? AND thread_id = ?`, Args: []any{itemID, threadID}},
	})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

// PromoteQueuedMessage moves a queued item to position 0 (front of queue).
func (s *Store) PromoteQueuedMessage(ctx context.Context, threadID, itemID string) error {
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT id FROM queued_messages WHERE thread_id = ? ORDER BY position ASC, created_at ASC`, threadID)
		if err != nil {
			return err
		}
		found := false
		rest := make([]string, 0, len(rows.Values))
		for _, r := range rows.Values {
			id := asString(r[0])
			if id == itemID {
				found = true
				continue
			}
			rest = append(rest, id)
		}
		if !found {
			return ErrNotFound
		}
		ordered := append([]string{itemID}, rest...)
		stmts := make([]sqlite.Statement, 0, len(ordered))
		for idx, id := range ordered {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `UPDATE queued_messages SET position = ? WHERE id = ?`,
				Args: []any{idx, id},
			})
		}
		_, err = writer.Transaction(ctx, stmts)
		return err
	})
}

// --- Checkpoints & Turn Diffs ---

// CreateCheckpoint persists a workspace snapshot checkpoint for a thread turn.
func (s *Store) CreateCheckpoint(ctx context.Context, cp protocol.Checkpoint) (protocol.Checkpoint, error) {
	cp, stmt, err := checkpointRow(cp)
	if err != nil {
		return protocol.Checkpoint{}, err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{stmt})
	return cp, err
}

// StoreTurnCheckpoint stores the checkpoint of a turn, what the turn changed, and that
// the job for it is done. A restart in between would do the job again, by then maybe
// with later changes.
func (s *Store) StoreTurnCheckpoint(ctx context.Context, cp protocol.Checkpoint, td protocol.TurnDiff, job int64) (protocol.Checkpoint, error) {
	cp, stmt, err := checkpointRow(cp)
	if err != nil {
		return protocol.Checkpoint{}, err
	}
	td.CheckpointID = cp.ID
	_, diff, err := turnDiffRow(cp.ThreadID, td)
	if err != nil {
		return protocol.Checkpoint{}, err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{stmt, diff, finishedEffect(job, OutboxStatusCompleted)})
	return cp, err
}

func checkpointRow(cp protocol.Checkpoint) (protocol.Checkpoint, sqlite.Statement, error) {
	if cp.ThreadID == "" || cp.TreeSHA == "" {
		return cp, sqlite.Statement{}, fmt.Errorf("%w: threadId and treeSha are required", ErrInvalidInput)
	}
	if cp.ID == "" {
		cp.ID = "cp_" + uuid.NewString()
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = nowUTC()
	}
	statsJSON, err := marshalOptionalJSON(cp.Stats)
	return cp, sqlite.Statement{
		SQL: `INSERT INTO checkpoints (id, thread_id, run_id, turn_index, tree_sha, base_sha, store_path, stats_json, created_at)
		      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		Args: []any{cp.ID, cp.ThreadID, cp.RunID, cp.TurnIndex, cp.TreeSHA, cp.BaseSHA, cp.StorePath, statsJSON, timeToInt64(cp.CreatedAt)},
	}, err
}

// GetCheckpoint fetches a checkpoint by ID.
func (s *Store) GetCheckpoint(ctx context.Context, id string) (protocol.Checkpoint, error) {
	rows, err := s.readQuery(ctx, `SELECT id, thread_id, run_id, turn_index, tree_sha, base_sha, store_path, stats_json, created_at
		FROM checkpoints WHERE id = ?`, id)
	if err != nil {
		return protocol.Checkpoint{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Checkpoint{}, ErrNotFound
	}
	return scanCheckpoint(rows.Values[0]), nil
}

// CheckpointFolder returns the folder that a checkpoint is of, or "" if it isn't
// known. The job that made it has it, see SetProjectFolder.
func (s *Store) CheckpointFolder(ctx context.Context, cp protocol.Checkpoint) (string, error) {
	rows, err := s.readQuery(ctx, `SELECT `+capturedFolder+` FROM effect_outbox WHERE thread_id = ? AND kind = ?
		AND json_extract(payload_json, '$.runId') = ? AND json_extract(payload_json, '$.turnIndex') = ? ORDER BY id DESC LIMIT 1`,
		cp.ThreadID, EffectCheckpointCapture, cp.RunID, cp.TurnIndex)
	if err != nil || len(rows.Values) == 0 {
		return "", err
	}
	return asString(rows.Values[0][0]), nil
}

// capturedFolder is the folder that the job of a checkpoint captures. Older jobs only
// have the path of the thread.
const capturedFolder = `COALESCE(json_extract(payload_json, '$.folder'), json_extract(payload_json, '$.worktreePath'))`

// ListCheckpoints returns all checkpoints for a thread ordered by turn_index ASC.
func (s *Store) ListCheckpoints(ctx context.Context, threadID string) ([]protocol.Checkpoint, error) {
	rows, err := s.readQuery(ctx, `SELECT id, thread_id, run_id, turn_index, tree_sha, base_sha, store_path, stats_json, created_at
		FROM checkpoints WHERE thread_id = ? ORDER BY turn_index ASC, created_at ASC`, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Checkpoint, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanCheckpoint(r))
	}
	return out, nil
}

// DeleteCheckpointsAfter removes checkpoints and turn_diffs strictly after turnIndex (for rollback).
func (s *Store) DeleteCheckpointsAfter(ctx context.Context, threadID string, turnIndex int) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM checkpoints WHERE thread_id = ? AND turn_index > ?`, Args: []any{threadID, turnIndex}},
		{SQL: `DELETE FROM turn_diffs WHERE thread_id = ? AND turn_index > ?`, Args: []any{threadID, turnIndex}},
	})
	return err
}

// RestoreCheckpoints puts back what DeleteCheckpointsAfter deleted. What is
// there already stays.
func (s *Store) RestoreCheckpoints(ctx context.Context, threadID string, cps []protocol.Checkpoint, turns []protocol.TurnDiff) error {
	var stmts []sqlite.Statement
	for _, cp := range cps {
		stats, err := marshalOptionalJSON(cp.Stats)
		if err != nil {
			return err
		}
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT OR IGNORE INTO checkpoints (id, thread_id, run_id, turn_index, tree_sha, base_sha, store_path, stats_json, created_at)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			Args: []any{cp.ID, threadID, cp.RunID, cp.TurnIndex, cp.TreeSHA, cp.BaseSHA, cp.StorePath, stats, timeToInt64(cp.CreatedAt)},
		})
	}
	for _, td := range turns {
		stats, err := marshalJSONString(td.Stats)
		if err != nil {
			return err
		}
		paths, err := marshalOptionalJSON(td.ChangedPaths)
		if err != nil {
			return err
		}
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO turn_diffs (id, thread_id, turn_index, run_id, checkpoint_id, from_sha, to_sha, summary, stats_json, changed_paths_json, created_at)
			      SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
			      WHERE NOT EXISTS (SELECT 1 FROM turn_diffs WHERE thread_id = ? AND checkpoint_id = ?)`,
			Args: []any{"td_" + uuid.NewString(), threadID, td.TurnIndex, td.RunID, td.CheckpointID, td.FromSHA, td.ToSHA, td.Summary, stats, paths, timeToInt64(td.CreatedAt), threadID, td.CheckpointID},
		})
	}
	if len(stmts) == 0 {
		return nil
	}
	_, err := s.WriteTx(ctx, stmts)
	return err
}

func scanCheckpoint(r []any) protocol.Checkpoint {
	cp := protocol.Checkpoint{
		ID:        asString(r[0]),
		ThreadID:  asString(r[1]),
		RunID:     asString(r[2]),
		TurnIndex: asInt(r[3]),
		TreeSHA:   asString(r[4]),
		BaseSHA:   asString(r[5]),
		StorePath: asString(r[6]),
		CreatedAt: asTime(r[8]),
	}
	if st := asString(r[7]); st != "" {
		var ds protocol.DiffStat
		if unmarshalJSONString(st, &ds) == nil {
			cp.Stats = &ds
		}
	}
	return cp
}

// CreateTurnDiff stores a turn diff summary row for a thread.
func (s *Store) CreateTurnDiff(ctx context.Context, threadID string, td protocol.TurnDiff) (protocol.TurnDiff, error) {
	td, stmt, err := turnDiffRow(threadID, td)
	if err != nil {
		return protocol.TurnDiff{}, err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{stmt})
	return td, err
}

func turnDiffRow(threadID string, td protocol.TurnDiff) (protocol.TurnDiff, sqlite.Statement, error) {
	if threadID == "" {
		return td, sqlite.Statement{}, fmt.Errorf("%w: threadId is required", ErrInvalidInput)
	}
	if td.CreatedAt.IsZero() {
		td.CreatedAt = nowUTC()
	}
	statsJSON, err := marshalJSONString(td.Stats)
	if err != nil {
		return td, sqlite.Statement{}, err
	}
	pathsJSON, err := marshalOptionalJSON(td.ChangedPaths)
	return td, sqlite.Statement{
		SQL: `INSERT INTO turn_diffs (id, thread_id, turn_index, run_id, checkpoint_id, from_sha, to_sha, summary, stats_json, changed_paths_json, created_at)
		      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		Args: []any{"td_" + uuid.NewString(), threadID, td.TurnIndex, td.RunID, td.CheckpointID, td.FromSHA, td.ToSHA, td.Summary, statsJSON, pathsJSON, timeToInt64(td.CreatedAt)},
	}, err
}

// ListTurnDiffs lists turn diffs for a thread ordered by turn_index ASC.
func (s *Store) ListTurnDiffs(ctx context.Context, threadID string) ([]protocol.TurnDiff, error) {
	rows, err := s.readQuery(ctx, `SELECT turn_index, run_id, checkpoint_id, from_sha, to_sha, summary, stats_json, changed_paths_json, created_at
		FROM turn_diffs WHERE thread_id = ? ORDER BY turn_index ASC, created_at ASC`, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.TurnDiff, 0, len(rows.Values))
	for _, r := range rows.Values {
		td := protocol.TurnDiff{
			TurnIndex:    asInt(r[0]),
			RunID:        asString(r[1]),
			CheckpointID: asString(r[2]),
			FromSHA:      asString(r[3]),
			ToSHA:        asString(r[4]),
			Summary:      asString(r[5]),
			CreatedAt:    asTime(r[8]),
		}
		_ = unmarshalJSONString(asString(r[6]), &td.Stats)
		if cp := asString(r[7]); cp != "" {
			_ = unmarshalJSONString(cp, &td.ChangedPaths)
		}
		out = append(out, td)
	}
	return out, nil
}

// --- Thread scanning & hydration ---

func scanThread(r []any) protocol.Thread {
	thr := protocol.Thread{
		ID:             asString(r[0]),
		Code:           asString(r[1]),
		Kind:           protocol.ThreadKind(asString(r[2])),
		ProjectID:      asString(r[3]),
		ParentThreadID: asString(r[4]),
		CaptainID:      asString(r[5]),
		AutomationID:   asString(r[6]),
		Title:          asString(r[7]),
		TitleCustom:    asBool(r[8]),
		FolderID:       asString(r[10]),
		Pinned:         asBool(r[11]),
		Settled:        asBool(r[12]),
		Archived:       asBool(r[13]),
		UnreadCount:    asInt(r[14]),
		NeedsAttention: asBool(r[15]),
		Status:         protocol.ThreadStatus(asString(r[16])),
		ActiveRunID:    asString(r[17]),
		ProviderID:     asString(r[18]),
		ModelID:        asString(r[19]),
		Effort:         protocol.ReasoningEffort(asString(r[20])),
		PermissionMode: protocol.PermissionMode(asString(r[21])),
		WorktreePath:   asString(r[22]),
		WorktreeMode:   asString(r[23]),
		Branch:         asString(r[24]),
		LastMessageAt:  asTimePtr(r[29]),
		ArchivedAt:     asTimePtr(r[30]),
		CreatedAt:      asTime(r[31]),
		UpdatedAt:      asTime(r[32]),
	}
	if cm := asString(r[9]); cm != "" {
		var meta protocol.CaptainMeta
		if unmarshalJSONString(cm, &meta) == nil {
			thr.CaptainMeta = &meta
		}
	}
	if ds := asString(r[25]); ds != "" {
		var stat protocol.DiffStat
		if unmarshalJSONString(ds, &stat) == nil {
			thr.DiffStat = &stat
		}
	}
	if cu := asString(r[26]); cu != "" {
		var usage protocol.ContextUsage
		if unmarshalJSONString(cu, &usage) == nil {
			thr.ContextUsage = &usage
		}
	}
	if td := asString(r[27]); td != "" {
		_ = unmarshalJSONString(td, &thr.Todos)
	}
	if pl := asString(r[28]); pl != "" {
		thr.PaneLayoutJSON = json.RawMessage(pl)
	}
	if len(r) > 33 {
		thr.HostID = asString(r[33])
	}
	if len(r) > 34 {
		thr.Speed = protocol.ModelSpeed(asString(r[34]))
	}
	if len(r) > 35 {
		thr.Disposition = protocol.ThreadDisposition(asString(r[35]))
	}
	if thr.Disposition == "" {
		if thr.Settled {
			thr.Disposition = protocol.DispositionSettled
		} else {
			thr.Disposition = protocol.DispositionOpen
		}
	}
	if len(r) > 36 {
		thr.SnoozedUntil = asTimeTextPtr(r[36])
	}
	if len(r) > 37 {
		thr.CacheExpires = asTimeTextPtr(r[37])
	}
	if len(r) > 38 {
		thr.LastTurnEndedAt = asTimeTextPtr(r[38])
	}
	if len(r) > 40 {
		_, thr.PlanEntry, _ = strings.Cut(asString(r[39]), " ")
		thr.DefaultAccess = protocol.PermissionMode(asString(r[40]))
		if cmp.Or(thr.PermissionMode, thr.DefaultAccess) == protocol.PermissionPlan {
			thr.AccessAfterPlan = cmp.Or(accessAfterPlan(thr, asString(r[39])), thr.DefaultAccess, protocol.PermissionSupervised).OrPlan()
		}
	}
	if len(r) > 42 {
		status, started, _ := strings.Cut(asString(r[41]), " ")
		started, cutOff, _ := strings.Cut(started, " ")
		cutOff, thr.LastRunUnsent = strings.CutSuffix(cutOff, " unsent")
		if thr.ContinuesSoon = cutOff == "soon"; !thr.ContinuesSoon {
			thr.LastRunCutOff = cutOff
		}
		thr.LastRunStatus = protocol.RunStatus(status)
		if ns, err := strconv.ParseInt(started, 10, 64); err == nil {
			thr.LastRunStartedAt = asTimePtr(ns)
		}
		if asBool(r[42]) {
			thr.WaitingMessage = protocol.MessageHeld
			switch thr.LastRunStatus { // The queue goes on when a run completed. Any other end holds it.
			case protocol.RunStatusCompleted, protocol.RunStatusStarting, protocol.RunStatusRunning, protocol.RunStatusWaiting:
				thr.WaitingMessage = protocol.MessageComing
			}
		}
	}
	if len(r) > 43 {
		thr.AnsweredAt = asTimePtr(r[43])
	}
	if len(r) > 44 {
		if limit := strings.Fields(asString(r[44])); len(limit) == 3 {
			thr.LastRunLimit = &protocol.RunLimit{RunID: limit[0], Then: protocol.LimitThen(limit[2])}
			if ns, err := strconv.ParseInt(limit[1], 10, 64); err == nil && ns != 0 {
				thr.LastRunLimit.ResetsAt = asTimePtr(ns)
			}
		}
	}
	return thr
}

func hydrateThreadConn(ctx context.Context, db *sqlite.DB, thr *protocol.Thread) error {
	if thr.Kind == protocol.ThreadKindSubagent && thr.CaptainID == "" {
		if err := hydrateSubagent(ctx, db, thr); err != nil {
			return err
		}
	}
	tagRows, err := db.Query(ctx, `SELECT tag_id FROM thread_tags WHERE thread_id = ? ORDER BY created_at ASC`, thr.ID)
	if err != nil {
		return err
	}
	if len(tagRows.Values) > 0 {
		thr.Tags = make([]string, 0, len(tagRows.Values))
		for _, r := range tagRows.Values {
			thr.Tags = append(thr.Tags, asString(r[0]))
		}
	}

	if thr.Kind == protocol.ThreadKindCaptain {
		crewRows, err := db.Query(ctx, `SELECT id FROM (
			SELECT id, created_at FROM threads WHERE captain_id = ?1 AND archived = 0
			UNION SELECT thread_id, created_at FROM crew_links WHERE captain_id = ?1 AND archived = 0 AND starting = 0 AND leaving = 0 AND replaces = '') ORDER BY created_at ASC`, thr.ID)
		if err != nil {
			return err
		}
		if thr.CaptainMeta == nil {
			thr.CaptainMeta = &protocol.CaptainMeta{}
		}
		if len(crewRows.Values) > 0 {
			crewIDs := make([]string, 0, len(crewRows.Values))
			for _, r := range crewRows.Values {
				crewIDs = append(crewIDs, asString(r[0]))
			}
			thr.CaptainMeta.CrewIDs = crewIDs
		} else {
			thr.CaptainMeta.CrewIDs = nil
		}
	}

	if thr.Status == protocol.ThreadStatusError {
		errRows, err := db.Query(ctx, `SELECT error FROM runs WHERE thread_id = ? AND status = 'failed' AND error != '' ORDER BY rowid DESC LIMIT 1`, thr.ID)
		if err != nil {
			return err
		}
		if len(errRows.Values) > 0 {
			thr.LastError = strings.TrimSpace(asString(errRows.Values[0][0]))
		}
	} else {
		thr.LastError = ""
	}
	return nil
}
