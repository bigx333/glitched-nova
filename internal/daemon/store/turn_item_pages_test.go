package store

import (
	"encoding/json"
	"fmt"
	"slices"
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
	if len(page.Earlier) != 1 {
		t.Fatalf("missing prefix: %+v", page.Earlier)
	}
	gap := page.Earlier[0]
	items := page.TurnItems
	if gap.Calls+len(items) != n || gap.Failed != 1 || items[0].ID != "call0003" || items[1].ID != "call0005" || items[len(items)-1].ID != "call4999" {
		t.Fatalf("before loading: %+v", gap)
	}
	for len(page.Earlier) > 0 {
		gap = page.Earlier[0]
		p.BeforeItems, p.SinceSeq = &gap.TurnItemCursor, full.HighSeq
		page = must(st.ListMessages(ctx, p))(t)
		if len(page.Messages) != 0 || page.Unchanged || len(page.TurnItems) == 0 || len(must(json.Marshal(page))(t)) > turnItemPageBytes {
			t.Fatalf("bad continuation for %+v", gap)
		}
		if len(page.Earlier) > 0 && page.Earlier[0].Rows >= gap.Rows {
			t.Fatalf("no progress on %+v", gap)
		}
		items = append(items, page.TurnItems...)
	}
	slices.SortFunc(items, protocol.CompareTurnItems)
	for i := 0; i < n; i++ {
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
	addHosts(t, st, "peer")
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
	if len(page.Earlier) != 1 {
		t.Fatal("no earlier steps")
	}
	gap := page.Earlier[0]
	counts := gap
	for _, it := range page.TurnItems {
		counts.Add(it)
	}
	if counts.Rows != 30 || counts.Calls != 30 || counts.Failed != 26 || counts.Denied != 1 || counts.Stopped != 1 || len(must(json.Marshal(page))(t)) > turnItemPageBytes {
		t.Fatalf("summary %+v, %d rows sent", counts, len(page.TurnItems))
	}
	p.BeforeItems, p.SinceSeq = &gap.TurnItemCursor, full.HighSeq
	older := read()
	if len(older.Messages) != 0 || len(older.TurnItems) == 0 || older.TurnItems[len(older.TurnItems)-1].Ordinal != page.TurnItems[2].Ordinal-1 {
		t.Fatal("wrong range from copy")
	}
	p.PageTurnItems, p.BeforeItems, p.SinceSeq = false, nil, 0
	if got := len(read().TurnItems); got != 30 {
		t.Fatalf("old app got %d calls", got)
	}
}

// An active run may have more messages than the page. A direct message
// link wins even when the active run occupies all 5,000 messages.
func TestOneRunAcrossMessagePages(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Many messages"}))(t)
	if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, "run", false); err != nil {
		t.Fatal(err)
	}
	must(st.writer.Execute(ctx, `WITH RECURSIVE m(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM m WHERE i<4999)
		INSERT INTO messages(id,thread_id,run_id,role,created_at,updated_at)
		SELECT printf('m%04d',i),?,'run','assistant',i+1,i+1 FROM m`, th.ID))(t)
	must(st.writer.Execute(ctx, `INSERT INTO turn_items(id,thread_id,run_id,message_id,kind,phase,output_preview,created_at,updated_at)
		SELECT 'step-'||id,thread_id,run_id,id,'command','done',?,created_at,updated_at FROM messages WHERE thread_id=?`, strings.Repeat("&", 500), th.ID))(t)
	p := protocol.MessageListParams{ThreadID: th.ID, PageTurnItems: true, Limit: 200}
	for _, first := range []string{"m4800", "m4600"} {
		page := must(st.ListMessages(ctx, p))(t)
		if len(page.Messages) != 200 || page.Messages[0].ID != first || !page.HasMore || len(page.Earlier) != 1 {
			t.Fatalf("page at %s: %d messages, %d gaps", first, len(page.Messages), len(page.Earlier))
		}
		g := page.Earlier[0]
		if len(page.TurnItems)+g.Rows != 200 || g.FirstID != "step-"+first || g.BeforeItemID != page.TurnItems[0].ID || !g.Mixed {
			t.Fatalf("wrong scope: %+v", g)
		}
		rows := protocol.MessageListResult{TurnItems: page.TurnItems, Earlier: page.Earlier}
		if n := len(must(json.Marshal(rows))(t)); n > turnItemPageBytes {
			t.Fatalf("rows with summaries = %d bytes", n)
		}
		for i, it := range page.TurnItems {
			if it.MessageID != page.Messages[g.Rows+i].ID {
				t.Fatalf("step outside suffix: %s", it.ID)
			}
		}
		p.BeforeID = first
	}
}

