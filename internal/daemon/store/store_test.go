package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, Options{
		DataDir:              t.TempDir(),
		ReaderPoolSize:       4,
		BusyTimeout:          5 * time.Second,
		JournalFlushInterval: 40 * time.Millisecond,
		JournalFlushBytes:    64 * 1024,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

func TestOpenPragmasMigrationsHealthAndVacuum(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Verify all mandatory writer pragmas.
	checkPragma := func(pragma string, want string) {
		t.Helper()
		var got string
		err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
			rows, err := w.Query(ctx, pragma)
			if err != nil {
				return err
			}
			if len(rows.Values) == 0 || len(rows.Values[0]) == 0 {
				return fmt.Errorf("empty result for %s", pragma)
			}
			got = strings.ToLower(fmt.Sprint(rows.Values[0][0]))
			return nil
		})
		if err != nil {
			t.Fatalf("%s failed: %v", pragma, err)
		}
		if got != want {
			t.Fatalf("%s = %q, want %q", pragma, got, want)
		}
	}

	checkPragma("PRAGMA journal_mode", "wal")
	checkPragma("PRAGMA foreign_keys", "1")
	checkPragma("PRAGMA auto_vacuum", "2") // INCREMENTAL
	checkPragma("PRAGMA synchronous", "1") // NORMAL
	checkPragma("PRAGMA checkpoint_fullfsync", "1")
	checkPragma("PRAGMA temp_store", "2") // MEMORY
	checkPragma("PRAGMA journal_size_limit", "67108864")
	checkPragma("PRAGMA busy_timeout", "5000")

	// Verify reader pool is query_only and rejects writes.
	rRows, err := s.ReadQuery(ctx, "PRAGMA query_only")
	if err != nil {
		t.Fatalf("reader PRAGMA query_only: %v", err)
	}
	if len(rRows.Values) != 1 || asInt64(rRows.Values[0][0]) != 1 {
		t.Fatalf("reader query_only = %+v, want 1", rRows.Values)
	}
	if _, err := s.ReadQuery(ctx, "INSERT INTO settings (key, value_json, updated_at) VALUES ('bad', '{}', 1)"); err == nil {
		t.Fatalf("expected error writing on read-only connection, got nil")
	}

	// Verify health check and schema version.
	if err := s.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}
	ver, err := s.SchemaVersion(ctx)
	if err != nil || ver != 47 {
		t.Fatalf("SchemaVersion = (%d, %v), want (47, nil)", ver, err)
	}

	// Verify seeded default issue states (6 states).
	states, err := s.ListIssueStates(ctx)
	if err != nil {
		t.Fatalf("ListIssueStates: %v", err)
	}
	if len(states) != 6 {
		t.Fatalf("seeded issue states = %d, want 6", len(states))
	}
	wantNames := []string{"Backlog", "Todo", "In Progress", "In Review", "Done", "Canceled"}
	for i, w := range wantNames {
		if states[i].Name != w {
			t.Fatalf("state[%d].Name = %q, want %q", i, states[i].Name, w)
		}
	}

	// Generate freed pages to verify conditional & forced IncrementalVacuum.
	blob := strings.Repeat("x", 8192)
	var insertStmts []sqlite.Statement
	for i := 0; i < 60; i++ {
		insertStmts = append(insertStmts, sqlite.Statement{
			SQL:  `INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)`,
			Args: []any{fmt.Sprintf("tmp_%d", i), fmt.Sprintf("%q", blob), timeToInt64(nowUTC())},
		})
	}
	if _, err := s.WriteTx(ctx, insertStmts); err != nil {
		t.Fatalf("bulk insert: %v", err)
	}
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM settings WHERE key LIKE 'tmp_%'`}}); err != nil {
		t.Fatalf("bulk delete: %v", err)
	}

	// Default threshold (32 MiB) should skip small freelist.
	vacSkipped, err := s.IncrementalVacuum(ctx, VacuumOptions{})
	if err != nil {
		t.Fatalf("IncrementalVacuum skip: %v", err)
	}
	if vacSkipped.Ran {
		t.Fatalf("expected small freelist to skip default 32MiB vacuum: %+v", vacSkipped)
	}
	if vacSkipped.FreelistBefore <= 0 {
		t.Fatalf("expected freelist pages > 0 after bulk delete, got %+v", vacSkipped)
	}

	// Force incremental vacuum reclaims pages.
	vacRan, err := s.IncrementalVacuum(ctx, VacuumOptions{Force: true})
	if err != nil {
		t.Fatalf("IncrementalVacuum force: %v", err)
	}
	if !vacRan.Ran || vacRan.FreelistAfter >= vacRan.FreelistBefore {
		t.Fatalf("expected forced incremental_vacuum to reclaim pages: %+v", vacRan)
	}

	// Close idempotently and verify ErrClosed.
	if err := s.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
	}
	if err := s.HealthCheck(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("HealthCheck after close = %v, want ErrClosed", err)
	}

	// Re-open existing DB: migrations must be idempotent and preserve data.
	s2, err := Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("Re-Open: %v", err)
	}
	defer s2.Close()
	states2, err := s2.ListIssueStates(ctx)
	if err != nil || len(states2) != 6 {
		t.Fatalf("re-opened states = (%d, %v), want (6, nil)", len(states2), err)
	}
}

func TestWALConcurrentReadsAndWrites(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	proj, err := s.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:     "Concurrency Repo",
		Code:     "CONC",
		RootPath: "/tmp/nova-conc",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID: proj.ID,
		Title:     "Concurrent Thread",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	const writers = 4
	const writesPerWorker = 25
	const readers = 6

	var wg sync.WaitGroup
	errCh := make(chan error, writers+readers)
	stopReaders := make(chan struct{})

	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
					if _, err := s.ListThreads(ctx, protocol.ThreadListParams{ProjectID: proj.ID}); err != nil {
						errCh <- fmt.Errorf("reader ListThreads: %w", err)
						return
					}
					if _, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: thr.ID, Limit: 50}); err != nil {
						errCh <- fmt.Errorf("reader ListMessages: %w", err)
						return
					}
					if _, _, err := s.EventSink().ListEventsAfter(ctx, thr.ID, 0, 50, 0); err != nil {
						errCh <- fmt.Errorf("reader ListEventsAfter: %w", err)
						return
					}
				}
			}
		}()
	}

	var writerWG sync.WaitGroup
	for w := 0; w < writers; w++ {
		writerWG.Add(1)
		go func(workerID int) {
			defer writerWG.Done()
			for i := 0; i < writesPerWorker; i++ {
				if _, err := s.CreateMessage(ctx, protocol.Message{
					ThreadID: thr.ID,
					Role:     protocol.RoleUser,
					Text:     fmt.Sprintf("worker %d msg %d", workerID, i),
				}); err != nil {
					errCh <- fmt.Errorf("writer %d CreateMessage %d: %w", workerID, i, err)
					return
				}
				if _, err := s.EventSink().Commit(ctx, CommitRequest{
					CommandID:   fmt.Sprintf("cmd_%d_%d", workerID, i),
					CommandType: "test.write",
					ThreadID:    thr.ID,
					Events: []EventInput{
						{
							ThreadID:  thr.ID,
							EventType: "message.created",
							Payload:   json.RawMessage(fmt.Sprintf(`{"w":%d,"i":%d}`, workerID, i)),
						},
					},
				}); err != nil {
					errCh <- fmt.Errorf("writer %d Commit %d: %w", workerID, i, err)
					return
				}
			}
		}(w)
	}

	writerWG.Wait()
	close(stopReaders)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatal(err)
	}

	msgRes, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: thr.ID, Limit: 500})
	if err != nil {
		t.Fatalf("final ListMessages: %v", err)
	}
	if len(msgRes.Messages) != writers*writesPerWorker {
		t.Fatalf("message count = %d, want %d", len(msgRes.Messages), writers*writesPerWorker)
	}
	highSeq, err := s.EventSink().HighWaterSeq(ctx)
	if err != nil || highSeq != int64(writers*writesPerWorker) {
		t.Fatalf("HighWaterSeq = (%d, %v), want (%d, nil)", highSeq, err, writers*writesPerWorker)
	}
}

func TestEventSinkIdempotenceReplayPruneAndOutboxRecovery(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	sink := s.EventSink()

	thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Sink Thread"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Atomic commit: projection update + 2 events + command receipt + 2 outbox effects.
	req := CommitRequest{
		CommandID:   "cmd-idempotent-1",
		CommandType: "message.send",
		ThreadID:    thr.ID,
		ProjectionStatements: []sqlite.Statement{
			{
				SQL:  `UPDATE threads SET title = ?, unread_count = unread_count + 1 WHERE id = ?`,
				Args: []any{"Updated via EventSink", thr.ID},
			},
		},
		Events: []EventInput{
			{ThreadID: thr.ID, EventType: "message.created", Payload: json.RawMessage(`{"text":"hello"}`)},
			{ThreadID: thr.ID, EventType: "run.started", Payload: json.RawMessage(`{"runId":"r1"}`)},
		},
		Effects: []EffectInput{
			{ThreadID: thr.ID, Kind: "provider-turn.start", Payload: json.RawMessage(`{"runId":"r1"}`), ReplaySafe: false, MaxAttempts: 2},
			{ThreadID: thr.ID, Kind: "checkpoint.capture", Payload: json.RawMessage(`{"turn":1}`), ReplaySafe: true, MaxAttempts: 2},
		},
	}

	res1, err := sink.Commit(ctx, req)
	if err != nil {
		t.Fatalf("Commit 1: %v", err)
	}
	if res1.Duplicate || res1.Receipt == nil || len(res1.Events) != 2 || len(res1.EffectIDs) != 2 {
		t.Fatalf("unexpected Commit 1 result: %+v", res1)
	}
	if res1.Events[0].Seq != 1 || res1.Events[1].Seq != 2 || res1.Receipt.ResultSeq != 2 {
		t.Fatalf("unexpected monotonic seqs: events=%+v receipt=%+v", res1.Events, res1.Receipt)
	}

	// Replay identical CommandID: must return Duplicate=true and NOT increment unread_count or insert duplicate events/effects.
	res2, err := sink.Commit(ctx, req)
	if err != nil {
		t.Fatalf("Commit 2 (duplicate): %v", err)
	}
	if !res2.Duplicate || res2.Receipt == nil || res2.Receipt.ResultSeq != 2 {
		t.Fatalf("expected duplicate cached receipt, got %+v", res2)
	}
	gotThr, err := s.GetThread(ctx, thr.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if gotThr.Title != "Updated via EventSink" || gotThr.UnreadCount != 1 {
		t.Fatalf("duplicate command re-applied projection: title=%q unread=%d", gotThr.Title, gotThr.UnreadCount)
	}

	// Add more events to test ListEventsAfter limit, maxBytes, and PruneEvents.
	for i := 0; i < 6; i++ {
		_, err := sink.Commit(ctx, CommitRequest{
			ThreadID: thr.ID,
			Events: []EventInput{
				{ThreadID: thr.ID, EventType: "text.delta", Payload: json.RawMessage(fmt.Sprintf(`{"chunk":%q}`, strings.Repeat("a", 200)))},
			},
		})
		if err != nil {
			t.Fatalf("Commit extra %d: %v", i, err)
		}
	}

	evs, truncated, err := sink.ListEventsAfter(ctx, thr.ID, 1, 3, 0)
	if err != nil {
		t.Fatalf("ListEventsAfter limit: %v", err)
	}
	if len(evs) != 3 || !truncated || evs[0].Seq != 2 {
		t.Fatalf("ListEventsAfter limit = (len=%d, trunc=%v, first=%d), want (3, true, 2)", len(evs), truncated, evs[0].Seq)
	}

	evsBytes, truncBytes, err := sink.ListEventsAfter(ctx, thr.ID, 2, 100, 450)
	if err != nil {
		t.Fatalf("ListEventsAfter maxBytes: %v", err)
	}
	if !truncBytes || len(evsBytes) == 0 || len(evsBytes) >= 6 {
		t.Fatalf("expected maxBytes truncation, got len=%d trunc=%v", len(evsBytes), truncBytes)
	}

	pruned, err := sink.PruneEvents(ctx, 3, 0)
	if err != nil {
		t.Fatalf("PruneEvents: %v", err)
	}
	if pruned != 5 {
		t.Fatalf("PruneEvents deleted = %d, want 5", pruned)
	}
	remaining, _, err := sink.ListEventsAfter(ctx, thr.ID, 0, 100, 0)
	if err != nil || len(remaining) != 3 {
		t.Fatalf("remaining events after prune = (%d, %v), want 3", len(remaining), err)
	}

	// Outbox claiming, retry backoff, failure, completion, and crash recovery.
	claimed, err := sink.ClaimOutboxEffects(ctx, thr.ID, 10, nowUTC())
	if err != nil {
		t.Fatalf("ClaimOutboxEffects: %v", err)
	}
	if len(claimed) != 2 || claimed[0].Attempts != 1 || claimed[1].Attempts != 1 {
		t.Fatalf("unexpected claimed effects: %+v", claimed)
	}

	// Simulate daemon crash while both effects are claimed:
	// effect[0] is replay_safe=false -> must be retired;
	// effect[1] is replay_safe=true -> must be requeued to pending!
	retired, err := sink.RetireProcessBoundEffects(ctx, "crash recovery test")
	if err != nil {
		t.Fatalf("RetireProcessBoundEffects: %v", err)
	}
	if retired != 1 {
		t.Fatalf("retired count = %d, want 1", retired)
	}

	retiredList, err := sink.ListOutboxEffects(ctx, thr.ID, OutboxStatusRetired)
	if err != nil || len(retiredList) != 1 || retiredList[0].Kind != "provider-turn.start" {
		t.Fatalf("retired effects = %+v, err=%v", retiredList, err)
	}

	reclaimed, err := sink.ClaimOutboxEffects(ctx, thr.ID, 10, nowUTC())
	if err != nil || len(reclaimed) != 1 || reclaimed[0].Kind != "checkpoint.capture" || reclaimed[0].Attempts != 2 {
		t.Fatalf("expected replay_safe effect reclaimed with attempts=2, got %+v err=%v", reclaimed, err)
	}

	// Attempts == max_attempts (2): FailOutboxEffect transitions permanently to failed.
	if err := sink.FailOutboxEffect(ctx, reclaimed[0].ID, "git error", time.Second); err != nil {
		t.Fatalf("FailOutboxEffect: %v", err)
	}
	failedList, err := sink.ListOutboxEffects(ctx, thr.ID, OutboxStatusFailed)
	if err != nil || len(failedList) != 1 || failedList[0].LastError != "git error" {
		t.Fatalf("expected permanent failed effect, got %+v err=%v", failedList, err)
	}

	// Enqueue one more effect, fail once with retry, re-claim after backoff, then complete.
	res3, err := sink.Commit(ctx, CommitRequest{
		ThreadID: thr.ID,
		Effects: []EffectInput{
			{ThreadID: thr.ID, Kind: "thread-title.generate", ReplaySafe: true, MaxAttempts: 3},
		},
	})
	if err != nil {
		t.Fatalf("Commit 3: %v", err)
	}
	c1, err := sink.ClaimOutboxEffects(ctx, thr.ID, 1, nowUTC())
	if err != nil || len(c1) != 1 || c1[0].ID != res3.EffectIDs[0] {
		t.Fatalf("claim 1 = %+v, %v", c1, err)
	}
	if err := sink.FailOutboxEffect(ctx, c1[0].ID, "transient", 10*time.Millisecond); err != nil {
		t.Fatalf("FailOutboxEffect transient: %v", err)
	}
	// Not yet available immediately (unless clock advanced).
	c2, err := sink.ClaimOutboxEffects(ctx, thr.ID, 1, nowUTC().Add(50*time.Millisecond))
	if err != nil || len(c2) != 1 || c2[0].Attempts != 2 {
		t.Fatalf("re-claim after backoff = %+v, %v", c2, err)
	}
	if err := sink.CompleteOutboxEffect(ctx, c2[0].ID); err != nil {
		t.Fatalf("CompleteOutboxEffect: %v", err)
	}
	doneList, err := sink.ListOutboxEffects(ctx, thr.ID, OutboxStatusCompleted)
	if err != nil || len(doneList) != 1 {
		t.Fatalf("completed effects = %+v, err=%v", doneList, err)
	}
}

func TestClaimOutboxEffectsGlobalLaneDoesNotStealThreadEffects(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	sink := s.EventSink()

	thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Thread Lane"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	threadCommit, err := sink.Commit(ctx, CommitRequest{
		ThreadID: thr.ID,
		Effects: []EffectInput{
			{ThreadID: thr.ID, Kind: "provider-turn.start", Payload: json.RawMessage(`{"runId":"r1"}`), ReplaySafe: false, MaxAttempts: 2},
		},
	})
	if err != nil || len(threadCommit.EffectIDs) != 1 {
		t.Fatalf("Commit thread effect = (%+v, %v)", threadCommit, err)
	}
	threadEffectID := threadCommit.EffectIDs[0]

	globalCommit, err := sink.Commit(ctx, CommitRequest{
		Effects: []EffectInput{
			{ThreadID: "", Kind: "maintenance.sweep", Payload: json.RawMessage(`{"scope":"global"}`), ReplaySafe: true, MaxAttempts: 2},
		},
	})
	if err != nil || len(globalCommit.EffectIDs) != 1 {
		t.Fatalf("Commit global effect = (%+v, %v)", globalCommit, err)
	}
	globalEffectID := globalCommit.EffectIDs[0]

	globalClaimed, err := sink.ClaimOutboxEffects(ctx, "", 10, nowUTC())
	if err != nil {
		t.Fatalf("ClaimOutboxEffects global: %v", err)
	}
	if len(globalClaimed) != 1 || globalClaimed[0].ID != globalEffectID || globalClaimed[0].ThreadID != "" {
		t.Fatalf("global claim = %+v, want single global effect id=%d with empty thread_id", globalClaimed, globalEffectID)
	}

	pendingThread, err := sink.ListOutboxEffects(ctx, thr.ID, OutboxStatusPending)
	if err != nil {
		t.Fatalf("ListOutboxEffects pending: %v", err)
	}
	if len(pendingThread) != 1 || pendingThread[0].ID != threadEffectID {
		t.Fatalf("pending thread effects = %+v, want thread effect id=%d still pending", pendingThread, threadEffectID)
	}

	globalClaimedAgain, err := sink.ClaimOutboxEffects(ctx, "", 10, nowUTC())
	if err != nil {
		t.Fatalf("ClaimOutboxEffects global second call: %v", err)
	}
	if len(globalClaimedAgain) != 0 {
		t.Fatalf("second global claim = %+v, want 0 effects", globalClaimedAgain)
	}

	threadClaimed, err := sink.ClaimOutboxEffects(ctx, thr.ID, 10, nowUTC())
	if err != nil {
		t.Fatalf("ClaimOutboxEffects thread: %v", err)
	}
	if len(threadClaimed) != 1 || threadClaimed[0].ID != threadEffectID || threadClaimed[0].ThreadID != thr.ID {
		t.Fatalf("thread claim = %+v, want thread effect id=%d thread_id=%q", threadClaimed, threadEffectID, thr.ID)
	}
}

func TestRunJournalBatchingTornTailShutdownAndLazyRead(t *testing.T) {
	dir := t.TempDir()
	j, err := NewRunJournal(dir, JournalOptions{
		FlushInterval: 50 * time.Millisecond,
		FlushBytes:    4096,
	})
	if err != nil {
		t.Fatalf("NewRunJournal: %v", err)
	}
	defer j.Close()

	threadID := "thr_journal_1"

	// 1. Small write buffers and flushes automatically after FlushInterval (~50ms).
	off1, len1, err := j.AppendToolOutput(threadID, "run_1", "item_a", "stdout", "line 1\n")
	if err != nil || off1 != 0 || len1 == 0 {
		t.Fatalf("AppendToolOutput 1 = (%d, %d, %v)", off1, len1, err)
	}

	jPath, _ := j.JournalPath(threadID)
	info, err := os.Stat(jPath)
	for limit := time.Now().Add(20 * time.Second); (err != nil || info.Size() != len1) && time.Now().Before(limit); info, err = os.Stat(jPath) {
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || info.Size() != len1 {
		t.Fatalf("expected timer flush to disk size %d, got info=%+v err=%v", len1, info, err)
	}

	// 2. Large write exceeding FlushBytes flushes immediately without waiting.
	bigChunk := strings.Repeat("Z", 5000)
	off2, _, err := j.AppendToolOutput(threadID, "run_1", "item_a", "stdout", bigChunk)
	if err != nil || off2 != len1 {
		t.Fatalf("AppendToolOutput big = (%d, %v)", off2, err)
	}
	info2, err := os.Stat(jPath)
	if err != nil || info2.Size() <= info.Size() {
		t.Fatalf("expected immediate flush on FlushBytes threshold, size=%d prev=%d", info2.Size(), info.Size())
	}

	// 3. Interleaved item_b + lazy paginated ReadToolOutput and ReadItemToolOutput.
	offB, _, err := j.AppendToolOutput(threadID, "run_1", "item_b", "stderr", "err line 1\n")
	if err != nil {
		t.Fatalf("AppendToolOutput item_b: %v", err)
	}
	_, _, err = j.AppendToolOutput(threadID, "run_1", "item_b", "stderr", "err line 2\n")
	if err != nil {
		t.Fatalf("AppendToolOutput item_b 2: %v", err)
	}

	// Read triggers immediate flush and paginates smoothly.
	page1, err := j.ReadToolOutput(threadID, offB, 12)
	if err != nil {
		t.Fatalf("ReadToolOutput page1: %v", err)
	}
	if page1.Content != "err line 1\n" || page1.EOF {
		t.Fatalf("unexpected page1: %+v", page1)
	}
	page2, err := j.ReadToolOutput(threadID, page1.NextOffset, 64)
	if err != nil {
		t.Fatalf("ReadToolOutput page2: %v", err)
	}
	if page2.Content != "err line 2\n" || !page2.EOF {
		t.Fatalf("unexpected page2: %+v", page2)
	}

	// ReadItemToolOutput filters only item_a from offset 0.
	itemARes, err := j.ReadItemToolOutput(threadID, "item_a", 0, 1024*1024)
	if err != nil {
		t.Fatalf("ReadItemToolOutput: %v", err)
	}
	if itemARes.Content != "line 1\n"+bigChunk {
		t.Fatalf("item_a content mismatch: len=%d want=%d", len(itemARes.Content), len("line 1\n"+bigChunk))
	}

	// 4. Simulate unclean crash torn trailing line + recovery.
	f, err := os.OpenFile(jPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open journal for torn tail: %v", err)
	}
	_, _ = f.WriteString(`{"seq":99,"kind":"tool_output","data":"partial`)
	_ = f.Close()

	entries, hadTorn, err := j.ReadEntries(threadID, 0)
	if err != nil {
		t.Fatalf("ReadEntries with torn tail: %v", err)
	}
	if !hadTorn || len(entries) != 4 {
		t.Fatalf("ReadEntries = (len=%d, torn=%v), want (4, true)", len(entries), hadTorn)
	}

	// ReadToolOutput must also tolerate the torn trailing line cleanly.
	tornRead, err := j.ReadToolOutput(threadID, offB, 1024)
	if err != nil {
		t.Fatalf("ReadToolOutput with torn tail: %v", err)
	}
	if tornRead.Content != "err line 1\nerr line 2\n" || !tornRead.EOF {
		t.Fatalf("unexpected tornRead: %+v", tornRead)
	}

	// Shutdown marker & CloseUnfinished directly on torn-tail journal heals torn tail and appends valid done.
	stBefore, err := j.InspectThread(threadID)
	if err != nil {
		t.Fatalf("InspectThread: %v", err)
	}
	if !stBefore.Exists || stBefore.EndedWithDone || stBefore.GracefulShutdown || !stBefore.HadTornTail {
		t.Fatalf("unexpected InspectThread before recovery: %+v", stBefore)
	}
	closedTorn, err := j.CloseUnfinished(threadID, "recovered after crash")
	if err != nil || !closedTorn {
		t.Fatalf("CloseUnfinished on torn journal = (%v, %v), want (true, nil)", closedTorn, err)
	}
	stHealed, err := j.InspectThread(threadID)
	if err != nil || !stHealed.EndedWithDone || stHealed.HadTornTail {
		t.Fatalf("expected healed journal with EndedWithDone=true and HadTornTail=false, got %+v err=%v", stHealed, err)
	}

	// Verify immediate flush on JournalKindDone + graceful shutdown marker lifecycle.
	thread2 := "thr_journal_2"
	_, _, err = j.Append(thread2, JournalEntry{Kind: JournalKindEvent, Payload: json.RawMessage(`{"ev":"start"}`)})
	if err != nil {
		t.Fatalf("Append thread2: %v", err)
	}
	if err := j.WriteShutdownMarker(thread2); err != nil {
		t.Fatalf("WriteShutdownMarker: %v", err)
	}
	if !j.HasShutdownMarker(thread2) {
		t.Fatalf("expected shutdown marker to exist")
	}
	closedUnfinished, err := j.CloseUnfinished(thread2, "daemon restarted")
	if err != nil || !closedUnfinished {
		t.Fatalf("CloseUnfinished = (%v, %v), want (true, nil)", closedUnfinished, err)
	}
	j2Path, _ := j.JournalPath(thread2)
	if info2Done, err := os.Stat(j2Path); err != nil || info2Done.Size() == 0 {
		t.Fatalf("expected immediate flush on JournalKindDone, stat=%+v err=%v", info2Done, err)
	}
	stAfter, err := j.InspectThread(thread2)
	if err != nil || !stAfter.EndedWithDone || !stAfter.GracefulShutdown {
		t.Fatalf("InspectThread after CloseUnfinished = %+v, err=%v", stAfter, err)
	}
	if err := j.ClearShutdownMarker(thread2); err != nil || j.HasShutdownMarker(thread2) {
		t.Fatalf("ClearShutdownMarker failed: err=%v stillHas=%v", err, j.HasShutdownMarker(thread2))
	}
}

