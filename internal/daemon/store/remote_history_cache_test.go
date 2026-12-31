package store

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestRemoteThreadHistoryCacheCRUDAndPagination(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{DBPath: filepath.Join(t.TempDir(), "nova.sqlite")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	m1 := protocol.Message{ID: "m1", ThreadID: "th-remote", Role: protocol.RoleUser, Text: "first", CreatedAt: base}
	m2 := protocol.Message{ID: "m2", ThreadID: "th-remote", Role: protocol.RoleAssistant, Text: "second", CreatedAt: base.Add(time.Second)}
	m3 := protocol.Message{ID: "m3", ThreadID: "th-remote", Role: protocol.RoleUser, Text: "third", CreatedAt: base.Add(2 * time.Second)}
	m4 := protocol.Message{ID: "m4", ThreadID: "th-remote", Role: protocol.RoleAssistant, Text: "fourth", CreatedAt: base.Add(3 * time.Second)}

	addHosts(t, st, "host-boat")

	// Miss before upsert.
	if _, ok, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th-remote"}); err != nil || ok {
		t.Fatalf("expected cache miss, got ok=%v err=%v", ok, err)
	}

	// Metadata inserted BEFORE first history sync must NOT lock remote_has_more at 0.
	if err := st.UpsertRemoteThreadReplicaMeta(ctx, "host-boat", protocol.Thread{
		ID: "th-remote", Kind: protocol.ThreadKindThread, Title: "Pre-seeded Meta", HostID: "host-boat", UpdatedAt: base,
	}); err != nil {
		t.Fatalf("UpsertRemoteThreadReplicaMeta pre-seed: %v", err)
	}

	// Upsert newest page (m3, m4) with HasMore=true.
	latestRes := protocol.MessageListResult{
		Messages:  []protocol.Message{m3, m4},
		TurnItems: []protocol.TurnItem{{ID: "ti1", ThreadID: "th-remote", Kind: protocol.TurnItemCommand, Title: "go test"}},
		HasMore:   true,
		HighSeq:   42,
	}
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "host-boat", protocol.MessageListParams{ThreadID: "th-remote", Limit: 2}, latestRes); err != nil {
		t.Fatalf("Upsert latest: %v", err)
	}
	if syncSt := st.GetRemoteThreadHistorySyncState(ctx, "th-remote"); !syncSt.RemoteHasMore || syncSt.OldestMsgID != "m3" {
		t.Fatalf("expected RemoteHasMore=true after first history sync on pre-seeded meta row, got %+v", syncSt)
	}

	// Lookup host + timestamps.
	if hid, ok, err := st.LookupRemoteThreadHistoryCacheHost(ctx, "th-remote"); err != nil || !ok || hid != "host-boat" {
		t.Fatalf("LookupRemoteThreadHistoryCacheHost = (%q, %v, %v)", hid, ok, err)
	}
	tsMap, err := st.ListRemoteThreadHistoryCacheTimestamps(ctx, "host-boat")
	if err != nil || tsMap["th-remote"].IsZero() {
		t.Fatalf("ListRemoteThreadHistoryCacheTimestamps = (%+v, %v)", tsMap, err)
	}

	// Upsert older page (m1, m2) with BeforeID=m3 and a HIGHER HighSeq (99) —
	// older pages must NEVER advance the latest-page high_seq (must stay 42).
	olderRes := protocol.MessageListResult{
		Messages: []protocol.Message{m1, m2},
		HasMore:  false,
		HighSeq:  99,
	}
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "host-boat", protocol.MessageListParams{ThreadID: "th-remote", BeforeID: "m3", Limit: 2}, olderRes); err != nil {
		t.Fatalf("Upsert older: %v", err)
	}
	if gotSeq := st.GetRemoteThreadReplicaHighSeq(ctx, "th-remote"); gotSeq != 42 {
		t.Fatalf("older page must not advance latest high_seq: got %d, want 42", gotSeq)
	}

	// Reading latest page of 2 returns m3, m4 with HasMore=true (because m1, m2 are cached).
	gotLatest, ok, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th-remote", Limit: 2})
	if err != nil || !ok || !gotLatest.Cached || !gotLatest.HasMore || len(gotLatest.Messages) != 2 || gotLatest.Messages[0].ID != "m3" || gotLatest.Messages[1].ID != "m4" {
		t.Fatalf("Get latest page = (%+v, %v, %v)", gotLatest, ok, err)
	}
	if len(gotLatest.TurnItems) != 1 || gotLatest.TurnItems[0].ID != "ti1" {
		t.Fatalf("expected turn items preserved, got %+v", gotLatest.TurnItems)
	}

	// Reading older page before m3 returns m1, m2 with HasMore=false.
	gotOlder, ok, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th-remote", BeforeID: "m3", Limit: 2})
	if err != nil || !ok || !gotOlder.Cached || gotOlder.HasMore || len(gotOlder.Messages) != 2 || gotOlder.Messages[0].ID != "m1" || gotOlder.Messages[1].ID != "m2" {
		t.Fatalf("Get older page = (%+v, %v, %v)", gotOlder, ok, err)
	}

	// A subsequent partial latest-page refresh (HasMore=true) preserves older cached messages m1, m2.
	m4Updated := m4
	m4Updated.Text = "fourth-edited"
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "host-boat", protocol.MessageListParams{ThreadID: "th-remote", Limit: 2}, protocol.MessageListResult{
		Messages: []protocol.Message{m3, m4Updated},
		HasMore:  true,
		HighSeq:  45,
	}); err != nil {
		t.Fatalf("Upsert partial refresh: %v", err)
	}
	// A read that started before that one and ends after it changes nothing.
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "host-boat", protocol.MessageListParams{ThreadID: "th-remote", Limit: 2}, protocol.MessageListResult{
		Messages: []protocol.Message{m3},
		HighSeq:  44,
	}); err != nil {
		t.Fatalf("Upsert late read: %v", err)
	}
	stale := m3
	stale.Text = "stale"
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "host-boat", protocol.MessageListParams{ThreadID: "th-remote", BeforeID: "m4", Limit: 2}, protocol.MessageListResult{
		Messages:  []protocol.Message{{ID: "rolled-back", ThreadID: "th-remote", CreatedAt: base}, stale},
		TurnItems: []protocol.TurnItem{{ID: "stale", ThreadID: "th-remote"}},
		HighSeq:   44,
	}); err != nil {
		t.Fatalf("Upsert late older page: %v", err)
	}
	// Two older pages can also end in the wrong order, after the latest page.
	newer, older := m2, m2
	newer.UpdatedAt, older.UpdatedAt = m2.CreatedAt.Add(2*time.Second), m2.CreatedAt.Add(time.Second)
	older.Text = "stale"
	for _, late := range []protocol.MessageListResult{
		{Messages: []protocol.Message{newer}, HighSeq: 47},
		{Messages: []protocol.Message{older}, TurnItems: []protocol.TurnItem{{ID: "stale", ThreadID: "th-remote"}}, HighSeq: 46},
	} {
		if err := st.UpsertRemoteThreadHistoryCache(ctx, "host-boat", protocol.MessageListParams{ThreadID: "th-remote", BeforeID: "m3", Limit: 2}, late); err != nil {
			t.Fatalf("Upsert older page: %v", err)
		}
	}
	gotAll, ok, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th-remote", Limit: 10})
	if err != nil || !ok || len(gotAll.Messages) != 4 || gotAll.Messages[3].Text != "fourth-edited" || gotAll.Messages[2].Text != m3.Text || gotAll.Messages[1].Text != m2.Text ||
		slices.ContainsFunc(gotAll.TurnItems, func(it protocol.TurnItem) bool { return it.ID == "stale" }) {
		t.Fatalf("expected all 4 messages preserved with edit, got (%+v, %v, %v)", gotAll.Messages, ok, err)
	}

	// Upsert thread metadata + child metadata for thread.get, thread.children, and search.global.
	if err := st.UpsertRemoteThreadReplicaMeta(ctx, "host-boat", protocol.Thread{
		ID: "th-remote", Kind: protocol.ThreadKindThread, Title: "Sleeping Boat Feature", HostID: "host-boat", UpdatedAt: base.Add(time.Minute),
	}); err != nil {
		t.Fatalf("UpsertRemoteThreadReplicaMeta parent: %v", err)
	}
	if err := st.UpsertRemoteThreadReplicaMeta(ctx, "host-boat", protocol.Thread{
		ID: "th-child", ParentThreadID: "th-remote", Kind: protocol.ThreadKindSubagent, Title: "Subagent Worker", HostID: "host-boat", UpdatedAt: base.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("UpsertRemoteThreadReplicaMeta child: %v", err)
	}
	if rep, ok, err := st.GetRemoteThreadReplica(ctx, "th-remote"); err != nil || !ok || rep.Title != "Sleeping Boat Feature" {
		t.Fatalf("GetRemoteThreadReplica = (%+v, %v, %v)", rep, ok, err)
	}
	if kids, err := st.ListRemoteThreadChildrenReplica(ctx, "th-remote"); err != nil || len(kids) != 1 || kids[0].ID != "th-child" {
		t.Fatalf("ListRemoteThreadChildrenReplica = (%+v, %v)", kids, err)
	}

	// SearchGlobal finds replicated remote threads by both title and message body text!
	if sres, err := st.SearchGlobal(ctx, protocol.SearchGlobalParams{Query: "fourth-edited"}); err != nil || len(sres.Threads) != 1 || sres.Threads[0].ID != "th-remote" {
		t.Fatalf("SearchGlobal by replicated message text = (%+v, %v)", sres.Threads, err)
	}

	// SinceSeq incremental fast-path on hub replica returns Unchanged=true with empty messages.
	unchanged, ok, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th-remote", SinceSeq: 45})
	if err != nil || !ok || !unchanged.Unchanged || !unchanged.Cached || len(unchanged.Messages) != 0 || unchanged.HighSeq != 45 {
		t.Fatalf("GetRemoteThreadHistoryCache(SinceSeq=45) = (%+v, %v, %v)", unchanged, ok, err)
	}

	// A full authoritative refresh (HasMore=false, e.g. after rollback) replaces the list cleanly.
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "host-boat", protocol.MessageListParams{ThreadID: "th-remote", Limit: 200}, protocol.MessageListResult{
		Messages: []protocol.Message{m1, m2},
		HasMore:  false,
		HighSeq:  50,
	}); err != nil {
		t.Fatalf("Upsert authoritative refresh: %v", err)
	}
	gotRolledBack, ok, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th-remote", Limit: 200})
	if err != nil || !ok || len(gotRolledBack.Messages) != 2 || gotRolledBack.HasMore {
		t.Fatalf("expected rollback to trim cache to 2 messages, got (%+v, %v, %v)", gotRolledBack.Messages, ok, err)
	}

	// Delete by thread and delete by host.
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "host-boat", protocol.MessageListParams{ThreadID: "th-other"}, protocol.MessageListResult{Messages: []protocol.Message{m1}}); err != nil {
		t.Fatalf("Upsert th-other: %v", err)
	}
	if err := st.DeleteRemoteThreadHistoryCache(ctx, "host-boat", "th-remote"); err != nil {
		t.Fatalf("DeleteRemoteThreadHistoryCache: %v", err)
	}
	if _, ok, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th-remote"}); err != nil || ok {
		t.Fatalf("expected th-remote deleted, got ok=%v err=%v", ok, err)
	}
	if err := st.DeleteRemoteThreadHistoryCacheForHost(ctx, "host-boat"); err != nil {
		t.Fatalf("DeleteRemoteThreadHistoryCacheForHost: %v", err)
	}
	if _, ok, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th-other"}); err != nil || ok {
		t.Fatalf("expected th-other deleted with host, got ok=%v err=%v", ok, err)
	}
}

