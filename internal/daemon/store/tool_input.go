package store

import "context"

// ToolInput returns the arguments of a tool call in a thread, or "" if none were
// kept. They are no part of the TurnItem: lists and live updates of calls would
// be heavy with them, and an app reads them when a call is opened.
func (s *Store) ToolInput(ctx context.Context, threadID, itemID string) (string, error) {
	rows, err := s.readQuery(ctx, `SELECT input_json FROM turn_items WHERE id = ? AND thread_id = ?`, itemID, threadID)
	if err != nil {
		return "", err
	}
	if len(rows.Values) == 0 {
		return "", ErrNotFound
	}
	return asString(rows.Values[0][0]), nil
}
