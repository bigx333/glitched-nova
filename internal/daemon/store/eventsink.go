package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
)

// EffectTurnStart starts the turn of a run. Who claims it ends the run, or
// passes it on to the session that does.
const EffectTurnStart = "provider_turn.start"

// OutboxStatus tracks lifecycle state of a durable side-effect in effect_outbox.
type OutboxStatus string

const (
	OutboxStatusPending   OutboxStatus = "pending"
	OutboxStatusClaimed   OutboxStatus = "claimed"
	OutboxStatusCompleted OutboxStatus = "completed"
	OutboxStatusFailed    OutboxStatus = "failed"
	OutboxStatusRetired   OutboxStatus = "retired"
)

const (
	defaultEventReplayLimit = 128
	defaultOutboxMaxAttempt = 5
)

// StoredEvent is one durable row in the bounded replay event log.
type StoredEvent struct {
	Seq        int64           `json:"seq"`
	ThreadID   string          `json:"threadId,omitempty"`
	RunID      string          `json:"runId,omitempty"`
	EventType  string          `json:"eventType"`
	Payload    json.RawMessage `json:"payload"`
	OccurredAt time.Time       `json:"occurredAt"`
}

// EventInput describes an event to append atomically inside EventSink.Commit.
type EventInput struct {
	ThreadID   string
	RunID      string
	EventType  string
	Payload    json.RawMessage
	OccurredAt time.Time
	// HostID is the machine whose copy of the thread the event is about, or ""
	// for this one's.
	HostID string
	// OfDeletion records the event though the thread was deleted: it tells of that.
	OfDeletion bool
}

// CommandReceipt records mark-before-execute idempotence for a client command.
type CommandReceipt struct {
	CommandID   string    `json:"commandId"`
	ThreadID    string    `json:"threadId,omitempty"`
	CommandType string    `json:"commandType"`
	ResultSeq   int64     `json:"resultSeq"`
	Status      string    `json:"status"`
	Error       string    `json:"error,omitempty"`
	AcceptedAt  time.Time `json:"acceptedAt"`
}

// EffectInput describes a durable side effect enqueued atomically with a commit.
type EffectInput struct {
	ThreadID    string
	Kind        string
	Payload     json.RawMessage
	ReplaySafe  bool
	MaxAttempts int
	AvailableAt time.Time
}

// OutboxEffect is a persisted row in effect_outbox.
type OutboxEffect struct {
	ID          int64           `json:"id"`
	ThreadID    string          `json:"threadId,omitempty"`
	Kind        string          `json:"kind"`
	Payload     json.RawMessage `json:"payload"`
	ReplaySafe  bool            `json:"replaySafe"`
	Attempts    int             `json:"attempts"`
	MaxAttempts int             `json:"maxAttempts"`
	Status      OutboxStatus    `json:"status"`
	LastError   string          `json:"lastError,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
	AvailableAt time.Time       `json:"availableAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
}

// CommitRequest bundles projection mutations, domain events, optional idempotent
// command receipt, and durable outbox effects to apply in one SQLite transaction.
type CommitRequest struct {
	CommandID            string
	CommandType          string
	ThreadID             string
	RunUpdate            *RunUpdate
	ProjectionStatements []sqlite.Statement
	Events               []EventInput
	Effects              []EffectInput
	// TakeStart ends a run whose start nobody has claimed yet, and retires that
	// start. Whoever has claimed it ends the run instead, so then it does nothing.
	TakeStart *RunUpdate
	// AcceptedAt is the time of the receipt (default: now).
	AcceptedAt time.Time
}

// CommitResult reports the outcome of EventSink.Commit.
type CommitResult struct {
	Duplicate bool
	TookStart bool // See CommitRequest.TakeStart.
	Receipt   *CommandReceipt
	Events    []StoredEvent
	EffectIDs []int64
}

// EventSink commits orchestrator decisions atomically in a single SQLite
// transaction under Store.writeMu and manages event replay and effect outbox.
type EventSink struct {
	store *Store
}

