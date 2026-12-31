package mobile

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// From besideMin on, as on a tablet, the Inbox stays beside an open chat. It is
// besideWidth wide.
const besideMin, besideWidth float32 = 700, 320

// listBeside reports whether the Inbox is beside the chat.
func (s *Shell) listBeside() bool { return s.beside != nil && s.beside() }

// mainWidth is how wide the screen is without the list beside it.
func (s *Shell) mainWidth() func() float32 {
	size := ui.Current().Size()
	return func() float32 {
		if s.listBeside() {
			return size.Get().Width - besideWidth
		}
		return size.Get().Width
	}
}

func renderInboxBeside(st *state.AppState, s *Shell) {
	ui.Row().Key("mobile-beside").Style(style.Width(besideWidth), style.Height(style.Fill), style.NoShrink(true)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
			navBar("mobile-beside-header", func() float32 { return besideWidth }, func() string { return "Inbox" }, func() {
				ui.Show(func() bool { return usageReported(st) }, func() {
					renderUsageButton(st, s, func() float32 { return besideWidth - 2*(navPad+navGap) - navTextWidth(NavTitle, "Inbox") })
				})
			}, func(func() float32) {})
			ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() { renderInboxTab(st, s) })
		})
		theme.VerticalDivider()
	})
}

// openFromList opens a chat of the Inbox. With the list beside a chat it takes that
// one's place: back doesn't lead through all chats that were looked at.
func (s *Shell) openFromList(st *state.AppState, id string) {
	s.followPlace(st)
	switch {
	case !s.listBeside():
		s.openThread(st, id)
	case s.currentChatThreadID(st) == id:
		return
	case s.at.thread != "":
		s.at.thread, s.scroll = id, nil
		s.openThread(st, id)
	case s.at.tab == TabChat && s.at.root():
		s.openThread(st, id)
		s.ActiveThreadID = "" // The tab shows it.
	default:
		s.openThread(st, id)
	}
	s.followPlace(st)
}

// markOnScreen marks the row of the chat that is beside the list.
func (s *Shell) markOnScreen(st *state.AppState, row ui.Element, id string) {
	onScreen := func() bool {
		_ = s.track()
		_ = st.Track(state.DomainThreads)
		return s.listBeside() && s.currentChatThreadID(st) == id
	}
	row.AccessSelected(onScreen).Style(style.Dynamic(func() style.Attr {
		if onScreen() {
			return style.Background(theme.Current().Active)
		}
		return style.Of()
	}))
}
