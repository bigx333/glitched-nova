package store

import (
	"context"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// HoldQueued holds the user's messages that are queued now: none goes out until
// ReleaseQueued. It is for the start of the daemon and isn't stored, as the next start
// holds them again. What an agent or Nova itself queued isn't held, as nobody would
// send it on.
func (s *Store) HoldQueued(ctx context.Context) error {
	return s.withReader(ctx, func(db *sqlite.DB) error {
		rows, err := db.Query(ctx, `SELECT id FROM queued_messages WHERE mode != ? AND started_by != ?`,
			protocol.QueuedMessageModeNotification, string(protocol.RunByItself))
		if err != nil {
			return err
		}
		s.heldMu.Lock()
		defer s.heldMu.Unlock()
		s.held = make(map[string]bool, len(rows.Values))
		for _, r := range rows.Values {
			s.held[asString(r[0])] = true
		}
		return nil
	})
}

// ReleaseQueued has the messages of a thread that HoldQueued held go out in their turn
// again, and reports whether there were any.
func (s *Store) ReleaseQueued(ctx context.Context, threadID string) (released bool, err error) {
	queue, err := s.ListQueuedMessages(ctx, threadID)
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	for _, qm := range queue {
		released = released || s.held[qm.ID]
		delete(s.held, qm.ID)
	}
	return released, err
}

func (s *Store) markHeld(queue []protocol.QueuedMessage) {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	for i := range queue {
		queue[i].Held = s.held[queue[i].ID]
	}
}
