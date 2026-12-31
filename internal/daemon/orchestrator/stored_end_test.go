package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	turnEndInsert = `INSERT ON events WHEN NEW.payload_json LIKE '%"kind":"turn_end"%'`
	runEndInsert  = `INSERT ON events WHEN NEW.payload_json LIKE '%"kind":"run_end"%'`
)

// The live end and the one an app can replay must agree. Even a run-end
// hook that doesn't read the event log has to wait for the write.
func checkStoredEnd(t *testing.T, eng *Engine, as *activeSession, runID, before string, finish func(), want protocol.RunStatus, wantLive string) {
	t.Helper()
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: as.threadID})
	defer sub.Close()
	r := &lastTextRig{sub: sub}
	hook := make(chan protocol.RunStatus, 2)
	eng.AddOnThreadRunEnd(func(_, id string, status protocol.RunStatus, _ string) {
		if id == runID {
			hook <- status
		}
	})
	free := sync.OnceFunc(failStatement(t, eng.store, before))
	defer free()
	go finish()
	waitUntil(t, 3*time.Second, func() bool {
		return eng.retryingEnd(as.threadID) || len(hook) > 0
	}, "the turn didn't try to end")
	if got := r.heard(); got != "" || len(hook) != 0 {
		t.Errorf("before the write succeeded an app heard %q and %d hooks ran", got, len(hook))
	}
	// This is what crash recovery would see while the transaction fails.
	beforeRun, err := eng.store.GetRun(t.Context(), runID)
	if err != nil || beforeRun.CompletedAt != nil || beforeRun.Status != protocol.RunStatusStarting && beforeRun.Status != protocol.RunStatusRunning && beforeRun.Status != protocol.RunStatusWaiting {
		t.Errorf("run already ended without its event: %s, %v", beforeRun.Status, err)
	}
	free()
	select {
	case got := <-hook:
		if got != want {
			t.Errorf("hook reported %s, want %s", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run never finished")
	}
	if got := r.heard(); got != wantLive || len(hook) != 0 {
		t.Errorf("after recovery an app heard %q, want %q, with %d extra hooks", got, wantLive, len(hook))
	}
	run, err := eng.store.GetRun(t.Context(), runID)
	if err != nil || run.Status != want {
		t.Errorf("stored run status %s, want %s: %v", run.Status, want, err)
	}
	events, _, err := eng.store.EventSink().ListEventsAfter(t.Context(), as.threadID, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ends []string
	for _, event := range events {
		ev, _ := StoredEventToRealtime(event)
		if d := ev.Delta; d != nil && d.RunID == runID && (d.TurnEnd != nil || d.RunEnd != nil) {
			ends = append(ends, string(d.Kind))
			if d.RunEnd != nil && d.RunEnd.Status != want {
				t.Errorf("replay says %s, want %s", d.RunEnd.Status, want)
			}
		}
	}
	if got := strings.Join(ends, ", "); got != "turn_end, run_end" {
		t.Errorf("the event log has %q", got)
	}
}

func TestTurnEndEventIsRetried(t *testing.T) {
	r := newLastTextRig(t)
	r.say("done")
	as := sessionFor(t, r.eng, r.th.ID)
	runID, _ := activeSessionState(r.eng, r.th.ID)
	checkStoredEnd(t, r.eng, as, runID, turnEndInsert, func() {
		r.sess.Emit(turnEndEvent(nil))
	}, protocol.RunStatusCompleted, "turn_end, run_end")
}

func TestBackgroundEndWaitsForStorage(t *testing.T) {
	for _, before := range []string{"UPDATE ON " + runEnds, runEndInsert} {
		t.Run(before, func(t *testing.T) {
			r := newLastTextRig(t)
			as := sessionFor(t, r.eng, r.th.ID)
			runID, _ := activeSessionState(r.eng, r.th.ID)
			r.eng.backgroundWorkChanged(as, []provider.BackgroundWork{{Started: time.Now()}})
			r.eng.handleProviderEvent(t.Context(), as, turnEndEvent(nil))
			checkStoredEnd(t, r.eng, as, runID, before, func() {
				as.mu.Lock()
				defer as.mu.Unlock()
				as.work, as.wakeBy = nil, time.Time{}
				r.eng.timeWaitLocked(as, as.waiting)
			}, protocol.RunStatusCompleted, "run_end")
		})
	}
}

func TestFollowUpEndWaitsForStorage(t *testing.T) {
	for _, before := range []string{"UPDATE ON runs WHEN NEW.status = 'interrupted'", runEndInsert} {
		t.Run(before, func(t *testing.T) {
			ctx, eng, as, _, runID := startUnackedSteerThread(t)
			eng.followUpWindow = time.Minute
			eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
			as.mu.Lock()
			fu := as.followUp
			as.mu.Unlock()
			if before == runEndInsert {
				checkStoredEnd(t, eng, as, runID, before, func() { eng.expireFollowUp(as, fu) }, protocol.RunStatusCompleted, "run_end")
				return
			}
			as.mu.Lock()
			fu.started, as.stop = true, stopTurn
			as.mu.Unlock()
			checkStoredEnd(t, eng, as, runID, before, func() { eng.finishFollowUp(as, false) }, protocol.RunStatusInterrupted, "run_end")
		})
	}
}

func TestForkWaitsForStoredText(t *testing.T) {
	for _, when := range []string{"streaming", "ended", "session gone"} {
		t.Run(when, func(t *testing.T) {
			r := newLastTextRig(t)
			r.say("Start.")
			waitUntil(t, 3*time.Second, func() bool { text, _ := r.chat(); return text == "Start.|" }, "the first text wasn't stored")
			free := sync.OnceFunc(failWrites(t, r.st, allTexts))
			defer free()
			r.say(" End.")
			switch when {
			case "ended":
				r.end()
				waitUntil(t, 3*time.Second, func() bool { return r.eng.endUnstored(r.th.ID) }, "the turn wasn't held")
			case "session gone":
				defer r.sess.Close()
				r.eng.removeSession(t.Context(), sessionFor(t, r.eng, r.th.ID))
			}
			fork := func() (protocol.Thread, error) {
				return r.eng.ForkThread(t.Context(), "fork", protocol.ThreadForkParams{ThreadID: r.th.ID})
			}
			if _, err := fork(); !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), "isn't saved yet") {
				t.Errorf("fork with missing text: %v", err)
			}
			free()
			if when != "ended" {
				r.end()
			}
			waitUntil(t, 5*time.Second, func() bool {
				_, status := r.chat()
				return status == protocol.RunStatusCompleted && !r.eng.endUnstored(r.th.ID)
			}, "the run didn't end")
			copy, err := fork()
			if err != nil {
				t.Fatal(err)
			}
			msgs, err := r.st.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: copy.ID, Limit: 50})
			if err != nil || len(msgs.Messages) != 2 || msgs.Messages[1].Text != "Start. End." {
				t.Errorf("the fork has %s, %v", describeMessages(msgs.Messages), err)
			}
		})
	}
}

