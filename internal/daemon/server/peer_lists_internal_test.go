package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// Clients take a list for all there is, so a machine that doesn't answer in time
// keeps its threads and Captains in it.
func TestSlowMachineKeepsItsThreads(t *testing.T) {
	t.Parallel()
	hub, cli := startInternalHub(t)
	now := time.Now().UTC()
	all := []protocol.Thread{
		{ID: "chat", Kind: protocol.ThreadKindThread, Title: "Chat", UpdatedAt: now},
		{ID: "older", Kind: protocol.ThreadKindThread, Title: "Older", UpdatedAt: now.Add(-time.Hour)},
		{ID: "archived", Kind: protocol.ThreadKindThread, Title: "Archived", Archived: true, UpdatedAt: now},
		{ID: "captain", Kind: protocol.ThreadKindCaptain, Title: "Captain", UpdatedAt: now},
	}
	const fine, slow, refuses = 0, 1, 2
	var is atomic.Int32
	// Only a slow machine may run out of time: a fast answer can take a while too.
	set := func(how int32) {
		is.Store(how)
		hub.threadsElsewhereTimeout = 0
		if how == slow {
			hub.threadsElsewhereTimeout = 200 * time.Millisecond
		}
	}
	url, tok := startFakePeerWS(t, "peer", func(ctx context.Context, req protocol.Request) (any, error) {
		if req.Method != protocol.MethodThreadList {
			return protocol.OKResult{OK: true}, nil
		}
		switch is.Load() {
		case slow:
			<-ctx.Done()
			return nil, ctx.Err()
		case refuses:
			return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "no", false)
		}
		var p protocol.ThreadListParams
		_ = json.Unmarshal(req.Params, &p)
		res := protocol.ThreadListResult{}
		for _, th := range all {
			if matchesThreadListParams(th, p) {
				res.Threads = append(res.Threads, th)
			}
		}
		res.Total = len(res.Threads)
		return res, nil
	})
	host := connectFakePeer(t, cli, "peer", url, tok)
	lists := func(what string, limit int, wantThreads, wantCaptains []string) {
		t.Helper()
		ids := func(threads []protocol.Thread) []string {
			out := []string{}
			for _, th := range threads {
				if th.HostID != host {
					t.Errorf("%s: %s is on %q", what, th.ID, th.HostID)
				}
				out = append(out, th.ID)
			}
			slices.Sort(out)
			return out
		}
		res, err := cli.ThreadList(t.Context(), protocol.ThreadListParams{Kind: protocol.ThreadKindThread, Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		caps, err := cli.CaptainList(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(res.Threads); !slices.Equal(got, wantThreads) {
			t.Errorf("%s: threads %v, want %v", what, got, wantThreads)
		}
		if got := ids(caps.Captains); !slices.Equal(got, wantCaptains) {
			t.Errorf("%s: Captains %v, want %v", what, got, wantCaptains)
		}
	}
	lists("fine", 0, []string{"chat", "older"}, []string{"captain"})
	set(slow)
	lists("slow", 0, []string{"chat", "older"}, []string{"captain"})
	lists("slow, only one asked for", 1, []string{"chat"}, []string{"captain"})
	set(refuses)
	lists("refuses", 0, []string{}, []string{})
	set(fine)
	all = all[:1]
	lists("fine again, with fewer", 0, []string{"chat"}, []string{})
}

// The hub keeps the chat of a thread for longer than the thread is in the lists,
// and a slow machine's lists are picked as the machine itself would.
func TestSlowMachineListsWhatItsLastAnswersHad(t *testing.T) {
	t.Parallel()
	hub, cli := startInternalHub(t)
	now := time.Now().UTC()
	thread := func(id string, kind protocol.ThreadKind, age time.Duration) protocol.Thread {
		return protocol.Thread{ID: id, Kind: kind, Title: id, CreatedAt: now.Add(-age), UpdatedAt: now.Add(-age)}
	}
	all := []protocol.Thread{
		thread("new", protocol.ThreadKindThread, 0),
		thread("pinned", protocol.ThreadKindThread, time.Hour),
		thread("gone", protocol.ThreadKindThread, 0),
		thread("captain", protocol.ThreadKindCaptain, 0),
		thread("deleted", protocol.ThreadKindCaptain, 0),
	}
	all[1].Pinned, all[1].Branch = true, "fix/lists"
	var mu sync.Mutex
	slow := false
	url, tok := startFakePeerWS(t, "peer", func(ctx context.Context, req protocol.Request) (any, error) {
		if req.Method != protocol.MethodThreadList {
			return protocol.OKResult{OK: true}, nil
		}
		mu.Lock()
		threads, waits := all, slow
		mu.Unlock()
		if waits {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var p protocol.ThreadListParams
		_ = json.Unmarshal(req.Params, &p)
		return hub.store.PickThreads(ctx, threads, p)
	})
	host := connectFakePeer(t, cli, "peer", url, tok)
	set := func(isSlow bool, threads []protocol.Thread) {
		mu.Lock()
		defer mu.Unlock()
		slow, all = isSlow, threads
		// As in TestSlowMachineKeepsItsThreads.
		hub.threadsElsewhereTimeout = 0
		if isSlow {
			hub.threadsElsewhereTimeout = 200 * time.Millisecond
		}
	}
	list := func(p protocol.ThreadListParams, want ...string) {
		t.Helper()
		res, err := cli.ThreadList(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, th := range res.Threads {
			got = append(got, th.ID)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%+v: %v, want %v", p, got, want)
		}
	}
	everything := protocol.ThreadListParams{}
	list(everything, "new", "pinned", "gone", "captain", "deleted")
	set(true, all)
	list(everything, "new", "pinned", "gone", "captain", "deleted")
	list(protocol.ThreadListParams{Limit: 1}, "pinned")
	list(protocol.ThreadListParams{Query: "FIX/"}, "pinned")

	// One is deleted with a hint. The other's hint was lost, but it is missing in
	// an answer; that a search doesn't have the others says nothing.
	hub.publishRemoteRealtime(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &protocol.HintEvent{
		Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: "deleted", Scopes: protocol.HintScopes{HostID: host},
	}})
	list(everything, "new", "pinned", "gone", "captain")
	left := []protocol.Thread{all[0], all[1], all[3]}
	set(false, left)
	list(protocol.ThreadListParams{Query: "pinned"}, "pinned")
	set(true, left)
	list(everything, "new", "pinned", "gone", "captain")
	set(false, left)
	list(everything, "new", "pinned", "captain")
	set(true, left)
	list(everything, "new", "pinned", "captain")
	if _, kept, err := hub.store.GetRemoteThreadReplica(t.Context(), "gone"); err != nil || !kept {
		t.Errorf("the hub's copy went with the place in the lists: %v, %v", kept, err)
	}

	// Answers can come in another order than their requests started. The one that
	// started last counts, for threads that it has and for those that it doesn't.
	byID := map[string]protocol.Thread{"gone": thread("gone", protocol.ThreadKindThread, 0), "deleted": thread("deleted", protocol.ThreadKindCaptain, 0)}
	for _, th := range left {
		byID[th.ID] = th
	}
	answer := func(l hostThreads, ids ...string) (got []string) {
		for _, id := range ids {
			l.Threads = append(l.Threads, byID[id])
		}
		l.Total = len(ids)
		hub.dropDeleted(t.Context(), &l)
		hub.ownThreads(t.Context(), &l, nil)
		for _, th := range l.Threads {
			got = append(got, th.ID)
		}
		return got
	}
	older, newer := hub.askedForThreads(host, everything), hub.askedForThreads(host, everything)
	answer(newer, "new", "pinned", "captain")
	if got := answer(older, "new", "gone", "deleted"); !slices.Equal(got, []string{"new", "gone"}) {
		t.Errorf("the older answer has %v; only the deleted thread goes", got)
	}
	list(everything, "new", "pinned", "captain")

	// A newer list of Captains alone doesn't keep an older one from its threads.
	older, newer = hub.askedForThreads(host, everything), hub.askedForThreads(host, protocol.ThreadListParams{Kind: protocol.ThreadKindCaptain})
	answer(newer, "captain")
	answer(older, "new", "pinned", "captain", "gone")
	list(everything, "new", "pinned", "captain", "gone")

	// A thread made meanwhile isn't in the answer, and stays.
	older = hub.askedForThreads(host, everything)
	made := thread("made", protocol.ThreadKindThread, 0)
	hub.takeRemoteThread(&made, host)
	answer(older, "new", "pinned", "captain")
	list(everything, "new", "pinned", "captain", "made")

	// An older answer doesn't bring back what a thread was before either.
	older, newer = hub.askedForThreads(host, everything), hub.askedForThreads(host, everything)
	was := byID["new"]
	archived := was
	archived.Archived = true
	byID["new"] = archived
	byID["made"] = made
	answer(newer, "new", "pinned", "captain", "made")
	byID["new"] = was
	answer(older, "new", "pinned", "captain", "made")
	list(everything, "pinned", "captain", "made")
}

// A machine that lists a thread late, after the hub heard that it is deleted
// there, doesn't dispute the one that has it.
func TestDeletedThreadIsNotDisputed(t *testing.T) {
	t.Parallel()
	hub, cli := startInternalHub(t)
	var hosts []string
	for _, name := range []string{"a", "b"} {
		url, tok := startFakePeerWS(t, name, func(_ context.Context, req protocol.Request) (any, error) {
			if req.Method != protocol.MethodThreadList {
				return protocol.OKResult{OK: true}, nil
			}
			return protocol.ThreadListResult{Threads: []protocol.Thread{{ID: "far", Kind: protocol.ThreadKindThread, Title: "Far"}}, Total: 1}, nil
		})
		hosts = append(hosts, connectFakePeer(t, cli, name, url, tok))
		if name == "b" {
			break // The hub hears of the deletion before it knows b.
		}
		hub.publishRemoteRealtime(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &protocol.HintEvent{
			Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: "far", Scopes: protocol.HintScopes{HostID: hosts[0]},
		}})
	}
	res, err := cli.ThreadList(t.Context(), protocol.ThreadListParams{})
	if err != nil {
		t.Fatal(err)
	}
	if on := hub.disputed("far"); len(on) > 0 || len(res.Threads) != 1 || res.Threads[0].HostID != hosts[1] || res.Total != 1 {
		t.Errorf("disputed by %v, listed: %+v (%d)", on, res.Threads, res.Total)
	}
}

// An app from before ItemsByPage takes no turn items from older pages, so every
// page still brings it all of them: from here, from another machine, and from
// the hub's copy.
func TestTurnItemsByPageOnlyIfAsked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub, cli := startInternalHub(t)
	base := time.Now().UTC().Add(-time.Hour)
	th, err := hub.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "here"})
	if err != nil {
		t.Fatal(err)
	}
	whole := protocol.MessageListResult{HighSeq: 1}
	for i := range 3 {
		at := base.Add(time.Duration(i) * time.Minute)
		m := protocol.Message{ID: fmt.Sprintf("m%d", i), ThreadID: th.ID, RunID: fmt.Sprintf("r%d", i), Role: protocol.RoleAssistant, Status: "complete", Text: "x", CreatedAt: at}
		it := protocol.TurnItem{ID: fmt.Sprintf("i%d", i), ThreadID: th.ID, RunID: m.RunID, MessageID: m.ID, Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, CreatedAt: at}
		if _, err := hub.store.CreateMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
		if _, err := hub.store.UpsertTurnItem(ctx, it); err != nil {
			t.Fatal(err)
		}
		m.ThreadID, it.ThreadID = "far", "far"
		whole.Messages, whole.TurnItems = append(whole.Messages, m), append(whole.TurnItems, it)
	}
	asked := make(chan bool, 16)
	url, tok := startFakePeerWS(t, "peer", func(_ context.Context, req protocol.Request) (any, error) {
		switch req.Method {
		case protocol.MethodThreadGet:
			return protocol.Thread{ID: "far", Kind: protocol.ThreadKindThread, Title: "Far"}, nil
		case protocol.MethodMessageList:
			var p protocol.MessageListParams
			_ = json.Unmarshal(req.Params, &p)
			asked <- p.ItemsByPage
			return whole, nil
		}
		return protocol.OKResult{OK: true}, nil
	})
	host := connectFakePeer(t, cli, "peer", url, tok)
	if !hub.rememberRemoteThread("far", host) {
		t.Fatal("the thread isn't on record")
	}
	if err := hub.store.UpsertRemoteThreadHistoryCache(ctx, host, protocol.MessageListParams{ThreadID: "far"}, whole); err != nil {
		t.Fatal(err)
	}
	for _, p := range []protocol.MessageListParams{
		{ThreadID: th.ID, Limit: 1},
		{ThreadID: th.ID, Limit: 1, BeforeID: "m2"},
		{ThreadID: "far", Limit: 1, CacheOnly: true},
		{ThreadID: "far", Limit: 1, CacheOnly: true, BeforeID: "m2"},
	} {
		var old protocol.MessageListResult
		if err := cli.Call(ctx, protocol.MethodMessageList, p, &old); err != nil {
			t.Fatal(err)
		}
		res, err := cli.MessageList(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(old.TurnItems) != 3 || len(res.TurnItems) != 1 || len(old.Messages) != 1 || len(res.Messages) != 1 {
			t.Errorf("%+v: %d items if not asked by page, %d if asked", p, len(old.TurnItems), len(res.TurnItems))
		}
	}
	// The machine is asked as the app asked, and by page for the hub's copy.
	p := protocol.MessageListParams{ThreadID: "far", Limit: 200}
	for _, byPage := range []bool{false, true} {
		p.ItemsByPage = byPage
		if err := cli.Call(ctx, protocol.MethodMessageList, p, nil); err != nil {
			t.Fatal(err)
		}
		if got := <-asked; got != byPage {
			t.Errorf("the machine was asked by page: %v, want %v", got, byPage)
		}
	}
	hub.scheduleRemoteHistorySync(host, "far")
	if !<-asked {
		t.Error("the hub asked for all items for its copy")
	}
}