func TestEarlierStepsPreserveCardsAndChildren(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Visible cards"}))(t)
	m := must(st.CreateMessage(ctx, protocol.Message{ID: "answer", ThreadID: th.ID, RunID: "run", Role: protocol.RoleAssistant, Text: "one two"}))(t)
	must(st.writer.Execute(ctx, `WITH RECURSIVE calls(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM calls WHERE i<249)
		INSERT INTO turn_items(id,thread_id,run_id,message_id,kind,phase,tool_call_id,tool_name,meta_json,parent_item_id,text_at,thought_at,created_at,updated_at)
		SELECT printf('c%03d',i),?,'run',?,CASE i WHEN 1 THEN 'notification' WHEN 5 THEN 'subagent' ELSE 'command' END,
		CASE i WHEN 2 THEN 'running' WHEN 6 THEN 'failed' WHEN 9 THEN 'forming' ELSE 'done' END,
		'tool-'||i,CASE i WHEN 3 THEN 'ExitPlanMode' ELSE 'Bash' END,
		CASE i WHEN 3 THEN '{"plan":"Do it"}' WHEN 4 THEN '{"askedUser":[{"question":"Which?"}]}' END,
		CASE i WHEN 6 THEN 'c005' ELSE '' END, CASE WHEN i<8 THEN 0 ELSE 3 END,0,i+1,i+1 FROM calls`, th.ID, m.ID))(t)
	must(st.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{ID: "q", ThreadID: th.ID, RunID: "run", ToolCallID: "tool-7", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending}))(t)
	page := must(st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, PageTurnItems: true}))(t)
	if len(page.Earlier) != 1 || len(page.Requests) != 1 {
		t.Fatalf("gaps=%+v, requests=%+v", page.Earlier, page.Requests)
	}
	g := page.Earlier[0]
	if !g.Mixed || g.Failed != 0 || g.Calls+1 != g.Rows || g.Rows+len(page.TurnItems) != 250 {
		t.Fatalf("child counted or places lost: %+v", g)
	}
	for i, id := range []string{"c001", "c002", "c003", "c004", "c007", "c009"} {
		if page.TurnItems[i].ID != id {
			t.Fatalf("missing required %s, got %s", id, page.TurnItems[i].ID)
		}
	}
	if plan, ok := page.TurnItems[2].PlanCall(); !ok || plan.Plan != "Do it" {
		t.Fatal("plan body lost")
	}
	older := must(st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, BeforeItems: &g.TurnItemCursor}))(t)
	if !g.AdvancedBy(older) || len(older.TurnItems) != g.Rows || older.TurnItems[2].ParentID != "c005" {
		t.Fatalf("wrong continuation, %d rows", len(older.TurnItems))
	}
}

func TestStepBudgetIncludesEveryRunSummary(t *testing.T) {
	var page protocol.MessageListResult
	// All 200 runs need a prefix. Spending the budget on previews alone
	// would leave no room for their cursors.
	for i := range 400 {
		page.TurnItems = append(page.TurnItems, protocol.TurnItem{ID: fmt.Sprint(i), Ordinal: i, RunID: fmt.Sprintf("run-%d", i%200), Phase: protocol.TurnPhaseDone, OutputPreview: strings.Repeat("x", 2300)})
	}
	PageCopiedItems(&page, protocol.MessageListParams{PageTurnItems: true})
	data := must(json.Marshal(page))(t)
	if len(page.Earlier) != 200 || len(data) > turnItemPageBytes {
		t.Fatalf("%d prefixes and %d bytes", len(page.Earlier), len(data))
	}
}