func checkpointTurn(t *testing.T) (*lastTextRig, protocol.Checkpoint) {
	t.Helper()
	r := newLastTextRig(t)
	ctx := t.Context()
	dir := t.TempDir()
	runner := git.NewRunner()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.email=test@example.com", "-c", "user.name=Test", "commit", "-q", "--allow-empty", "-m", "base"}} {
		if _, err := runner.RunText(ctx, dir, git.PriorityInteractive, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	r.eng.snapshots = git.NewSnapshotManager(runner, t.TempDir())
	as := sessionFor(t, r.eng, r.th.ID)
	as.cwd, as.folder = dir, dir
	cp, err := r.st.CreateCheckpoint(ctx, protocol.Checkpoint{ThreadID: r.th.ID, TurnIndex: 0, TreeSHA: "base"})
	if err != nil {
		t.Fatal(err)
	}
	return r, cp
}

// A failed insert leaves the capture queued. It mustn't put the checkpoint
// back after rollback has removed everything past the previous turn.
func TestRollbackWaitsForCheckpoint(t *testing.T) {
	ctx := t.Context()
	r, cp := checkpointTurn(t)
	free := sync.OnceFunc(failStatement(t, r.st, "INSERT ON checkpoints"))
	defer free()
	r.end()
	capture := func(status store.OutboxStatus) bool {
		effects, err := r.st.EventSink().ListOutboxEffects(ctx, r.th.ID, status)
		if err != nil {
			t.Fatal(err)
		}
		for _, ef := range effects {
			if ef.Kind == EffectCheckpointCapture && ef.Attempts > 0 {
				return true
			}
		}
		return false
	}
	waitUntil(t, 5*time.Second, func() bool { return capture(store.OutboxStatusPending) }, "no failed checkpoint to retry")
	rollback := func() error {
		_, err := r.eng.RollbackThread(ctx, "", protocol.ThreadRollbackParams{ThreadID: r.th.ID, CheckpointID: cp.ID})
		return err
	}
	var rpcErr *protocol.RPCError
	if preview, err := r.eng.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: r.th.ID}); !errors.As(err, &rpcErr) || !rpcErr.Retryable || preview.CheckpointID != "" {
		t.Errorf("offered an older checkpoint during capture: %q, %v", preview.CheckpointID, err)
	}
	err := rollback()
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodePrecondition || !strings.Contains(err.Error(), "isn't saved yet") {
		t.Errorf("rollback with a checkpoint pending: %v", err)
	}
	free()
	waitUntil(t, 5*time.Second, func() bool { return capture(store.OutboxStatusCompleted) }, "the checkpoint wasn't saved")
	if err != nil {
		if err := rollback(); err != nil {
			t.Fatal(err)
		}
	}
	cps, err := r.st.ListCheckpoints(ctx, r.th.ID)
	if err != nil || len(cps) != 1 || cps[0].ID != cp.ID {
		t.Errorf("after rollback: %+v, %v", cps, err)
	}
}

