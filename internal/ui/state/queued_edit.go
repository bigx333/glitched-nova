package state

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// A message is edited in the message box. Its text is then a draft of its own,
// under a chat that names the thread, the message and the edit, so that the
// thread's draft stays as it is, and the edit goes on after a restart. The hub
// doesn't send a queued message meanwhile. It knows nothing of the edit of one that
// was sent already, whose ID begins with sentEdit.

const (
	editMark = "#"
	sentEdit = "sent-"
)

func editChat(threadID, itemID, editID string) string {
	return threadID + editMark + itemID + editMark + editID
}

func splitEditChat(chat string) (threadID, itemID, editID string, ok bool) {
	parts := strings.Split(chat, editMark)
	if len(parts) != 3 {
		return chat, "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// EditDrafts is where an app keeps the text of an edit, by hub and chat. Take
// removes it, and AddToThread puts what it was given into the thread's draft.
// ForgetHub drops all drafts of a hub.
type EditDrafts struct {
	Put         func(hubID, chat string, d ComposerDraft)
	Take        func(hubID, chat string) ComposerDraft
	AddToThread func(hubID, threadID string, d ComposerDraft)
	ForgetHub   func(hubID string)
	NewThread   string // what AddToThread takes for the draft of a new thread
}

func (s *AppState) editDrafts() EditDrafts {
	if s.EditDrafts.Put != nil {
		return s.EditDrafts
	}
	return EditDrafts{
		Put: s.SetDraft,
		Take: func(hubID, chat string) ComposerDraft {
			d := s.drafts.byKey[DraftKey(hubID, chat)]
			delete(s.drafts.byKey, DraftKey(hubID, chat))
			s.draftsChanged()
			return d
		},
		AddToThread: s.AddToDraft,
		ForgetHub: func(hubID string) {
			DropHubDrafts(s.drafts.byKey, hubID)
			s.draftsChanged()
		},
		NewThread: NewThreadChat(""),
	}
}

// ResumeQueuedEdits goes on with the edits whose drafts were kept, by their keys,
// before anything shows them.
func (s *AppState) ResumeQueuedEdits(draftKeys []string) {
	for _, key := range draftKeys {
		hubID, chat, _ := strings.Cut(key, " ")
		if threadID, _, _, ok := splitEditChat(chat); ok {
			s.setQueuedEdit(hubID, threadID, chat)
		}
	}
}

// setQueuedEdit has the message box of a thread show chat, or with "" the thread's
// draft. The text is to be there before Touch tells the box.
func (s *AppState) setQueuedEdit(hubID, threadID, chat string) {
	if s.queuedEdits == nil {
		s.queuedEdits = make(map[string]string)
	}
	if key := DraftKey(hubID, threadID); chat != "" {
		s.queuedEdits[key] = chat
	} else {
		delete(s.queuedEdits, key)
	}
}

// DraftChat is the chat whose draft the message box of a thread shows: the thread,
// or the edit of one of its messages. It takes either for the thread.
func (s *AppState) DraftChat(chat string) string {
	threadID, _, _, _ := splitEditChat(chat)
	return cmp.Or(s.queuedEdits[DraftKey(s.ActiveHub.Key(), threadID)], threadID)
}

// IsOpenEdit reports whether a draft's key is that of an edit that goes on.
func (s *AppState) IsOpenEdit(draftKey string) bool {
	hubID, chat, _ := strings.Cut(draftKey, " ")
	threadID, _, _, ok := splitEditChat(chat)
	return ok && s.queuedEdits[DraftKey(hubID, threadID)] == chat
}

// EditedMessage is the message that the message box of a thread edits, queued or
// sent, or "".
func (s *AppState) EditedMessage(threadID string) (itemID string) {
	if s == nil {
		return ""
	}
	_, itemID, _, _ = splitEditChat(s.DraftChat(threadID))
	return itemID
}

// CanEditQueued reports whether qm can be edited here now.
func (s *AppState) CanEditQueued(threadID string, qm protocol.QueuedMessage) bool {
	return qm.Mode == "queue" && s.EditedMessage(threadID) == ""
}

// EditsSent reports whether the message box of a thread edits a message that was
// sent already.
func (s *AppState) EditsSent(threadID string) bool {
	_, _, editID, _ := splitEditChat(s.DraftChat(threadID))
	return strings.HasPrefix(editID, sentEdit)
}

// editedFiles counts the files of the message that is edited.
func (s *AppState) editedFiles(threadID string) int {
	id := s.EditedMessage(threadID)
	if id == "" {
		return 0
	}
	for _, m := range s.ActiveMessages[threadID] {
		if m.ID == id {
			return len(m.Attachments)
		}
	}
	for _, qm := range s.QueuedMessages[threadID] {
		if qm.ID == id {
			return len(qm.Attachments)
		}
	}
	return 0
}

// EditingTitle says what the message box of a thread edits.
func (s *AppState) EditingTitle(threadID string) string {
	title := "Editing a queued message."
	if s.EditsSent(threadID) {
		title = "Editing a sent message."
	}
	switch n := s.editedFiles(threadID); n {
	case 0:
		return strings.TrimSuffix(title, ".")
	case 1:
		return title + " Its file stays with it."
	default:
		return fmt.Sprintf("%s Its %d files stay with it.", title, n)
	}
}

// SendEditLabel says what the send button of a message box that edits does.
func (s *AppState) SendEditLabel(threadID string) string {
	if s.EditsSent(threadID) {
		return "Send edited message"
	}
	return "Save to queue"
}

// NoFilesInEdit tells the user that an edited message takes no more files, and
// reports whether the message box of a thread edits one.
func (s *AppState) NoFilesInEdit(threadID string) bool {
	if s.EditedMessage(threadID) == "" {
		return false
	}
	s.PushToast(ToastInfo, "File not added", "An edited message keeps the files it was sent with. Save or cancel the edit first.")
	return true
}

func (s *AppState) queuedEdit(threadID, action string, p protocol.MessageQueueEditParams, done func(protocol.MessageQueueEditResult, error)) {
	p.ThreadID, p.Action = threadID, action
	var res protocol.MessageQueueEditResult
	backend := s.PinHub()
	s.RunBackend(s.MessageTimeout(threadID, 20*time.Second), func(ctx context.Context) error {
		return backend.Call(ctx, protocol.MethodMessageQueueEdit, p, &res)
	}, func(err error) { done(res, err) })
}

const goneFromQueue = "The agent has it already, or it was cancelled."

// EditQueued puts a queued message into the message box to be edited, once the hub
// keeps it from being sent.
func (s *AppState) EditQueued(threadID, itemID string) {
	if s.EditedMessage(threadID) != "" || s.queuedEditCalls[threadID] {
		return
	}
	hubID, editID := s.ActiveHub.Key(), uuid.NewString()
	s.markQueuedEditCall(threadID, true)
	s.queuedEdit(threadID, protocol.QueueEditBegin, protocol.MessageQueueEditParams{ItemID: itemID, EditID: editID}, func(res protocol.MessageQueueEditResult, err error) {
		s.markQueuedEditCall(threadID, false)
		switch {
		case err != nil:
			if s.unansweredEdits == nil {
				s.unansweredEdits = make(map[string]protocol.MessageQueueEditParams)
			}
			s.unansweredEdits[DraftKey(hubID, threadID)] = protocol.MessageQueueEditParams{ItemID: itemID, EditID: editID}
			s.endUnansweredEdit(threadID) // The queue may have come before.
			s.PushToast(ToastError, "Could not edit the message", err.Error())
			return
		case res.Item == nil:
			s.noteQueued(hubID, threadID, itemID, nil)
			s.PushToast(ToastInfo, "The message can't be edited anymore", goneFromQueue)
			return
		}
		s.noteQueued(hubID, threadID, itemID, res.Item)
		links, text := protocol.SplitMessageLinkedThreads(res.Item.Text)
		chat := editChat(threadID, itemID, editID)
		s.setQueuedEdit(hubID, threadID, chat)
		s.editDrafts().Put(hubID, chat, ComposerDraft{Text: text, Links: links})
		s.Touch(DomainNav, DomainMessages, DomainData)
	})
}

// endUnansweredEdit cancels an edit that the hub began after all, though its answer
// didn't arrive, once the queue of the thread shows it. It would hold up the queue.
func (s *AppState) endUnansweredEdit(threadID string) {
	key := DraftKey(s.ActiveHub.Key(), threadID)
	p, ok := s.unansweredEdits[key]
	if !ok || !slices.ContainsFunc(s.QueuedMessages[threadID], func(qm protocol.QueuedMessage) bool { return qm.EditID == p.EditID }) {
		return
	}
	delete(s.unansweredEdits, key)
	s.queuedEdit(threadID, protocol.QueueEditCancel, p, func(_ protocol.MessageQueueEditResult, err error) {
		if err != nil {
			s.unansweredEdits[key] = p
		}
	})
}

// ShowQueue shows the queue of a thread as the hub has it.
func (s *AppState) ShowQueue(threadID string, queue []protocol.QueuedMessage) {
	s.QueuedMessages[threadID] = queue
	s.TouchThreadMessages(threadID)
	s.endUnansweredEdit(threadID)
}

// EditKeepsFiles reports whether the message that a thread's message box edits has
// files, so that it needs no text.
func (s *AppState) EditKeepsFiles(threadID string) bool {
	return s.editedFiles(threadID) > 0
}

func (s *AppState) markQueuedEditCall(threadID string, runs bool) {
	if s.queuedEditCalls == nil {
		s.queuedEditCalls = make(map[string]bool)
	}
	s.queuedEditCalls[threadID] = runs
	s.Touch(DomainMessages, DomainData)
}

// SavingEdit reports whether the hub is being asked about the edit in a
// thread's message box, or about the files that go back with it.
func (s *AppState) SavingEdit(threadID string) bool {
	return s.queuedEditCalls[threadID] || s.EditsSent(threadID) && (s.sentEditCalls[threadID] || s.undos().busy[threadID])
}

// SaveQueuedEdit gives the message that is being edited its new text. written is
// what the message box holds, which text was made of. The thread's own draft comes
// back once the hub has the text, or the message is gone: then what was written goes
// into that draft.
func (s *AppState) SaveQueuedEdit(threadID, written, text string) {
	s.endQueuedEdit(threadID, protocol.QueueEditSave, written, text)
}

// CancelEdit leaves the message as it was queued or sent.
func (s *AppState) CancelEdit(threadID string) {
	if s.EditsSent(threadID) {
		if !s.SavingEdit(threadID) {
			s.endSentEdit(threadID)
		}
		return
	}
	s.endQueuedEdit(threadID, protocol.QueueEditCancel, "", "")
}

func (s *AppState) endQueuedEdit(threadID, action, written, text string) {
	hubID, chat := s.ActiveHub.Key(), s.DraftChat(threadID)
	_, itemID, editID, ok := splitEditChat(chat)
	if !ok || s.queuedEditCalls[threadID] {
		return
	}
	p := protocol.MessageQueueEditParams{ItemID: itemID, EditID: editID, Text: text}
	saves := action == protocol.QueueEditSave
	if saves {
		// The same text again is the same save, whose answer may have been lost.
		p.CommandID = editCommand(editID, text)
	}
	s.markQueuedEditCall(threadID, true)
	s.queuedEdit(threadID, action, p, func(res protocol.MessageQueueEditResult, err error) {
		s.markQueuedEditCall(threadID, false)
		if err != nil {
			title := "Could not cancel the edit"
			if saves {
				title = "Could not save the message"
			}
			s.PushToast(ToastError, title, err.Error())
			return
		}
		drafts := s.editDrafts()
		left := drafts.Take(hubID, chat)
		s.setQueuedEdit(hubID, threadID, "")
		lost := saves && (res.Item == nil || res.Taken)
		// A file can't be added to a queued message, and what was typed since isn't
		// in it. That is for the next one.
		if !lost && (!saves || strings.TrimSpace(left.Text) == strings.TrimSpace(written)) {
			left.Text, left.Links = "", nil
		}
		where := "in the message box."
		switch {
		case left.Empty():
		case res.ThreadGone || hubID == s.ActiveHub.Key() && s.ThreadDeleted(threadID):
			where = "in the draft of a new thread."
			drafts.AddToThread(hubID, drafts.NewThread, left)
			if !lost {
				s.PushToast(ToastWarning, "The thread was deleted", "What you wrote since is "+where)
			}
		default:
			drafts.AddToThread(hubID, threadID, left)
		}
		s.Touch(DomainNav, DomainMessages, DomainData)
		s.noteQueued(hubID, threadID, itemID, res.Item)
		switch {
		case !lost:
		case res.Taken:
			s.PushToast(ToastWarning, "The message was edited elsewhere", "Your text wasn't saved. It is "+where)
		default:
			s.PushToast(ToastWarning, "The message is no longer queued", goneFromQueue+" What you wrote is "+where)
		}
	})
}

// noteQueued shows a queued message as the hub has it, or takes it away.
func (s *AppState) noteQueued(hubID, threadID, itemID string, item *protocol.QueuedMessage) {
	if hubID != s.ActiveHub.Key() {
		return
	}
	queue := slices.Clone(s.QueuedMessages[threadID])
	i := slices.IndexFunc(queue, func(qm protocol.QueuedMessage) bool { return qm.ID == itemID })
	switch {
	case i < 0:
		return
	case item == nil:
		queue = slices.Delete(queue, i, i+1)
	default:
		queue[i].Text, queue[i].EditID = item.Text, item.EditID
	}
	s.QueuedMessages[threadID] = queue
	s.Touch(DomainMessages, DomainData)
}

// EditSent puts the text of a message that was sent into the message box to be
// edited. One edit has to end before the next.
func (s *AppState) EditSent(threadID string, m protocol.Message) {
	switch id := s.EditedMessage(threadID); {
	case id == m.ID:
		return
	case id != "" || s.SavingEdit(threadID):
		s.PushToast(ToastInfo, "Another message is being edited", "Send, save or cancel that edit first.")
		return
	}
	hubID, chat := s.ActiveHub.Key(), editChat(threadID, m.ID, sentEdit+uuid.NewString())
	links, text := protocol.SplitMessageLinkedThreads(m.Text)
	s.setQueuedEdit(hubID, threadID, chat)
	s.editDrafts().Put(hubID, chat, ComposerDraft{Text: text, Links: links})
	s.Touch(DomainNav, DomainMessages, DomainData)
}

// editCommand identifies the sending of an edit with that text.
func editCommand(editID, text string) string {
	return fmt.Sprintf("%s:%x", editID, sha256.Sum256([]byte(text)))
}

// BeginSentEdit keeps the edit of a sent message from being sent twice or cancelled
// while it is on its way. The caller calls end with whether the hub took it. If so,
// the thread's own draft comes back, with what the message box holds if that isn't
// written any more. If not, the edit goes on, and the same text gets the same
// commandID. end is nil if the edit is over or under way.
func (s *AppState) BeginSentEdit(threadID, messageID, text string, written ComposerDraft) (commandID string, end func(ok bool)) {
	if !s.EditsSent(threadID) || s.EditedMessage(threadID) != messageID || s.SavingEdit(threadID) {
		return "", nil
	}
	if s.sentEditCalls == nil {
		s.sentEditCalls = make(map[string]bool)
	}
	_, _, editID, _ := splitEditChat(s.DraftChat(threadID))
	epoch := s.HubEpoch()
	s.sentEditCalls[threadID] = true
	s.Touch(DomainMessages, DomainData)
	return editCommand(editID, text), func(ok bool) {
		if s.HubEpoch() != epoch {
			return // The hub switch has ended it.
		}
		delete(s.sentEditCalls, threadID)
		s.Touch(DomainMessages, DomainData)
		if !ok {
			return
		}
		hubID := s.ActiveHub.Key()
		left := s.endSentEdit(threadID)
		if strings.TrimSpace(left.Text) != strings.TrimSpace(written.Text) || !slices.EqualFunc(left.Links, written.Links, sameLink) {
			s.editDrafts().AddToThread(hubID, threadID, left)
			s.Touch(DomainNav)
		}
	}
}

func sameLink(a, b protocol.LinkedThreadRef) bool { return a.ThreadID == b.ThreadID }

func (s *AppState) endSentEdit(threadID string) (left ComposerDraft) {
	hubID := s.ActiveHub.Key()
	left = s.editDrafts().Take(hubID, s.DraftChat(threadID))
	s.setQueuedEdit(hubID, threadID, "")
	s.Touch(DomainNav, DomainMessages, DomainData)
	return left
}

// EditedNote stands beside a queued message that isn't sent as it is being edited.
func EditedNote(here bool) string {
	if here {
		return "Editing below"
	}
	return "Being edited"
}
