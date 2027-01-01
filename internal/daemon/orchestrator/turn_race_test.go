package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// slowStartAdapter is a mock agent whose process takes until it is let go to
// start.
type slowStartAdapter struct {
	*provider.MockAdapter
	starting chan struct{}
	letGo    chan struct{}
	fail     error // Of the first start.
}

func (a *slowStartAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	a.starting <- struct{}{}
	<-a.letGo
	if err := a.fail; err != nil {
		a.fail = nil
		return nil, err
	}
	return a.MockAdapter.StartSession(ctx, req, ctrl)
}

func newRaceEngine(t *testing.T, adapter provider.ProviderAdapter) (*Engine, *store.Store, protocol.Thread) {
	t.Helper()
	st := openTestStore(t)
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(adapter), EffectPollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	eng.StartEffectWorkers(context.Background())
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	th, err := st.CreateThread(context.Background(), protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	return eng, st, th
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func runStatuses(st *store.Store, threadID string) (out []protocol.RunStatus) {
	runs, _ := st.ListRuns(context.Background(), threadID)
	for _, r := range runs {
		out = append(out, r.Status)
	}
	return out
}

// A stop while the agent's process still starts must hold.
func TestStopWhileTheSessionStarts(t *testing.T) {
	t.Run("starts", func(t *testing.T) { testStopWhileTheSessionStarts(t, nil) })
	t.Run("fails", func(t *testing.T) { testStopWhileTheSessionStarts(t, errors.New("no agent")) })
}

func testStopWhileTheSessionStarts(t *testing.T, fail error) {
	ctx := context.Background()
	mock := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"worked on it"}})
	adapter := &slowStartAdapter{mock, make(chan struct{}, 4), make(chan struct{}), fail}
	eng, st, th := newRaceEngine(t, adapter)
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "stopped"}); err != nil {
		t.Fatal(err)
	}
	<-adapter.starting
	if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	close(adapter.letGo)
	waitUntil(t, 5*time.Second, func() bool {
		s := runStatuses(st, th.ID)
		return s[0] != protocol.RunStatusStarting && s[0] != protocol.RunStatusRunning
	}, "the stopped run never ended")
	if s := runStatuses(st, th.ID); s[0] != protocol.RunStatusInterrupted {
		t.Fatalf("the agent worked on a message that was stopped: run is %s", s[0])
	}
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "next"}, 2)
}

// idleSession runs one turn and returns the session once it is done with it.
func idleSession(t *testing.T, eng *Engine, st *store.Store, th protocol.Thread) *activeSession {
	t.Helper()
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "one"}, 1)
	eng.sessionsMu.Lock()
	as := eng.sessions[th.ID]
	eng.sessionsMu.Unlock()
	waitUntil(t, 5*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.activeRunID == "" && !as.settling
	}, "the session is still busy")
	return as
}

// The late half of a stop must leave alone the run of a message sent after it
// whose turn has yet to reach the session.
func TestLateStopKeepsTheNextMessage(t *testing.T) {
	ctx := context.Background()
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"ok"}}))
	idleSession(t, eng, st, th)
	epoch := eng.bumpThreadStopEpoch(th.ID)
	if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, "new-run", false); err != nil {
		t.Fatal(err)
	}
	eng.stopLateSession(ctx, turnInterruptEffectPayload{ThreadID: th.ID, StopEpoch: epoch})
	if got, err := st.GetThread(ctx, th.ID); err != nil || got.ActiveRunID != "new-run" {
		t.Fatalf("the stop took the next message's run away: %q, %v", got.ActiveRunID, err)
	}
}

// stopSlowly stops a turn that ends only a moment after StopThread returns.
func stopSlowly(t *testing.T, eng *Engine, st *store.Store, th protocol.Thread, as *activeSession, beforeStop func()) {
	t.Helper()
	settling := func(v bool) {
		as.mu.Lock()
		as.settling = v
		as.mu.Unlock()
	}
	settling(true)
	if err := st.UpdateThreadRuntimeState(context.Background(), th.ID, protocol.ThreadStatusWorking, "stopped-run", false); err != nil {
		t.Fatal(err)
	}
	beforeStop()
	if err := eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { settling(false) })
}

// A message sent while a stopped turn still ends gets a turn of its own.
func TestMessageWhileAStoppedTurnEnds(t *testing.T) {
	for _, delivery := range []string{"auto", "queue"} {
		t.Run(delivery, func(t *testing.T) {
			eng, st, th := newRaceEngine(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"ok"}}))
			stopSlowly(t, eng, st, th, idleSession(t, eng, st, th), func() {})
			runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "two", Delivery: delivery}, 2)
		})
	}
	// The follow-up is the session's turn before the thread's row says so.
	t.Run("follow-up begins", func(t *testing.T) {
		eng, st, th := newRaceEngine(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"ok"}}))
		as := idleSession(t, eng, st, th)
		eng.noteStoppedRun(th.ID, "stopped-run")
		run := func(id string) {
			as.mu.Lock()
			as.activeRunID = id
			as.mu.Unlock()
		}
		run("stopped-run")
		stopped := as.ctrl.StopCh()
		go func() {
			<-stopped
			run("")
		}()
		runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "two", Delivery: "queue"}, 2)
	})
	t.Run("follow-up", func(t *testing.T) {
		eng, st, th := newRaceEngine(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"ok"}}))
		as := idleSession(t, eng, st, th)
		eng.noteStoppedRun(th.ID, "stopped-run")
		as.mu.Lock()
		as.followUp = &followUpTurn{runID: "stopped-run", steerID: "steer"}
		as.mu.Unlock()
		runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "two", Delivery: "queue"}, 2)
	})
}