// The session drops its active run before attempting the last write. Input
// arriving then can't steer into that turn, even on the very first attempt.
func TestInputWaitsForFirstEndWrite(t *testing.T) {
	r := newLastTextRig(t)
	as := sessionFor(t, r.eng, r.th.ID)
	free := sync.OnceFunc(failWrites(t, r.st, finalTexts))
	defer free()
	holdTextWrite(t, r.eng, as, r.end, func() {
		sent, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "next"})
		if err != nil || sent.Queued == nil {
			t.Errorf("input didn't wait for the first write: %+v, %v", sent, err)
		}
	})
	waitUntil(t, 5*time.Second, func() bool { return r.eng.endUnstored(r.th.ID) }, "the database didn't refuse the write")
	free()
	waitUntil(t, 5*time.Second, func() bool {
		runs, err := r.st.ListRuns(t.Context(), r.th.ID)
		return err == nil && len(runs) == 2
	}, "the next turn didn't start after recovery")
}

// Fail the very last insert. Neither the run and thread projections nor
// the events in front of it may survive without the checkpoint request.
func TestTurnAndCheckpointCommitTogether(t *testing.T) {
	r := newLastTextRig(t)
	ctx := t.Context()
	as := sessionFor(t, r.eng, r.th.ID)
	id, _ := activeSessionState(r.eng, r.th.ID)
	r.eng.snapshots = git.NewSnapshotManager(git.NewRunner(), t.TempDir())
	as.cwd, as.folder = t.TempDir(), ""
	free := sync.OnceFunc(failStatement(t, r.st, "INSERT ON effect_outbox WHEN NEW.kind = 'checkpoint.capture'"))
	defer free()
	r.end()
	waitUntil(t, 3*time.Second, func() bool { return r.eng.retryingEnd(r.th.ID) }, "didn't attempt the checkpoint write")
	th, err := r.st.GetThread(ctx, r.th.ID)
	if err != nil || th.ActiveRunID != id || th.Status != protocol.ThreadStatusWorking || th.LastTurnEndedAt != nil {
		t.Errorf("thread before commit: active %q, status %q, %v", th.ActiveRunID, th.Status, err)
	}
	if run, err := r.st.GetRun(ctx, id); err != nil || run.Status != protocol.RunStatusRunning || run.CompletedAt != nil {
		t.Errorf("run before commit: %s, %v", run.Status, err)
	}
	if heard := r.heard(); heard != "" {
		t.Errorf("heard %s before commit", heard)
	}
	free()
	waitUntil(t, 5*time.Second, func() bool { return !r.eng.turnEnding(r.th.ID) }, "turn didn't commit")
	if heard := r.heard(); heard != "turn_end, run_end" {
		t.Errorf("heard %q", heard)
	}
	effects, err := r.st.EventSink().ListOutboxEffects(ctx, r.th.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	captures := 0
	for _, ef := range effects {
		if ef.Kind == EffectCheckpointCapture {
			captures++
		}
	}
	if captures != 1 {
		t.Errorf("got %d captures", captures)
	}
}

func TestBackgroundFirstWriteHoldsThread(t *testing.T) {
	r := newLastTextRig(t)
	as := sessionFor(t, r.eng, r.th.ID)
	r.eng.beforeHold = func() {
		if r.eng.hasActiveRun(r.th.ID) {
			t.Error("a wait just beginning to take messages already counts as ending")
		}
	}
	r.eng.backgroundWorkChanged(as, []provider.BackgroundWork{{Started: time.Now()}})
	r.eng.handleProviderEvent(t.Context(), as, turnEndEvent(nil))
	// Block the first status write before SQLite, so that another input
	// can still be stored. No attempt has returned an error yet.
	r.eng.unstoredMu.Lock()
	resume := sync.OnceFunc(r.eng.unstoredMu.Unlock)
	defer resume()
	as.mu.Lock()
	as.work, as.wakeBy = nil, time.Time{}
	r.eng.timeWaitLocked(as, as.waiting)
	as.mu.Unlock()
	waitUntil(t, 3*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.waiting == nil
	}, "the wait didn't expire")
	sent, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "next"})
	if err != nil || sent.Queued == nil {
		t.Errorf("input during the first write: %+v, %v", sent, err)
	}
	resume()
	waitUntil(t, 5*time.Second, func() bool {
		runs, err := r.st.ListRuns(t.Context(), r.th.ID)
		return err == nil && len(runs) == 2 && runs[0].Status == protocol.RunStatusCompleted
	}, "next input wasn't released")
}

