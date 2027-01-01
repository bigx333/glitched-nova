package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// AnswerState says where the user's answer to a card is on its way to the
// agent. It is stored with the answer, so a restart can't lose it.
type AnswerState string

const (
	// AnswerNone is a card that owes the agent nothing, or not yet.
	AnswerNone AnswerState = ""
	// AnswerAwaited is a card whose tool call waits and collects the answer.
	AnswerAwaited AnswerState = "awaited"
	// AnswerOwed is an answer that is to reach the agent as soon as it can,
	// with a turn of its own if none runs.
	AnswerOwed AnswerState = "owed"
	// AnswerCarry is an answer that goes along with the next turn but starts
	// none: a dismissed card, or what the user stopped. One that had been sent
	// by then keeps its answer_via, as the provider can still confirm it.
	AnswerCarry AnswerState = "carry"
	// AnswerSent is an answer given to the run (with its start, or by a tool
	// call that collected it) or steer in answer_via, which
	// the provider hasn't confirmed. So is one on its way to the agent's own
	// process, which has the card itself in answer_via.
	AnswerSent AnswerState = "sent"
	// AnswerDelivered is an answer that the agent has.
	AnswerDelivered AnswerState = "delivered"
	// AnswerLost is a card that closed because the daemon ended while its turn
	// waited. The user may not have seen that, so it still takes an answer.
	// A secret answer has it until the agent's process took it: if the daemon
	// ends before, nobody has the secret anymore.
	AnswerLost AnswerState = "lost"
	// AnswerWithdrawn is a card that is open again, as its answer left the chat before the
	// agent had it. It keeps that answer, for when the chat shows it again.
	AnswerWithdrawn AnswerState = "withdrawn"
)

const requestColumns = `id, thread_id, run_id, tool_call_id, kind, status, title, description,
	tool_name, command, target_path, env_file, questions_json, env_fields_json, resolution_json, created_at, resolved_at,
	reason, once_only, raw_input, files_json, (SELECT provider_id FROM runs WHERE id = runtime_requests.run_id)`

// sentToRun is the run that got an answer which is AnswerSent: the one that asked, if
// it was given to the agent's own process.
const sentToRun = `CASE answer_via WHEN runtime_requests.id THEN runtime_requests.run_id ELSE answer_via END`

// answerShown leaves out an answer whose message the chat doesn't show anymore, as after
// an edit. Like any message that the agent hasn't got, it isn't sent then, see
// RunOfShownMessage.
const answerShown = `NOT EXISTS (SELECT 1 FROM messages m WHERE m.id = 'ans_' || runtime_requests.id AND m.is_active = 0)`

// answerUnsent is an answer that the agent has yet to get, or to confirm.
const answerUnsent = `answer_state IN ('owed', 'carry', 'sent')`

// answerStateValue is what is stored of an answer's state, which it takes twice.
// An answer isn't left for a tool call that ended since the caller looked.
const answerStateValue = `CASE WHEN ? = 'awaited' AND answer_state != 'awaited' THEN 'owed' ELSE ? END`

// AnswerProjection stores the user's answer to a card. RequestAnswerState then
// says how it is to reach the agent. One stored as AnswerSent is for the agent's own
// process.
func AnswerProjection(id string, status protocol.RuntimeRequestStatus, resolutionJSON string, at time.Time, answer AnswerState) sqlite.Statement {
	return sqlite.Statement{
		SQL: `UPDATE runtime_requests SET status = ?, resolution_json = ?, resolved_at = ?, answer_state = ` + answerStateValue + `,
			answer_via = CASE ? WHEN 'sent' THEN id ELSE '' END WHERE id = ?`,
		Args: []any{string(status), resolutionJSON, at.UnixNano(), string(answer), string(answer), string(answer), id},
	}
}

// RequestAnswerState returns the state of a card's answer.
func (s *Store) RequestAnswerState(ctx context.Context, id string) (AnswerState, error) {
	rows, err := s.readQuery(ctx, `SELECT answer_state FROM runtime_requests WHERE id = ?`, id)
	if err != nil {
		return "", err
	}
	if len(rows.Values) == 0 {
		return "", ErrNotFound
	}
	return AnswerState(asString(rows.Values[0][0])), nil
}