// The last entry is found without what comes before it, whatever its length.
func TestLastJournalEntry(t *testing.T) {
	entry := func(seq, length int) string {
		return fmt.Sprintf("{\"seq\":%d,\"kind\":\"done\",\"data\":%q}\n", seq, strings.Repeat("x", length))
	}
	big := entry(2, 300*1024)
	for name, tc := range map[string]struct {
		whole, torn string
		seq         int64
	}{
		"empty":                   {},
		"only a torn line":        {torn: `{"seq":1,"da`},
		"one entry":               {whole: entry(1, 5), seq: 1},
		"after what is not JSON":  {whole: "\x00\x00\n" + entry(3, 5), seq: 3},
		"torn after a long entry": {whole: entry(1, 5) + big, torn: big[:200*1024], seq: 2},
		"entry without its end":   {whole: entry(1, 5), torn: strings.TrimSuffix(entry(2, 5), "\n"), seq: 1},
		"zeros after a crash":     {whole: entry(1, 5), torn: "\x00\x00\n\x00", seq: 1},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "thr_1.jsonl")
			if err := os.WriteFile(path, []byte(tc.whole+tc.torn), 0o600); err != nil {
				t.Fatal(err)
			}
			last, end, size, err := lastJournalEntry(path, true)
			if err != nil || last.Seq != tc.seq || end != int64(len(tc.whole)) || size != int64(len(tc.whole+tc.torn)) {
				t.Errorf("got entry %d, end %d of %d, %v; want entry %d, end %d", last.Seq, end, size, err, tc.seq, len(tc.whole))
			}
		})
	}
}

