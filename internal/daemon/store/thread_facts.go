package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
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
	RunID     string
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
	rows, err := s.readQuery(ctx, `SELECT m.thread_id, json_extract(m.payload_json, '$.runId'), m.role, json_extract(m.payload_json, '$.status'), json_extract(m.payload_json, '$.usage') IS NOT NULL, m.updated_at
		FROM json_each(?) j JOIN remote_messages_replica m ON m.thread_id = j.value
		AND m.id = (SELECT id FROM remote_messages_replica WHERE thread_id = j.value ORDER BY created_at DESC, id DESC LIMIT 1)`, string(raw))
	if err != nil {
		return nil, err
	}
	out := make(map[string]LastMessage, len(rows.Values))
	for _, r := range rows.Values {
		out[asString(r[0])] = LastMessage{asString(r[1]), protocol.MessageRole(asString(r[2])), asString(r[3]), asBool(r[4]), asTime(r[5])}
	}
	return out, nil
}

// MessagesWaitingHere returns which of the threads have messages that wait on the
// hub for their machine, and whether those will go by themselves.
func (s *Store) MessagesWaitingHere(ctx context.Context, ids []string) (map[string]protocol.MessageWait, error) {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.readQuery(ctx, `SELECT thread_id, MAX(error = '') FROM waiting_messages WHERE thread_id IN (SELECT value FROM json_each(?)) GROUP BY thread_id`, string(raw))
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

// AskingCrew returns which crew told their Captain last that they need it, and
// have had no answer since: no message of the user or the Captain, and no run
// after the one that asked. captains has the Captain of each crew thread.
func (s *Store) AskingCrew(ctx context.Context, captains map[string]string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(captains) == 0 {
		return out, nil
	}
	raw, err := json.Marshal(slices.Collect(maps.Keys(captains)))
	if err != nil {
		return nil, err
	}
	rows, err := s.readQuery(ctx, `SELECT thread_id, target_id, created_at, json_type(payload_json, '$.message') IS NOT NULL, json_extract(payload_json, '$.message.state')
		FROM crew_inbox WHERE thread_id IN (SELECT value FROM json_each(?)) AND NOT (id >= 'end:' AND id < 'end;') ORDER BY created_at, id`, string(raw))
	if err != nil {
		return nil, err
	}
	type question struct {
		Thread  string `json:"thread"`
		Captain string `json:"captain"`
		At      int64  `json:"at"`
		runs    int    // that ended since
	}
	open := map[string]*question{}
	for _, r := range rows.Values {
		id := asString(r[0])
		switch q := open[id]; {
		case !asBool(r[3]): // the end of a run
			if q != nil {
				q.runs++
			}
		case asString(r[1]) != captains[id]:
		case asString(r[4]) == "needs_you":
			open[id] = &question{Thread: id, Captain: captains[id], At: asInt64(r[2])}
		default:
			delete(open, id)
		}
	}
	var asked []*question
	for _, q := range open {
		if q.runs < 2 {
			asked = append(asked, q)
		}
	}
	if len(asked) == 0 {
		return out, nil
	}
	if raw, err = json.Marshal(asked); err != nil {
		return nil, err
	}
	rows, err = s.readQuery(ctx, `WITH a AS (SELECT json_extract(value, '$.thread') AS thread_id, json_extract(value, '$.captain') AS captain_id, json_extract(value, '$.at') AS at FROM json_each(?))
		SELECT thread_id FROM a WHERE
			NOT EXISTS (SELECT 1 FROM messages m WHERE m.thread_id = a.thread_id AND m.role = 'user' AND m.created_at > a.at)
			AND NOT EXISTS (SELECT 1 FROM remote_messages_replica m WHERE m.thread_id = a.thread_id AND m.role = 'user' AND m.created_at > a.at)
			AND NOT EXISTS (SELECT 1 FROM turn_items i WHERE i.thread_id = a.thread_id AND i.kind = 'notification' AND i.sub_thread_id = a.captain_id AND i.created_at > a.at)
			AND NOT EXISTS (SELECT 1 FROM remote_turn_items_replica i WHERE i.thread_id = a.thread_id AND i.created_at > a.at
				AND json_extract(i.payload_json, '$.kind') = 'notification' AND json_extract(i.payload_json, '$.subThreadId') = a.captain_id)`, string(raw))
	if err != nil {
		return nil, err
	}
	for _, r := range rows.Values {
		out[asString(r[0])] = true
	}
	return out, nil
}
