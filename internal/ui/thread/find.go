package thread

import (
	"math"
	"slices"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
)

// mark has the search in the chat mark its matches in el, which shows a text of
// a message or of a turn item.
func (ts *chatViewState) mark(el ui.Element, of, in string) {
	if ts != nil {
		ts.Find.Mark(el, of, in)
	}
}

func (ts *chatViewState) find() *chat.Find {
	if ts == nil {
		return nil
	}
	return ts.Find
}

func messageID(st *state.AppState, threadID string, e timeline.Entry) string {
	if msgs := st.MessagesFor(threadID); e.MessageIdx >= 0 && e.MessageIdx < len(msgs) {
		return msgs[e.MessageIdx].ID
	}
	return ""
}

// findOpens returns what has to be open for the chat to show a part.
func (ts *chatViewState) findOpens(p chat.FindPart) []*ui.Signal[bool] {
	switch p.Entry.Kind {
	case entryCaptainBootstrap:
		return []*ui.Signal[bool]{ts.bootstrapOpen(p.Of)}
	case entrySummaryCard:
		return []*ui.Signal[bool]{ts.summaryOpen(p.Entry.Key)}
	case entryThinking:
		return []*ui.Signal[bool]{ts.reasonOpen(p.Entry.Key)}
	case entryNotificationCard:
		if p.In == chat.FindText {
			return []*ui.Signal[bool]{ts.toolOutOpen(p.Of)}
		}
	case entryActivityCluster:
		open := []*ui.Signal[bool]{ts.clusterOpen(p.Entry.Key)}
		for _, call := range p.Under {
			open = append(open, ts.toolOutOpen(call), ts.toolOutOpen(call+"/steps"))
		}
		switch p.In {
		case chat.FindTitle, chat.FindText:
			return open
		case chat.FindThinking:
			return append(open, ts.reasonOpen("thinking-"+p.Of))
		case chat.FindOutput, chat.FindError:
			open = append(open, ts.toolOutOpen(p.Of+"/all"))
		}
		return append(open, ts.toolOutOpen(p.Of))
	}
	return nil
}

// chatPaneActive reports whether the keys of a thread's workspace are its
// chat's, rather than those of a pane beside it.
func chatPaneActive(st *state.AppState, threadID string) bool {
	st.Track(state.DomainTiles)
	l := st.Layouts[threadID]
	if l == nil || l.Root == nil {
		return true
	}
	leaf := l.Root.FindNode(l.ActivePaneID)
	if leaf == nil {
		return true
	}
	i := slices.IndexFunc(leaf.Tabs, func(t state.PaneTab) bool { return t.ID == leaf.ActiveTabID })
	return i < 0 || leaf.Tabs[i].Kind == state.PaneChat
}