// ReceiptStatement leaves the receipt of a command that is part of another commit.
func ReceiptStatement(commandID, threadID, commandType string, at time.Time) sqlite.Statement {
	return sqlite.Statement{
		SQL: `INSERT INTO command_receipts (command_id, thread_id, command_type, result_seq, status, error, accepted_at)
			      VALUES (?, ?, ?, COALESCE((SELECT MAX(seq) FROM events), 0), 'accepted', '', ?)`,
		Args: []any{commandID, threadID, commandType, timeToInt64(at)},
	}
}

// ReceiptOfChange is a ReceiptStatement that leaves none if the statement before it
// changed no row.
func ReceiptOfChange(commandID, threadID, commandType string, at time.Time) sqlite.Statement {
	return sqlite.Statement{
		SQL: `INSERT INTO command_receipts (command_id, thread_id, command_type, result_seq, status, error, accepted_at)
			      SELECT ?, ?, ?, COALESCE((SELECT MAX(seq) FROM events), 0), 'accepted', '', ? WHERE changes() > 0`,
		Args: []any{commandID, threadID, commandType, timeToInt64(at)},
	}
}

// NewEventSink returns an EventSink backed by store.
func NewEventSink(s *Store) *EventSink {
	return &EventSink{store: s}
}

// Commit executes a single atomic writer-locked commit:
//  1. If req.CommandID is non-empty, checks command_receipts first; if present,
//     returns Duplicate=true with the cached receipt without re-applying anything.
//  2. Applies ProjectionStatements, inserts Events, inserts the CommandReceipt,
//     and inserts EffectOutbox rows in ONE sqlite.DB.Transaction.
//
// Of a thread that was deleted it records neither events, which then have no
// Seq, nor effects: work that was still ending may commit some.
func (e *EventSink) Commit(ctx context.Context, req CommitRequest) (CommitResult, error) {
	if e.store.closed.Load() {
		return CommitResult{}, ErrClosed
	}

	e.store.writeMu.Lock()
	defer e.store.writeMu.Unlock()

	if e.store.closed.Load() || e.store.writer == nil {
		return CommitResult{}, ErrClosed
	}

	return e.commitLocked(ctx, req)
}

