package pagepic

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"
)

func picture(t *testing.T, drawn bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 20, 10))
	if drawn {
		img.Set(19, 9, color.NRGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A picture has the page in it, though the first ones are empty or fail
// (304).
func TestTakeWaitsForAPictureWithThePage(t *testing.T) {
	was, wasPause := patience, pause
	patience, pause = 200*time.Millisecond, time.Millisecond
	defer func() { patience, pause = was, wasPause }()
	n := 0
	got, err := Take(context.Background(), func(context.Context) ([]byte, error) {
		switch n++; n {
		case 1:
			return nil, errors.New("unknown")
		case 2:
			return picture(t, false), nil
		}
		return picture(t, true), nil
	}, nil)
	if err != nil || n != 3 || !bytes.Equal(got, picture(t, true)) {
		t.Fatalf("after %d: %v", n, err)
	}
	if _, err := Take(context.Background(), func(context.Context) ([]byte, error) { return picture(t, false), nil }, nil); !errors.Is(err, ErrEmpty) {
		t.Fatalf("only empty pictures: %v", err)
	}
	gone := errors.New("closed")
	n = 0
	if _, err := Take(context.Background(), func(context.Context) ([]byte, error) { n++; return nil, gone }, func(err error) bool { return err == gone }); err != gone || n != 1 {
		t.Fatalf("a page that is closed: %v after %d", err, n)
	}
}