func TestStoreListMessagesSinceSeqIncrementalSync(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{DBPath: filepath.Join(t.TempDir(), "nova.sqlite")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Incremental Sync"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := st.CreateMessage(ctx, protocol.Message{
		ThreadID: th.ID,
		Role:     protocol.RoleUser,
		Text:     "hello incremental",
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	if _, err := st.EventSink().Commit(ctx, CommitRequest{
		ThreadID: th.ID,
		Events:   []EventInput{{ThreadID: th.ID, EventType: string(protocol.RealtimeHint), Payload: []byte(`{"table":"messages"}`)}},
	}); err != nil {
		t.Fatalf("EventSink.Commit 1: %v", err)
	}

	full, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil || full.Unchanged || len(full.Messages) != 1 || full.HighSeq <= 0 {
		t.Fatalf("initial ListMessages = (%+v, %v)", full, err)
	}

	// Same SinceSeq -> fast-path Unchanged=true with empty slice.
	same, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50, SinceSeq: full.HighSeq})
	if err != nil || !same.Unchanged || len(same.Messages) != 0 || same.HighSeq != full.HighSeq {
		t.Fatalf("ListMessages(SinceSeq=%d) = (%+v, %v), want Unchanged", full.HighSeq, same, err)
	}

	// Event on a DIFFERENT thread still returns Unchanged=true for th.ID (with updated HighSeq).
	other, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Other Thread"})
	if err != nil {
		t.Fatalf("CreateThread other: %v", err)
	}
	if _, err := st.EventSink().Commit(ctx, CommitRequest{
		ThreadID: other.ID,
		Events:   []EventInput{{ThreadID: other.ID, EventType: string(protocol.RealtimeHint), Payload: []byte(`{"table":"messages"}`)}},
	}); err != nil {
		t.Fatalf("EventSink.Commit other: %v", err)
	}
	stillSame, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50, SinceSeq: full.HighSeq})
	if err != nil || !stillSame.Unchanged || len(stillSame.Messages) != 0 || stillSame.HighSeq <= full.HighSeq {
		t.Fatalf("ListMessages after other-thread event = (%+v, %v), want Unchanged with bumped HighSeq", stillSame, err)
	}

	// New message + event on th.ID invalidates SinceSeq and returns full updated messages.
	if _, err := st.CreateMessage(ctx, protocol.Message{
		ThreadID: th.ID,
		Role:     protocol.RoleAssistant,
		Text:     "second message",
	}); err != nil {
		t.Fatalf("CreateMessage 2: %v", err)
	}
	if _, err := st.EventSink().Commit(ctx, CommitRequest{
		ThreadID: th.ID,
		Events:   []EventInput{{ThreadID: th.ID, EventType: string(protocol.RealtimeHint), Payload: []byte(`{"table":"messages"}`)}},
	}); err != nil {
		t.Fatalf("EventSink.Commit 2: %v", err)
	}
	changed, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50, SinceSeq: stillSame.HighSeq})
	if err != nil || changed.Unchanged || len(changed.Messages) != 2 {
		t.Fatalf("ListMessages after new message = (%+v, %v), want 2 messages with Unchanged=false", changed, err)
	}
}

