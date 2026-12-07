package theme

import (
	_ "embed"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// appIconPNG embeds the Glitched sliced iridescent G app icon.
//
//go:embed icons/app-icon.png
var appIconPNG []byte

var (
	appLogoOnce sync.Once
	appLogoBmp  *ui.Bitmap
)

// AppLogoBitmap returns the lazily decoded Glitched app logo bitmap.
func AppLogoBitmap() *ui.Bitmap {
	appLogoOnce.Do(func() {
		b, err := ui.DecodeBitmap(appIconPNG)
		if err != nil {
			panic(err)
		}
		appLogoBmp = b
	})
	return appLogoBmp
}

// AppLogo renders the Glitched app logo at the requested square size with
// rounded squircle corners. Safe in headless tests.
func AppLogo(size float32) ui.Element {
	if size <= 0 {
		size = 24
	}
	bmp := AppLogoBitmap()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if bmp == nil {
		return ui.Box().Size(size, size).Style(s.Radius(size*0.22), s.NoShrink(true))
	}
	return ui.Image(bmp).
		Size(size, size).
		Style(s.Radius(size*0.22), s.Overflow(s.Clip), s.NoShrink(true))
}