func (e *EventSink) commitLocked(ctx context.Context, req CommitRequest) (CommitResult, error) {
	if req.CommandID != "" {
		existing, err := queryReceiptConn(ctx, e.store.writer, req.CommandID)
		if err != nil {
			return CommitResult{}, err
		}
		if existing != nil {
			return CommitResult{
				Duplicate: true,
				Receipt:   existing,
			}, nil
		}
	}

	now := nowUTC()
	acceptedAt := req.AcceptedAt
	if acceptedAt.IsZero() {
		acceptedAt = now
	}

	stmts := make([]sqlite.Statement, 0, len(req.ProjectionStatements)+len(req.Events)+len(req.Effects)+1)
	if req.RunUpdate != nil {
		updates, err := req.RunUpdate.statements(ctx, e.store.writer, &req)
		if err != nil {
			return CommitResult{}, mapSQLiteError(err)
		}
		stmts = append(stmts, updates...)
	}
	took := false
	if u := req.TakeStart; u != nil {
		rows, err := e.store.writer.Query(ctx, `SELECT id FROM effect_outbox
			WHERE thread_id = ? AND kind = ? AND status = 'pending' AND json_extract(payload_json, '$.runId') = ?`, req.ThreadID, EffectTurnStart, u.ID)
		if err != nil {
			return CommitResult{}, mapSQLiteError(err)
		}
		if took = len(rows.Values) > 0; took {
			updates, err := u.statements(ctx, e.store.writer, &req)
			if err != nil {
				return CommitResult{}, mapSQLiteError(err)
			}
			stmts = append(append(stmts, updates...), sqlite.Statement{
				SQL:  `UPDATE effect_outbox SET status = ?, updated_at = ? WHERE id = ?`,
				Args: []any{string(OutboxStatusRetired), timeToInt64(now), rows.Values[0][0]},
			})
		}
	}
	stmts = append(stmts, req.ProjectionStatements...)

	recorded := false
	eventIndices := make([]int, 0, len(req.Events))
	preparedEvents := make([]StoredEvent, 0, len(req.Events))
	for _, ev := range req.Events {
		occ := ev.OccurredAt
		if occ.IsZero() {
			occ = now
		}
		payload := normalizeRawJSON(ev.Payload)
		threadID := ev.ThreadID
		if threadID == "" {
			threadID = req.ThreadID
		}
		preparedEvents = append(preparedEvents, StoredEvent{
			ThreadID:   threadID,
			RunID:      ev.RunID,
			EventType:  ev.EventType,
			Payload:    payload,
			OccurredAt: occ,
		})
		if e.store.deletedThreads[[2]string{ev.HostID, threadID}] && !ev.OfDeletion {
			eventIndices = append(eventIndices, -1)
			continue
		}
		recorded = true
		eventIndices = append(eventIndices, len(stmts))
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO events (thread_id, run_id, event_type, payload_json, occurred_at)
			      VALUES (?, ?, ?, ?, ?)`,
			Args: []any{threadID, ev.RunID, ev.EventType, string(payload), timeToInt64(occ)},
		})
	}

	// Capture current high-water seq in case this commit writes 0 events.
	var baseSeq int64
	if !recorded && req.CommandID != "" {
		rows, err := e.store.writer.Query(ctx, "SELECT COALESCE(MAX(seq), 0) FROM events")
		if err != nil {
			return CommitResult{}, mapSQLiteError(err)
		}
		if len(rows.Values) > 0 && len(rows.Values[0]) > 0 {
			baseSeq = asInt64(rows.Values[0][0])
		}
	}

	if req.CommandID != "" {
		cmdType := req.CommandType
		if cmdType == "" {
			cmdType = "command"
		}
		stmts = append(stmts, ReceiptStatement(req.CommandID, req.ThreadID, cmdType, acceptedAt))
	}

	effectIndices := make([]int, 0, len(req.Effects))
	for _, ef := range req.Effects {
		avail := ef.AvailableAt
		if avail.IsZero() {
			avail = now
		}
		maxAttempts := ef.MaxAttempts
		if maxAttempts <= 0 {
			maxAttempts = defaultOutboxMaxAttempt
		}
		payload := normalizeRawJSON(ef.Payload)
		threadID := ef.ThreadID
		if threadID == "" {
			threadID = req.ThreadID
		}
		if e.store.deletedThreads[[2]string{"", threadID}] {
			continue
		}
		effectIndices = append(effectIndices, len(stmts))
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO effect_outbox
			      (thread_id, kind, payload_json, replay_safe, attempts, max_attempts, status, last_error, created_at, available_at, updated_at)
			      VALUES (?, ?, ?, ?, 0, ?, ?, '', ?, ?, ?)`,
			Args: []any{
				threadID,
				ef.Kind,
				string(payload),
				boolToInt(ef.ReplaySafe),
				maxAttempts,
				string(OutboxStatusPending),
				timeToInt64(now),
				timeToInt64(avail),
				timeToInt64(now),
			},
		})
	}

	if len(stmts) == 0 {
		return CommitResult{Events: preparedEvents}, nil
	}

	results, err := e.store.writer.Transaction(ctx, stmts)
	if err != nil {
		return CommitResult{}, mapSQLiteError(err)
	}

	var resultSeq int64 = baseSeq
	for i, idx := range eventIndices {
		if idx < 0 {
			continue
		}
		seq := results[idx].LastInsertID
		preparedEvents[i].Seq = seq
		resultSeq = seq
	}

	effectIDs := make([]int64, len(effectIndices))
	for i, idx := range effectIndices {
		effectIDs[i] = results[idx].LastInsertID
	}

	out := CommitResult{
		Duplicate: false,
		TookStart: took,
		Events:    preparedEvents,
		EffectIDs: effectIDs,
	}
	if req.CommandID != "" {
		cmdType := req.CommandType
		if cmdType == "" {
			cmdType = "command"
		}
		out.Receipt = &CommandReceipt{
			CommandID:   req.CommandID,
			ThreadID:    req.ThreadID,
			CommandType: cmdType,
			ResultSeq:   resultSeq,
			Status:      "accepted",
			AcceptedAt:  acceptedAt,
		}
	}
	return out, nil
}

