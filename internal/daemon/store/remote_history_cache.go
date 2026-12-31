package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

const maxReplicatedRemoteMessages = 2000

// replicaMessage is a message in the hub's copy of a chat.
type replicaMessage struct {
	protocol.Message
	// AfterGap says that the copy misses the messages right before this one.
	AfterGap bool `json:"afterGap,omitempty"`
}

const replicaGap = `json_extract(payload_json, '$.afterGap') = 1`

// RecordedThreadHost returns the machine on record for a thread, or "". A machine
// that the hub no longer knows, not even as a deleted one, has none.
func (s *Store) RecordedThreadHost(ctx context.Context, threadID string) (string, error) {
	rows, err := s.readQuery(ctx, `SELECT host_id FROM remote_threads_replica WHERE thread_id = ?1
		AND (EXISTS (SELECT 1 FROM hosts WHERE id = host_id) OR EXISTS (SELECT 1 FROM deleted_machines d WHERE d.host_id = remote_threads_replica.host_id))`, strings.TrimSpace(threadID))
	if err != nil || len(rows.Values) == 0 {
		return "", err
	}
	return asString(rows.Values[0][0]), nil
}

// RecordThreadHost puts hostID on record for a thread if no machine is yet, and
// returns the one that is, or "" if hostID's copies are closed. This and the two below are all that write it, and only
// PassToFork changes it.
func (s *Store) RecordThreadHost(ctx context.Context, threadID, hostID string) (string, error) {
	if err := s.lockWriter(); err != nil {
		return "", err
	}
	defer s.writeMu.Unlock()
	owner, err := s.RecordedThreadHost(ctx, threadID)
	if err != nil || owner != "" {
		return cmp.Or(owner, hostID), err
	}
	if closed, err := s.replicaClosed(ctx, hostID, threadID); err != nil || closed {
		return "", err
	}
	_, err = s.writer.Execute(ctx, `INSERT INTO remote_threads_replica (thread_id, host_id, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(thread_id) DO UPDATE SET host_id = excluded.host_id`, threadID, hostID, timeToInt64(nowUTC()))
	return hostID, err
}

// PassToFork puts hostID on record for a thread that it has now, if the provider
// deleted the machine on record, and the hub had made hostID as a fork of it.
func (s *Store) PassToFork(ctx context.Context, threadID, hostID string) (bool, error) {
	if err := s.lockWriter(); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	if closed, err := s.replicaClosed(ctx, hostID, threadID); err != nil || closed {
		return false, err // The fork, or its thread, was deleted since.
	}
	// Without high_seq, a kept chat stays until that of the fork is read in full.
	res, err := s.writer.Execute(ctx, `UPDATE remote_threads_replica SET host_id = ?2, high_seq = 0 WHERE thread_id = ?1
		AND NOT EXISTS (SELECT 1 FROM deleted_machines WHERE host_id = ?2)
		AND host_id = (SELECT d.host_id FROM hosts h JOIN deleted_machines d ON d.confirmed AND d.host_id =
			json_extract(CASE WHEN json_valid(h.sandbox_json) THEN h.sandbox_json END, '$.forkedFrom') WHERE h.id = ?2)`, threadID, hostID)
	return err == nil && res.Changes > 0, err
}

// UpsertRemoteThreadReplicaMeta persists a remote/sandbox thread's metadata
// into the hub's normalized replica table without touching its replicated
// messages or history sync cursor.
func (s *Store) UpsertRemoteThreadReplicaMeta(ctx context.Context, hostID string, th protocol.Thread) error {
	threadID := strings.TrimSpace(th.ID)
	hostID = strings.TrimSpace(hostID)
	if threadID == "" || hostID == "" {
		return nil
	}
	stmt, err := threadMetaStatement(hostID, threadID, th)
	if err != nil {
		return err
	}
	if err := s.lockWriter(); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	if closed, err := s.replicaClosed(ctx, hostID, threadID); err != nil || closed {
		return err
	}
	if owner, err := s.RecordedThreadHost(ctx, threadID); err != nil || owner != "" && owner != hostID {
		return err
	}
	_, err = s.writer.Execute(ctx, stmt.SQL, stmt.Args...)
	return err
}

func threadMetaStatement(hostID, threadID string, th protocol.Thread) (sqlite.Statement, error) {
	th = th.ToStore()
	th.HostID, th.Title = hostID, ThreadTitle(th.Title)
	kind := string(th.Kind)
	if kind == "" {
		kind = string(protocol.ThreadKindThread)
	}
	raw, err := json.Marshal(th)
	if err != nil {
		return sqlite.Statement{}, fmt.Errorf("marshal remote thread replica: %w", err)
	}
	updatedAt := th.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = nowUTC()
	}
	return sqlite.Statement{SQL: `INSERT INTO remote_threads_replica
		(thread_id, host_id, parent_thread_id, captain_id, kind, title, thread_json, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(thread_id) DO UPDATE SET
			host_id = excluded.host_id,
			parent_thread_id = CASE WHEN excluded.parent_thread_id <> '' THEN excluded.parent_thread_id ELSE remote_threads_replica.parent_thread_id END,
			captain_id = CASE WHEN excluded.captain_id <> '' THEN excluded.captain_id ELSE remote_threads_replica.captain_id END,
			kind = CASE WHEN excluded.kind <> '' THEN excluded.kind ELSE remote_threads_replica.kind END,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE remote_threads_replica.title END,
			thread_json = excluded.thread_json,
			updated_at = MAX(remote_threads_replica.updated_at, excluded.updated_at)`,
		Args: []any{threadID, hostID, strings.TrimSpace(th.ParentThreadID), strings.TrimSpace(th.CaptainID),
			kind, th.Title, string(raw), timeToInt64(updatedAt)},
	}, nil
}

