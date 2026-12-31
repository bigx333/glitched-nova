package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestListMessagesLongRun(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Long run"}))(t)
	m := must(st.CreateMessage(ctx, protocol.Message{ID: "answer", ThreadID: th.ID, RunID: "run", Role: protocol.RoleAssistant, Status: "complete", Text: "Done"}))(t)
	// All timestamps and ordinals tie. The ID breaks the tie even across pages.
	const n = 5000
	must(st.writer.Execute(ctx, `WITH RECURSIVE calls(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM calls WHERE i < ?)
		INSERT INTO turn_items(id, thread_id, run_id, message_id, kind, phase, output_preview, created_at, updated_at)
		SELECT printf('call%04d', i), ?, ?, ?, 'command',
			CASE i WHEN 1 THEN 'failed' WHEN 3 THEN 'running' WHEN 5 THEN 'forming' ELSE 'done' END,
			?, 1, 1 FROM calls ORDER BY i DESC`, n-1, th.ID, m.RunID, m.ID, strings.Repeat("x", 1700)))(t)

	p := protocol.MessageListParams{ThreadID: th.ID, ItemsByPage: true, Limit: 1}
	full := must(st.ListMessages(ctx, p))(t)
	if len(full.TurnItems) != n {
		t.Fatalf("old app got %d calls", len(full.TurnItems))
	}
	p.PageTurnItems = true
	page := must(st.ListMessages(ctx, p))(t)
	data := must(json.Marshal(page))(t)
	t.Logf("newest page %d bytes, previously %d bytes", len(data), len(must(json.Marshal(full))(t)))
	if len(data) > 512<<10 || len(page.Messages) != 1 || page.HasMore {
		t.Fatalf("newest page: %d bytes, %d messages, hasMore=%v", len(data), len(page.Messages), page.HasMore)
	}
	items := page.TurnItems
	var summary protocol.EarlierItems
	for _, it := range items {
		summary.Add(it)
	}
	if summary.Calls != n || summary.Failed != 1 || summary.Running != 2 || items[len(items)-1].ID != "call4999" {
		t.Fatalf("before loading: %+v", summary)
	}
	for i := 0; i < n; i++ {
		for i < len(items) && items[i].Earlier != nil {
			r := items[i].Earlier
			p.ItemRange, p.SinceSeq = &r.TurnItemRange, full.HighSeq
			older := must(st.ListMessages(ctx, p))(t)
			if len(older.Messages) != 0 || older.Unchanged || len(older.TurnItems) == 0 || len(must(json.Marshal(older))(t)) > 512<<10 {
				t.Fatalf("bad continuation for %+v", r)
			}
			if first := older.TurnItems[0]; first.Earlier != nil && first.Earlier.Rows >= r.Rows {
				t.Fatalf("no progress on %+v", r)
			}
			items = append(append(items[:i:i], older.TurnItems...), items[i+1:]...)
		}
		if i >= len(items) || items[i].ID != fmt.Sprintf("call%04d", i) || items[i].Phase != full.TurnItems[i].Phase || len(items[i].OutputPreview) != 1700 {
			t.Fatalf("missing or misplaced call %d of %d", i, len(items))
		}
	}
	if len(items) != n {
		t.Fatalf("got %d rows", len(items))
	}
}

// A byte limit matters even for fewer rows than the row limit. A sleeping
// machine's copy can answer the same request without losing the full rows.
func TestPageCopiedItemsByBytes(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	p := protocol.MessageListParams{ThreadID: "remote", ItemsByPage: true}
	m := protocol.Message{ID: "m", ThreadID: p.ThreadID, Role: protocol.RoleAssistant, RunID: "r", Text: "Done"}
	full := protocol.MessageListResult{Messages: []protocol.Message{m}, HighSeq: 12}
	for i := range 30 {
		it := protocol.TurnItem{ID: fmt.Sprintf("%02d", i), ThreadID: p.ThreadID, RunID: "r", MessageID: "m", Ordinal: i,
			Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseFailed, OutputPreview: strings.Repeat(">", 4000)}
		switch i {
		case 0:
			it.Phase = protocol.TurnPhaseForming
		case 1:
			it.Phase = protocol.TurnPhaseRunning
		case 2:
			it.Error = protocol.DeniedByUser
		case 3:
			it.Error = protocol.ToolStopped
		}
		full.TurnItems = append(full.TurnItems, it)
	}
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "peer", p, full); err != nil {
		t.Fatal(err)
	}
	read := func() protocol.MessageListResult {
		page, ok, err := st.GetRemoteThreadHistoryCache(ctx, p)
		if err != nil || !ok {
			t.Fatalf("read copy: %v, %v", ok, err)
		}
		return page
	}
	p.PageTurnItems = true
	page := read()
	var counts protocol.EarlierItems
	for _, it := range page.TurnItems {
		counts.Add(it)
	}
	if counts.Rows != 30 || counts.Calls != 30 || counts.Failed != 26 || counts.Denied != 1 || counts.Stopped != 1 || counts.Running != 2 || len(must(json.Marshal(page))(t)) > 300<<10 {
		t.Fatalf("summary %+v, %d rows sent", counts, len(page.TurnItems))
	}
	gap := page.TurnItems[0].Earlier
	if gap == nil {
		t.Fatal("no earlier steps")
	}
	p.ItemRange, p.SinceSeq = &gap.TurnItemRange, full.HighSeq
	older := read()
	if len(older.Messages) != 0 || len(older.TurnItems) == 0 || older.TurnItems[len(older.TurnItems)-1].ID != gap.LastID {
		t.Fatal("wrong range from copy")
	}
	p.PageTurnItems, p.ItemRange, p.SinceSeq = false, nil, 0
	if got := len(read().TurnItems); got != 30 {
		t.Fatalf("old app got %d calls", got)
	}
}
