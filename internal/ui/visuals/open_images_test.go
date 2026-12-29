package visuals_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

// Full-size images don't pile up: a long gallery keeps the ones next to the
// image shown, and closing the lightbox keeps none.
func TestLightboxKeepsFewLoadedImages(t *testing.T) {
	var file bytes.Buffer
	if err := png.Encode(&file, image.NewRGBA(image.Rect(0, 0, 8, 6))); err != nil {
		t.Fatal(err)
	}
	var items []visuals.ImageItem
	for i := range 12 {
		items = append(items, visuals.ImageItem{ID: fmt.Sprint(i), Title: fmt.Sprintf("%d.png", i), Load: func() visuals.ImageLoader {
			return func(context.Context) (visuals.LoadedImage, error) {
				return visuals.LoadedImage{Data: file.Bytes()}, nil
			}
		}})
	}
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		rt.AttachFactory(nil, ui.Current().Post)
		rt.RenderLightbox()
	}, 1200, 800)
	rt.OpenImages(items, 0)
	for i := range items {
		title := fmt.Sprintf("%d.png", i)
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			tt.Frame()
			if _, ok := tt.AccessByRole(ui.RoleImage, title); ok {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s did not show; texts=%q", title, tt.Texts())
			}
		}
		if n := rt.Images.Len(); n > 5 {
			t.Fatalf("%d images kept at %s", n, title)
		}
		tt.Key(0, ui.KeyRight)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if n := rt.Images.Len(); n != 0 {
		t.Fatalf("%d images kept after closing", n)
	}
}