// A crash can leave a line in the middle that can't be read, and an end
// without its newline. Neither costs the entries around it.
func TestJournalAfterACrash(t *testing.T) {
	j := openTestStore(t).Journal()
	write := func(threadID, text string) {
		path, err := j.JournalPath(threadID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output := func(seq int) string {
		return fmt.Sprintf(`{"seq":%d,"kind":"tool_output","itemId":"item_1","data":"output %d\n"}`+"\n", seq, seq)
	}
	write("thr_middle", output(1)+"\x00\x00{\n"+output(2))
	if _, _, err := j.AppendToolOutput("thr_middle", "run_1", "item_1", "combined", "output 3\n"); err != nil {
		t.Fatal(err)
	}
	if entries, torn, err := j.ReadEntries("thr_middle", 0); err != nil || torn || len(entries) != 3 || entries[2].Seq != 3 {
		t.Errorf("entries %+v, torn %v, %v; want 3", entries, torn, err)
	}
	var got string
	for offset, eof := int64(0), false; !eof; {
		page, err := j.ReadItemToolOutput("thr_middle", "item_1", offset, 1)
		if err != nil || !page.EOF && page.NextOffset <= offset {
			t.Fatalf("page %+v, %v", page, err)
		}
		got, offset, eof = got+page.Content, page.NextOffset, page.EOF
	}
	if got != "output 1\noutput 2\noutput 3\n" {
		t.Errorf("output %q", got)
	}

	write("thr_end", output(1)+`{"seq":2,"kind":"done"}`)
	if closed, err := j.CloseUnfinished("thr_end", "daemon restarted"); err != nil || closed {
		t.Errorf("a run that was done is closed again: %v, %v", closed, err)
	}
	if entries, _, err := j.ReadEntries("thr_end", 0); err != nil || len(entries) != 2 || len(entries[1].Payload) != 0 {
		t.Errorf("entries %+v, %v", entries, err)
	}
}

func TestProjectsReposSetupsEnvVarsWorktrees(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	proj, err := s.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:          "Glitched Nova",
		Code:          "nova",
		Description:   "Local daemon",
		RootPath:      "/Users/dev/nova",
		DefaultBranch: "main",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if proj.Code != "NOVA" {
		t.Fatalf("expected uppercased code NOVA, got %q", proj.Code)
	}

	// Duplicate rootPath should return ErrAlreadyExists.
	if _, err := s.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:     "Dup",
		RootPath: "/Users/dev/nova",
	}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists on duplicate rootPath, got %v", err)
	}

	newName := "Nova Core"
	proj, err = s.UpdateProject(ctx, protocol.ProjectUpdateParams{ID: proj.ID, Name: &newName})
	if err != nil || proj.Name != "Nova Core" {
		t.Fatalf("UpdateProject = (%+v, %v)", proj, err)
	}

	// Repos & Setup.
	repo, err := s.UpsertProjectRepo(ctx, protocol.ProjectRepo{
		ProjectID:    proj.ID,
		Name:         "glitched-nova",
		RepoFullName: "org/glitched-nova",
		LocalPath:    "/Users/dev/nova",
		BaseBranch:   "main",
	})
	if err != nil {
		t.Fatalf("UpsertProjectRepo: %v", err)
	}
	setup1, err := s.UpsertProjectSetup(ctx, protocol.ProjectSetupUpdateParams{
		ProjectID:     proj.ID,
		InstallScript: "go mod download",
		Hooks:         []protocol.ProjectSetupHook{{Name: "deps", Command: "go test ./..."}},
	})
	if err != nil || setup1.Version != 1 {
		t.Fatalf("UpsertProjectSetup v1 = (%+v, %v)", setup1, err)
	}
	setup2, err := s.UpsertProjectSetup(ctx, protocol.ProjectSetupUpdateParams{
		ProjectID:     proj.ID,
		InstallScript: "go mod tidy",
	})
	if err != nil || setup2.Version != 2 {
		t.Fatalf("UpsertProjectSetup v2 = (%+v, %v)", setup2, err)
	}
	if err := s.UpdateProjectSetupRunStatus(ctx, proj.ID, "succeeded", "all ok", nowUTC()); err != nil {
		t.Fatalf("UpdateProjectSetupRunStatus: %v", err)
	}
	fetched, err := s.GetProject(ctx, proj.ID)
	if err != nil || len(fetched.Repos) != 1 || fetched.Repos[0].ID != repo.ID || fetched.Setup == nil || fetched.Setup.LastStatus != "succeeded" {
		t.Fatalf("GetProject hydrated mismatch: %+v, err=%v", fetched, err)
	}

	// Env vars: secret redaction + scope precedence (global < project < thread).
	_, err = s.SetEnvVar(ctx, protocol.ProjectEnvSetParams{Scope: protocol.EnvScopeGlobal, Key: "API_KEY", Value: "global-secret", Secret: true})
	if err != nil {
		t.Fatalf("SetEnvVar global: %v", err)
	}
	_, err = s.SetEnvVar(ctx, protocol.ProjectEnvSetParams{Scope: protocol.EnvScopeProject, ScopeID: proj.ID, Key: "API_KEY", Value: "proj-secret", Secret: true})
	if err != nil {
		t.Fatalf("SetEnvVar project: %v", err)
	}
	_, err = s.SetEnvVar(ctx, protocol.ProjectEnvSetParams{Scope: protocol.EnvScopeThread, ScopeID: "thr_1", Key: "MODE", Value: "fast"})
	if err != nil {
		t.Fatalf("SetEnvVar thread: %v", err)
	}

	redacted, err := s.ListEnvVars(ctx, protocol.ProjectEnvListParams{Scope: protocol.EnvScopeProject, ScopeID: proj.ID, Reveal: false})
	if err != nil || len(redacted) != 1 || redacted[0].Value != "" {
		t.Fatalf("expected secret value redacted, got %+v err=%v", redacted, err)
	}
	revealed, err := s.ListEnvVars(ctx, protocol.ProjectEnvListParams{Scope: protocol.EnvScopeProject, ScopeID: proj.ID, Reveal: true})
	if err != nil || len(revealed) != 1 || revealed[0].Value != "proj-secret" {
		t.Fatalf("expected secret revealed, got %+v err=%v", revealed, err)
	}
	resolved, err := s.ResolveEnvVars(ctx, proj.ID, "thr_1")
	if err != nil || resolved["API_KEY"] != "proj-secret" || resolved["MODE"] != "fast" {
		t.Fatalf("ResolveEnvVars = %+v, err=%v", resolved, err)
	}
	if plain, err := s.PlainEnvVars(ctx, proj.ID, "thr_1"); err != nil || len(plain) != 1 || plain["MODE"] != "fast" {
		t.Fatalf("PlainEnvVars = %+v, err=%v", plain, err)
	}

	// Worktrees CRUD + archive/restore.
	wt, err := s.UpsertWorktree(ctx, protocol.Worktree{
		ProjectID:  proj.ID,
		Name:       "feat-store",
		Path:       "/tmp/wt/feat-store",
		RepoPath:   proj.RootPath,
		Branch:     "glitched-nova/feat-store",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("UpsertWorktree: %v", err)
	}
	if _, err := s.ArchiveWorktree(ctx, wt.ID); err != nil {
		t.Fatalf("ArchiveWorktree: %v", err)
	}
	activeWTs, err := s.ListWorktrees(ctx, protocol.WorktreeListParams{ProjectID: proj.ID})
	if err != nil || len(activeWTs) != 0 {
		t.Fatalf("expected 0 active worktrees after archive, got %d", len(activeWTs))
	}
	if _, err := s.RestoreWorktree(ctx, wt.ID); err != nil {
		t.Fatalf("RestoreWorktree: %v", err)
	}
	activeWTs, err = s.ListWorktrees(ctx, protocol.WorktreeListParams{ProjectID: proj.ID})
	if err != nil || len(activeWTs) != 1 {
		t.Fatalf("expected 1 active worktree after restore, got %d", len(activeWTs))
	}

	// Soft delete + restore project.
	if err := s.DeleteProject(ctx, proj.ID, false); err != nil {
		t.Fatalf("DeleteProject soft: %v", err)
	}
	projs, err := s.ListProjects(ctx, false)
	if err != nil || len(projs) != 0 {
		t.Fatalf("expected 0 non-archived projects, got %d", len(projs))
	}
	if _, err := s.RestoreProject(ctx, proj.ID); err != nil {
		t.Fatalf("RestoreProject: %v", err)
	}
	projs, err = s.ListProjects(ctx, false)
	if err != nil || len(projs) != 1 {
		t.Fatalf("expected 1 restored project, got %d", len(projs))
	}
}

func TestThreadsMessagesVersionsFoldersTagsCaptains(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	proj, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "App", Code: "APP", RootPath: "/tmp/app"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Folders & Tags.
	f1, err := s.CreateFolder(ctx, protocol.FolderCreateParams{Name: "Backend"})
	if err != nil {
		t.Fatalf("CreateFolder 1: %v", err)
	}
	f2, err := s.CreateFolder(ctx, protocol.FolderCreateParams{Name: "Frontend"})
	if err != nil {
		t.Fatalf("CreateFolder 2: %v", err)
	}
	if err := s.ReorderFolders(ctx, []string{f2.ID, f1.ID}); err != nil {
		t.Fatalf("ReorderFolders: %v", err)
	}
	folders, err := s.ListFolders(ctx)
	if err != nil || len(folders) != 2 || folders[0].ID != f2.ID || folders[1].ID != f1.ID {
		t.Fatalf("unexpected reordered folders: %+v err=%v", folders, err)
	}

	tagBug, err := s.CreateTag(ctx, protocol.TagCreateParams{Name: "bug", Color: "#ff0000"})
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}

	// Threads + Filtering + Bulk Ops.
	t1, err := s.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID: proj.ID,
		FolderID:  f1.ID,
		Tags:      []string{tagBug.ID},
		Title:     "Fix SQLite WAL locking",
		BaseBranch: "fix/wal",
	})
	if err != nil {
		t.Fatalf("CreateThread 1: %v", err)
	}
	if t1.Code != "APP-1" || len(t1.Tags) != 1 || t1.FolderID != f1.ID {
		t.Fatalf("unexpected created thread: %+v", t1)
	}
	t2, err := s.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID: proj.ID,
		Title:     "Build sidebar",
	})
	if err != nil {
		t.Fatalf("CreateThread 2: %v", err)
	}
	if err := s.AssignThreadToFolder(ctx, protocol.FolderThreadParams{FolderID: f1.ID, ThreadID: t2.ID, Position: 0}); err != nil {
		t.Fatalf("AssignThreadToFolder: %v", err)
	}
	folders, _ = s.ListFolders(ctx)
	for _, f := range folders {
		if f.ID == f1.ID {
			if len(f.ThreadIDs) != 2 || f.ThreadIDs[0] != t2.ID || f.ThreadIDs[1] != t1.ID {
				t.Fatalf("folder thread ordering = %+v, want [%s %s]", f.ThreadIDs, t2.ID, t1.ID)
			}
		}
	}

	listRes, err := s.ListThreads(ctx, protocol.ThreadListParams{
		ProjectID: proj.ID,
		TagID:     tagBug.ID,
		Query:     "WAL",
	})
	if err != nil || listRes.Total != 1 || len(listRes.Threads) != 1 || listRes.Threads[0].ID != t1.ID {
		t.Fatalf("ListThreads filtered = %+v, err=%v", listRes, err)
	}

	// Bulk archive & restore.
	if n, err := s.BulkArchiveThreads(ctx, []string{t2.ID}, true); err != nil || n != 1 {
		t.Fatalf("BulkArchiveThreads = (%d, %v)", n, err)
	}
	nonArch, _ := s.ListThreads(ctx, protocol.ThreadListParams{ProjectID: proj.ID})
	if nonArch.Total != 1 {
		t.Fatalf("expected 1 non-archived thread, got %d", nonArch.Total)
	}
	_, _ = s.SetThreadArchived(ctx, t2.ID, false)

	// Captains & Crew promotion/move/demotion.
	cap1, err := s.CreateCaptain(ctx, protocol.CaptainCreateParams{
		Title:          "Architect",
		HostID:         "host-remote-1",
		ProjectID:      proj.ID,
		WorktreeMode:   "worktree",
		WorktreePath:   "/tmp/wt-arch",
		Branch:         "feat/arch",
		ProviderID:     "claude",
		ModelID:        "claude-opus-4-6",
		Effort:         protocol.EffortHigh,
		Speed:          protocol.ModelSpeedFast,
		PermissionMode: protocol.PermissionAutoEdit,
		Meta:           protocol.CaptainMeta{Alias: "arch", AvatarEmoji: "🧭"},
	})
	if err != nil {
		t.Fatalf("CreateCaptain: %v", err)
	}
	if cap1.HostID != "host-remote-1" || cap1.ProjectID != proj.ID ||
		cap1.WorktreeMode != "worktree" || cap1.WorktreePath != "/tmp/wt-arch" || cap1.Branch != "feat/arch" ||
		cap1.ProviderID != "claude" || cap1.ModelID != "claude-opus-4-6" ||
		cap1.Effort != protocol.EffortHigh || cap1.Speed != protocol.ModelSpeedFast ||
		cap1.PermissionMode != protocol.PermissionAutoEdit {
		t.Fatalf("CreateCaptain did not persist full fields: %+v", cap1)
	}

	// Default title derivation when Title is omitted: "<ProjectName> Captain",
	// and empty WorktreeMode normalizes to "worktree".
	capProjDefault, err := s.CreateCaptain(ctx, protocol.CaptainCreateParams{
		ProjectID: proj.ID,
	})
	if err != nil {
		t.Fatalf("CreateCaptain project default title: %v", err)
	}
	if capProjDefault.Title != proj.Name+" Captain" || capProjDefault.PermissionMode != protocol.PermissionFullAccess || capProjDefault.WorktreeMode != "worktree" {
		t.Fatalf("expected default project captain title %q, worktreeMode=worktree, full_access permission; got title=%q mode=%q perm=%q",
			proj.Name+" Captain", capProjDefault.Title, capProjDefault.WorktreeMode, capProjDefault.PermissionMode)
	}
	// Captains must always be attached to a project and cannot use scratch mode.
	if _, err := s.CreateCaptain(ctx, protocol.CaptainCreateParams{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput creating Captain without projectId, got %v", err)
	}
	if _, err := s.CreateCaptain(ctx, protocol.CaptainCreateParams{ProjectID: proj.ID, WorktreeMode: "scratch"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput creating Captain with worktreeMode=scratch, got %v", err)
	}
	scratchThread, err := s.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:        "Scratch Thread",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("CreateThread scratch: %v", err)
	}
	if _, err := s.PromoteThreadToCaptain(ctx, protocol.CaptainPromoteThreadParams{ThreadID: scratchThread.ID}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput promoting scratch thread to Captain, got %v", err)
	}
	emptyProj := ""
	scratchMode := "scratch"
	if _, err := s.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: cap1.ID, ProjectID: &emptyProj}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput clearing ProjectID on Captain, got %v", err)
	}
	if _, err := s.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: cap1.ID, WorktreeMode: &scratchMode}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput switching Captain WorktreeMode to scratch, got %v", err)
	}
	cap2, err := s.PromoteThreadToCaptain(ctx, protocol.CaptainPromoteThreadParams{
		ThreadID: t2.ID,
		Meta:     protocol.CaptainMeta{Alias: "ui-lead"},
	})
	if err != nil || cap2.Kind != protocol.ThreadKindCaptain {
		t.Fatalf("PromoteThreadToCaptain = (%+v, %v)", cap2, err)
	}
	if err := s.AddCaptainCrew(ctx, cap1.ID, t1.ID); err != nil {
		t.Fatalf("AddCaptainCrew: %v", err)
	}
	crew1, err := s.ListCaptainCrew(ctx, cap1.ID)
	if err != nil || len(crew1) != 1 || crew1[0].ID != t1.ID {
		t.Fatalf("ListCaptainCrew = (%+v, %v)", crew1, err)
	}
	subCrew, err := s.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:          "Subagent crew",
		Kind:           protocol.ThreadKindSubagent,
		ParentThreadID: cap1.ID,
		CaptainID:      cap1.ID,
	})
	if err != nil {
		t.Fatalf("CreateThread subagent crew: %v", err)
	}
	crewWithSub, err := s.ListCaptainCrew(ctx, cap1.ID)
	if err != nil || len(crewWithSub) != 2 {
		t.Fatalf("ListCaptainCrew with subagent crew = (%+v, %v), want 2 threads", crewWithSub, err)
	}
	if !slices.ContainsFunc(crewWithSub, func(th protocol.Thread) bool { return th.ID == subCrew.ID }) {
		t.Fatalf("ListCaptainCrew missing subagent crew %s: %+v", subCrew.ID, crewWithSub)
	}
	if err := s.RemoveCaptainCrew(ctx, cap1.ID, subCrew.ID); err != nil {
		t.Fatalf("RemoveCaptainCrew subagent crew: %v", err)
	}
	if err := s.MoveCaptainCrew(ctx, protocol.CaptainCrewMoveParams{FromCaptainID: cap1.ID, ToCaptainID: cap2.ID, ThreadID: t1.ID}); err != nil {
		t.Fatalf("MoveCaptainCrew: %v", err)
	}
	cap2Hydrated, _ := s.GetThread(ctx, cap2.ID)
	if cap2Hydrated.CaptainMeta == nil || len(cap2Hydrated.CaptainMeta.CrewIDs) != 1 || cap2Hydrated.CaptainMeta.CrewIDs[0] != t1.ID {
		t.Fatalf("expected cap2 CrewIDs=[%s], got %+v", t1.ID, cap2Hydrated.CaptainMeta)
	}
	demoted, err := s.DemoteCaptain(ctx, cap2.ID)
	if err != nil || demoted.Kind != protocol.ThreadKindThread {
		t.Fatalf("DemoteCaptain = (%+v, %v)", demoted, err)
	}
	t1AfterDemote, _ := s.GetThread(ctx, t1.ID)
	if t1AfterDemote.CaptainID != "" {
		t.Fatalf("expected crew captainId cleared on demote, got %q", t1AfterDemote.CaptainID)
	}

	// Message version branching & switching.
	u1, err := s.CreateMessage(ctx, protocol.Message{
		ThreadID: t1.ID,
		Role:     protocol.RoleUser,
		Text:     "Prompt v1",
	})
	if err != nil {
		t.Fatalf("CreateMessage u1: %v", err)
	}
	a1, err := s.CreateMessage(ctx, protocol.Message{
		ThreadID:        t1.ID,
		Role:            protocol.RoleAssistant,
		Text:            "Reply to v1",
		ParentMessageID: u1.ID,
	})
	if err != nil {
		t.Fatalf("CreateMessage a1: %v", err)
	}

	// Edit u1 -> creates v2, deactivates u1 & a1.
	u2, err := s.EditMessageVersion(ctx, protocol.MessageEditParams{
		ThreadID:  t1.ID,
		MessageID: u1.ID,
		Text:      "Prompt v2",
	})
	if err != nil {
		t.Fatalf("EditMessageVersion: %v", err)
	}
	if u2.ActiveVersion != 2 || u2.VersionCount != 2 || len(u2.Versions) != 2 {
		t.Fatalf("unexpected edited message versions: %+v", u2)
	}
	a2, err := s.CreateMessage(ctx, protocol.Message{
		ThreadID:        t1.ID,
		Role:            protocol.RoleAssistant,
		Text:            "Reply to v2",
		ParentMessageID: u2.ID,
	})
	if err != nil {
		t.Fatalf("CreateMessage a2: %v", err)
	}

	activeV2, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: t1.ID})
	if err != nil || len(activeV2.Messages) != 2 || activeV2.Messages[0].ID != u2.ID || activeV2.Messages[1].ID != a2.ID {
		t.Fatalf("expected active timeline [u2, a2], got %+v err=%v", activeV2.Messages, err)
	}

	// Switch back to version 1 -> restores [u1, a1]!
	switched, err := s.SwitchMessageVersion(ctx, protocol.MessageSwitchVersionParams{
		ThreadID:  t1.ID,
		MessageID: u2.ID,
		Version:   1,
	})
	if err != nil || switched.ID != u1.ID {
		t.Fatalf("SwitchMessageVersion(1) = (%+v, %v)", switched, err)
	}
	activeV1, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: t1.ID})
	if err != nil || len(activeV1.Messages) != 2 || activeV1.Messages[0].ID != u1.ID || activeV1.Messages[1].ID != a1.ID {
		t.Fatalf("expected active timeline restored to [u1, a1], got %+v err=%v", activeV1.Messages, err)
	}

	// Fork thread up to u1.
	forked, err := s.ForkThread(ctx, protocol.ThreadForkParams{
		ThreadID:      t1.ID,
		FromMessageID: u1.ID,
		Title:         "Fork from u1",
	})
	if err != nil || forked.ParentThreadID != t1.ID {
		t.Fatalf("ForkThread = (%+v, %v)", forked, err)
	}
	forkMsgs, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: forked.ID})
	if err != nil || len(forkMsgs.Messages) != 1 || forkMsgs.Messages[0].Text != "Prompt v1" {
		t.Fatalf("forked messages = %+v, err=%v", forkMsgs.Messages, err)
	}

	// Runs, TurnItems, RuntimeRequests, QueuedMessages, Checkpoints, TurnDiffs.
	run, err := s.CreateRun(ctx, protocol.Run{
		ThreadID:   t1.ID,
		ProviderID: "claude",
		ModelID:    "claude-sonnet-4",
		Status:     protocol.RunStatusRunning,
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	_, err = s.UpsertTurnItem(ctx, protocol.TurnItem{
		ThreadID:      t1.ID,
		RunID:         run.ID,
		Ordinal:       1,
		Kind:          protocol.TurnItemCommand,
		Phase:         protocol.TurnPhaseDone,
		ToolName:      "bash",
		Title:         "go test",
		JournalOffset: 128,
		JournalLength: 512,
	})
	if err != nil {
		t.Fatalf("UpsertTurnItem: %v", err)
	}
	reqItem, err := s.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{
		ThreadID: t1.ID,
		RunID:    run.ID,
		Kind:     protocol.RequestKindPermission,
		Title:    "Run tests",
		Command:  "go test ./...",
		RawInput: true,
	})
	if err != nil {
		t.Fatalf("CreateRuntimeRequest: %v", err)
	}
	resolvedReq, err := s.ResolveRuntimeRequest(ctx, protocol.RequestResolveParams{
		ID:         reqItem.ID,
		Resolution: protocol.RuntimeRequestResolution{Decision: "allow"},
	})
	if err != nil || resolvedReq.Status != protocol.RequestStatusResolved || !resolvedReq.RawInput {
		t.Fatalf("ResolveRuntimeRequest = (%+v, %v)", resolvedReq, err)
	}

	q1, _ := s.EnqueueMessage(ctx, protocol.QueuedMessage{ThreadID: t1.ID, Text: "first"})
	q2, _ := s.EnqueueMessage(ctx, protocol.QueuedMessage{ThreadID: t1.ID, Text: "second"})
	if err := s.PromoteQueuedMessage(ctx, t1.ID, q2.ID); err != nil {
		t.Fatalf("PromoteQueuedMessage: %v", err)
	}
	popped, err := s.DequeueNextMessage(ctx, t1.ID)
	if err != nil || popped == nil || popped.ID != q2.ID {
		t.Fatalf("DequeueNextMessage = (%+v, %v), want %s", popped, err, q2.ID)
	}
	_ = s.DeleteQueuedMessage(ctx, t1.ID, q1.ID)

	cp1, err := s.CreateCheckpoint(ctx, protocol.Checkpoint{ThreadID: t1.ID, RunID: run.ID, TurnIndex: 1, TreeSHA: "aaa111", BaseSHA: "000"})
	if err != nil {
		t.Fatalf("CreateCheckpoint 1: %v", err)
	}
	_, _ = s.CreateCheckpoint(ctx, protocol.Checkpoint{ThreadID: t1.ID, RunID: run.ID, TurnIndex: 2, TreeSHA: "bbb222", BaseSHA: "aaa111"})
	_, _ = s.CreateTurnDiff(ctx, t1.ID, protocol.TurnDiff{TurnIndex: 1, CheckpointID: cp1.ID, FromSHA: "000", ToSHA: "aaa111", Stats: protocol.DiffStat{FilesChanged: 1, Additions: 10}})
	_, _ = s.CreateTurnDiff(ctx, t1.ID, protocol.TurnDiff{TurnIndex: 2, FromSHA: "aaa111", ToSHA: "bbb222"})

	if err := s.DeleteCheckpointsAfter(ctx, t1.ID, 1); err != nil {
		t.Fatalf("DeleteCheckpointsAfter: %v", err)
	}
	cps, _ := s.ListCheckpoints(ctx, t1.ID)
	tds, _ := s.ListTurnDiffs(ctx, t1.ID)
	if len(cps) != 1 || len(tds) != 1 {
		t.Fatalf("expected 1 checkpoint and 1 turn diff after rollback prune, got %d / %d", len(cps), len(tds))
	}

	aborted, err := s.AbortActiveRuns(ctx, "crash")
	if err != nil || aborted != 1 {
		t.Fatalf("AbortActiveRuns = (%d, %v), want 1", aborted, err)
	}
}