// GetReceipt looks up a command receipt by command_id. Returns (nil, nil) if absent.
func (e *EventSink) GetReceipt(ctx context.Context, commandID string) (*CommandReceipt, error) {
	if commandID == "" {
		return nil, nil
	}
	var receipt *CommandReceipt
	err := e.store.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		receipt, err = queryReceiptConn(ctx, reader, commandID)
		return err
	})
	return receipt, err
}

func queryReceiptConn(ctx context.Context, db *sqlite.DB, commandID string) (*CommandReceipt, error) {
	rows, err := db.Query(ctx, `SELECT command_id, thread_id, command_type, result_seq, status, error, accepted_at
		FROM command_receipts WHERE command_id = ?`, commandID)
	if err != nil {
		return nil, mapSQLiteError(err)
	}
	if len(rows.Values) == 0 {
		return nil, nil
	}
	r := rows.Values[0]
	return &CommandReceipt{
		CommandID:   asString(r[0]),
		ThreadID:    asString(r[1]),
		CommandType: asString(r[2]),
		ResultSeq:   asInt64(r[3]),
		Status:      asString(r[4]),
		Error:       asString(r[5]),
		AcceptedAt:  asTime(r[6]),
	}, nil
}

// HighWaterSeq returns the highest monotonic event sequence number currently persisted.
func (e *EventSink) HighWaterSeq(ctx context.Context) (int64, error) {
	rows, err := e.store.readQuery(ctx, "SELECT COALESCE(MAX(seq), 0) FROM events")
	if err != nil {
		return 0, err
	}
	if len(rows.Values) == 0 || len(rows.Values[0]) == 0 {
		return 0, nil
	}
	return asInt64(rows.Values[0][0]), nil
}

// ListEventsAfter returns ordered events strictly after afterSeq, optionally
// filtered by threadID. It enforces both limit and maxBytes budgets and reports
// truncated=true when additional matching events exceed either budget (signaling
// resume callers to fall back to a bounded snapshot).
func (e *EventSink) ListEventsAfter(ctx context.Context, threadID string, afterSeq int64, limit int, maxBytes int) ([]StoredEvent, bool, error) {
	if limit <= 0 {
		limit = defaultEventReplayLimit
	}
	// Fetch limit+1 rows so we know whether additional rows remain beyond limit.
	fetchLimit := limit + 1

	var query string
	var args []any
	if threadID != "" {
		query = `SELECT seq, thread_id, run_id, event_type, payload_json, occurred_at
		         FROM events
		         WHERE thread_id = ? AND seq > ?
		         ORDER BY seq ASC
		         LIMIT ?`
		args = []any{threadID, afterSeq, fetchLimit}
	} else {
		query = `SELECT seq, thread_id, run_id, event_type, payload_json, occurred_at
		         FROM events
		         WHERE seq > ?
		         ORDER BY seq ASC
		         LIMIT ?`
		args = []any{afterSeq, fetchLimit}
	}

	rows, err := e.store.readQuery(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}

	truncated := false
	events := make([]StoredEvent, 0, min(len(rows.Values), limit))
	totalBytes := 0

	for i, r := range rows.Values {
		if i >= limit {
			truncated = true
			break
		}
		ev := StoredEvent{
			Seq:        asInt64(r[0]),
			ThreadID:   asString(r[1]),
			RunID:      asString(r[2]),
			EventType:  asString(r[3]),
			Payload:    json.RawMessage(asString(r[4])),
			OccurredAt: asTime(r[5]),
		}
		evSize := len(ev.Payload) + len(ev.EventType) + len(ev.ThreadID) + len(ev.RunID) + 64
		if maxBytes > 0 && totalBytes+evSize > maxBytes {
			truncated = true
			break
		}
		totalBytes += evSize
		events = append(events, ev)
	}

	return events, truncated, nil
}

