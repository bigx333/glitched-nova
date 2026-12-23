package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

const autopilotCols = `thread_id, project_id, enabled, repo_full_name, pr_number, pr_url, head_sha, head_branch,
	readiness_status, readiness_reason, needs_user, pending_wake, wake_generation, handled_wake_keys_json,
	feedback_cursor, turns_on_head, turns_head_sha, automatic_turns, automatic_run_id, stopped_run_id,
	review_head_sha, review_status, review_attempts, review_findings_json, review_updated_at, auto_review_enabled,
	mergeability_rechecks, last_error, updated_at`

func scanAutopilot(r []any) (protocol.PRAutopilot, error) {
	a := protocol.PRAutopilot{
		ThreadID: asString(r[0]), ProjectID: asString(r[1]), Enabled: asBool(r[2]), RepoFullName: asString(r[3]),
		PRNumber: asInt(r[4]), PRURL: asString(r[5]), HeadSHA: asString(r[6]), HeadBranch: asString(r[7]),
		ReadinessStatus: protocol.PRReadiness(asString(r[8])), ReadinessReason: protocol.PRReadinessReason(asString(r[9])),
		NeedsUser: asBool(r[10]), PendingWake: asBool(r[11]), WakeGeneration: asInt64(r[12]), FeedbackCursor: asString(r[14]),
		TurnsOnHead: asInt(r[15]), TurnsHeadSHA: asString(r[16]), AutomaticTurns: asInt(r[17]),
		AutomaticRunID: asString(r[18]), StoppedRunID: asString(r[19]), ReviewHeadSHA: asString(r[20]),
		ReviewStatus: protocol.PRReviewStatus(asString(r[21])), ReviewAttempts: asInt(r[22]),
		ReviewUpdatedAt: asTime(r[24]), AutoReviewEnabled: asBool(r[25]), MergeabilityRechecks: asInt(r[26]),
		LastError: asString(r[27]), UpdatedAt: asTime(r[28]),
	}
	if err := json.Unmarshal([]byte(asString(r[13])), &a.HandledWakeKeys); err != nil {
		return a, err
	}
	return a, json.Unmarshal([]byte(asString(r[23])), &a.ReviewFindings)
}