// A report that a subagent has yet to give goes with the run that a crash cut off,
// but stays if that run had ended at a usage limit.
func TestAbortActiveRunsKeepsTheReportOfALimitedRun(t *testing.T) {
	for name, c := range map[string]struct {
		limited, stopped, keeps bool
	}{"cut off": {}, "limit": {limited: true, keeps: true}, "limit, then stopped": {limited: true, stopped: true}} {
		t.Run(name, func(t *testing.T) {
			s, ctx := openTestStore(t), context.Background()
			th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Child"})
			if err != nil {
				t.Fatal(err)
			}
			run, err := s.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Status: protocol.RunStatusRunning})
			if err != nil {
				t.Fatal(err)
			}
			if c.limited {
				if noted, err := s.NoteRunLimit(ctx, run.ID, "login", nil, false); err != nil || !noted {
					t.Fatal(noted, err)
				}
			}
			stmts := []sqlite.Statement{{SQL: `INSERT INTO subagent_states (thread_id, parent_thread_id, path, report_at, updated_at) VALUES (?, 'parent', '1', 5, 5)`, Args: []any{th.ID}}}
			if c.stopped {
				stmts = append(stmts, StopRuns(th.ID)...)
			}
			if _, err := s.WriteTx(ctx, stmts); err != nil {
				t.Fatal(err)
			}
			if n, err := s.AbortActiveRuns(ctx, "crash"); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			if st, err := s.GetSubagentState(ctx, th.ID); err != nil || (st.ReportAt != nil) != c.keeps {
				t.Errorf("report at %v, %v, want it kept: %v", st.ReportAt, err, c.keeps)
			}
		})
	}
}

func TestEnqueueMessageRequiresTextOrAttachment(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Queue"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	if _, err := s.EnqueueMessage(ctx, protocol.QueuedMessage{ThreadID: thr.ID, Text: "  "}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("blank message err = %v, want ErrInvalidInput", err)
	}

	att := protocol.Attachment{ID: "att_1", Filename: "shot.png", MimeType: "image/png", LocalPath: "/tmp/shot.png"}
	qm, err := s.EnqueueMessage(ctx, protocol.QueuedMessage{ThreadID: thr.ID, Attachments: []protocol.Attachment{att}})
	if err != nil {
		t.Fatalf("image-only EnqueueMessage: %v", err)
	}
	queued, err := s.ListQueuedMessages(ctx, thr.ID)
	if err != nil || len(queued) != 1 || queued[0].ID != qm.ID || queued[0].Text != "" || len(queued[0].Attachments) != 1 || queued[0].Attachments[0].ID != att.ID {
		t.Fatalf("ListQueuedMessages = (%+v, %v), want image-only item %s", queued, err, qm.ID)
	}
}

func TestEnqueueMessageIsIdempotentByID(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Queue"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.EnqueueMessage(ctx, protocol.QueuedMessage{ID: "qm_steer_1", ThreadID: thr.ID, Text: "retry me"}); err != nil {
			t.Fatalf("EnqueueMessage #%d: %v", i+1, err)
		}
	}
	queued, err := s.ListQueuedMessages(ctx, thr.ID)
	if err != nil || len(queued) != 1 || queued[0].ID != "qm_steer_1" {
		t.Fatalf("ListQueuedMessages = (%+v, %v), want one qm_steer_1", queued, err)
	}
}

func TestEnqueueMessageForRunRequiresActiveRun(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Queue"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if err := s.UpdateThreadRuntimeState(ctx, thr.ID, protocol.ThreadStatusWorking, "run_1", false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState: %v", err)
	}
	if _, err := s.EnqueueMessageForRun(ctx, protocol.QueuedMessage{ThreadID: thr.ID, Text: "stale"}, "run_0"); !errors.Is(err, ErrConflict) {
		t.Fatalf("other run err = %v, want ErrConflict", err)
	}
	if _, err := s.EnqueueMessageForRun(ctx, protocol.QueuedMessage{ID: "qm_1", ThreadID: thr.ID, Text: "live"}, "run_1"); err != nil {
		t.Fatalf("active run: %v", err)
	}
	if err := s.UpdateThreadRuntimeState(ctx, thr.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState: %v", err)
	}
	if _, err := s.EnqueueMessageForRun(ctx, protocol.QueuedMessage{ThreadID: thr.ID, Text: "late"}, "run_1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("ended run err = %v, want ErrConflict", err)
	}
	queued, err := s.ListQueuedMessages(ctx, thr.ID)
	if err != nil || len(queued) != 1 || queued[0].ID != "qm_1" {
		t.Fatalf("ListQueuedMessages = (%+v, %v), want only qm_1", queued, err)
	}
}

func TestIssuesBoardListRelationsCommentsAndLinks(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	proj, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "Core", Code: "CORE", RootPath: "/tmp/core"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	lbl, err := s.UpsertIssueLabel(ctx, protocol.IssueLabel{Name: "backend", Color: "#00aa88"})
	if err != nil {
		t.Fatalf("UpsertIssueLabel: %v", err)
	}

	iss1, err := s.CreateIssue(ctx, protocol.IssueCreateParams{
		ProjectID: proj.ID,
		Title:     "Implement SQLite store",
		Priority:  protocol.IssuePriorityHigh,
		LabelIDs:  []string{lbl.ID},
	})
	if err != nil {
		t.Fatalf("CreateIssue 1: %v", err)
	}
	if iss1.Code != "CORE-1" || iss1.StateID != "state_todo" {
		t.Fatalf("unexpected issue 1: %+v", iss1)
	}

	iss2, err := s.CreateIssue(ctx, protocol.IssueCreateParams{
		ProjectID: proj.ID,
		Title:     "Write WAL tests",
		StateID:   "state_todo",
		Priority:  protocol.IssuePriorityUrgent,
	})
	if err != nil {
		t.Fatalf("CreateIssue 2: %v", err)
	}

	// Move iss2 ahead of iss1 in state_in_progress, then move iss1 to position 0.
	_, err = s.MoveIssue(ctx, protocol.IssueMoveParams{ID: iss2.ID, StateID: "state_in_progress", Position: 0})
	if err != nil {
		t.Fatalf("MoveIssue 2: %v", err)
	}
	_, err = s.MoveIssue(ctx, protocol.IssueMoveParams{ID: iss1.ID, StateID: "state_in_progress", Position: 0})
	if err != nil {
		t.Fatalf("MoveIssue 1: %v", err)
	}

	board, err := s.ListIssues(ctx, protocol.IssueListParams{ProjectID: proj.ID, StateID: "state_in_progress"})
	if err != nil {
		t.Fatalf("ListIssues: %v", err)
	}
	if len(board.Issues) != 2 || board.Issues[0].ID != iss1.ID || board.Issues[1].ID != iss2.ID {
		t.Fatalf("unexpected board ordering: %+v", board.Issues)
	}

	// Comments, Relations, Links.
	_, err = s.AddIssueComment(ctx, protocol.IssueAddCommentParams{IssueID: iss1.ID, Author: "alice", Body: "LGTM"})
	if err != nil {
		t.Fatalf("AddIssueComment: %v", err)
	}
	comments, err := s.ListIssueComments(ctx, iss1.ID)
	if err != nil || len(comments) != 1 || comments[0].Body != "LGTM" {
		t.Fatalf("ListIssueComments = (%+v, %v)", comments, err)
	}
	rel, err := s.AddIssueRelation(ctx, protocol.IssueRelationAddParams{
		IssueID:       iss1.ID,
		TargetIssueID: iss2.ID,
		Kind:          protocol.IssueRelationBlocks,
	})
	if err != nil || rel.TargetCode != "CORE-2" {
		t.Fatalf("AddIssueRelation = (%+v, %v)", rel, err)
	}
	if err := s.LinkIssueThread(ctx, iss1.ID, "thr_abc"); err != nil {
		t.Fatalf("LinkIssueThread: %v", err)
	}
	if err := s.LinkIssuePR(ctx, iss1.ID, "https://github.com/org/repo/pull/42"); err != nil {
		t.Fatalf("LinkIssuePR: %v", err)
	}

	hydrated, err := s.GetIssue(ctx, iss1.ID)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if len(hydrated.LabelIDs) != 1 || len(hydrated.Relations) != 1 || len(hydrated.LinkedThreadIDs) != 1 || len(hydrated.LinkedPRURLs) != 1 {
		t.Fatalf("hydrated issue missing links/relations/labels: %+v", hydrated)
	}
}

