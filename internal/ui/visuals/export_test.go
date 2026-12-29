package visuals

import "github.com/egoist/mygo/ui"

// Pan is where a zoomed image is scrolled to.
func (l *LightboxState) Pan() *ui.ScrollState { return l.pan }