// A machine that is back is asked at once for what its chats have got.
func TestCopyGoesOnWhenTheMachineIsBack(t *testing.T) {
	t.Parallel()
	hub, cli := startInternalHub(t)
	hub.remoteHistoryPageTimeout = 100 * time.Millisecond
	asked := make(chan struct{}, 16)
	url, tok := startFakePeerWS(t, "peer", func(ctx context.Context, req protocol.Request) (any, error) {
		switch req.Method {
		case protocol.MethodThreadGet:
			return protocol.Thread{ID: "far", Kind: protocol.ThreadKindThread}, nil
		case protocol.MethodMessageList:
			asked <- struct{}{}
			<-ctx.Done()
			return nil, errors.New("too late")
		}
		return protocol.OKResult{OK: true}, nil
	})
	host := connectFakePeer(t, cli, "peer", url, tok)
	hub.scheduleRemoteHistorySync(host, "far")
	<-asked
	waits := func() bool {
		hub.remoteHistorySyncMu.Lock()
		defer hub.remoteHistorySyncMu.Unlock()
		return time.Until(hub.remoteHistoryHostLocked(host).backoffUntil) > 10*time.Second
	}
	for start := time.Now(); !waits(); time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("no pause after a timeout")
		}
	}
	select {
	case <-asked:
		t.Fatal("asked again during the pause")
	case <-time.After(300 * time.Millisecond):
	}
	hub.publishRemoteRealtime(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &protocol.HintEvent{
		Table: protocol.TableThreads, Op: protocol.HintUpdate, HostIsBack: true, Scopes: protocol.HintScopes{HostID: host},
	}})
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("not asked again")
	}
}

