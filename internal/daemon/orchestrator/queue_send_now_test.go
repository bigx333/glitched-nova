package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// "Send now" on a queued message must steer it into the running turn when the
// provider supports steering, not interrupt (tear down) the turn.
func TestQueueSendNowSteersIntoRunningTurn(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	adapter := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks:       []string{"working..."},
		WaitUntilStopped: true,
	})
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(adapter),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Send now", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")
	running, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	runID := running.ActiveRunID

	if _, err := eng.SendMessage(ctx, "cmd-q", protocol.MessageSendParams{ThreadID: th.ID, Text: "Also check the tests", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	queued, err := st.ListQueuedMessages(ctx, th.ID)
	if err != nil || len(queued) != 1 {
		t.Fatalf("ListQueuedMessages = (%+v, %v), want 1 item", queued, err)
	}

	if _, err := eng.QueueSendNow(ctx, "cmd-now", th.ID, queued[0].ID); err != nil {
		t.Fatalf("QueueSendNow: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			for _, steer := range s.RecordedSteers() {
				if steer.Text == "Also check the tests" {
					return true
				}
			}
		}
		return false
	}, "queued message was not steered into the running turn")
	if got := len(adapter.Sessions()); got != 1 {
		t.Fatalf("expected the original provider session to keep running, got %d sessions", got)
	}
	after, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if after.ActiveRunID != runID || !eng.hasActiveRun(th.ID) {
		t.Fatalf("running turn was interrupted: activeRunID %q -> %q, active=%v", runID, after.ActiveRunID, eng.hasActiveRun(th.ID))
	}
	if left, _ := st.ListQueuedMessages(ctx, th.ID); len(left) != 0 {
		t.Fatalf("queue not drained: %+v", left)
	}
}

// A steer that the agent didn't take waits in the queue. "Send now" gives it a
// turn of its own while a stopped one still ends, and it leaves the queue only
// with what takes it.
func TestQueueSendNowOfALostSteer(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*Engine, protocol.Thread, *activeSession, *provider.MockAdapter, func() int) {
		mock := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"ok"}})
		eng, st, th := newRaceEngine(t, mock)
		as := idleSession(t, eng, st, th)
		waitUntil(t, 5*time.Second, func() bool { return !eng.turnEnding(th.ID) }, "its queue is still looked at")
		return eng, th, as, mock, func() int {
			left, err := st.ListQueuedMessages(ctx, th.ID)
			if err != nil {
				t.Fatal(err)
			}
			return len(left)
		}
	}
	enqueue := func(t *testing.T, eng *Engine, id string) {
		t.Helper()
		if err := eng.enqueueSteerRedispatch(ctx, id, "lost", redispatchSteerText, nil, queuedMessageModeSteerRedispatch); err != nil {
			t.Fatal(err)
		}
	}
	sql := func(t *testing.T, eng *Engine, stmt string) {
		t.Helper()
		if _, err := eng.store.WriteTx(ctx, []sqlite.Statement{{SQL: stmt}}); err != nil {
			t.Fatal(err)
		}
	}
	full := func(table string) string {
		return `CREATE TRIGGER disk_full BEFORE INSERT ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'disk full'); END`
	}

	t.Run("a stopped turn ends", func(t *testing.T) {
		eng, th, as, mock, left := setup(t)
		stopSlowly(t, eng, eng.store, th, as, func() {})
		enqueue(t, eng, th.ID)
		res, err := eng.QueueSendNow(ctx, "", th.ID, "qm_lost")
		if err != nil || res.Run == nil {
			t.Fatalf("send now = %+v, %v, want a run", res, err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			sessions := mock.Sessions()
			turns := sessions[len(sessions)-1].SentTurns()
			return len(turns) > 0 && turns[len(turns)-1].Text == redispatchSteerText
		}, "the agent never got it")
		if n := left(); n != 0 {
			t.Errorf("%d messages are still queued", n)
		}
	})
	for _, table := range []string{"effect_outbox", "command_receipts"} {
		t.Run("the sending fails, "+table, func(t *testing.T) {
			eng, th, _, _, left := setup(t)
			enqueue(t, eng, th.ID)
			sql(t, eng, full(table))
			if _, err := eng.QueueSendNow(ctx, "now", th.ID, "qm_lost"); err == nil {
				t.Error("send now says that it worked")
			}
			runs, _ := eng.store.ListRuns(ctx, th.ID)
			if n := left(); n != 1 || len(runs) != 1 {
				t.Fatalf("%d messages are queued after %d runs, want the one that wasn't sent after 1", n, len(runs))
			}
			sql(t, eng, `DROP TRIGGER disk_full`)
			if res, err := eng.QueueSendNow(ctx, "now", th.ID, "qm_lost"); err != nil || res.Run == nil || left() != 0 {
				t.Errorf("the same again = %+v, %v, with %d queued", res, err, left())
			}
			if res, err := eng.QueueSendNow(ctx, "now", th.ID, "qm_lost"); err != nil || res.Run != nil {
				t.Errorf("a repeat of what was done = %+v, %v", res, err)
			}
		})
	}
	t.Run("the next turn's start fails", func(t *testing.T) {
		eng, th, _, _, left := setup(t)
		enqueue(t, eng, th.ID)
		sql(t, eng, full("effect_outbox"))
		eng.drainNextQueued(th.ID, "", "", eng.threadStopEpoch(th.ID), false, nil)
		waitUntil(t, 5*time.Second, func() bool { return !eng.turnEnding(th.ID) }, "it never tried")
		if n := left(); n != 1 {
			t.Errorf("%d messages are queued, want the one that wasn't sent", n)
		}
	})
	t.Run("archived", func(t *testing.T) {
		eng, th, _, _, left := setup(t)
		enqueue(t, eng, th.ID)
		sql(t, eng, `UPDATE threads SET archived = 1`)
		if _, err := eng.QueueSendNow(ctx, "", th.ID, "qm_lost"); err == nil || left() != 1 {
			t.Errorf("send now = %v, with %d queued", err, left())
		}
		hints := eng.Hub().Subscribe(EventFilter{Tables: map[string]bool{protocol.TableQueuedMessages: true}, HintsOnly: true})
		defer hints.Close()
		eng.drainNextQueued(th.ID, "", "", eng.threadStopEpoch(th.ID), false, nil)
		waitUntil(t, 5*time.Second, func() bool { return !eng.turnEnding(th.ID) }, "it never tried")
		select {
		case ev := <-hints.Events():
			t.Errorf("it says that the queue changed: %+v", ev)
		default:
		}
		if n := left(); n != 1 {
			t.Errorf("%d messages are queued after the next turn", n)
		}
	})
}
