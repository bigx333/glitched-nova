package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// WaitingMessage is a message, or an answer to a card, that the hub keeps until
// the machine of its thread has it.
type WaitingMessage struct {
	HostID string
	Params protocol.MessageSendParams // CommandID is the ID of the message, too.
	Shown  protocol.QueuedMessage     // Error says why it could not be delivered.
	Sends  int                        // since the user last asked for it
	Agent  *AgentMessage              // set if an agent sent it; Params then has only the IDs, unless it is a Message
	Answer *WaitingAnswer             // set for the user's answer to a card; Params then has only the IDs
}

// WaitingAnswer is the user's answer to a card. One with credentials is only in
// the hub's memory: InMemory is set, and of the answer it has the decision.
type WaitingAnswer struct {
	protocol.RequestResolveParams
	InMemory bool `json:"inMemory,omitempty"`
}

// AgentMessage is what an agent tells a thread. If it can't be delivered, the
// sender is told and it waits no longer.
type AgentMessage struct {
	protocol.ThreadNotifyParams
	Crew    string `json:"crew,omitempty"`    // the Captain, if both are its crew or itself
	Sent    bool   `json:"sent"`              // the machine may have had it before
	Message bool   `json:"message,omitempty"` // sent as the user would, with Params
	Notice  bool   `json:"notice,omitempty"`  // Nova's own to a sender, which stays if it fails
}

// AccessChoice is an access that the user chose through the hub for a thread on
// another machine. An answer to a plan from before it doesn't replace it.
type AccessChoice struct {
	Mode protocol.PermissionMode // Empty if the thread got back what it had before plan mode.
	Done bool                    // Its machine has it for sure. Mode is empty until then.
}

// BeginAccessChoice notes that the user chose at that time, unless they did so
// again since. FinishAccessChoice follows once the machine has the choice.
func (s *Store) BeginAccessChoice(ctx context.Context, threadID string, at time.Time) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO access_choices (thread_id, chosen_at) VALUES (?, ?)
			ON CONFLICT(thread_id) DO UPDATE SET permission_mode = '', done = 0, chosen_at = excluded.chosen_at
			WHERE excluded.chosen_at > chosen_at`,
		Args: []any{threadID, timeToInt64(at)},
	}})
	return err
}

// FinishAccessChoice notes what the choice from that time was.
func (s *Store) FinishAccessChoice(ctx context.Context, threadID string, at time.Time, mode protocol.PermissionMode) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE access_choices SET permission_mode = ?, done = 1 WHERE thread_id = ? AND chosen_at = ?`, Args: []any{string(mode), threadID, timeToInt64(at)}}})
	return err
}

// AccessChoiceSince returns the user's last choice if it is newer than at, or nil.
func (s *Store) AccessChoiceSince(ctx context.Context, threadID string, at time.Time) (*AccessChoice, error) {
	rows, err := s.readQuery(ctx, `SELECT permission_mode, done FROM access_choices WHERE thread_id = ? AND chosen_at > ?`, threadID, timeToInt64(at))
	if err != nil || len(rows.Values) == 0 {
		return nil, err
	}
	r := rows.Values[0]
	return &AccessChoice{Mode: protocol.PermissionMode(asString(r[0])), Done: asInt(r[1]) != 0}, nil
}

// Wakes reports whether m is a reason to start its machine. Otherwise it goes with
// one that is, or once the machine is up.
func (m *WaitingMessage) Wakes() bool {
	return m.Agent == nil || !m.Agent.Notice && !m.Agent.NoWake
}

const wakes = `NOT (COALESCE(json_extract(params_json, '$.agent.notice'), 0) OR COALESCE(json_extract(params_json, '$.agent.noWake'), 0))`

type waitingParams struct {
	protocol.MessageSendParams
	Agent  *AgentMessage  `json:"agent,omitempty"`
	Answer *WaitingAnswer `json:"answer,omitempty"`
}

const isWaitingAnswer = `json_extract(params_json, '$.answer') IS NOT NULL`

// stays holds for what waits on after it failed: the user's messages and notices.
const stays = `COALESCE(json_extract(params_json, '$.agent.notice'), json_extract(params_json, '$.agent') IS NULL)`