// GetRemoteThreadReplica returns a replicated remote/sandbox thread record by ID.
func (s *Store) GetRemoteThreadReplica(ctx context.Context, threadID string) (protocol.Thread, bool, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return protocol.Thread{}, false, nil
	}
	rows, err := s.readQuery(ctx, `SELECT host_id, thread_json FROM remote_threads_replica WHERE thread_id = ?`, threadID)
	if err != nil {
		return protocol.Thread{}, false, err
	}
	if len(rows.Values) == 0 || len(rows.Values[0]) < 2 {
		return protocol.Thread{}, false, nil
	}
	hostID := strings.TrimSpace(asString(rows.Values[0][0]))
	raw := strings.TrimSpace(asString(rows.Values[0][1]))
	if raw == "" || raw == "{}" {
		return protocol.Thread{}, false, nil
	}
	var th protocol.Thread
	if err := json.Unmarshal([]byte(raw), &th); err != nil || th.ID == "" {
		return protocol.Thread{}, false, nil
	}
	if th.HostID == "" {
		th.HostID = hostID
	}
	return th, true, nil
}

// ListRemoteThreadChildrenReplica returns replicated child threads for parentThreadID.
func (s *Store) ListRemoteThreadChildrenReplica(ctx context.Context, parentThreadID string) ([]protocol.Thread, error) {
	parentThreadID = strings.TrimSpace(parentThreadID)
	if parentThreadID == "" {
		return nil, nil
	}
	rows, err := s.readQuery(ctx, `SELECT host_id, thread_json FROM remote_threads_replica
		WHERE parent_thread_id = ? ORDER BY updated_at DESC`, parentThreadID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Thread, 0, len(rows.Values))
	for _, r := range rows.Values {
		if len(r) < 2 {
			continue
		}
		var th protocol.Thread
		if err := json.Unmarshal([]byte(asString(r[1])), &th); err != nil || th.ID == "" {
			continue
		}
		if th.HostID == "" {
			th.HostID = strings.TrimSpace(asString(r[0]))
		}
		out = append(out, th)
	}
	return out, nil
}

// UpsertRemoteThreadHistoryCache persists a remote thread's messages and turn
// items into the hub's normalized SQLite replica tables in a single transaction.
// When res.Unchanged is true, only the sync cursor and timestamp are refreshed.
func (s *Store) UpsertRemoteThreadHistoryCache(ctx context.Context, hostID string, p protocol.MessageListParams, res protocol.MessageListResult) error {
	return s.upsertRemoteHistory(ctx, hostID, p, res, false)
}

// AddToRemoteThreadHistoryCache is UpsertRemoteThreadHistoryCache for the last
// copy of a thread: what the hub has already stays, even if its host lacks it.
func (s *Store) AddToRemoteThreadHistoryCache(ctx context.Context, hostID string, p protocol.MessageListParams, res protocol.MessageListResult) error {
	return s.upsertRemoteHistory(ctx, hostID, p, res, true)
}

