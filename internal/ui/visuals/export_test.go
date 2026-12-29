package visuals

import "github.com/egoist/mygo/ui"

// Pan is where a zoomed image is scrolled to.
func (l *LightboxState) Pan() *ui.ScrollState { return l.pan }

// ZoomImageBy zooms as one step of a pinch does.
func (l *LightboxState) ZoomImageBy(factor float64, at ui.Point) { l.zoomImageBy(factor, at) }