func TestOversizedStepDoesNotPunchAHole(t *testing.T) {
	all := []protocol.TurnItem{{ID: "first", RunID: "r"}, {ID: "large", RunID: "r", Ordinal: 1, OutputPreview: strings.Repeat("x", turnItemPageBytes)}, {ID: "last", RunID: "r", Ordinal: 2}}
	page := protocol.MessageListResult{TurnItems: all}
	PageCopiedItems(&page, protocol.MessageListParams{PageTurnItems: true})
	if len(page.TurnItems) != 1 || page.TurnItems[0].ID != "last" || len(page.Earlier) != 1 || page.Earlier[0].Rows != 2 {
		t.Fatal("newest page skipped over a large row")
	}
	gap := page.Earlier[0]
	next := protocol.MessageListResult{TurnItems: all}
	PageCopiedItems(&next, protocol.MessageListParams{BeforeItems: &gap.TurnItemCursor})
	if !gap.AdvancedBy(next) || len(next.TurnItems) != 1 || next.TurnItems[0].ID != "large" {
		t.Fatal("oversized step was not retrievable")
	}
	next.Earlier = nil
	if gap.AdvancedBy(next) {
		t.Fatal("accepted an incomplete continuation")
	}
}

func TestUnlinkedCallBelongsToOneRunPage(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Split run"}))(t)
	for _, id := range []string{"old", "new"} {
		must(st.writer.Execute(ctx, `INSERT INTO messages(id,thread_id,run_id,role,created_at,updated_at)
			VALUES(?,?,'run','assistant',1,1)`, id, th.ID))(t)
	}
	must(st.writer.Execute(ctx, `WITH RECURSIVE calls(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM calls WHERE i<149)
		INSERT INTO turn_items(id,thread_id,run_id,kind,phase,created_at,updated_at)
		SELECT printf('step%03d', i),?,'run','command','done',i,i FROM calls`, th.ID))(t)
	p := protocol.MessageListParams{ThreadID: th.ID, Limit: 1, PageTurnItems: true}
	latest := must(st.ListMessages(ctx, p))(t)
	p.BeforeID = "new"
	older := must(st.ListMessages(ctx, p))(t)
	if len(latest.Earlier) != 1 || latest.Earlier[0].Calls+len(latest.TurnItems) != 150 || len(older.Earlier)+len(older.TurnItems) != 0 {
		t.Fatalf("same run counted again: latest %+v, older %+v (%d rows)", latest.Earlier, older.Earlier, len(older.TurnItems))
	}
	p.PageTurnItems = false
	if got := len(must(st.ListMessages(ctx, p))(t).TurnItems); got != 150 {
		t.Fatalf("changed legacy page: %d calls", got)
	}
}

func TestOnePrefixWhenEarlierMessagesExtendAPartialRun(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Two long answers"}))(t)
	for i, id := range []string{"old", "new"} {
		must(st.writer.Execute(ctx, `INSERT INTO messages(id,thread_id,run_id,role,created_at,updated_at)
			VALUES(?,?,'run','assistant',?,1)`, id, th.ID, i+1))(t)
		must(st.writer.Execute(ctx, `WITH RECURSIVE calls(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM calls WHERE i<149)
			INSERT INTO turn_items(id,thread_id,run_id,message_id,kind,phase,created_at,updated_at)
			SELECT printf('step%03d', i+?),?,'run',?,'command','done',i+?,1 FROM calls`, i*150, th.ID, id, i*150+2))(t)
	}
	must(st.writer.Execute(ctx, `INSERT INTO turn_items(id,thread_id,run_id,kind,phase,created_at,updated_at)
		VALUES('first',?,'run','command','failed',1,1)`, th.ID))(t)
	p := protocol.MessageListParams{ThreadID: th.ID, Limit: 1, PageTurnItems: true}
	latest := must(st.ListMessages(ctx, p))(t)
	p.BeforeID, p.ExtendSteps = "new", &latest.Earlier[0]
	older := must(st.ListMessages(ctx, p))(t)
	// A new message arrives before the older page is applied. The
	// original two messages are no longer the last two in the chat.
	must(st.writer.Execute(ctx, `INSERT INTO messages(id,thread_id,run_id,role,created_at,updated_at)
		VALUES('arrival',?,'next','assistant',2,2)`, th.ID))(t)
	older.MergeSteps(latest.TurnItems, latest.Earlier)
	latest.MergeSteps(older.TurnItems, older.Earlier) // a late refresh of the narrower window
	if len(latest.Earlier) != 1 || latest.Earlier[0].Failed != 1 || latest.Earlier[0].Calls+len(latest.TurnItems) != 301 || latest.Earlier[0].BeforeItemID != latest.TurnItems[0].ID {
		t.Fatalf("expected one prefix before %s, got %+v", latest.TurnItems[0].ID, latest.Earlier)
	}
	for len(latest.Earlier) != 0 {
		gap := latest.Earlier[0]
		next := must(st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, BeforeItems: &gap.TurnItemCursor}))(t)
		if !gap.AdvancedBy(next) {
			t.Fatalf("could not continue %+v", gap)
		}
		next.MergeSteps(latest.TurnItems, latest.Earlier)
		latest = next
	}
	if len(latest.TurnItems) != 301 || latest.TurnItems[0].ID != "first" {
		t.Fatalf("loaded %d steps, want the unlinked failure before 300 linked calls", len(latest.TurnItems))
	}
	for i, it := range latest.TurnItems[1:] {
		if it.ID != fmt.Sprintf("step%03d", i) {
			t.Fatalf("got %s at %d", it.ID, i)
		}
	}
}

