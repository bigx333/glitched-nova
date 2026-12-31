package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"glitched-nova/internal/protocol"
)

// threadAnswered notes, with the end of a run, that the user has something to
// read: a run that they started or joined completed or failed. Crew has none, as
// its Captain reads it.
func threadAnswered(threadID, runID string, at int64) sqlite.Statement {
	return sqlite.Statement{SQL: `UPDATE threads SET answered_at = ? WHERE id = ?
		AND (kind = 'captain' OR (kind != 'subagent' AND captain_id IS NULL AND id NOT IN (SELECT thread_id FROM crew_captains)
			AND NOT EXISTS (SELECT 1 FROM threads p WHERE p.id = threads.parent_thread_id AND p.kind = 'captain')))
		AND EXISTS (SELECT 1 FROM runs WHERE id = ? AND started_by != ?)`,
		Args: []any{at, threadID, runID, string(protocol.RunByItself)}}
}

// ThreadRead is how far the user has read a thread, wherever it runs.
type ThreadRead struct {
	Answer time.Time // the AnsweredAt that they saw last, by the clock of the thread's machine
	Marked bool      // They marked it unread since.
}

// Unread reports whether th has something that the user hasn't seen.
func (r ThreadRead) Unread(th protocol.Thread) bool {
	return r.Marked || th.AnsweredAt != nil && th.AnsweredAt.After(r.Answer)
}

// MarkThreadRead notes that the user saw a thread up to answer, or marked it
// unread. An older answer than the one they saw changes nothing of that.
func (s *Store) MarkThreadRead(ctx context.Context, id string, answer *time.Time, unread bool) error {
	at := int64(0)
	if answer != nil && !unread {
		at = answer.UnixNano()
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO thread_reads (thread_id, read_answer_at, marked_unread) VALUES (?, ?, ?)
			ON CONFLICT(thread_id) DO UPDATE SET read_answer_at = MAX(read_answer_at, excluded.read_answer_at), marked_unread = excluded.marked_unread`,
		Args: []any{id, at, boolToInt(unread)},
	}})
	return err
}

// ThreadReads returns how far the user has read the threads. One that they never
// opened since the marks exist isn't in it.
func (s *Store) ThreadReads(ctx context.Context, ids []string) (map[string]ThreadRead, error) {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.readQuery(ctx, `SELECT thread_id, read_answer_at, marked_unread FROM thread_reads WHERE thread_id IN (SELECT value FROM json_each(?))`, string(raw))
	if err != nil {
		return nil, err
	}
	out := make(map[string]ThreadRead, len(rows.Values))
	for _, r := range rows.Values {
		out[asString(r[0])] = ThreadRead{Answer: time.Unix(0, asInt64(r[1])), Marked: asBool(r[2])}
	}
	return out, nil
}
