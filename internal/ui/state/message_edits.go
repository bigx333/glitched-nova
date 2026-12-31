package state

import "github.com/egoist/mygo/ui"

// MessageEdits has what the user is writing in answer to the requests of one
// thread. All views of the thread share it.
type MessageEdits struct {
	drafts map[string]*MessageDraft

	questions map[string]*QuestionDraft // by RuntimeRequest.Key
}

// MessageDraft is the text of one of them. Package chat has its rules.
type MessageDraft struct {
	Text *ui.Signal[string]
}

// MessageEdits returns the edits of a thread. They end with a hub switch.
func (s *AppState) MessageEdits(threadID string) *MessageEdits {
	e := s.messageEdits[threadID]
	if e == nil {
		if s.messageEdits == nil {
			s.messageEdits = make(map[string]*MessageEdits)
		}
		e = &MessageEdits{drafts: make(map[string]*MessageDraft)}
		s.messageEdits[threadID] = e
	}
	return e
}

func (e *MessageEdits) drop() {
	clear(e.drafts)
	clear(e.questions)
}

// Draft returns the draft with that key.
func (e *MessageEdits) Draft(key string) *MessageDraft {
	d := e.drafts[key]
	if d == nil {
		d = &MessageDraft{Text: ui.NewSignal("")}
		e.drafts[key] = d
	}
	return d
}
