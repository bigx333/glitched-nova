// Package pagepic takes pictures of web pages that have the page in them.
//
// WebKit draws a page's picture in a process of its own, and ends that when
// it answers too slowly, as on a busy Mac. The picture then comes out fully
// clear, at its right size and without an error, or with one that says
// nothing.
package pagepic

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"time"
)

// ErrEmpty says that nothing was drawn in any of the pictures taken.
var ErrEmpty = errors.New("the page's picture came out empty: the web engine drew nothing, maybe because the computer is busy; try again")

var (
	patience = 8 * time.Second
	pause    = 250 * time.Millisecond
)

// Take takes a picture with capture, again while it fails or nothing was
// drawn, for up to 8 seconds. An empty PNG, from a page that isn't laid out,
// and an error that final accepts are returned at once.
func Take(ctx context.Context, capture func(context.Context) ([]byte, error), final func(error) bool) ([]byte, error) {
	until := time.Now().Add(patience)
	for {
		raw, err := capture(ctx)
		if err == nil && (len(raw) == 0 || !clear(raw)) {
			return raw, nil
		}
		if err != nil && (ctx.Err() != nil || final != nil && final(err)) {
			return nil, err
		}
		if err == nil {
			err = ErrEmpty
		}
		if time.Now().Add(pause).After(until) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pause):
		}
	}
}

// clear reports whether a PNG has no pixel that shows.
func clear(raw []byte) bool {
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return false // Not for this package to say.
	}
	if o, ok := img.(interface{ Opaque() bool }); ok && o.Opaque() {
		return false
	}
	b := img.Bounds()
	if n, ok := img.(*image.NRGBA); ok {
		for y := b.Min.Y; y < b.Max.Y; y++ {
			row := n.Pix[n.PixOffset(b.Min.X, y):n.PixOffset(b.Max.X, y)]
			for i := 3; i < len(row); i += 4 {
				if row[i] != 0 {
					return false
				}
			}
		}
		return true
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0 {
				return false
			}
		}
	}
	return true
}