func (s *Store) upsertRemoteHistory(ctx context.Context, hostID string, p protocol.MessageListParams, res protocol.MessageListResult, onlyAdd bool) error {
	threadID := strings.TrimSpace(p.ThreadID)
	hostID = strings.TrimSpace(hostID)
	if threadID == "" || hostID == "" {
		return nil
	}

	now := timeToInt64(nowUTC())

	if err := s.lockWriter(); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	if closed, err := s.replicaClosed(ctx, hostID, threadID); err != nil || closed {
		return err
	}
	if owner, err := s.RecordedThreadHost(ctx, threadID); err != nil || owner != "" && owner != hostID {
		return err
	}

	if res.Unchanged {
		if p.SinceSeq <= 0 {
			return nil
		}
		_, err := s.writer.Execute(ctx, `UPDATE remote_threads_replica
			SET high_seq = CASE WHEN ? > high_seq THEN ? ELSE high_seq END,
			    history_synced_at = ?
			WHERE thread_id = ? AND history_synced_at > 0 AND high_seq = ?`,
			res.HighSeq, res.HighSeq, now, threadID, p.SinceSeq,
		)
		return err
	}

	if res.HighSeq > 0 {
		// Two reads can end in the wrong order. The older one must not win, nor
		// bring back messages that a rollback removed in between.
		rows, err := s.readQuery(ctx, `SELECT 1 FROM remote_threads_replica
			WHERE thread_id = ? AND host_id = ? AND history_synced_at > 0 AND high_seq > ?`, threadID, hostID, res.HighSeq)
		if err != nil {
			return err
		}
		if len(rows.Values) > 0 {
			return nil
		}
	}

	requests := res.Requests
	if requests == nil {
		requests = []protocol.RuntimeRequest{}
	}
	queue := res.Queue
	if queue == nil {
		queue = []protocol.QueuedMessage{}
	}
	if onlyAdd && p.BeforeID == "" {
		rows, err := s.readQuery(ctx, `SELECT queue_json FROM remote_threads_replica WHERE thread_id = ?`, threadID)
		if err != nil {
			return err
		}
		var had []protocol.QueuedMessage
		for _, r := range rows.Values {
			if err := json.Unmarshal([]byte(asString(r[0])), &had); err != nil {
				return fmt.Errorf("read replica queue: %w", err)
			}
		}
		for _, q := range had {
			// One that was sent meanwhile stays too: nothing tells it from a lost one.
			if !slices.ContainsFunc(queue, func(o protocol.QueuedMessage) bool { return o.ID == q.ID }) {
				queue = append(queue, q)
			}
		}
	}
	replyActions := res.ReplyActions
	if replyActions == nil {
		replyActions = []protocol.ReplyAction{}
	}
	reqsJSON, err := json.Marshal(requests)
	if err != nil {
		return fmt.Errorf("marshal replica requests: %w", err)
	}
	queueJSON, err := json.Marshal(queue)
	if err != nil {
		return fmt.Errorf("marshal replica queue: %w", err)
	}
	actionsJSON, err := json.Marshal(replyActions)
	if err != nil {
		return fmt.Errorf("marshal replica reply actions: %w", err)
	}

	// A page has no gaps itself. What comes before its first message stays as
	// known, and is missing if the copy didn't have that message.
	var first protocol.Message
	afterGap := false
	if len(res.Messages) > 0 {
		first = slices.MinFunc(res.Messages, func(a, b protocol.Message) int { return a.CreatedAt.Compare(b.CreatedAt) })
	}
	if first.ID != "" && res.HasMore {
		rows, err := s.readQuery(ctx, `SELECT `+replicaGap+` FROM remote_messages_replica WHERE thread_id = ? AND id = ?`, threadID, first.ID)
		if err != nil {
			return err
		}
		afterGap = len(rows.Values) == 0 || asBool(rows.Values[0][0])
	}
	if p.BeforeID != "" {
		rows, err := s.readQuery(ctx, `SELECT 1 FROM remote_messages_replica WHERE thread_id = ? AND id = ?`, threadID, p.BeforeID)
		if err != nil || len(rows.Values) == 0 {
			return err // nothing here that this page goes with
		}
	}

	stmts := make([]sqlite.Statement, 0, len(res.Messages)+len(res.TurnItems)+8)

	// Upsert metadata row (preserving existing thread_json/title if already recorded).
	if p.BeforeID == "" {
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO remote_threads_replica
				(thread_id, host_id, remote_has_more, high_seq, history_synced_at, requests_json, queue_json, reply_actions_json, active_run_id, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(thread_id) DO UPDATE SET
					host_id = excluded.host_id,
					remote_has_more = CASE
						WHEN remote_threads_replica.history_synced_at = 0 THEN excluded.remote_has_more
						WHEN excluded.remote_has_more = 0 THEN 0
						WHEN ? THEN 1
						ELSE remote_threads_replica.remote_has_more
					END,
					high_seq = CASE WHEN excluded.high_seq > 0 THEN excluded.high_seq ELSE remote_threads_replica.high_seq END,
					history_synced_at = excluded.history_synced_at,
					requests_json = excluded.requests_json,
					queue_json = excluded.queue_json,
					reply_actions_json = excluded.reply_actions_json,
					active_run_id = excluded.active_run_id,
					updated_at = MAX(remote_threads_replica.updated_at, excluded.updated_at)`,
			Args: []any{threadID, hostID, boolToInt(res.HasMore), res.HighSeq, now, string(reqsJSON), string(queueJSON), string(actionsJSON), strings.TrimSpace(res.ActiveRunID), now, afterGap},
		})
	} else {
		// Older-page load: NEVER advance the latest-page high_seq or history_synced_at,
		// because newer replies may have arrived since the latest page was synced.
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO remote_threads_replica
				(thread_id, host_id, remote_has_more, high_seq, history_synced_at, updated_at)
				VALUES (?, ?, ?, 0, 0, ?)
				ON CONFLICT(thread_id) DO UPDATE SET
					host_id = excluded.host_id,
					remote_has_more = excluded.remote_has_more`,
			Args: []any{threadID, hostID, boolToInt(res.HasMore), now},
		})
	}

	// If this is a complete authoritative latest-page snapshot (BeforeID == "" and !HasMore),
	// clear existing messages so rollbacks, compactions, and deletes never leave stale rows.
	if !onlyAdd && p.BeforeID == "" && !res.HasMore {
		stmts = append(stmts, sqlite.Statement{
			SQL:  `DELETE FROM remote_messages_replica WHERE thread_id = ?`,
			Args: []any{threadID},
		})
	} else if !onlyAdd && p.BeforeID == "" && res.HasMore && len(res.Messages) > 0 {
		// Partial latest-page refresh: keep older cached messages strictly before
		// the oldest message in this page, and replace the window from oldestIncoming onward
		// so edits/deletions within the latest page stay exact. A message of exactly
		// the same time may come before the page, so it stays, except after a gap,
		// where it would show on the wrong side.
		oldest := oldestMessageTime(res.Messages)
		stmts = append(stmts, sqlite.Statement{
			SQL:  `DELETE FROM remote_messages_replica WHERE thread_id = ? AND (created_at > ? OR ? AND created_at = ?)`,
			Args: []any{threadID, timeToInt64(oldest), afterGap, timeToInt64(oldest)},
		})
	}

	for _, m := range res.Messages {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		payload, merr := json.Marshal(replicaMessage{Message: m, AfterGap: afterGap && m.ID == first.ID})
		if merr != nil {
			return fmt.Errorf("marshal replica message %s: %w", m.ID, merr)
		}
		createdAt := timeToInt64(m.CreatedAt)
		updatedAt := timeToInt64(m.UpdatedAt)
		if updatedAt == 0 {
			updatedAt = createdAt
		}
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO remote_messages_replica (thread_id, id, host_id, role, text, created_at, updated_at, payload_json)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(thread_id, id) DO UPDATE SET
					host_id = excluded.host_id,
					role = excluded.role,
					text = excluded.text,
					created_at = excluded.created_at,
					updated_at = excluded.updated_at,
					payload_json = excluded.payload_json
				WHERE ? = '' OR excluded.updated_at >= remote_messages_replica.updated_at`,
			Args: []any{threadID, m.ID, hostID, string(m.Role), m.Text, createdAt, updatedAt, string(payload), p.BeforeID},
		})
	}

	// An older page also fills the gap before the message that it was asked from.
	// Newer text of its messages stays, so the marks change on their own.
	if p.BeforeID != "" {
		stmts = append(stmts, sqlite.Statement{
			SQL: `UPDATE remote_messages_replica SET payload_json = json_remove(payload_json, '$.afterGap')
				WHERE thread_id = ? AND ` + replicaGap + ` AND (id = ? OR created_at > ?
					AND created_at < (SELECT created_at FROM remote_messages_replica WHERE thread_id = ? AND id = ?))`,
			Args: []any{threadID, p.BeforeID, timeToInt64(first.CreatedAt), threadID, p.BeforeID},
		}, sqlite.Statement{
			SQL: `UPDATE remote_threads_replica SET remote_has_more = 1
				WHERE thread_id = ? AND EXISTS (SELECT 1 FROM remote_messages_replica WHERE thread_id = ? AND ` + replicaGap + `)`,
			Args: []any{threadID, threadID},
		})
	}

	// Cap total replicated messages per thread to newest maxReplicatedRemoteMessages.
	if !onlyAdd {
		stmts = append(stmts, sqlite.Statement{
			SQL: `DELETE FROM remote_messages_replica
			WHERE thread_id = ? AND id NOT IN (
				SELECT id FROM remote_messages_replica
				WHERE thread_id = ?
				ORDER BY created_at DESC, id DESC
				LIMIT ?
			)`,
			Args: []any{threadID, threadID, maxReplicatedRemoteMessages},
		})
	}

	// Turn items are page-scoped in ListMessages: merge items from every page
	// (protecting newer cached item versions and messages) and replace only items
	// covered by a latest-page refresh without dropping tools on retained older messages.
	if p.BeforeID == "" && !onlyAdd {
		if !res.HasMore {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `DELETE FROM remote_turn_items_replica WHERE thread_id = ?`,
				Args: []any{threadID},
			})
		} else if len(res.Messages) > 0 {
			oldest := oldestMessageTime(res.Messages)
			deleteIDs, err := s.remoteTurnItemIDsToReplace(ctx, threadID, res.Messages, oldest, afterGap)
			if err != nil {
				return err
			}
			for _, id := range deleteIDs {
				stmts = append(stmts, sqlite.Statement{
					SQL:  `DELETE FROM remote_turn_items_replica WHERE thread_id = ? AND id = ?`,
					Args: []any{threadID, id},
				})
			}
		}
	}

	if len(res.TurnItems) > 0 {
		var (
			allMsgsStale    bool
			existingItemMod map[string]time.Time
		)
		if p.BeforeID != "" {
			allMsgsStale, err = s.allRemoteMessagesStale(ctx, threadID, res.Messages)
			if err != nil {
				return err
			}
			existingItemMod, err = s.existingRemoteTurnItemUpdatedAt(ctx, threadID)
			if err != nil {
				return err
			}
		}
		for _, item := range res.TurnItems {
			if strings.TrimSpace(item.ID) == "" {
				continue
			}
			if p.BeforeID != "" {
				prevMod, exists := existingItemMod[item.ID]
				itemMod := turnItemUpdatedAt(item)
				if allMsgsStale {
					// Reject unseen or older/undated items from a stale older page,
					// while still letting a demonstrably newer item update win.
					if !exists || !itemMod.After(prevMod) {
						continue
					}
				} else if exists && prevMod.After(itemMod) {
					continue
				}
			}
			payload, ierr := json.Marshal(item)
			if ierr != nil {
				return fmt.Errorf("marshal replica turn item %s: %w", item.ID, ierr)
			}
			stmts = append(stmts, sqlite.Statement{
				SQL: `INSERT INTO remote_turn_items_replica (thread_id, id, host_id, created_at, payload_json)
					VALUES (?, ?, ?, ?, ?)
					ON CONFLICT(thread_id, id) DO UPDATE SET
						host_id = excluded.host_id,
						created_at = excluded.created_at,
						payload_json = excluded.payload_json`,
				Args: []any{threadID, item.ID, hostID, timeToInt64(item.CreatedAt), string(payload)},
			})
		}
	}

	_, err = s.writer.Transaction(ctx, stmts)
	if err != nil {
		return fmt.Errorf("upsert remote thread history replica: %w", err)
	}
	return nil
}

// GetRemoteThreadHistoryCache reads a replicated remote thread's history from
// the hub's normalized SQLite tables with indexed BeforeID/Limit pagination
// and SinceSeq fast-path.
func (s *Store) GetRemoteThreadHistoryCache(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, bool, error) {
	if c := p.BeforeItems; c != nil {
		p.BeforeID, p.Limit, p.PageTurnItems = c.BeforeID, c.Limit, true
	}
	threadID := strings.TrimSpace(p.ThreadID)
	if threadID == "" {
		return protocol.MessageListResult{}, false, nil
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 200
	}

	var (
		res   protocol.MessageListResult
		found bool
	)
	err := s.withReader(ctx, func(reader *sqlite.DB) error {
		metaRows, err := reader.Query(ctx, `SELECT high_seq, history_synced_at, requests_json, queue_json, reply_actions_json,
				COALESCE(active_run_id, '')
			FROM remote_threads_replica WHERE thread_id = ?`, threadID)
		if err != nil {
			return err
		}
		if len(metaRows.Values) == 0 || len(metaRows.Values[0]) < 6 {
			return nil
		}
		mr := metaRows.Values[0]
		highSeq := asInt64(mr[0])
		syncedAt := asInt64(mr[1])
		activeRunID := strings.TrimSpace(asString(mr[5]))
		if syncedAt == 0 {
			// Metadata-only row (no history synced yet).
			return nil
		}
		found = true

		if p.BeforeItems == nil && p.SinceSeq > 0 && p.BeforeID == "" && highSeq > 0 && p.SinceSeq >= highSeq {
			hasMore := false
			if moreRows, merr := reader.Query(ctx, `SELECT 1 FROM remote_messages_replica WHERE thread_id = ? LIMIT 1 OFFSET ?`, threadID, limit); merr == nil && len(moreRows.Values) > 0 {
				hasMore = true
			} else if gapRows, gerr := reader.Query(ctx, `SELECT 1 FROM remote_messages_replica WHERE thread_id = ? AND `+replicaGap+` LIMIT 1`, threadID); gerr == nil && len(gapRows.Values) > 0 {
				hasMore = true
			}
			res = protocol.MessageListResult{
				HasMore:   hasMore,
				HighSeq:   highSeq,
				Cached:    true,
				Unchanged: true,
			}
			return nil
		}

		var (
			beforeCreated int64
			hasBefore     bool
		)
		if p.BeforeID != "" {
			bRows, berr := reader.Query(ctx, `SELECT created_at FROM remote_messages_replica WHERE thread_id = ? AND id = ?`, threadID, p.BeforeID)
			if berr != nil {
				return berr
			}
			if len(bRows.Values) > 0 {
				beforeCreated = asInt64(bRows.Values[0][0])
				hasBefore = true
			} else {
				res = protocol.MessageListResult{Messages: []protocol.Message{}, HighSeq: highSeq, Cached: true}
				return nil
			}
		}

		var msgRows sqlite.Rows
		if hasBefore {
			msgRows, err = reader.Query(ctx, `SELECT payload_json FROM remote_messages_replica
				WHERE thread_id = ? AND (created_at < ? OR (created_at = ? AND id < ?))
				ORDER BY created_at DESC, id DESC LIMIT ?`, threadID, beforeCreated, beforeCreated, p.BeforeID, limit+1)
		} else if c := p.BeforeItems; c != nil && c.ThroughID != "" {
			msgRows, err = reader.Query(ctx, `SELECT payload_json FROM remote_messages_replica
				WHERE thread_id = ? AND (created_at, id) <=
					(SELECT created_at, id FROM remote_messages_replica WHERE thread_id = ? AND id = ?)
				ORDER BY created_at DESC, id DESC LIMIT ?`, threadID, threadID, c.ThroughID, limit+1)
		} else {
			msgRows, err = reader.Query(ctx, `SELECT payload_json FROM remote_messages_replica
				WHERE thread_id = ?
				ORDER BY created_at DESC, id DESC LIMIT ?`, threadID, limit+1)
		}
		if err != nil {
			return err
		}

		hasMore := len(msgRows.Values) > limit
		rawMsgs := msgRows.Values
		if hasMore {
			rawMsgs = rawMsgs[:limit]
		}
		messages := make([]protocol.Message, 0, len(rawMsgs))
		for _, row := range rawMsgs {
			var m replicaMessage
			if jerr := json.Unmarshal([]byte(asString(row[0])), &m); jerr == nil {
				messages = append(messages, m.Message)
			}
			if m.AfterGap {
				hasMore = true // but not right before this one
				break
			}
		}
		slices.Reverse(messages)

		itemRows, err := reader.Query(ctx, `SELECT payload_json FROM remote_turn_items_replica
			WHERE thread_id = ? ORDER BY created_at ASC, id ASC`, threadID)
		if err != nil {
			return err
		}
		allTurnItems := make([]protocol.TurnItem, 0, len(itemRows.Values))
		for _, ir := range itemRows.Values {
			var item protocol.TurnItem
			if jerr := json.Unmarshal([]byte(asString(ir[0])), &item); jerr == nil {
				allTurnItems = append(allTurnItems, item)
			}
		}
		turnItems := allTurnItems
		if !p.AllTurnItems || p.PageTurnItems {
			turnItems = filterTurnItemsForPage(messages, allTurnItems, hasBefore, asTime(beforeCreated), hasMore, activeRunID)
		}

		var (
			requests     []protocol.RuntimeRequest
			queue        []protocol.QueuedMessage
			replyActions []protocol.ReplyAction
		)
		_ = json.Unmarshal([]byte(asString(mr[2])), &requests)
		_ = json.Unmarshal([]byte(asString(mr[3])), &queue)
		_ = json.Unmarshal([]byte(asString(mr[4])), &replyActions)

		var resActiveRunID string
		if !hasBefore {
			resActiveRunID = activeRunID
		}
		res = protocol.MessageListResult{
			Messages:     messages,
			TurnItems:    turnItems,
			Requests:     requests,
			Queue:        queue,
			ReplyActions: replyActions,
			ActiveRunID:  resActiveRunID,
			HasMore:      hasMore,
			HighSeq:      highSeq,
			Cached:       true,
		}
		if p.PageTurnItems || p.BeforeItems != nil {
			return pageReplicaItems(ctx, reader, &res, p)
		}
		return nil
	})
	return res, found, err
}

// turnItemUpdatedAt returns the effective modification timestamp of a TurnItem.
func turnItemUpdatedAt(it protocol.TurnItem) time.Time {
	if !it.UpdatedAt.IsZero() {
		return it.UpdatedAt
	}
	return it.CreatedAt
}

// remoteTurnItemIDsToReplace returns cached turn item IDs covered by a partial
// latest-page refresh, preserving items linked to messages retained before oldest.
// Queries only lightweight JSON fields via json_extract so large cached bodies
// are never decoded under the store write lock.
func (s *Store) remoteTurnItemIDsToReplace(ctx context.Context, threadID string, pageMsgs []protocol.Message, oldest time.Time, afterGap bool) ([]string, error) {
	itemRows, err := s.readQuery(ctx, `SELECT id, created_at,
		COALESCE(json_extract(payload_json, '$.messageId'), ''),
		COALESCE(json_extract(payload_json, '$.runId'), ''),
		COALESCE(json_extract(payload_json, '$.phase'), '')
		FROM remote_turn_items_replica WHERE thread_id = ?`, threadID)
	if err != nil || len(itemRows.Values) == 0 {
		return nil, err
	}
	oldestNS := timeToInt64(oldest)
	retRows, err := s.readQuery(ctx, `SELECT id, COALESCE(json_extract(payload_json, '$.runId'), '')
		FROM remote_messages_replica
		WHERE thread_id = ? AND NOT (created_at > ? OR ? AND created_at = ?)`,
		threadID, oldestNS, afterGap, oldestNS)
	if err != nil {
		return nil, err
	}
	retainedMsgs := make(map[string]bool, len(retRows.Values))
	retainedRuns := make(map[string]bool, len(retRows.Values))
	for _, r := range retRows.Values {
		retainedMsgs[asString(r[0])] = true
		if runID := asString(r[1]); runID != "" {
			retainedRuns[runID] = true
		}
	}
	pageMsgIDs := make(map[string]bool, len(pageMsgs))
	pageRunIDs := make(map[string]bool, len(pageMsgs))
	for _, m := range pageMsgs {
		if m.ID != "" {
			pageMsgIDs[m.ID] = true
		}
		if m.RunID != "" {
			pageRunIDs[m.RunID] = true
		}
	}
	var drop []string
	for _, r := range itemRows.Values {
		id := asString(r[0])
		createdNS := asInt64(r[1])
		msgID := asString(r[2])
		runID := asString(r[3])
		phase := protocol.TurnItemPhase(asString(r[4]))
		inWindow := createdNS > oldestNS || (afterGap && createdNS == oldestNS)
		switch {
		case msgID != "":
			if pageMsgIDs[msgID] || !retainedMsgs[msgID] {
				drop = append(drop, id)
			}
		case phase == protocol.TurnPhaseForming || phase == protocol.TurnPhaseRunning:
			drop = append(drop, id)
		case runID != "":
			if pageRunIDs[runID] || (!retainedRuns[runID] && inWindow) {
				drop = append(drop, id)
			}
		default:
			if inWindow {
				drop = append(drop, id)
			}
		}
	}
	return drop, nil
}

func (s *Store) allRemoteMessagesStale(ctx context.Context, threadID string, msgs []protocol.Message) (bool, error) {
	if len(msgs) == 0 {
		return false, nil
	}
	var minCreated, maxCreated int64
	for i, m := range msgs {
		ts := timeToInt64(m.CreatedAt)
		if i == 0 || ts < minCreated {
			minCreated = ts
		}
		if i == 0 || ts > maxCreated {
			maxCreated = ts
		}
	}
	rows, err := s.readQuery(ctx, `SELECT id, updated_at FROM remote_messages_replica
		WHERE thread_id = ? AND created_at >= ? AND created_at <= ?`, threadID, minCreated, maxCreated)
	if err != nil {
		return false, err
	}
	existing := make(map[string]int64, len(rows.Values))
	for _, r := range rows.Values {
		existing[asString(r[0])] = asInt64(r[1])
	}
	nonEmpty, stale := 0, 0
	for _, m := range msgs {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		nonEmpty++
		updatedAt := timeToInt64(m.UpdatedAt)
		if updatedAt == 0 {
			updatedAt = timeToInt64(m.CreatedAt)
		}
		if prev, ok := existing[m.ID]; ok && prev > updatedAt {
			stale++
		}
	}
	return nonEmpty > 0 && stale == nonEmpty, nil
}

func (s *Store) existingRemoteTurnItemUpdatedAt(ctx context.Context, threadID string) (map[string]time.Time, error) {
	rows, err := s.readQuery(ctx, `SELECT id, COALESCE(json_extract(payload_json, '$.updatedAt'), ''), created_at
		FROM remote_turn_items_replica WHERE thread_id = ?`, threadID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]time.Time, len(rows.Values))
	for _, r := range rows.Values {
		ts := asTime(r[2])
		if raw := asString(r[1]); raw != "" {
			if parsed, perr := time.Parse(time.RFC3339Nano, raw); perr == nil && !parsed.IsZero() {
				ts = parsed
			}
		}
		out[asString(r[0])] = ts
	}
	return out, nil
}

// filterTurnItemsForPage scopes cached turn items to the messages in a single
// returned page, matching Store.ListMessages' page-scoping rules.
func filterTurnItemsForPage(messages []protocol.Message, items []protocol.TurnItem, hasBefore bool, beforeTime time.Time, hasMore bool, activeRunID string) []protocol.TurnItem {
	if len(messages) == 0 {
		if hasBefore {
			return []protocol.TurnItem{}
		}
		return items
	}
	msgIDs := make(map[string]bool, len(messages))
	runIDs := make(map[string]bool, len(messages))
	var oldest time.Time
	for i, m := range messages {
		if m.ID != "" {
			msgIDs[m.ID] = true
		}
		if m.RunID != "" {
			runIDs[m.RunID] = true
		}
		if i == 0 || m.CreatedAt.Before(oldest) {
			oldest = m.CreatedAt
		}
	}
	out := make([]protocol.TurnItem, 0, len(items))
	for _, it := range items {
		switch {
		case !hasBefore && (it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning || (activeRunID != "" && it.RunID == activeRunID)):
			out = append(out, it)
		case it.MessageID != "":
			if msgIDs[it.MessageID] {
				out = append(out, it)
			}
		case it.RunID != "" && runIDs[it.RunID]:
			out = append(out, it)
		case it.CreatedAt.IsZero():
			if !hasBefore {
				out = append(out, it)
			}
		case !hasBefore:
			if !hasMore || !it.CreatedAt.Before(oldest) {
				out = append(out, it)
			}
		default:
			if it.CreatedAt.Before(beforeTime) && (!hasMore || !it.CreatedAt.Before(oldest)) {
				out = append(out, it)
			}
		}
	}
	return out
}

// GetRemoteThreadReplicaHighSeq returns the last synced HighSeq for threadID
// in the hub's normalized replica (0 if history hasn't been synced yet).
func (s *Store) GetRemoteThreadReplicaHighSeq(ctx context.Context, threadID string) int64 {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return 0
	}
	rows, err := s.readQuery(ctx, `SELECT high_seq, history_synced_at FROM remote_threads_replica WHERE thread_id = ?`, threadID)
	if err != nil || len(rows.Values) == 0 || len(rows.Values[0]) < 2 {
		return 0
	}
	if asInt64(rows.Values[0][1]) == 0 {
		return 0
	}
	return asInt64(rows.Values[0][0])
}

// LookupRemoteThreadHistoryCacheHost returns the hostID recorded in the remote
// replica for threadID, if any.
func (s *Store) LookupRemoteThreadHistoryCacheHost(ctx context.Context, threadID string) (string, bool, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return "", false, nil
	}
	rows, err := s.readQuery(ctx, `SELECT host_id FROM remote_threads_replica WHERE thread_id = ?`, threadID)
	if err != nil {
		return "", false, err
	}
	if len(rows.Values) == 0 || len(rows.Values[0]) == 0 {
		return "", false, nil
	}
	hostID := strings.TrimSpace(asString(rows.Values[0][0]))
	return hostID, hostID != "", nil
}

// RemoteThreadsMentioningVisual returns the remote threads whose replicated
// turn items name the visual id, as thread and host IDs, most recent first. A
// tool's output is JSON inside the item's JSON, so its quotes may be escaped.
func (s *Store) RemoteThreadsMentioningVisual(ctx context.Context, id string) ([][2]string, error) {
	rows, err := s.readQuery(ctx, `SELECT thread_id, host_id FROM remote_turn_items_replica
		WHERE instr(payload_json, ?) > 0 OR instr(payload_json, ?) > 0
		GROUP BY thread_id, host_id ORDER BY MAX(created_at) DESC`, `"`+id+`"`, `"`+id+`\"`)
	if err != nil {
		return nil, err
	}
	out := make([][2]string, 0, len(rows.Values))
	for _, row := range rows.Values {
		out = append(out, [2]string{asString(row[0]), asString(row[1])})
	}
	return out, nil
}