// PruneEvents enforces the bounded replay log by deleting events beyond the
// newest keepLast events (and, when olderThan > 0, only events older than
// now-olderThan). Projections remain authoritative.
func (e *EventSink) PruneEvents(ctx context.Context, keepLast int, olderThan time.Duration) (int64, error) {
	if keepLast < 0 {
		keepLast = 0
	}
	var deleted int64
	err := e.store.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		var cutoffSeq int64
		if keepLast > 0 {
			rows, err := writer.Query(ctx,
				`SELECT seq FROM events ORDER BY seq DESC LIMIT 1 OFFSET ?`, keepLast)
			if err != nil {
				return err
			}
			if len(rows.Values) == 0 {
				// Fewer than or equal to keepLast events exist; nothing to prune.
				return nil
			}
			cutoffSeq = asInt64(rows.Values[0][0])
		}

		var stmt sqlite.Statement
		switch {
		case keepLast > 0 && olderThan > 0:
			cutoffTime := timeToInt64(nowUTC().Add(-olderThan))
			stmt = sqlite.Statement{
				SQL:  `DELETE FROM events WHERE seq <= ? AND occurred_at < ?`,
				Args: []any{cutoffSeq, cutoffTime},
			}
		case keepLast > 0:
			stmt = sqlite.Statement{
				SQL:  `DELETE FROM events WHERE seq <= ?`,
				Args: []any{cutoffSeq},
			}
		case olderThan > 0:
			cutoffTime := timeToInt64(nowUTC().Add(-olderThan))
			stmt = sqlite.Statement{
				SQL:  `DELETE FROM events WHERE occurred_at < ?`,
				Args: []any{cutoffTime},
			}
		default:
			return nil
		}

		results, err := writer.Transaction(ctx, []sqlite.Statement{stmt})
		if err != nil {
			return err
		}
		if len(results) > 0 {
			deleted = results[0].Changes
		}
		return nil
	})
	return deleted, err
}

// ClaimOutboxEffects atomically claims up to limit pending effects whose
// available_at <= now for the exact threadID (pass "" to claim only global
// effects with thread_id = ”), incrementing attempts and transitioning them
// to OutboxStatusClaimed.
func (e *EventSink) ClaimOutboxEffects(ctx context.Context, threadID string, limit int, now time.Time) ([]OutboxEffect, error) {
	if limit <= 0 {
		limit = 16
	}
	if now.IsZero() {
		now = nowUTC()
	}
	nowNS := timeToInt64(now)

	var claimed []OutboxEffect
	err := e.store.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		query := `SELECT id, thread_id, kind, payload_json, replay_safe, attempts, max_attempts, status, last_error, created_at, available_at, updated_at
		          FROM effect_outbox
		          WHERE status = 'pending' AND available_at <= ? AND thread_id = ?
		          ORDER BY id ASC
		          LIMIT ?`
		args := []any{nowNS, threadID, limit}

		rows, err := writer.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return nil
		}

		stmts := make([]sqlite.Statement, 0, len(rows.Values))
		effects := make([]OutboxEffect, 0, len(rows.Values))
		for _, r := range rows.Values {
			ef := scanOutboxEffect(r)
			ef.Attempts++
			ef.Status = OutboxStatusClaimed
			ef.UpdatedAt = now
			effects = append(effects, ef)
			stmts = append(stmts, sqlite.Statement{
				SQL:  `UPDATE effect_outbox SET status = ?, attempts = ?, updated_at = ? WHERE id = ?`,
				Args: []any{string(OutboxStatusClaimed), ef.Attempts, nowNS, ef.ID},
			})
		}

		if _, err := writer.Transaction(ctx, stmts); err != nil {
			return err
		}
		claimed = effects
		return nil
	})
	return claimed, err
}

// CompleteOutboxEffect marks an outbox effect as completed.
func (e *EventSink) CompleteOutboxEffect(ctx context.Context, id int64) error {
	return e.finishOutboxEffect(ctx, id, OutboxStatusCompleted)
}

// RetireOutboxEffect records a skipped effect that should not be replayed.
func (e *EventSink) RetireOutboxEffect(ctx context.Context, id int64) error {
	return e.finishOutboxEffect(ctx, id, OutboxStatusRetired)
}

