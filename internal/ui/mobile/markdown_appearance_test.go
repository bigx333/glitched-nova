package mobile

import (
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

func luminanceRange(img *image.RGBA, r ui.Rect) (lo, hi float64) {
	lo, hi = 1, 0
	for y := int(r.Y); y < int(r.Y+r.H); y++ {
		for x := int(r.X); x < int(r.X+r.W); x++ {
			c := img.RGBAAt(x, y)
			l := (0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)) / 255
			lo, hi = min(lo, l), max(hi, l)
		}
	}
	return lo, hi
}

// Mounted chat messages follow the phone from Light to Dark and back.
func TestMobileChatMarkdownFollowsAppearance(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	now := time.Unix(1_000_000, 0)
	st.ActiveMessages["th-1"] = []protocol.Message{{
		ID: "m-md-1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete",
		Text:      "Plain prose for contrast.\n\n```go\nfmt.Println(\"hi\")\n```",
		CreatedAt: now, UpdatedAt: now,
	}}
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Advance(time.Second)

	check := func(dark bool) {
		t.Helper()
		img := tt.Image()
		prose, ok := tt.Find("Plain prose for contrast.")
		if !ok {
			t.Fatalf("no prose; texts=%q", tt.Texts())
		}
		code, ok := tt.Find("fmt.Println(\"hi\")")
		if !ok {
			t.Fatalf("no code; texts=%q", tt.Texts())
		}
		lo, hi := luminanceRange(img, prose)
		_, codeBg := luminanceRange(img, ui.Rect{X: code.X - 6, Y: code.Y + code.H/2, W: 3, H: 1})
		if dark && (hi < 0.5 || codeBg > 0.3) {
			t.Fatalf("dark: prose brightest %.2f (want light text), code surface %.2f (want dark)", hi, codeBg)
		}
		if !dark && (lo > 0.5 || codeBg < 0.7) {
			t.Fatalf("light: prose darkest %.2f (want dark text), code surface %.2f (want light)", lo, codeBg)
		}
	}
	check(false)
	tt.SetDark(true)
	tt.Advance(time.Second)
	check(true)
	tt.SetDark(false)
	tt.Advance(time.Second)
	check(false)
}
