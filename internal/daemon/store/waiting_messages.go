package store

import (
	"context"
	"encoding/json"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// WaitingMessage is a message that the hub keeps until the machine of its
// thread has it.
type WaitingMessage struct {
	HostID string
	Params protocol.MessageSendParams // CommandID is the ID of the message, too.
	Shown  protocol.QueuedMessage     // Error says why it could not be delivered.
}

// AddWaitingMessage keeps m, unless it is kept already. Those for the same
// machine that failed wait again with it.
func (s *Store) AddWaitingMessage(ctx context.Context, m WaitingMessage) error {
	params, err := json.Marshal(m.Params)
	if err != nil {
		return err
	}
	shown, err := json.Marshal(m.Shown)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `INSERT OR IGNORE INTO waiting_messages (id, thread_id, host_id, params_json, shown_json) VALUES (?, ?, ?, ?, ?)`,
			Args: []any{m.Params.CommandID, m.Params.ThreadID, m.HostID, string(params), string(shown)}},
		{SQL: `UPDATE waiting_messages SET error = '' WHERE host_id = ?`, Args: []any{m.HostID}},
	})
	return err
}

// WaitingMessages returns the messages that wait for a thread, oldest first.
func (s *Store) WaitingMessages(ctx context.Context, threadID string) ([]WaitingMessage, error) {
	return s.waitingMessages(ctx, `thread_id = ? ORDER BY seq`, threadID)
}

// NextWaitingMessage returns the oldest message for a machine that hasn't
// failed, or nil.
func (s *Store) NextWaitingMessage(ctx context.Context, hostID string) (*WaitingMessage, error) {
	list, err := s.waitingMessages(ctx, `host_id = ? AND error = '' ORDER BY seq LIMIT 1`, hostID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

func (s *Store) waitingMessages(ctx context.Context, where string, args ...any) ([]WaitingMessage, error) {
	rows, err := s.readQuery(ctx, `SELECT id, host_id, params_json, shown_json, error FROM waiting_messages WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	out := make([]WaitingMessage, 0, len(rows.Values))
	for _, r := range rows.Values {
		m := WaitingMessage{HostID: asString(r[1])}
		if err := json.Unmarshal([]byte(asString(r[2])), &m.Params); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(asString(r[3])), &m.Shown); err != nil {
			return nil, err
		}
		m.Params.CommandID, m.Shown.Error = asString(r[0]), asString(r[4])
		out = append(out, m)
	}
	return out, nil
}

// WaitingMessageHosts returns the machines with messages that haven't failed.
func (s *Store) WaitingMessageHosts(ctx context.Context) ([]string, error) {
	return s.waitingIDs(ctx, `SELECT DISTINCT host_id FROM waiting_messages WHERE error = ''`)
}

func (s *Store) waitingIDs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows.Values {
		out = append(out, asString(r[0]))
	}
	return out, nil
}

// SetWaitingMessagesError notes why the messages for a machine, or only those
// of one thread there, could not be delivered. "" has them wait again. It
// returns their threads.
func (s *Store) SetWaitingMessagesError(ctx context.Context, hostID, threadID, reason string) ([]string, error) {
	const which = ` WHERE host_id = ? AND ? IN ('', thread_id)`
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE waiting_messages SET error = ?` + which, Args: []any{reason, hostID, threadID},
	}}); err != nil {
		return nil, err
	}
	return s.waitingIDs(ctx, `SELECT DISTINCT thread_id FROM waiting_messages`+which, hostID, threadID)
}

func (s *Store) DeleteWaitingMessage(ctx context.Context, id string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM waiting_messages WHERE id = ?`, Args: []any{id}}})
	return err
}

func (s *Store) DeleteWaitingMessagesOf(ctx context.Context, threadID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM waiting_messages WHERE thread_id = ?`, Args: []any{threadID}}})
	return err
}
