package state

import (
	"cmp"

	"github.com/egoist/mygo/ui"
)

// DraftUploads are the uploads of a chat's draft, and the send that waits for
// them. It outlives the composer that began them: the draft stays where it is
// until they end, and then goes once.
type DraftUploads struct {
	Pending *ui.Signal[int]  // queued or in flight
	Waits   *ui.Signal[bool] // The user sent it already.
	Text    string           // as it was sent; another text is no longer what the user sent
	// Delivery is "steer", "queue", or "" for what the setting says then.
	Delivery string

	send  func()
	owner any
}

func NewDraftUploads() *DraftUploads {
	return &DraftUploads{Pending: ui.NewSignal(0), Waits: ui.NewSignal(false)}
}

// DraftUploads are those of the draft of chat, for every composer that shows it.
func (s *AppState) DraftUploads(hubID, chat string) *DraftUploads {
	key := s.DraftKeyNow(DraftKey(cmp.Or(hubID, s.ActiveHub.Key()), chat), s.ActiveHub.Key())
	u := s.draftUploads[key]
	if u == nil {
		if s.draftUploads == nil {
			s.draftUploads = make(map[string]*DraftUploads)
		}
		u = NewDraftUploads()
		s.draftUploads[key] = u
	}
	return u
}

// SendBy has owner, the composer that shows the draft or did last, send it.
func (u *DraftUploads) SendBy(owner any, send func()) { u.owner, u.send = owner, send }

// SentBy reports whether owner is the one to send the draft.
func (u *DraftUploads) SentBy(owner any) bool { return u.owner == owner }

// Wait sends the draft, whose text is text, once its uploads have ended.
func (u *DraftUploads) Wait(text, delivery string) {
	u.Text, u.Delivery = text, delivery
	u.Waits.Set(true)
}

// Cancel leaves the draft unsent.
func (u *DraftUploads) Cancel() { u.Waits.Set(false) }

// Done ends one upload, and sends what waits for the last. If the draft didn't
// get the file, it isn't sent, and Done says so.
func (u *DraftUploads) Done(ok bool) (notSent bool) {
	u.Pending.Set(max(0, u.Pending.Peek()-1))
	if !u.Waits.Peek() || ok && u.Pending.Peek() > 0 {
		return false
	}
	u.Cancel()
	if !ok || u.send == nil {
		return true
	}
	u.send()
	return false
}
