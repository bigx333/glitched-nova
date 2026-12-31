package store

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
)

// A deletion has to leave readers (including message.list) running. Park
// other writers before their transactions, never with a SQLite lock held.
type writePermit struct{}
type WriteHold chan struct{}

func (s *Store) HoldWrites() (WriteHold, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.hold != nil {
		return nil, ErrConflict
	}
	s.hold = make(WriteHold)
	return s.hold, nil
}

func (h WriteHold) Permit(ctx context.Context) context.Context {
	return context.WithValue(ctx, writePermit{}, h)
}

// DeletingUnderHold reports that ctx belongs to the deletion itself.
// Ordinary writers, including provider events, wait for its release.
func DeletingUnderHold(ctx context.Context) bool {
	return ctx.Value(writePermit{}) != nil
}

func (s *Store) ResumeWrites(h WriteHold) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.hold == h {
		s.hold = nil
		close(h)
	}
}

func (s *Store) lockForWrite(ctx context.Context) error {
	permit, _ := ctx.Value(writePermit{}).(WriteHold)
	for {
		if err := s.lockWriter(); err != nil {
			return err
		}
		hold := s.hold
		if permit == hold {
			return nil
		}
		s.writeMu.Unlock()
		if permit != nil {
			return fmt.Errorf("the deletion hold expired")
		}
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// ChatRevisions starts counting before the first copy. TEMP triggers live
// only on the sole writer. They cover edits in place (even two in one clock
// tick) and roll back with the write. A new writer starts a new generation.
func (s *Store) ChatRevisions(ctx context.Context) (map[string]int64, error) {
	if err := s.lockWriter(); err != nil {
		return nil, err
	}
	defer s.writeMu.Unlock()
	if s.revisionBase == 0 {
		stmts := []sqlite.Statement{{SQL: "CREATE TEMP TABLE chat_revision (id TEXT PRIMARY KEY, rev INTEGER NOT NULL)"}}
		for _, table := range []string{"threads", "messages", "reply_actions", "runs", "turn_items", "queued_messages", "runtime_requests", "checkpoints", "turn_diffs", "visual_artifacts", "attachments", "events"} {
			key := "thread_id"
			if table == "threads" {
				key = "id"
			}
			for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
				row := "NEW." + key
				if op == "DELETE" {
					row = "OLD." + key
				}
				stmts = append(stmts, sqlite.Statement{SQL: fmt.Sprintf(`CREATE TEMP TRIGGER rev_%s_%s AFTER %s ON main.%s WHEN %s <> ''
     BEGIN INSERT INTO chat_revision VALUES (%s,1) ON CONFLICT(id) DO UPDATE SET rev=rev+1; END`, table, op, op, table, row, row)})
			}
		}
		if _, err := s.writer.Transaction(ctx, stmts); err != nil {
			return nil, err
		}
		s.revisionBase = time.Now().UnixNano()
	}
	rows, err := s.writer.Query(ctx, `SELECT threads.id, coalesce(rev,0) FROM threads LEFT JOIN chat_revision USING(id)`)
	if err != nil {
		return nil, err
	}
	rev := make(map[string]int64, len(rows.Values))
	for _, r := range rows.Values {
		rev[asString(r[0])] = s.revisionBase + asInt64(r[1])
	}
	return rev, nil
}