// A stopped turn that was to try again in another session leaves the one of
// the message after it alone.
func TestStoppedRetryKeepsTheNextTurn(t *testing.T) {
	ctx := context.Background()
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true}))
	old, err := st.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: 1, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	eng.noteStoppedRun(th.ID, old.ID)
	res, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "next"})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		return eng.activeRun(th.ID) == res.Run.ID && runStatuses(st, th.ID)[1] == protocol.RunStatusRunning
	}, "the next turn did not begin")
	as := eng.liveSession(th.ID)
	retry := turnStartEffectPayload{ThreadID: th.ID, RunID: old.ID, Text: "old", ProviderID: provider.MockDriverID, ModelID: "mock-fast", RunOrdinal: 1}
	eng.retryTurnWithSession(nil, resumeRetryState{payload: retry, turnID: "turn"}, sessionAttempt{fresh: true})
	if eng.liveSession(th.ID) != as || eng.activeRun(th.ID) != res.Run.ID {
		t.Fatal("the stopped turn took the next one's session")
	}
	if s := runStatuses(st, th.ID); s[0] != protocol.RunStatusInterrupted || s[1] != protocol.RunStatusRunning {
		t.Fatalf("runs are %v", s)
	}
}

// A stop in the moment in which a turn moves from a session that couldn't
// resume to another one.
func TestStopWhileATurnMovesToAnotherSession(t *testing.T) {
	for _, onOld := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop reached the old session %v", onOld), func(t *testing.T) { testStopWhileATurnMoves(t, onOld) })
	}
}

func testStopWhileATurnMoves(t *testing.T, onOld bool) {
	ctx := context.Background()
	adapter := &resumeTestAdapter{}
	eng, st, th := newRaceEngine(t, adapter)
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "one"}, 1)
	if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return !eng.hasLiveSession(th.ID) }, "session still there")

	run, err := st.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: 2, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, run.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	if onOld { // Then it left the thread's run to that session.
		if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, run.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	eng.retryTurnWithSession(nil, resumeRetryState{
		payload: turnStartEffectPayload{ThreadID: th.ID, RunID: run.ID, Text: "two", ProviderID: provider.MockDriverID, ModelID: "mock-fast", RunOrdinal: 2},
		turnID:  "turn",
	}, sessionAttempt{})
	time.Sleep(50 * time.Millisecond)
	if s := runStatuses(st, th.ID); s[1] != protocol.RunStatusInterrupted {
		t.Fatalf("the stopped turn went on in another session: run is %s", s[1])
	}
	if got, _ := st.GetThread(ctx, th.ID); got.ActiveRunID != "" || got.Status != protocol.ThreadStatusIdle {
		t.Fatalf("the thread is still %s with run %q", got.Status, got.ActiveRunID)
	}
}

// The second half of a stop comes from a queue. What was sent meanwhile isn't
// its business.
func TestMessageRightAfterAStopKeepsItsRun(t *testing.T) {
	ctx := context.Background()
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter())
	epoch := eng.bumpThreadStopEpoch(th.ID) // the stop is done
	if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, "new-run", false); err != nil {
		t.Fatal(err)
	}
	if err := eng.executeEffect(ctx, store.OutboxEffect{Kind: EffectProviderTurnInterrupt, Payload: mustJSON(t, turnInterruptEffectPayload{ThreadID: th.ID, Teardown: true, StopEpoch: epoch})}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetThread(ctx, th.ID); got.ActiveRunID != "new-run" || got.Status != protocol.ThreadStatusWorking {
		t.Fatalf("the late stop took the new run away: %s, run %q", got.Status, got.ActiveRunID)
	}
}

func TestRunThatIsOverStaysOver(t *testing.T) {
	ctx := context.Background()
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"done"}}))
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}, 1)
	runs, _ := st.ListRuns(ctx, th.ID)
	if err := st.UpdateRunStatus(ctx, runs[0].ID, protocol.RunStatusRunning, "late-name", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetRun(ctx, runs[0].ID); got.Status != protocol.RunStatusCompleted || got.CompletedAt == nil || got.ProviderSessionID != "late-name" {
		t.Fatalf("after its session said that it started: %+v", got)
	}
}