func TestCopiedRunOwnsUnlinkedCallOnce(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	addHosts(t, st, "peer")
	p := protocol.MessageListParams{ThreadID: "remote", ItemsByPage: true}
	full := protocol.MessageListResult{HighSeq: 1}
	for _, id := range []string{"m1", "m2"} {
		full.Messages = append(full.Messages, protocol.Message{ID: id, RunID: "r", ThreadID: p.ThreadID, Role: protocol.RoleAssistant})
	}
	first := protocol.TurnItem{ID: "unlinked", RunID: "r", ThreadID: p.ThreadID, Phase: protocol.TurnPhaseDone}
	full.TurnItems = append(full.TurnItems, first)
	for i := range 150 {
		it := first
		it.ID, it.MessageID, it.Ordinal = fmt.Sprintf("linked%03d", i), "m1", i+1
		full.TurnItems = append(full.TurnItems, it)
	}
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "peer", p, full); err != nil {
		t.Fatal(err)
	}
	read := func() protocol.MessageListResult {
		t.Helper()
		got, ok, err := st.GetRemoteThreadHistoryCache(ctx, p)
		if err != nil || !ok {
			t.Fatalf("read replica: %v, %v", ok, err)
		}
		return got
	}
	p.Limit, p.PageTurnItems = 1, true
	newer := read()
	if len(newer.TurnItems) != 1 || newer.TurnItems[0].ID != first.ID {
		t.Fatal("newest run page lost the unlinked call")
	}
	p.BeforeID = "m2"
	older := read()
	older.MergeSteps(newer.TurnItems, newer.Earlier)
	if len(older.Earlier) != 1 || older.Earlier[0].FirstID != "linked000" || older.Earlier[0].Calls+len(older.TurnItems) != 151 {
		t.Fatalf("the duplicate owner hid the linked calls: %+v, %d loaded", older.Earlier, len(older.TurnItems))
	}
	p.BeforeItems = &older.Earlier[0].TurnItemCursor
	next := read()
	if !older.Earlier[0].AdvancedBy(next) {
		t.Fatal("could not open older linked steps")
	}
	next.MergeSteps(older.TurnItems, older.Earlier)
	if len(next.TurnItems) != 151 || len(next.Earlier) != 0 {
		t.Fatalf("lost calls: %d", len(next.TurnItems))
	}
}

// The user opens steps while the read of older messages is in flight.
func TestLateMessagePageExtendsOnlyStillHiddenSteps(t *testing.T) {
	for _, opened := range []int{128, 172} {
		t.Run(fmt.Sprint(opened), func(t *testing.T) {
			var latest, past protocol.MessageListResult
			latest.Messages = []protocol.Message{{ID: "new", RunID: "r"}}
			past.Messages = []protocol.Message{{ID: "old", RunID: "r"}}
			for i := range 310 {
				it := protocol.TurnItem{ID: fmt.Sprintf("step%03d", i), RunID: "r", MessageID: "new", Ordinal: i, Phase: protocol.TurnPhaseDone, DurationMs: 1}
				if i == 100 {
					it.Phase = protocol.TurnPhaseFailed
				}
				if i < 10 {
					it.MessageID = "old"
					past.TurnItems = append(past.TurnItems, it)
				} else {
					latest.TurnItems = append(latest.TurnItems, it)
				}
			}
			all := slices.Concat(past.TurnItems, latest.TurnItems)
			p := protocol.MessageListParams{Limit: 1, PageTurnItems: true}
			PageCopiedItems(&latest, p)
			p.BeforeID, p.ExtendSteps = "new", &latest.Earlier[0]
			PageCopiedItems(&past, p)
			var current []protocol.EarlierItems
			if opened < 172 {
				var gap protocol.EarlierItems
				for _, it := range all[10 : 182-opened] {
					gap.Add(it)
				}
				gap.BeforeItemID, gap.Limit = all[182-opened].ID, 1
				current = []protocol.EarlierItems{gap}
			}
			past.MergeSteps(all[182-opened:], current)
			if len(past.Earlier) != 1 {
				t.Fatalf("lost the older calls: %+v", past.Earlier)
			}
			g := past.Earlier[0]
			if g.Rows != 182-opened || g.Calls != g.Rows || g.Ms != int64(g.Rows) || g.Failed != 0 || g.FirstID != "step000" {
				t.Fatalf("counted already opened calls: %+v", g)
			}
			next := protocol.MessageListResult{Messages: slices.Concat(past.Messages, latest.Messages), TurnItems: all}
			if g.BeforeID == "new" {
				next.Messages, next.TurnItems = past.Messages, all[:10]
			}
			PageCopiedItems(&next, protocol.MessageListParams{BeforeItems: &g.TurnItemCursor})
			if !g.AdvancedBy(next) {
				t.Fatalf("cannot reach the remaining calls: %+v", g)
			}
		})
	}
}

