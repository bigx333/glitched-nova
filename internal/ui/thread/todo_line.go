package thread

import (
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderTodoLine is the line above the composer with the progress of the
// agent's to-dos. It opens the list, and shows only while something is left.
func renderTodoLine(st *state.AppState, threadID string) {
	c := ui.Current()
	pFn := func() theme.Palette {
		st.Track(state.DomainTheme)
		return threadPaletteCtx(c, st)
	}
	thread := func() protocol.Thread {
		st.Track(state.DomainData, state.DomainThreads)
		if th, ok := st.KnownThread(threadID); ok { // Also crew known only from its Captain's roster.
			return *th
		}
		return protocol.Thread{}
	}
	count := func() string {
		done, total := state.TodoProgress(thread().Todos)
		return fmt.Sprintf("%d/%d", done, total)
	}
	line := func() string {
		th := thread()
		return state.TodoLine(th.Todos, th.AtWork())
	}
	ui.Show(func() bool {
		done, total := state.TodoProgress(thread().Todos)
		return total > done
	}, func() {
		row := ui.ButtonBase().Key("chat-todos-" + threadID).
			Label(func() string {
				done, total := state.TodoProgress(thread().Todos)
				return fmt.Sprintf("To-dos: %d of %d done. %s", done, total, line())
			}).
			OnClick(func() { st.OpenPaneTab(threadID, "", state.PaneTab{Kind: state.PaneOverview}) })
		row.Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space8), style.Gap(theme.Space8),
			style.Align(style.Center), style.Justify(style.Start), style.Radius(theme.RowRadius), style.NoShrink(true), style.Cursor(style.CursorPointer),
			style.Dynamic(func() style.Attr { return style.Hover(style.Background(pFn().Hover)) }), theme.RowFade)
		row.Children(func() {
			text := func(ts theme.TextStyle, s func() string, ink func(theme.Palette) style.Color) ui.Element {
				return ts.Apply(ui.Text(s)).Style(style.TextColor(func() style.Color { return ink(pFn()) }), style.SingleLine(true))
			}
			text(theme.SmallStrong, func() string { return "To-dos" }, func(p theme.Palette) style.Color { return p.Text }).Style(style.NoShrink(true))
			theme.Tabular(text(theme.Small, count, func(p theme.Palette) style.Color { return p.TextMuted })).Style(style.NoShrink(true))
			text(theme.Small, line, func(p theme.Palette) style.Color { return p.TextSecondary }).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
			theme.Icon("chevron.right", 11, style.Palette.TextMuted).Style(style.NoShrink(true))
		})
	})
}