// A copy that was under way when the machine came back says nothing about the
// machine now.
func TestCopyFromBeforeTheMachineIsBackDoesNotPause(t *testing.T) {
	t.Parallel()
	for _, warm := range []bool{false, true} {
		hub, cli := startInternalHub(t)
		hub.remoteHistoryPageTimeout = 400 * time.Millisecond
		asked := make(chan struct{}, 16)
		url, tok := startFakePeerWS(t, "peer", func(ctx context.Context, req protocol.Request) (any, error) {
			switch req.Method {
			case protocol.MethodThreadGet:
				return protocol.Thread{ID: "far", Kind: protocol.ThreadKindThread}, nil
			case protocol.MethodMessageList:
				asked <- struct{}{}
				<-ctx.Done()
				return nil, errors.New("too late")
			}
			return protocol.OKResult{OK: true}, nil
		})
		host := connectFakePeer(t, cli, "peer", url, tok)
		if warm {
			hub.scheduleRemoteHistoryWarm(host, []protocol.Thread{{ID: "far", Kind: protocol.ThreadKindThread}})
		} else {
			hub.scheduleRemoteHistorySync(host, "far")
		}
		<-asked
		hub.endRemoteHistoryBackoff(host)
		paused := func() bool {
			hub.remoteHistorySyncMu.Lock()
			defer hub.remoteHistorySyncMu.Unlock()
			return time.Now().Before(hub.remoteHistoryHostLocked(host).backoffUntil)
		}
		if warm {
			for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
				hub.remoteHistorySyncMu.Lock()
				done := !hub.remoteHistoryHostLocked(host).warming
				hub.remoteHistorySyncMu.Unlock()
				if done {
					break
				}
				if time.Since(start) > 5*time.Second {
					t.Fatal("the copy goes on")
				}
			}
			if paused() {
				t.Error("warm copy: paused")
			}
			continue
		}
		select {
		case <-asked:
		case <-time.After(5 * time.Second):
			t.Errorf("not asked again, paused: %v", paused())
		}
	}
}

