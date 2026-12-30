package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// The coordinator owns the path, permission ceiling and report budget. Only
// the executing peer owns the workspace, provider session and messages.
func (s *Store) CreateOutboundDraft(ctx context.Context, p protocol.ThreadCreateParams, project string) (protocol.Thread, error) {
	return s.createThread(ctx, p, &SubagentState{ParentThreadID: p.ParentThreadID, Prompt: p.InitialPrompt, Remote: true, RemoteProjectID: project}, nil)
}

// The external parent has no local threads row, so its ID lives only in
// subagent_states. Hydration restores the edge for clients.
func (s *Store) ImportSubagentDraft(ctx context.Context, t protocol.Thread) (protocol.Thread, error) {
	return s.createThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: t.Title, ProjectID: t.ProjectID, ProviderID: t.ProviderID, ModelID: t.ModelID, Effort: t.Effort, Speed: t.Speed, PermissionMode: t.PermissionMode},
		&SubagentState{ThreadID: t.ID, ParentThreadID: t.ParentThreadID, Prompt: t.Subagent.Prompt, Path: t.Subagent.Path}, nil)
}

// A failed placement leaves the editable draft on the coordinator only.
// Never remove a run that committed before a disconnect.
func (s *Store) DiscardImportedDraft(ctx context.Context, id string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM threads WHERE id=? AND parent_thread_id IS NULL
		AND EXISTS (SELECT 1 FROM subagent_states WHERE thread_id=threads.id AND started_at IS NULL)`, Args: []any{id}}})
	return err
}

func (s *Store) AcknowledgePeerReport(ctx context.Context, id string, at time.Time) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE subagent_states SET report_at=NULL,updated_at=?
		WHERE thread_id=? AND report_at=?`, Args: []any{nowUTC().UnixNano(), id, at.UnixNano()}}})
	return err
}

func (s *Store) PeerProject(ctx context.Context, id string) (string, error) {
	rows, err := s.readQuery(ctx, `SELECT project_id FROM subagent_peers WHERE thread_id=?`, id)
	if err != nil {
		return "", err
	}
	if len(rows.Values) == 0 {
		return "", ErrNotFound
	}
	return asString(rows.Values[0][0]), nil
}

func (s *Store) ActivePeerSubagents(ctx context.Context) ([]string, error) {
	rows, err := s.readQuery(ctx, `SELECT thread_id FROM subagent_peers p JOIN threads t ON t.id=p.thread_id WHERE active=1 AND t.archived=0`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range rows.Values {
		ids = append(ids, asString(r[0]))
	}
	return ids, nil
}

// Apply a peer snapshot and its report watermark together. Replaying a poll
// after a disconnect must never resurrect a report that was already read.
// Reports whether the peer watch transitioned from active to inactive.
func (s *Store) SyncPeerSubagent(ctx context.Context, t protocol.Thread, d SubagentState, snippet string) (bool, error) {
	a := t.Subagent
	summary, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	active := a.Status == protocol.SubagentStatusWorking || a.Status == protocol.SubagentStatusWaiting || d.DeferredReportAt != nil
	now := nowUTC().UnixNano()
	deactivated := false
	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		prevRows, err := writer.Query(ctx, `SELECT active FROM subagent_peers WHERE thread_id=?`, t.ID)
		if err != nil {
			return err
		}
		wasActive := len(prevRows.Values) > 0 && asBool(prevRows.Values[0][0])
		stmts := []sqlite.Statement{
			{SQL: `UPDATE threads SET status=?,active_run_id=?,permission_mode=?,access_before_plan='',branch=?,updated_at=? WHERE id=?`,
				Args: []any{string(t.Status), t.ActiveRunID, string(t.PermissionMode), t.Branch, now, t.ID}},
			{SQL: `UPDATE subagent_states SET placement=?,started_at=?,base_branch=?,stack_on_thread_id=?,rest_state=?,updated_at=? WHERE thread_id=?`,
				Args: []any{string(a.Placement), nullTime(d.StartedAt), a.BaseBranch, a.StackOnThreadID, string(d.RestState), now, t.ID}},
		}
		if d.ReportAt != nil {
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE subagent_states SET report_at=?,report_run_id=?,report_released_by_run_id=?,report_status=?,report_error=?
 WHERE thread_id=? AND (SELECT observed_at FROM subagent_peers WHERE thread_id=?) IS NOT ?`,
				Args: []any{nullTime(d.ReportAt), d.ReportRunID, d.ReportReleasedByRunID, string(d.ReportStatus), d.ReportError, t.ID, t.ID, nullTime(d.ReportAt)}})
		}
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE subagent_peers SET active=?,summary_json=?,snippet=CASE WHEN ? IS NULL THEN snippet ELSE ? END,observed_at=COALESCE(?,observed_at) WHERE thread_id=?`, Args: []any{boolToInt(active), string(summary), nullTime(d.ReportAt), snippet, nullTime(d.ReportAt), t.ID}})
		if _, err := writer.Transaction(ctx, stmts); err != nil {
			return err
		}
		deactivated = wasActive && !active
		return nil
	})
	return deactivated, err
}

// SetPeerActive reports whether that changed anything.
func (s *Store) SetPeerActive(ctx context.Context, id string, active bool) (bool, error) {
	res, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE subagent_peers SET active=?1 WHERE thread_id=?2 AND active<>?1`, Args: []any{boolToInt(active), id}}})
	return err == nil && res[0].Changes > 0, err
}

const peerSubagentsOnHost = `SELECT p.thread_id FROM subagent_peers p
		JOIN threads t ON t.id=p.thread_id
		JOIN subagent_states s ON s.thread_id=p.thread_id
		WHERE t.host_id=?1 AND t.archived=0 AND (s.started_at IS NOT NULL OR p.active=1)`

func (s *Store) PeerSubagentsByHost(ctx context.Context, hostID string) ([]string, error) {
	rows, err := s.readQuery(ctx, peerSubagentsOnHost, hostID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows.Values))
	for _, r := range rows.Values {
		ids = append(ids, asString(r[0]))
	}
	return ids, nil
}