func TestReplicaStepCursorSurvivesNewMessages(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	addHosts(t, st, "peer")
	p := protocol.MessageListParams{ThreadID: "remote", ItemsByPage: true, PageTurnItems: true, Limit: 1}
	full := protocol.MessageListResult{HighSeq: 1}
	appendMessage := func(id string) {
		full.Messages = append(full.Messages, protocol.Message{ID: id, RunID: "r", ThreadID: p.ThreadID, Role: protocol.RoleAssistant})
		for i := range 150 {
			full.TurnItems = append(full.TurnItems, protocol.TurnItem{ID: fmt.Sprintf("%s-%03d", id, i), MessageID: id,
				RunID: "r", ThreadID: p.ThreadID, Ordinal: len(full.TurnItems), Phase: protocol.TurnPhaseDone})
		}
		full.HighSeq++
		if err := st.UpsertRemoteThreadHistoryCache(ctx, "peer", protocol.MessageListParams{ThreadID: p.ThreadID, ItemsByPage: true}, full); err != nil {
			t.Fatal(err)
		}
	}
	read := func(params protocol.MessageListParams) protocol.MessageListResult {
		t.Helper()
		page, ok, err := st.GetRemoteThreadHistoryCache(ctx, params)
		if err != nil || !ok {
			t.Fatalf("read replica: %v, %v", ok, err)
		}
		return page
	}
	appendMessage("m1")
	appendMessage("m2")
	newer := read(p)
	p.BeforeID, p.ExtendSteps = "m2", &newer.Earlier[0]
	older := read(p)
	appendMessage("m3")
	older.MergeSteps(newer.TurnItems, newer.Earlier)
	for len(older.Earlier) > 0 {
		g := older.Earlier[0]
		next := read(protocol.MessageListParams{ThreadID: p.ThreadID, PageTurnItems: true, BeforeItems: &g.TurnItemCursor, Limit: g.Limit, BeforeID: g.BeforeID})
		if !g.AdvancedBy(next) {
			t.Fatalf("new message shifted the step window: %+v", g)
		}
		next.MergeSteps(older.TurnItems, older.Earlier)
		older = next
		if len(older.Earlier) > 0 {
			appendMessage("m4")
		}
	}
	if len(older.TurnItems) != 300 || older.TurnItems[0].ID != "m1-000" || older.TurnItems[299].ID != "m2-149" {
		t.Fatalf("expected only the 300 calls from m1 and m2, got %d", len(older.TurnItems))
	}
}

