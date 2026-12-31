package chat

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// CardGuardTime is how long a request card that is new takes no answer.
const CardGuardTime = 700 * time.Millisecond

// CardGuard is for the answers of the request cards that a chat shows in turn. A
// card takes no press that begins right after it came, however long that is held:
// it can be the second one on the card before, whose buttons were in the same place
// and had the same keys. A key held down repeats, and answers nothing with that.
type CardGuard struct {
	c     *ui.Context
	card  string
	since time.Time

	// Answered, unless nil, runs after each answer.
	Answered func(now time.Time)
}

func NewCardGuard() *CardGuard { return &CardGuard{c: ui.Current()} }

// Show is called with the key of the card that is about to be drawn, or "" for none.
// One that is only drawn anew, as when another request joins it, goes on.
func (g *CardGuard) Show(card string) {
	if card != g.card {
		g.card, g.since = card, g.c.Now()
	}
}

func (g *CardGuard) ready() bool { return g.c.Now().Sub(g.since) >= CardGuardTime }

// Answer runs answer for what isn't a button or a shortcut, as a field's Enter.
func (g *CardGuard) Answer(answer func()) {
	answer()
	if g.Answered != nil {
		g.Answered(g.c.Now())
	}
}

// Button sets what a press of one of the card's buttons does.
func (g *CardGuard) Button(btn ui.Element, answer func()) ui.Element {
	early, presses := false, 0 // whether the press began too soon
	return g.Keys(btn, ui.KeyEnter, ui.KeySpace).OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			early = !g.ready()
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
		if g.ready() && !early {
			g.Answer(answer)
		}
	})
}

// Keys keeps from an element with the focus the presses of its keys that are too soon,
// with Shift too: a text field submits on Shift+Enter as on Enter.
func (g *CardGuard) Keys(el ui.Element, keys ...ui.Key) ui.Element {
	return el.OnKey(func(k ui.KeyEvent) bool {
		if k.Mods&^ui.Shift != 0 || !k.Repeat && g.ready() {
			return false
		}
		for _, key := range keys {
			if k.Key == key {
				return true
			}
		}
		return false
	})
}

// Shortcut has a key answer the card while that is there.
func (g *CardGuard) Shortcut(mods ui.Modifiers, key ui.Key, answer func()) {
	ui.Shortcut(mods, key, func() {
		if g.ready() && !g.c.ShortcutRepeated() {
			g.Answer(answer)
		}
	})
}