// AnswerUnsent reports whether a card's answer is still to go out.
func (s *Store) AnswerUnsent(ctx context.Context, id string) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM runtime_requests WHERE id = ? AND `+answerUnsent+` AND `+answerShown, id)
	return len(rows.Values) > 0, err
}

// VersionShown is a version of a message that the chat shows now, with the cards whose
// unsent answers left the chat with the other version, or came back with this one.
type VersionShown struct {
	protocol.Message
	Reopened, Closed []protocol.RuntimeRequest
	// Expired can't be answered again: nobody waits for a permission anymore.
	Expired []protocol.RuntimeRequest
}

// moveCardsConn has the cards of a thread follow their answers, before the messages off
// leave the chat and those in on come back. An unsent answer that leaves opens its card
// again, unless it is a version of the message groupID itself: the other version answers
// the card then. If either comes back, the answer goes along with the next turn.
func (v *VersionShown) moveCardsConn(ctx context.Context, db *sqlite.DB, threadID, groupID string, off, on []string) ([]sqlite.Statement, error) {
	rows, err := db.Query(ctx, `SELECT id, version_group_id FROM messages WHERE thread_id = ?`, threadID)
	if err != nil {
		return nil, err
	}
	comes := make(map[string]bool) // By group: any version of an answer closes its card.
	for _, r := range rows.Values {
		if slices.Contains(on, asString(r[0])) {
			comes[asString(r[1])] = true
		}
	}
	cards := func(where string, want func(answer string) bool) (out []protocol.RuntimeRequest, err error) {
		rows, err := db.Query(ctx, `SELECT `+requestColumns+` FROM runtime_requests WHERE thread_id = ? AND `+where+` ORDER BY created_at ASC`, threadID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows.Values {
			if req := scanRuntimeRequest(r); want(protocol.AnswerMessageID(req.ID)) {
				out = append(out, req)
			}
		}
		return out, nil
	}
	leave, err := cards(answerUnsent+` AND EXISTS (SELECT 1 FROM messages m WHERE m.id = 'ans_' || runtime_requests.id AND m.is_active = 1)`,
		func(answer string) bool { return slices.Contains(off, answer) })
	if err != nil {
		return nil, err
	}
	back, err := cards(`answer_state = 'withdrawn'`, func(answer string) bool { return comes[answer] })
	if err != nil {
		return nil, err
	}
	now := nowUTC()
	var stmts []sqlite.Statement
	for _, req := range leave {
		id := protocol.AnswerMessageID(req.ID)
		switch {
		case slices.Contains(on, id):
		case id != groupID && (req.Kind == protocol.RequestKindClarify || req.Kind == protocol.RequestKindEnvRequest):
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE runtime_requests SET status = 'pending', answer_state = 'withdrawn', answer_via = '''' WHERE id = ?`, Args: []any{req.ID}})
			req.Status, req.Resolution, req.ResolvedAt = protocol.RequestStatusPending, nil, nil
			v.Reopened = append(v.Reopened, req)
		default:
			if id != groupID {
				v.Expired = append(v.Expired, req)
			}
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE runtime_requests SET answer_state = 'carry' WHERE id = ?`, Args: []any{req.ID}})
		}
	}
	for _, req := range back {
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE runtime_requests SET status = 'resolved', resolved_at = ?, answer_state = 'carry' WHERE id = ?`, Args: []any{timeToInt64(now), req.ID}})
		req.Status, req.ResolvedAt = protocol.RequestStatusResolved, &now
		v.Closed = append(v.Closed, req)
	}
	if len(v.Reopened)+len(v.Closed) > 0 {
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE threads SET updated_at = ?2, needs_attention = open.n, status = CASE
				WHEN active_run_id != '' THEN status WHEN open.n AND status = 'idle' THEN 'waiting' WHEN NOT open.n AND status = 'waiting' THEN 'idle' ELSE status END
			FROM (SELECT EXISTS (SELECT 1 FROM runtime_requests WHERE thread_id = ?1 AND status = 'pending') AS n) AS open WHERE id = ?1`,
			Args: []any{threadID, timeToInt64(now)}})
	}
	return stmts, nil
}

// SetAsideAnswer comes before a new answer to an open card, or its dismissal. It gives the
// message of a withdrawn answer an ID of its own, so that it doesn't stand for the new one.
func SetAsideAnswer(id string) sqlite.Statement {
	const other = ` = CASE %[1]s WHEN ?1 THEN ?2 ELSE %[1]s END`
	var set []string
	for _, column := range []string{"id", "parent_id", "edit_of_message_id", "version_group_id"} {
		set = append(set, column+fmt.Sprintf(other, column))
	}
	return sqlite.Statement{
		SQL: `UPDATE messages SET ` + strings.Join(set, ", ") + ` WHERE ?1 IN (id, parent_id, edit_of_message_id, version_group_id)
			AND thread_id = (SELECT thread_id FROM runtime_requests WHERE id = ?3 AND answer_state = 'withdrawn')`,
		Args: []any{protocol.AnswerMessageID(id), "msg_" + uuid.NewString(), id},
	}
}

// TakesLateAnswer reports whether a closed card is AnswerLost and its thread
// has not gone on since: each later run has only answers to cards of the same run.
func (s *Store) TakesLateAnswer(ctx context.Context, id string) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM runtime_requests card WHERE id = ? AND answer_state = 'lost' AND NOT EXISTS (
		SELECT 1 FROM runs WHERE thread_id = card.thread_id
			AND ordinal > (SELECT ordinal FROM runs WHERE id = card.run_id)
			AND (SELECT COALESCE(MIN(m.id IN (SELECT 'ans_' || r.id FROM runtime_requests r WHERE r.run_id = card.run_id)), 0) = 0
				FROM messages m WHERE m.run_id = runs.id AND m.role = 'user'))`, id)
	return len(rows.Values) > 0, err
}

