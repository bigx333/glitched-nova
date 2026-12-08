package annotate

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
)

// maxShotPixels bounds the screenshot Crop decodes.
const maxShotPixels = 64 << 20

// Crop cuts a PNG screenshot of the page's viewport down to the union of
// a's marks, padded, and returns it as a PNG. The screenshot may be at any
// scale of the viewport, as a Retina display's is.
//
// The scale is the screenshot's width over viewWidth, the view's width in
// CSS pixels as the app laid it out, never the page's own word for its
// viewport. It returns the crop and the part of the viewport it shows.
func Crop(shot []byte, a Annotation, viewWidth float64) ([]byte, Rect, error) {
	if !(viewWidth >= 1 && viewWidth <= maxViewport) {
		return nil, Rect{}, fmt.Errorf("annotate: no width for the view (%g)", viewWidth)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(shot))
	if err != nil {
		return nil, Rect{}, fmt.Errorf("annotate: screenshot: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxShotPixels {
		return nil, Rect{}, fmt.Errorf("annotate: screenshot is %dx%d pixels", cfg.Width, cfg.Height)
	}
	scale := float64(cfg.Width) / viewWidth
	r, ok := a.cropRect(Size{Width: viewWidth, Height: float64(cfg.Height) / scale})
	if !ok {
		return nil, Rect{}, errors.New("annotate: no mark has an area to crop to")
	}
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		return nil, Rect{}, fmt.Errorf("annotate: screenshot: %w", err)
	}
	b := img.Bounds()
	px := image.Rect(
		b.Min.X+int(math.Floor(r.X*scale)), b.Min.Y+int(math.Floor(r.Y*scale)),
		b.Min.X+int(math.Ceil((r.X+r.Width)*scale)), b.Min.Y+int(math.Ceil((r.Y+r.Height)*scale)),
	).Intersect(b)
	if px.Empty() {
		return nil, Rect{}, errors.New("annotate: the marks are outside the screenshot")
	}
	sub, ok := img.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if !ok {
		return nil, Rect{}, fmt.Errorf("annotate: can't crop a %T screenshot", img)
	}
	var out bytes.Buffer
	if err := png.Encode(&out, sub.SubImage(px)); err != nil {
		return nil, Rect{}, err
	}
	return out.Bytes(), r, nil
}
