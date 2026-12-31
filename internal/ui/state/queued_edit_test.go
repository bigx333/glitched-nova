package state

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

// queueHub edits its queue as the hub does.
type queueHub struct {
	BaseBackend
	queue []protocol.QueuedMessage
	saved map[string]bool

	threadGone bool
	// before and after run as a call comes in, and as its answer goes out. An error of
	// theirs is what the app gets.
	before, after func(protocol.MessageQueueEditParams) error
}

func (h *queueHub) Call(ctx context.Context, method string, params, result any) error {
	p, ok := params.(protocol.MessageQueueEditParams)
	if !ok {
		return h.BaseBackend.Call(ctx, method, params, result)
	}
	if h.before != nil {
		if err := h.before(p); err != nil {
			return err
		}
	}
	res := result.(*protocol.MessageQueueEditResult)
	i := slices.IndexFunc(h.queue, func(qm protocol.QueuedMessage) bool { return qm.ID == p.ItemID })
	switch {
	case p.CommandID != "" && h.saved[p.CommandID]:
		res.Item = &protocol.QueuedMessage{ID: p.ItemID, Text: p.Text}
	case i < 0:
		res.ThreadGone = h.threadGone
	case p.Action != protocol.QueueEditBegin && h.queue[i].EditID != p.EditID:
		qm := h.queue[i]
		res.Item, res.Taken = &qm, true
	default:
		h.queue[i].EditID = ""
		switch p.Action {
		case protocol.QueueEditBegin:
			h.queue[i].EditID = p.EditID
		case protocol.QueueEditSave:
			if h.saved == nil {
				h.saved = make(map[string]bool)
			}
			h.queue[i].Text, h.saved[p.CommandID] = p.Text, true
		}
		qm := h.queue[i]
		res.Item = &qm
	}
	if h.after != nil {
		return h.after(p)
	}
	return nil
}

func queueApp(t *testing.T, hub *queueHub, kept map[string]ComposerDraft) *AppState {
	t.Helper()
	if hub.queue == nil {
		hub.queue = []protocol.QueuedMessage{
			{ID: "q1", ThreadID: "th", Text: "one", Mode: "queue"},
			{ID: "q2", ThreadID: "th", Text: "two", Mode: "queue"},
		}
	}
	st := NewAppState(hub)
	st.ActiveHub = HubProfileView{ID: "a"}
	st.LoadDrafts(kept, nil)
	st.QueuedMessages["th"] = slices.Clone(hub.queue)
	return st
}

func (s *AppState) writes(text string) { s.SetDraft("", s.DraftChat("th"), ComposerDraft{Text: text}) }

func wantBox(t *testing.T, st *AppState, text string) {
	t.Helper()
	if got := st.Draft(st.DraftChat("th")).Text; got != text {
		t.Errorf("the message box has %q, want %q", got, text)
	}
}

func TestEditQueuedBringsTheDraftBack(t *testing.T) {
	for _, save := range []bool{true, false} {
		hub := &queueHub{}
		st := queueApp(t, hub, nil)
		st.writes("my own")
		st.EditQueued("th", "q1")
		wantBox(t, st, "one")
		if st.EditedQueued("th") != "q1" || hub.queue[0].EditID == "" || st.CanEditQueued("th", hub.queue[1]) {
			t.Fatalf("edits %q, the hub has %+v", st.EditedQueued("th"), hub.queue)
		}
		st.EditQueued("th", "q2") // One at a time.
		st.writes("one!")
		want := "one"
		if save {
			want = "one!"
			st.SaveQueuedEdit("th", "one!", "one!")
		} else {
			st.CancelQueuedEdit("th")
		}
		wantBox(t, st, "my own")
		if hub.queue[0].Text != want || st.QueuedMessages["th"][0].Text != want || hub.queue[0].EditID != "" || hub.queue[1].EditID != "" || len(st.Toasts) != 0 {
			t.Errorf("save %v: the hub has %+v, toasts %+v", save, hub.queue, st.Toasts)
		}
		st.SetDraft("a", editChat("th", "q1", "x"), ComposerDraft{Text: "late"}) // from a message box that is just closing
		if d := st.Drafts(); len(d) != 1 {
			t.Errorf("drafts %+v", d)
		}
	}
}

