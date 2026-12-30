package mobile

import (
	"cmp"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// place is what the user is looking at. Back leads to the places before it.
type place struct {
	tab       int
	page      PageRef // on More
	issue     string
	thread    string // over the others
	composing bool   // a new thread, over the others
	last      string // the chat of the Chat tab
}

// root says that the place is a tab itself, with nothing opened on it.
func (p place) root() bool {
	return p.page == PageRef{} && p.issue == "" && p.thread == "" && !p.composing
}

// shows says that the place is a page of the thread, with nothing over it.
func (p place) shows(threadID string) bool {
	return p.page.thread() == threadID && p.issue == "" && p.thread == "" && !p.composing
}

type visited struct {
	place
	scroll *ui.ScrollState
	picks  draftPicks // of a new chat
	put    bool       // its chat was archived already, and said so
}

// newChat says that the place is the screen of a new chat.
func (p place) newChat() bool { return p.composing || p.tab == TabChat && p.root() && p.last == "" }

func (s *Shell) currentPlace(st *state.AppState) place {
	p := place{tab: s.ActiveTab, issue: s.issues.open.Get(), thread: s.ActiveThreadID}
	p.composing = s.ComposingNew && p.thread == ""
	if p.tab == TabMore && findPage(s.Page.Key) != nil {
		p.page = s.Page
	}
	if p.tab == TabChat && p.root() {
		p.last = s.chatTabThreadID(st)
	}
	return p
}

// followPlace notes where the user went, whatever led there: a tap, a link or
// a notification. What opens over a place adds to the way back; a tab begins
// anew.
func (s *Shell) followPlace(st *state.AppState) {
	now, was, scroll := s.currentPlace(st), s.at, s.scroll
	if s.placed && now == was {
		return
	}
	first, picks := !s.placed, s.picks()
	if s.replaced != nil {
		picks, s.replaced = *s.replaced, nil
	}
	s.at, s.placed, s.scroll, s.returned = now, true, nil, false
	switch {
	case now.root():
		s.trail = nil
	case first:
	case was.thread != now.thread && st.LaunchedThread(was.thread) == now.thread:
		// The launch became this chat.
	default:
		if (was.thread != "" || was.last != "") && scroll != nil && scroll.Y() >= scroll.MaxY()-1 {
			scroll = nil // a chat left at its end opens there, with what is new
		}
		s.trail = append(s.trail, visited{was, scroll, picks, s.seen != "" && s.seen == cmp.Or(was.thread, was.last)})
	}
}

// openSent opens the chat that the new thread became. Back doesn't lead to that
// screen again, and the next new thread doesn't start with what it picked.
func (s *Shell) openSent(st *state.AppState, id string) {
	s.followPlace(st)
	if s.at.composing {
		s.at.composing, s.at.thread, s.scroll, s.returned = false, id, nil, false
	}
	s.openThread(st, id)
	s.followPlace(st)
	if n := len(s.trail); n > 0 {
		s.trail[n-1].picks = s.picks()
	}
}

// screenScroll is the scroll state of the place that is shown: where it was
// left if the user came back to it.
func (s *Shell) screenScroll(st *state.AppState) *ui.ScrollState {
	ui.Untrack(func() bool { s.followPlace(st); return true })
	if s.scroll == nil {
		s.scroll = ui.NewScrollState()
	}
	return s.scroll
}

// goBack leads to where the user came from, or to the tab if that isn't known.
func (s *Shell) goBack(st *state.AppState) { s.goBackOr(st, s.ActiveTab) }

func (s *Shell) goBackOr(st *state.AppState, tab int) {
	s.followPlace(st)
	to, known := visited{place: place{tab: tab}}, false
	if s.at.issue != "" && s.at.thread != "" {
		to.issue = s.at.issue // still open under the chat
	}
	if tab == TabChat && s.at.thread != "" {
		to.tab = TabInbox // the Chat tab shows the same chat
	}
	archived := func(id string) bool {
		th, ok := chatThread(st, id)
		return ok && th.Archived
	}
	for len(s.trail) > 0 {
		last := s.trail[len(s.trail)-1]
		s.trail = s.trail[:len(s.trail)-1]
		if last.thread != "" {
			id := st.LaunchedThread(last.thread)
			if id == "" || state.IsPendingLaunchID(id) && st.PendingLaunch(id) == nil || archived(id) && !last.put {
				continue // the launch was dismissed, or the chat put away
			}
			last.thread = id
		}
		if pg := findPage(last.page.Key); last.page.ID != "" && pg != nil && pg.HasItem != nil && !pg.HasItem(st, s, last.page.ID) {
			continue // it was removed, or the form is done
		}
		if archived(last.last) && !last.put {
			last.last = ""
		}
		if last.tab == TabChat && last.root() {
			s.LastThreadID = last.last // none for a new thread
		}
		to, known = last, true
		break
	}
	s.ActiveTab, s.Page, s.ActiveThreadID, s.ComposingNew = to.tab, to.page, to.thread, to.composing
	if to.thread != "" {
		s.LastThreadID = to.thread
	}
	if chat := s.currentChatThreadID(st); chat != "" {
		s.takeSettings(st, chat)
	} else if known && to.newChat() {
		s.setPicks(to.picks)
	}
	s.at, s.scroll, s.returned = to.place, to.scroll, to.scroll != nil
	s.issues.open.Set(to.issue)
	s.activeTabSig.Set(to.tab)
	s.pageSig.Set(to.page)
	s.touch()
}

// forgetThread drops a deleted chat and its pages from the way back, and leaves
// such a page if it is shown.
func (s *Shell) forgetThread(st *state.AppState, id string) {
	if id == "" {
		return
	}
	if s.LastThreadID == id {
		s.LastThreadID = ""
	}
	s.followPlace(st)
	for i := range s.trail {
		if s.trail[i].last == id {
			s.trail[i].last = "" // The Chat tab has a new chat.
		}
	}
	shown := s.at.shows(id)
	s.trail = slices.DeleteFunc(s.trail, func(v visited) bool { return st.LaunchedThread(v.thread) == id || v.shows(id) })
	if shown {
		s.goBack(st)
	}
	// What was opened over such a page stays, without the page under it.
	for i := range s.trail {
		if s.trail[i].page.thread() == id {
			s.trail[i].page = PageRef{}
		}
	}
	if s.at.page.thread() == id {
		s.at.page, s.Page = PageRef{}, PageRef{}
		s.pageSig.Set(s.Page)
	}
}

// leaveThread leaves a chat that was archived or deleted, if it is shown.
func (s *Shell) leaveThread(st *state.AppState, id string, captain bool) {
	if s.LastThreadID == id {
		s.LastThreadID = ""
	}
	if s.ActiveThreadID == id {
		s.goBackOr(st, listTab(captain))
	}
	s.touch()
}

// openTab shows a tab itself, without what was open on it.
func (s *Shell) openTab(tab int) {
	s.ActiveTab, s.Page = tab, PageRef{}
	s.activeTabSig.Set(tab)
	s.pageSig.Set(PageRef{})
	s.touch()
}

// backButton builds the back button of a nav bar, for Android's back too,
// which comes as Escape.
func backButton(st *state.AppState, s *Shell, key string) {
	goBack := func() {
		mygo.Haptics.Selection()
		s.goBack(st)
	}
	ui.Shortcut(0, ui.KeyEscape, func() {
		if !s.anySheetOpen() && st.Modal == nil {
			goBack()
		}
	})
	navIconButton(key, "Back", func() {
		theme.Icon("chevron.left", IconNav, style.Palette.Text)
	}).OnClick(goBack)
}