func TestAutomationsDriveMemorySettingsMCPUsageNotificationsAndSearch(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	proj, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "Platform", Code: "PLT", RootPath: "/tmp/platform"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Automations + runs + due query.
	auto, err := s.CreateAutomation(ctx, protocol.AutomationCreateParams{
		Name:      "Nightly Audit",
		ProjectID: proj.ID,
		Prompt:    "Run security checks",
		CronExpr:  "0 3 * * *",
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}
	if auto.PermissionMode != "" {
		t.Fatalf("new automation PermissionMode = %q, want inherit", auto.PermissionMode)
	}
	if _, err := s.CreateAutomation(ctx, protocol.AutomationCreateParams{Name: "Bad", Prompt: "x", PermissionMode: "root"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("CreateAutomation with invalid permission mode err = %v, want ErrInvalidInput", err)
	}
	full := protocol.PermissionFullAccess
	if upd, err := s.UpdateAutomation(ctx, protocol.AutomationUpdateParams{ID: auto.ID, PermissionMode: &full}); err != nil || upd.PermissionMode != full {
		t.Fatalf("UpdateAutomation permission = (%+v, %v)", upd, err)
	}
	if got, err := s.GetAutomation(ctx, auto.ID); err != nil || got.PermissionMode != full {
		t.Fatalf("GetAutomation permission = (%q, %v), want %q", got.PermissionMode, err, full)
	}
	bad := protocol.PermissionMode("root")
	if _, err := s.UpdateAutomation(ctx, protocol.AutomationUpdateParams{ID: auto.ID, PermissionMode: &bad}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("UpdateAutomation with invalid permission mode err = %v, want ErrInvalidInput", err)
	}
	past := nowUTC().Add(-time.Minute)
	if err := s.UpdateAutomationSchedule(ctx, auto.ID, &past, nil, ""); err != nil {
		t.Fatalf("UpdateAutomationSchedule: %v", err)
	}
	due, err := s.ListDueAutomations(ctx, nowUTC())
	if err != nil || len(due) != 1 || due[0].ID != auto.ID {
		t.Fatalf("ListDueAutomations = (%+v, %v)", due, err)
	}
	arun, err := s.CreateAutomationRun(ctx, protocol.AutomationRun{
		AutomationID: auto.ID,
		Trigger:      "schedule",
		Status:       protocol.AutomationRunRunning,
	})
	if err != nil {
		t.Fatalf("CreateAutomationRun: %v", err)
	}
	fin := nowUTC()
	if err := s.UpdateAutomationRun(ctx, arun.ID, protocol.AutomationRunSucceeded, "thr_auto", "", &fin); err != nil {
		t.Fatalf("UpdateAutomationRun: %v", err)
	}
	runs, err := s.ListAutomationRuns(ctx, protocol.AutomationRunsParams{AutomationID: auto.ID})
	if err != nil || len(runs) != 1 || runs[0].Status != protocol.AutomationRunSucceeded {
		t.Fatalf("ListAutomationRuns = (%+v, %v)", runs, err)
	}

	// Drive volumes + versioning + restore + attachments.
	vol, err := s.CreateDriveVolume(ctx, protocol.DriveVolumeCreateParams{
		Scope:   protocol.DriveScopeProject,
		ScopeID: proj.ID,
		Name:    "Specs",
	})
	if err != nil {
		t.Fatalf("CreateDriveVolume: %v", err)
	}
	v1, err := s.PutDriveEntry(ctx, vol.ID, "/docs/design.md", []byte("v1 spec"), "text/markdown", "init", false)
	if err != nil || v1.Version != 1 {
		t.Fatalf("PutDriveEntry v1 = (%+v, %v)", v1, err)
	}
	v2, err := s.PutDriveEntry(ctx, vol.ID, "docs/design.md", []byte("v2 updated spec"), "text/markdown", "revise", false)
	if err != nil || v2.Version != 2 {
		t.Fatalf("PutDriveEntry v2 = (%+v, %v)", v2, err)
	}
	dataV1, _, err := s.ReadDriveContent(ctx, vol.ID, "docs/design.md", 1)
	if err != nil || string(dataV1) != "v1 spec" {
		t.Fatalf("ReadDriveContent v1 = (%q, %v)", string(dataV1), err)
	}
	if _, err := s.DeleteDriveEntry(ctx, vol.ID, "docs/design.md", "remove"); err != nil {
		t.Fatalf("DeleteDriveEntry: %v", err)
	}
	if _, _, err := s.ReadDriveContent(ctx, vol.ID, "docs/design.md", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	restoredVol, err := s.RestoreDriveVersion(ctx, vol.ID, 1)
	if err != nil || restoredVol.CurrentVersion != 4 || restoredVol.FileCount != 1 {
		t.Fatalf("RestoreDriveVersion = (%+v, %v)", restoredVol, err)
	}
	restoredBytes, _, err := s.ReadDriveContent(ctx, vol.ID, "docs/design.md", 0)
	if err != nil || string(restoredBytes) != "v1 spec" {
		t.Fatalf("ReadDriveContent after restore = (%q, %v)", string(restoredBytes), err)
	}

	att, err := s.CreateAttachment(ctx, protocol.Attachment{
		ThreadID: "thr_att",
		Filename: "screen.png",
		MimeType: "image/png",
		Size:     1024,
		SHA256:   "abc123",
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	atts, err := s.ListAttachments(ctx, "thr_att")
	if err != nil || len(atts) != 1 || atts[0].ID != att.ID {
		t.Fatalf("ListAttachments = (%+v, %v)", atts, err)
	}

	// Memory topics save/forget/restore.
	mem, err := s.SaveMemoryTopic(ctx, protocol.MemorySaveParams{
		Scope:     protocol.MemoryScopeProject,
		ProjectID: proj.ID,
		File:      "sqlite.md",
		Title:     "SQLite Conventions",
		Body:      "Always use WAL mode",
	})
	if err != nil {
		t.Fatalf("SaveMemoryTopic: %v", err)
	}
	if _, err := s.ForgetMemoryTopic(ctx, mem.ID); err != nil {
		t.Fatalf("ForgetMemoryTopic: %v", err)
	}
	activeMems, _ := s.ListMemoryTopics(ctx, protocol.MemoryListParams{ProjectID: proj.ID})
	if len(activeMems) != 0 {
		t.Fatalf("expected 0 active memories after forget, got %d", len(activeMems))
	}
	if _, err := s.RestoreMemoryTopic(ctx, mem.ID); err != nil {
		t.Fatalf("RestoreMemoryTopic: %v", err)
	}
	activeMems, _ = s.ListMemoryTopics(ctx, protocol.MemoryListParams{ProjectID: proj.ID, Query: "WAL"})
	if len(activeMems) != 1 {
		t.Fatalf("expected 1 restored memory matching WAL, got %d", len(activeMems))
	}

	// Settings: Preferences patch + CustomThemes + MCP + Skills.
	prefs, err := s.UpdatePreferences(ctx, json.RawMessage(`{"themeMode":"dark","issuePrefix":"PLT","shortcuts":[{"action":"commandMenu.toggle","keys":"Cmd+K"}]}`))
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	if prefs.ThemeMode != "dark" || prefs.IssuePrefix != "PLT" || prefs.SidebarWidth != 240 || len(prefs.Shortcuts) != 1 {
		t.Fatalf("unexpected merged preferences: %+v", prefs)
	}
	theme, err := s.UpsertCustomTheme(ctx, protocol.CustomTheme{
		Name:       "Nord Night",
		Appearance: "dark",
		Tokens:     map[string]string{"accent": "#88c0d0"},
	})
	if err != nil {
		t.Fatalf("UpsertCustomTheme: %v", err)
	}
	themes, err := s.ListCustomThemes(ctx)
	if err != nil || len(themes) != 1 || themes[0].ID != theme.ID {
		t.Fatalf("ListCustomThemes = (%+v, %v)", themes, err)
	}
	if err := s.DeleteCustomTheme(ctx, theme.ID); err != nil {
		t.Fatalf("DeleteCustomTheme: %v", err)
	}

	mcpSrv, err := s.UpsertMCPServer(ctx, protocol.MCPServer{
		Name:      "github",
		Scope:     "global",
		Transport: protocol.MCPTransportStdio,
		Command:   "gh-mcp",
		Args:      []string{"serve"},
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer: %v", err)
	}
	if err := s.UpdateMCPServerStatus(ctx, mcpSrv.ID, "ready", "", []protocol.MCPTool{{Name: "list_prs", Enabled: true}}); err != nil {
		t.Fatalf("UpdateMCPServerStatus: %v", err)
	}
	mcpFetched, err := s.GetMCPServer(ctx, mcpSrv.ID)
	if err != nil || mcpFetched.Status != "ready" || len(mcpFetched.Tools) != 1 {
		t.Fatalf("GetMCPServer = (%+v, %v)", mcpFetched, err)
	}

	sk, err := s.SaveSkill(ctx, protocol.SkillSaveParams{Name: "go-test", Scope: "global", Content: "# Go Test"})
	if err != nil {
		t.Fatalf("SaveSkill: %v", err)
	}
	sk, err = s.ToggleSkill(ctx, sk.ID, false)
	if err != nil || sk.Enabled {
		t.Fatalf("ToggleSkill = (%+v, %v)", sk, err)
	}

	// Usage Ledger + Summary + Thread Usage.
	thr, _ := s.CreateThread(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "Nightly Thread"})
	_, err = s.RecordUsage(ctx, UsageRecord{
		ThreadID:   thr.ID,
		RunID:      "r1",
		ProjectID:  proj.ID,
		ProviderID: "claude",
		ModelID:    "claude-sonnet-4",
		Usage:      protocol.TokenUsage{InputTokens: 1000, OutputTokens: 500, EstimatedCostUSD: 0.015},
		RecordedAt: nowUTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("RecordUsage 1: %v", err)
	}
	_, err = s.RecordUsage(ctx, UsageRecord{
		ThreadID:   thr.ID,
		RunID:      "r2",
		ProjectID:  proj.ID,
		ProviderID: "codex",
		ModelID:    "gpt-5-codex",
		Usage:      protocol.TokenUsage{InputTokens: 2000, OutputTokens: 800, EstimatedCostUSD: 0.03},
		RecordedAt: nowUTC(),
	})
	if err != nil {
		t.Fatalf("RecordUsage 2: %v", err)
	}
	summary, err := s.GetUsageSummary(ctx, protocol.UsageSummaryParams{ProjectID: proj.ID})
	if err != nil {
		t.Fatalf("GetUsageSummary: %v", err)
	}
	if summary.TotalRuns != 2 || summary.TotalTokens != 4300 || len(summary.ByModel) != 2 || len(summary.ByProject) != 1 {
		t.Fatalf("unexpected usage summary: %+v", summary)
	}
	thrUsage, err := s.GetThreadUsage(ctx, thr.ID)
	if err != nil || thrUsage.Usage.TotalTokens != 4300 {
		t.Fatalf("GetThreadUsage = (%+v, %v)", thrUsage, err)
	}

	// Notifications.
	n1, _ := s.CreateNotification(ctx, protocol.NotificationItem{Kind: "turn_done", Title: "Turn finished", ThreadID: thr.ID})
	_, _ = s.CreateNotification(ctx, protocol.NotificationItem{Kind: "approval", Title: "Approval needed", ThreadID: thr.ID})
	notifList, err := s.ListNotifications(ctx, protocol.SettingsNotifListParams{})
	if err != nil || notifList.UnreadCount != 2 || len(notifList.Notifications) != 2 {
		t.Fatalf("ListNotifications = (%+v, %v)", notifList, err)
	}
	if err := s.MarkNotificationsRead(ctx, protocol.SettingsNotifMarkReadParams{ID: n1.ID}); err != nil {
		t.Fatalf("MarkNotificationsRead single: %v", err)
	}
	notifList, _ = s.ListNotifications(ctx, protocol.SettingsNotifListParams{UnreadOnly: true})
	if notifList.UnreadCount != 1 || len(notifList.Notifications) != 1 {
		t.Fatalf("expected 1 unread after single mark: %+v", notifList)
	}
	if err := s.MarkNotificationsRead(ctx, protocol.SettingsNotifMarkReadParams{All: true}); err != nil {
		t.Fatalf("MarkNotificationsRead all: %v", err)
	}
	notifList, _ = s.ListNotifications(ctx, protocol.SettingsNotifListParams{})
	if notifList.UnreadCount != 0 {
		t.Fatalf("expected 0 unread after mark all: %+v", notifList)
	}

	// Global Search across domains.
	searchRes, err := s.SearchGlobal(ctx, protocol.SearchGlobalParams{Query: "Nightly"})
	if err != nil {
		t.Fatalf("SearchGlobal: %v", err)
	}
	if len(searchRes.Threads) != 1 || len(searchRes.Automations) != 1 {
		t.Fatalf("unexpected SearchGlobal results: %+v", searchRes)
	}
}

func TestRunJournalSanitizesPathTraversal(t *testing.T) {
	j, err := NewRunJournal(t.TempDir(), JournalOptions{})
	if err != nil {
		t.Fatalf("NewRunJournal: %v", err)
	}
	defer j.Close()

	if _, _, err := j.Append("../escape", JournalEntry{Kind: JournalKindEvent}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for traversal threadID, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(j.Dir()), "escape.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("traversal file should not exist")
	}
}

func TestHostsRemoteTokensPairingAndSandboxes(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	// --- Hosts CRUD ---
	localHost, err := s.UpsertHost(ctx, protocol.Host{
		ID:           "host-local",
		Name:         "My MacBook",
		Kind:         protocol.HostKindLocal,
		Transport:    protocol.HostTransportLocal,
		Status:       protocol.HostStatusOnline,
		IsLocal:      true,
		Enabled:      true,
		Platform:     "darwin",
		Arch:         "arm64",
		Capabilities: []string{"multihost", "sandbox"},
	})
	if err != nil {
		t.Fatalf("UpsertHost local: %v", err)
	}
	if !localHost.IsLocal || localHost.Kind != protocol.HostKindLocal || len(localHost.Capabilities) != 2 {
		t.Fatalf("unexpected localHost: %+v", localHost)
	}

	sbHost, err := s.UpsertHost(ctx, protocol.Host{
		ID:          "host-boat-1",
		Name:        "Boat Dev VM",
		Kind:        protocol.HostKindSandbox,
		Transport:   protocol.HostTransportSandbox,
		Status:      protocol.HostStatusProvisioning,
		HTTPURL:     "https://bx1-27480.on.boat.dev",
		WSURL:       "wss://bx1-27480.on.boat.dev/ws",
		TLSRequired: true,
		TokenHeader: "X-Nova-Token",
		ExtraHeaders: map[string]string{
			"X-Proxy-Auth": "abc",
		},
		SSH: &protocol.HostSSHConfig{
			Target:          "user@ssh.boat.dev",
			Port:            2222,
			RemotePort:      27480,
			KeepRemoteAlive: true,
		},
		Sandbox: &protocol.HostSandboxMeta{
			ProviderID:     protocol.SandboxProviderBoat,
			SandboxID:      "bx_101",
			SandboxState:   "running",
			Size:           "default",
			AutoStopIdleMs: 1200000,
		},
		Enabled:  true,
		HasToken: true,
		Platform: "linux",
		Arch:     "amd64",
	})
	if err != nil {
		t.Fatalf("UpsertHost sandbox: %v", err)
	}
	if sbHost.Sandbox == nil || sbHost.Sandbox.SandboxID != "bx_101" || sbHost.SSH == nil || sbHost.SSH.Port != 2222 || sbHost.ExtraHeaders["X-Proxy-Auth"] != "abc" {
		t.Fatalf("unexpected sbHost: %+v", sbHost)
	}

	disabledHost, err := s.UpsertHost(ctx, protocol.Host{
		ID:        "host-disabled",
		Name:      "Disabled Box",
		Kind:      protocol.HostKindMachine,
		Transport: protocol.HostTransportSSH,
		Enabled:   false,
	})
	if err != nil {
		t.Fatalf("UpsertHost disabled: %v", err)
	}

	enabledHosts, err := s.ListHosts(ctx, false)
	if err != nil || len(enabledHosts) != 2 || !enabledHosts[0].IsLocal {
		t.Fatalf("ListHosts(false) = (%+v, %v), want 2 hosts with local first", enabledHosts, err)
	}
	allHosts, err := s.ListHosts(ctx, true)
	if err != nil || len(allHosts) != 3 {
		t.Fatalf("ListHosts(true) = (%d, %v), want 3", len(allHosts), err)
	}

	seen := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.UpdateHostStatus(ctx, sbHost.ID, protocol.HostStatusOnline, "", 42, &seen); err != nil {
		t.Fatalf("UpdateHostStatus: %v", err)
	}
	gotSB, err := s.GetHost(ctx, sbHost.ID)
	if err != nil || gotSB.Status != protocol.HostStatusOnline || gotSB.LatencyMs != 42 || gotSB.LastSeenAt == nil {
		t.Fatalf("GetHost after status update = (%+v, %v)", gotSB, err)
	}
	if err := s.DeleteHost(ctx, disabledHost.ID); err != nil {
		t.Fatalf("DeleteHost: %v", err)
	}
	if _, err := s.GetHost(ctx, disabledHost.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeleteHost, got %v", err)
	}

	// --- Remote Tokens CRUD ---
	tokRec, err := s.CreateRemoteToken(ctx, "Work MacBook", "super-secret-token-123", protocol.ScopeFull)
	if err != nil {
		t.Fatalf("CreateRemoteToken: %v", err)
	}
	if tokRec.Label != "Work MacBook" || tokRec.Scope != protocol.ScopeFull {
		t.Fatalf("unexpected RemoteTokenRecord: %+v", tokRec)
	}
	for range 2 {
		rec, ok, err := s.CheckRemoteToken(ctx, "super-secret-token-123")
		if err != nil || !ok || rec.ID != tokRec.ID || rec.LastUsedAt != nil {
			t.Fatalf("read-only login = (%+v, %v, %v)", rec, ok, err)
		}
	}
	validated, ok, err := s.ValidateRemoteToken(ctx, "super-secret-token-123")
	if err != nil || !ok || validated.ID != tokRec.ID || validated.LastUsedAt == nil {
		t.Fatalf("ValidateRemoteToken valid = (%+v, %v, %v)", validated, ok, err)
	}
	if _, badOK, err := s.ValidateRemoteToken(ctx, "wrong-token"); err != nil || badOK {
		t.Fatalf("ValidateRemoteToken wrong = (%v, %v), want (false, nil)", badOK, err)
	}
	if err := s.RevokeRemoteToken(ctx, tokRec.ID); err != nil {
		t.Fatalf("RevokeRemoteToken: %v", err)
	}
	if _, revokedOK, err := s.ValidateRemoteToken(ctx, "super-secret-token-123"); err != nil || revokedOK {
		t.Fatalf("ValidateRemoteToken after revoke = (%v, %v), want (false, nil)", revokedOK, err)
	}
	activeTokens, err := s.ListRemoteTokens(ctx, false)
	if err != nil || len(activeTokens) != 0 {
		t.Fatalf("ListRemoteTokens(false) = (%+v, %v), want 0", activeTokens, err)
	}
	allTokens, err := s.ListRemoteTokens(ctx, true)
	if err != nil || len(allTokens) != 1 || allTokens[0].RevokedAt == nil {
		t.Fatalf("ListRemoteTokens(true) = (%+v, %v), want 1 revoked", allTokens, err)
	}

	// --- Pairing Codes CRUD (single-use + expiry) ---
	pc, err := s.CreatePairingCode(ctx, protocol.HostPairCode{
		Code:      "nova-ab23-cd45",
		HostID:    "host-local",
		Label:     "Linux Box",
		HTTPURL:   "http://100.64.0.1:27480",
		ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
	})
	if err != nil || pc.Code != "NOVA-AB23-CD45" {
		t.Fatalf("CreatePairingCode = (%+v, %v)", pc, err)
	}
	redeemed, err := s.RedeemPairingCode(ctx, "nova-ab23-cd45")
	if err != nil || redeemed.RedeemedAt == nil {
		t.Fatalf("RedeemPairingCode first = (%+v, %v)", redeemed, err)
	}
	if _, err := s.RedeemPairingCode(ctx, "NOVA-AB23-CD45"); !errors.Is(err, ErrPairingCodeRedeemed) {
		t.Fatalf("second RedeemPairingCode err = %v, want ErrPairingCodeRedeemed", err)
	}
	if _, err := s.CreatePairingCode(ctx, protocol.HostPairCode{
		Code:      "NOVA-EXP1-EXP2",
		ExpiresAt: time.Now().UTC().Add(-1 * time.Minute),
	}); err != nil {
		t.Fatalf("CreatePairingCode expired: %v", err)
	}
	if _, err := s.RedeemPairingCode(ctx, "NOVA-EXP1-EXP2"); !errors.Is(err, ErrPairingCodeExpired) {
		t.Fatalf("expired RedeemPairingCode err = %v, want ErrPairingCodeExpired", err)
	}

	// ActivePairingStatus & RevokeActivePairingCodes
	baseNow := time.Now().UTC()
	if active, exp, err := s.ActivePairingStatus(ctx, baseNow); err != nil || active || exp != nil {
		t.Fatalf("ActivePairingStatus(none active) = (%v, %v, %v), want (false, nil, nil)", active, exp, err)
	}
	expSoon := baseNow.Add(5 * time.Minute).Truncate(time.Nanosecond)
	expLater := baseNow.Add(10 * time.Minute).Truncate(time.Nanosecond)
	if _, err := s.CreatePairingCode(ctx, protocol.HostPairCode{
		Code:      "NOVA-ACT1-ACT1",
		ExpiresAt: expSoon,
	}); err != nil {
		t.Fatalf("CreatePairingCode active 1: %v", err)
	}
	if _, err := s.CreatePairingCode(ctx, protocol.HostPairCode{
		Code:      "NOVA-ACT2-ACT2",
		ExpiresAt: expLater,
	}); err != nil {
		t.Fatalf("CreatePairingCode active 2: %v", err)
	}
	active, maxExp, err := s.ActivePairingStatus(ctx, baseNow)
	if err != nil || !active || maxExp == nil || !maxExp.Equal(expLater) {
		t.Fatalf("ActivePairingStatus(two active) = (%v, %v, %v), want (true, %v, nil)", active, maxExp, err, expLater)
	}
	// After max expiry, ActivePairingStatus returns inactive.
	if activeAfter, expAfter, err := s.ActivePairingStatus(ctx, expLater.Add(time.Second)); err != nil || activeAfter || expAfter != nil {
		t.Fatalf("ActivePairingStatus(after expiry) = (%v, %v, %v), want (false, nil, nil)", activeAfter, expAfter, err)
	}
	// RevokeActivePairingCodes marks both active codes redeemed and leaves expired untouched.
	revokedCount, err := s.RevokeActivePairingCodes(ctx, baseNow)
	if err != nil || revokedCount != 2 {
		t.Fatalf("RevokeActivePairingCodes = (%d, %v), want (2, nil)", revokedCount, err)
	}
	if active, exp, err := s.ActivePairingStatus(ctx, baseNow); err != nil || active || exp != nil {
		t.Fatalf("ActivePairingStatus(after revoke) = (%v, %v, %v), want (false, nil, nil)", active, exp, err)
	}
	if _, err := s.RedeemPairingCode(ctx, "NOVA-ACT1-ACT1"); !errors.Is(err, ErrPairingCodeRedeemed) {
		t.Fatalf("RedeemPairingCode after revoke err = %v, want ErrPairingCodeRedeemed", err)
	}
	if revokedAgain, err := s.RevokeActivePairingCodes(ctx, baseNow); err != nil || revokedAgain != 0 {
		t.Fatalf("second RevokeActivePairingCodes = (%d, %v), want (0, nil)", revokedAgain, err)
	}

	// --- Sandbox Instances CRUD ---
	sb1, err := s.UpsertSandbox(ctx, protocol.SandboxInstance{
		ID:         "bx_101",
		ProviderID: protocol.SandboxProviderBoat,
		HostID:     sbHost.ID,
		Name:       "boat-1",
		State:      "running",
		Size:       "default",
		Platform:   "linux",
		Arch:       "amd64",
		WorkDir:    "/home/user",
		Labels:     map[string]string{"nova.managed": "true"},
	})
	if err != nil || sb1.Labels["nova.managed"] != "true" {
		t.Fatalf("UpsertSandbox boat = (%+v, %v)", sb1, err)
	}
	if _, err := s.UpsertSandbox(ctx, protocol.SandboxInstance{
		ID:         "ctr_202",
		ProviderID: protocol.SandboxProviderDocker,
		Name:       "docker-1",
		State:      "stopped",
	}); err != nil {
		t.Fatalf("UpsertSandbox docker: %v", err)
	}
	// The error of a failed delete outlives a write that was read before it.
	for _, step := range []struct{ state, lastError, want string }{
		{"error", "setup failed", "setup failed"},
		{"running", DeleteFailedPrefix + "outage", DeleteFailedPrefix + "outage"},
		{"stopped", "", DeleteFailedPrefix + "outage"},
		{"running", DeleteFailedPrefix + "timeout", DeleteFailedPrefix + "timeout"},
		{"deleted", "", ""},
	} {
		sb1.State, sb1.LastError = step.state, step.lastError
		if got, err := s.UpsertSandbox(ctx, sb1); err != nil || got.LastError != step.want {
			t.Fatalf("UpsertSandbox %+v = (%q, %v)", step, got.LastError, err)
		}
	}
	boatList, err := s.ListSandboxes(ctx, protocol.SandboxProviderBoat)
	if err != nil || len(boatList) != 1 || boatList[0].ID != "bx_101" {
		t.Fatalf("ListSandboxes(boat) = (%+v, %v)", boatList, err)
	}
	allSB, err := s.ListSandboxes(ctx, "")
	if err != nil || len(allSB) != 2 {
		t.Fatalf("ListSandboxes('') = (%d, %v), want 2", len(allSB), err)
	}
	if err := s.DeleteSandbox(ctx, protocol.Host{Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "ctr_202"}}); err != nil {
		t.Fatalf("DeleteSandbox: %v", err)
	}
	if _, err := s.GetSandbox(ctx, "ctr_202"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeleteSandbox, got %v", err)
	}

	// --- host_id persistence & filtering on Projects, Worktrees, and Threads ---
	pLocal, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "LocalApp", RootPath: "/tmp/local-app"})
	if err != nil || pLocal.HostID != "" {
		t.Fatalf("CreateProject local = (%+v, %v)", pLocal, err)
	}
	pRemote, err := s.CreateProject(ctx, protocol.ProjectCreateParams{HostID: sbHost.ID, Name: "RemoteApp", RootPath: "/home/user/remote-app"})
	if err != nil || pRemote.HostID != sbHost.ID {
		t.Fatalf("CreateProject remote = (%+v, %v)", pRemote, err)
	}
	allProjs, err := s.ListProjects(ctx, false)
	if err != nil || len(allProjs) != 2 {
		t.Fatalf("ListProjects all = (%d, %v), want 2", len(allProjs), err)
	}
	remoteProjs, err := s.ListProjectsByHost(ctx, protocol.ProjectListParams{HostID: sbHost.ID})
	if err != nil || len(remoteProjs) != 1 || remoteProjs[0].ID != pRemote.ID {
		t.Fatalf("ListProjectsByHost(remote) = (%+v, %v)", remoteProjs, err)
	}
	localProjs, err := s.ListProjectsByHost(ctx, protocol.ProjectListParams{HostID: "local"})
	if err != nil || len(localProjs) != 1 || localProjs[0].ID != pLocal.ID {
		t.Fatalf("ListProjectsByHost(local) = (%+v, %v)", localProjs, err)
	}

	if _, err := s.UpsertWorktree(ctx, protocol.Worktree{HostID: sbHost.ID, ProjectID: pRemote.ID, Name: "wt-r", Path: "/home/user/wt-r", RepoPath: "/home/user/remote-app", Branch: "feat"}); err != nil {
		t.Fatalf("UpsertWorktree remote: %v", err)
	}
	if _, err := s.UpsertWorktree(ctx, protocol.Worktree{ProjectID: pLocal.ID, Name: "wt-l", Path: "/tmp/wt-l", RepoPath: "/tmp/local-app", Branch: "main"}); err != nil {
		t.Fatalf("UpsertWorktree local: %v", err)
	}
	remoteWTs, err := s.ListWorktrees(ctx, protocol.WorktreeListParams{HostID: sbHost.ID})
	if err != nil || len(remoteWTs) != 1 || remoteWTs[0].HostID != sbHost.ID {
		t.Fatalf("ListWorktrees(remote) = (%+v, %v)", remoteWTs, err)
	}

	tLocal, err := s.CreateThread(ctx, protocol.ThreadCreateParams{ProjectID: pLocal.ID, Title: "Local Thread"})
	if err != nil || tLocal.HostID != "" {
		t.Fatalf("CreateThread local = (%+v, %v)", tLocal, err)
	}
	tRemote, err := s.CreateThread(ctx, protocol.ThreadCreateParams{HostID: sbHost.ID, ProjectID: pRemote.ID, Title: "Remote Thread"})
	if err != nil || tRemote.HostID != sbHost.ID {
		t.Fatalf("CreateThread remote = (%+v, %v)", tRemote, err)
	}
	tFork, err := s.ForkThread(ctx, protocol.ThreadForkParams{ThreadID: tRemote.ID, Title: "Remote Fork"})
	if err != nil || tFork.HostID != sbHost.ID {
		t.Fatalf("ForkThread remote = (%+v, %v)", tFork, err)
	}
	remoteThreads, err := s.ListThreads(ctx, protocol.ThreadListParams{HostID: sbHost.ID})
	if err != nil || remoteThreads.Total != 2 || len(remoteThreads.Threads) != 2 {
		t.Fatalf("ListThreads(remote) = (%+v, %v)", remoteThreads, err)
	}
	localThreads, err := s.ListThreads(ctx, protocol.ThreadListParams{HostID: "local"})
	if err != nil || localThreads.Total != 1 || localThreads.Threads[0].ID != tLocal.ID {
		t.Fatalf("ListThreads(local) = (%+v, %v)", localThreads, err)
	}
	allThreads, err := s.ListThreads(ctx, protocol.ThreadListParams{})
	if err != nil || allThreads.Total != 3 {
		t.Fatalf("ListThreads(all) = (%d, %v), want 3", allThreads.Total, err)
	}
}

func TestCreateCloudRepoURLProjects(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	// Accepts Name + RepoURL with empty RootPath and stores RepoIdentity.
	p1, err := s.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:    "cloud-api",
		RepoURL: "https://github.com/org/cloud-api.git",
	})
	if err != nil {
		t.Fatalf("CreateProject cloud 1: %v", err)
	}
	if p1.RootPath != "" || p1.RepoIdentity != "https://github.com/org/cloud-api.git" {
		t.Fatalf("unexpected cloud project 1: %+v", p1)
	}

	// Second cloud-only project with empty RootPath must also succeed cleanly.
	p2, err := s.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:    "cloud-web",
		RepoURL: "git@github.com:org/cloud-web.git",
	})
	if err != nil {
		t.Fatalf("CreateProject cloud 2: %v", err)
	}
	if p2.RootPath != "" || p2.RepoIdentity != "git@github.com:org/cloud-web.git" {
		t.Fatalf("unexpected cloud project 2: %+v", p2)
	}

	got1, err := s.GetProject(ctx, p1.ID)
	if err != nil {
		t.Fatalf("GetProject cloud 1: %v", err)
	}
	if got1.RepoIdentity != "https://github.com/org/cloud-api.git" || got1.RootPath != "" {
		t.Fatalf("GetProject cloud 1 mismatch: %+v", got1)
	}

	// Empty rootPath lookup must not match cloud-only projects.
	if _, err := s.GetProjectByRootPath(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProjectByRootPath(\"\") = %v, want ErrNotFound", err)
	}

	// Missing both rootPath and repoUrl still returns ErrInvalidInput.
	if _, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "empty"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("CreateProject without rootPath or repoUrl = %v, want ErrInvalidInput", err)
	}

	// Non-empty rootPath uniqueness is still enforced.
	if _, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "local-a", RootPath: "/tmp/dup-root"}); err != nil {
		t.Fatalf("CreateProject local-a: %v", err)
	}
	if _, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "local-b", RootPath: "/tmp/dup-root"}); err == nil {
		t.Fatal("expected duplicate non-empty root_path to fail")
	}
}

