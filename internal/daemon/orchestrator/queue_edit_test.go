package orchestrator

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (e *queueEnv) edit(item, edit, action, text string) protocol.MessageQueueEditResult {
	e.Helper()
	p := protocol.MessageQueueEditParams{ThreadID: e.thread, ItemID: item, EditID: edit, Action: action, Text: text}
	if action == protocol.QueueEditSave {
		p.CommandID = edit + text
	}
	res, err := e.eng.QueueEdit(e.Context(), p)
	if err != nil {
		e.Fatal(err)
	}
	return res
}

func (e *queueEnv) queued() (texts []string) {
	e.Helper()
	queue, err := e.st.ListQueuedMessages(e.Context(), e.thread)
	if err != nil {
		e.Fatal(err)
	}
	for _, qm := range queue {
		text := qm.Text
		if qm.EditID != "" {
			text += " (edited)"
		}
		texts = append(texts, text)
	}
	return texts
}

// ended waits until the thread's turn is over and its queue was looked at.
func (e *queueEnv) ended() {
	e.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		th, err := e.st.GetThread(e.Context(), e.thread)
		if err == nil && !e.eng.threadBusy(th) {
			time.Sleep(200 * time.Millisecond)
			return
		}
	}
	e.Fatal("the turn doesn't end")
}

func (e *queueEnv) wantQueue(want ...string) {
	e.Helper()
	if got := e.queued(); !slices.Equal(got, want) {
		e.Fatalf("queue %q, want %q", got, want)
	}
}

const (
	begin, save, cancel = protocol.QueueEditBegin, protocol.QueueEditSave, protocol.QueueEditCancel
	plainTurn           = " model-0 low  full_access"
)

func TestEditedMessageWaitsAndKeepsItsSettings(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	id := e.queue(ownFast)
	e.queue(protocol.MessageSendParams{Text: "behind"})
	if res := e.edit(id, "a", begin, ""); res.Item == nil || res.Item.Text != "fast" || res.Taken {
		t.Fatalf("began with %+v", res)
	}
	e.ended()
	e.waitFor(firstTurn)
	e.wantQueue("fast (edited)", "behind")
	if _, err := e.eng.QueueSendNow(t.Context(), "", e.thread, id); err == nil || !strings.Contains(err.Error(), "being edited") {
		t.Errorf("send now: %v", err)
	}
	e.edit(id, "a", save, "faster")
	e.waitFor(firstTurn, "faster model-1 high fast plan", "behind model-1 high fast plan")
	e.wantQueue()

	plain := newQueueEnv(t, openTestStore(t), endsSoon)
	plain.start()
	plain.queue(ownFast)
	plain.queue(protocol.MessageSendParams{Text: "behind"})
	plain.waitFor(firstTurn, fastTurn, "behind model-1 high fast plan")
}

func TestEditThatIsCancelledSendsTheMessageAsItWas(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	e.ended()
	e.edit(id, "a", cancel, "ignored")
	e.waitFor(firstTurn, "one"+plainTurn)
	e.wantQueue()
}

// While a turn runs, a save only changes the text; its end sends the message once.
func TestEditSavedDuringTheTurn(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	first := e.queue(protocol.MessageSendParams{Text: "one"})
	second := e.queue(protocol.MessageSendParams{Text: "two"})
	e.edit(second, "a", begin, "")
	e.edit(second, "a", save, "two!")
	e.wantQueue("one", "two!")
	e.edit(first, "b", begin, "")
	e.edit(first, "b", save, "one!")
	e.waitFor(firstTurn, "one!"+plainTurn, "two!"+plainTurn)
	e.ended()
	e.waitFor(firstTurn, "one!"+plainTurn, "two!"+plainTurn)
}

func TestEditOfAMessageThatIsGone(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.waitFor(firstTurn, "one"+plainTurn)
	if res := e.edit(id, "a", begin, ""); res.Item != nil {
		t.Errorf("a sent message can be edited: %+v", res)
	}

	id = e.queue(protocol.MessageSendParams{Text: "two"})
	e.edit(id, "a", begin, "")
	if err := e.eng.QueueCancel(t.Context(), "", e.thread, id); err != nil {
		t.Fatal(err)
	}
	if res := e.edit(id, "a", save, "two!"); res.Item != nil {
		t.Errorf("a cancelled message was saved: %+v", res)
	}
}

