package orchestrator

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// heldStart has a run whose start is held at a step.
type heldStart struct {
	*Engine
	st    *store.Store
	mock  *provider.MockAdapter
	id    string // Of the thread.
	run   string
	letGo func()
}

var startSteps = []string{"claimed", "checked", "session", "message", "dispatch", "send"}

func holdStart(t *testing.T, step string, subagent bool) *heldStart {
	t.Helper()
	e, st, mock := newMockEngine(t, provider.MockTurnScript{TextChunks: []string{"done"}})
	held, gate := make(chan string, 1), make(chan struct{})
	h := &heldStart{Engine: e, st: st, mock: mock, letGo: func() { close(gate) }}
	first := true // Only the lane reads it.
	e.atStart = func(at, runID string) {
		if first && at == step {
			first = false
			held <- runID
			<-gate
		}
	}
	root, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "root", WorktreePath: t.TempDir(), ProviderID: provider.MockDriverID, PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	if h.id = root.ID; subagent {
		h.id = sharedChild(t, e, root.ID).Thread.ID
	} else if _, err := e.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: h.id, Text: "inspect"}); err != nil {
		t.Fatal(err)
	}
	select {
	case h.run = <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the start didn't get to " + step)
	}
	return h
}

func (h *heldStart) sent() (out []string) {
	for _, s := range h.mock.Sessions() {
		for _, turn := range s.SentTurns() {
			out = append(out, turn.Text)
		}
	}
	return out
}

func eachHeldStart(t *testing.T, do func(t *testing.T, h *heldStart)) {
	for _, step := range startSteps {
		for name, subagent := range map[string]bool{"thread": false, "subagent": true} {
			t.Run(step+"/"+name, func(t *testing.T) {
				t.Parallel()
				do(t, holdStart(t, step, subagent))
			})
		}
	}
}

// An update of a provider's program doesn't begin from the start of a turn on it
// until the turn has ended.
func TestAStartingTurnCountsWithoutAGap(t *testing.T) {
	for _, step := range startSteps[1:] { // Before, its provider isn't looked up.
		t.Run(step, func(t *testing.T) {
			h := holdStart(t, step, false)
			if h.ActiveRunCountForProvider(provider.MockDriverID) == 0 {
				t.Error("the provider counts as idle")
			}
			if release, idle := h.HoldStarts(provider.MockDriverID); idle {
				release()
				t.Error("its program can be replaced")
			}
			h.letGo()
			waitUntil(t, 10*time.Second, func() bool {
				return slices.Equal(runStatuses(h.st, h.id), []protocol.RunStatus{protocol.RunStatusCompleted})
			}, "the run didn't complete")
			waitUntil(t, 10*time.Second, func() bool { return h.ActiveRunCountForProvider(provider.MockDriverID) == 0 }, "it counts after its end")
		})
	}
}

// A run that takes the thread doesn't wait for the old start, which then neither
// sends its turn, nor writes to the thread, nor ends the new run.
func TestOldStartLeavesTheNewRunAlone(t *testing.T) {
	eachHeldStart(t, func(t *testing.T, h *heldStart) {
		ctx := t.Context()
		before, err := h.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: h.id, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		next, err := h.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: h.id, Text: "the next one", Delivery: "interrupt"})
		if err != nil || next.Run == nil || time.Since(began) > 3*time.Second {
			t.Fatalf("after %s: %+v, %v", time.Since(began), next, err)
		}
		if th, err := h.st.GetThread(ctx, h.id); err != nil || th.ActiveRunID != next.Run.ID {
			t.Fatalf("the thread has run %q, %v", th.ActiveRunID, err)
		}
		h.letGo()
		waitUntil(t, 10*time.Second, func() bool {
			run, err := h.st.GetRun(ctx, next.Run.ID)
			return err == nil && run.CompletedAt != nil
		}, "the new run didn't end")
		if got := runStatuses(h.st, h.id); !slices.Equal(got, []protocol.RunStatus{protocol.RunStatusInterrupted, protocol.RunStatusCompleted}) {
			t.Errorf("the runs are %v", got)
		}
		if got := h.sent(); len(got) != 1 || !strings.Contains(got[0], "the next one") {
			t.Errorf("the agent got %q", got)
		}
		if got := storedEnds(t, h.Engine, h.id); got != "run_end, turn_end, run_end" {
			t.Errorf("the event log has %q", got)
		}
		after, err := h.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: h.id, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(after.Messages) - len(before.Messages); n != 2 { // The new one and its reply.
			t.Errorf("%d new messages, want 2", n)
		}
		if th, err := h.st.GetThread(ctx, h.id); err != nil || th.ActiveRunID != "" || th.Status != protocol.ThreadStatusIdle {
			t.Errorf("the thread is %s with run %q, %v", th.Status, th.ActiveRunID, err)
		}
	})
}

