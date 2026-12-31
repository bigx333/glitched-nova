package state

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// RequestsShownIn lists a chat's own requests first, then its subagents'
// (a Captain's whole crew), oldest first. Each keeps the asking thread's ID.
func (s *AppState) RequestsShownIn(threadID string) []protocol.RuntimeRequest {
	own := s.PendingRequestsFor(threadID)
	for i := range own {
		own[i].ThreadID = threadID
	}
	th, ok := s.KnownThread(threadID)
	if !ok || th.Archived {
		return own
	}
	if s.IsCaptain(*th) {
		return append(own, s.crewRequests(threadID)...)
	}
	others := s.requestsFrom(func(id string) bool { return s.subagentOf(id, threadID) })
	return append(own, others...)
}

// A side chat has a parent too. Follow only subagent links, as in SubagentTree.
func (s *AppState) subagentOf(id, parentID string) bool {
	seen := map[string]bool{parentID: true}
	for !seen[id] {
		seen[id] = true
		sub, ok := s.KnownThread(id)
		if !ok || !nestedSubagent(*sub) {
			return false
		}
		id = sub.ParentThreadID
		if id == parentID {
			return true
		}
	}
	return false
}

// ShowCards has CardOnScreen ask card while the chat that is made now is there.
// card returns the key of the request whose card that draws in full, or "".
func (s *AppState) ShowCards(card func() string) {
	c := ui.Current()
	shown := func() string {
		if !c.WindowActive().Peek() || theme.Covered(c) {
			return ""
		}
		return card()
	}
	s.cards = &shown
	ui.OnCleanup(func() {
		if s.cards == &shown {
			s.cards = nil
		}
	})
}

// shownChat is a chat that is made now.
type shownChat struct {
	threadID string
	seen     func() bool
}

// ShowChat has ThreadOnScreen know of threadID's chat while that is there.
func (s *AppState) ShowChat(threadID string) {
	c := ui.Current()
	chat := &shownChat{threadID, func() bool { return c.WindowActive().Peek() && !theme.Covered(c) }}
	s.chats = append(s.chats, chat)
	ui.OnCleanup(func() {
		s.chats = slices.DeleteFunc(s.chats, func(o *shownChat) bool { return o == chat })
	})
}

// ThreadOnScreen reports whether the user can see a thread's chat.
func (s *AppState) ThreadOnScreen(threadID string) bool {
	return slices.ContainsFunc(s.chats, func(c *shownChat) bool { return c.threadID == threadID && c.seen() })
}

// CardOnScreen returns the key of the request whose card the user can see, or "".
func (s *AppState) CardOnScreen() string {
	if s.cards == nil {
		return ""
	}
	return (*s.cards)()
}

// Only a Captain stands for other threads in Needs you. Showing a subagent's
// card in every parent chat doesn't add those parents to the list.
func (s *AppState) crewRequests(captainID string) []protocol.RuntimeRequest {
	if _, ok := s.openCaptain(captainID); !ok {
		return nil
	}
	return s.requestsFrom(func(id string) bool { return s.requestCaptain(id) == captainID })
}

func (s *AppState) requestsFrom(include func(string) bool) []protocol.RuntimeRequest {
	var out []protocol.RuntimeRequest
	for tid, reqs := range s.ActiveRequests {
		for i := range reqs {
			if reqs[i].Status != protocol.RequestStatusPending {
				continue
			}
			if !include(tid) {
				break
			}
			req := reqs[i]
			req.ThreadID = tid
			out = append(out, req)
		}
	}
	slices.SortFunc(out, func(a, b protocol.RuntimeRequest) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.Key(), b.Key()))
	})
	return out
}

// requestCaptain returns the Captain whose chat also shows threadID's
// requests: the first one up the line of threads that started it, or "".
func (s *AppState) requestCaptain(threadID string) string {
	if _, ok := s.openCaptain(threadID); ok {
		return ""
	}
	seen := make(map[string]bool)
	for id := threadID; id != "" && !seen[id]; {
		seen[id] = true
		if _, ok := s.openCaptain(id); ok {
			return id
		}
		th, known := s.CrewThread(id)
		if known && th.Archived && id == threadID {
			return ""
		}
		if _, ok := s.openCaptain(th.CaptainID); ok {
			return th.CaptainID
		}
		for i := range s.Captains {
			c := &s.Captains[i]
			if _, ok := s.openCaptain(c.ID); !ok {
				continue
			}
			listed := c.CaptainMeta != nil && slices.Contains(c.CaptainMeta.CrewIDs, id) ||
				slices.ContainsFunc(s.CaptainRosters[c.ID], func(t protocol.Thread) bool { return t.ID == id })
			if listed {
				return c.ID
			}
		}
		id = th.ParentThreadID
	}
	return ""
}

// openCaptain returns the Captain with id, unless it is archived or on a machine
// that isn't connected. The requests of its crew then show at the crew alone, so
// that none is hidden behind a Captain that can't be opened.
func (s *AppState) openCaptain(id string) (*protocol.Thread, bool) {
	if id == "" {
		return nil, false
	}
	var th *protocol.Thread
	if i := slices.IndexFunc(s.Captains, func(c protocol.Thread) bool { return c.ID == id }); i >= 0 {
		th = &s.Captains[i]
	} else if found, ok := s.FindThread(id); ok && found.Kind == protocol.ThreadKindCaptain {
		th = found
	}
	if th == nil || th.Archived {
		return nil, false
	}
	if s.IsRemoteHost(th.HostID) {
		if h, ok := s.HostByID(th.HostID); !ok || h.Status != protocol.HostStatusOnline {
			return nil, false
		}
	}
	return th, true
}

// RequestOriginLabel introduces the link to the thread that asks.
func (s *AppState) RequestOriginLabel(viewedID string) string {
	if _, ok := s.openCaptain(viewedID); ok {
		return "Crew thread"
	}
	return "Subagent"
}

// RequestOrigin says which thread asks req and where that thread runs, for a
// card shown in the chat of viewedID. It reports false in the thread's own
// chat. All of it is from Nova's records, and nothing from the request's text.
func (s *AppState) RequestOrigin(viewedID string, req protocol.RuntimeRequest) (title string, place HostPlace, elsewhere bool) {
	if req.ThreadID == "" || req.ThreadID == viewedID {
		return "", HostPlace{}, false
	}
	th, ok := s.KnownThread(req.ThreadID)
	if !ok {
		return req.ThreadID, unknownPlace("Unknown machine"), true
	}
	return cmp.Or(th.Title, "Untitled thread"), s.HostPlace(th.HostID), true
}

// crewRequestLabel says what a Captain's crew ask, when the Captain needs the
// user for nothing else.
func (s *AppState) crewRequestLabel(th protocol.Thread) string {
	if s.NeedsYouItself(th) {
		return ""
	}
	reqs := s.crewRequests(th.ID)
	if len(reqs) == 0 {
		return ""
	}
	who, _, _ := s.RequestOrigin(th.ID, reqs[0])
	label := "Crew: " + who
	if title := s.PendingRequestTitle(reqs[0].ThreadID); title != "" {
		label += " · " + title
	}
	if n := len(reqs) - 1; n > 0 {
		label += fmt.Sprintf(" (+%d more)", n)
	}
	return label
}

// CaptainStandsFor reports whether a Captain needs the user in place of the
// crew thread threadID, whose requests its chat shows.
func (s *AppState) CaptainStandsFor(threadID string) bool {
	return len(s.PendingRequestsFor(threadID)) > 0 && s.requestCaptain(threadID) != ""
}