func (e *EventSink) finishOutboxEffect(ctx context.Context, id int64, status OutboxStatus) error {
	results, err := e.store.WriteTx(ctx, []sqlite.Statement{finishedEffect(id, status)})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func finishedEffect(id int64, status OutboxStatus) sqlite.Statement {
	return sqlite.Statement{
		SQL:  `UPDATE effect_outbox SET status = ?, last_error = '', updated_at = ? WHERE id = ?`,
		Args: []any{string(status), timeToInt64(nowUTC()), id},
	}
}

// FailOutboxEffect records a failed attempt on an outbox effect. If attempts <
// max_attempts and retryAfter >= 0, it returns the effect to pending status
// scheduled at now + retryAfter; otherwise it transitions permanently to failed.
func (e *EventSink) FailOutboxEffect(ctx context.Context, id int64, errMsg string, retryAfter time.Duration) error {
	now := nowUTC()
	nowNS := timeToInt64(now)

	return e.store.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT attempts, max_attempts FROM effect_outbox WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		attempts := asInt(rows.Values[0][0])
		maxAttempts := asInt(rows.Values[0][1])

		nextStatus := OutboxStatusFailed
		availNS := nowNS
		if retryAfter >= 0 && attempts < maxAttempts {
			nextStatus = OutboxStatusPending
			availNS = timeToInt64(now.Add(retryAfter))
		}

		_, err = writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL:  `UPDATE effect_outbox SET status = ?, last_error = ?, available_at = ?, updated_at = ? WHERE id = ?`,
				Args: []any{string(nextStatus), errMsg, availNS, nowNS, id},
			},
		})
		return err
	})
}

// RetireProcessBoundEffects performs startup crash recovery on effect_outbox:
//   - Retires all pending/claimed effects with replay_safe=0 (process-bound to a dead PID).
//   - Requeues any claimed effects with replay_safe=1 back to pending so EffectWorker replays them.
//
// Returns the count of retired process-bound effects.
func (e *EventSink) RetireProcessBoundEffects(ctx context.Context, reason string) (int64, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "retired after daemon restart (process-bound effect)"
	}
	nowNS := timeToInt64(nowUTC())
	results, err := e.store.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `UPDATE effect_outbox
			      SET status = ?, last_error = ?, updated_at = ?
			      WHERE replay_safe = 0 AND status IN ('pending', 'claimed')`,
			Args: []any{string(OutboxStatusRetired), reason, nowNS},
		},
		{
			SQL: `UPDATE effect_outbox
			      SET status = ?, available_at = ?, updated_at = ?
			      WHERE replay_safe = 1 AND status = 'claimed'`,
			Args: []any{string(OutboxStatusPending), nowNS, nowNS},
		},
	})
	if err != nil {
		return 0, err
	}
	if len(results) == 0 {
		return 0, nil
	}
	return results[0].Changes, nil
}

// LatestCheckpointStatus looks up the capture of the newest settled turn,
// never one for a previous run. The run and its optional capture commit
// together, so no matching job means none, even after a restart. A wait
// already stored its turn, though the run can end later. A run that a restart ended
// before its turn began changed nothing, so the one before it counts, if there is one.
func (e *EventSink) LatestCheckpointStatus(ctx context.Context, threadID string) (OutboxStatus, error) {
	rows, err := e.store.readQuery(ctx, `SELECT COALESCE((SELECT COALESCE(
		(SELECT status FROM effect_outbox WHERE thread_id = r.thread_id AND kind = ?
		 AND json_extract(payload_json, '$.runId') = r.id ORDER BY id DESC LIMIT 1),
		(SELECT 'completed' FROM checkpoints WHERE thread_id = r.thread_id AND run_id = r.id LIMIT 1),
		'retired')
		FROM runs r WHERE thread_id = ? AND status NOT IN ('starting', 'running')
		AND NOT EXISTS (SELECT 1 FROM effect_outbox s WHERE s.thread_id = r.thread_id AND s.kind = ?
			AND json_extract(s.payload_json, '$.runId') = r.id AND json_extract(s.payload_json, '$.neverBegan') = 1)
		ORDER BY ordinal DESC LIMIT 1), 'retired')
		FROM runs WHERE thread_id = ? AND status NOT IN ('starting', 'running') LIMIT 1`, EffectCheckpointCapture, threadID, EffectTurnStart, threadID)
	if err != nil || len(rows.Values) == 0 {
		return "", err
	}
	return OutboxStatus(asString(rows.Values[0][0])), nil
}