// RemoteThreadHistorySyncState reports what history has been replicated for a
// remote thread so background warmers can backfill missing or incomplete ranges.
type RemoteThreadHistorySyncState struct {
	SyncedAt      time.Time
	RemoteHasMore bool
	MessageCount  int
	OldestMsgID   string
	// GapMsgID is the newest message whose earlier ones are missing while the copy
	// has some from before them.
	GapMsgID string
}

// GetRemoteThreadHistorySyncState returns sync state and oldest replicated message
// ID for threadID so older-page backfill can resume cleanly.
func (s *Store) GetRemoteThreadHistorySyncState(ctx context.Context, threadID string) RemoteThreadHistorySyncState {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return RemoteThreadHistorySyncState{}
	}
	var st RemoteThreadHistorySyncState
	_ = s.withReader(ctx, func(reader *sqlite.DB) error {
		rows, err := reader.Query(ctx, `SELECT history_synced_at, remote_has_more FROM remote_threads_replica WHERE thread_id = ?`, threadID)
		if err != nil || len(rows.Values) == 0 || len(rows.Values[0]) < 2 {
			return err
		}
		if synced := asInt64(rows.Values[0][0]); synced > 0 {
			st.SyncedAt = int64ToTime(synced)
		}
		st.RemoteHasMore = asBool(rows.Values[0][1])

		cntRows, cerr := reader.Query(ctx, `SELECT COUNT(*) FROM remote_messages_replica WHERE thread_id = ?`, threadID)
		if cerr == nil && len(cntRows.Values) > 0 {
			st.MessageCount = asInt(cntRows.Values[0][0])
		}
		oldRows, oerr := reader.Query(ctx, `SELECT id FROM remote_messages_replica WHERE thread_id = ? ORDER BY created_at ASC, id ASC LIMIT 1`, threadID)
		if oerr == nil && len(oldRows.Values) > 0 {
			st.OldestMsgID = strings.TrimSpace(asString(oldRows.Values[0][0]))
		}
		if st.RemoteHasMore {
			gapRows, gerr := reader.Query(ctx, `SELECT id FROM remote_messages_replica WHERE thread_id = ? AND `+replicaGap+` ORDER BY created_at DESC, id DESC LIMIT 1`, threadID)
			if gerr == nil && len(gapRows.Values) > 0 {
				if id := strings.TrimSpace(asString(gapRows.Values[0][0])); id != st.OldestMsgID {
					st.GapMsgID = id
				}
			}
		}
		return nil
	})
	return st
}