func TestThreadLastErrorHydration(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	proj, err := s.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:     "Hydration Project",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	capTh, err := s.CreateCaptain(ctx, protocol.CaptainCreateParams{
		Title:      "Hydration Captain",
		ProjectID:  proj.ID,
		ProviderID: "claude",
		ModelID:    "claude-sonnet-4-6",
	})
	if err != nil {
		t.Fatalf("CreateCaptain: %v", err)
	}
	if capTh.LastError != "" {
		t.Fatalf("expected empty LastError on idle captain, got %q", capTh.LastError)
	}

	now := time.Now().UTC()
	r1, err := s.CreateRun(ctx, protocol.Run{
		ThreadID:   capTh.ID,
		Ordinal:    1,
		ProviderID: "claude",
		ModelID:    "claude-sonnet-4-6",
		Status:     protocol.RunStatusStarting,
		StartedAt:  now,
	})
	if err != nil {
		t.Fatalf("CreateRun 1: %v", err)
	}
	if err := s.UpdateRunStatus(ctx, r1.ID, protocol.RunStatusFailed, "", "first failure: missing API key", nil, &now); err != nil {
		t.Fatalf("UpdateRunStatus 1: %v", err)
	}
	if err := s.UpdateThreadRuntimeState(ctx, capTh.ID, protocol.ThreadStatusError, "", false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState error 1: %v", err)
	}

	got, err := s.GetThread(ctx, capTh.ID)
	if err != nil {
		t.Fatalf("GetThread error 1: %v", err)
	}
	if got.Status != protocol.ThreadStatusError || got.LastError != "first failure: missing API key" {
		t.Fatalf("expected hydrated LastError from run 1, got status=%q lastError=%q", got.Status, got.LastError)
	}

	// Second failed run overrides LastError with the latest failed run error.
	r2, err := s.CreateRun(ctx, protocol.Run{
		ThreadID:   capTh.ID,
		Ordinal:    2,
		ProviderID: "claude",
		ModelID:    "claude-sonnet-4-6",
		Status:     protocol.RunStatusStarting,
		StartedAt:  now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("CreateRun 2: %v", err)
	}
	later := now.Add(2 * time.Second)
	if err := s.UpdateRunStatus(ctx, r2.ID, protocol.RunStatusFailed, "", "second failure: quota exceeded", nil, &later); err != nil {
		t.Fatalf("UpdateRunStatus 2: %v", err)
	}

	// Verify GetThread, ListThreads, and ListCaptains all hydrate the latest failed error.
	got, err = s.GetThread(ctx, capTh.ID)
	if err != nil {
		t.Fatalf("GetThread error 2: %v", err)
	}
	if got.LastError != "second failure: quota exceeded" {
		t.Fatalf("expected latest failed run error on GetThread, got %q", got.LastError)
	}
	listed, err := s.ListThreads(ctx, protocol.ThreadListParams{Kind: protocol.ThreadKindCaptain})
	if err != nil || len(listed.Threads) != 1 || listed.Threads[0].LastError != "second failure: quota exceeded" {
		t.Fatalf("expected latest failed run error on ListThreads, got %+v err=%v", listed, err)
	}
	caps, err := s.ListCaptains(ctx)
	if err != nil || len(caps) != 1 || caps[0].LastError != "second failure: quota exceeded" {
		t.Fatalf("expected latest failed run error on ListCaptains, got %+v err=%v", caps, err)
	}

	// Returning thread to idle clears LastError even though historical failed runs remain in DB.
	if err := s.UpdateThreadRuntimeState(ctx, capTh.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState idle: %v", err)
	}
	gotIdle, err := s.GetThread(ctx, capTh.ID)
	if err != nil {
		t.Fatalf("GetThread idle: %v", err)
	}
	if gotIdle.Status != protocol.ThreadStatusIdle || gotIdle.LastError != "" {
		t.Fatalf("expected empty LastError when idle, got status=%q lastError=%q", gotIdle.Status, gotIdle.LastError)
	}
	capsIdle, err := s.ListCaptains(ctx)
	if err != nil || len(capsIdle) != 1 || capsIdle[0].LastError != "" {
		t.Fatalf("expected empty LastError on ListCaptains when idle, got %+v err=%v", capsIdle, err)
	}
}

func TestPairingCodeStoredHashedInSQLite(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	pc, err := s.CreatePairingCode(ctx, protocol.HostPairCode{
		Code:      "nova-h4sh-1234",
		HostID:    "host-local",
		Label:     "Hashed Box",
		HTTPURL:   "http://127.0.0.1:27480",
		ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreatePairingCode: %v", err)
	}
	if pc.Code != "NOVA-H4SH-1234" {
		t.Fatalf("CreatePairingCode returned code %q, want NOVA-H4SH-1234", pc.Code)
	}

	var storedCodes []string
	if err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		rows, err := w.Query(ctx, `SELECT code FROM pairing_codes`)
		if err != nil {
			return err
		}
		for _, r := range rows.Values {
			storedCodes = append(storedCodes, asString(r[0]))
		}
		return nil
	}); err != nil {
		t.Fatalf("query pairing_codes: %v", err)
	}
	if len(storedCodes) != 1 {
		t.Fatalf("expected 1 row in pairing_codes, got %d", len(storedCodes))
	}
	if !strings.HasPrefix(storedCodes[0], "sha256:") {
		t.Fatalf("expected hashed code with sha256: prefix, got %q", storedCodes[0])
	}
	if storedCodes[0] == pc.Code || storedCodes[0] == "nova-h4sh-1234" {
		t.Fatalf("pairing code stored in plaintext: %q", storedCodes[0])
	}

	redeemed, err := s.RedeemPairingCode(ctx, "nova-h4sh-1234")
	if err != nil || redeemed.RedeemedAt == nil {
		t.Fatalf("RedeemPairingCode(plaintext) = (%+v, %v), want redeemed", redeemed, err)
	}
	if _, err := s.RedeemPairingCode(ctx, "NOVA-H4SH-1234"); !errors.Is(err, ErrPairingCodeRedeemed) {
		t.Fatalf("re-redeem err = %v, want ErrPairingCodeRedeemed", err)
	}

	now := time.Now().UTC()
	if _, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO pairing_codes (code, host_id, label, http_url, ws_url, expires_at, redeemed_at, created_at)
			      VALUES (?, ?, ?, ?, ?, ?, NULL, ?)`,
			Args: []any{"NOVA-LEGC-0001", "host-local", "Legacy", "", "", timeToInt64(now.Add(5 * time.Minute)), timeToInt64(now)},
		},
	}); err != nil {
		t.Fatalf("insert legacy unhashed row: %v", err)
	}
	if legacy, err := s.RedeemPairingCode(ctx, "nova-legc-0001"); err != nil || legacy.RedeemedAt == nil {
		t.Fatalf("RedeemPairingCode(legacy unhashed) = (%+v, %v), want redeemed", legacy, err)
	}
	if _, err := s.RedeemPairingCode(ctx, "NOVA-LEGC-0001"); !errors.Is(err, ErrPairingCodeRedeemed) {
		t.Fatalf("re-redeem legacy err = %v, want ErrPairingCodeRedeemed", err)
	}
}

func TestUpdateRunStatusDoesNotClobberSupersedingRun(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Superseded Run"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	now := time.Now().UTC()
	runA, err := s.CreateRun(ctx, protocol.Run{
		ThreadID:   thr.ID,
		Ordinal:    1,
		ProviderID: "mock",
		ModelID:    "mock-fast",
		Status:     protocol.RunStatusRunning,
		StartedAt:  now,
	})
	if err != nil {
		t.Fatalf("CreateRun runA: %v", err)
	}
	runB, err := s.CreateRun(ctx, protocol.Run{
		ThreadID:   thr.ID,
		Ordinal:    2,
		ProviderID: "mock",
		ModelID:    "mock-fast",
		Status:     protocol.RunStatusRunning,
		StartedAt:  now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("CreateRun runB: %v", err)
	}
	if err := s.UpdateThreadRuntimeState(ctx, thr.ID, protocol.ThreadStatusWorking, runB.ID, false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState: %v", err)
	}

	completedAt := now.Add(2 * time.Second)
	if err := s.UpdateRunStatus(ctx, runA.ID, protocol.RunStatusCompleted, "", "", nil, &completedAt); err != nil {
		t.Fatalf("UpdateRunStatus(runA): %v", err)
	}
	if err := s.UpdateThreadRuntimeStateIfRun(ctx, thr.ID, runA.ID, protocol.ThreadStatusWaiting, "", true); err != nil {
		t.Fatalf("UpdateThreadRuntimeStateIfRun(runA): %v", err)
	}

	got, err := s.GetThread(ctx, thr.ID)
	if err != nil {
		t.Fatalf("GetThread after runA complete: %v", err)
	}
	if got.Status != protocol.ThreadStatusWorking || got.ActiveRunID != runB.ID || got.NeedsAttention {
		t.Fatalf("thread after superseded runA updates = (status=%q, activeRunID=%q, needsAttention=%v), want (status=%q, activeRunID=%q, needsAttention=false)",
			got.Status, got.ActiveRunID, got.NeedsAttention, protocol.ThreadStatusWorking, runB.ID)
	}

	completedAtB := now.Add(3 * time.Second)
	if err := s.UpdateRunStatus(ctx, runB.ID, protocol.RunStatusCompleted, "", "", nil, &completedAtB); err != nil {
		t.Fatalf("UpdateRunStatus(runB): %v", err)
	}
	if err := s.UpdateThreadRuntimeStateIfRun(ctx, thr.ID, runB.ID, protocol.ThreadStatusWaiting, "", true); err != nil {
		t.Fatalf("UpdateThreadRuntimeStateIfRun(runB waiting): %v", err)
	}
	got, err = s.GetThread(ctx, thr.ID)
	if err != nil {
		t.Fatalf("GetThread after runB waiting: %v", err)
	}
	if got.Status != protocol.ThreadStatusWaiting || got.ActiveRunID != "" || !got.NeedsAttention {
		t.Fatalf("thread after active runB waiting update = (status=%q, activeRunID=%q, needsAttention=%v), want (status=%q, activeRunID=\"\", needsAttention=true)",
			got.Status, got.ActiveRunID, got.NeedsAttention, protocol.ThreadStatusWaiting)
	}
	if err := s.UpdateThreadRuntimeStateIfRun(ctx, thr.ID, runB.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatalf("UpdateThreadRuntimeStateIfRun(runB idle): %v", err)
	}
	got, err = s.GetThread(ctx, thr.ID)
	if err != nil {
		t.Fatalf("GetThread after runB complete: %v", err)
	}
	if got.Status != protocol.ThreadStatusIdle || got.ActiveRunID != "" || got.NeedsAttention {
		t.Fatalf("thread after active runB updates = (status=%q, activeRunID=%q, needsAttention=%v), want (status=%q, activeRunID=\"\", needsAttention=false)",
			got.Status, got.ActiveRunID, got.NeedsAttention, protocol.ThreadStatusIdle)
	}
}

// A machine that is online gets what it could not be reached for. A thread
// whose send failed waits for the user, and the count of sends with it.
func TestWaitingMessagesFailAndWaitAgain(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	add := func(id, thread string) {
		t.Helper()
		if err := s.AddWaitingMessage(ctx, WaitingMessage{HostID: "h", Params: protocol.MessageSendParams{ThreadID: thread, CommandID: id}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, want string) {
		t.Helper()
		var got string
		for _, id := range []string{"a1", "a2", "b1"} {
			m, err := s.WaitingMessage(ctx, id)
			if err != nil || m == nil {
				t.Fatalf("%s: %s: %+v %v", when, id, m, err)
			}
			got += fmt.Sprintf("%s:%s:%d ", id, m.Shown.Error, m.Sends)
		}
		if strings.TrimSpace(got) != want {
			t.Errorf("%s: %s, want %s", when, got, want)
		}
	}
	do := func(_ []string, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	count := func() {
		t.Helper()
		if _, err := s.CountWaitingSend(ctx, "a1"); err != nil {
			t.Fatal(err)
		}
	}
	add("a1", "a")
	add("a2", "a")
	add("b1", "b")
	count()
	do(s.FailWaitingMessages(ctx, "h", "a", "send"))
	check("a send failed", "a1:send:1 a2:send:0 b1::0")
	do(s.FailWaitingMessages(ctx, "h", "", "wake"))
	check("not reached", "a1:send:1 a2:send:0 b1:wake:0")
	do(s.RetryWaitingMessages(ctx, "h", ""))
	check("online", "a1:send:1 a2:send:0 b1::0")
	do(s.RetryWaitingMessages(ctx, "h", "b"))
	check("retry of the other", "a1:send:1 a2:send:0 b1::0")
	do(s.RetryWaitingMessages(ctx, "h", "a"))
	check("retry", "a1::0 a2::0 b1::0")
	count()
	do(s.FailWaitingMessages(ctx, "h", "", "wake"))
	do(s.RetryWaitingMessages(ctx, "h", ""))
	check("not reached after a send, then online", "a1::1 a2::0 b1::0")
	do(s.FailWaitingMessages(ctx, "h", "a", "send"))
	add("a1", "a")
	check("sent again", "a1::0 a2::0 b1::0")
}

// Failures from before the upgrade were shown as Go errors.
func TestOldWaitingErrorsAreReplaced(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	raw := `Get "https://x.example/healthz?_token=s3cret": EOF`
	for _, m := range [][3]string{{"asleep", "h", raw}, {"deleted", "gone", raw}, {"waits", "h2", ""}} {
		if err := s.AddWaitingMessage(ctx, WaitingMessage{HostID: m[1], Params: protocol.MessageSendParams{ThreadID: m[0], CommandID: m[0]}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE waiting_messages SET error = ? WHERE id = ?`, Args: []any{m[2], m[0]}}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.KeepDeletedMachine(ctx, protocol.DeletedMachine{HostID: "gone", Name: "sbx-1", DeletedAt: time.Now()}, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TABLE access_choices`}, {SQL: `ALTER TABLE queued_messages DROP COLUMN edit_id`}, {SQL: `ALTER TABLE queued_messages DROP COLUMN edit_due`}, {SQL: `ALTER TABLE turn_items DROP COLUMN parent_item_id`}, {SQL: `ALTER TABLE turn_items DROP COLUMN thought_at`}, {SQL: `ALTER TABLE turn_items DROP COLUMN text_at`}, {SQL: `ALTER TABLE messages DROP COLUMN thoughts_json`}, {SQL: `ALTER TABLE turn_items DROP COLUMN input_json`}, {SQL: `DROP INDEX idx_runs_limit`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_login`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_resets_at`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_choice`}, {SQL: `ALTER TABLE runs DROP COLUMN instructions_told`}, {SQL: `ALTER TABLE runs DROP COLUMN continues`}, {SQL: `ALTER TABLE runtime_requests DROP COLUMN files_json`}, {SQL: `DROP TABLE thread_reads`}, {SQL: `ALTER TABLE threads DROP COLUMN answered_at`}, {SQL: `ALTER TABLE runs DROP COLUMN started_by`}, {SQL: `ALTER TABLE runs DROP COLUMN answer`}, {SQL: `ALTER TABLE queued_messages DROP COLUMN started_by`}, {SQL: `ALTER TABLE push_outbox DROP COLUMN started_by`}, {SQL: `ALTER TABLE remote_threads_replica DROP COLUMN active_run_id`}, {SQL: `ALTER TABLE threads DROP COLUMN access_before_plan`}, {SQL: `ALTER TABLE crew_links DROP COLUMN replaces`}, {SQL: `ALTER TABLE deleted_machines DROP COLUMN confirmed`}, {SQL: `ALTER TABLE runtime_requests DROP COLUMN raw_input`}, {SQL: `ALTER TABLE waiting_messages DROP COLUMN sends`}, {SQL: `ALTER TABLE waiting_messages DROP COLUMN send_failed`}, {SQL: `DROP TABLE github_issue_sync`}, {SQL: `DROP TABLE github_issue_links`}, {SQL: `DROP TABLE github_comment_links`}, {SQL: `DELETE FROM schema_migrations WHERE version >= 29`}}); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"asleep": "could not be reached", "deleted": "was deleted", "waits": ""} {
		m, err := s.WaitingMessage(ctx, id)
		if err != nil || m == nil || !strings.Contains(m.Shown.Error, want) || strings.Contains(m.Shown.Error, "s3cret") || (want == "") != (m.Shown.Error == "") {
			t.Errorf("%s: %+v %v", id, m, err)
		}
	}
	if threads, err := s.RetryWaitingMessages(ctx, "h", ""); err != nil || len(threads) != 1 {
		t.Errorf("once online, %q wait %v", threads, err)
	}
}

