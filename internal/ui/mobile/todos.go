package mobile

import (
	"fmt"
	"strings"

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
		return st.ThreadTodos(th)
	}
	return nil
}

// todoStatusLine says what the agent is at: the item it works on, else the
// next one, else that nothing is left.
func todoStatusLine(todos []protocol.TodoItem) string {
	next := ""
	for _, td := range todos {
		if td.Status == "in_progress" {
			return td.Title
		}
		if td.Status == "pending" && next == "" {
			next = td.Title
		}
	}
	if next != "" {
		return next
	}
	if done, _ := state.TodoProgress(todos); done > 0 {
		return "All done"
	}
	return "Canceled"
}

// renderTodoStrip is the line above a chat with the progress of the agent's
// to-dos, which opens the list. It shows only if there is one.
func renderTodoStrip(st *state.AppState, s *Shell, threadID string) {
	if threadID == "" {
		return
	}
	todos := func() []protocol.TodoItem { return chatTodos(st, threadID) }
	ui.Show(func() bool { return len(todos()) > 0 }, func() {
		strip := ui.Column().Key("mobile-todo-strip").
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true), mygostyle.Background(func() mygostyle.Color { return theme.Current().Panel }))
		strip.Children(func() {
			row := ui.Row().Key("mobile-todo-open").
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(HitMin), mygostyle.Padding(0, ScreenMargin), mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).
				Role(ui.RoleButton).
				Label(func() string {
					done, total := state.TodoProgress(todos())
					return fmt.Sprintf("To-dos: %d of %d done. %s", done, total, todoStatusLine(todos()))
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
				LabelBind(Meta, func() string { return todoStatusLine(todos()) }, mygostyle.Color{}).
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
	Sheet(s.todoSheetSig, SheetSpec{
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
			// A toast is behind the sheet, so the reason shows here too.
			ui.DynamicOn(func() string {
				_ = st.Track(state.DomainThreads)
				return st.TodoSaveError(threadID)
			}, func(reason string) {
				if reason != "" {
					sheetInset().Style(mygostyle.Padding(0, ScreenMargin, 12, ScreenMargin)).Children(func() {
						Notice(theme.ToneDanger, "The change wasn't saved. "+reason)
					})
				}
			})
			// Up here, so that the keyboard doesn't cover it.
			sheetInset().Style(mygostyle.Padding(0, ScreenMargin, 12, ScreenMargin)).Children(func() { renderTodoAdd(st, threadID) })
			ui.ScrollView().Key("mobile-todo-scroll").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
				sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
					renderTodoList(st, threadID)
				})
			})
		})
	})
}

// renderTodoAdd is a button until it is tapped: a sheet focuses its first
// field, and the keyboard would cover the list each time it opens.
func renderTodoAdd(st *state.AppState, threadID string) {
	title, writing := ui.NewSignal(""), ui.NewSignal(false)
	add := func() {
		if _, ok := chatThread(st, threadID); ok && st.AddThreadTodo(threadID, title.Peek()) {
			mygo.Haptics.Light()
			title.Set("")
		}
	}
	ui.Show(writing.Get, func() {
		in := Field("mobile-todo-add", title, FieldSpec{Trailing: func() {
			ui.DynamicOn(func() bool { return strings.TrimSpace(title.Get()) == "" }, func(empty bool) {
				Button("mobile-todo-add-go", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Add", AccessLabel: "Save to-do", Disabled: empty}).OnClick(add)
			})
		}}).Placeholder("Add a to-do…").ReturnKey(ui.ReturnDone).OnSubmit(add)
		in.Label("New to-do")
		in.AutoFocus()
	}, func() {
		Button("mobile-todo-new", ButtonSpec{Variant: ButtonSecondary, Icon: "plus", Label: "Add a to-do"}).
			Style(mygostyle.Width(mygostyle.Fill)).OnClick(func() {
			mygo.Haptics.Selection()
			writing.Set(true)
		})
	})
}

func renderTodoList(st *state.AppState, threadID string) {
	type todoRow struct {
		i  int
		td protocol.TodoItem
	}
	rows := func() []todoRow {
		todos := chatTodos(st, threadID)
		out := make([]todoRow, len(todos))
		for i, td := range todos {
			out[i] = todoRow{i, td}
		}
		return out
	}
	ui.Show(func() bool { return len(rows()) == 0 }, func() {
		Label(Body, "The agent has no to-dos now.", mygostyle.Color{})
	}, func() {
		Group(func() {
			// A row stays while its status changes, so it keeps the focus.
			ui.For(rows, func(r todoRow) string {
				return fmt.Sprintf("%d/%s/%s", r.i, r.td.ID, r.td.Title)
			}, func(r todoRow) { renderTodoRow(st, threadID, r.i, r.td) })
		})
	})
}

func renderTodoRow(st *state.AppState, threadID string, i int, td protocol.TodoItem) {
	if i > 0 {
		theme.Divider().Style(mygostyle.Margin(0, 0, 0, ScreenMargin+todoBox+rowGap))
	}
	ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 4, 0, 0), mygostyle.Align(mygostyle.Start)).Children(func() {
		renderTodoTick(st, threadID, i, td)
		Button("mobile-todo-delete", ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "trash", AccessLabel: "Delete " + td.Title}).Style(mygostyle.Margin(4, 0)).OnClick(func() {
			mygo.Haptics.Light()
			st.RemoveThreadTodo(threadID, i, td)
		})
	})
}

func renderTodoTick(st *state.AppState, threadID string, i int, td protocol.TodoItem) {
	status := func() string {
		if todos := chatTodos(st, threadID); i < len(todos) {
			return todos[i].Status
		}
		return td.Status
	}
	done := func() bool { return status() == "completed" }
	row := ui.Row().Key("mobile-todo-row").
		Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.MinHeight(RowHeight), mygostyle.Padding(15, 0, 15, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Start)).
		Focusable().Role(ui.RoleCheckBox).Label(td.Title).Checked(done).
		OnClick(func() {
			mygo.Haptics.Selection()
			st.SetThreadTodoDone(threadID, i, td, !done())
		})
	PressFill(row, theme.Palette{}).Children(func() {
		ui.Row().Style(
			mygostyle.Width(todoBox), mygostyle.Height(todoBox), mygostyle.Radius(6), mygostyle.NoShrink(true),
			mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
			mygostyle.Background(func() mygostyle.Color {
				if done() {
					return theme.Current().Accent
				}
				return theme.Current().Hover
			}),
			mygostyle.BorderWidth(1),
			mygostyle.BorderColor(func() mygostyle.Color {
				if done() {
					return theme.Current().Accent
				}
				return theme.Current().TextMuted
			}),
		).Children(func() {
			ui.Show(done, func() {
				theme.Icon("checkmark", 14, mygostyle.Palette.AccentText)
			})
		})
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
			Label(Body, td.Title, mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color {
				switch status() {
				case "completed", "canceled":
					return theme.Current().TextMuted
				}
				return theme.Current().Text
			}))
			ui.Show(func() bool { return status() == "in_progress" }, func() {
				Label(Meta, "In progress", mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().AccentInk }))
			})
			ui.Show(func() bool { return status() == "canceled" }, func() {
				Label(Meta, "Canceled", mygostyle.Color{})
			})
		})
	})
}

// todoBox is the size of a to-do's check box.
const todoBox float32 = 22
