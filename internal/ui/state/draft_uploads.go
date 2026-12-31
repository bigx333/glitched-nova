package state

import (
	"cmp"
	"strings"

	"github.com/egoist/mygo/ui"
)

// DraftUploads are the uploads of a chat's draft, and the send that waits for
// them. It outlives the composer that began them: the draft stays where it is
// until they end, and then goes once.
type DraftUploads struct {
	Hub, Chat string // whose draft it is by now; none if it isn't kept
	joined    *DraftUploads

	Pending *ui.Signal[int]  // queued or in flight
	Waits   *ui.Signal[bool] // The user sent it already.
	Text    string           // the draft as it was sent; another text is no longer what the user sent
	// Delivery is "steer", "queue", or "" for what the setting says then.
	Delivery string

	send  func() // while it waits
	owner any
}

func NewDraftUploads() *DraftUploads {
	return &DraftUploads{Pending: ui.NewSignal(0), Waits: ui.NewSignal(false)}
}

// DraftUploads are those of the draft of chat, for every composer that shows it.
func (s *AppState) DraftUploads(hubID, chat string) *DraftUploads {
	s.moveDrafts()
	key := s.DraftKeyNow(DraftKey(cmp.Or(hubID, s.ActiveHub.Key()), chat), s.ActiveHub.Key())
	u := s.draftUploads[key]
	if u == nil {
		if s.draftUploads == nil {
			s.draftUploads = make(map[string]*DraftUploads)
		}
		u = NewDraftUploads()
		u.Hub, u.Chat, _ = strings.Cut(key, " ")
		s.draftUploads[key] = u
	}
	return u
}

// UploadsNow are the uploads that u, those of a draft, are part of by now.
func (s *AppState) UploadsNow(u *DraftUploads) *DraftUploads {
	if u.Chat == "" {
		return u // The draft isn't kept.
	}
	s.moveDrafts()
	for u.joined != nil {
		u = u.joined
	}
	return u
}

// MoveDraftUploads has u go along with its draft, which goes to chat, and
// returns the uploads of the draft there.
func (s *AppState) MoveDraftUploads(u *DraftUploads, chat string) *DraftUploads {
	u = s.UploadsNow(u)
	s.moveUploads(DraftKey(u.Hub, u.Chat), DraftKey(u.Hub, chat))
	return s.DraftUploads(u.Hub, chat)
}

// moveUploads has those of the draft under from go along with it to to.
func (s *AppState) moveUploads(from, to string) {
	u := s.draftUploads[from]
	if u == nil {
		return
	}
	delete(s.draftUploads, from)
	there := s.draftUploads[to]
	if there == nil {
		there = NewDraftUploads()
		there.Hub, there.Chat, _ = strings.Cut(to, " ")
		s.draftUploads[to] = there
	}
	u.join(there)
}

func (u *DraftUploads) join(there *DraftUploads) {
	there.Pending.Set(there.Pending.Peek() + u.Pending.Peek())
	u.Pending.Set(0)
	u.Cancel()
	u.joined = there
}

// Wait sends the draft, which holds text, once its uploads have ended.
func (u *DraftUploads) Wait(text, delivery string) {
	u.Text, u.Delivery = text, delivery
	u.Waits.Set(true)
}

// SendBy has owner, the composer that shows the draft or did last, send it.
func (u *DraftUploads) SendBy(owner any, send func()) { u.owner, u.send = owner, send }

// SentBy reports whether the draft waits for owner to send it.
func (u *DraftUploads) SentBy(owner any) bool { return u.Waits.Peek() && u.owner == owner }

// Cancel leaves the draft unsent.
func (u *DraftUploads) Cancel() {
	u.owner, u.send = nil, nil
	u.Waits.Set(false)
}

// Done ends one upload, and sends what waits for the last. If the draft didn't
// get the file, it isn't sent, and Done says so.
func (u *DraftUploads) Done(ok bool) (notSent bool) {
	u.Pending.Set(max(0, u.Pending.Peek()-1))
	if !u.Waits.Peek() || ok && u.Pending.Peek() > 0 {
		return false
	}
	send := u.send
	u.Cancel()
	if !ok || send == nil {
		return true
	}
	send()
	return false
}