// The second app may take over, as the first can be gone for good.
func TestTheLastEditWins(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), runsOn)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	e.edit(id, "b", begin, "")
	for _, action := range []string{save, cancel} {
		if res := e.edit(id, "a", action, "from a"); !res.Taken {
			t.Errorf("%s of the first: %+v", action, res)
		}
	}
	e.wantQueue("one (edited)")
	e.edit(id, "b", save, "from b")
	e.wantQueue("from b")
}

// Its answer may get lost. The message can have been sent, or be edited again, by
// the time the app asks once more.
func TestSaveThatIsRepeatedCountsOnce(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), runsOn)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	e.edit(id, "a", save, "two")
	e.edit(id, "b", begin, "")
	if res := e.edit(id, "a", save, "two"); res.Item == nil || res.Taken {
		t.Errorf("repeated: %+v", res)
	}
	e.wantQueue("two (edited)")
	e.edit(id, "b", save, "three")
	e.sendNow(id)
	if res := e.edit(id, "a", save, "two"); res.Item == nil || res.Taken {
		t.Errorf("repeated after it was sent: %+v", res)
	}
	if res := e.edit(id, "a", save, "other"); res.Item != nil {
		t.Errorf("another text counts as saved: %+v", res)
	}
}

// After a stop the queue waits for the user, also behind an edit.
func TestEditSavedAfterAStopSendsNothing(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	e.ended()
	if err := e.eng.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: e.thread}); err != nil {
		t.Fatal(err)
	}
	e.edit(id, "a", save, "one!")
	time.Sleep(300 * time.Millisecond)
	e.waitFor(firstTurn)
	e.wantQueue("one!")
}

func TestEditGoesOnAfterARestart(t *testing.T) {
	dir := t.TempDir()
	open := func() *store.Store {
		st, err := store.Open(context.Background(), store.Options{DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	st := open()
	e := newQueueEnv(t, st, endsSoon)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	e.ended()
	if err := e.eng.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	again := newQueueEnv(t, open(), endsSoon)
	again.thread = e.thread
	again.wantQueue("one (edited)")
	again.edit(id, "a", save, "one!")
	again.waitFor("one!" + plainTurn)
	again.wantQueue()
}

// An edit that begins as the turn ends either has the message or doesn't: it is
// never sent under an edit, and never twice.
func TestEditAgainstTheEndOfATurn(t *testing.T) {
	quick := endsSoon
	quick.StepDelay = 5 * time.Millisecond
	for range 15 {
		e := newQueueEnv(t, openTestStore(t), quick)
		e.start()
		id := e.queue(protocol.MessageSendParams{Text: "one", Delivery: "queue"})
		var wg sync.WaitGroup
		var res protocol.MessageQueueEditResult
		wg.Go(func() { time.Sleep(10 * time.Millisecond); res = e.edit(id, "a", begin, "") })
		wg.Wait()
		e.ended()
		if res.Item == nil {
			e.waitFor(firstTurn, "one"+plainTurn)
			e.ended() // A second one would have begun by then.
			e.waitFor(firstTurn, "one"+plainTurn)
			continue
		}
		e.waitFor(firstTurn)
		e.edit(id, "a", save, "one!")
		e.waitFor(firstTurn, "one!"+plainTurn)
		e.ended()
		e.waitFor(firstTurn, "one!"+plainTurn)
	}
}

// Who cancels the message that is being edited lets those behind it go.
func TestEditedMessageIsCancelled(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	second := e.queue(protocol.MessageSendParams{Text: "two"})
	e.edit(id, "a", begin, "")
	e.edit(second, "b", begin, "")
	e.ended()
	if err := e.eng.QueueCancel(t.Context(), "", e.thread, id); err != nil {
		t.Fatal(err)
	}
	e.wantQueue("two (edited)")
	e.edit(second, "b", cancel, "")
	e.waitFor(firstTurn, "two"+plainTurn)
	if res := e.edit(id, "a", save, "one!"); res.Item != nil {
		t.Errorf("saved %+v", res)
	}
	e.wantQueue()
}

// An archived thread sends what is due, as it does when a turn ends in it.
func TestEditSavedInAnArchivedThread(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	e.ended()
	if _, err := e.eng.SetArchived(t.Context(), e.thread, true); err != nil {
		t.Fatal(err)
	}
	e.edit(id, "a", save, "one!")
	e.waitFor(firstTurn, "one!"+plainTurn)
	e.wantQueue()
}

func TestQueueEditRefuses(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), runsOn)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	for name, p := range map[string]protocol.MessageQueueEditParams{
		"no edit":   {Action: begin},
		"no text":   {EditID: "a", Action: save, Text: "  "},
		"no action": {EditID: "a"},
	} {
		p.ThreadID, p.ItemID = e.thread, id
		if _, err := e.eng.QueueEdit(t.Context(), p); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if _, err := e.st.EnqueueMessage(t.Context(), protocol.QueuedMessage{ID: "n", ThreadID: e.thread, Text: "news", Mode: queuedMessageModeNotification}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.eng.QueueEdit(t.Context(), protocol.MessageQueueEditParams{ThreadID: e.thread, ItemID: "n", EditID: "a", Action: begin}); err == nil {
		t.Error("a notification can be edited")
	}
	e.wantQueue("one (edited)", "news")
}

func TestEditInADeletedThread(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), runsOn)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	if res := e.edit("other", "a", save, "x"); res.Item != nil || res.ThreadGone {
		t.Errorf("a message that is gone: %+v", res)
	}
	if err := e.eng.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: e.thread}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DeleteThread(t.Context(), e.thread); err != nil {
		t.Fatal(err)
	}
	for range 2 { // again, as after a lost answer
		if res := e.edit(id, "a", save, "one!"); res.Item != nil || !res.ThreadGone {
			t.Errorf("a thread that is gone: %+v", res)
		}
	}
}

