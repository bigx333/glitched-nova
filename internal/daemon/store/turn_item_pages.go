package store

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// The budget is shared across the message page, including the active run.
// Leave the large columns in SQLite until we know which calls to send.
const (
	turnItemPageRows  = 128
	turnItemPageBytes = 256 << 10
	// Same positions as turnItemSelectCols for scanTurnItem.
	turnItemHeaderCols = `id, thread_id, run_id, message_id, ordinal, kind, phase, NULL, NULL,
		NULL, NULL, NULL, NULL, NULL, NULL, duration_ms, CASE WHEN phase = 'failed' THEN error END,
		NULL, NULL, NULL, created_at, updated_at, text_at, thought_at, parent_item_id`
)

func turnItemHeaders(ctx context.Context, db *sqlite.DB, threadID, where string, args ...any) ([]protocol.TurnItem, error) {
	rows, err := db.Query(ctx, `SELECT `+turnItemHeaderCols+` FROM turn_items WHERE thread_id = ? `+where+
		` ORDER BY created_at, ordinal, id`, append([]any{threadID}, args...)...)
	if err != nil {
		return nil, err
	}
	items := make([]protocol.TurnItem, len(rows.Values))
	for i, r := range rows.Values {
		items[i] = scanTurnItem(r)
	}
	return items, nil
}

func earlierTurnItemsConn(ctx context.Context, db *sqlite.DB, threadID string, r protocol.TurnItemRange) ([]protocol.TurnItem, error) {
	// Both ends must still belong to this thread and to the same message
	// and run. A new call at the end cannot move either boundary.
	const bounds = `
		AND (run_id, message_id) = (SELECT run_id, message_id FROM turn_items WHERE thread_id = ?1 AND id = ?2)
		AND (run_id, message_id) = (SELECT run_id, message_id FROM turn_items WHERE thread_id = ?1 AND id = ?3)
		AND (created_at, ordinal, id) BETWEEN
			(SELECT created_at, ordinal, id FROM turn_items WHERE thread_id = ?1 AND id = ?2) AND
			(SELECT created_at, ordinal, id FROM turn_items WHERE thread_id = ?1 AND id = ?3)`
	items, err := turnItemHeaders(ctx, db, threadID, bounds, r.FirstID, r.LastID)
	if err != nil {
		return nil, err
	}
	items, err = shownTurnItemsConn(ctx, db, threadID, items)
	if err != nil {
		return nil, err
	}
	return pageTurnItemsConn(ctx, db, threadID, items, true)
}

// itemCandidates reserves a few places for calls that failed or are still
// running, even when they started before the newest calls.
func itemCandidates(items []protocol.TurnItem) []int {
	if len(items) == 0 {
		return nil
	}
	indices := []int{len(items) - 1}
	for i := len(items) - 2; i >= 0 && len(indices) < 9; i-- {
		if items[i].Phase != protocol.TurnPhaseDone {
			indices = append(indices, i)
		}
	}
	for i := len(items) - 1; i >= 0 && len(indices) < turnItemPageRows; i-- {
		if !slices.Contains(indices, i) {
			indices = append(indices, i)
		}
	}
	return indices
}

func pageTurnItemsConn(ctx context.Context, db *sqlite.DB, threadID string, items []protocol.TurnItem, continuation bool) ([]protocol.TurnItem, error) {
	if len(items) == 0 {
		return items, nil
	}
	indices := itemCandidates(items)
	args := []any{threadID}
	byID := make(map[string]int, len(indices))
	for _, i := range indices {
		byID[items[i].ID] = i
		args = append(args, items[i].ID)
	}
	rows, err := db.Query(ctx, `SELECT `+turnItemSelectCols+` FROM turn_items WHERE thread_id = ? AND id IN (?`+
		strings.Repeat(",?", len(indices)-1)+")", args...)
	if err != nil {
		return nil, err
	}
	for _, row := range rows.Values {
		it := scanTurnItem(row)
		items[byID[it.ID]] = it
	}
	return compactTurnItems(items, indices, continuation), nil
}

func compactTurnItems(items []protocol.TurnItem, indices []int, continuation bool) []protocol.TurnItem {
	keep := make(map[int]bool, len(indices))
	left := turnItemPageBytes
	for _, i := range indices {
		raw, _ := json.Marshal(items[i])
		// An individual oversized row can only travel on request, alone.
		if len(raw)+1 > left && !(continuation && len(keep) == 0) {
			continue
		}
		keep[i] = true
		left -= len(raw) + 1
	}
	if len(keep) == len(items) {
		return items
	}

	// Message links take precedence over run links, also when calls of two
	// messages interleave. A retained item ends the gap for its own group.
	type group struct{ run, message string }
	gaps := map[group]int{}
	out := make([]protocol.TurnItem, 0, len(keep))
	for i, it := range items {
		key := group{it.RunID, it.MessageID}
		if keep[i] {
			delete(gaps, key)
			out = append(out, it)
			continue
		}
		j, ok := gaps[key]
		if !ok {
			j = len(out)
			gaps[key] = j
			gap := &protocol.EarlierItems{}
			out = append(out, protocol.TurnItem{
				ID: it.ID, ThreadID: it.ThreadID, RunID: it.RunID, MessageID: it.MessageID,
				Ordinal: it.Ordinal, CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt, Place: it.Place,
				Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, Earlier: gap,
			})
		}
		gap := out[j].Earlier
		gap.Add(it)
		out[j].DurationMs += it.DurationMs
	}
	return out
}

// PageCopiedItems applies the same limits to the hub's full copy, including
// replies from a machine that doesn't yet understand PageTurnItems.
func PageCopiedItems(items []protocol.TurnItem, r *protocol.TurnItemRange) []protocol.TurnItem {
	slices.SortFunc(items, protocol.CompareTurnItems)
	if r != nil {
		first := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == r.FirstID })
		last := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == r.LastID })
		if first < 0 || last < first {
			return nil
		}
		start := items[first]
		items = slices.DeleteFunc(items[first:last+1], func(it protocol.TurnItem) bool {
			return it.RunID != start.RunID || it.MessageID != start.MessageID
		})
	}
	return compactTurnItems(items, itemCandidates(items), r != nil)
}