// retryWaiting has the messages for a machine wait again. If a send failed, all
// of its thread stay until the user asks for threadID, which resets the count.
func retryWaiting(hostID, threadID string) sqlite.Statement {
	return sqlite.Statement{
		SQL: `UPDATE waiting_messages SET error = '', send_failed = 0, sends = CASE thread_id WHEN ?1 THEN 0 ELSE sends END
			WHERE host_id = ?2 AND (send_failed = 0 OR thread_id = ?1) AND (error = '' OR ` + stays + `)`,
		Args: []any{threadID, hostID},
	}
}

// AddWaitingMessage keeps m, unless it is kept already. One of the user has
// those that failed before it wait again.
func (s *Store) AddWaitingMessage(ctx context.Context, m WaitingMessage) error {
	if m.Answer != nil && len(m.Answer.Resolution.EnvValues) > 0 {
		return errors.New("credentials must not be stored with an answer that waits")
	}
	params, err := json.Marshal(waitingParams{m.Params, m.Agent, m.Answer})
	if err != nil {
		return err
	}
	shown, err := json.Marshal(m.Shown)
	if err != nil {
		return err
	}
	stmts := []sqlite.Statement{
		{SQL: `INSERT OR IGNORE INTO waiting_messages (id, thread_id, host_id, params_json, shown_json) VALUES (?, ?, ?, ?, ?)`,
			Args: []any{m.Params.CommandID, m.Params.ThreadID, m.HostID, string(params), string(shown)}},
	}
	if m.Agent == nil {
		stmts = append(stmts, retryWaiting(m.HostID, m.Params.ThreadID))
	}
	if m.Answer != nil {
		// The user is done with the card, unless the row is of another answer.
		drop := dropPush(m.Answer.ThreadID, m.Answer.ID)
		drop.SQL += ` AND EXISTS (SELECT 1 FROM waiting_messages WHERE id = ? AND thread_id = push_outbox.thread_id AND json_extract(params_json, '$.answer.id') = push_outbox.request_id)`
		drop.Args = append(drop.Args, m.Params.CommandID)
		stmts = append(stmts, drop)
	}
	_, err = s.WriteTx(ctx, stmts)
	return err
}

// WaitingMessages returns the messages that wait for a thread, oldest first.
func (s *Store) WaitingMessages(ctx context.Context, threadID string) ([]WaitingMessage, error) {
	return s.waitingMessages(ctx, `thread_id = ? ORDER BY seq`, threadID)
}