// ListRemoteThreadHistoryCacheStatus returns per-thread sync status for all
// replicated threads belonging to hostID that have synced history.
func (s *Store) ListRemoteThreadHistoryCacheStatus(ctx context.Context, hostID string) (map[string]RemoteThreadHistorySyncState, error) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return nil, nil
	}
	rows, err := s.readQuery(ctx, `SELECT rt.thread_id, rt.history_synced_at, rt.remote_has_more,
			(SELECT COUNT(*) FROM remote_messages_replica rm WHERE rm.thread_id = rt.thread_id),
			CASE WHEN rt.remote_has_more THEN (SELECT rm.id FROM remote_messages_replica rm WHERE rm.thread_id = rt.thread_id AND `+replicaGap+`
				AND EXISTS (SELECT 1 FROM remote_messages_replica o WHERE o.thread_id = rm.thread_id AND (o.created_at, o.id) < (rm.created_at, rm.id))
				ORDER BY rm.created_at DESC, rm.id DESC LIMIT 1) END
		FROM remote_threads_replica rt
		WHERE rt.host_id = ? AND rt.history_synced_at > 0`, hostID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]RemoteThreadHistorySyncState, len(rows.Values))
	for _, r := range rows.Values {
		if len(r) < 5 {
			continue
		}
		tid := strings.TrimSpace(asString(r[0]))
		if tid == "" {
			continue
		}
		out[tid] = RemoteThreadHistorySyncState{
			SyncedAt:      int64ToTime(asInt64(r[1])),
			RemoteHasMore: asBool(r[2]),
			MessageCount:  asInt(r[3]),
			GapMsgID:      asString(r[4]),
		}
	}
	return out, nil
}

