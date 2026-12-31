package mobile

import (
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
)

// findRow is the entry of the menu of the chat on screen that searches it.
func (s *Shell) findRow(st *state.AppState, th protocol.Thread) (threadMenuRow, bool) {
	v, f := s.chatView, s.find
	if f == nil || v == nil || v.threadID != th.ID || f.Thread != th.ID || s.currentChatThreadID(st) != th.ID {
		return threadMenuRow{}, false
	}
	return threadMenuRow{key: "find", title: chat.FindInChat, icon: "magnifyingglass", do: func() { f.Open.Set(true) }}, true
}

// closeFind closes the search in the chat on screen, and reports whether it was
// open.
func (s *Shell) closeFind() bool {
	if s.find == nil || !s.find.Open.Peek() {
		return false
	}
	s.find.Open.Set(false)
	return true
}

// expandFound opens what a match is inside of, and returns what closes it.
func (s *Shell) expandFound(p chat.FindPart) func() {
	var key string
	switch p.Entry.Kind {
	case timeline.KindCaptainBootstrap:
		key = "captain-bootstrap-" + p.Of
	case timeline.KindSummaryCard:
		key = "summary-" + p.Of
	case timeline.KindThinking:
		key = "reasoning-" + p.Entry.Key
	case timeline.KindNotificationCard:
		if p.In == chat.FindText {
			key = p.Of
		}
	case timeline.KindActivityCluster:
		if clusterOpen(s.ExpandedItems, p.Entry.Items) {
			return nil
		}
		setClusterOpen(s.ExpandedItems, p.Entry.Items, true)
		s.touch()
		return func() {
			setClusterOpen(s.ExpandedItems, p.Entry.Items, false)
			s.touch()
		}
	}
	if key == "" || s.ExpandedItems[key] {
		return nil
	}
	s.ExpandedItems[key] = true
	s.touch()
	return func() {
		s.ExpandedItems[key] = false
		s.touch()
	}
}

func foundRow(p chat.FindPart) string {
	switch p.Entry.Kind {
	case timeline.KindActivityCluster:
		if len(p.Under) > 0 {
			return "call-" + p.Under[0]
		}
		return "call-" + p.Of
	case timeline.KindNotificationCard, timeline.KindPlan:
		return p.Entry.Key
	}
	return entryRowKey(p.Of, p.Entry)
}

// renderChatFind is the search in the chat on screen, and its bar over the chat
// while it is open.
func renderChatFind(st *state.AppState, s *Shell, threadID string, list func() *chat.JumpList) {
	f := chat.NewFind(st, threadID)
	s.find = f
	ui.OnCleanup(func() {
		if s.find == f {
			s.find = nil
		}
	})
	f.Entries = func() []timeline.Entry {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = st.TrackThreadMessages(threadID)
		th, _ := chatThread(st, threadID)
		return timeline.Rows(st, threadID, th)
	}
	expand := func(p chat.FindPart) func() {
		undo, turn := s.expandFound(p), p.Entry.Turn
		folds := s.folds(threadID)
		if turn == "" || ui.Untrack(func() bool { return folds.Open(turn) }) {
			return undo
		}
		folds.Set(turn, true)
		return func() {
			if folds.Set(turn, false); undo != nil {
				undo()
			}
		}
	}
	f.Row, f.Expand, f.List, f.Names = foundRow, expand, list, panes.ToolNames(st, threadID)
	f.Watch()

	ui.Show(f.Open.Get, func() {
		var input *ui.TextInputElement
		ui.Column().Key("mobile-chat-find").KeepFocus().Role(ui.RoleToolbar).Label(chat.FindInChat).
			Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(4, navPad, 4, ScreenMargin)).Children(func() {
				ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
					input = Field("mobile-chat-find-in", f.Query, FieldSpec{Trailing: func() {
						LabelBind(Meta, f.Status, style.Color{}).Style(style.SingleLine(true), style.NoShrink(true), style.Padding(0, 8, 0, 0)).Role(ui.RoleStatus)
					}}).Placeholder("Find").ReturnKey(ui.ReturnSearch)
					input.Label(chat.FindInChat).OnKey(f.Key)
				})
				for _, b := range []struct {
					key, icon, label string
					by               int
				}{{"mobile-chat-find-prev", "chevron.up", chat.FindPrevious, -1}, {"mobile-chat-find-next", "chevron.down", chat.FindNext, 1}} {
					navIconButton(b.key, b.label, func() {
						theme.Icon(b.icon, IconNav, style.Palette.Text)
					}).Disabled(func() bool { return !f.Found() }).OnClick(func() {
						mygo.Haptics.Selection()
						f.Step(b.by)
					})
				}
				navIconButton("mobile-chat-find-close", chat.FindClose, func() {
					theme.Icon("xmark", IconNav, style.Palette.Text)
				}).OnClick(func() { f.Open.Set(false) })
			})
			ui.Show(func() bool { return f.Note() != "" }, func() {
				LabelBind(Meta, f.Note, style.Color{}).Style(style.MaxLines(2), style.Padding(0, ScreenMargin, 8, ScreenMargin))
			})
			theme.Divider()
		})
		ui.Current().Post(func() { input.Focus() })
	})
}

// renderFoundInCall shows the line of a call that the current match is in, if its
// row cuts that off or doesn't have it. Only the call's sheet shows all of it.
func renderFoundInCall(s *Shell, id, failed string) {
	label := func(line func() string) ui.Element {
		return LabelBind(Mono, line, style.Color{}).Style(style.SingleLine(true))
	}
	s.find.ExcerptUnder(id, label)
	s.find.Excerpt(id, func(in string) int { // characters that the row has, at least
		switch in {
		case chat.FindTitle:
			return 20
		case chat.FindError:
			return errorShown(failed)
		}
		return 0
	}, label)
}

// errorShown returns how many characters of a call's error its row has, at least.
func errorShown(s string) (n int) {
	const width = 20
	rows := errorLines
	for i, line := range strings.Split(s, "\n") {
		if rows <= 0 {
			break
		}
		long := utf8.RuneCountInString(line)
		n += min(i, 1) + min(long, rows*width)
		rows -= max(1, (long+width-1)/width)
	}
	return n
}