// Work of a thread that was still ending when the thread was deleted leaves
// nothing in the log. Only the news of that, or of another machine's copy, does.
func TestCommitRecordsNothingOfADeletedThread(t *testing.T) {
	remove := map[string]func(*Store, string) error{
		"one": func(s *Store, id string) error { return s.DeleteThread(context.Background(), id) },
		"bulk": func(s *Store, id string) error {
			n, err := s.BulkDeleteThreads(context.Background(), []string{id, id, "thr_unknown"})
			if err == nil && n != 1 {
				err = fmt.Errorf("deleted %d threads, want 1", n)
			}
			return err
		},
	}
	for name, remove := range remove {
		for _, host := range []string{"", "sandbox-1"} {
			t.Run(name+" "+host, func(t *testing.T) {
				ctx, s := context.Background(), openTestStore(t)
				const id = "thr_gone"
				create := func(id string) {
					t.Helper()
					if _, err := s.CreateThread(ctx, protocol.ThreadCreateParams{ID: id, Title: id, HostID: host}); err != nil {
						t.Fatal(err)
					}
				}
				create(id)
				create("thr_stays")
				commands := 0
				check := func(what string, ev EventInput, wantEvent, wantEffect bool) {
					t.Helper()
					commands++
					ev.EventType, ev.Payload = "hint", json.RawMessage(`{"late":true}`)
					cmd := fmt.Sprintf("cmd-%d", commands)
					res, err := s.EventSink().Commit(ctx, CommitRequest{CommandID: cmd, Events: []EventInput{ev},
						Effects: []EffectInput{{ThreadID: ev.ThreadID, Kind: "checkpoint.capture", Payload: json.RawMessage(`{"late":true}`)}}})
					if err != nil || len(res.Events) != 1 {
						t.Fatalf("%s: Commit = %+v, %v", what, res, err)
					}
					if got := res.Events[0].Seq != 0; got != wantEvent {
						t.Errorf("%s: event recorded: %v, want %v", what, got, wantEvent)
					}
					if got := len(res.EffectIDs) == 1; got != wantEffect {
						t.Errorf("%s: effect recorded: %v, want %v", what, got, wantEffect)
					}
					stored, err := s.EventSink().GetReceipt(ctx, cmd)
					if err != nil || stored == nil || stored.ResultSeq != res.Receipt.ResultSeq {
						t.Errorf("%s: receipt %+v, stored %+v, %v", what, res.Receipt, stored, err)
					}
				}
				check("before", EventInput{ThreadID: id}, true, true)
				if err := remove(s, id); err != nil {
					t.Fatal(err)
				}
				rows, err := s.ReadQuery(ctx, `SELECT (SELECT COUNT(*) FROM events WHERE thread_id=?1 AND payload_json<>'{}') + (SELECT COUNT(*) FROM effect_outbox WHERE thread_id=?1)`, id)
				if err != nil || asInt64(rows.Values[0][0]) != 0 {
					t.Errorf("left after the deletion: %+v, %v", rows, err)
				}
				check("late", EventInput{ThreadID: id}, false, false)
				check("late, with its host", EventInput{ThreadID: id, HostID: host}, false, false)
				check("the deletion", EventInput{ThreadID: id, HostID: host, OfDeletion: true}, true, false)
				check("another machine's copy", EventInput{ThreadID: id, HostID: "sandbox-2"}, true, false)
				check("another thread", EventInput{ThreadID: "thr_stays", HostID: host}, true, true)
				create(id)
				check("come back", EventInput{ThreadID: id, HostID: host}, true, true)
			})
		}
	}
}