// unsent are the starts of a thread's runs whose agents haven't taken their turns, see
// StartSent. Those from before that was noted are among them only if a restart ended
// them before their turns began.
const unsent = ` FROM effect_outbox WHERE thread_id = ?` + unsentStart

const unsentStart = ` AND kind = '` + EffectTurnStart + `' AND (json_extract(payload_json, '$.unsent') = 1 OR json_extract(payload_json, '$.neverBegan') = 1)`

// UnsentStarts returns the starts of the thread's runs whose agents haven't taken their
// turns, by run ID.
func (s *Store) UnsentStarts(ctx context.Context, threadID string) (map[string]json.RawMessage, error) {
	rows, err := s.readQuery(ctx, `SELECT json_extract(payload_json, '$.runId'), payload_json`+unsent, threadID)
	if err != nil {
		return nil, err
	}
	starts := make(map[string]json.RawMessage, len(rows.Values))
	for _, r := range rows.Values {
		starts[asString(r[0])] = json.RawMessage(asString(r[1]))
	}
	return starts, nil
}

// StartSent notes whether the agent has taken the turn of a start.
func (s *Store) StartSent(ctx context.Context, startID int64, sent bool) error {
	change := `json_set(payload_json, '$.unsent', json('true'))`
	if sent {
		change = `json_remove(payload_json, '$.unsent')`
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE effect_outbox SET payload_json = ` + change + ` WHERE id = ?`, Args: []any{startID}}})
	return err
}

// StartTaken notes that the run by is to send what the run runID was to send.
func StartTaken(threadID, runID, by string) sqlite.Statement {
	return sqlite.Statement{
		SQL:  `UPDATE effect_outbox SET payload_json = json_set(payload_json, '$.takenBy', ?) WHERE thread_id = ? AND kind = ? AND json_extract(payload_json, '$.runId') = ?`,
		Args: []any{by, threadID, EffectTurnStart, runID},
	}
}

// HasUnfinishedEffect checks both states in one read so a claim or a retry
// can't move the effect out of sight between two queries.
func (e *EventSink) HasUnfinishedEffect(ctx context.Context, threadID, kind string) (bool, error) {
	rows, err := e.store.readQuery(ctx, `SELECT 1 FROM effect_outbox
		WHERE thread_id = ? AND kind = ? AND status IN ('pending', 'claimed') LIMIT 1`, threadID, kind)
	if err != nil {
		return false, err
	}
	return len(rows.Values) > 0, nil
}

// ListOutboxEffects returns outbox rows filtered optionally by threadID and status.
func (e *EventSink) ListOutboxEffects(ctx context.Context, threadID string, status OutboxStatus) ([]OutboxEffect, error) {
	var where []string
	var args []any
	if threadID != "" {
		where = append(where, "thread_id = ?")
		args = append(args, threadID)
	}
	if status != "" {
		where = append(where, "status = ?")
		args = append(args, string(status))
	}
	query := `SELECT id, thread_id, kind, payload_json, replay_safe, attempts, max_attempts, status, last_error, created_at, available_at, updated_at
	          FROM effect_outbox`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY id ASC"

	rows, err := e.store.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]OutboxEffect, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanOutboxEffect(r))
	}
	return out, nil
}

func scanOutboxEffect(r []any) OutboxEffect {
	return OutboxEffect{
		ID:          asInt64(r[0]),
		ThreadID:    asString(r[1]),
		Kind:        asString(r[2]),
		Payload:     json.RawMessage(asString(r[3])),
		ReplaySafe:  asBool(r[4]),
		Attempts:    asInt(r[5]),
		MaxAttempts: asInt(r[6]),
		Status:      OutboxStatus(asString(r[7])),
		LastError:   asString(r[8]),
		CreatedAt:   asTime(r[9]),
		AvailableAt: asTime(r[10]),
		UpdatedAt:   asTime(r[11]),
	}
}

func normalizeRawJSON(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return json.RawMessage("{}")
	}
	return json.RawMessage(trimmed)
}
