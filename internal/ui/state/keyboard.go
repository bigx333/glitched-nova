package state

import "time"

// keyboardPlace is something to type in: the composer of a thread, or with a
// tab the terminal of that Shell tab. The zero one is a new thread's composer.
type keyboardPlace struct{ thread, tab string }

// keyboardAsk is what was opened last and has yet to get the keyboard. Whatever
// opens something asks here, and the view takes it once it can be typed in.
type keyboardAsk struct {
	place keyboardPlace
	open  bool
	now   bool // also out of another field: the user moved there with the keyboard, or a dialog has it until it closes
}

func (s *AppState) askKeyboard(p keyboardPlace) {
	s.keyboard = keyboardAsk{}
	if p.tab == "" && p.thread != "" && len(s.RequestsShownIn(p.thread)) > 0 {
		return // The card's keys work at once.
	}
	s.keyboard = keyboardAsk{place: p, open: true, now: s.byKeyboard || s.DialogOpen()}
}

// askKeyboardFor asks for what route has to type in, if anything.
func (s *AppState) askKeyboardFor(route Route) {
	switch route.Kind {
	case RouteNew:
		s.askKeyboard(keyboardPlace{})
	case RouteThread:
		s.askKeyboard(keyboardPlace{thread: route.ID}) // Never a Shell, which would run a message.
	default:
		s.keyboard = keyboardAsk{}
	}
}

// CardAnswered gives the keyboard back to the composer of threadID once the user has
// answered the last card above it, at now. inCard says that they were typing in the card.
func (s *AppState) CardAnswered(threadID string, now time.Time, inCard bool) {
	s.cardAnswered.thread, s.cardAnswered.at = threadID, now
	if s.askKeyboard(keyboardPlace{thread: threadID}); s.keyboard.open {
		s.keyboard.now = s.keyboard.now || inCard
		s.Touch(DomainData)
	}
}

// LastCardAnswer is when the user last answered a card in the chat of threadID. A key
// pressed right after it was for that card, too.
func (s *AppState) LastCardAnswer(threadID string) (at time.Time) {
	if s.cardAnswered.thread == threadID {
		at = s.cardAnswered.at
	}
	return at
}

// askKeyboardForTab asks for a pane's tab that was opened in the thread that
// shows.
func (s *AppState) askKeyboardForTab(threadID string, tab PaneTab) {
	if r := s.ActiveRoute(); r.Kind != RouteThread || r.ID != threadID {
		return
	}
	switch tab.Kind {
	case PaneShell:
		s.askKeyboard(keyboardPlace{thread: threadID, tab: tab.ID})
	case PaneChat:
		s.askKeyboard(keyboardPlace{thread: threadID})
	}
}

// takeKeyboard reports whether p is to have the keyboard now, once. An open
// dialog keeps it until it closes, and so does a field that the user types in,
// unless they left that with the keyboard.
func (s *AppState) takeKeyboard(p keyboardPlace) bool {
	ask := s.keyboard
	if !ask.open || ask.place != p || s.DialogOpen() {
		return false
	}
	s.keyboard = keyboardAsk{}
	return ask.now || s.Typing == nil || !s.Typing()
}

// ByKeyboard runs what a shortcut or the command palette does.
func (s *AppState) ByKeyboard(do func()) {
	s.byKeyboard = true
	defer func() { s.byKeyboard = false }()
	do()
}

// DialogOpen reports whether a dialog covers the window.
func (s *AppState) DialogOpen() bool {
	return s.CommandPalette.Open || s.ShowNewCaptainModal || s.AddProjectModal.Open || s.Modal != nil
}