// The managed subagents that go along are forgotten just so.
func TestDeletedSubagentsLeaveNoEvents(t *testing.T) {
	ctx, s := context.Background(), openTestStore(t)
	parent, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.CreateSubagentDraft(ctx, protocol.ThreadCreateParams{ParentThreadID: parent.ID, Title: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.BulkDeleteThreads(ctx, []string{parent.ID}); err != nil || n != 2 {
		t.Fatalf("BulkDeleteThreads = %d, %v", n, err)
	}
	res, err := s.EventSink().Commit(ctx, CommitRequest{ThreadID: child.ID, Events: []EventInput{{EventType: "hint"}}})
	if err != nil || res.Events[0].Seq != 0 {
		t.Errorf("Commit = %+v, %v", res, err)
	}
}

// A deletion in bulk takes those who belonged to its threads when it began. A
// subagent that a Captain has is not among them, also if that Captain goes too.
func TestBulkDeleteLeavesACaptainsSubagent(t *testing.T) {
	for _, captainFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("Captain first: %v", captainFirst), func(t *testing.T) {
			ctx, s := context.Background(), openTestStore(t)
			captain, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Captain", Kind: protocol.ThreadKindCaptain})
			if err != nil {
				t.Fatal(err)
			}
			parent, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Parent"})
			if err != nil {
				t.Fatal(err)
			}
			child, err := s.CreateSubagentDraft(ctx, protocol.ThreadCreateParams{ParentThreadID: parent.ID, Title: "Child"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET captain_id=? WHERE id=?`, Args: []any{captain.ID, child.ID}}}); err != nil {
				t.Fatal(err)
			}
			record := func() {
				t.Helper()
				res, err := s.EventSink().Commit(ctx, CommitRequest{ThreadID: child.ID, Events: []EventInput{{EventType: "hint", Payload: json.RawMessage(`{"of":"child"}`)}},
					Effects: []EffectInput{{ThreadID: child.ID, Kind: "checkpoint.capture", Payload: json.RawMessage(`{}`)}}})
				if err != nil || res.Events[0].Seq == 0 || len(res.EffectIDs) != 1 {
					t.Errorf("Commit = %+v, %v", res, err)
				}
			}
			record()
			ids := []string{captain.ID, parent.ID}
			if !captainFirst {
				slices.Reverse(ids)
			}
			if n, err := s.BulkDeleteThreads(ctx, ids); err != nil || n != 2 {
				t.Errorf("BulkDeleteThreads = %d, %v, want 2", n, err)
			}
			if _, err := s.GetThread(ctx, child.ID); err != nil {
				t.Errorf("the Captain's subagent went too: %v", err)
			}
			record()
			rows, err := s.ReadQuery(ctx, `SELECT (SELECT COUNT(*) FROM events WHERE thread_id=?1 AND payload_json<>'{}'), (SELECT COUNT(*) FROM effect_outbox WHERE thread_id=?1)`, child.ID)
			if err != nil || asInt64(rows.Values[0][0]) != 2 || asInt64(rows.Values[0][1]) != 2 {
				t.Errorf("events and effects of the subagent: %+v, %v, want 2 each", rows, err)
			}
		})
	}
}

func TestReceiptOfChange(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	for id, want := range map[string]int{"preset": 1, "missing": 0} {
		if _, err := s.WriteTx(ctx, []sqlite.Statement{
			{SQL: `INSERT OR IGNORE INTO settings (key, value_json, updated_at) VALUES ('preset', '1', 0)`},
			{SQL: `UPDATE settings SET value_json = '2' WHERE key = ?`, Args: []any{id}},
			ReceiptOfChange("cmd-"+id, "", "test", time.Now()),
		}); err != nil {
			t.Fatal(err)
		}
		rows, err := s.readQuery(ctx, `SELECT 1 FROM command_receipts WHERE command_id = ?`, "cmd-"+id)
		if err != nil || len(rows.Values) != want {
			t.Errorf("%s: %d receipts, %v, want %d", id, len(rows.Values), err, want)
		}
	}
}

// Only a run at work has a turn to end, and a turn in a folder of its own no checkpoint.
func TestRecoverActiveRunsEndsTheTurnThatWasCutOff(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		status protocol.RunStatus
		folder string // That its start has.
		ends   []string
	}{
		"starts":                  {protocol.RunStatusStarting, "", []string{"run_end"}},
		"works":                   {protocol.RunStatusRunning, "/work/tree", []string{"turn_end", "run_end"}},
		"works in one of its own": {protocol.RunStatusRunning, "", []string{"turn_end", "run_end"}},
		"waits":                   {protocol.RunStatusWaiting, "/work/tree", []string{"run_end"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", WorktreePath: "/work/tree"})
			if err != nil {
				t.Fatal(err)
			}
			run, err := s.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: 1, Status: tc.status})
			if err != nil {
				t.Fatal(err)
			}
			// The daemon died between the end of the reply and that of the turn.
			var reply string
			for i, text := range []string{"before a steer", "the last"} {
				at := time.Unix(int64(1000+i), 0)
				m, err := s.CreateMessage(ctx, protocol.Message{ThreadID: th.ID, RunID: run.ID, Role: protocol.RoleAssistant, Status: "complete", Text: text, CreatedAt: at, UpdatedAt: at})
				if err != nil {
					t.Fatal(err)
				}
				reply = m.ID
			}
			for id, folder := range map[string]string{"another run": "/before", run.ID: tc.folder} {
				start, _ := json.Marshal(map[string]string{"runId": id})
				res, err := s.EventSink().Commit(ctx, CommitRequest{ThreadID: th.ID, Effects: []EffectInput{{ThreadID: th.ID, Kind: EffectTurnStart, Payload: start}}})
				if err == nil && folder != "" {
					err = s.NoteTurnFolder(ctx, res.EffectIDs[0], folder)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			want := tc.folder
			if tc.status != protocol.RunStatusRunning {
				want = ""
			}
			asked := ""
			events, n, err := s.RecoverActiveRuns(ctx, "crash", func(_ protocol.Run, folder string) *EffectInput {
				asked = folder
				return nil
			})
			var ends []string
			for _, ev := range events {
				var d protocol.DeltaEvent
				if err := json.Unmarshal(ev.Payload, &d); err != nil {
					t.Fatal(err)
				}
				ends = append(ends, string(d.Kind))
				if d.TurnEnd != nil && d.TurnEnd.MessageID != reply {
					t.Errorf("the turn ended on message %q, want %q", d.TurnEnd.MessageID, reply)
				}
			}
			if err != nil || n != 1 || !slices.Equal(ends, tc.ends) || asked != want {
				t.Errorf("%d runs, ends %v, a checkpoint of %q, %v", n, ends, asked, err)
			}
		})
	}
}