// Whoever has claimed a start ends its run, and each stop says how that is.
func TestStopLeavesAClaimedStartToItsLane(t *testing.T) {
	eachHeldStart(t, func(t *testing.T, h *heldStart) {
		stop := func(ctx context.Context, teardown bool) error {
			return h.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: h.id, Teardown: teardown})
		}
		began := time.Now()
		if err := stop(t.Context(), false); err != nil || time.Since(began) > 2*time.Second {
			t.Fatalf("a plain stop took %s: %v", time.Since(began), err)
		}
		for range 2 {
			short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			wantNotStored(t, "teardown", stop(short, true))
			cancel()
		}
		if th, err := h.st.GetThread(t.Context(), h.id); err != nil || th.ActiveRunID != h.run {
			t.Errorf("the thread has run %q, %v", th.ActiveRunID, err)
		}
		h.letGo()
		if err := stop(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		th, err := h.st.GetThread(t.Context(), h.id)
		if got := runStatuses(h.st, h.id); err != nil || th.Status != protocol.ThreadStatusIdle || !slices.Equal(got, []protocol.RunStatus{protocol.RunStatusInterrupted}) {
			t.Errorf("the thread is %s, its runs %v, %v", th.Status, got, err)
		}
		if got := storedEnds(t, h.Engine, h.id); got != "run_end" || len(h.sent()) != 0 {
			t.Errorf("the event log has %q, the agent got %q", got, h.sent())
		}
	})
}

// A start that waits behind another job of its thread is still free to take.
func TestStopTakesAStartThatWaits(t *testing.T) {
	e, st, mock := newMockEngine(t, provider.MockTurnScript{TextChunks: []string{"done"}})
	e.snapshots = git.NewSnapshotManager(git.NewRunner(), t.TempDir())
	busy, letGo := make(chan struct{}, 4), make(chan struct{})
	files := func(string) { busy <- struct{}{}; <-letGo }
	e.onTurnFiles.Store(&files)
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", WorktreePath: t.TempDir(), ProviderID: provider.MockDriverID, PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	runMockTurn(t, e, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "one"}, 1)
	select {
	case <-busy:
	case <-time.After(5 * time.Second):
		t.Fatal("no checkpoint is made")
	}
	// The lane finds the start and a job before it at the same time.
	job, _ := json.Marshal(checkpointCaptureEffectPayload{ThreadID: th.ID, WorktreePath: th.WorktreePath})
	if _, err := e.commitAndPublish(t.Context(), store.CommitRequest{ThreadID: th.ID, Effects: []store.EffectInput{
		{ThreadID: th.ID, Kind: EffectCheckpointCapture, Payload: job, MaxAttempts: 1, AvailableAt: time.Now()},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: "two"}); err != nil {
		t.Fatal(err)
	}
	letGo <- struct{}{}
	select {
	case <-busy:
	case <-time.After(5 * time.Second):
		t.Fatal("the other job didn't begin")
	}
	began := time.Now()
	if err := e.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true}); err != nil || time.Since(began) > 3*time.Second {
		t.Errorf("the stop took %s: %v", time.Since(began), err)
	}
	if got := runStatuses(st, th.ID); !slices.Equal(got, []protocol.RunStatus{protocol.RunStatusCompleted, protocol.RunStatusInterrupted}) {
		t.Errorf("the runs are %v", got)
	}
	close(letGo)
	runMockTurn(t, e, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "three"}, 3)
	for _, s := range mock.Sessions() {
		for _, turn := range s.SentTurns() {
			if strings.Contains(turn.Text, "two") {
				t.Errorf("the agent got the stopped message: %q", turn.Text)
			}
		}
	}
	if got := storedEnds(t, e, th.ID); got != "turn_end, run_end, run_end, turn_end, run_end" {
		t.Errorf("the event log has %q", got)
	}
}

