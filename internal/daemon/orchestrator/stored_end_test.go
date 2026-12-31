package orchestrator

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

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
		return eng.endUnstored(as.threadID) || len(hook) > 0
	}, "the turn didn't try to end")
	if got := r.heard(); got != "" || len(hook) != 0 {
		t.Errorf("before the write succeeded an app heard %q and %d hooks ran", got, len(hook))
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

// A failed insert leaves the capture queued. It mustn't put the checkpoint
// back after rollback has removed everything past the previous turn.
func TestRollbackWaitsForCheckpoint(t *testing.T) {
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
	as.cwd = dir
	cp, err := r.st.CreateCheckpoint(ctx, protocol.Checkpoint{ThreadID: r.th.ID, TurnIndex: 0, TreeSHA: "base"})
	if err != nil {
		t.Fatal(err)
	}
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
	err = rollback()
	var rpcErr *protocol.RPCError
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