// Whatever becomes of the message, no text is lost.
func TestEditOfAQueuedMessageThatWasSent(t *testing.T) {
	hub := &queueHub{}
	st := queueApp(t, hub, nil)
	hub.queue = hub.queue[1:] // The agent has the first.
	st.EditQueued("th", "q1")
	if st.EditedQueued("th") != "" || len(st.Toasts) != 1 || len(st.QueuedMessages["th"]) != 1 {
		t.Errorf("edits %q, toasts %+v, queue %+v", st.EditedQueued("th"), st.Toasts, st.QueuedMessages["th"])
	}

	st.writes("my own")
	st.EditQueued("th", "q2")
	hub.queue = nil
	st.writes("two!")
	st.SaveQueuedEdit("th", "two!", "two!")
	wantBox(t, st, "my own\n\ntwo!")
	if len(st.Toasts) != 2 || len(st.QueuedMessages["th"]) != 0 {
		t.Errorf("toasts %+v, queue %+v", st.Toasts, st.QueuedMessages["th"])
	}
}

func TestEditTakenOverElsewhere(t *testing.T) {
	hub := &queueHub{}
	st := queueApp(t, hub, nil)
	st.EditQueued("th", "q1")
	hub.queue[0].EditID = "other"
	st.writes("mine")
	st.SaveQueuedEdit("th", "mine", "mine")
	wantBox(t, st, "mine")
	if st.EditedQueued("th") != "" || hub.queue[0].Text != "one" || len(st.Toasts) != 1 || st.QueuedMessages["th"][0].EditID != "other" {
		t.Errorf("the hub has %+v, toasts %+v", hub.queue, st.Toasts)
	}
}

func TestEditWhoseSaveGetsNoAnswer(t *testing.T) {
	hub := &queueHub{}
	st := queueApp(t, hub, nil)
	st.EditQueued("th", "q1")
	st.writes("one!")
	hub.after = func(protocol.MessageQueueEditParams) error { return errors.New("line cut") }
	st.SaveQueuedEdit("th", "one!", "one!")
	wantBox(t, st, "one!")
	if st.EditedQueued("th") != "q1" || len(st.Toasts) != 1 || st.SavingQueuedEdit("th") {
		t.Fatalf("edits %q, toasts %+v", st.EditedQueued("th"), st.Toasts)
	}
	hub.after, hub.queue = nil, nil // It was saved and sent.
	st.SaveQueuedEdit("th", "one!", "one!")
	wantBox(t, st, "")
	if st.EditedQueued("th") != "" || len(st.Toasts) != 1 {
		t.Errorf("edits %q, toasts %+v", st.EditedQueued("th"), st.Toasts)
	}
}

// What is typed while the hub saves is no part of the message.
func TestTypedWhileAnEditIsSaved(t *testing.T) {
	hub := &queueHub{}
	st := queueApp(t, hub, nil)
	st.EditQueued("th", "q1")
	st.writes("one!")
	hub.before = func(protocol.MessageQueueEditParams) error { st.writes("one! and more"); return nil }
	st.SaveQueuedEdit("th", "one!", "one!")
	wantBox(t, st, "one! and more")
	if hub.queue[0].Text != "one!" {
		t.Errorf("the hub has %+v", hub.queue)
	}
}

func TestEditGoesOnAfterTheAppWasClosed(t *testing.T) {
	hub := &queueHub{}
	st := queueApp(t, hub, nil)
	st.writes("my own")
	st.EditQueued("th", "q1")
	st.writes("half")
	data, _ := json.Marshal(st.Drafts())
	var kept map[string]ComposerDraft
	if err := json.Unmarshal(data, &kept); err != nil {
		t.Fatal(err)
	}
	st = queueApp(t, hub, kept)
	wantBox(t, st, "half")
	st.SaveQueuedEdit("th", "half", "half")
	wantBox(t, st, "my own")
	if hub.queue[0].Text != "half" || hub.queue[0].EditID != "" {
		t.Errorf("the hub has %+v", hub.queue)
	}
}

