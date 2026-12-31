package chat

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// CardGuardTime is how long a request card that is new takes no answer.
const CardGuardTime = 700 * time.Millisecond

// CardGuard is for the answers of a request card. They take no press that begins
// right after the card came, however long it is held: it can be the second one on
// the card before, whose buttons were in the same place and had the same keys.
type CardGuard struct {
	c     *ui.Context
	ready bool
}

// NewCardGuard is called where a card is about to be drawn.
func NewCardGuard() *CardGuard {
	g := &CardGuard{c: ui.Current()}
	ui.OnCleanup(g.c.After(CardGuardTime, func() { g.ready = true }))
	return g
}

// Button sets what a press of one of the card's buttons does.
func (g *CardGuard) Button(btn ui.Element, answer func()) ui.Element {
	early, presses := false, 0 // whether the press began too soon
	return btn.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			early = !g.ready
			presses++
		case ui.PointerRelease, ui.PointerCancel:
			// Not every press ends in a click, which would come right away.
			n := presses
			g.c.Post(func() {
				if n == presses {
					early = false
				}
			})
		}
	}).OnClick(func() {
		if g.ready && !early {
			answer()
		}
	})
}

// Key has a key answer the card while that is there. A key held down repeats, and
// answers nothing with that.
func (g *CardGuard) Key(mods ui.Modifiers, key ui.Key, answer func()) {
	ui.Shortcut(mods, key, func() {
		if g.ready && !g.c.ShortcutRepeated() {
			answer()
		}
	})
}