// A page has up to 200 messages. Their runs are short, so it has all the steps
// of each, and no run but the long one lacks any.
func TestShortRunsAreNotCut(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Short runs"}))(t)
	must(st.writer.Execute(ctx, `WITH RECURSIVE m(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM m WHERE i<99)
		INSERT INTO messages(id,thread_id,run_id,role,created_at,updated_at)
		SELECT printf('m%04d',i),?,printf('r%04d',i),'assistant',i+1,i+1 FROM m`, th.ID))(t)
	must(st.writer.Execute(ctx, `WITH RECURSIVE k(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM k WHERE i<149)
		INSERT INTO turn_items(id,thread_id,run_id,message_id,kind,phase,ordinal,created_at,updated_at)
		SELECT printf('%s-%03d',m.id,i),thread_id,run_id,m.id,'command','done',i,created_at,updated_at
		FROM messages m, k WHERE thread_id=? AND (i<4 OR m.id='m0050')`, th.ID))(t)
	p := protocol.MessageListParams{ThreadID: th.ID, PageTurnItems: true, Limit: 200}
	page := must(st.ListMessages(ctx, p))(t)
	if n := len(must(json.Marshal(page.TurnItems))(t)); n > turnItemPageBytes {
		t.Fatalf("%d bytes of steps", n)
	}
	if len(page.Messages) != 100 || len(page.Earlier) != 1 || page.Earlier[0].RunID != "r0050" || len(page.TurnItems) != 99*4+turnItemPageRows {
		t.Fatalf("%d steps, gaps %+v", len(page.TurnItems), page.Earlier)
	}
	gap := page.Earlier[0]
	p.BeforeItems = &gap.TurnItemCursor
	if older := must(st.ListMessages(ctx, p))(t); !gap.AdvancedBy(older) || len(older.Earlier) != 0 || len(older.TurnItems) != 150-turnItemPageRows {
		t.Fatalf("the rest: %d steps, gaps %+v", len(older.TurnItems), older.Earlier)
	}
}

// A running step is sent apart from the gap it is in. The gap still loads
// if the step has ended by then, and so is one of those before the cursor.
func TestEarlierStepsLoadAfterAnOldStepEnds(t *testing.T) {
	var full protocol.MessageListResult
	for i := range 300 {
		full.TurnItems = append(full.TurnItems, protocol.TurnItem{ID: fmt.Sprintf("s%03d", i), RunID: "r", Ordinal: i, Phase: protocol.TurnPhaseDone})
	}
	full.TurnItems[100].Phase = protocol.TurnPhaseRunning
	page := full
	page.TurnItems = slices.Clone(full.TurnItems)
	PageCopiedItems(&page, protocol.MessageListParams{PageTurnItems: true})
	full.TurnItems[100].Phase = protocol.TurnPhaseDone
	gap, rows := page.Earlier[0], len(page.TurnItems)
	for len(page.Earlier) > 0 {
		gap = page.Earlier[0]
		page = full
		page.TurnItems = slices.Clone(full.TurnItems)
		PageCopiedItems(&page, protocol.MessageListParams{BeforeItems: &gap.TurnItemCursor})
		if !gap.AdvancedBy(page) {
			t.Fatalf("refused %d steps before %s, %d more", len(page.TurnItems), gap.BeforeItemID, len(page.Earlier))
		}
		rows += len(page.TurnItems)
	}
	if rows != 301 { // the one that ended twice
		t.Fatalf("%d rows", rows)
	}
}

// A gap says how many steps there are up to its end: on its page, with those sent
// apart, and in the whole run.
func TestGapCountsSteps(t *testing.T) {
	ctx, st := t.Context(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Counts"}))(t)
	for i, m := range []string{"old", "replaced", "new"} {
		must(st.writer.Execute(ctx, `INSERT INTO messages(id,thread_id,run_id,role,is_active,created_at,updated_at)
			VALUES(?,?,'run','assistant',?,?,1)`, m, th.ID, m != "replaced", i*1000+1))(t)
		must(st.writer.Execute(ctx, `WITH RECURSIVE calls(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM calls WHERE i<199)
			INSERT INTO turn_items(id,thread_id,run_id,message_id,kind,phase,created_at,updated_at)
			SELECT printf('%s%03d', ?, i),?,'run',?,'command',CASE i WHEN 5 THEN 'running' ELSE 'done' END,?+i,1 FROM calls`, m, th.ID, m, i*1000+2))(t)
	}
	p := protocol.MessageListParams{ThreadID: th.ID, Limit: 1, PageTurnItems: true}
	page := must(st.ListMessages(ctx, p))(t)
	for len(page.Earlier) > 0 {
		g := page.Earlier[0]
		end := 0
		if _, err := fmt.Sscanf(g.BeforeItemID, "new%d", &end); err != nil || g.FirstID != "new000" || g.Span != end || g.At != 200+end {
			t.Fatalf("wrong counts: %+v", g)
		}
		p.BeforeItems = &g.TurnItemCursor
		page = must(st.ListMessages(ctx, p))(t)
	}
	if p.BeforeItems == nil {
		t.Fatal("no gap")
	}
}
