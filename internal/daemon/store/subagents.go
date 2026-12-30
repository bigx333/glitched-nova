package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// SubagentState contains the private lifecycle fields. Only the derived
// summary is sent with thread snapshots.
type SubagentState struct {
	Remote                                               bool
	RemoteProjectID, Snippet                             string
	ThreadID, ParentThreadID, Path, Prompt               string
	Placement                                            protocol.SubagentPlacement
	SharedWorkspaceThreadID, StackOnThreadID, BaseBranch string
	StartedAt, DeferredReportAt, ReportAt                *time.Time
	RestState                                            protocol.SubagentStatus
	ReportRunID, ReportReleasedByRunID, ReportError      string
	ReportStatus                                         protocol.RunStatus
	RepoFullName, PushedSHA                              string
}

func (s *Store) GetSubagentState(ctx context.Context, id string) (SubagentState, error) {
	rows, err := s.readQuery(ctx, `SELECT s.thread_id,s.parent_thread_id,s.path,s.prompt,s.placement,
 s.shared_workspace_thread_id,s.stack_on_thread_id,s.base_branch,s.started_at,s.deferred_report_at,
 s.report_at,s.rest_state,s.report_run_id,s.report_released_by_run_id,s.report_error,s.report_status,
 p.repo_full_name,p.pushed_sha FROM subagent_states s LEFT JOIN subagent_publications p ON p.thread_id=s.thread_id WHERE s.thread_id=?`, id)
	if err != nil {
		return SubagentState{}, err
	}
	if len(rows.Values) == 0 {
		return SubagentState{}, ErrNotFound
	}
	r := rows.Values[0]
	return SubagentState{ThreadID: asString(r[0]), ParentThreadID: asString(r[1]), Path: asString(r[2]), Prompt: asString(r[3]),
		Placement: protocol.SubagentPlacement(asString(r[4])), SharedWorkspaceThreadID: asString(r[5]), StackOnThreadID: asString(r[6]), BaseBranch: asString(r[7]),
		StartedAt: asTimePtr(r[8]), DeferredReportAt: asTimePtr(r[9]), ReportAt: asTimePtr(r[10]), RestState: protocol.SubagentStatus(asString(r[11])),
		ReportRunID: asString(r[12]), ReportReleasedByRunID: asString(r[13]), ReportError: asString(r[14]), ReportStatus: protocol.RunStatus(asString(r[15])),
		RepoFullName: asString(r[16]), PushedSHA: asString(r[17])}, nil
}

// Active descendants only. A working grandchild makes its own parent waiting.
const subagentTree = `WITH RECURSIVE tree(id,parent,busy,unread) AS (
 SELECT s.thread_id,s.parent_thread_id,t.active_run_id<>'' OR t.status IN ('working','background') OR EXISTS(SELECT 1 FROM subagent_peers WHERE thread_id=t.id AND active=1),s.report_at IS NOT NULL
 FROM subagent_states s JOIN threads t ON t.id=s.thread_id
 WHERE s.parent_thread_id=? AND t.archived=0 AND t.kind='subagent' AND t.captain_id IS NULL
 UNION ALL
 SELECT s.thread_id,s.parent_thread_id,t.active_run_id<>'' OR t.status IN ('working','background') OR EXISTS(SELECT 1 FROM subagent_peers WHERE thread_id=t.id AND active=1),s.report_at IS NOT NULL
 FROM tree JOIN subagent_states s ON s.parent_thread_id=tree.id JOIN threads t ON t.id=s.thread_id
 WHERE t.archived=0 AND t.kind='subagent' AND t.captain_id IS NULL
) `