func TestStopDoesNotWaitForStorage(t *testing.T) {
	for _, when := range []string{"background", "follow-up", "run event"} {
		t.Run(when, func(t *testing.T) {
			ctx := t.Context()
			var eng *Engine
			var as *activeSession
			var id string
			if when == "follow-up" {
				_, eng, as, _, id = startUnackedSteerThread(t)
				eng.followUpWindow = time.Minute
				eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
				as.mu.Lock()
				as.followUp.started = true
				as.mu.Unlock()
			} else {
				r := newLastTextRig(t)
				eng, as = r.eng, sessionFor(t, r.eng, r.th.ID)
				id, _ = activeSessionState(eng, r.th.ID)
				eng.backgroundWorkChanged(as, []provider.BackgroundWork{{Started: time.Now()}})
				eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
			}
			var free func()
			if when == "run event" {
				free = sync.OnceFunc(failStatement(t, eng.store, runEndInsert))
			} else {
				// Reject every write, including the Stop command itself.
				readOnly := func(setting string) {
					t.Helper()
					if err := eng.store.WithWriteLock(ctx, func(db *sqlite.DB) error {
						_, err := db.Execute(ctx, "PRAGMA query_only = "+setting)
						return err
					}); err != nil {
						t.Fatal(err)
					}
				}
				readOnly("ON")
				free = sync.OnceFunc(func() { readOnly("OFF") })
			}
			defer free()
			stopped := make(chan error, 1)
			go func() { stopped <- eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: as.threadID}) }()
			select {
			case err := <-stopped:
				if (err == nil) != (when == "run event") {
					t.Errorf("Stop returned %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("Stop waited for the database")
			}
			if as.session.(*provider.MockSession).StopCount() == 0 {
				t.Error("Stop did not reach the agent")
			}
			unlocked := make(chan struct{})
			go func() { eng.threadLocks.Lock(as.threadID)(); close(unlocked) }()
			select {
			case <-unlocked:
			case <-time.After(time.Second):
				t.Error("the retry holds the thread lock")
			}
			free()
			waitUntil(t, 5*time.Second, func() bool {
				run, err := eng.store.GetRun(ctx, id)
				return err == nil && run.Status == protocol.RunStatusInterrupted && !eng.retryingEnd(as.threadID)
			}, "the stopped run wasn't stored after recovery")
		})
	}
}

func TestLatestCheckpointFailed(t *testing.T) {
	ctx := t.Context()
	r, previous := checkpointTurn(t)
	sink := r.st.EventSink()
	free := sync.OnceFunc(failStatement(t, r.st, "INSERT ON checkpoints"))
	defer free()
	r.end()
	var failed store.OutboxEffect
	waitUntil(t, 8*time.Second, func() bool {
		effects, err := sink.ListOutboxEffects(ctx, r.th.ID, store.OutboxStatusFailed)
		if err != nil {
			t.Fatal(err)
		}
		for _, ef := range effects {
			if ef.Kind == EffectCheckpointCapture {
				failed = ef
				return ef.Attempts == 3
			}
		}
		return false
	}, "capture didn't exhaust its retries")
	preview := func() (protocol.ThreadRollbackPreview, error) {
		return r.eng.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: r.th.ID})
	}
	var rpcErr *protocol.RPCError
	if got, err := preview(); !errors.As(err, &rpcErr) || rpcErr.Retryable || got.CheckpointID != "" || !strings.Contains(err.Error(), "checkpoint") {
		t.Errorf("latest preview after failure: %q, %v", got.CheckpointID, err)
	}
	// A preview for an earlier point in the conversation is explicit.
	msgs, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID, Limit: 10})
	if err != nil || len(msgs.Messages) == 0 {
		t.Fatalf("no message for an earlier preview: %v", err)
	}
	older := protocol.ThreadRollbackParams{ThreadID: r.th.ID, BeforeMessageID: msgs.Messages[0].ID}
	if got, err := r.eng.PreviewRollback(ctx, older); err != nil || got.CheckpointID != previous.ID {
		t.Errorf("preview before the message: %q, %v", got.CheckpointID, err)
	}
	free()
	// A newer successful capture supersedes the failure.
	_, err = r.eng.commitAndPublish(ctx, store.CommitRequest{ThreadID: r.th.ID, Effects: []store.EffectInput{{Kind: failed.Kind, Payload: failed.Payload, ReplaySafe: true}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		got, err := preview()
		return err == nil && got.CheckpointID != "" && got.CheckpointID != previous.ID
	}, "the new checkpoint wasn't offered")
}

