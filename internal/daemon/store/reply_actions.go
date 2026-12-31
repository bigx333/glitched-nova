package store

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	maxReplyActionsPerCall    = 12
	maxReplyActionsPerThread  = 200
	maxReplyActionLabelRunes  = 80
	maxReplyActionPromptRunes = 32000
	maxReplyActionErrorRunes  = 300
)

const replyActionColumns = `id, thread_id, message_id, run_id, ordinal, label, prompt, target, model_id, cwd,
	state, started_thread_id, started_at, error, created_at, updated_at`

func scanReplyAction(r []any) protocol.ReplyAction {
	return protocol.ReplyAction{
		ID:              asString(r[0]),
		ThreadID:        asString(r[1]),
		MessageID:       asString(r[2]),
		RunID:           asString(r[3]),
		Ordinal:         asInt(r[4]),
		Label:           asString(r[5]),
		Prompt:          asString(r[6]),
		Target:          protocol.ReplyActionTarget(asString(r[7])),
		ModelID:         asString(r[8]),
		Cwd:             asString(r[9]),
		State:           protocol.ReplyActionState(asString(r[10])),
		StartedThreadID: asString(r[11]),
		StartedAt:       asTimePtr(r[12]),
		Error:           asString(r[13]),
		CreatedAt:       asTime(r[14]),
		UpdatedAt:       asTime(r[15]),
	}
}

func normalizeReplyActionInput(in protocol.ReplyActionInput) (protocol.ReplyActionInput, error) {
	in.Label = strings.Join(strings.Fields(in.Label), " ")
	if in.Label == "" {
		return in, fmt.Errorf("%w: reply action label is required", ErrInvalidInput)
	}
	if utf8.RuneCountInString(in.Label) > maxReplyActionLabelRunes {
		return in, fmt.Errorf("%w: reply action label exceeds %d characters", ErrInvalidInput, maxReplyActionLabelRunes)
	}
	in.Prompt = strings.TrimSpace(in.Prompt)
	if in.Prompt == "" {
		return in, fmt.Errorf("%w: reply action prompt is required", ErrInvalidInput)
	}
	if utf8.RuneCountInString(in.Prompt) > maxReplyActionPromptRunes {
		return in, fmt.Errorf("%w: reply action prompt exceeds %d characters", ErrInvalidInput, maxReplyActionPromptRunes)
	}
	if !in.Target.Valid() {
		return in, fmt.Errorf("%w: invalid reply action target %q", ErrInvalidInput, in.Target)
	}
	in.ModelID = strings.TrimSpace(in.ModelID)
	in.Cwd = strings.TrimSpace(in.Cwd)
	return in, nil
}