func hydrateSubagent(ctx context.Context, db *sqlite.DB, t *protocol.Thread) error {
	rows, err := db.Query(ctx, subagentTree+`SELECT s.path,s.placement,s.prompt,s.base_branch,s.stack_on_thread_id,s.report_at,
 s.started_at,s.rest_state,p.pushed_sha,p.pull_request_json,(SELECT count(*) FROM tree WHERE parent=s.thread_id),
 EXISTS(SELECT 1 FROM tree WHERE busy OR unread),(SELECT status FROM runs WHERE thread_id=s.thread_id ORDER BY ordinal DESC LIMIT 1),
 s.parent_thread_id,(SELECT summary_json FROM subagent_peers WHERE thread_id=s.thread_id),s.deferred_report_at,
 th.status,th.active_run_id
 FROM subagent_states s JOIN threads th ON th.id=s.thread_id LEFT JOIN subagent_publications p ON p.thread_id=s.thread_id WHERE s.thread_id=?`, t.ID, t.ID)
	if err != nil || len(rows.Values) == 0 {
		return err
	}
	r := rows.Values[0]
	t.Status = protocol.ThreadStatus(asString(r[16]))
	t.ActiveRunID = asString(r[17])
	a := &protocol.SubagentSummary{Path: asString(r[0]), Placement: protocol.SubagentPlacement(asString(r[1])), BaseBranch: asString(r[3]),
		StackOnThreadID: asString(r[4]), ReportAt: asTimePtr(r[5]), Branch: t.Branch, Pushed: asString(r[8]) != "", SubagentCount: asInt(r[10])}
	if raw := asString(r[9]); raw != "" {
		if err := json.Unmarshal([]byte(raw), &a.PullRequest); err != nil {
			return err
		}
	}
	switch {
	case r[6] == nil:
		a.Status = protocol.SubagentStatusDraft
		a.Prompt = asString(r[2])
	case t.ActiveRunID != "" || t.Status == protocol.ThreadStatusWorking:
		a.Status = protocol.SubagentStatusWorking
	case t.Status == protocol.ThreadStatusBackground || asBool(r[11]) || r[15] != nil:
		a.Status = protocol.SubagentStatusWaiting
	case t.Status == protocol.ThreadStatusError || asString(r[12]) == "failed":
		a.Status = protocol.SubagentStatusFailed
	case asString(r[7]) == "done":
		a.Status = protocol.SubagentStatusDone
	default:
		a.Status = protocol.SubagentStatusIdle
	}
	if raw := asString(r[14]); raw != "" {
		if err := json.Unmarshal([]byte(raw), a); err != nil {
			return err
		}
		a.ReportAt = asTimePtr(r[5])
	}
	t.ParentThreadID = asString(r[13])
	t.Subagent = a
	return nil
}

// Allocate the path under the same writer lock and in the same transaction
// as the thread insert. Archived rows retain their ordinals.
func draftProjection(ctx context.Context, db *sqlite.DB, id string, d SubagentState, now int64) (sqlite.Statement, error) {
	if d.ThreadID != "" {
		return sqlite.Statement{SQL: `INSERT INTO subagent_states(thread_id,parent_thread_id,path,prompt,updated_at) VALUES(?,?,?,?,?)`, Args: []any{id, d.ParentThreadID, d.Path, d.Prompt, now}}, nil
	}
	parent, err := db.Query(ctx, `SELECT t.kind,s.path,s.started_at,t.subagent_last_index,
 (SELECT count(*) FROM subagent_states c JOIN threads child ON child.id=c.thread_id WHERE c.parent_thread_id=t.id AND child.archived=0)
 FROM threads t LEFT JOIN subagent_states s ON s.thread_id=t.id
 WHERE t.id=? AND t.archived=0 AND t.captain_id IS NULL`, d.ParentThreadID)
	if err != nil {
		return sqlite.Statement{}, err
	}
	if len(parent.Values) == 0 {
		return sqlite.Statement{}, ErrNotFound
	}
	p := parent.Values[0]
	if asString(p[0]) != "thread" && (asString(p[0]) != "subagent" || p[2] == nil) {
		return sqlite.Statement{}, fmt.Errorf("%w: this thread cannot spawn subagents", ErrInvalidInput)
	}
	path := asString(p[1])
	if protocol.SubagentDepth(path) >= protocol.MaxSubagentDepth {
		return sqlite.Statement{}, fmt.Errorf("%w: maximum subagent depth reached", ErrInvalidInput)
	}
	next, active := asInt(p[3])+1, asInt(p[4])
	if active >= protocol.MaxSubagentsPerThread {
		return sqlite.Statement{}, fmt.Errorf("%w: maximum active subagents reached", ErrInvalidInput)
	}
	return sqlite.Statement{SQL: `INSERT INTO subagent_states(thread_id,parent_thread_id,path,prompt,updated_at) VALUES(?,?,?,?,?)`,
		Args: []any{id, d.ParentThreadID, protocol.ChildSubagentPath(path, next), d.Prompt, now}}, nil
}

