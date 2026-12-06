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
func Crop(shot []byte, a Annotation) ([]byte, error) {
	r, ok := a.cropRect()
	if !ok {
		return nil, errors.New("annotate: no mark has an area to crop to")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(shot))
	if err != nil {
		return nil, fmt.Errorf("annotate: screenshot: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxShotPixels {
		return nil, fmt.Errorf("annotate: screenshot is %dx%d pixels", cfg.Width, cfg.Height)
	}
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		return nil, fmt.Errorf("annotate: screenshot: %w", err)
	}
	b := img.Bounds()
	scale := float64(b.Dx()) / a.Viewport.Width
	px := image.Rect(
		b.Min.X+int(math.Floor(r.X*scale)), b.Min.Y+int(math.Floor(r.Y*scale)),
		b.Min.X+int(math.Ceil((r.X+r.Width)*scale)), b.Min.Y+int(math.Ceil((r.Y+r.Height)*scale)),
	).Intersect(b)
	if px.Empty() {
		return nil, errors.New("annotate: the marks are outside the screenshot")
	}
	sub, ok := img.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if !ok {
		return nil, fmt.Errorf("annotate: can't crop a %T screenshot", img)
	}
	var out bytes.Buffer
	if err := png.Encode(&out, sub.SubImage(px)); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