// A machine that connects while a list waits for another one hasn't been asked, so
// the list has what the hub remembers of it.
func TestMachineThatConnectsDuringAListKeepsItsThreads(t *testing.T) {
	t.Parallel()
	_, cli := startInternalHub(t)
	crew := protocol.Thread{ID: "crew", Kind: protocol.ThreadKindThread, CaptainID: "captain", Title: "Crew", UpdatedAt: time.Now().UTC()}
	peer := func(name string, list func(protocol.ThreadListParams) []protocol.Thread) string {
		url, tok := startFakePeerWS(t, name, func(_ context.Context, req protocol.Request) (any, error) {
			if req.Method == protocol.MethodThreadList {
				var p protocol.ThreadListParams
				_ = json.Unmarshal(req.Params, &p)
				threads := list(p)
				return protocol.ThreadListResult{Threads: threads, Total: len(threads)}, nil
			}
			return protocol.OKResult{OK: true}, nil
		})
		return connectFakePeer(t, cli, name, url, tok)
	}
	away := peer("away", func(protocol.ThreadListParams) []protocol.Thread { return []protocol.Thread{crew} })
	list := func(what string) {
		t.Helper()
		res, err := cli.ThreadList(t.Context(), protocol.ThreadListParams{CaptainID: "captain"})
		if err != nil || len(res.Threads) != 1 || res.Threads[0].ID != crew.ID || res.Total != 1 {
			t.Errorf("%s: %+v, %v", what, res, err)
		}
	}
	list("connected")
	var reconnects atomic.Bool
	peer("other", func(p protocol.ThreadListParams) []protocol.Thread {
		// The hub also asks for lists of its own, which end with nobody waiting.
		if p.CaptainID == "captain" && reconnects.CompareAndSwap(true, false) {
			if _, err := cli.HostConnect(t.Context(), away); err != nil {
				t.Error(err)
			}
		}
		return nil
	})
	if _, err := cli.HostDisconnect(t.Context(), away); err != nil {
		t.Fatal(err)
	}
	reconnects.Store(true)
	list("connects meanwhile")
	if reconnects.Load() {
		t.Error("it never connected")
	}
}