func (s *Store) CreateSubagentDraft(ctx context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	p.Kind = protocol.ThreadKindSubagent
	p.CaptainID = ""
	return s.createThread(ctx, p, &SubagentState{ParentThreadID: p.ParentThreadID, Prompt: p.InitialPrompt}, nil)
}

// ReviseSubagentDraft changes a draft for an agent. Its access can only be
// lowered, as the user may have done, and stays as it is if t names none.
func (s *Store) ReviseSubagentDraft(ctx context.Context, t protocol.Thread, prompt string) (protocol.Thread, error) {
	now := nowUTC().UnixNano()
	var res []sqlite.Result
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT permission_mode FROM threads WHERE id=?`, t.ID)
		if err != nil {
			return err
		}
		if len(rows.Values) > 0 {
			has := protocol.PermissionMode(asString(rows.Values[0][0]))
			now, err := accessOfConn(ctx, writer, has)
			if err != nil {
				return err
			}
			if t.PermissionMode == "" || now.AllowsLess(t.PermissionMode) {
				t.PermissionMode = has
			}
		}
		res, err = writer.Transaction(ctx, []sqlite.Statement{
			{SQL: `UPDATE subagent_states SET prompt=?,updated_at=? WHERE thread_id=? AND started_at IS NULL`, Args: []any{prompt, now, t.ID}},
			{SQL: `UPDATE threads SET title=?,provider_id=?,model_id=?,effort=?,permission_mode=?,updated_at=? WHERE id=? AND changes()=1`,
				Args: []any{t.Title, t.ProviderID, t.ModelID, string(t.Effort), string(t.PermissionMode), now, t.ID}},
		})
		return err
	})
	if err != nil {
		return protocol.Thread{}, err
	}
	if res[0].Changes != 1 {
		return protocol.Thread{}, fmt.Errorf("%w: only drafts can be revised", ErrInvalidInput)
	}
	return s.GetThread(ctx, t.ID)
}

// SubagentStartProjections are committed with the first prompt, run and outbox.
func SubagentStartProjections(t protocol.Thread, d SubagentState, now time.Time) []sqlite.Statement {
	stmts := []sqlite.Statement{
		{SQL: `UPDATE subagent_states SET placement=?,shared_workspace_thread_id=?,stack_on_thread_id=?,base_branch=?,started_at=?,rest_state='idle',updated_at=? WHERE thread_id=? AND started_at IS NULL`,
			Args: []any{string(d.Placement), d.SharedWorkspaceThreadID, d.StackOnThreadID, d.BaseBranch, now.UnixNano(), now.UnixNano(), t.ID}},
		{SQL: `UPDATE threads SET worktree_path=?,worktree_mode=?,branch=? WHERE id=?`, Args: []any{t.WorktreePath, t.WorktreeMode, t.Branch, t.ID}},
	}
	if d.Placement == protocol.SubagentPlacementShared {
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE threads SET permission_mode=? WHERE id=?`, Args: []any{string(protocol.PermissionPlan), t.ID}})
	}
	if d.Placement == protocol.SubagentPlacementFresh {
		stmts = append(stmts, sqlite.Statement{SQL: `INSERT INTO subagent_publications(thread_id,repo_full_name) VALUES(?,?)`, Args: []any{t.ID, d.RepoFullName}})
	}
	return stmts
}