func TestEndWithoutSession(t *testing.T) {
	for _, how := range []string{"restart", "stop", "replace"} {
		t.Run(how, func(t *testing.T) {
			ctx := t.Context()
			e, root := subagentFixture(t)
			child := sharedChild(t, e, root.ID)
			id := child.Thread.ID
			cp, err := e.store.CreateCheckpoint(ctx, protocol.Checkpoint{ThreadID: id, TreeSHA: "older"})
			if err != nil {
				t.Fatal(err)
			}
			sub := e.Hub().Subscribe(EventFilter{ThreadID: id})
			defer sub.Close()
			r := &lastTextRig{sub: sub}
			end := func() error {
				switch how {
				case "restart":
					_, err := e.RecoverOnBoot(ctx)
					return err
				case "stop":
					return e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: id})
				default:
					unlock := e.threadLocks.Lock(id)
					defer unlock()
					return e.interruptAndAwaitSettleLocked(ctx, child.Thread)
				}
			}
			free := failStatement(t, e.store, runEndInsert)
			if err := end(); err == nil {
				t.Error("the end didn't try to write a run_end")
			}
			run, err := e.store.GetRun(ctx, child.RunID)
			if err != nil || run.CompletedAt != nil || r.heard() != "" {
				t.Errorf("ended before the event could be stored: %s, %v", run.Status, err)
			}
			free()
			if err := end(); err != nil {
				t.Fatal(err)
			}
			if got := r.heard(); got != "run_end" {
				t.Errorf("heard %q", got)
			}
			events, _, err := e.store.EventSink().ListEventsAfter(ctx, id, 0, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			run, err = e.store.GetRun(ctx, child.RunID)
			if err != nil || run.CompletedAt == nil {
				t.Fatalf("run didn't end: %s, %v", run.Status, err)
			}
			var ends int
			for _, ev := range events {
				rt, _ := StoredEventToRealtime(ev)
				if d := rt.Delta; d != nil && d.RunEnd != nil && d.RunID == run.ID && d.RunEnd.Status == run.Status && d.RunEnd.Error == run.Error {
					ends++
				}
			}
			if ends != 1 {
				t.Errorf("got %d matching run ends", ends)
			}
			var rpcErr *protocol.RPCError
			if got, err := e.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: id}); !errors.As(err, &rpcErr) || rpcErr.Retryable || !strings.Contains(err.Error(), "checkpoint") || got.CheckpointID != "" {
				t.Errorf("latest preview with no checkpoint: %q, %v (older %q)", got.CheckpointID, err, cp.ID)
			}
		})
	}
}

func TestExpiredFollowUpHoldsThread(t *testing.T) {
	ctx, e, as, th, _ := startUnackedSteerThread(t)
	e.followUpWindow = time.Minute
	e.handleProviderEvent(ctx, as, turnEndEvent(nil))
	as.mu.Lock()
	fu := as.followUp
	as.mu.Unlock()
	e.unstoredMu.Lock()
	resume := sync.OnceFunc(e.unstoredMu.Unlock)
	defer resume()
	go e.expireFollowUp(as, fu)
	waitUntil(t, 3*time.Second, func() bool { return !e.followUpPending(th.ID) }, "follow-up didn't expire")
	sent, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "next"})
	if err != nil || sent.Queued == nil {
		t.Errorf("input didn't queue during expiry: %v", err)
	}
	resume()
	waitUntil(t, 5*time.Second, func() bool {
		runs, err := e.store.ListRuns(ctx, th.ID)
		return err == nil && len(runs) == 2 && runs[0].Status == protocol.RunStatusCompleted
	}, "next input wasn't released")
}

