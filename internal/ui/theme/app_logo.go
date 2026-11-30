package theme

import (
	_ "embed"
	"sync"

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
func AppLogo(c *ui.Context, size float32) ui.Element {
	if size <= 0 {
		size = 24
	}
	bmp := AppLogoBitmap()
	if bmp == nil {
		return ui.Box(c).Size(size, size).Radius(size * 0.22).Shrink(0)
	}
	return ui.Image(c, bmp).
		Size(size, size).
		Radius(size * 0.22).
		Clip().
		Shrink(0)
}