// The lane has the only claim, so it can't leave the run because of a failed read.
func TestRefusedStartEndsItsRunOnceItCanRead(t *testing.T) {
	h := holdStart(t, "claimed", false)
	if err := h.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: h.id}); err != nil {
		t.Fatal(err)
	}
	rename := func(from, to string) {
		if _, err := h.st.WriteTx(t.Context(), []sqlite.Statement{{SQL: "ALTER TABLE " + from + " RENAME TO " + to}}); err != nil {
			t.Fatal(err)
		}
	}
	rename("runs", "runs_away")
	h.letGo()
	time.Sleep(500 * time.Millisecond)
	rename("runs_away", "runs")
	if err := h.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: h.id, Teardown: true}); err != nil {
		t.Error(err)
	}
	if got := storedEnds(t, h.Engine, h.id); got != "run_end" || !slices.Equal(runStatuses(h.st, h.id), []protocol.RunStatus{protocol.RunStatusInterrupted}) {
		t.Errorf("the event log has %q, the runs are %v", got, runStatuses(h.st, h.id))
	}
}

func TestFailedStartEndsItsRunOnce(t *testing.T) {
	for name, subagent := range map[string]bool{"thread": false, "subagent": true} {
		t.Run(name, func(t *testing.T) {
			h := holdStart(t, "message", subagent)
			free := failStatement(t, h.st, "INSERT ON messages WHEN NEW.role = 'assistant'")
			h.letGo()
			waitUntil(t, 5*time.Second, func() bool {
				run, err := h.st.GetRun(t.Context(), h.run)
				return err == nil && run.Status == protocol.RunStatusFailed
			}, "nobody ended the run")
			free()
			if err := h.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: h.id, Teardown: true}); err != nil {
				t.Error(err)
			}
			if got := storedEnds(t, h.Engine, h.id); got != "run_end" || !slices.Equal(runStatuses(h.st, h.id), []protocol.RunStatus{protocol.RunStatusFailed}) {
				t.Errorf("the event log has %q, the runs are %v", got, runStatuses(h.st, h.id))
			}
		})
	}
}

func TestStopEndsAHeldRunAndTheOneThatWaits(t *testing.T) {
	e, st, mock := newMockEngine(t, provider.MockTurnScript{WaitUntilStopped: true})
	e.snapshots = git.NewSnapshotManager(git.NewRunner(), t.TempDir())
	busy, letGo := make(chan struct{}, 4), make(chan struct{})
	files := func(string) { busy <- struct{}{}; <-letGo }
	e.onTurnFiles.Store(&files)
	defer close(letGo)
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", WorktreePath: t.TempDir(), ProviderID: provider.MockDriverID, PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	send := func(text string) {
		if res, err := e.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: text}); err != nil || res.Run == nil {
			t.Fatalf("%+v, %v", res, err)
		}
	}
	send("one")
	waitUntil(t, 3*time.Second, func() bool { return len(mock.Sessions()) == 1 && len(mock.Sessions()[0].SentTurns()) == 1 }, "the turn didn't start")
	e.backgroundWorkChanged(sessionFor(t, e, th.ID), []provider.BackgroundWork{{Started: time.Now()}})
	mock.Sessions()[0].Emit(turnEndEvent(nil))
	select {
	case <-busy:
	case <-time.After(5 * time.Second):
		t.Fatal("no checkpoint is made")
	}
	waitUntil(t, 3*time.Second, func() bool {
		got, err := st.GetThread(t.Context(), th.ID)
		return err == nil && got.Status == protocol.ThreadStatusBackground
	}, "the run isn't held")
	send("two")
	if err := e.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true}); err != nil {
		t.Error(err)
	}
	if got := runStatuses(st, th.ID); !slices.Equal(got, []protocol.RunStatus{protocol.RunStatusInterrupted, protocol.RunStatusInterrupted}) {
		t.Errorf("the runs are %v", got)
	}
}
