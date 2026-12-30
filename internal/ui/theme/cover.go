package theme

import "github.com/egoist/mygo/ui"

// covers counts what is open over the page of each window, on the UI thread.
var covers = map[*ui.Context]int{}

// Covered reports whether a sheet, a dialog or a menu is open over c's page.
func Covered(c *ui.Context) bool {
	return covers[c] > 0 || c.FocusInOverlay() || c.PopoverMenuOpen()
}

// CoverWhile counts what open opens, which can be without the focus.
func CoverWhile(open *ui.Signal[bool]) {
	c := ui.Current()
	ui.Effect(func() {
		if open.Get() {
			covers[c]++
			ui.OnCleanup(func() {
				if covers[c]--; covers[c] == 0 {
					delete(covers, c)
				}
			})
		}
	})
}

// modals counts the open dialogs of each window, on the UI thread;
// modalsChanged moves with it.
var (
	modals        = map[*ui.Context]int{}
	modalsChanged = ui.NewSignal(0).OwnedWrite() // as a dialog is made
)

// ModalOpen reports whether a dialog is open in c's window, and tracks it.
func ModalOpen(c *ui.Context) bool {
	modalsChanged.Get()
	return modals[c] > 0
}

// countModal counts a dialog for as long as the scope calling it lasts.
func countModal() {
	c := ui.Current()
	add := func(n int) {
		if modals[c] += n; modals[c] == 0 {
			delete(modals, c)
		}
		modalsChanged.Set(modalsChanged.Peek() + 1)
	}
	add(1)
	ui.OnCleanup(func() { add(-1) })
}
