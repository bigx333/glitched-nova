//go:build !android && !ios

package main

import (
	"sync/atomic"

	"github.com/egoist/mygo"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// quitGuard asks before the app ends while something would be lost. Closing
// the last window ends the app too, and has to ask while the window and its
// connection are still there.
type quitGuard struct {
	state     func() *state.AppState // nil before the app is ready
	quit      func()
	confirm   func(st *state.AppState, onConfirm func()) // askBeforeQuit
	confirmed atomic.Bool
}

// mayQuit says whether there is nothing to ask about.
func (g *quitGuard) mayQuit() bool {
	if g.confirmed.Load() {
		return true
	}
	st := g.state()
	return st == nil || (len(st.UnsavedWork()) == 0 && (shell.ActiveRunCount(st) == 0 || shell.KeepRunningAfterQuit()))
}

func (g *quitGuard) ask() {
	g.confirm(g.state(), func() {
		g.confirmed.Store(true)
		g.quit()
	})
}

func askBeforeQuit(st *state.AppState, onConfirm func()) {
	shell.ConfirmQuitIfUnsaved(st, func() {
		shell.ConfirmQuitIfActiveRuns(mygo.App, st, onConfirm)
	})
}

// request is Quit from the menu or the tray.
func (g *quitGuard) request() {
	if g.mayQuit() {
		g.quit()
		return
	}
	g.ask()
}

func (g *quitGuard) beforeQuit(e *mygo.QuitEvent) {
	if e.SessionEnding || g.mayQuit() {
		return
	}
	e.PreventDefault()
	g.ask()
}

func (g *quitGuard) windowClose(e *mygo.CloseEvent) {
	if e.Quitting || g.mayQuit() {
		return
	}
	e.PreventDefault()
	g.ask()
}