// CreateReplyActions attaches inputs to a reply in threadID. messageID and
// runID may name a reply that is not flushed yet. Ordinals continue from the
// reply's existing actions so repeated calls keep their order.
func (s *Store) CreateReplyActions(ctx context.Context, threadID, messageID, runID string, inputs []protocol.ReplyActionInput) ([]protocol.ReplyAction, error) {
	if threadID == "" {
		return nil, fmt.Errorf("%w: threadId is required", ErrInvalidInput)
	}
	if len(inputs) == 0 || len(inputs) > maxReplyActionsPerCall {
		return nil, fmt.Errorf("%w: reply actions must number 1 to %d", ErrInvalidInput, maxReplyActionsPerCall)
	}
	normalized := make([]protocol.ReplyActionInput, len(inputs))
	for i, in := range inputs {
		n, err := normalizeReplyActionInput(in)
		if err != nil {
			return nil, err
		}
		normalized[i] = n
	}

	var out []protocol.ReplyAction
	err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		rows, err := w.Query(ctx, `SELECT
			(SELECT COUNT(*) FROM threads WHERE id = ?),
			(SELECT COUNT(*) FROM reply_actions WHERE thread_id = ?),
			(SELECT COALESCE(MAX(ordinal), -1) FROM reply_actions WHERE thread_id = ? AND message_id = ?)`,
			threadID, threadID, threadID, messageID)
		if err != nil {
			return err
		}
		row := rows.Values[0]
		if asInt(row[0]) == 0 {
			return ErrNotFound
		}
		if asInt(row[1])+len(normalized) > maxReplyActionsPerThread {
			return fmt.Errorf("%w: a thread holds at most %d reply actions", ErrInvalidInput, maxReplyActionsPerThread)
		}
		nextOrdinal := asInt(row[2]) + 1

		now := nowUTC()
		nowNS := timeToInt64(now)
		out = make([]protocol.ReplyAction, len(normalized))
		stmts := make([]sqlite.Statement, len(normalized))
		for i, in := range normalized {
			a := protocol.ReplyAction{
				ID:        "act_" + uuid.NewString(),
				ThreadID:  threadID,
				MessageID: messageID,
				RunID:     runID,
				Ordinal:   nextOrdinal + i,
				Label:     in.Label,
				Prompt:    in.Prompt,
				Target:    in.Target,
				ModelID:   in.ModelID,
				Cwd:       in.Cwd,
				State:     protocol.ReplyActionStateReady,
				CreatedAt: now,
				UpdatedAt: now,
			}
			out[i] = a
			stmts[i] = sqlite.Statement{
				SQL: `INSERT INTO reply_actions (` + replyActionColumns + `)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', NULL, '', ?, ?)`,
				Args: []any{
					a.ID, a.ThreadID, a.MessageID, a.RunID, int64(a.Ordinal), a.Label, a.Prompt, string(a.Target),
					a.ModelID, a.Cwd, string(a.State), nowNS, nowNS,
				},
			}
		}
		_, err = w.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetReplyAction returns one reply action or ErrNotFound.
func (s *Store) GetReplyAction(ctx context.Context, id string) (protocol.ReplyAction, error) {
	var out protocol.ReplyAction
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		out, err = getReplyActionConn(ctx, reader, id)
		return err
	})
	return out, err
}

// ListReplyActions returns a thread's reply actions, or one message's when
// messageID is set, ordered by (created_at, ordinal, id).
func (s *Store) ListReplyActions(ctx context.Context, threadID, messageID string) ([]protocol.ReplyAction, error) {
	if threadID == "" {
		return nil, fmt.Errorf("%w: threadId is required", ErrInvalidInput)
	}
	var out []protocol.ReplyAction
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		var err error
		out, err = listReplyActionsConn(ctx, reader, threadID, messageID)
		return err
	})
	return out, err
}

func listReplyActionsConn(ctx context.Context, conn *sqlite.DB, threadID, messageID string) ([]protocol.ReplyAction, error) {
	query := `SELECT ` + replyActionColumns + ` FROM reply_actions WHERE thread_id = ?`
	args := []any{threadID}
	if messageID != "" {
		query += ` AND message_id = ?`
		args = append(args, messageID)
	}
	rows, err := conn.Query(ctx, query+` ORDER BY created_at, ordinal, id`, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.ReplyAction, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanReplyAction(r))
	}
	return out, nil
}

// listActiveReplyActionsConn returns threadID's reply actions excluding any
// bound to a message version that is no longer active (is_active = 0).
func listActiveReplyActionsConn(ctx context.Context, conn *sqlite.DB, threadID string) ([]protocol.ReplyAction, error) {
	rows, err := conn.Query(ctx, `SELECT `+replyActionColumns+` FROM reply_actions
		WHERE thread_id = ?
		  AND (message_id = '' OR NOT EXISTS (
		      SELECT 1 FROM messages m WHERE m.id = reply_actions.message_id AND m.is_active = 0
		  ))
		ORDER BY created_at, ordinal, id`, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.ReplyAction, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanReplyAction(r))
	}
	return out, nil
}

