package mobile

import (
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/timeline"
)

// chatView is what the contents need of the chat on screen. Everything but
// visible and atEnd is tracked.
type chatView struct {
	threadID string
	visible  func() (first, last int) // rows, without last
	atEnd    func() bool
	keys     func() []string // of the rows
	earlier  earlierMessages
	gone     bool // the list is no longer there
}

// chatContents is the sheet with the messages of a long chat to jump to. It
// belongs to one view of the chat and closes with it.
type chatContents struct {
	open *ui.Signal[bool]
	view *ui.Signal[*chatView]
	of   *ui.Signal[contextTarget]
	role *ui.Signal[thread.ContentsRole]
	at   []thread.ContentsItem // the message on screen as it opened and those above it
}

func newChatContents() *chatContents {
	return &chatContents{open: ui.NewSignal(false), view: ui.NewSignal[*chatView](nil), of: ui.NewSignal(contextTarget{}), role: ui.NewSignal(thread.ContentsUser)}
}

// contentsItems are the messages of a chat that have a row there. Their EntryIdx
// is the number of that row.
func contentsItems(st *state.AppState, v *chatView) []thread.ContentsItem {
	_ = st.Track(state.DomainThreads, state.DomainData)
	_ = st.TrackThreadRows(v.threadID)
	th, _ := chatThread(st, v.threadID)
	items := thread.ChatContents(timeline.Build(st, v.threadID, th), st.MessagesFor(v.threadID))
	rows := map[string]int{}
	for i, key := range v.keys() {
		rows[key] = i
	}
	shown := items[:0]
	for _, it := range items {
		if row, ok := rows[messageRowKey(it.MessageID)]; ok {
			it.EntryIdx = row
			shown = append(shown, it)
		}
	}
	return shown
}

// contentsRow is the entry of the menu of the chat on screen for its contents.
// A short chat has none.
func (s *Shell) contentsRow(st *state.AppState, th protocol.Thread) (threadMenuRow, bool) {
	v := s.chatView
	if v == nil || v.threadID != th.ID || s.currentChatThreadID(st) != th.ID {
		return threadMenuRow{}, false
	}
	if !st.HasEarlierMessages(th.ID) && !thread.HasContents(contentsItems(st, v)) {
		return threadMenuRow{}, false
	}
	return threadMenuRow{key: "contents", title: "Contents", icon: "text.alignleft", do: func() { s.openContents(st, v) }}, true
}

func (s *Shell) openContents(st *state.AppState, v *chatView) {
	if v.gone {
		return
	}
	items := contentsItems(st, v)
	first, last := v.visible()
	s.contents.at = items[:thread.ActiveContents(items, first, last-1, v.atEnd())+1]
	role := thread.ContentsUser
	if len(thread.ContentsByRole(items, role)) == 0 {
		role = thread.ContentsAgent
	}
	s.contents.role.Set(role)
	s.contents.view.Set(v)
	s.contents.of.Set(contextTarget{v.threadID, st.HubEpoch()})
	s.contents.open.Set(true)
}

type contentsLine struct {
	id, label         string
	first, last, here bool
}

// renderContentsSheet lists the messages of the chat that it was opened in, the
// user's or the agent's. A tap goes to one. It closes like the context sheet.
func renderContentsSheet(st *state.AppState, s *Shell) {
	c := s.contents
	closeWhenLeft(st, s, c.open, c.of)
	Sheet(s, c.open, SheetSpec{Detents: []float32{0.78}, Title: "Contents"}, func() {
		ui.DynamicOn(c.view.Get, func(v *chatView) { renderContents(st, c, v) })
	})
}

func renderContents(st *state.AppState, c *chatContents, v *chatView) {
	if v == nil {
		return
	}
	items := ui.NewMemoFunc(func() []thread.ContentsItem { return contentsItems(st, v) }, slices.Equal)
	live := thread.LiveContents(st, v.threadID)
	shownRole := ui.NewMemo(func() thread.ContentsRole {
		if len(thread.ContentsByRole(items.Get(), thread.ContentsAgent)) == 0 {
			return thread.ContentsUser // without a tab to leave the agent's
		}
		return c.role.Get()
	})
	ui.Dynamic(func() {
		role := shownRole.Get()
		sheetInset().Style(style.Gap(12), style.Padding(0, ScreenMargin, 12, ScreenMargin)).Children(func() {
			ui.Show(func() bool { return len(thread.ContentsByRole(items.Get(), thread.ContentsAgent)) > 0 }, func() {
				Segmented("mobile-contents-role", int(role), []Segment{{Label: "Your messages"}, {Label: "Agent messages"}}, func(i int) {
					c.role.Set(thread.ContentsRole(i))
				})
			})
			renderContentsEarlier(st, v)
		})
		here := thread.NearestContents(c.at, len(c.at)-1, role)
		lines := ui.NewMemoFunc(func() []contentsLine {
			of := thread.ContentsByRole(items.Get(), role)
			out := make([]contentsLine, len(of))
			for i, it := range of {
				label := it.Label
				if l := live.Get(); l.MessageID == it.MessageID {
					label = l.Label
				}
				out[i] = contentsLine{it.MessageID, label, i == 0, i == len(of)-1, it.MessageID == here}
			}
			return out
		}, slices.Equal)
		ui.Show(func() bool { return len(lines.Get()) == 0 }, func() {
			sheetInset().Children(func() {
				Label(Body, "None of the loaded messages are yours.", style.Color{}).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
			})
		})
		list := ui.List(lines.Get, func(l contentsLine) string { return l.id }, func(l contentsLine, _ ui.ListRow) {
			cardRow(ui.Column(), l.first, l.last).Children(func() {
				if !l.first {
					theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin))
				}
				GroupRow("mobile-contents-"+l.id, GroupRowSpec{Title: l.label, Wrap: true, Checked: l.here}).OnClick(func() {
					mygo.Haptics.Selection()
					c.open.Set(false)
					if v.gone {
						return
					}
					st.JumpToMessage(v.threadID, l.id)
				})
			})
		})
		list.Key("mobile-contents-list").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin))
		if at := slices.IndexFunc(ui.Untrack(lines.Get), func(l contentsLine) bool { return l.here }); at >= 0 {
			list.ScrollTo(at, style.Center)
		}
	})
}

// renderContentsEarlier says that the contents go further back than what is
// loaded, and loads more of the chat.
func renderContentsEarlier(st *state.AppState, v *chatView) {
	ui.Show(func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = st.TrackThreadMessages(v.threadID)
		return st.HasEarlierMessages(v.threadID)
	}, func() {
		ui.Dynamic(func() {
			spec := ButtonSpec{Variant: ButtonTonal, Label: "Load earlier messages"}
			why := v.earlier.failed()
			if why != "" {
				spec.Label = "Try again"
				ui.Column().Style(style.Width(style.Fill)).Children(func() {
					Label(Meta, "Earlier messages couldn't be loaded", theme.Roles.Text)
					Label(Meta, why, theme.Roles.TextSecondary).Style(style.MaxLines(3))
				})
			}
			if v.earlier.loading() {
				spec.Label, spec.Loading, spec.Disabled = "Loading earlier messages…", true, true
			}
			Button("mobile-contents-earlier", spec).Style(style.Width(style.Fill)).OnClick(func() {
				if !v.gone {
					v.earlier.load()
				}
			})
		})
	})
}