func (s *Store) EnsureSubagentPublication(ctx context.Context, id, repoFullName string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `INSERT INTO subagent_publications(thread_id,repo_full_name) VALUES(?,?)
			ON CONFLICT(thread_id) DO UPDATE SET repo_full_name=CASE WHEN repo_full_name='' THEN excluded.repo_full_name ELSE repo_full_name END`,
			Args: []any{id, repoFullName}},
	})
	return err
}

func (s *Store) RecordSubagentPublication(ctx context.Context, id, sha string, pr *protocol.PullRequest) error {
	raw, err := marshalOptionalJSON(pr)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE subagent_publications SET pushed_sha=?,pull_request_json=COALESCE(?,pull_request_json) WHERE thread_id=?`, Args: []any{sha, raw, id}}})
	return err
}

// Terminal state and pending report commit with the run. Defer first, then
// release conditionally in the same transaction, so no idle-without-report
// window is observable by a simultaneously finishing parent.
func subagentRunEnd(threadID, runID string, status protocol.RunStatus, errMsg string, now int64) []sqlite.Statement {
	if status == protocol.RunStatusInterrupted || status == protocol.RunStatusAborted {
		return []sqlite.Statement{{SQL: `UPDATE subagent_states SET rest_state='idle',deferred_report_at=NULL,report_at=NULL,report_status='',report_error='',updated_at=?
 WHERE thread_id=? AND started_at IS NOT NULL AND EXISTS(SELECT 1 FROM threads WHERE id=? AND active_run_id='')`, Args: []any{now, threadID, threadID}}}
	}
	rest := "done"
	if status == protocol.RunStatusFailed {
		rest = "idle"
	}
	return []sqlite.Statement{
		{SQL: `UPDATE subagent_states SET rest_state=?,report_run_id=?,report_status=?,report_error=?,report_released_by_run_id='',report_at=NULL,deferred_report_at=?,updated_at=?
 WHERE thread_id=? AND started_at IS NOT NULL AND EXISTS(SELECT 1 FROM threads WHERE id=? AND active_run_id='' AND archived=0 AND captain_id IS NULL)`,
			Args: []any{rest, runID, string(status), errMsg, now, now, threadID, threadID}},
		releaseSubagentReport(threadID, runID, now),
	}
}

func releaseSubagentReport(id, runID string, now int64) sqlite.Statement {
	return sqlite.Statement{SQL: subagentTree + `UPDATE subagent_states SET report_at=deferred_report_at,deferred_report_at=NULL,
 report_released_by_run_id=COALESCE(NULLIF(?,''),report_run_id),updated_at=?
 WHERE thread_id=? AND deferred_report_at IS NOT NULL
 AND EXISTS(SELECT 1 FROM threads WHERE id=? AND archived=0 AND active_run_id='' AND status NOT IN ('working','background') AND captain_id IS NULL)
 AND NOT EXISTS(SELECT 1 FROM tree WHERE busy OR unread)`, Args: []any{id, runID, now, id, id}}
}

func (s *Store) ReleaseSubagentReport(ctx context.Context, id, runID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{releaseSubagentReport(id, runID, nowUTC().UnixNano())})
	return err
}

func (s *Store) RecoverSubagentReports(ctx context.Context) ([]string, error) {
	deferred, err := s.readQuery(ctx, `SELECT thread_id FROM subagent_states WHERE deferred_report_at IS NOT NULL ORDER BY length(path) DESC`)
	if err != nil {
		return nil, err
	}
	for _, r := range deferred.Values {
		if err := s.ReleaseSubagentReport(ctx, asString(r[0]), ""); err != nil {
			return nil, err
		}
	}
	rows, err := s.readQuery(ctx, `SELECT DISTINCT s.parent_thread_id FROM subagent_states s JOIN threads p ON p.id=s.parent_thread_id JOIN threads c ON c.id=s.thread_id
 WHERE s.report_at IS NOT NULL AND c.archived=0 AND p.archived=0 AND p.active_run_id='' AND p.status NOT IN ('working','waiting') AND p.subagent_report_turns<?`, protocol.MaxSubagentReportTurns)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range rows.Values {
		ids = append(ids, asString(r[0]))
	}
	return ids, nil
}

func (s *Store) PendingSubagentReports(ctx context.Context, parent string) ([]SubagentState, error) {
	rows, err := s.readQuery(ctx, `SELECT s.thread_id,s.report_run_id,s.report_status,s.report_error,s.report_at,COALESCE((SELECT snippet FROM subagent_peers WHERE thread_id=s.thread_id),'') FROM subagent_states s
 JOIN threads c ON c.id=s.thread_id JOIN threads p ON p.id=s.parent_thread_id
 WHERE s.parent_thread_id=? AND s.report_at IS NOT NULL AND c.archived=0 AND c.captain_id IS NULL
 AND c.kind='subagent' AND p.archived=0 AND p.subagent_report_turns<? ORDER BY s.report_at,s.path`, parent, protocol.MaxSubagentReportTurns)
	if err != nil {
		return nil, err
	}
	var reports []SubagentState
	for _, r := range rows.Values {
		reports = append(reports, SubagentState{ThreadID: asString(r[0]), ReportRunID: asString(r[1]), ReportStatus: protocol.RunStatus(asString(r[2])), ReportError: asString(r[3]), ReportAt: asTimePtr(r[4]), Snippet: asString(r[5])})
	}
	return reports, nil
}

func SubagentWakeProjections(parent string, reports []SubagentState, now time.Time) []sqlite.Statement {
	stmts := []sqlite.Statement{{SQL: `UPDATE threads SET subagent_report_turns=subagent_report_turns+1 WHERE id=?`, Args: []any{parent}}}
	for _, r := range reports {
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE subagent_states SET report_at=NULL,updated_at=? WHERE thread_id=? AND parent_thread_id=? AND report_run_id=? AND report_at=?`,
			Args: []any{now.UnixNano(), r.ThreadID, parent, r.ReportRunID, nullTime(r.ReportAt)}})
	}
	return stmts
}

