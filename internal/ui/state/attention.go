package state

import (
	"slices"

	"glitched-nova/internal/protocol"
)

// IsCaptain reports whether th is a Captain.
func (s *AppState) IsCaptain(th protocol.Thread) bool {
	if th.Kind == protocol.ThreadKindCaptain {
		return true
	}
	return s != nil && th.ID != "" &&
		slices.ContainsFunc(s.Captains, func(c protocol.Thread) bool { return c.ID == th.ID })
}

// AttentionSubtitle is what th asks of the user, after the place it runs in
// when lists mark that. The place is first, as a long request is cut short.
func (s *AppState) AttentionSubtitle(th protocol.Thread) string {
	if place, marked := s.ThreadPlace(th); marked {
		return place.NamedLabel() + " · " + s.AttentionLabel(th)
	}
	return s.AttentionLabel(th)
}

// NextAttentionThreadID returns the thread after currentID in
// AttentionThreads, wrapping around, or the first when currentID is not in it.
// It returns "" when no thread needs the user.
func (s *AppState) NextAttentionThreadID(currentID string) string {
	queue := s.AttentionThreads()
	if len(queue) == 0 {
		return ""
	}
	i := slices.IndexFunc(queue, func(th protocol.Thread) bool { return th.ID == currentID })
	return queue[(i+1)%len(queue)].ID
}