// The copy of a chat marks where messages are missing, gives none from the
// other side of such a gap with a page, and forgets it once it is filled.
func TestRemoteThreadHistoryCacheKnowsItsGaps(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, Options{DBPath: filepath.Join(t.TempDir(), "nova.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	addHosts(t, st, "host")
	start := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	seq := int64(0)
	save := func(before string, from, to int) {
		t.Helper()
		seq++
		res := protocol.MessageListResult{HasMore: from > 1, HighSeq: seq}
		for n := from; n <= to; n++ {
			res.Messages = append(res.Messages, protocol.Message{ID: fmt.Sprintf("m%02d", n), ThreadID: "th", CreatedAt: start.Add(time.Duration(n) * time.Minute)})
		}
		if err := st.UpsertRemoteThreadHistoryCache(ctx, "host", protocol.MessageListParams{ThreadID: "th", BeforeID: before}, res); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what, before, want string, more bool, gap string) {
		t.Helper()
		got, _, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th", BeforeID: before, Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		ids := ""
		if n := len(got.Messages); n > 0 {
			ids = fmt.Sprintf("%s-%s (%d)", got.Messages[0].ID, got.Messages[n-1].ID, n)
		}
		if ids != want || got.HasMore != more {
			t.Errorf("%s: got %s, more: %v, want %s, more: %v", what, ids, got.HasMore, want, more)
		}
		all, err := st.ListRemoteThreadHistoryCacheStatus(ctx, "host")
		if one := st.GetRemoteThreadHistorySyncState(ctx, "th"); err != nil || one.GapMsgID != gap || all["th"].GapMsgID != gap {
			t.Errorf("%s: gap before %q and %q, want %q (%v)", what, one.GapMsgID, all["th"].GapMsgID, gap, err)
		}
	}

	save("", 1, 5)
	check("complete", "", "m01-m05 (5)", false, "")
	save("", 4, 7)
	check("a page that joins", "", "m01-m07 (7)", false, "")
	save("", 21, 23)
	check("a page that doesn't", "", "m21-m23 (3)", true, "m21")
	check("behind the gap", "m21", "m01-m07 (7)", false, "m21")
	save("", 21, 24)
	check("the same page again", "", "m21-m24 (4)", true, "m21")
	save("", 22, 25)
	check("a page after the gap", "", "m21-m25 (5)", true, "m21")
	save("m21", 15, 20)
	check("half filled", "", "m15-m25 (11)", true, "m15")
	save("m40", 30, 39)
	check("a page that goes with nothing here", "", "m15-m25 (11)", true, "m15")
	save("", 31, 33)
	check("a second gap", "", "m31-m33 (3)", true, "m31")
	check("between the gaps", "m31", "m15-m25 (11)", true, "m31")
	save("m31", 24, 30)
	check("the second one filled", "", "m15-m33 (19)", true, "m15")
	save("m15", 6, 14)
	check("both filled", "", "m01-m33 (33)", false, "")

	save("", 41, 42)
	if got, _, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "th", Limit: 200, SinceSeq: seq}); err != nil || !got.Unchanged || !got.HasMore {
		t.Errorf("unchanged, after a gap: %+v %v", got, err)
	}

	// Messages of exactly one time can be on both sides of where a page begins.
	twin := func(id string) protocol.Message {
		return protocol.Message{ID: id, ThreadID: "twins", CreatedAt: start}
	}
	for _, res := range []protocol.MessageListResult{
		{Messages: []protocol.Message{twin("a"), twin("b")}, HighSeq: 1},
		{Messages: []protocol.Message{twin("b")}, HasMore: true, HighSeq: 2},
	} {
		if err := st.UpsertRemoteThreadHistoryCache(ctx, "host", protocol.MessageListParams{ThreadID: "twins"}, res); err != nil {
			t.Fatal(err)
		}
	}
	if got, _, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "twins"}); err != nil || len(got.Messages) != 2 {
		t.Errorf("%d messages of one time, want 2 (%v)", len(got.Messages), err)
	}
	// With a gap between them, those from before it don't show after it.
	late := twin("c")
	late.CreatedAt = start.Add(time.Second)
	if err := st.UpsertRemoteThreadHistoryCache(ctx, "host", protocol.MessageListParams{ThreadID: "twins"}, protocol.MessageListResult{Messages: []protocol.Message{twin("0"), late}, HasMore: true, HighSeq: 3}); err != nil {
		t.Fatal(err)
	}
	if got, _, err := st.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: "twins", Limit: 2}); err != nil || len(got.Messages) != 2 || got.Messages[0].ID != "0" || !got.HasMore {
		t.Errorf("after a gap between messages of one time: %+v (%v)", got.Messages, err)
	}
}
