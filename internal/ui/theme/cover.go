package theme

import (
	"sync/atomic"

	"github.com/egoist/mygo/ui"
)

// covers counts the open sheets and dialogs. The app has one window.
var covers atomic.Int32

// Covered reports whether a sheet or dialog is open over the page.
func Covered() bool { return covers.Load() > 0 }

// CoverWhile counts a sheet or dialog, as it is made, while it is open.
func CoverWhile(open *ui.Signal[bool]) {
	var counted bool
	count := func(now bool) {
		if now != counted {
			counted = now
			covers.Add(map[bool]int32{true: 1, false: -1}[now])
		}
	}
	ui.Watch(open.Get, func(now, _ bool) { count(now) })
	ui.OnCleanup(func() { count(false) })
}