func (s *Store) FindSubagent(ctx context.Context, parent, ref, path string) (protocol.Thread, error) {
	rows, err := s.readQuery(ctx, subagentTree+`SELECT tree.id FROM tree JOIN subagent_states s ON s.thread_id=tree.id WHERE tree.id=? OR s.path=? LIMIT 1`, parent, ref, path)
	if err != nil {
		return protocol.Thread{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Thread{}, fmt.Errorf("%w: no descendant subagent %q", ErrNotFound, ref)
	}
	return s.GetThread(ctx, asString(rows.Values[0][0]))
}

// The server tears down sessions and managed worktrees first. Include all
// managed descendants in the final write, also covering bulk store callers.
// The threads parent FK alone would detach children on deletion.
const managedThreadIDs = `WITH RECURSIVE family(id) AS (
 SELECT id FROM threads WHERE id=?
 UNION
 SELECT t.id FROM family f JOIN subagent_states s ON s.parent_thread_id=f.id JOIN threads t ON t.id=s.thread_id
 WHERE t.captain_id IS NULL AND t.kind='subagent'
) SELECT id FROM family`

func archiveThreadProjection(id string, archived bool, at any, updated int64) sqlite.Statement {
	condition := "id=?"
	if archived {
		condition = "id IN (" + managedThreadIDs + ")"
	}
	return sqlite.Statement{SQL: `UPDATE threads SET archived=?,archived_at=?,updated_at=? WHERE ` + condition, Args: []any{boolToInt(archived), at, updated, id}}
}

func deleteThreadProjection(id string) sqlite.Statement {
	return sqlite.Statement{SQL: `DELETE FROM threads WHERE id IN (` + managedThreadIDs + `)`, Args: []any{id}}
}