// MarkReplyActionStarted moves a ready or failed action to started and
// clears its error. An action already started is returned unchanged, so a
// repeated press never replaces its started thread.
func (s *Store) MarkReplyActionStarted(ctx context.Context, id, startedThreadID string, startedAt time.Time) (protocol.ReplyAction, error) {
	if startedThreadID == "" {
		return protocol.ReplyAction{}, fmt.Errorf("%w: startedThreadId is required", ErrInvalidInput)
	}
	return s.transitionReplyAction(ctx, id, func(updatedNS int64) sqlite.Statement {
		return sqlite.Statement{
			SQL: `UPDATE reply_actions SET state = ?, started_thread_id = ?, started_at = ?, error = '', updated_at = ?
				WHERE id = ?`,
			Args: []any{string(protocol.ReplyActionStateStarted), startedThreadID, timeToInt64(startedAt), updatedNS, id},
		}
	})
}

// MarkReplyActionFailed moves a ready or failed action to failed with errMsg,
// cut to 300 characters. An action already started is returned unchanged.
func (s *Store) MarkReplyActionFailed(ctx context.Context, id, errMsg string) (protocol.ReplyAction, error) {
	errMsg = strings.TrimSpace(errMsg)
	if utf8.RuneCountInString(errMsg) > maxReplyActionErrorRunes {
		errMsg = string([]rune(errMsg)[:maxReplyActionErrorRunes])
	}
	return s.transitionReplyAction(ctx, id, func(updatedNS int64) sqlite.Statement {
		return sqlite.Statement{
			SQL:  `UPDATE reply_actions SET state = ?, error = ?, updated_at = ? WHERE id = ?`,
			Args: []any{string(protocol.ReplyActionStateFailed), errMsg, updatedNS, id},
		}
	})
}

// transitionReplyAction applies the update built by next to a non-started
// action. UpdatedAt strictly increases so clients merging snapshots with
// protocol.ReplyActionSupersedes always take the transition.
func (s *Store) transitionReplyAction(ctx context.Context, id string, next func(updatedNS int64) sqlite.Statement) (protocol.ReplyAction, error) {
	var out protocol.ReplyAction
	err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		cur, err := getReplyActionConn(ctx, w, id)
		if err != nil {
			return err
		}
		if cur.State == protocol.ReplyActionStateStarted {
			out = cur
			return nil
		}
		updated := nowUTC()
		if !updated.After(cur.UpdatedAt) {
			updated = cur.UpdatedAt.Add(time.Nanosecond)
		}
		stmt := next(timeToInt64(updated))
		if _, err := w.Execute(ctx, stmt.SQL, stmt.Args...); err != nil {
			return err
		}
		out, err = getReplyActionConn(ctx, w, id)
		return err
	})
	return out, err
}

func getReplyActionConn(ctx context.Context, conn *sqlite.DB, id string) (protocol.ReplyAction, error) {
	rows, err := conn.Query(ctx, `SELECT `+replyActionColumns+` FROM reply_actions WHERE id = ?`, id)
	if err != nil {
		return protocol.ReplyAction{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.ReplyAction{}, ErrNotFound
	}
	return scanReplyAction(rows.Values[0]), nil
}

// attachReplyActions sets each message's Actions from actions, which arrive
// ordered. An action whose MessageID is not in messages falls back to the
// last assistant message of its RunID.
func attachReplyActions(messages []protocol.Message, actions []protocol.ReplyAction) {
	byID := make(map[string]int, len(messages))
	lastAssistantByRun := make(map[string]int)
	for i, m := range messages {
		byID[m.ID] = i
		if m.Role == protocol.RoleAssistant && m.RunID != "" && !m.IsCutOffNote() {
			lastAssistantByRun[m.RunID] = i
		}
	}
	for _, a := range actions {
		i, ok := byID[a.MessageID]
		if !ok || a.MessageID == "" {
			if a.RunID == "" {
				continue
			}
			if i, ok = lastAssistantByRun[a.RunID]; !ok {
				continue
			}
		}
		messages[i].Actions = append(messages[i].Actions, a)
	}
}
