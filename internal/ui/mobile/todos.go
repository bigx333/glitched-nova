package mobile

import (
	"fmt"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// chatTodos returns the to-do list of the thread's agent.
func chatTodos(st *state.AppState, threadID string) []protocol.TodoItem {
	_ = st.Track(state.DomainThreads)
	if th, ok := chatThread(st, threadID); ok {
		return th.Todos
	}
	return nil
}

// todoStatusLine says what the agent of the thread is at.
func todoStatusLine(st *state.AppState, threadID string) string {
	th, ok := chatThread(st, threadID)
	return state.TodoLine(chatTodos(st, threadID), ok && th.AtWork())
}

// renderTodoStrip is the line above a chat with the progress of the agent's
// to-dos, which opens the list. It shows only while something is left; the
// thread menu always has the list.
func renderTodoStrip(st *state.AppState, s *Shell, threadID string) {
	if threadID == "" {
		return
	}
	todos := func() []protocol.TodoItem { return chatTodos(st, threadID) }
	ui.Show(func() bool { return state.TodosLeft(todos()) }, func() {
		strip := ui.Column().Key("mobile-todo-strip").
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true), mygostyle.Background(func() mygostyle.Color { return theme.Current().Panel }))
		strip.Children(func() {
			row := ui.Row().Key("mobile-todo-open").
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(HitMin), mygostyle.Padding(0, ScreenMargin), mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).
				Role(ui.RoleButton).
				Label(func() string {
					done, total := state.TodoProgress(todos())
					return fmt.Sprintf("To-dos: %d of %d done. %s", done, total, todoStatusLine(st, threadID))
				}).
				OnClick(func() {
					mygo.Haptics.Selection()
					s.openTodos(st, threadID)
				})
			PressFill(row, theme.Palette{}).Children(func() {
				Label(MetaStrong, "To-dos", mygostyle.Color{}).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				theme.Tabular(LabelBind(Meta, func() string {
					done, total := state.TodoProgress(todos())
					return fmt.Sprintf("%d/%d", done, total)
				}, mygostyle.Color{})).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				LabelBind(Meta, func() string { return todoStatusLine(st, threadID) }, mygostyle.Color{}).
					Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }), mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				theme.Icon("chevron.right", 13, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
			})
			theme.Divider()
		})
	})
}

// openTodos shows the to-dos of a thread over its chat.
func (s *Shell) openTodos(st *state.AppState, threadID string) {
	if s.currentChatThreadID(st) != threadID {
		s.openThread(st, threadID)
	}
	s.TodoSheetOpen = true
	s.todoSheetSig.Set(true)
}

// renderTodoSheet is the whole to-do list of the open chat's agent.
func renderTodoSheet(st *state.AppState, s *Shell) {
	Sheet(s, s.todoSheetSig, SheetSpec{
		// One height at a time: at a lower rest, a sheet's end is off the screen.
		DetentsFunc: func() []float32 {
			_ = s.track()
			if len(chatTodos(st, s.currentChatThreadID(st))) > 6 {
				return []float32{0.85}
			}
			return []float32{0.6}
		},
		Title: "To-dos",
	}, func() {
		ui.DynamicOn(func() string {
			_ = s.track()
			_ = st.Track(state.DomainThreads)
			return s.currentChatThreadID(st)
		}, func(threadID string) {
			ui.ScrollView().Key("mobile-todo-scroll").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
				sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
					renderTodoList(st, threadID)
				})
			})
		})
	})
}

// renderTodoList shows the agent's own list. It is the agent's to change.
func renderTodoList(st *state.AppState, threadID string) {
	ui.Dynamic(func() {
		todos := chatTodos(st, threadID)
		if len(todos) == 0 {
			Label(Body, "The agent has no to-dos now.", mygostyle.Color{})
			return
		}
		th, ok := chatThread(st, threadID)
		atWork := ok && th.AtWork()
		Group(func() {
			for i, td := range todos {
				if i > 0 {
					theme.Divider().Style(mygostyle.Margin(0, 0, 0, ScreenMargin+todoMark+rowGap))
				}
				renderTodoRow(i, td, atWork)
			}
		})
	})
}

func renderTodoRow(i int, td protocol.TodoItem, atWork bool) {
	icon, word := state.TodoMark(td.Status, atWork)
	over := word == "Done" || word == "Canceled"
	ui.Row().Key(fmt.Sprint("mobile-todo-row-", i)).Role(ui.RoleListItem).Label(td.Title+", "+word).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(RowHeight), mygostyle.Padding(15, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Start)).
		Children(func() {
			tint := mygostyle.Palette.TextMuted
			if word == "In progress" {
				tint = mygostyle.Palette.Accent
			}
			theme.Icon(icon, todoMark, tint).Style(mygostyle.NoShrink(true))
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
				Label(Body, td.Title, mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color {
					if over {
						return theme.Current().TextMuted
					}
					return theme.Current().Text
				}))
				if word == "In progress" || word == "Canceled" {
					Label(Meta, word, mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color {
						if over {
							return theme.Current().TextMuted
						}
						return theme.Current().AccentInk
					}))
				}
			})
		})
}

// todoMark is the size of the icon with a to-do's status.
const todoMark float32 = 20
