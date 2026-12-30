package theme

import "github.com/egoist/mygo/ui"

// covers counts what is open over the page of each window, on the UI thread.
var covers = map[*ui.Context]int{}

// Covered reports whether a sheet, a dialog or a menu is open over c's page.
func Covered(c *ui.Context) bool {
	return covers[c] > 0 || c.FocusInOverlay() || c.PopoverMenuOpen()
}

// CoverWhile counts a sheet, dialog or popover, as it is made, while it is open.
// The focus alone doesn't tell: one that is open can be without it.
func CoverWhile(open *ui.Signal[bool]) {
	c := ui.Current()
	ui.Effect(func() {
		if !open.Get() {
			return
		}
		covers[c]++
		ui.OnCleanup(func() {
			if covers[c]--; covers[c] == 0 {
				delete(covers, c)
			}
		})
	})
}