// A machine is remembered in a list if it didn't answer, whatever it does meanwhile.
func TestUnanswered(t *testing.T) {
	host := func(id string, status protocol.HostStatus, cached string) protocol.Host {
		return protocol.Host{ID: id, Status: status, Sandbox: &protocol.HostSandboxMeta{CachedThreads: []protocol.Thread{{ID: cached}}}}
	}
	const online, stopped = protocol.HostStatusOnline, protocol.HostStatusStopped
	got := unanswered(
		[]protocol.Host{host("answers", online, ""), host("answers, stops", online, ""), host("stops", online, ""), host("wakes", stopped, "kept"), host("sleeps", stopped, "old")},
		[]protocol.Host{host("answers", online, ""), host("answers, stops", stopped, "saved"), host("stops", stopped, "saved"), host("wakes", online, ""), host("sleeps", stopped, "new")},
		[]hostThreads{{hostID: "answers"}, {hostID: "answers, stops"}, {hostID: "stops", remembered: true}})
	want := []protocol.Host{host("stops", stopped, "saved"), host("wakes", stopped, "kept"), host("sleeps", stopped, "new")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// The hub can page an old machine's full reply. Reading the missing rows
// must not replace the saved chat with an item-only reply.
func TestLongRunOnOlderMachine(t *testing.T) {
	ctx := t.Context()
	hub, cli := startInternalHub(t)
	whole := protocol.MessageListResult{HighSeq: 1, Messages: []protocol.Message{{ID: "m", ThreadID: "far", RunID: "r", Role: protocol.RoleAssistant, Text: "Done"}}}
	for i := range 300 {
		whole.TurnItems = append(whole.TurnItems, protocol.TurnItem{ID: fmt.Sprintf("i%d", i), ThreadID: "far", RunID: "r", MessageID: "m", Ordinal: i, Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone})
	}
	url, tok := startFakePeerWS(t, "peer", func(_ context.Context, req protocol.Request) (any, error) {
		switch req.Method {
		case protocol.MethodThreadGet:
			return protocol.Thread{ID: "far", Kind: protocol.ThreadKindThread, Title: "Far"}, nil
		case protocol.MethodMessageList:
			p, err := decodeParams[protocol.MessageListParams](req.Params)
			if err != nil {
				return nil, err
			}
			// A machine without step paging only understands BeforeID.
			// Another message has arrived since we loaded "m".
			if p.BeforeItems != nil && p.BeforeID == "" {
				return protocol.MessageListResult{Messages: []protocol.Message{{ID: "arrival", ThreadID: "far", RunID: "next"}}, HasMore: true}, nil
			}
			if p.BeforeID == "m" && p.Limit == 1 {
				before := protocol.MessageListResult{Messages: []protocol.Message{{ID: "past", ThreadID: "far", RunID: "past-run", Role: protocol.RoleAssistant, Text: "Earlier"}}, HighSeq: 1}
				for i := range 300 {
					before.TurnItems = append(before.TurnItems, protocol.TurnItem{ID: fmt.Sprintf("old%d", i), ThreadID: "far", RunID: "past-run", MessageID: "past", Ordinal: i, Phase: protocol.TurnPhaseDone})
				}
				return before, nil
			}
			return whole, nil
		}
		return protocol.OKResult{OK: true}, nil
	})
	host := connectFakePeer(t, cli, "peer", url, tok)
	if !hub.rememberRemoteThread("far", host) {
		t.Fatal("thread not on record")
	}
	p := protocol.MessageListParams{ThreadID: "far", Limit: 200, PageTurnItems: true}
	first, err := cli.MessageList(ctx, p)
	if err != nil || len(first.TurnItems) == 0 || len(first.TurnItems) >= 300 || len(first.Earlier) != 1 {
		t.Fatalf("expected a partial run, err=%v", err)
	}
	p.BeforeItems = &first.Earlier[0].TurnItemCursor
	older, err := cli.MessageList(ctx, p)
	if err != nil || len(older.Messages) != 0 || len(older.TurnItems) == 0 || older.TurnItems[len(older.TurnItems)-1].Ordinal != first.TurnItems[0].Ordinal-1 {
		t.Fatalf("bad tool-only page, err=%v", err)
	}
	p.BeforeItems, p.PageTurnItems, p.CacheOnly = nil, false, true
	old, err := cli.MessageList(ctx, p)
	if err != nil || len(old.Messages) != 1 || len(old.TurnItems) != 300 || len(old.Earlier) != 0 {
		t.Fatalf("old app lost the complete copy, err=%v", err)
	}

	// This machine ignores BeforeItems. Unless the hub also sends the
	// original message position, it returns the unrelated newest run.
	p = protocol.MessageListParams{ThreadID: "far", BeforeID: "m", Limit: 1, PageTurnItems: true}
	past, err := cli.MessageList(ctx, p)
	if err != nil || len(past.Earlier) != 1 {
		t.Fatalf("earlier message: %+v, %v", past, err)
	}
	next, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: "far", BeforeItems: &past.Earlier[0].TurnItemCursor})
	if err != nil || !past.Earlier[0].AdvancedBy(*next) || next.TurnItems[0].RunID != "past-run" {
		t.Fatalf("older peer lost the position: %+v, %v", next, err)
	}
}

