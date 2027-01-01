package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	finalTexts = `messages WHEN NEW.status <> 'streaming'`
	allTexts   = `messages`
	runEnds    = `runs WHEN NEW.status = 'completed'`
)

// failWrites has the database refuse these updates until the returned function
// is called, as if the disk were full.
func failWrites(t *testing.T, st *store.Store, of string) (free func()) {
	t.Helper()
	return failStatement(t, st, "UPDATE ON "+of)
}

func failStatement(t *testing.T, st *store.Store, before string) func() {
	t.Helper()
	exec := func(sql string) {
		t.Helper()
		if _, err := st.WriteTx(t.Context(), []sqlite.Statement{{SQL: sql}}); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER no_room BEFORE ` + before + ` BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`)
	return func() { t.Helper(); exec(`DROP TRIGGER no_room`) }
}

// lastTextRig is a turn that runs, and what an app hears of it.
type lastTextRig struct {
	t    *testing.T
	eng  *Engine
	st   *store.Store
	th   protocol.Thread
	sess *provider.MockSession
	sub  *EventSubscription
}

func newLastTextRig(t *testing.T) *lastTextRig {
	t.Helper()
	return newLastTextRigWith(t, provider.MockTurnScript{WaitUntilStopped: true})
}

func newLastTextRigWith(t *testing.T, script provider.MockTurnScript) *lastTextRig {
	t.Helper()
	eng, st, mock := newMockEngine(t, script)
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()) == 1 && len(mock.Sessions()[0].SentTurns()) == 1 }, "the turn didn't start")
	sub := eng.Hub().Subscribe(EventFilter{})
	t.Cleanup(func() { sub.Close() })
	return &lastTextRig{t, eng, st, th, mock.Sessions()[0], sub}
}

func (r *lastTextRig) say(text string) {
	r.t.Helper()
	r.sess.Emit(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: text}})
	waitUntil(r.t, 5*time.Second, func() bool { _, got := activeSessionState(r.eng, r.th.ID); return strings.HasSuffix(got, text) }, "the text didn't arrive")
}

func (r *lastTextRig) end() {
	r.sess.Emit(provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})
	waitUntil(r.t, 5*time.Second, func() bool { run, _ := activeSessionState(r.eng, r.th.ID); return run == "" }, "the turn didn't end")
}

// chat is what the replies say, and how the run is.
func (r *lastTextRig) chat() (text string, status protocol.RunStatus) {
	r.t.Helper()
	list, err := r.st.ListMessages(context.Background(), protocol.MessageListParams{ThreadID: r.th.ID, Limit: 50})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, m := range list.Messages {
		if m.Role == protocol.RoleAssistant {
			run, err := r.st.GetRun(context.Background(), m.RunID)
			if err != nil {
				r.t.Fatal(err)
			}
			text, status = text+m.Text+"|", run.Status
		}
	}
	return text, status
}

// heard is what came for an app so far: the ends of turns and runs, and the
// titles of notifications.
func (r *lastTextRig) heard() string {
	var out []string
	for {
		select {
		case ev := <-r.sub.Events():
			if d := ev.Delta; d != nil && (d.Kind == protocol.DeltaTurnEnd || d.Kind == protocol.DeltaRunEnd) {
				out = append(out, string(d.Kind))
			} else if d != nil && d.Notification != nil {
				out = append(out, d.Notification.Notification.Kind+": "+d.Notification.Notification.Title)
			}
			continue
		case <-time.After(50 * time.Millisecond):
		}
		return strings.Join(out, ", ")
	}
}

func TestTurnIsntOverBeforeItsEndIsStored(t *testing.T) {
	for name, of := range map[string]string{"text": finalTexts, "run": runEnds} {
		t.Run(name, func(t *testing.T) {
			r := newLastTextRig(t)
			free := failWrites(t, r.st, of)
			r.say("The start.")
			r.say(" The end.")
			r.end()
			time.Sleep(storeTellAfter + time.Second)
			if _, status := r.chat(); status != protocol.RunStatusRunning {
				t.Errorf("the run is %s before its end is stored", status)
			}
			if !r.eng.HasActiveRun(r.th.ID) || r.eng.canSteer(r.th.ID, nil) {
				t.Error("the thread takes another turn")
			}
			sent, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "next"})
			if err != nil || sent.Queued == nil {
				t.Errorf("a message doesn't wait: %+v, %v", sent, err)
			}
			if got := r.heard(); got != "error: Nova can't save a reply" {
				t.Errorf("an app heard %q", got)
			}
			free()
			waitUntil(t, 10*time.Second, func() bool {
				queue, err := r.st.ListQueuedMessages(t.Context(), r.th.ID)
				return err == nil && len(queue) == 0
			}, "the message that waited didn't go on")
			if text, _ := r.chat(); !strings.HasPrefix(text, "The start. The end.|") {
				t.Errorf("the chat has %q", text)
			}
			if got := r.heard(); !strings.HasPrefix(got, "info: The reply is saved, turn_end, run_end") {
				t.Errorf("then it heard %q", got)
			}
		})
	}
}

// A message that ends in the middle of a turn has its text only once, too.
func TestTextBeforeACardIsStoredLater(t *testing.T) {
	r := newLastTextRig(t)
	r.say("Before.")
	free := failWrites(t, r.st, allTexts)
	r.say(" All of it.")
	deliverCrewCard(t, t.Context(), r.eng, r.th.ID)
	r.sess.Emit(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: "After."}})
	waitUntil(t, 5*time.Second, func() bool { _, got := activeSessionState(r.eng, r.th.ID); return got == "After." }, "the message wasn't split")
	free()
	r.say(" More.")
	waitUntil(t, 5*time.Second, func() bool { text, _ := r.chat(); return text == "Before. All of it.|After. More.|" }, "the turn that goes on didn't store it")
	r.end()
	waitUntil(t, 5*time.Second, func() bool { _, status := r.chat(); return status == protocol.RunStatusCompleted }, "the run didn't end")
	if text, _ := r.chat(); text != "Before. All of it.|After. More.|" {
		t.Errorf("the chat has %q", text)
	}
}

// If the daemon has to end first, the next start ends the run as cut off, with
// the text up to the last write that worked.
func TestDaemonEndsWhileTheTextCantBeStored(t *testing.T) {
	r := newLastTextRig(t)
	r.eng.lastTextLimit = 300 * time.Millisecond
	r.say("The start.")
	waitUntil(t, 5*time.Second, func() bool { text, _ := r.chat(); return text == "The start.|" }, "the text wasn't stored")
	free := failWrites(t, r.st, allTexts)
	r.say(" The end.")
	r.end()
	began := time.Now()
	if err := r.eng.Shutdown(context.Background()); err != nil || time.Since(began) > 3*time.Second {
		t.Fatalf("the daemon took %s to end, %v", time.Since(began), err)
	}
	if text, status := r.chat(); text != "The start.|" || status != protocol.RunStatusRunning {
		t.Errorf("it left %q, %s", text, status)
	}
	if err := r.eng.finishDeletion(t.Context()); err == nil {
		t.Error("deletion accepted a truncated reply")
	}
	free()
	next := newCardEngine(t, r.st, provider.NewMockAdapter())
	if _, err := next.RecoverOnBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if text, status := r.chat(); text != "The start.|" || status != protocol.RunStatusAborted {
		t.Errorf("after the restart: %q, %s", text, status)
	}
}

// Others can end the run too, such as a stop of a subagent, and also between the
// end of its session and that of its turn.
func TestNobodyEndsARunWithoutItsText(t *testing.T) {
	r := newLastTextRig(t)
	run, _ := activeSessionState(r.eng, r.th.ID)
	cp, err := r.st.CreateCheckpoint(t.Context(), protocol.Checkpoint{ThreadID: r.th.ID, RunID: run, TurnIndex: 1, TreeSHA: "abc", BaseSHA: "def"})
	if err != nil {
		t.Fatal(err)
	}
	free := failWrites(t, r.st, allTexts)
	r.say("All of")
	r.say(" it.")
	stop := func() error {
		now := time.Now()
		return r.eng.updateRunStatus(t.Context(), run, protocol.RunStatusInterrupted, "", "", nil, &now)
	}
	as := r.eng.liveSession(r.th.ID)
	r.eng.removeSession(t.Context(), as) // As the pump does before it ends the turn.
	for _, when := range []string{"without a session", "while its end is repeated"} {
		if err := stop(); err == nil {
			t.Errorf("%s: the run ended without its text", when)
		}
		if _, status := r.chat(); status != protocol.RunStatusRunning {
			t.Errorf("%s: the run is %s", when, status)
		}
		if when == "without a session" {
			r.sess.Emit(provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})
			waitUntil(t, 5*time.Second, func() bool { return r.eng.endUnstored(r.th.ID) }, "the text was stored")
		}
	}
	if _, err := r.eng.RollbackThread(t.Context(), "", protocol.ThreadRollbackParams{ThreadID: r.th.ID, CheckpointID: cp.ID}); err == nil || !strings.Contains(err.Error(), "isn't saved yet") {
		t.Errorf("a rollback: %v", err)
	} else if errors.Is(err, store.ErrConflict) {
		t.Error("a rollback is refused as if the files had changed")
	}
	if err := r.eng.UndoRollback(t.Context(), "", protocol.ThreadRollbackUndoParams{ThreadID: r.th.ID, UndoID: "u"}); err == nil || !strings.Contains(err.Error(), "isn't saved yet") {
		t.Errorf("an undo: %v", err)
	}
	free()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if text, _ := r.chat(); text != "All of it.|" {
		t.Errorf("the chat has %q", text)
	}
	waitUntil(t, 5*time.Second, func() bool {
		r.eng.unstoredMu.Lock()
		defer r.eng.unstoredMu.Unlock()
		return len(r.eng.unstored) == 0 && !r.eng.endUnstored(r.th.ID)
	}, "a text is still kept")
}

// An edit that has held up the queue since an earlier turn doesn't send it either.
func TestEditedQueueWaitsForTheLastText(t *testing.T) {
	for _, action := range []string{protocol.QueueEditSave, protocol.QueueEditCancel, "remove"} {
		t.Run(action, func(t *testing.T) {
			r := newLastTextRig(t)
			free := failWrites(t, r.st, finalTexts)
			r.say("The end.")
			r.end()
			var ids []string
			for _, text := range []string{"next", "behind"} {
				sent, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: text})
				if err != nil || sent.Queued == nil {
					t.Fatalf("a message doesn't wait: %+v, %v", sent, err)
				}
				ids = append(ids, sent.Queued.ID)
			}
			edit := func(action string) {
				t.Helper()
				if _, err := r.eng.QueueEdit(t.Context(), protocol.MessageQueueEditParams{ThreadID: r.th.ID, ItemID: ids[0], EditID: "e", Action: action, Text: "next"}); err != nil {
					t.Fatal(err)
				}
			}
			queued := func() int {
				queue, err := r.st.ListQueuedMessages(context.Background(), r.th.ID)
				if err != nil {
					t.Fatal(err)
				}
				return len(queue)
			}
			edit(protocol.QueueEditBegin)
			r.eng.holdForEdit(t.Context(), protocol.QueuedMessage{ID: ids[0]})
			want := 2
			if action == "remove" {
				want = 1
				if err := r.eng.QueueCancel(t.Context(), "", r.th.ID, ids[0]); err != nil {
					t.Fatal(err)
				}
			} else {
				edit(action)
			}
			time.Sleep(300 * time.Millisecond)
			if n, turns := queued(), len(r.sess.SentTurns()); n != want || turns != 1 {
				t.Errorf("%d wait and %d turns were sent before the text is stored", n, turns)
			}
			free()
			waitUntil(t, 10*time.Second, func() bool { return queued() == want-1 }, "the queue didn't go on")
			if text, _ := r.chat(); !strings.HasPrefix(text, "The end.|") {
				t.Errorf("the chat has %q", text)
			}
		})
	}
}
