package mobile

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
	"glitched-nova/internal/ui/theme"
)

// renderShellMenuButton opens the menu of a shell that is attached.
func renderShellMenuButton(u *shellsUI, sh *phoneShell) {
	ui.Show(sh.attached, func() {
		navIconButton("mobile-shell-more", "Shell menu", func() {
			theme.Icon("ellipsis", IconNav, style.Palette.Text)
		}).OnClick(func() {
			mygo.Haptics.Selection()
			u.menu.Set(true)
		})
	})
}

func (sh *phoneShell) attached() bool { return sh.Term.Get() != nil && !sh.Exited.Get() }

// renderShellMenu has what the desktop's shell has beside Find. It closes when
// the shell is left or its link ends.
func renderShellMenu(st *state.AppState, s *Shell, u *shellsUI, item string, sh *phoneShell) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	ui.OnCleanup(func() { u.menu.Set(false) })
	ui.Watch(sh.attached, func(now, _ bool) {
		if !now {
			u.menu.Set(false)
		}
	})
	Sheet(u.menu, SheetSpec{Label: "Shell menu", DetentsFunc: func() []float32 {
		height := sheetGrabberHeight + RowHeight + RowHeightTwoLine + sheetScrollBottom + safe.Get().Bottom
		return []float32{min(height/max(window.Get().Height, 1), 0.9)}
	}}, func() {
		sheetInset().Children(func() {
			Group(func() {
				row := func(key, icon, title, subtitle string, do func()) {
					GroupRow("mobile-shell-"+key, GroupRowSpec{Leading: func() { IconTile(icon, nil) }, Title: title, Subtitle: subtitle}).OnClick(func() {
						mygo.Haptics.Selection()
						u.menu.Set(false)
						do()
					})
				}
				row("clear", "eraser", "Clear", "", func() {
					if t := sh.Term.Peek(); t != nil {
						t.ClearScreen()
					}
				})
				row("restart", "arrow.clockwise", "Restart", "Ends this shell, starts a new one", func() {
					s.restartShell(c, st, u, item, sh)
				})
			})
		})
	})
}

// restartShell ends a shell, after a question if a program runs in it, and
// starts a new one in its place. It does nothing once the user has left it.
func (s *Shell) restartShell(c *ui.Context, st *state.AppState, u *shellsUI, item string, sh *phoneShell) {
	id := sh.ID.Peek()
	if id == "" || noShellAt(st, sh.place) {
		return
	}
	here := func() bool {
		return s.Page == (PageRef{shellsPage, item}) && u.open[item] == sh && sh.ID.Peek() == id
	}
	onUI, answered := post(c, st), false
	terminals.AskAndEnd(st, id, sh.machine(), true, func(fn func()) {
		onUI(func() {
			if !answered && !here() {
				return
			}
			answered = true
			fn()
		})
	}, func() {
		u.ending[id] = true
		u.list.Set(u.list.Peek())
		if here() {
			sh.ID.Set("")
			sh.attach(c, st, s, u)
		}
	}, func(ok bool) {
		if !ok {
			delete(u.ending, id) // it is still there
		}
		u.load(st)
	})
}