// WaitingAnswers returns the answers that wait for any thread, oldest first.
func (s *Store) WaitingAnswers(ctx context.Context) ([]WaitingMessage, error) {
	return s.waitingMessages(ctx, isWaitingAnswer+` ORDER BY seq`)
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

// WakingMessage is NextWaitingMessage among those that are a reason to start the machine.
func (s *Store) WakingMessage(ctx context.Context, hostID string) (*WaitingMessage, error) {
	list, err := s.waitingMessages(ctx, `host_id = ? AND error = '' AND `+wakes+` ORDER BY seq LIMIT 1`, hostID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// WaitingMessage returns the message with this ID, or nil.
func (s *Store) WaitingMessage(ctx context.Context, id string) (*WaitingMessage, error) {
	list, err := s.waitingMessages(ctx, `id = ?`, id)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

func (s *Store) waitingMessages(ctx context.Context, where string, args ...any) ([]WaitingMessage, error) {
	rows, err := s.readQuery(ctx, `SELECT id, host_id, params_json, shown_json, error, sends FROM waiting_messages WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	out := make([]WaitingMessage, 0, len(rows.Values))
	for _, r := range rows.Values {
		m := WaitingMessage{HostID: asString(r[1]), Sends: asInt(r[5])}
		var p waitingParams
		if err := json.Unmarshal([]byte(asString(r[2])), &p); err != nil {
			return nil, err
		}
		m.Params, m.Agent, m.Answer = p.MessageSendParams, p.Agent, p.Answer
		if err := json.Unmarshal([]byte(asString(r[3])), &m.Shown); err != nil {
			return nil, err
		}
		m.Params.CommandID, m.Shown.Error = asString(r[0]), asString(r[4])
		out = append(out, m)
	}
	return out, nil
}

// FailedAgentMessages returns those for a machine whose senders have to be told.
func (s *Store) FailedAgentMessages(ctx context.Context, hostID string) ([]WaitingMessage, error) {
	return s.waitingMessages(ctx, `host_id = ? AND error <> '' AND NOT `+stays+` ORDER BY seq`, hostID)
}

// FailAgentMessage notes why an agent's message could not be delivered. A notice
// has all its tries again when the machine is back.
func (s *Store) FailAgentMessage(ctx context.Context, id, reason string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE waiting_messages SET error = ?, sends = 0 WHERE id = ?`, Args: []any{reason, id}}})
	return err
}

// WaitingMessageHosts returns the machines with messages that haven't failed, or
// whose senders have to be told.
func (s *Store) WaitingMessageHosts(ctx context.Context) ([]string, error) {
	return s.waitingIDs(ctx, `SELECT DISTINCT host_id FROM waiting_messages WHERE error = '' OR NOT `+stays+``)
}

// ThreadsWaitingFor returns the threads with messages that wait for a machine.
func (s *Store) ThreadsWaitingFor(ctx context.Context, hostID string) ([]string, error) {
	return s.waitingIDs(ctx, `SELECT DISTINCT thread_id FROM waiting_messages WHERE host_id = ?`, hostID)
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

// FailWaitingMessages notes why the messages for a machine, or the user's to the
// thread whose send failed, could not be delivered. It returns the threads.
// An answer doesn't fail with the messages: their order doesn't matter to it.
func (s *Store) FailWaitingMessages(ctx context.Context, hostID, threadID, reason string) ([]string, error) {
	return s.updateWaiting(ctx, hostID, true, sqlite.Statement{
		SQL: `UPDATE waiting_messages SET error = ?1, send_failed = ?2 <> ''
			WHERE host_id = ?3 AND send_failed = 0 AND (?2 = '' OR ?2 = thread_id AND ` + stays + ` AND NOT ` + isWaitingAnswer + `)`,
		Args: []any{reason, threadID, hostID},
	})
}

// FailWaitingAnswer notes why sending the answer id failed.
func (s *Store) FailWaitingAnswer(ctx context.Context, id, reason string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE waiting_messages SET error = ?, send_failed = 1 WHERE id = ?`, Args: []any{reason, id}}})
	return err
}

// RetryWaitingMessages is retryWaiting, and returns the threads.
func (s *Store) RetryWaitingMessages(ctx context.Context, hostID, threadID string) ([]string, error) {
	return s.updateWaiting(ctx, hostID, false, retryWaiting(hostID, threadID))
}

// updateWaiting returns the threads with messages that have failed now, or not.
func (s *Store) updateWaiting(ctx context.Context, hostID string, failed bool, stmt sqlite.Statement) ([]string, error) {
	if _, err := s.WriteTx(ctx, []sqlite.Statement{stmt}); err != nil {
		return nil, err
	}
	return s.waitingIDs(ctx, `SELECT DISTINCT thread_id FROM waiting_messages WHERE host_id = ? AND (error <> '') = ?`, hostID, failed)
}

// CountWaitingSend notes that a message is about to be sent, and returns it.
func (s *Store) CountWaitingSend(ctx context.Context, id string) (*WaitingMessage, error) {
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE waiting_messages SET sends = sends + 1, params_json = json_replace(params_json, '$.agent.sent', json('true')) WHERE id = ?`, Args: []any{id}}}); err != nil {
		return nil, err
	}
	return s.WaitingMessage(ctx, id)
}

// WaitingMessageSentAs gives an agent's message the ID that its machine may know.
func (s *Store) WaitingMessageSentAs(ctx context.Context, id, sentAs string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE waiting_messages SET id = ?1, shown_json = json_set(shown_json, '$.id', ?1),
		params_json = json_replace(params_json, '$.agent.sent', json('true')) WHERE id = ?2`, Args: []any{sentAs, id}}})
	return err
}

func (s *Store) DeleteWaitingMessage(ctx context.Context, id string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM waiting_messages WHERE id = ?`, Args: []any{id}}})
	return err
}

// DeleteWaitingMessagesOf is for a thread that is gone from a machine.
func (s *Store) DeleteWaitingMessagesOf(ctx context.Context, hostID, threadID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM waiting_messages WHERE thread_id = ? AND host_id = ?`, Args: []any{threadID, hostID}},
		{SQL: `DELETE FROM access_choices WHERE thread_id = ?`, Args: []any{threadID}},
	})
	return err
}
