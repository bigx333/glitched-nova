package client

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestClientWorkspaceAndThreadHistoryCache(t *testing.T) {
	ctx := context.Background()
	cachePath := filepath.Join(t.TempDir(), ClientCacheFileName)

	cache, err := OpenClientCache(ctx, cachePath)
	if err != nil {
		t.Fatalf("OpenClientCache: %v", err)
	}
	defer func() { _ = cache.Close() }()

	// Local Mac hub is intentionally excluded from client-cache.sqlite (reads directly from local nova.sqlite).
	if ShouldUseClientCache("") || ShouldUseClientCache(LocalHubID) {
		t.Fatal("expected ShouldUseClientCache to return false for local hub")
	}
	if !ShouldUseClientCache("hub-a") {
		t.Fatal("expected ShouldUseClientCache to return true for remote hub")
	}
	if err := cache.SaveWorkspace(ctx, LocalHubID, ClientWorkspaceCache{Threads: []protocol.Thread{{ID: "th-local"}}}); err != nil {
		t.Fatalf("SaveWorkspace(local): %v", err)
	}
	if _, ok := cache.LoadWorkspace(ctx, LocalHubID); ok {
		t.Fatal("expected local hub never stored in client-cache.sqlite")
	}

	// Workspace cache miss -> save -> load -> hub isolation.
	if _, ok := cache.LoadWorkspace(ctx, "hub-a"); ok {
		t.Fatal("expected workspace cache miss")
	}
	ws := ClientWorkspaceCache{
		Projects: []protocol.Project{{ID: "p1", Name: "Nova"}},
		Threads:  []protocol.Thread{{ID: "th-1", Title: "Sleepy chat", HostID: "sbx_boat_1"}},
		Hosts:    []protocol.Host{{ID: "sbx_boat_1", Name: "boat-1", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusStopped}},
	}
	if err := cache.SaveWorkspace(ctx, "hub-a", ws); err != nil {
		t.Fatalf("SaveWorkspace: %v", err)
	}
	gotWS, ok := cache.LoadWorkspace(ctx, "hub-a")
	if !ok || len(gotWS.Threads) != 1 || gotWS.Threads[0].ID != "th-1" || len(gotWS.Hosts) != 1 {
		t.Fatalf("LoadWorkspace = (%+v, %v)", gotWS, ok)
	}
	if _, ok := cache.LoadWorkspace(ctx, "hub-b"); ok {
		t.Fatal("expected hub-b workspace cache isolated from hub-a")
	}

	// Thread history cache: pagination, partial refresh preservation, rollback replacement, delete.
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	m1 := protocol.Message{ID: "m1", ThreadID: "th-1", Role: protocol.RoleUser, Text: "one", CreatedAt: base}
	m2 := protocol.Message{ID: "m2", ThreadID: "th-1", Role: protocol.RoleAssistant, Text: "two", CreatedAt: base.Add(time.Second)}
	m3 := protocol.Message{ID: "m3", ThreadID: "th-1", Role: protocol.RoleUser, Text: "three", CreatedAt: base.Add(2 * time.Second)}
	m4 := protocol.Message{ID: "m4", ThreadID: "th-1", Role: protocol.RoleAssistant, Text: "four", CreatedAt: base.Add(3 * time.Second)}

	if err := cache.SaveThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 2}, protocol.MessageListResult{
		Messages:  []protocol.Message{m3, m4},
		TurnItems: []protocol.TurnItem{{ID: "ti1", ThreadID: "th-1", Kind: protocol.TurnItemCommand, Title: "ls"}},
		HasMore:   true,
		HighSeq:   10,
	}); err != nil {
		t.Fatalf("SaveThreadHistory latest: %v", err)
	}
	// Older page with HasMore=true preserves HasMore=true on local read so the UI
	// keeps pagination enabled until the hub confirms no older rows remain.
	if err := cache.SaveThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", BeforeID: "m3", Limit: 2}, protocol.MessageListResult{
		Messages: []protocol.Message{m1, m2},
		HasMore:  true,
		HighSeq:  99,
	}); err != nil {
		t.Fatalf("SaveThreadHistory older (hasMore=true): %v", err)
	}
	if gotSeq := cache.ThreadHighSeq(ctx, "hub-a", "th-1"); gotSeq != 10 {
		t.Fatalf("older page must not advance latest high_seq: got %d, want 10", gotSeq)
	}
	if partialOlder, ok := cache.LoadThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", BeforeID: "m3", Limit: 2}); !ok || !partialOlder.HasMore || len(partialOlder.Messages) != 2 {
		t.Fatalf("expected HasMore=true when hub still has older rows, got (%+v, %v)", partialOlder, ok)
	}
	// Once the hub confirms HasMore=false on the oldest edge, local read reports HasMore=false.
	if err := cache.SaveThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", BeforeID: "m3", Limit: 2}, protocol.MessageListResult{
		Messages: []protocol.Message{m1, m2},
		HasMore:  false,
		HighSeq:  99,
	}); err != nil {
		t.Fatalf("SaveThreadHistory older: %v", err)
	}

	gotPage, ok := cache.LoadThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 2})
	if !ok || !gotPage.Cached || !gotPage.HasMore || len(gotPage.Messages) != 2 || gotPage.Messages[0].ID != "m3" || gotPage.Messages[1].ID != "m4" {
		t.Fatalf("LoadThreadHistory latest = (%+v, %v)", gotPage, ok)
	}
	if len(gotPage.TurnItems) != 1 || gotPage.TurnItems[0].ID != "ti1" {
		t.Fatalf("expected turn items preserved, got %+v", gotPage.TurnItems)
	}
	gotOlder, ok := cache.LoadThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", BeforeID: "m3", Limit: 2})
	if !ok || !gotOlder.Cached || gotOlder.HasMore || len(gotOlder.Messages) != 2 || gotOlder.Messages[0].ID != "m1" || gotOlder.Messages[1].ID != "m2" {
		t.Fatalf("LoadThreadHistory older = (%+v, %v)", gotOlder, ok)
	}

	// Partial refresh (HasMore=true) preserves older cached messages.
	m4Edited := m4
	m4Edited.Text = "four-edited"
	if err := cache.SaveThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 2}, protocol.MessageListResult{
		Messages: []protocol.Message{m3, m4Edited},
		HasMore:  true,
		HighSeq:  12,
	}); err != nil {
		t.Fatalf("SaveThreadHistory partial refresh: %v", err)
	}
	gotAll, ok := cache.LoadThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 10})
	if !ok || len(gotAll.Messages) != 4 || gotAll.Messages[3].Text != "four-edited" {
		t.Fatalf("expected 4 messages with edit, got (%+v, %v)", gotAll.Messages, ok)
	}

	// Authoritative refresh (HasMore=false) trims rolled-back messages.
	if err := cache.SaveThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 200}, protocol.MessageListResult{
		Messages: []protocol.Message{m1, m2},
		HasMore:  false,
		HighSeq:  15,
	}); err != nil {
		t.Fatalf("SaveThreadHistory rollback: %v", err)
	}
	gotTrimmed, ok := cache.LoadThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 200})
	if !ok || len(gotTrimmed.Messages) != 2 || gotTrimmed.HasMore {
		t.Fatalf("expected 2 messages after rollback, got (%+v, %v)", gotTrimmed.Messages, ok)
	}

	// Persistence across reopen.
	if err := cache.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cache2, err := OpenClientCache(ctx, cachePath)
	if err != nil {
		t.Fatalf("reopen OpenClientCache: %v", err)
	}
	defer func() { _ = cache2.Close() }()
	if reopened, ok := cache2.LoadThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 200}); !ok || len(reopened.Messages) != 2 || reopened.HighSeq != 15 {
		t.Fatalf("expected persisted history after reopen, got (%+v, %v)", reopened, ok)
	}
	if gotSeq := cache2.ThreadHighSeq(ctx, "hub-a", "th-1"); gotSeq != 15 {
		t.Fatalf("ThreadHighSeq = %d, want 15", gotSeq)
	}
	// Unchanged sync only bumps HighSeq when SinceSeq matches the stored cursor.
	if err := cache2.SaveThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 200, SinceSeq: 7}, protocol.MessageListResult{
		HighSeq:   99,
		Unchanged: true,
	}); err != nil {
		t.Fatalf("SaveThreadHistory mismatched unchanged: %v", err)
	}
	if gotSeq := cache2.ThreadHighSeq(ctx, "hub-a", "th-1"); gotSeq != 15 {
		t.Fatalf("mismatched SinceSeq must not advance HighSeq: got %d, want 15", gotSeq)
	}
	if err := cache2.SaveThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 200, SinceSeq: 15}, protocol.MessageListResult{
		HasMore:   true,
		HighSeq:   22,
		Unchanged: true,
	}); err != nil {
		t.Fatalf("SaveThreadHistory unchanged: %v", err)
	}
	if gotSeq := cache2.ThreadHighSeq(ctx, "hub-a", "th-1"); gotSeq != 22 {
		t.Fatalf("ThreadHighSeq after unchanged = %d, want 22", gotSeq)
	}
	if afterTouch, ok := cache2.LoadThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1", Limit: 200}); !ok || len(afterTouch.Messages) != 2 || afterTouch.HasMore {
		t.Fatalf("expected messages intact and HasMore=false after unchanged sync on complete history, got (%+v, %v)", afterTouch, ok)
	}

	// Delete single thread and remove whole hub cache.
	if err := cache2.DeleteThreadHistory(ctx, "hub-a", "th-1"); err != nil {
		t.Fatalf("DeleteThreadHistory: %v", err)
	}
	if _, ok := cache2.LoadThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th-1"}); ok {
		t.Fatal("expected th-1 deleted")
	}
	if err := cache2.RemoveHub(ctx, "hub-a"); err != nil {
		t.Fatalf("RemoveHub: %v", err)
	}
	if _, ok := cache2.LoadWorkspace(ctx, "hub-a"); ok {
		t.Fatal("expected hub-a workspace cache removed")
	}
}