func (s *Store) GetPRAutopilot(ctx context.Context, id string) (protocol.PRAutopilot, error) {
	rows, err := s.readQuery(ctx, "SELECT "+autopilotCols+" FROM pr_autopilot WHERE thread_id=?", id)
	if err != nil {
		return protocol.PRAutopilot{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.PRAutopilot{}, ErrNotFound
	}
	return scanAutopilot(rows.Values[0])
}

func (s *Store) ListPRAutopilots(ctx context.Context, p protocol.PRAutopilotListParams) ([]protocol.PRAutopilot, error) {
	q := "SELECT " + autopilotCols + " FROM pr_autopilot WHERE (?='' OR project_id=?)"
	if p.EnabledOnly {
		q += " AND enabled=1"
	}
	rows, err := s.readQuery(ctx, q+" ORDER BY thread_id", p.ProjectID, p.ProjectID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.PRAutopilot, 0, len(rows.Values))
	for _, r := range rows.Values {
		a, err := scanAutopilot(r)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// UpdatePRAutopilot serializes configuration and observation with claims. The
// callback must only edit the supplied value, never perform I/O under writeMu.
func (s *Store) UpdatePRAutopilot(ctx context.Context, id string, now time.Time, edit func(*protocol.PRAutopilot) error) (a protocol.PRAutopilot, err error) {
	err = s.WithWriteLock(ctx, func(db *sqlite.DB) error {
		rows, err := db.Query(ctx, "SELECT "+autopilotCols+" FROM pr_autopilot WHERE thread_id=?", id)
		if err != nil {
			return err
		}
		a.ThreadID = id
		if len(rows.Values) > 0 {
			a, err = scanAutopilot(rows.Values[0])
			if err != nil {
				return err
			}
		}
		prev, wasEscalated := a.UpdatedAt, a.NeedsUser
		if err := edit(&a); err != nil {
			return err
		}
		if id == "" || a.ThreadID != id || a.PRNumber <= 0 || a.RepoFullName == "" {
			return ErrInvalidInput
		}
		// The version fences asynchronous observations even under a fixed clock.
		a.UpdatedAt = now.UTC()
		if !a.UpdatedAt.After(prev) {
			a.UpdatedAt = prev.Add(time.Nanosecond)
		}
		if n := len(a.HandledWakeKeys); n > 20 {
			a.HandledWakeKeys = a.HandledWakeKeys[n-20:]
		}
		keys, _ := json.Marshal(a.HandledWakeKeys)
		findings, _ := json.Marshal(a.ReviewFindings)
		args := []any{id, a.ProjectID, boolToInt(a.Enabled), a.RepoFullName, a.PRNumber, a.PRURL, a.HeadSHA, a.HeadBranch,
			string(a.ReadinessStatus), string(a.ReadinessReason), boolToInt(a.NeedsUser), boolToInt(a.PendingWake), a.WakeGeneration, string(keys),
			a.FeedbackCursor, a.TurnsOnHead, a.TurnsHeadSHA, a.AutomaticTurns, a.AutomaticRunID, a.StoppedRunID,
			a.ReviewHeadSHA, string(a.ReviewStatus), a.ReviewAttempts, string(findings), timeToInt64(a.ReviewUpdatedAt), boolToInt(a.AutoReviewEnabled),
			a.MergeabilityRechecks, a.LastError, timeToInt64(a.UpdatedAt)}
		stmts := []sqlite.Statement{{SQL: "INSERT OR REPLACE INTO pr_autopilot (" + autopilotCols + ") VALUES (?" + strings.Repeat(",?", len(args)-1) + ")", Args: args}}
		if a.NeedsUser {
			stmts = append(stmts, sqlite.Statement{SQL: "UPDATE threads SET needs_attention=1 WHERE id=?", Args: []any{id}})
		} else if wasEscalated {
			// Preserve attention from pending requests and non-idle runs.
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE threads SET needs_attention=0
				WHERE id=? AND status='idle' AND active_run_id='' AND NOT EXISTS (
					SELECT 1 FROM runtime_requests WHERE thread_id=? AND status='pending')`, Args: []any{id, id}})
		}
		_, err = db.Transaction(ctx, stmts)
		return err
	})
	return
}

// ObservePRAutopilot discards stale results of network calls and provider sessions.
func (s *Store) ObservePRAutopilot(ctx context.Context, observed protocol.PRAutopilot, now time.Time, edit func(*protocol.PRAutopilot)) (protocol.PRAutopilot, error) {
	return s.UpdatePRAutopilot(ctx, observed.ThreadID, now, func(a *protocol.PRAutopilot) error {
		if !a.Enabled || !a.UpdatedAt.Equal(observed.UpdatedAt) {
			return ErrConflict
		}
		edit(a)
		return nil
	})
}

const MaxReviewAttempts = 2

func (s *Store) ClaimPRReview(ctx context.Context, observed protocol.PRAutopilot, now time.Time) (protocol.PRAutopilot, error) {
	return s.UpdatePRAutopilot(ctx, observed.ThreadID, now, func(a *protocol.PRAutopilot) error {
		if !a.Enabled || !a.AutoReviewEnabled || a.HeadSHA == "" || a.HeadSHA != observed.HeadSHA || !a.UpdatedAt.Equal(observed.UpdatedAt) {
			return ErrConflict
		}
		if a.ReviewHeadSHA != a.HeadSHA {
			a.ReviewHeadSHA, a.ReviewAttempts, a.ReviewStatus, a.ReviewFindings = a.HeadSHA, 0, "", nil
		}
		if a.ReviewStatus != "" || a.ReviewAttempts >= MaxReviewAttempts {
			return ErrConflict
		}
		a.ReviewStatus, a.ReviewUpdatedAt = protocol.ReviewRunning, now
		a.ReviewAttempts++
		return nil
	})
}

// StopPRAutopilot is committed alongside the engine's stop effect. A late
// "completed" event from the provider or an in-flight worktree preparation
// must never resurrect publish authority.
func StopPRAutopilot(id, prepRunID string, now time.Time) sqlite.Statement {
	return sqlite.Statement{SQL: `UPDATE pr_autopilot
		SET stopped_run_id=CASE WHEN automatic_run_id<>'' THEN automatic_run_id ELSE ? END,
		    pending_wake=0, enabled=0,
		    review_status=CASE WHEN review_status='running' THEN '' ELSE review_status END,
		    updated_at=MAX(updated_at+1,?)
		WHERE thread_id=? AND (automatic_run_id<>'' OR ?<>'')`,
		Args: []any{prepRunID, timeToInt64(now), id, prepRunID}}
}

// PRWakeProjection runs inside the notification's run + outbox transaction.
// The engine holds the thread lock across validation and commit.
func PRWakeProjection(a protocol.PRAutopilot, runID string, keys []string, cursor string, now time.Time) sqlite.Statement {
	handled := append(a.HandledWakeKeys, keys...)
	if len(handled) > 20 {
		handled = handled[len(handled)-20:]
	}
	raw, _ := json.Marshal(handled)
	return sqlite.Statement{SQL: `UPDATE pr_autopilot SET automatic_run_id=?, pending_wake=0,
		wake_generation=wake_generation+1, handled_wake_keys_json=?, feedback_cursor=?,
		turns_on_head=turns_on_head+1,automatic_turns=automatic_turns+1,updated_at=MAX(updated_at+1,?)
		WHERE thread_id=?`, Args: []any{runID, string(raw), cursor, timeToInt64(now), a.ThreadID}}
}
