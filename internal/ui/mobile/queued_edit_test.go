package mobile

import (
	"context"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// queueHub edits its queue as the hub does.
type queueHub struct {
	*mockMobileBackend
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
		return h.mockMobileBackend.Call(ctx, method, params, result)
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

func TestPhoneEditsAQueuedMessage(t *testing.T) {
	for _, tc := range []struct{ end, text string }{{"Save to queue", "one!"}, {"Cancel edit", "one"}} {
		t.Run(tc.end, func(t *testing.T) {
			be, st, sh, tt := busyPhone(t, true, "")
			hub := &queueHub{mockMobileBackend: be, queue: []protocol.QueuedMessage{
				{ID: "q1", ThreadID: "th-1", Text: "one", Mode: "queue"}, {ID: "q2", ThreadID: "th-1", Text: "two", Mode: "queue"},
			}}
			st.Backend = hub
			st.QueuedMessages["th-1"] = slices.Clone(hub.queue)
			st.Touch(state.DomainMessages, state.DomainData)
			typeDraft(tt, sh, "my own")
			tt.Frame()
			edit, drop := findRect(t, tt, "Edit: one"), findRect(t, tt, "Cancel queued message: one")
			if edit.W < HitMin || edit.H < HitMin || drop.X+drop.W > 320 {
				t.Errorf("buttons at %+v and %+v", edit, drop)
			}
			tapByLabel(t, tt, "Edit: one")
			wantDraft(t, tt, sh, "editing", "one")
			if !tt.HasText("Editing a queued message") || !tt.HasText("Editing below") {
				t.Errorf("texts %q", tt.Texts())
			}
			sh.setDraftText("one!")
			sh.startNewThread(st)
			wantDraft(t, tt, sh, "a new chat", "")
			sh.openThread(st, "th-1")
			wantDraft(t, tt, sh, "back", "one!")
			if sh.attachPicked(st, "th-1", false); len(sh.shownFiles()) != 0 {
				t.Error("a file was added")
			}
			tapByLabel(t, tt, tc.end)
			wantDraft(t, tt, sh, "after", "my own")
			if hub.queue[0].Text != tc.text || hub.queue[0].EditID != "" || len(be.sent) != 0 || len(sh.Drafts) != 0 {
				t.Errorf("the hub has %+v, sent %+v, drafts %+v", hub.queue, be.sent, sh.Drafts)
			}
		})
	}
}

// The user may be in another chat by the time that the hub answers.
func TestPhoneKeepsAnEditWithoutTextOfAnotherChat(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	hub := &queueHub{mockMobileBackend: be, queue: []protocol.QueuedMessage{{ID: "q1", ThreadID: "th-1", Mode: "queue"}}}
	hub.after = func(protocol.MessageQueueEditParams) error { sh.startNewThread(st); tt.Frame(); return nil }
	st.Backend = hub
	st.QueuedMessages["th-1"] = slices.Clone(hub.queue)
	st.EditQueued("th-1", "q1")
	if _, ok := sh.Drafts[state.DraftKey(st.ActiveHub.ID, st.DraftChat("th-1"))]; !ok || st.EditedMessage("th-1") != "q1" {
		t.Errorf("drafts %+v", sh.Drafts)
	}
}

func TestPhoneGoesOnWithAnEditAfterARestart(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	hub := &queueHub{mockMobileBackend: be, queue: []protocol.QueuedMessage{{ID: "q1", ThreadID: "th-1", Text: "one", Mode: "queue"}}}
	st.Backend = hub
	st.QueuedMessages["th-1"] = slices.Clone(hub.queue)
	typeDraft(tt, sh, "my own")
	st.EditQueued("th-1", "q1")
	wantDraft(t, tt, sh, "editing", "one")
	sh.setDraftText("")
	sh.startNewThread(st)
	wantDraft(t, tt, sh, "a new chat", "")
	if _, ok := sh.Drafts[state.DraftKey(st.ActiveHub.ID, st.DraftChat("th-1"))]; !ok {
		t.Errorf("an edit without text is gone from %+v", sh.Drafts)
	}
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "back", "")
	sh.setDraftText("half")

	_, st2, sh2, _ := busyPhone(t, true, "")
	st2.Backend = hub
	sh2.DraftText, sh2.DraftChat, sh2.Drafts = sh.DraftText, sh.DraftChat, sh.Drafts
	tt2 := newPhoneTester(t, st2, sh2)
	wantDraft(t, tt2, sh2, "again", "half")
	hub.queue = nil // The agent got it after another edit.
	tapByLabel(t, tt2, "Save to queue")
	wantDraft(t, tt2, sh2, "gone", "half\n\nmy own")
}

func TestPhoneSavesInAThreadThatIsGone(t *testing.T) {
	be, st, sh, tt := busyPhone(t, true, "")
	hub := &queueHub{mockMobileBackend: be, queue: []protocol.QueuedMessage{{ID: "q1", ThreadID: "th-1", Text: "one", Mode: "queue"}}}
	st.Backend = hub
	st.QueuedMessages["th-1"] = slices.Clone(hub.queue)
	st.EditQueued("th-1", "q1")
	wantDraft(t, tt, sh, "editing", "one")
	hub.queue, hub.threadGone = nil, true
	tapByLabel(t, tt, "Save to queue")
	sh.startNewThread(st)
	wantDraft(t, tt, sh, "a new chat", "one")
}