func TestStopLeavesBlockedFirstWriteRunning(t *testing.T) {
	r := newLastTextRig(t)
	as := sessionFor(t, r.eng, r.th.ID)
	runID, _ := activeSessionState(r.eng, r.th.ID)
	r.eng.backgroundWorkChanged(as, []provider.BackgroundWork{{Started: time.Now()}})
	r.eng.handleProviderEvent(t.Context(), as, turnEndEvent(nil))
	r.eng.unstoredMu.Lock()
	resume := sync.OnceFunc(r.eng.unstoredMu.Unlock)
	defer resume()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}) }()
	waitUntil(t, 3*time.Second, func() bool { return r.sess.StopCount() > 0 }, "stop didn't reach agent")
	r.eng.threadLocks.Lock(r.th.ID)()
	cancel()
	select {
	case err := <-stopped:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Error("Stop still waiting after request ended")
	}
	resume()
	waitUntil(t, 5*time.Second, func() bool {
		run, err := r.st.GetRun(t.Context(), runID)
		return err == nil && run.Status == protocol.RunStatusInterrupted
	}, "canceling Stop also canceled the save")
}

// Git can disappear between queuing a capture and the worker taking it.
func TestSkippedCaptureDoesNotOfferOlderCheckpoint(t *testing.T) {
	r, _ := checkpointTurn(t)
	as := sessionFor(t, r.eng, r.th.ID)
	as.cwd, as.folder = t.TempDir(), ""
	r.end()
	waitUntil(t, 5*time.Second, func() bool {
		_, status := r.chat()
		return status == protocol.RunStatusCompleted && !r.eng.endUnstored(r.th.ID)
	}, "the skipped capture didn't finish")
	var rpcErr *protocol.RPCError
	got, err := r.eng.PreviewRollback(t.Context(), protocol.ThreadRollbackParams{ThreadID: r.th.ID})
	if !errors.As(err, &rpcErr) || rpcErr.Retryable || got.CheckpointID != "" {
		t.Errorf("latest preview after skipping capture: %q, %v", got.CheckpointID, err)
	}
}

func TestFailedStartWaitsForStoredEnd(t *testing.T) {
	e, root := subagentFixture(t)
	child := sharedChild(t, e, root.ID)
	as := &activeSession{threadID: child.Thread.ID}
	checkStoredEnd(t, e, as, child.RunID, runEndInsert, func() {
		e.failRunImmediately(t.Context(), child.Thread, child.RunID, "", "could not start")
	}, protocol.RunStatusFailed, "turn_end, run_end")
}

func TestLiveSubagentTeardownWaitsForTurnEnd(t *testing.T) {
	ctx := t.Context()
	e, st, _ := newMockEngine(t, provider.MockTurnScript{TextChunks: []string{"Working."}, WaitUntilStopped: true})
	e.snapshots = git.NewSnapshotManager(git.NewRunner(), t.TempDir())
	root, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "root", WorktreePath: t.TempDir(), ProviderID: provider.MockDriverID, PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	child := sharedChild(t, e, root.ID)
	id := child.Thread.ID
	waitUntil(t, 3*time.Second, func() bool { return streamedText(e, id) == "Working." }, "child did not stream")

	// A live child's run_end must wait for its turn_end and checkpoint request.
	stopped := make(chan error, 1)
	checkStoredEnd(t, e, sessionFor(t, e, id), child.RunID, "INSERT ON effect_outbox WHEN NEW.kind = 'checkpoint.capture'", func() {
		err := e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: id, Teardown: true})
		if th, terr := st.GetThread(ctx, id); terr != nil || err == nil && (th.ActiveRunID != "" || th.Subagent.Status != protocol.SubagentStatusIdle) {
			t.Errorf("the teardown is done, but the child is %+v, %v", th.Subagent, terr)
		}
		stopped <- err
	}, protocol.RunStatusInterrupted, "turn_end, run_end")
	if err := <-stopped; err != nil {
		t.Error(err)
	}
}

// workingChild is a subagent whose turn goes on until it is stopped.
func workingChild(t *testing.T) (*Engine, *activeSession, *provider.MockSession, protocol.SubagentResult, string) {
	t.Helper()
	e, st, mock := newMockEngine(t, provider.MockTurnScript{WaitUntilStopped: true})
	root, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "root", WorktreePath: t.TempDir(), ProviderID: provider.MockDriverID, PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	child := sharedChild(t, e, root.ID)
	waitUntil(t, 3*time.Second, func() bool { return len(mock.Sessions()) == 1 && len(mock.Sessions()[0].SentTurns()) == 1 }, "the turn didn't start")
	return e, sessionFor(t, e, child.Thread.ID), mock.Sessions()[0], child, root.ID
}

