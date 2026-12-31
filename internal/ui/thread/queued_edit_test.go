package thread_test

import (
	"context"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// queueHub edits its queue as the hub does.
type queueHub struct {
	draftUploads
	queue []protocol.QueuedMessage
	saved map[string]bool
	// before and after run as a call comes in, and as its answer goes out. An error of
	// theirs is what the app gets.
	before, after func(protocol.MessageQueueEditParams) error
}

func (h *queueHub) Call(ctx context.Context, method string, params, result any) error {
	p, ok := params.(protocol.MessageQueueEditParams)
	if !ok {
		return h.draftUploads.Call(ctx, method, params, result)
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

func queueDraftApp(t *testing.T) (*draftApp, *queueHub) {
	t.Helper()
	a := openDraftApp(t, nil, true)
	hub := &queueHub{queue: []protocol.QueuedMessage{
		{ID: "q1", ThreadID: "th-1", Text: "one", Mode: "queue", Attachments: []protocol.Attachment{{ID: "f", Filename: "notes.txt", MimeType: "text/plain"}}},
		{ID: "q2", ThreadID: "th-1", Text: "two", Mode: "queue"},
	}}
	a.st.Backend = hub
	a.st.QueuedMessages["th-1"] = slices.Clone(hub.queue)
	a.open("th-1")
	return a, hub
}

// edits checks the message box while it edits a queued message.
func (a *draftApp) edits(text string) {
	a.t.Helper()
	if info, ok := a.AccessNamed("Message"); !ok || info.Value != text {
		a.t.Fatalf("the message box holds %q (found %v), want %q", info.Value, ok, text)
	}
}

func (a *draftApp) click(label string) {
	a.t.Helper()
	if err := a.Click(label); err != nil {
		a.t.Fatalf("%v; texts %q", err, a.Texts())
	}
	a.Frame()
	a.Frame()
}

func TestEditAQueuedMessageInTheComposer(t *testing.T) {
	for name, end := range map[string]func(a *draftApp){
		"Enter":  func(a *draftApp) { a.Key(0, ui.KeyEnter) },
		"button": func(a *draftApp) { a.click("Save to queue") },
		"cancel": func(a *draftApp) { a.click("Cancel edit") },
	} {
		t.Run(name, func(t *testing.T) {
			a, hub := queueDraftApp(t)
			a.write("my own")
			a.click("Edit")
			a.edits("one")
			if !a.HasText("Editing a queued message. Its file stays with it.") || !a.HasText("Editing below") {
				t.Errorf("texts %q", a.Texts())
			}
			a.Type("!") // It has the focus.
			a.edits("one!")
			a.open("th-2") // The edit stays with its thread.
			a.holds("")
			a.open("th-1")
			a.edits("one!")
			if err := a.Click("Message"); err != nil {
				t.Fatal(err)
			}
			end(a)
			a.Frame()
			a.Frame()
			a.holds("my own")
			want := "one!"
			if name == "cancel" {
				want = "one"
			}
			if qm := hub.queue[0]; qm.Text != want || qm.EditID != "" || len(qm.Attachments) != 1 || !a.HasText(want) || a.HasText("Editing below") {
				t.Errorf("the hub has %+v; texts %q", hub.queue, a.Texts())
			}
			if len(hub.sentMessages) != 0 {
				t.Errorf("sent %+v", hub.sentMessages)
			}
		})
	}
}

// A queued message keeps its files, and gets no others.
func TestNoFileGoesIntoAQueuedMessage(t *testing.T) {
	a, hub := queueDraftApp(t)
	a.click("Edit")
	a.upload("more.txt")
	if len(hub.uploads) != 0 || len(a.st.Toasts) != 1 {
		t.Errorf("uploads %+v, toasts %+v", hub.uploads, a.st.Toasts)
	}
}

func TestQueuedMessageThatIsEditedElsewhere(t *testing.T) {
	a, hub := queueDraftApp(t)
	hub.queue = hub.queue[:1]
	hub.queue[0].EditID = "other"
	a.st.QueuedMessages["th-1"] = slices.Clone(hub.queue)
	a.st.Touch(state.DomainMessages, state.DomainData)
	a.Frame()
	if _, ok := a.AccessNamed("Send now"); ok || !a.HasText("Being edited") {
		t.Errorf("texts %q", a.Texts())
	}
	a.click("Edit")
	a.edits("one")
}

// Its file is enough for a message.
func TestQueuedMessageWithAFileNeedsNoText(t *testing.T) {
	a, hub := queueDraftApp(t)
	hub.queue[0].Text = ""
	a.click("Edit")
	a.edits("")
	a.click("Save to queue")
	if hub.queue[0].EditID != "" || a.st.EditedMessage("th-1") != "" {
		t.Errorf("the hub has %+v", hub.queue)
	}
}
