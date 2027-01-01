package store

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

const (
	// The rows are counted by run: a page has up to 200 messages, and together
	// their short runs easily have more. The size is that of the whole page.
	turnItemPageRows  = 128
	turnItemPageBytes = 256 << 10
	// Same positions as turnItemSelectCols. Leave previews and other large
	// fields in SQLite until we know which rows are candidates for this page.
	turnItemHeaderCols = `id, thread_id, run_id, message_id, ordinal, kind, phase, tool_call_id, tool_name,
		title, CASE WHEN coalesce(nullif(tool_name,''), title) = 'mcp__nova__tool_call' THEN input_summary END,
		NULL, NULL, NULL, NULL, duration_ms, CASE WHEN phase = 'failed' THEN error END,
		NULL, NULL, CASE WHEN instr(meta_json, '"askedUser"') THEN meta_json END, created_at, updated_at, text_at, thought_at, parent_item_id`
)

// Only the newest page mentioning a run owns its message-less calls.
// Extensions need the first unlinked ID for ordering, but never count it.
func skipUnlinked(p protocol.MessageListParams, rows sqlite.Rows) func(string) bool {
	newer := map[string]bool{p.BeforeRunID: true}
	for _, row := range rows.Values {
		newer[asString(row[0])] = true
	}
	return func(run string) bool {
		return run != "" && newer[run] && (p.ExtendSteps == nil || p.ExtendSteps.RunID != run)
	}
}

// PagePeerItems pages a reply from a machine that sends whole runs. The
// hub's replica can identify runs seen above the requested message window.
func (s *Store) PagePeerItems(ctx context.Context, page *protocol.MessageListResult, p protocol.MessageListParams) error {
	if p.BeforeID == "" {
		PageCopiedItems(page, p)
		return nil
	}
	return s.withReader(ctx, func(db *sqlite.DB) error {
		return pageReplicaItems(ctx, db, page, p)
	})
}

func pageReplicaItems(ctx context.Context, db *sqlite.DB, page *protocol.MessageListResult, p protocol.MessageListParams) error {
	var newer sqlite.Rows
	if p.BeforeID != "" && db != nil {
		var err error
		newer, err = db.Query(ctx, `SELECT DISTINCT json_extract(payload_json, '$.runId') FROM remote_messages_replica
			WHERE thread_id = ? AND (created_at, id) >=
			(SELECT created_at, id FROM remote_messages_replica WHERE thread_id = ? AND id = ?)`,
			p.ThreadID, p.ThreadID, p.BeforeID)
		if err != nil {
			return err
		}
	}
	if p.BeforeID != "" {
		skip := skipUnlinked(p, newer)
		page.TurnItems = slices.DeleteFunc(page.TurnItems, func(it protocol.TurnItem) bool {
			return it.MessageID == "" && skip(it.RunID)
		})
	}
	slices.SortFunc(page.TurnItems, protocol.CompareTurnItems)
	return pageTurnItems(ctx, nil, page, p)
}

// PageCopiedItems pages a full copy without a local message index.
func PageCopiedItems(page *protocol.MessageListResult, p protocol.MessageListParams) {
	_ = pageReplicaItems(context.Background(), nil, page, p)
}