// ListRemoteThreadHistoryCacheTimestamps returns map[threadID]historySyncedAt
// for all replicated threads belonging to hostID that have synced history.
func (s *Store) ListRemoteThreadHistoryCacheTimestamps(ctx context.Context, hostID string) (map[string]time.Time, error) {
	status, err := s.ListRemoteThreadHistoryCacheStatus(ctx, hostID)
	if err != nil || status == nil {
		return nil, err
	}
	out := make(map[string]time.Time, len(status))
	for tid, st := range status {
		out[tid] = st.SyncedAt
	}
	return out, nil
}

// SearchRemoteThreadsReplica searches replicated remote/VM threads (by title or
// replicated message text) so global search finds sleeping VM conversations too.
// When hostID is non-empty, results are restricted to that host.
func (s *Store) SearchRemoteThreadsReplica(ctx context.Context, query string, kind protocol.ThreadKind, limit int) ([]protocol.Thread, error) {
	return s.SearchRemoteThreadsReplicaForHost(ctx, "", query, kind, limit)
}

// SearchRemoteThreadsReplicaForHost searches replicated remote/VM threads
// optionally filtered to hostID (empty means all replicated hosts).
func (s *Store) SearchRemoteThreadsReplicaForHost(ctx context.Context, hostID, query string, kind protocol.ThreadKind, limit int) ([]protocol.Thread, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	hostID = strings.TrimSpace(hostID)
	like := escapeLike(q)
	var (
		rows sqlite.Rows
		err  error
	)
	if hostID != "" {
		rows, err = s.readQuery(ctx, `SELECT rt.host_id, rt.thread_json
			FROM remote_threads_replica rt
			WHERE rt.host_id = ? AND rt.kind = ? AND rt.thread_json <> '{}' AND (
				rt.title LIKE ? ESCAPE '\' OR EXISTS (
					SELECT 1 FROM remote_messages_replica rm
					WHERE rm.thread_id = rt.thread_id AND rm.text LIKE ? ESCAPE '\'
				)
			)
			ORDER BY rt.updated_at DESC
			LIMIT ?`, hostID, string(kind), like, like, limit)
	} else {
		rows, err = s.readQuery(ctx, `SELECT rt.host_id, rt.thread_json
			FROM remote_threads_replica rt
			WHERE rt.kind = ? AND rt.thread_json <> '{}' AND (
				rt.title LIKE ? ESCAPE '\' OR EXISTS (
					SELECT 1 FROM remote_messages_replica rm
					WHERE rm.thread_id = rt.thread_id AND rm.text LIKE ? ESCAPE '\'
				)
			)
			ORDER BY rt.updated_at DESC
			LIMIT ?`, string(kind), like, like, limit)
	}
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Thread, 0, len(rows.Values))
	for _, r := range rows.Values {
		if len(r) < 2 {
			continue
		}
		var th protocol.Thread
		if err := json.Unmarshal([]byte(asString(r[1])), &th); err != nil || th.ID == "" {
			continue
		}
		if th.HostID == "" {
			th.HostID = strings.TrimSpace(asString(r[0]))
		}
		out = append(out, th)
	}
	return out, nil
}

