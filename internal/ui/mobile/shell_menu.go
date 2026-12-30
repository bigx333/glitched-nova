package mobile

import (
	"cmp"
	"strings"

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
	// Where a new shell belongs isn't known at first of one that is listed.
	placed := func() bool { return sh.found || strings.HasPrefix(item, startedShell) }
	left := false
	ui.OnCleanup(func() {
		left = true
		u.menu.Set(false)
	})
	ui.Watch(sh.attached, func(now, _ bool) {
		if !now {
			u.menu.Set(false)
		}
	})
	Sheet(u.menu, SheetSpec{Label: "Shell menu", DetentsFunc: func() []float32 {
		height := sheetGrabberHeight + RowHeight + sheetScrollBottom + safe.Get().Bottom
		if u.menu.Get() && placed() {
			height += RowHeightTwoLine
		}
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
				if !placed() {
					return
				}
				row("restart", "arrow.clockwise", "Restart", "Ends this shell, starts a new one", func() {
					s.restartShell(c, st, u, item, sh, func() bool { return left })
				})
			})
		})
	})
}

// restartShell ends a shell, after a question if a program runs in it, and then
// shows a new one at the same place. It does nothing if the shell isn't there to
// restart any more, or was asked for again, once the hub has said what runs.
func (s *Shell) restartShell(c *ui.Context, st *state.AppState, u *shellsUI, item string, sh *phoneShell, left func() bool) {
	id := sh.ID.Peek()
	if u.ending[id] {
		return
	}
	sh.restarts++
	ask := sh.restarts
	same := func() bool { return !left() && sh.ID.Peek() == id }
	place := sh.place
	place.HostID = cmp.Or(sh.machine(), place.HostID) // for "" the hub takes the thread's
	onUI, answered := post(c, st), false
	terminals.AskAndEnd(st, id, sh.machine(), true, func(fn func()) {
		onUI(func() {
			if !answered && (!same() || ask != sh.restarts || !ui.Untrack(sh.attached) || noShellAt(st, sh.place)) {
				return
			}
			answered = true
			fn()
		})
	}, func() {
		u.ending[id] = true
	}, func(ok bool) {
		if !ok {
			delete(u.ending, id) // it is still there
		} else if same() && s.startShell(st, u, place) != nil {
			sh.Detach()
			delete(u.open, item)
		}
		u.load(st)
	})
}
