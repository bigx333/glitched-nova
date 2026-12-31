package store

import (
	"context"
	"encoding/json"
	"time"

	"glitched-nova/internal/protocol"
)

// What the hub knows of threads apart from their own rows. None of it is stored
// for this: it is read from the copies, the messages and the reports there are.

// RemoteThreadCopies returns the stored copies of the threads of other machines.
func (s *Store) RemoteThreadCopies(ctx context.Context, ids []string) (map[string]protocol.Thread, error) {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.readQuery(ctx, `SELECT thread_id, host_id, thread_json FROM remote_threads_replica WHERE thread_id IN (SELECT value FROM json_each(?))`, string(raw))
	if err != nil {
		return nil, err
	}
	out := make(map[string]protocol.Thread, len(rows.Values))
	for _, r := range rows.Values {
		var th protocol.Thread
		if json.Unmarshal([]byte(asString(r[2])), &th) == nil && th.ID != "" {
			th.HostID = asString(r[1])
			out[asString(r[0])] = th
		}
	}
	return out, nil
}

// LastMessage is how the hub's copy of a chat ends.
type LastMessage struct {
	Role      protocol.MessageRole
	Status    string
	HasUsage  bool // An agent's message gets it with the end of its turn.
	UpdatedAt time.Time
}

// LastRemoteMessages returns the last message in the hub's copy of each chat.
func (s *Store) LastRemoteMessages(ctx context.Context, ids []string) (map[string]LastMessage, error) {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.readQuery(ctx, `SELECT m.thread_id, m.role, json_extract(m.payload_json, '$.status'), json_extract(m.payload_json, '$.usage') IS NOT NULL, m.updated_at
		FROM json_each(?) j JOIN remote_messages_replica m ON m.thread_id = j.value
		AND m.id = (SELECT id FROM remote_messages_replica WHERE thread_id = j.value ORDER BY created_at DESC, id DESC LIMIT 1)`, string(raw))
	if err != nil {
		return nil, err
	}
	out := make(map[string]LastMessage, len(rows.Values))
	for _, r := range rows.Values {
		out[asString(r[0])] = LastMessage{protocol.MessageRole(asString(r[1])), asString(r[2]), asBool(r[3]), asTime(r[4])}
	}
	return out, nil
}

// MessagesWaitingHere returns the threads with messages that wait on the hub for
// their machine, and whether those will go by themselves.
func (s *Store) MessagesWaitingHere(ctx context.Context) (map[string]protocol.MessageWait, error) {
	rows, err := s.readQuery(ctx, `SELECT thread_id, MAX(error = '') FROM waiting_messages GROUP BY thread_id`)
	if err != nil {
		return nil, err
	}
	out := make(map[string]protocol.MessageWait, len(rows.Values))
	for _, r := range rows.Values {
		out[asString(r[0])] = protocol.MessageHeld
		if asBool(r[1]) {
			out[asString(r[0])] = protocol.MessageComing
		}
	}
	return out, nil
}

// AskingCrew returns which of the threads told a thread on this machine last that
// they need it, and have had no answer since: no message of the user or of the
// one asked, and no run after the one that asked.
func (s *Store) AskingCrew(ctx context.Context, ids []string) (map[string]bool, error) {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.readQuery(ctx, `WITH news AS (
			SELECT thread_id, target_id, created_at, json_extract(payload_json, '$.message.state') AS state, json_type(payload_json, '$.run') IS NOT NULL AS ran
			FROM crew_inbox WHERE thread_id IN (SELECT value FROM json_each(?)) AND NOT (id >= 'end:' AND id < 'end;')),
		asks AS (SELECT * FROM news n WHERE state = 'needs_you'
			AND NOT EXISTS (SELECT 1 FROM news m WHERE m.thread_id = n.thread_id AND m.state IS NOT NULL AND m.created_at > n.created_at)
			AND (SELECT COUNT(*) FROM news m WHERE m.thread_id = n.thread_id AND m.ran AND m.created_at > n.created_at) < 2)
		SELECT thread_id FROM asks a WHERE
			NOT EXISTS (SELECT 1 FROM messages m WHERE m.thread_id = a.thread_id AND m.role = 'user' AND m.created_at > a.created_at)
			AND NOT EXISTS (SELECT 1 FROM remote_messages_replica m WHERE m.thread_id = a.thread_id AND m.role = 'user' AND m.created_at > a.created_at)
			AND NOT EXISTS (SELECT 1 FROM turn_items i WHERE i.thread_id = a.thread_id AND i.kind = 'notification' AND i.sub_thread_id = a.target_id AND i.created_at > a.created_at)
			AND NOT EXISTS (SELECT 1 FROM remote_turn_items_replica i WHERE i.thread_id = a.thread_id AND i.created_at > a.created_at
				AND json_extract(i.payload_json, '$.kind') = 'notification' AND json_extract(i.payload_json, '$.subThreadId') = a.target_id)`, string(raw))
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows.Values))
	for _, r := range rows.Values {
		out[asString(r[0])] = true
	}
	return out, nil
}