func TestOlderPeerDoesNotHideUnlinkedCallTwice(t *testing.T) {
	ctx := t.Context()
	hub, cli := startInternalHub(t)
	url, tok := startFakePeerWS(t, "peer", func(_ context.Context, req protocol.Request) (any, error) {
		switch req.Method {
		case protocol.MethodThreadGet:
			return protocol.Thread{ID: "far", Kind: protocol.ThreadKindThread, Title: "Far"}, nil
		case protocol.MethodMessageList:
			p, err := decodeParams[protocol.MessageListParams](req.Params)
			if err != nil {
				return nil, err
			}
			m := protocol.Message{ID: "m2", ThreadID: "far", RunID: "r", Role: protocol.RoleAssistant}
			row := protocol.TurnItem{ID: "unlinked", RunID: "r", ThreadID: "far", Phase: protocol.TurnPhaseDone}
			items := []protocol.TurnItem{row}
			if p.BeforeID == "m2" {
				m.ID = "m1"
				for i := range 150 {
					row.ID, row.MessageID, row.Ordinal = fmt.Sprintf("step%03d", i), m.ID, i+1
					items = append(items, row)
				}
			}
			return protocol.MessageListResult{Messages: []protocol.Message{m}, TurnItems: items, HighSeq: 1}, nil
		}
		return protocol.OKResult{OK: true}, nil
	})
	host := connectFakePeer(t, cli, "peer", url, tok)
	if !hub.rememberRemoteThread("far", host) {
		t.Fatal("thread not on record")
	}
	p := protocol.MessageListParams{ThreadID: "far", Limit: 1, PageTurnItems: true}
	latest, err := cli.MessageList(ctx, p)
	if err != nil || len(latest.TurnItems) != 1 {
		t.Fatalf("newer page: %+v, %v", latest, err)
	}
	p.BeforeID = "m2"
	older, err := cli.MessageList(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	older.MergeSteps(latest.TurnItems, latest.Earlier)
	if len(older.Earlier) != 1 || older.Earlier[0].FirstID != "step000" || older.Earlier[0].Rows+len(older.TurnItems) != 151 {
		t.Fatalf("missing earlier calls: %+v", older.Earlier)
	}
	p.BeforeItems = &older.Earlier[0].TurnItemCursor
	next, err := cli.MessageList(ctx, p)
	if err != nil || !older.Earlier[0].AdvancedBy(*next) {
		t.Fatalf("earlier steps did not advance: %v", err)
	}
}