// MoveRequestAnswer changes the state of a card's answer, if it is still from.
func (s *Store) MoveRequestAnswer(ctx context.Context, id string, from, to AnswerState) (bool, error) {
	return s.changeAnswers(ctx, `UPDATE runtime_requests SET answer_state = ?, answer_via = '' WHERE id = ? AND answer_state = ?`, string(to), id, string(from))
}

// CollectAnswer gives an awaited answer to a tool call of the run via.
func (s *Store) CollectAnswer(ctx context.Context, id, via string) (bool, error) {
	return s.changeAnswers(ctx, `UPDATE runtime_requests SET answer_state = 'sent', answer_via = ? WHERE id = ? AND answer_state = 'awaited'`, via, id)
}

// ReleaseAnswer takes an answer back from a tool call, of the run via, that
// waits no more or didn't get what it collected.
func (s *Store) ReleaseAnswer(ctx context.Context, id, via string) (bool, error) {
	return s.changeAnswers(ctx, `UPDATE runtime_requests SET answer_state = CASE answer_state WHEN 'carry' THEN 'carry' ELSE 'owed' END, answer_via = ''
		WHERE id = ? AND (answer_state = 'awaited' OR answer_state IN ('sent', 'carry') AND answer_via = ? AND answer_via != '')`, id, via)
}

// SettleSentAnswers changes the state of the answers given to the run or steer
// via. What would be owed again is carried if the user has stopped the thread.
func (s *Store) SettleSentAnswers(ctx context.Context, via string, to AnswerState) (bool, error) {
	return s.changeAnswers(ctx, `UPDATE runtime_requests SET answer_state = CASE WHEN answer_state = 'carry' AND ?1 = 'owed' THEN 'carry' ELSE ?1 END, answer_via = ''
		WHERE answer_via = ?2 AND answer_via != '' AND answer_state IN ('sent', 'carry')`, string(to), via)
}