// Two reads of a chat can end in the wrong order. The older one leaves what is
// cached as it is.
func TestOlderReadDoesNotReplaceNewerHistory(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	msg := func(id, text string, at int) protocol.Message {
		return protocol.Message{ID: id, ThreadID: "th", Text: text, CreatedAt: base.Add(time.Duration(at) * time.Second)}
	}
	reply := msg("m3", "a longer reply", 3)
	reply.UpdatedAt = base.Add(9 * time.Second)
	cached := protocol.MessageListResult{Messages: []protocol.Message{msg("m2", "two", 2), reply}, HasMore: true, HighSeq: 20}
	early := reply
	early.Text, early.UpdatedAt = "a", base.Add(4*time.Second)
	late := reply
	late.Text, late.UpdatedAt = "a longer reply, done", base.Add(10*time.Second)

	for _, tc := range []struct {
		name string
		p    protocol.MessageListParams
		res  protocol.MessageListResult
		want string
	}{
		{"older page", protocol.MessageListParams{BeforeID: "m2"}, protocol.MessageListResult{Messages: []protocol.Message{msg("m1", "one", 1)}, HighSeq: 10}, "two|a longer reply"},
		{"page as new, older text", protocol.MessageListParams{BeforeID: "m3"}, protocol.MessageListResult{Messages: []protocol.Message{msg("m1", "one", 1), early}, HighSeq: 20}, "one|two|a longer reply"},
		{"same event, older text", protocol.MessageListParams{}, protocol.MessageListResult{Messages: []protocol.Message{msg("m2", "two", 2), early}, HighSeq: 20}, "two|a longer reply"},
		{"same event, newer text", protocol.MessageListParams{}, protocol.MessageListResult{Messages: []protocol.Message{msg("m2", "two", 2), late}, HighSeq: 20}, "two|a longer reply, done"},
		{"hub started over", protocol.MessageListParams{SinceSeq: 20}, protocol.MessageListResult{Messages: []protocol.Message{msg("m1", "one", 1)}, HighSeq: 3}, "one"},
		{"hub started over without events", protocol.MessageListParams{SinceSeq: 20}, protocol.MessageListResult{Messages: []protocol.Message{msg("m1", "one", 1)}}, "one"},
		{"hub started over, older of two", protocol.MessageListParams{SinceSeq: 30}, protocol.MessageListResult{Messages: []protocol.Message{msg("m1", "one", 1)}, HighSeq: 19}, "two|a longer reply"},
		{"hub's old copy", protocol.MessageListParams{SinceSeq: 20}, protocol.MessageListResult{Messages: []protocol.Message{msg("m1", "one", 1)}, HighSeq: 3, Cached: true}, "two|a longer reply"},
		{"hub has no copy", protocol.MessageListParams{SinceSeq: 20}, protocol.MessageListResult{Cached: true}, "two|a longer reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache, err := OpenClientCache(ctx, filepath.Join(t.TempDir(), ClientCacheFileName))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cache.Close() }()
			tc.p.ThreadID = "th"
			if err := cache.SaveThreadHistory(ctx, "hub", protocol.MessageListParams{ThreadID: "th"}, cached); err != nil {
				t.Fatal(err)
			}
			if err := cache.SaveThreadHistory(ctx, "hub", tc.p, tc.res); err != nil {
				t.Fatal(err)
			}
			got, _ := cache.LoadThreadHistory(ctx, "hub", protocol.MessageListParams{ThreadID: "th"})
			if tc.want == "one" && got.HighSeq != tc.res.HighSeq {
				t.Fatalf("the next read asks from %d, want %d", got.HighSeq, tc.res.HighSeq)
			}
			var texts []string
			for _, m := range got.Messages {
				texts = append(texts, m.Text)
			}
			if s := strings.Join(texts, "|"); s != tc.want {
				t.Fatalf("cached %q, want %q", s, tc.want)
			}
		})
	}
}

