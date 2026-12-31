package state

import "github.com/egoist/mygo/ui"

// MessageEdits has what the user is writing in place of the messages of one
// thread. All views of the thread share it.
type MessageEdits struct {
	Open   *ui.Signal[MessageEditor] // the only editor of the thread, on the desktop
	drafts map[string]*MessageDraft

	questions map[string]*QuestionDraft // by RuntimeRequest.Key
}

// MessageEditor is the editor of a message in one of the panes of its thread.
type MessageEditor struct {
	Pane      any
	MessageID string
}

// MessageDraft is the new text of one message. Package chat has its rules.
type MessageDraft struct {
	Text   *ui.Signal[string]
	Edited bool             // The user typed in Text, and the hub hasn't taken what is there now.
	Saving *ui.Signal[bool] // The hub hasn't answered the last save. Until then there is no other.
}

// MessageEdits returns the edits of a thread. They end with a hub switch.
func (s *AppState) MessageEdits(threadID string) *MessageEdits {
	e := s.messageEdits[threadID]
	if e == nil {
		if s.messageEdits == nil {
			s.messageEdits = make(map[string]*MessageEdits)
		}
		e = &MessageEdits{Open: ui.NewSignal(MessageEditor{}), drafts: make(map[string]*MessageDraft)}
		s.messageEdits[threadID] = e
	}
	return e
}

func (e *MessageEdits) drop() {
	clear(e.drafts)
	clear(e.questions)
	e.Open.Set(MessageEditor{})
}

// Draft returns the draft of a message.
func (e *MessageEdits) Draft(messageID string) *MessageDraft {
	d := e.drafts[messageID]
	if d == nil {
		d = &MessageDraft{Text: ui.NewSignal(""), Saving: ui.NewSignal(false)}
		e.drafts[messageID] = d
	}
	return d
}