func wantNotStored(t *testing.T, what string, err error) {
	t.Helper()
	var refused *protocol.RPCError
	if !errors.As(err, &refused) || !refused.Retryable {
		t.Errorf("%s: %v, want that the end isn't stored yet", what, err)
	}
}

func TestSubagentTeardownSaysThatItsEndIsNotStored(t *testing.T) {
	e, _, _, child, root := workingChild(t)
	id := child.Thread.ID
	stop := func(ctx context.Context) error {
		_, err := e.StopSubagents(ctx, protocol.SubagentStopParams{ParentThreadID: root, Ref: id, Teardown: true})
		return err
	}
	short := func(do func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		return do(ctx)
	}
	again := func(ctx context.Context) error {
		return e.StopThread(ctx, "same", protocol.ThreadStopParams{ThreadID: id, Teardown: true})
	}

	free := failStatement(t, e.store, runEndInsert)
	wantNotStored(t, "first", short(stop))
	wantNotStored(t, "second, without a session", short(stop))
	wantNotStored(t, "with a command ID", short(again))
	wantNotStored(t, "the same command", short(again))
	if th, err := e.store.GetThread(t.Context(), id); err != nil || th.Subagent.Status != protocol.SubagentStatusWorking {
		t.Errorf("the child is %+v, %v", th.Subagent, err)
	}
	free()
	for _, do := range []func(context.Context) error{again, stop} {
		if err := do(t.Context()); err != nil {
			t.Error(err)
		}
	}
	if th, err := e.store.GetThread(t.Context(), id); err != nil || th.Subagent.Status != protocol.SubagentStatusIdle {
		t.Errorf("after the last teardown the child is %+v, %v", th.Subagent, err)
	}
}

func TestSubagentTeardownHasALimit(t *testing.T) {
	e, _, _, child, _ := workingChild(t)
	e.lastTextLimit = 300 * time.Millisecond
	free := failStatement(t, e.store, runEndInsert)
	began := time.Now()
	wantNotStored(t, "at the limit", e.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: child.Thread.ID, Teardown: true}))
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("took %s", took)
	}
	time.Sleep(time.Second) // Nobody else would end the run, so it is still tried.
	free()
	waitUntil(t, 5*time.Second, func() bool {
		run, err := e.store.GetRun(t.Context(), child.RunID)
		return err == nil && run.Status == protocol.RunStatusInterrupted
	}, "the end was given up")
	if got := storedEnds(t, e, child.Thread.ID); got != "turn_end, run_end" {
		t.Errorf("the event log has %q", got)
	}
}

// storedEnds are the ends of turns and runs in the event log.
func storedEnds(t *testing.T, e *Engine, threadID string) string {
	t.Helper()
	events, _, err := e.store.EventSink().ListEventsAfter(t.Context(), threadID, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ends []string
	for _, event := range events {
		if ev, _ := StoredEventToRealtime(event); ev.Delta != nil && (ev.Delta.TurnEnd != nil || ev.Delta.RunEnd != nil) {
			ends = append(ends, string(ev.Delta.Kind))
		}
	}
	return strings.Join(ends, ", ")
}

// It retries slowly by then.
func TestDaemonEndsWhileAnEndIsRetried(t *testing.T) {
	e, _, sess, child, _ := workingChild(t)
	e.lastTextLimit = 300 * time.Millisecond
	free := failStatement(t, e.store, runEndInsert)
	sess.Emit(turnEndEvent(nil))
	time.Sleep(6 * time.Second) // The next attempt is 3.5 s away.
	if err := e.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: child.Thread.ID}); err != nil {
		t.Error(err)
	}
	began := time.Now()
	if err := e.Shutdown(context.Background()); err != nil || time.Since(began) > 2*time.Second {
		t.Errorf("the daemon took %s to end, %v", time.Since(began), err)
	}
	free()
	next := newCardEngine(t, e.store, provider.NewMockAdapter())
	if _, err := next.RecoverOnBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if run, err := e.store.GetRun(t.Context(), child.RunID); err != nil || run.Status != protocol.RunStatusInterrupted {
		t.Errorf("after the restart the run is %s, %v", run.Status, err)
	}
}