func TestSaveThatEndsOnAnotherHub(t *testing.T) {
	for chat, want := range map[string]string{"th": "my own\n\none!", NewThreadChat(""): "one!"} {
		hub := &queueHub{threadGone: chat != "th"}
		st := queueApp(t, hub, nil)
		st.writes("my own")
		st.EditQueued("th", "q1")
		st.writes("one!")
		hub.before = func(protocol.MessageQueueEditParams) error {
			hub.queue = nil
			st.ActiveHub = HubProfileView{ID: "b"}
			return nil
		}
		st.SaveQueuedEdit("th", "one!", "one!")
		if got := st.Drafts()[DraftKey("a", chat)].Text; got != want {
			t.Errorf("drafts %+v, want %q in %q", st.Drafts(), want, chat)
		}
	}
}

// An edit whose text was deleted is still one: the hub holds the message.
func TestEditWithoutTextGoesOn(t *testing.T) {
	hub := &queueHub{}
	st := queueApp(t, hub, nil)
	st.writes("my own")
	st.EditQueued("th", "q1")
	st.writes("")
	st = queueApp(t, hub, st.Drafts())
	if st.EditedQueued("th") != "q1" {
		t.Fatalf("drafts %+v", st.Drafts())
	}
	wantBox(t, st, "")
	st.CancelQueuedEdit("th")
	wantBox(t, st, "my own")
	if d := st.Drafts(); len(d) != 1 || hub.queue[0].Text != "one" || hub.queue[0].EditID != "" {
		t.Errorf("drafts %+v, the hub has %+v", d, hub.queue)
	}
}

// The hub may have begun an edit though its answer got lost.
func TestEditWhoseBeginGetsNoAnswer(t *testing.T) {
	hub := &queueHub{after: func(protocol.MessageQueueEditParams) error { return errors.New("line cut") }}
	st := queueApp(t, hub, nil)
	st.EditQueued("th", "q1")
	if st.EditedQueued("th") != "" || hub.queue[0].EditID == "" || len(st.Toasts) != 1 {
		t.Fatalf("edits %q, the hub has %+v", st.EditedQueued("th"), hub.queue)
	}
	hub.after, hub.before = nil, hub.after
	st.ShowQueue("th", slices.Clone(hub.queue)) // The line is still bad.
	if hub.queue[0].EditID == "" {
		t.Fatal("cancelled without a line")
	}
	hub.before = nil
	st.ShowQueue("th", slices.Clone(hub.queue))
	if hub.queue[0].EditID != "" || hub.queue[0].Text != "one" {
		t.Errorf("the hub has %+v", hub.queue)
	}
	hub.queue[0].EditID = "other"
	st.ShowQueue("th", slices.Clone(hub.queue))
	if hub.queue[0].EditID != "other" {
		t.Error("an edit of another window was cancelled")
	}
}

// The queue shows the edit before the call fails.
func TestEditWhoseBeginFailsLate(t *testing.T) {
	hub := &queueHub{}
	st := queueApp(t, hub, nil)
	hub.after = func(protocol.MessageQueueEditParams) error {
		hub.after = nil
		st.ShowQueue("th", slices.Clone(hub.queue))
		return errors.New("timeout")
	}
	st.EditQueued("th", "q1")
	if hub.queue[0].EditID != "" || st.EditedQueued("th") != "" {
		t.Errorf("the hub has %+v", hub.queue)
	}
}

// It doesn't matter whether the app hears of the deletion before the answer.
func TestThreadDeletedDuringASave(t *testing.T) {
	for _, heard := range []bool{true, false} {
		hub := &queueHub{}
		st := queueApp(t, hub, nil)
		st.EditQueued("th", "q1")
		st.writes("one!")
		hub.before = func(protocol.MessageQueueEditParams) error {
			hub.queue = nil
			hub.threadGone = true
			if heard {
				st.read.deleted = map[string]bool{"th": true}
			}
			st.writes("one! two") // The message box goes.
			return nil
		}
		st.SaveQueuedEdit("th", "one!", "one!")
		if got := st.Draft(NewThreadChat("")).Text; got != "one! two" || len(st.Toasts) != 1 {
			t.Errorf("heard %v: a new thread has %q, toasts %+v", heard, got, st.Toasts)
		}
	}
}