// HasSentAnswers reports whether answers given to the run or steer via still
// wait for the provider's confirmation.
func (s *Store) HasSentAnswers(ctx context.Context, via string) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM runtime_requests WHERE answer_via = ? AND answer_state = 'sent' LIMIT 1`, via)
	return len(rows.Values) > 0, err
}

// HoldAnswers has the answers of a thread that the user stops wait for its next
// turn: those owed, those that a tool call hasn't collected, as the call ends
// with its turn, and those sent, unless the provider still confirms them.
func HoldAnswers(threadID string) sqlite.Statement {
	return sqlite.Statement{SQL: `UPDATE runtime_requests SET answer_state = 'carry' WHERE thread_id = ?
		AND (answer_state IN ('owed', 'sent') OR answer_state = 'awaited' AND status != 'pending')`, Args: []any{threadID}}
}

func (s *Store) changeAnswers(ctx context.Context, sql string, args ...any) (bool, error) {
	results, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: sql, Args: args}})
	if err != nil {
		return false, err
	}
	return len(results) > 0 && results[0].Changes > 0, nil
}

// AnswerSentProjection marks the card's answer as given to the run or steer via.
func AnswerSentProjection(id, via string) sqlite.Statement {
	return sqlite.Statement{SQL: `UPDATE runtime_requests SET answer_state = 'sent', answer_via = ? WHERE id = ?`, Args: []any{via, id}}
}

// OwedAnswers lists the thread's answers that are to start or join a turn now,
// oldest first.
func (s *Store) OwedAnswers(ctx context.Context, threadID string) ([]protocol.RuntimeRequest, error) {
	return s.queryRequests(ctx, `thread_id = ? AND answer_state = 'owed' AND `+answerShown, threadID)
}

// LostSecrets lists the cards of all threads whose secret answer is AnswerLost.
func (s *Store) LostSecrets(ctx context.Context) ([]protocol.RuntimeRequest, error) {
	return s.queryRequests(ctx, `status = 'resolved' AND answer_state = 'lost'`)
}

// ClaimAnswers gives the run runID, which is about to start the thread's next
// turn, all answers that the agent hasn't heard, and returns them, oldest first.
// An earlier run without a sign of life from the provider hasn't delivered its
// own, though a stopped one may not have its end noted yet. Reading and claiming
// are one step, as the provider can confirm an answer at any time.
func (s *Store) ClaimAnswers(ctx context.Context, threadID, runID string) (claimed []protocol.RuntimeRequest, err error) {
	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT `+requestColumns+` FROM runtime_requests WHERE thread_id = ? AND `+answerShown+` AND (answer_state IN ('owed', 'carry')
			OR answer_state = 'sent' AND EXISTS (SELECT 1 FROM runs WHERE runs.id = `+sentToRun+` AND (runs.completed_at IS NOT NULL OR runs.id != ?)))
			ORDER BY resolved_at ASC, created_at ASC`, threadID, runID)
		if err != nil || len(rows.Values) == 0 {
			return err
		}
		var stmts []sqlite.Statement
		for _, r := range rows.Values {
			req := scanRuntimeRequest(r)
			claimed = append(claimed, req)
			stmts = append(stmts, AnswerSentProjection(req.ID, runID))
		}
		_, err = writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

func (s *Store) queryRequests(ctx context.Context, where string, args ...any) ([]protocol.RuntimeRequest, error) {
	rows, err := s.readQuery(ctx, `SELECT `+requestColumns+` FROM runtime_requests WHERE `+where+` ORDER BY resolved_at ASC, created_at ASC`, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.RuntimeRequest, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanRuntimeRequest(r))
	}
	return out, nil
}

// RecoverAnswers takes back the answers that the last daemon process was
// delivering. It must run before that process's runs and cards are closed. A
// run that failed or was stopped, and a dismissed card, start no turn. One
// whose process ended, as in a shutdown (aborted), does.
func (s *Store) RecoverAnswers(ctx context.Context) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `UPDATE runtime_requests SET answer_state = 'carry', answer_via = ''
			WHERE answer_state = 'sent' AND EXISTS (SELECT 1 FROM runs WHERE runs.id = ` + sentToRun + ` AND runs.completed_at IS NOT NULL AND runs.status != 'aborted')`},
		{SQL: `UPDATE runtime_requests SET answer_state = 'owed', answer_via = '' WHERE answer_state = 'sent' AND status = 'resolved'`},
		{SQL: `UPDATE runtime_requests SET answer_state = 'carry', answer_via = '' WHERE answer_state = 'sent'`},
		// The tool calls that waited are gone.
		{SQL: `UPDATE runtime_requests SET answer_state = CASE status WHEN 'pending' THEN '' WHEN 'resolved' THEN 'owed' ELSE 'carry' END
			WHERE answer_state = 'awaited'`},
	})
	return err
}

// ThreadsOwedAnswers lists the threads with answers that are to start a turn.
func (s *Store) ThreadsOwedAnswers(ctx context.Context) ([]string, error) {
	rows, err := s.readQuery(ctx, `SELECT DISTINCT thread_id FROM runtime_requests WHERE answer_state = 'owed' AND `+answerShown)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, asString(r[0]))
	}
	return out, nil
}
