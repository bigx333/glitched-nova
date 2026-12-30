package mobile

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// needsYouBarHeight is the height of needsYouBar with its hairline.
const needsYouBarHeight = HitMin + theme.HairlineWidth

// attentionThreads returns state.AppState.AttentionThreads and tracks it.
func attentionThreads(st *state.AppState) []protocol.Thread {
	_ = st.Track(state.DomainThreads, state.DomainData)
	return st.AttentionThreads()
}

// needsYouBar builds the way to the threads that wait for the user: their
// count, which opens the list, and a button that opens the next one. It is
// there while a thread other than the one on the screen waits.
func needsYouBar(st *state.AppState, s *Shell) {
	safe := ui.Current().SafeArea()
	// Where Next goes, or "" when that is the chat on the screen.
	next := func() string {
		_ = s.track()
		_ = st.Track(state.DomainThreads, state.DomainData)
		cur := s.currentChatThreadID(st)
		if id := st.NextAttentionThreadID(cur); id != cur {
			return id
		}
		return ""
	}
	ui.Show(func() bool {
		return safe.Get().Bottom <= keyboardInset && next() != ""
	}, func() {
		ui.Column().Key("mobile-needs-you-bar").Style(
			style.Width(style.Fill),
			style.NoShrink(true),
			style.Background(func() style.Color {
				p := theme.Current()
				return theme.Over(p.Tone(theme.ToneWarning).Soft, p.Panel)
			}),
		).Children(func() {
			theme.Divider()
			ink := func() style.Color { return theme.Current().Tone(theme.ToneWarning).Ink }
			label := func() string { return fmt.Sprintf("%d Needs you", len(attentionThreads(st))) }
			ui.Row().Style(style.Width(style.Fill), style.Height(HitMin), style.Align(style.Center), style.Padding(0, 6, 0, 0)).Children(func() {
				PressFill(ui.Row().Key("mobile-needs-you-open"), theme.Palette{}).
					Style(style.Grow(1), style.Basis(0), style.Height(HitMin), style.Padding(0, ScreenMargin), style.Gap(8), style.Align(style.Center)).
					Role(ui.RoleButton).
					Label(label).
					OnClick(func() {
						mygo.Haptics.Selection()
						s.setNeedsYouSheet(true)
					}).
					Children(func() {
						StatusGlyph(StatusNeedsYou)
						theme.Tabular(LabelBind(MetaStrong, label, style.Color{})).Style(style.TextColor(ink), style.SingleLine(true))
						ui.DynamicOn(ink, func(c style.Color) { theme.Icon("chevron.right", 12, c) })
					})
				Button("mobile-needs-you-next", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Next thread", AccessLabel: "Jump to next thread"}).
					OnClick(func() {
						if id := next(); id != "" {
							s.openNeedsYou(st, id)
						}
					})
			})
		})
	})
}

func (s *Shell) setNeedsYouSheet(open bool) {
	s.NeedsYouSheetOpen = open
	s.needsYouSheetSig.Set(open)
	s.touch()
}

// openNeedsYou opens a waiting thread with its card in full, also when the
// user made the card small before.
func (s *Shell) openNeedsYou(st *state.AppState, threadID string) {
	mygo.Haptics.Selection()
	delete(s.TakeoverMinimized, threadID)
	s.setNeedsYouSheet(false)
	s.openThread(st, threadID)
}

func renderNeedsYouSheet(st *state.AppState, s *Shell) {
	c := ui.Current()
	Sheet(s, s.needsYouSheetSig, SheetSpec{
		DetentsFunc: func() []float32 {
			if len(attentionThreads(st)) > 4 {
				return []float32{0.85}
			}
			return []float32{0.6}
		},
		Title: "Needs you",
	}, func() {
		ui.ScrollView().Key("mobile-needs-you-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					_ = s.track()
					_ = st.Track(state.DomainConnection) // the names of the hosts
					threads := attentionThreads(st)
					if len(threads) == 0 {
						EmptyState(theme.EmptyStateSpec{Icon: "checkmark", Title: "All caught up", Body: "No threads need you."})
						return
					}
					current := s.currentChatThreadID(st)
					Group(func() {
						for _, th := range threads {
							value := shortAgo(c.Now(), threadActivityTime(th))
							if st.IsCaptain(th) {
								value = "Captain · " + value
							}
							title, reason := threadDisplayTitle(th), st.AttentionSubtitle(th)
							GroupRow("needs-you-"+th.ID, GroupRowSpec{
								Leading:     func() { StatusGlyph(StatusNeedsYou) },
								Title:       title,
								Subtitle:    reason,
								Value:       value,
								Checked:     th.ID == current,
								AccessLabel: title + ", " + reason + ", " + value,
							}).OnClick(func() { s.openNeedsYou(st, th.ID) })
						}
					})
				})
			})
		})
	})
}

// inboxThreads returns the threads the Inbox tab sorts into its buckets: all
// but the Captains, of which only those that need the user are there, and
// those that need the user but that only their crew roster or parent has.
func inboxThreads(st *state.AppState) []protocol.Thread {
	var out []protocol.Thread
	for _, th := range st.AttentionThreads() {
		if st.IsCaptain(th) || !slices.ContainsFunc(st.Threads, func(t protocol.Thread) bool { return t.ID == th.ID }) {
			out = append(out, th)
		}
	}
	return append(out, slices.DeleteFunc(slices.Clone(st.Threads), st.IsCaptain)...)
}