// DeleteRemoteThreadHistoryCache removes a remote thread's replicated metadata,
// messages, turn items, and visuals from the hub store. It leaves those of the
// same thread on another host: a fork of a sandbox has the same threads.
func (s *Store) DeleteRemoteThreadHistoryCache(ctx context.Context, hostID, threadID string) error {
	return s.deleteThreadCopy(ctx, hostID, threadID, nil)
}

func (s *Store) deleteThreadCopy(ctx context.Context, hostID, threadID string, check func(*sqlite.DB) error) error {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil
	}
	if err := s.lockWriter(); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	if check != nil {
		if err := check(s.writer); err != nil {
			return err
		}
	}
	if s.deletedRemote == nil {
		s.deletedRemote = make(map[[2]string]bool)
	}
	s.deletedRemote[[2]string{hostID, threadID}] = true
	visuals, err := s.writer.Query(ctx, `SELECT storage_path FROM remote_visuals_replica WHERE thread_id = ? AND host_id = ?`, threadID, hostID)
	if err != nil {
		return err
	}
	args := []any{threadID, hostID}
	_, err = s.writer.Transaction(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM remote_messages_replica WHERE thread_id = ? AND host_id = ?`, Args: args},
		{SQL: `DELETE FROM remote_turn_items_replica WHERE thread_id = ? AND host_id = ?`, Args: args},
		{SQL: `DELETE FROM remote_threads_replica WHERE thread_id = ? AND host_id = ?`, Args: args},
		// Another machine can have a thread of the same ID, as a fork of a sandbox.
		{SQL: `DELETE FROM thread_reads WHERE thread_id = ?1 AND NOT EXISTS (SELECT 1 FROM remote_threads_replica WHERE thread_id = ?1) AND NOT EXISTS (SELECT 1 FROM threads WHERE id = ?1)`, Args: []any{threadID}},
		{SQL: `DELETE FROM remote_visuals_replica WHERE thread_id = ? AND host_id = ?`, Args: args},
	})
	if err != nil {
		return err
	}
	for _, row := range visuals.Values {
		_ = os.Remove(asString(row[0]))
	}
	return nil
}

// ClearRemoteThreadHistoryMessages clears only the replicated messages/turn items
// and resets the history sync cursor for threadID (preserving thread metadata),
// used after a compaction or rollback on hostID, unless another machine has the
// thread by now or the copies of hostID are closed: a deleted one's are all that is
// left of the chat.
func (s *Store) ClearRemoteThreadHistoryMessages(ctx context.Context, hostID, threadID string) error {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil
	}
	if err := s.lockWriter(); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	if owner, err := s.RecordedThreadHost(ctx, threadID); err != nil || owner != "" && owner != hostID {
		return err
	}
	if closed, err := s.replicaClosed(ctx, hostID, threadID); err != nil || closed {
		return err
	}
	_, err := s.writer.Transaction(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM remote_messages_replica WHERE thread_id = ?`, Args: []any{threadID}},
		{SQL: `DELETE FROM remote_turn_items_replica WHERE thread_id = ?`, Args: []any{threadID}},
		{SQL: `UPDATE remote_threads_replica SET high_seq = 0, history_synced_at = 0, remote_has_more = 0 WHERE thread_id = ?`, Args: []any{threadID}},
	})
	return err
}

// DeleteRemoteThreadHistoryCacheForHost removes all replicated threads, messages,
// and turn items belonging to hostID from the hub store.
func (s *Store) DeleteRemoteThreadHistoryCacheForHost(ctx context.Context, hostID string) error {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return nil
	}
	if err := s.lockWriter(); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	_, err := s.writer.Transaction(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM remote_messages_replica WHERE host_id = ?`, Args: []any{hostID}},
		{SQL: `DELETE FROM remote_turn_items_replica WHERE host_id = ?`, Args: []any{hostID}},
		{SQL: `DELETE FROM remote_threads_replica WHERE host_id = ?`, Args: []any{hostID}},
	})
	return err
}

func oldestMessageTime(msgs []protocol.Message) time.Time {
	oldest := msgs[0].CreatedAt
	for _, m := range msgs[1:] {
		if m.CreatedAt.Before(oldest) {
			oldest = m.CreatedAt
		}
	}
	return oldest
}