// An idle thread must never have the cache's end of the turn before.
func TestTurnTimesAreStoredBeforeTheThreadIsIdle(t *testing.T) {
	ctx := context.Background()
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"done"}, StepDelay: 30 * time.Millisecond}))
	old := time.Now().Add(time.Minute).UTC()
	if err := st.UpdateThreadCacheExpires(ctx, th.ID, &old); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	bad := make(chan struct{}, 1)
	go func() {
		started := false
		for {
			select {
			case <-stop:
				return
			default:
			}
			got, err := st.GetThread(ctx, th.ID)
			if err != nil {
				continue
			}
			started = started || got.Status == protocol.ThreadStatusWorking
			if started && got.Status == protocol.ThreadStatusIdle && got.CacheExpires != nil {
				select {
				case bad <- struct{}{}:
				default:
				}
			}
		}
	}()
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}, 1)
	close(stop)
	select {
	case <-bad:
		t.Fatal("the thread was idle with the times of the turn before")
	default:
	}
}

// The stop comes between the end of a turn and the taking of the next message.
func TestStopKeepsTheQueueFromStarting(t *testing.T) {
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter())
	ctx := t.Context()
	if _, err := st.EnqueueMessage(ctx, protocol.QueuedMessage{ID: "q1", ThreadID: th.ID, Text: "next"}); err != nil {
		t.Fatal(err)
	}
	before := eng.threadStopEpoch(th.ID)
	if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	drained := make(chan bool, 1)
	eng.drainNextQueued(th.ID, "", "", before, false, func(d bool) { drained <- d })
	if <-drained {
		t.Fatal("the next message started after the stop")
	}
}

// The turn that was to be replaced goes on, with the rights it has.
func TestFailedReplacementKeepsTheTurnsMode(t *testing.T) {
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true}))
	ctx := t.Context()
	full := protocol.PermissionFullAccess
	if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "one", PermissionMode: protocol.PermissionFullAccess}); err != nil {
		t.Fatal(err)
	}
	th, _ = st.GetThread(ctx, th.ID)
	gone, cancel := context.WithCancel(ctx)
	cancel()
	unlock := eng.threadLocks.Lock(th.ID)
	_, err := eng.startTurnLocked(gone, "", th, protocol.MessageSendParams{ThreadID: th.ID, Text: "two"}, provider.MockDriverID, "mock-fast", "", "", protocol.PermissionPlan, nil)
	unlock()
	if err == nil {
		t.Fatal("the replacement started")
	}
	if begun, _ := eng.LivePermissionModes(th); begun != protocol.PermissionFullAccess {
		t.Fatalf("the turn is taken for %q", begun)
	}
}

// A rollback that got in first must finish before deletion checks its copies.
func TestDeletionWaitsForRollback(t *testing.T) {
	eng, st, th := newRaceEngine(t, provider.NewMockAdapter())
	ctx := t.Context()
	cp, err := st.CreateCheckpoint(ctx, protocol.Checkpoint{ThreadID: th.ID, TreeSHA: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	back := protocol.ThreadRollbackParams{ThreadID: th.ID, CheckpointID: cp.ID}
	refused := errors.New("not agreed")
	done := make(chan error, 1)
	eng.SetOnHint(func(h protocol.HintEvent) {
		if h.Table != protocol.TableCheckpoints || h.Op != protocol.HintDelete {
			return
		}
		// The rollback still holds the thread lock and has yet to record its receipt.
		go func() {
			done <- eng.DeleteThreadRecord(ctx, th.ID, func() error {
				if rec, err := st.EventSink().GetReceipt(ctx, "back"); err != nil || rec == nil {
					t.Errorf("deletion started cleanup before rollback finished: %v", err)
				}
				return refused
			})
		}()
		waitUntil(t, 5*time.Second, func() bool {
			return eng.threadLocks.Waiting(th.ID) > 0 || len(done) > 0
		}, "deletion did not start")
	})
	if _, err := eng.RollbackThread(ctx, "back", back); err != nil {
		t.Fatal(err)
	}
	eng.SetOnHint(func(protocol.HintEvent) {})
	select {
	case err := <-done:
		if !errors.Is(err, refused) {
			t.Fatalf("deletion returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deletion never finished")
	}
	if _, err := eng.RollbackThread(ctx, "again", back); err != nil {
		t.Fatalf("rollback after refused deletion: %v", err)
	}
}

// A deletion that nobody waits for any more ends, though a thread is busy, and
// one that is refused leaves the threads as they were.
func TestHoldForDeletionGivesUpWhole(t *testing.T) {
	eng, _, th := newRaceEngine(t, provider.NewMockAdapter())
	held := func(id string) bool { _, ok := eng.deleting.Load(id); return ok }
	unlock := eng.threadLocks.Lock(th.ID)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, _, err := eng.HoldForDeletion(ctx, "other", th.ID)
		done <- err
	}()
	waitUntil(t, 5*time.Second, func() bool { return eng.threadLocks.Waiting(th.ID) > 0 }, "it doesn't wait")
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || held("other") || held(th.ID) {
			t.Errorf("ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("it still waits after the request ended")
	}
	unlock()

	_, release, err := eng.HoldForDeletion(t.Context(), th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.HoldForDeletion(t.Context(), "other", th.ID); err == nil || held("other") || !held(th.ID) {
		t.Errorf("a second deletion: %v", err)
	}
	release()
	if held(th.ID) {
		t.Error("still held")
	}
}