// After a restart the hub holds the queue until the user sends something. An edit isn't
// that, whether it began before the restart or after.
func TestEditInAHeldQueue(t *testing.T) {
	for _, before := range []bool{true, false} {
		for action, text := range map[string]string{save: "one!", cancel: "one"} {
			e := newQueueEnv(t, openTestStore(t), endsSoon)
			e.start()
			id := e.queue(protocol.MessageSendParams{Text: "one"})
			e.queue(protocol.MessageSendParams{Text: "two"})
			e.edit(id, "a", begin, "")
			e.ended() // The first is due now.
			if err := e.eng.HoldQueues(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !before {
				e.edit(id, "a", cancel, "")
				e.edit(id, "a", begin, "")
			}
			e.edit(id, "a", action, "one!")
			time.Sleep(300 * time.Millisecond)
			e.waitFor(firstTurn)
			e.wantQueue(text, "two")
			if queue, err := e.st.ListQueuedMessages(t.Context(), e.thread); err != nil || !queue[0].Held || !queue[1].Held {
				t.Fatalf("%s released the queue: %+v, %v", action, queue, err)
			}
			e.send(protocol.MessageSendParams{Text: "on"})
			e.waitFor(firstTurn, "on"+plainTurn, text+plainTurn, "two"+plainTurn)
			e.wantQueue()
		}
	}
}

// A new message releases the queue, but not the message that is being edited.
func TestHeldQueueIsReleasedDuringAnEdit(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	e.start()
	id := e.queue(protocol.MessageSendParams{Text: "one"})
	e.edit(id, "a", begin, "")
	e.ended()
	if err := e.eng.HoldQueues(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.send(protocol.MessageSendParams{Text: "on"})
	e.ended()
	e.waitFor(firstTurn, "on"+plainTurn)
	e.wantQueue("one (edited)")
	e.edit(id, "a", save, "one!")
	e.waitFor(firstTurn, "on"+plainTurn, "one!"+plainTurn)
	e.wantQueue()
}