// pageTurnItems keeps a suffix of the ordinary steps of each run and all the
// calls the reader needs now. A cursor always points before the suffix, never
// at a hole between two ordinary steps of a run. db is nil for a full copy.
func pageTurnItems(ctx context.Context, db *sqlite.DB, page *protocol.MessageListResult, p protocol.MessageListParams) error {
	pending := map[string]bool{}
	for _, r := range page.Requests {
		if r.Status == protocol.RequestStatusPending && r.ToolCallID != "" {
			pending[r.ToolCallID] = true
		}
	}
	onPage := map[string]bool{}
	for _, m := range page.Messages {
		onPage[m.ID] = true
	}
	window := protocol.TurnItemCursor{BeforeID: p.BeforeID, Limit: len(page.Messages)}
	if window.BeforeID == "" && len(page.Messages) > 0 {
		window.ThroughID = page.Messages[len(page.Messages)-1].ID
	}
	items := page.TurnItems
	if cur := p.BeforeItems; cur != nil {
		window.BeforeID, window.ThroughID, window.Limit = cur.BeforeID, cur.ThroughID, cur.Limit
		*page = protocol.MessageListResult{Cached: page.Cached}
		if cur.BeforeItemID != "" {
			end := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == cur.BeforeItemID && it.RunID == cur.RunID })
			if end < 0 {
				return nil
			}
			items = items[:end]
		}
		start := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == cur.FirstID && it.RunID == cur.RunID })
		if start < 0 {
			return nil
		}
		items = items[start:]
	}
	var ordinary, required, scope []int // scope has both
	var prefix protocol.EarlierItems
	prefixFrom := -1
	for i, it := range items {
		if p.BeforeItems != nil && it.RunID != p.BeforeItems.RunID {
			continue
		}
		extending := p.ExtendSteps != nil && p.BeforeID != "" && it.RunID == p.ExtendSteps.RunID && p.BeforeItems == nil
		if extending && it.MessageID == "" {
			// Unlinked calls belong to the newer page and are already
			// counted. One may precede even the older linked calls.
			if it.ID == p.ExtendSteps.FirstID && prefix.Rows == 0 {
				prefix.UnlinkedFirst, prefixFrom = it.ID, i
			}
			continue
		}
		live := it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning || pending[it.ToolCallID]
		if !live && it.MessageID != "" && len(onPage) > 0 && !onPage[it.MessageID] {
			continue
		}
		scope = append(scope, i)
		_, asked := it.AskedCall()
		if live || asked || it.Kind == protocol.TurnItemKindNotification || strings.EqualFold(it.ToolName, protocol.ToolExitPlan) {
			if p.BeforeItems == nil {
				required = append(required, i)
			}
		} else if extending {
			if prefix.Add(it); prefixFrom < 0 {
				prefixFrom = i
			}
		} else {
			ordinary = append(ordinary, i)
		}
	}
	size := func(i int) int { b, _ := json.Marshal(items[i]); return len(b) + 1 }
	// Charge both the summaries and real rows, including JSON escaping.
	if err := readTurnItems(ctx, db, p.ThreadID, items, required); err != nil {
		return err
	}
	used := 0
	rows := map[string]int{}
	for _, i := range required {
		used += size(i)
		rows[items[i].RunID]++
	}
	// The newest steps of each run that may be sent, and the rest of it.
	var fits, hidden []int
	for _, i := range slices.Backward(ordinary) {
		run := items[i].RunID
		if rows[run]++; rows[run] > turnItemPageRows && !(p.BeforeItems != nil && len(fits) == 0) {
			hidden = append(hidden, i)
		} else {
			fits = append(fits, i)
		}
	}
	// Never skip a large row to squeeze an older one in. A single oversized
	// step can travel alone on explicit request.
	sent := 0
