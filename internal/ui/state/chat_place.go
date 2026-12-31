package state

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// ChatPlace is where a chat was left scrolled up: the rows that showed, from
// the top one. Any of them leads back, should others be gone.
type ChatPlace []ChatPlaceRow

// ChatPlaceRow is a row of a ChatPlace.
type ChatPlaceRow struct {
	Key           string
	Y             float32 // of its top, below the view's: negative if it starts above
	Width, Height float32
}

// At returns where the row's top goes now that its width and height are those of
// box. A row that wraps differently keeps the part that was at the view's top.
func (r ChatPlaceRow) At(box ui.Rect) float32 {
	if box.W != r.Width && r.Y < 0 && r.Height > 0 {
		return r.Y * box.H / r.Height
	}
	return r.Y
}

// ChatPlaceOf returns where the thread's chat was left, or nil for its end.
func (s *AppState) ChatPlaceOf(threadID string) ChatPlace { return s.chatPlaces[threadID] }

// KeepChatPlace notes where the thread's chat is. Nil is its end.
func (s *AppState) KeepChatPlace(threadID string, p ChatPlace) {
	if len(p) == 0 {
		delete(s.chatPlaces, threadID)
		return
	}
	if s.chatPlaces == nil {
		s.chatPlaces = make(map[string]ChatPlace)
	}
	s.chatPlaces[threadID] = p
}

// noteSend is called before the user sends a message to the thread: the prompts
// here now were not sent from here.
func (s *AppState) noteSend(threadID string) {
	if s.promptsBefore[threadID] != nil {
		return
	}
	before := make(map[string]bool)
	for _, m := range s.ActiveMessages[threadID] {
		if m.Role == protocol.RoleUser {
			before[m.ID] = true
		}
	}
	if s.promptsBefore == nil {
		s.promptsBefore = make(map[string]map[string]bool)
	}
	s.promptsBefore[threadID] = before
}

// PromptSentHere returns the ID of the thread's last prompt if it came since the
// user first sent one from this app, or "". Follow it with TrackThreadMessages.
func (s *AppState) PromptSentHere(threadID string) string {
	before := s.promptsBefore[threadID]
	if before == nil {
		return ""
	}
	msgs := s.MessagesFor(threadID)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == protocol.RoleUser {
			if before[msgs[i].ID] {
				return ""
			}
			return msgs[i].ID
		}
	}
	return ""
}

func (s *AppState) forgetChatPlace(threadID string) {
	delete(s.chatPlaces, threadID)
	delete(s.promptsBefore, threadID)
}
