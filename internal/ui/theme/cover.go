package theme

import "github.com/egoist/mygo/ui"

// covers counts the open sheets and dialogs of each window, on the UI thread.
var covers = map[*ui.Context]int{}

// Covered reports whether a sheet, a dialog or a menu is open over c's page.
func Covered(c *ui.Context) bool { return covers[c] > 0 || c.FocusInOverlay() }

// CoverWhile counts a sheet or dialog, as it is made, while it is open. The focus
// alone doesn't tell: one that is open can lose it.
func CoverWhile(open *ui.Signal[bool]) {
	c, counted := ui.Current(), false
	count := func(now bool) {
		switch {
		case now && !counted:
			covers[c]++
		case counted && !now:
			if covers[c]--; covers[c] == 0 {
				delete(covers, c)
			}
		}
		counted = now
	}
	ui.Watch(open.Get, func(now, _ bool) { count(now) })
	ui.OnCleanup(func() { count(false) })
}