// renderChatFind is the search in the chat: its keys, and its bar while it is
// open. done is called as the user closes it.
func renderChatFind(st *state.AppState, ts *chatViewState, entries func() []timeline.Entry, list func() *chat.JumpList, done func()) {
	f := ts.Find
	f.Entries, f.List, f.Names = entries, list, panes.ToolNames(st, f.Thread)
	f.Message = func(text string) string {
		_, body := protocol.SplitMessageLinkedThreads(text)
		return body
	}
	f.Row = func(p chat.FindPart) string { return p.Entry.Key }
	f.Expand = func(p chat.FindPart) func() {
		var changed []*ui.Signal[bool]
		var were []bool
		set := func(sig *ui.Signal[bool], to bool) {
			if sig.Peek() != to {
				sig.Set(to)
				changed, were = append(changed, sig), append(were, !to)
			}
		}
		for _, open := range ts.findOpens(p) {
			set(open, true)
		}
		if p.Entry.Kind == entryActivityCluster {
			for _, call := range p.Under {
				set(ts.toolOutOpen(call+"/raw"), false)
			}
			if p.In != chat.FindTitle {
				set(ts.toolOutOpen(p.Of+"/raw"), false) // The search is of the readable call.
			}
		}
		turn := p.Entry.Turn
		if turn != "" && !ui.Untrack(func() bool { return ts.Folds.Open(turn) }) {
			ts.Folds.Set(turn, true)
		} else {
			turn = ""
		}
		if changed == nil && turn == "" {
			return nil
		}
		return func() {
			if turn != "" {
				ts.Folds.Set(turn, false)
			}
			for i, sig := range changed {
				sig.Set(were[i])
			}
		}
	}
	f.Watch()

	var input *ui.TextInputElement
	type binding struct {
		mods ui.Modifiers
		key  ui.Key
		ok   bool
	}
	ui.DynamicOn(func() binding {
		st.Track(state.DomainData)
		mods, key, ok := state.ResolveShortcut(st, state.ActionChatFind)
		return binding{mods, key, ok && chatPaneActive(st, f.Thread)}
	}, func(b binding) {
		if !b.ok {
			return
		}
		ui.Shortcut(b.mods, b.key, func() {
			if st.Modal != nil || st.CommandPalette.Open {
				return
			}
			if !f.Open.Peek() {
				f.Open.Set(true)
				return
			}
			input.SetTextSelection(0, math.MaxInt)
			input.Focus()
		})
	})

	ui.Show(f.Open.Get, func() {
		next, back := ui.KeyF3, ui.Shift
		mods := ui.Modifiers(0)
		if state.ShortcutKeysMac {
			next, mods = ui.KeyG, ui.Cmd
		}
		ui.Show(func() bool { return chatPaneActive(st, f.Thread) }, func() {
			ui.Shortcut(mods, next, func() { f.Step(1) })
			ui.Shortcut(mods|back, next, func() { f.Step(-1) })
		})
		bar := ui.Column().Key("chat-find-" + f.Thread).Role(ui.RoleToolbar).Label(chat.FindInChat)
		bar.Style(
			mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true), mygostyle.Gap(theme.Space4),
			mygostyle.Padding(theme.Space6, theme.Space24),
			mygostyle.BorderWidth(0, 0, theme.HairlineWidth, 0),
			mygostyle.BorderColor(func() mygostyle.Color { return theme.Current().Hairline }),
		)
		bar.OnKey(func(k ui.KeyEvent) bool {
			if k.Key != ui.KeyEscape || k.Mods != 0 {
				return false
			}
			f.Open.Set(false)
			done()
			return true
		})
		quiet := func(text func() string) ui.Element {
			return theme.Tabular(theme.Small.Apply(ui.Text(text))).Style(
				mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted }), mygostyle.Padding(0, theme.Space4))
		}
		row := func() {
			input = theme.Field(f.Query, theme.FieldSpec{Size: theme.SizeCompact}).Placeholder(chat.FindInChat)
			input.Label(chat.FindInChat).Style(mygostyle.Width(280), mygostyle.MinWidth(120), mygostyle.Shrink(1)).OnKey(func(k ui.KeyEvent) bool {
				return k.Key != ui.KeyEscape && f.Key(k)
			})
			quiet(f.Status).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true)).Role(ui.RoleStatus)
			for _, b := range []struct {
				icon, label string
				by          int
			}{{"chevron.up", chat.FindPrevious, -1}, {"chevron.down", chat.FindNext, 1}} {
				theme.Button("chat-find-"+b.icon, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: b.icon, Tooltip: b.label}).
					Disabled(func() bool { return !f.Found() }).OnClick(func() { f.Step(b.by) })
			}
			ui.Box().Style(mygostyle.Grow(1))
			theme.Button("chat-find-close", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "xmark", Tooltip: chat.FindClose}).
				OnClick(func() {
					f.Open.Set(false)
					done()
				})
		}
		bar.Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space4)).Children(row)
			ui.Show(func() bool { return f.Note() != "" }, func() { quiet(f.Note) })
		})
		ui.Current().Post(func() { input.Focus() }) // after what else changes with it
	})
}