// The thread has no active run then.
func TestSubagentTeardownWaitsForARunWithBackgroundWork(t *testing.T) {
	e, as, sess, child, _ := workingChild(t)
	e.backgroundWorkChanged(as, []provider.BackgroundWork{{Started: time.Now()}})
	sess.Emit(turnEndEvent(nil))
	waitUntil(t, 5*time.Second, func() bool {
		th, err := e.store.GetThread(t.Context(), child.Thread.ID)
		return err == nil && th.ActiveRunID == "" && th.Status == protocol.ThreadStatusBackground
	}, "the run doesn't wait for its work")
	stop := func(ctx context.Context) error {
		return e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: child.Thread.ID, Teardown: true})
	}

	free := failStatement(t, e.store, runEndInsert)
	short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	wantNotStored(t, "background work", stop(short))
	free()
	waitUntil(t, 5*time.Second, func() bool {
		run, err := e.store.GetRun(t.Context(), child.RunID)
		return err == nil && run.Status == protocol.RunStatusInterrupted
	}, "the run didn't end")
}

// A second stop must not end the run by itself while the first one's session is
// still about to: the end of the turn would be missing.
func TestSecondTeardownLeavesTheEndToTheSession(t *testing.T) {
	e, _, _, child, _ := workingChild(t)
	id := child.Thread.ID
	stop := func() chan error {
		done := make(chan error, 1)
		go func() {
			done <- e.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: id, Teardown: true})
		}()
		return done
	}
	e.unstoredMu.Lock() // The session needs it to store the end.
	release := sync.OnceFunc(e.unstoredMu.Unlock)
	defer release()
	first := stop()
	waitUntil(t, 3*time.Second, func() bool { return e.session(id) == nil }, "the session wasn't removed")
	second := stop()
	time.Sleep(200 * time.Millisecond)
	if e.retryingEnd(id) {
		t.Error("the end was tried before")
	}
	release()
	for _, done := range []chan error{first, second} {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if got := storedEnds(t, e, id); got != "turn_end, run_end" {
		t.Errorf("the event log has %q", got)
	}
}

func TestDeletedThreadsEndIsNotRetried(t *testing.T) {
	e, _, _, child, _ := workingChild(t)
	e.lastTextLimit = 300 * time.Millisecond
	id := child.Thread.ID
	defer failStatement(t, e.store, runEndInsert)()
	wantNotStored(t, "teardown", e.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: id, Teardown: true}))
	if err := e.turnStored(id); err == nil || !strings.Contains(err.Error(), "isn't saved yet") {
		t.Errorf("a rollback is told %v", err)
	}
	if err := e.DeleteThreadRecord(t.Context(), id, func([]protocol.WorkLoss) error { return nil }); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return !e.retryingEnd(id) }, "the end of a deleted thread is still tried")
}

// It holds the thread's lock, which nobody else could take then.
func TestInterruptHasALimitWhileAnEndIsRetried(t *testing.T) {
	e, _, _, child, _ := workingChild(t)
	e.settleLimit, e.lastTextLimit = 300*time.Millisecond, 300*time.Millisecond
	free := failStatement(t, e.store, runEndInsert)
	began, done := time.Now(), make(chan error, 1)
	go func() {
		defer e.threadLocks.Lock(child.Thread.ID)()
		done <- e.interruptAndAwaitSettleLocked(context.Background(), child.Thread)
	}()
	select {
	case err := <-done:
		wantNotStored(t, "interrupt", err)
	case <-time.After(5 * time.Second):
		t.Errorf("it still waits after %s", time.Since(began))
	}
	free()
	waitUntil(t, 5*time.Second, func() bool {
		run, err := e.store.GetRun(t.Context(), child.RunID)
		return err == nil && run.Status == protocol.RunStatusInterrupted
	}, "the end was given up")
}

func TestClosingForDeletionStoresFinalCheckpoint(t *testing.T) {
	r, _ := checkpointTurn(t)
	r.say("Last reply.")
	ctx := t.Context()
	interrupted, err := r.eng.ShutdownForDeletion(ctx)
	if err != nil || len(interrupted) != 1 || interrupted[0].ID != r.th.ID {
		t.Fatalf("interrupted: %+v, %v", interrupted, err)
	}
	checkpoints, err := r.st.ListCheckpoints(ctx, r.th.ID)
	if err != nil || len(checkpoints) != 2 || checkpoints[1].RunID == "" {
		t.Fatalf("checkpoints after shutdown: %+v, %v", checkpoints, err)
	}
	if text, status := r.chat(); text != "Last reply.|" || status != protocol.RunStatusAborted {
		t.Fatalf("closed with %q, %s", text, status)
	}
}