fill:
	for chunk := range slices.Chunk(fits, turnItemPageRows) {
		if err := readTurnItems(ctx, db, p.ThreadID, items, chunk); err != nil {
			return err
		}
		for _, i := range chunk {
			n := size(i)
			if used+n > turnItemPageBytes && !(p.BeforeItems != nil && used == 0) {
				break fill
			}
			used += n
			sent++
		}
	}
	ordinary, hidden = fits[:sent], append(hidden, fits[sent:]...)
	slices.Sort(ordinary)
	slices.Sort(hidden)
	gaps := map[string]int{}
	page.Earlier = nil
	if prefix.Rows > 0 {
		// The user can open more steps during this read. Leave the
		// extension separate until the reader knows its current cursor.
		prefix.BeforeID, prefix.Limit = window.BeforeID, window.Limit
		prefix.NewerMessages = p.ExtendSteps.Limit
		for _, i := range scope {
			if i >= prefixFrom && items[i].RunID == prefix.RunID {
				prefix.Span++
			}
		}
		page.Earlier = append(page.Earlier, prefix)
	}
	add := func(i int) {
		it := items[i]
		j, ok := gaps[it.RunID]
		if !ok {
			j = len(page.Earlier)
			gaps[it.RunID] = j
			page.Earlier = append(page.Earlier, protocol.EarlierItems{TurnItemCursor: window})
		}
		page.Earlier[j].Add(it)
	}
	for _, i := range hidden {
		add(i)
	}
	for {
		for _, j := range gaps {
			page.Earlier[j].BeforeItemID = ""
		}
		for _, i := range ordinary {
			if j, ok := gaps[items[i].RunID]; ok && page.Earlier[j].BeforeItemID == "" {
				page.Earlier[j].BeforeItemID = items[i].ID
			}
		}
		b, _ := json.Marshal(page.Earlier)
		counts := len(page.Earlier) * len(`,"span":1000000,"at":1000000`) // which countGap adds
		if used+len(b)+counts+32 <= turnItemPageBytes || len(ordinary) == 0 || p.BeforeItems != nil && len(ordinary) == 1 {
			break
		}
		// The oldest step of any run is the next one of its prefix.
		i := ordinary[0]
		used -= size(i)
		add(i)
		ordinary = ordinary[1:]
	}
	for _, j := range gaps {
		if err := countGap(ctx, db, p.ThreadID, &page.Earlier[j], items, scope); err != nil {
			return err
		}
	}
	shown := slices.Concat(required, ordinary)
	slices.Sort(shown)
	page.TurnItems = make([]protocol.TurnItem, 0, len(shown))
	for _, i := range shown {
		page.TurnItems = append(page.TurnItems, items[i])
	}
	return nil
}

// countGap tells how many steps there are in g and before its end. scope has the
// indexes of the steps on the page.
func countGap(ctx context.Context, db *sqlite.DB, threadID string, g *protocol.EarlierItems, items []protocol.TurnItem, scope []int) error {
	if g.BeforeItemID == "" {
		return nil
	}
	within := false
	var end protocol.TurnItem
	for _, i := range scope {
		if items[i].ID == g.BeforeItemID {
			end = items[i]
			break
		}
		within = within || items[i].ID == g.FirstID
		if within && items[i].RunID == g.RunID {
			g.Span++
		}
	}
	if db == nil {
		return nil // A copy may lack steps of other pages.
	}
	rows, err := db.Query(ctx, `SELECT COUNT(*) FROM turn_items t
		WHERE thread_id = ? AND run_id = ? AND (created_at, ordinal, id) < (?, ?, ?)
		AND (message_id = '' OR NOT EXISTS (SELECT 1 FROM messages m WHERE m.id = t.message_id AND m.is_active = 0))`,
		threadID, g.RunID, timeToInt64(end.CreatedAt), end.Ordinal, end.ID)
	if err != nil {
		return err
	}
	g.At = asInt(rows.Values[0][0])
	return nil
}

// readTurnItems replaces the headers in items at the indexes want by the full
// rows. db is nil for a full copy, which has them.
func readTurnItems(ctx context.Context, db *sqlite.DB, threadID string, items []protocol.TurnItem, want []int) error {
	if db == nil {
		return nil
	}
	for chunk := range slices.Chunk(want, turnItemQueryChunkSize) {
		args := []any{threadID}
		index := make(map[string]int, len(chunk))
		for _, i := range chunk {
			index[items[i].ID] = i
			args = append(args, items[i].ID)
		}
		rows, err := db.Query(ctx, `SELECT `+turnItemSelectCols+` FROM turn_items WHERE thread_id = ? AND id IN (?`+
			strings.Repeat(",?", len(chunk)-1)+")", args...)
		if err != nil {
			return err
		}
		for _, row := range rows.Values {
			it := scanTurnItem(row)
			items[index[it.ID]] = it
		}
	}
	return nil
}