// A message that waits on the hub can go without an event, so a copy of it
// would stay after it was cancelled.
func TestHistoryCacheLeavesOutWhatWaitsOnTheHub(t *testing.T) {
	c, err := OpenClientCache(t.Context(), filepath.Join(t.TempDir(), "cache.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	p := protocol.MessageListParams{ThreadID: "th", Limit: 50}
	if err := c.SaveThreadHistory(t.Context(), "https://hub.example", p, protocol.MessageListResult{
		HighSeq: 5, Messages: []protocol.Message{{ID: "m", ThreadID: "th", Role: protocol.RoleUser, Text: "hi", CreatedAt: time.Now()}},
		Queue: []protocol.QueuedMessage{{ID: "q", ThreadID: "th", Mode: "queue"}, {ID: "w", ThreadID: "th", Mode: protocol.QueuedMessageModeWaiting}},
	}); err != nil {
		t.Fatal(err)
	}
	if res, ok := c.LoadThreadHistory(t.Context(), "https://hub.example", p); !ok || len(res.Queue) != 1 || res.Queue[0].ID != "q" {
		t.Errorf("cached %+v %v", res.Queue, ok)
	}
}

// A latest page that doesn't reach back to the cached messages takes their
// place: nothing would tell that some are missing in between.
func TestClientCacheKeepsNoMessagesFromBeforeAGap(t *testing.T) {
	ctx := context.Background()
	cache, err := OpenClientCache(ctx, filepath.Join(t.TempDir(), ClientCacheFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	start := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	page := func(from, to int, more bool) protocol.MessageListResult {
		res := protocol.MessageListResult{HasMore: more, HighSeq: int64(to)}
		for n := from; n < to; n++ {
			at := start.Add(time.Duration(n) * time.Minute)
			res.Messages = append(res.Messages, protocol.Message{ID: fmt.Sprintf("m%02d", n), ThreadID: "th", CreatedAt: at, UpdatedAt: at})
		}
		return res
	}
	p := protocol.MessageListParams{ThreadID: "th", Limit: 200}
	for _, step := range []struct {
		res       protocol.MessageListResult
		first, n  int
		moreAfter bool
	}{
		{page(0, 3, false), 0, 3, false},
		{page(1, 5, true), 0, 5, false}, // joins them, and they are the first ones
		{page(8, 12, true), 8, 4, true},
		{page(9, 13, true), 8, 5, true},
	} {
		if err := cache.SaveThreadHistory(ctx, "hub-a", p, step.res); err != nil {
			t.Fatal(err)
		}
		got, ok := cache.LoadThreadHistory(ctx, "hub-a", p)
		if !ok || len(got.Messages) != step.n || got.Messages[0].ID != fmt.Sprintf("m%02d", step.first) || got.HasMore != step.moreAfter {
			t.Errorf("after the page to %d: %d messages, more: %v, want %d from %d, more: %v", step.res.HighSeq, len(got.Messages), got.HasMore, step.n, step.first, step.moreAfter)
		}
	}
	// Messages of one millisecond can be on both sides of where a page begins,
	// and one after it can be gone.
	twins := page(8, 14, true)
	twins.Messages[1].CreatedAt = twins.Messages[0].CreatedAt
	gone := twins.Messages[1]
	gone.ID, gone.CreatedAt = "gone", gone.CreatedAt.Add(time.Microsecond)
	twins.Messages = append(twins.Messages, gone)
	if err := cache.SaveThreadHistory(ctx, "hub-a", p, twins); err != nil {
		t.Fatal(err)
	}
	twins.Messages = twins.Messages[1:6]
	if err := cache.SaveThreadHistory(ctx, "hub-a", p, twins); err != nil {
		t.Fatal(err)
	}
	if got, ok := cache.LoadThreadHistory(ctx, "hub-a", p); !ok || len(got.Messages) != 6 {
		t.Errorf("%d messages after a page that begins between two of one time, want 6", len(got.Messages))
	}
	// An older page can come after the gap, or from a copy that has a gap itself.
	older := page(0, 1, false)
	older.HighSeq = 14
	for before, copied := range map[string]bool{"m01": false, "m08": true} {
		older.Cached = copied
		if err := cache.SaveThreadHistory(ctx, "hub-a", protocol.MessageListParams{ThreadID: "th", BeforeID: before, Limit: 200}, older); err != nil {
			t.Fatal(err)
		}
		if got, ok := cache.LoadThreadHistory(ctx, "hub-a", p); !ok || len(got.Messages) != 6 || !got.HasMore {
			t.Errorf("after an older page before %s: %d messages, more: %v", before, len(got.Messages), got.HasMore)
		}
	}
}

func TestCachedEarlierSteps(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), ClientCacheFileName)
	c, err := OpenClientCache(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { c.Close() }()
	p := protocol.MessageListParams{ThreadID: "t", PageTurnItems: true}
	call := func(id string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ThreadID: "t", RunID: "r", MessageID: "m", Phase: protocol.TurnPhaseDone, Title: "real " + id}
	}
	a, b, d := call("a"), call("b"), call("d")
	var gap, smaller protocol.EarlierItems
	gap.Add(a)
	gap.Add(b)
	gap.BeforeItemID = d.ID
	smaller.Add(a)
	smaller.BeforeItemID = b.ID
	latest := protocol.MessageListResult{Messages: []protocol.Message{{ID: "m", ThreadID: "t", RunID: "r", Text: "hello"}}, HighSeq: 27, ActiveRunID: "r", TurnItems: []protocol.TurnItem{d}, Earlier: []protocol.EarlierItems{gap}}
	save := func(cur *protocol.TurnItemCursor, r protocol.MessageListResult) {
		t.Helper()
		params := p
		params.BeforeItems = cur
		if err := c.SaveThreadHistory(ctx, "hub", params, r); err != nil {
			t.Fatal(err)
		}
	}
	check := func(n, missing int) {
		t.Helper()
		page, ok := c.LoadThreadHistory(ctx, "hub", p)
		if !ok || len(page.TurnItems) != n || len(page.Earlier) != missing || len(page.Messages) != 1 || page.Messages[0].Text != "hello" || page.HighSeq != 27 || page.ActiveRunID != "r" {
			t.Fatalf("bad copy %+v", page)
		}
		for _, it := range page.TurnItems {
			if it.Title != "real "+it.ID {
				t.Fatalf("lost row %+v", it)
			}
		}
	}
	save(nil, latest)
	check(1, 1)
	save(&gap.TurnItemCursor, protocol.MessageListResult{TurnItems: []protocol.TurnItem{b}, Earlier: []protocol.EarlierItems{smaller}})
	save(nil, latest)
	check(2, 1)
	save(&smaller.TurnItemCursor, protocol.MessageListResult{TurnItems: []protocol.TurnItem{a}})
	latest.Earlier[0].Failed++
	failed := d
	failed.Phase, failed.UpdatedAt = protocol.TurnPhaseFailed, time.Unix(2, 0)
	update := latest
	update.TurnItems = []protocol.TurnItem{failed}
	save(nil, update)
	d.Phase, d.UpdatedAt = protocol.TurnPhaseRunning, time.Unix(1, 0)
	latest.TurnItems = []protocol.TurnItem{d}
	save(nil, latest)
	c.Close()
	c, err = OpenClientCache(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	check(3, 0)
	if got, _ := c.LoadThreadHistory(ctx, "hub", p); got.TurnItems[2].Phase != protocol.TurnPhaseFailed {
		t.Fatal("a late partial page overwrote the cached failure")
	}
	// A complete replacement can still remove the deleted steps.
	update.Earlier = nil
	save(nil, update)
	check(1, 0)
}

func TestCachedRunUsesOldestLoadedBoundary(t *testing.T) {
	ctx := t.Context()
	c, err := OpenClientCache(ctx, filepath.Join(t.TempDir(), ClientCacheFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	p := protocol.MessageListParams{ThreadID: "t", PageTurnItems: true, Limit: 1}
	a := protocol.TurnItem{ID: "a", RunID: "r", Phase: protocol.TurnPhaseFailed}
	b := protocol.TurnItem{ID: "b", RunID: "r"}
	d := protocol.TurnItem{ID: "d", MessageID: "m2", RunID: "r"}
	var large, small protocol.EarlierItems
	large.Add(a)
	large.Add(b)
	large.BeforeItemID = d.ID
	small.Add(a)
	small.BeforeID, small.BeforeItemID = "m2", b.ID
	newer := protocol.MessageListResult{Messages: []protocol.Message{{ID: "m2", RunID: "r", CreatedAt: time.Unix(2, 0)}},
		TurnItems: []protocol.TurnItem{d}, Earlier: []protocol.EarlierItems{large}, HasMore: true}
	older := protocol.MessageListResult{Messages: []protocol.Message{{ID: "m1", RunID: "r", CreatedAt: time.Unix(1, 0)}},
		TurnItems: []protocol.TurnItem{b}, Earlier: []protocol.EarlierItems{small}}
	// The two message pages both carry a count for the unlinked failure.
	save := func(page protocol.MessageListResult) {
		t.Helper()
		if err := c.SaveThreadHistory(ctx, "hub", p, page); err != nil {
			t.Fatal(err)
		}
	}
	save(newer)
	p.BeforeID = "m2"
	save(older)
	p.BeforeID = ""
	save(newer)
	p.Limit = 2
	small.Span = 1 // The app counts the steps if the hub doesn't.
	got, ok := c.LoadThreadHistory(ctx, "hub", p)
	if !ok || len(got.TurnItems) != 2 || len(got.Earlier) != 1 || got.Earlier[0] != small {
		t.Fatalf("expected one failure before b: %+v", got.Earlier)
	}
	p.BeforeItems = &small.TurnItemCursor
	save(protocol.MessageListResult{TurnItems: []protocol.TurnItem{a}})
	p.BeforeItems = nil
	if got, _ := c.LoadThreadHistory(ctx, "hub", p); len(got.TurnItems) != 3 || len(got.Earlier) != 0 {
		t.Fatalf("a stale count survived loading the first call: %+v", got)
	}
}

func TestCacheJoinsLatePageAtCurrentStep(t *testing.T) {
	ctx := t.Context()
	c, err := OpenClientCache(ctx, filepath.Join(t.TempDir(), ClientCacheFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	p := protocol.MessageListParams{ThreadID: "t", PageTurnItems: true, Limit: 1}
	save := func(page protocol.MessageListResult) {
		t.Helper()
		if err := c.SaveThreadHistory(ctx, "hub", p, page); err != nil {
			t.Fatal(err)
		}
	}
	b := protocol.TurnItem{ID: "b", RunID: "r", MessageID: "m2"}
	opened := protocol.TurnItem{ID: "c", RunID: "r", MessageID: "m2", Phase: protocol.TurnPhaseFailed}
	last := protocol.TurnItem{ID: "d", RunID: "r", MessageID: "m2"}
	var start, current, older protocol.EarlierItems
	start.Add(b)
	start.Add(opened)
	start.Limit, start.BeforeItemID, start.ThroughID = 1, last.ID, "m2"
	m2 := protocol.Message{ID: "m2", RunID: "r", CreatedAt: time.Unix(2, 0)}
	save(protocol.MessageListResult{Messages: []protocol.Message{m2},
		TurnItems: []protocol.TurnItem{last}, Earlier: []protocol.EarlierItems{start}, HasMore: true})
	// The item-only reply is saved before the older message page.
	current.Add(b)
	current.Limit, current.BeforeItemID, current.ThroughID = 1, opened.ID, "m2"
	p.BeforeItems = &start.TurnItemCursor
	save(protocol.MessageListResult{TurnItems: []protocol.TurnItem{opened}, Earlier: []protocol.EarlierItems{current}})
	// A refresh appends m3 while the older page is in flight.
	p.BeforeItems, p.Limit = nil, 2
	save(protocol.MessageListResult{Messages: []protocol.Message{m2, {ID: "m3", RunID: "next", CreatedAt: time.Unix(3, 0)}},
		TurnItems: []protocol.TurnItem{opened, last}, Earlier: []protocol.EarlierItems{current}, HasMore: true})
	p.BeforeID, p.Limit, p.ExtendSteps = "m2", 1, &start
	older.Add(protocol.TurnItem{ID: "a", RunID: "r", MessageID: "m1"})
	older.BeforeID, older.Limit, older.NewerMessages = "m2", 1, 1
	save(protocol.MessageListResult{Messages: []protocol.Message{{ID: "m1", RunID: "r", CreatedAt: time.Unix(1, 0)}},
		Earlier: []protocol.EarlierItems{older}})
	p.BeforeID, p.Limit, p.ExtendSteps = "", 3, nil
	got, ok := c.LoadThreadHistory(ctx, "hub", p)
	if !ok || len(got.TurnItems) != 2 || len(got.Earlier) != 1 {
		t.Fatalf("incomplete saved history: %+v", got.Earlier)
	}
	if g := got.Earlier[0]; g.ThroughID != "m2" || g.Limit != 2 || g.FirstID != "a" || g.BeforeItemID != "c" || g.Rows != 2 || g.Failed != 0 || g.NewerMessages != 0 {
		t.Fatalf("stale saved extension: %+v", g)
	}
}

// A copy that an app stored before the hub counted the steps can lack some without
// a sign of it. It is read again once, and then has the place where they are missing.
func TestCopyWithMissingStepsRepairsItself(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), ClientCacheFileName)
	p := protocol.MessageListParams{ThreadID: "t", PageTurnItems: true}
	step := func(from, to int) (items []protocol.TurnItem) {
		for i := from; i < to; i++ {
			items = append(items, protocol.TurnItem{ID: fmt.Sprintf("s%02d", i), ThreadID: "t", RunID: "r", MessageID: "m", Ordinal: i, Phase: protocol.TurnPhaseDone, CreatedAt: time.Unix(1, 0)})
		}
		return items
	}
	page := protocol.MessageListResult{Messages: []protocol.Message{{ID: "m", ThreadID: "t", RunID: "r", CreatedAt: time.Unix(1, 0)}}, HighSeq: 7}
	open := func() *ClientCache {
		t.Helper()
		c, err := OpenClientCache(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	load := func(c *ClientCache) protocol.MessageListResult {
		t.Helper()
		got, ok := c.LoadThreadHistory(ctx, "hub", p)
		if !ok {
			t.Fatal("no copy")
		}
		return got
	}
	save := func(c *ClientCache, p protocol.MessageListParams, res protocol.MessageListResult) {
		t.Helper()
		if err := c.SaveThreadHistory(ctx, "hub", p, res); err != nil {
			t.Fatal(err)
		}
	}

	c := open()
	holed := page
	holed.TurnItems = slices.Concat(step(0, 10), step(25, 40))
	save(c, p, holed)
	if _, err := c.db.Execute(ctx, `PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	c.Close()
	c = open()
	if got := load(c); got.HighSeq != 0 || len(got.TurnItems) != 25 {
		t.Fatalf("the old copy is at %d with %d steps", got.HighSeq, len(got.TurnItems))
	}
	var gap protocol.EarlierItems
	for _, it := range step(0, 30) {
		gap.Add(it)
	}
	gap.BeforeItemID, gap.ThroughID, gap.Limit, gap.Span, gap.At = "s30", "m", 1, 30, 30
	latest := page
	latest.TurnItems, latest.Earlier = step(30, 40), []protocol.EarlierItems{gap}
	save(c, p, latest)
	c.Close()
	c = open()
	defer c.Close()
	got := load(c)
	if got.HighSeq != 7 || len(got.TurnItems) != 25 || len(got.Earlier) != 1 || got.Earlier[0].Rows != 15 || got.Earlier[0].BeforeItemID != "s30" {
		t.Fatalf("after reading it again: at %d, %d steps, gaps %+v", got.HighSeq, len(got.TurnItems), got.Earlier)
	}
	load1 := p
	load1.BeforeItems = &got.Earlier[0].TurnItemCursor
	save(c, load1, protocol.MessageListResult{TurnItems: step(0, 30)})
	if got = load(c); len(got.TurnItems) != 40 || len(got.Earlier) != 0 {
		t.Fatalf("after loading them: %d steps, gaps %+v", len(got.TurnItems), got.Earlier)
	}

	// An older hub gives no counts. The app then works them out.
	save(c, p, page)
	save(c, p, holed)
	gap.Span, gap.At = 0, 0
	latest.Earlier = []protocol.EarlierItems{gap}
	save(c, p, latest)
	if got = load(c); got.HighSeq != 7 || len(got.Earlier) != 1 || got.Earlier[0].Rows != 15 {
		t.Fatalf("with an older hub the copy is at %d, gaps %+v", got.HighSeq, got.Earlier)
	}
}
