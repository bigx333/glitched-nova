package annotate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

// answer is what overlay.js answers to collect, as EvalContext decodes it.
func answer(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("bad fixture: %v", err)
	}
	return v
}

const goodAnswer = `{
  "status": "marks",
  "annotation": {
    "url": "https://example.com/shop",
    "title": "Shop",
    "comment": "Make this button bigger",
    "viewport": {"width": 800, "height": 600},
    "elements": [
      {"selector": "#buy", "tag": "button", "html": "<button id=\"buy\">Buy</button>",
       "rect": {"x": 10, "y": 20, "width": 100, "height": 40}}
    ],
    "regions": [{"x": 300, "y": 300, "width": 50, "height": 50}]
  }
}`

func TestParseMarks(t *testing.T) {
	a, err := parse(answer(t, goodAnswer))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if a.URL != "https://example.com/shop" || a.Title != "Shop" {
		t.Fatalf("page fields = %+v", a)
	}
	if len(a.Elements) != 1 || a.Elements[0].Selector != "#buy" || a.Elements[0].Tag != "button" {
		t.Fatalf("elements = %+v", a.Elements)
	}
	if a.Elements[0].Rect != (Rect{10, 20, 100, 40}) {
		t.Fatalf("rect = %+v", a.Elements[0].Rect)
	}
	if len(a.Regions) != 1 || a.Regions[0] != (Rect{300, 300, 50, 50}) {
		t.Fatalf("regions = %+v", a.Regions)
	}
}

// The comment is the user's, typed in the app: a comment in the page's
// answer is ignored.
func TestParseIgnoresThePagesComment(t *testing.T) {
	a, err := parse(answer(t, goodAnswer))
	if err != nil {
		t.Fatal(err)
	}
	if a.Comment != "" {
		t.Fatalf("Comment = %q, taken from the page", a.Comment)
	}
}

func TestParseClosed(t *testing.T) {
	if _, err := parse(answer(t, `{"status":"closed"}`)); !errors.Is(err, ErrClosed) {
		t.Fatalf("parse(closed) err = %v, want ErrClosed", err)
	}
}

func TestParseRejectsWhatTheScriptWouldNotSend(t *testing.T) {
	cases := map[string]any{
		"not an object":  "hello",
		"no status":      map[string]any{},
		"unknown status": map[string]any{"status": "pwned"},
		"old submit":     answer(t, `{"status":"submit","annotation":{"url":"https://a","viewport":{"width":800,"height":600},"regions":[{"x":0,"y":0,"width":5,"height":5}]}}`),
		"wrong type": answer(t, `{"status":"marks","annotation":{"url":"https://a","title":5,
			"viewport":{"width":800,"height":600},"regions":[{"x":0,"y":0,"width":5,"height":5}]}}`),
		"no viewport": answer(t, `{"status":"marks","annotation":{"url":"https://a",
			"regions":[{"x":0,"y":0,"width":5,"height":5}]}}`),
		"huge viewport": answer(t, `{"status":"marks","annotation":{"url":"https://a",
			"viewport":{"width":1e9,"height":600},"regions":[{"x":0,"y":0,"width":5,"height":5}]}}`),
	}
	for name, v := range cases {
		if _, err := parse(v); err == nil || errors.Is(err, ErrClosed) {
			t.Errorf("%s: parse err = %v, want a rejection", name, err)
		}
	}
}

// Nothing marked is the user's to fix: a distinct error, which the
// overlay, still open, answers. Marks the app drops all of are no such
// slip: the overlay closed as it answered them, so that's a rejection.
func TestParseNoMarks(t *testing.T) {
	if _, err := parse(answer(t, `{"status":"empty"}`)); !errors.Is(err, ErrNoMarks) {
		t.Fatalf("parse(empty) err = %v, want ErrNoMarks", err)
	}
	none := answer(t, `{"status":"marks","annotation":{"url":"https://a","viewport":{"width":800,"height":600},
		"elements":[{"selector":"x","tag":"<bad>","html":"","rect":{"x":0,"y":0,"width":5,"height":5}}]}}`)
	if _, err := parse(none); err == nil || errors.Is(err, ErrNoMarks) {
		t.Fatalf("parse(no valid marks) err = %v, want a rejection other than ErrNoMarks", err)
	}
}

func TestParseRejectsOversizedPayload(t *testing.T) {
	v := answer(t, goodAnswer)
	v.(map[string]any)["annotation"].(map[string]any)["title"] = strings.Repeat("x", maxPayload)
	if _, err := parse(v); err == nil {
		t.Fatal("parse accepted a payload past maxPayload")
	}
	// Many small values count too, before anything is re-encoded.
	many := make([]any, maxPayload)
	for i := range many {
		many[i] = 0
	}
	v.(map[string]any)["annotation"].(map[string]any)["title"] = "t"
	v.(map[string]any)["annotation"].(map[string]any)["regions"] = many
	if _, err := parse(v); err == nil {
		t.Fatal("parse accepted an answer of many small values")
	}
}

func TestParseCapsAndCleans(t *testing.T) {
	var els []any
	for range maxElements + 5 {
		els = append(els, map[string]any{
			"selector": strings.Repeat("s", maxSelector+50) + "\n",
			"tag":      "DIV",
			"html":     strings.Repeat("é", maxHTML+100),
			"rect":     map[string]any{"x": -50, "y": 590, "width": 100, "height": 40},
		})
	}
	var regions []any
	for range maxRegions + 3 {
		regions = append(regions, map[string]any{"x": 790, "y": 10, "width": 100, "height": -5})
	}
	v := map[string]any{"status": "marks", "annotation": map[string]any{
		"url":      "javascript:alert(1)",
		"title":    "Ti\ntle\x00" + strings.Repeat("t", maxTitle+10),
		"viewport": map[string]any{"width": 800, "height": 600},
		"elements": els,
		"regions":  regions,
	}}
	a, err := parse(v)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if a.URL != "" {
		t.Errorf("non-web URL kept: %q", a.URL)
	}
	if strings.ContainsAny(a.Title, "\n\x00") || utf8.RuneCountInString(a.Title) > maxTitle {
		t.Errorf("title not cleaned: %q", a.Title)
	}
	if len(a.Elements) != maxElements || len(a.Regions) != maxRegions {
		t.Fatalf("kept %d elements, %d regions; want %d, %d", len(a.Elements), len(a.Regions), maxElements, maxRegions)
	}
	e := a.Elements[0]
	if utf8.RuneCountInString(e.HTML) > maxHTML || !strings.HasSuffix(e.HTML, "…") || !utf8.ValidString(e.HTML) {
		t.Errorf("html not capped on a rune boundary: %d runes", utf8.RuneCountInString(e.HTML))
	}
	if strings.Contains(e.Selector, "\n") || utf8.RuneCountInString(e.Selector) > maxSelector {
		t.Errorf("selector not cleaned: %d runes", utf8.RuneCountInString(e.Selector))
	}
	if e.Tag != "div" {
		t.Errorf("tag = %q, want div", e.Tag)
	}
	// Rects are kept in bounds, not to the page's claimed viewport.
	if e.Rect != (Rect{0, 590, 50, 40}) {
		t.Errorf("element rect = %+v, want {0 590 50 40}", e.Rect)
	}
	if r := a.Regions[0]; r != (Rect{790, 10, 100, 0}) {
		t.Errorf("region rect = %+v, want {790 10 100 0}", r)
	}
}

func TestParseDropsElementsWithBadTags(t *testing.T) {
	v := answer(t, goodAnswer)
	el := v.(map[string]any)["annotation"].(map[string]any)["elements"].([]any)[0].(map[string]any)
	el["tag"] = "<script>"
	a, err := parse(v)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(a.Elements) != 0 {
		t.Fatalf("kept an element tagged %q", a.Elements[0].Tag)
	}
}

func TestPayloadFormat(t *testing.T) {
	a, err := parse(answer(t, goodAnswer))
	if err != nil {
		t.Fatal(err)
	}
	a.Comment = "Make this button bigger"
	got := string(Payload(a, &Rect{2, 12, 356, 346}, "browser-annotation-1.png"))
	want := `{
  "kind": "browser-annotation",
  "version": 1,
  "page": "Shop",
  "url": "https://example.com/shop",
  "comment": "Make this button bigger",
  "viewport": {
    "width": 800,
    "height": 600
  },
  "screenshot": {
    "file": "browser-annotation-1.png",
    "crop": {
      "x": 2,
      "y": 12,
      "width": 356,
      "height": 346
    }
  },
  "targets": [
    {
      "kind": "element",
      "tag": "button",
      "selector": "#buy",
      "rect": {
        "x": 10,
        "y": 20,
        "width": 100,
        "height": 40
      },
      "html": "<button id=\"buy\">Buy</button>"
    },
    {
      "kind": "region",
      "rect": {
        "x": 300,
        "y": 300,
        "width": 50,
        "height": 50
      }
    }
  ]
}`
	if got != want {
		t.Fatalf("Payload =\n%s\nwant\n%s", got, want)
	}
}

func TestPayloadWithoutScreenshotOmitsIt(t *testing.T) {
	a, _ := parse(answer(t, goodAnswer))
	if got := string(Payload(a, nil, "")); strings.Contains(got, "screenshot") {
		t.Fatalf("Payload(no shot) mentions a screenshot:\n%s", got)
	}
}

// ReadCard is what a card shows of a payload: the page, its host, the
// comment, the first target and the counts, and the screenshot's file.
func TestReadCard(t *testing.T) {
	a, _ := parse(answer(t, goodAnswer))
	a.Comment = "Make this button bigger"
	c, err := ReadCard(Payload(a, &Rect{2, 12, 356, 346}, "browser-annotation-1.png"))
	if err != nil {
		t.Fatal(err)
	}
	want := Card{Page: "Shop", URL: "https://example.com/shop", Host: "example.com", Comment: "Make this button bigger",
		Target: "button#buy", Elements: 1, Regions: 1, Image: "browser-annotation-1.png"}
	if c != want {
		t.Fatalf("ReadCard = %+v\nwant %+v", c, want)
	}
	if got := c.Label(); got != "Make this button bigger" {
		t.Fatalf("Label = %q", got)
	}
	if got := c.Targets(); got != "1 element, 1 region" {
		t.Fatalf("Targets = %q", got)
	}
}

// A card's file can come from anywhere, as any attachment's can: what it
// shows is bounded, and what isn't a payload is refused.
func TestReadCardBoundsWhatItShows(t *testing.T) {
	long := strings.Repeat("é", 400)
	c, err := ReadCard([]byte(`{"kind":"browser-annotation","version":1,"page":"` + long + `","url":"javascript:alert(1)",` +
		`"comment":"` + strings.Repeat("x", 5000) + `","screenshot":{"file":"../../etc/passwd"},` +
		`"targets":[{"kind":"region"},{"kind":"region"},{"kind":"element","tag":"div","selector":"` + strings.Repeat("s", 900) + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(c.Page) > maxTitle || len([]rune(c.Comment)) > maxComment || c.URL != "" || c.Host != "" ||
		c.Image != "passwd" || len([]rune(c.Target)) > maxSelector+maxTag || c.Elements != 1 || c.Regions != 2 {
		t.Fatalf("ReadCard = %+v", c)
	}
	if got := (Card{Page: "Shop"}).Label(); got != "Shop" {
		t.Fatalf("Label without a comment = %q, want the page", got)
	}
	if got := (Card{Comment: strings.Repeat("a", 60)}).Label(); got != strings.Repeat("a", 47)+"…" {
		t.Fatalf("Label = %q, want the comment cut to 48", got)
	}
	if got := (Card{}).Label(); got != "Browser annotation" {
		t.Fatalf("Label of nothing = %q", got)
	}
	for name, raw := range map[string]string{
		"not json":   `nope`,
		"other kind": `{"kind":"other","version":1}`,
		"too big":    `{"kind":"browser-annotation","version":1,"page":"` + strings.Repeat("x", maxPayload) + `"}`,
	} {
		if _, err := ReadCard([]byte(raw)); err == nil {
			t.Errorf("%s: ReadCard took it", name)
		}
	}
}

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 0, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCropScalesToTheScreenshot(t *testing.T) {
	a, _ := parse(answer(t, goodAnswer))
	// A 2x screenshot of the 800x600 viewport. The page claims another
	// viewport: the scale comes from the app's width for the view, 800.
	a.Viewport = Size{Width: 400, Height: 300}
	out, cr, err := Crop(testPNG(t, 1600, 1200), a, 800)
	if err != nil {
		t.Fatalf("Crop: %v", err)
	}
	if cr != (Rect{2, 12, 356, 346}) {
		t.Fatalf("crop rect = %+v, want {2 12 356 346}", cr)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	// Union of marks (10,20)-(350,350) padded by 8 CSS px, doubled.
	if b := img.Bounds(); b.Dx() != 712 || b.Dy() != 692 {
		t.Fatalf("crop is %dx%d, want 712x692", b.Dx(), b.Dy())
	}
	r, g, _, _ := img.At(img.Bounds().Min.X, img.Bounds().Min.Y).RGBA()
	if uint8(r>>8) != uint8(4) || uint8(g>>8) != uint8(24) {
		t.Fatalf("crop starts at pixel (%d,%d), want (4,24)", r>>8, g>>8)
	}
}

func TestCropRefusesHugeImages(t *testing.T) {
	a, _ := parse(answer(t, goodAnswer))
	// A valid PNG header for a 9000x9000 grey image, past maxShotPixels.
	ihdr := []byte{'I', 'H', 'D', 'R', 0, 0, 0x23, 0x28, 0, 0, 0x23, 0x28, 8, 0, 0, 0, 0}
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	b.Write([]byte{0, 0, 0, 13})
	b.Write(ihdr)
	crc := crc32.ChecksumIEEE(ihdr)
	b.Write([]byte{byte(crc >> 24), byte(crc >> 16), byte(crc >> 8), byte(crc)})
	_, _, err := Crop(b.Bytes(), a, 800)
	if err == nil || !strings.Contains(err.Error(), "9000x9000") {
		t.Fatalf("Crop err = %v, want a refusal of the 9000x9000 screenshot", err)
	}
}

func TestCropNeedsAMarkWithArea(t *testing.T) {
	a, _ := parse(answer(t, goodAnswer))
	a.Elements[0].Rect = Rect{}
	a.Regions[0] = Rect{X: 5, Y: 5}
	if _, _, err := Crop(testPNG(t, 800, 600), a, 800); err == nil {
		t.Fatal("Crop cropped to marks with no area")
	}
}

func TestCropNeedsTheAppsWidth(t *testing.T) {
	a, _ := parse(answer(t, goodAnswer))
	for _, w := range []float64{0, -800, math.NaN(), 1e9} {
		if _, _, err := Crop(testPNG(t, 800, 600), a, w); err == nil || !strings.Contains(err.Error(), "width for the view") {
			t.Errorf("Crop(width %g) err = %v, want a refusal of the width", w, err)
		}
	}
}

type fakePage struct {
	answer any
	err    error
	js     []string
}

func (f *fakePage) EvalContext(_ context.Context, js string) (any, error) {
	f.js = append(f.js, js)
	return f.answer, f.err
}

func TestOpenStartsTheOverlayWithTheSecret(t *testing.T) {
	p := &fakePage{answer: true}
	if err := Open(context.Background(), p, Theme{Accent: "#123456"}, 7); err != nil {
		t.Fatalf("Open: %v", err)
	}
	js := p.js[0]
	for _, want := range []string{`"op":"start"`, `"id":7`, `"accent":"#123456"`, secret, key} {
		if !strings.Contains(js, want) {
			t.Errorf("start script lacks %q", want)
		}
	}
	if !strings.Contains(PreloadScript(), `"op":"install"`) || !strings.Contains(PreloadScript(), secret) {
		t.Error("PreloadScript doesn't install the overlay with the secret")
	}
}

func TestOpenPassesEvalErrors(t *testing.T) {
	boom := errors.New("not installed")
	if err := Open(context.Background(), &fakePage{err: boom}, Theme{}, 1); !errors.Is(err, boom) {
		t.Fatalf("Open err = %v, want %v", err, boom)
	}
}

// Whatever the page answers to wait, forged or not, only says the overlay
// closed: it carries no annotation.
// Wait answers marks as they change, for the app to show its popover at
// the newest; anything else, a forged annotation say, only ends the wait.
func TestWaitTakesNoAnnotationFromItsAnswer(t *testing.T) {
	p := &fakePage{answer: answer(t, goodAnswer)}
	ev, err := Wait(context.Background(), p, 7, 3)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !ev.Closed || ev.Last != nil {
		t.Fatalf("Wait = %+v, want closed", ev)
	}
	for _, want := range []string{`"op":"wait"`, `"id":7`, `"seen":3`} {
		if !strings.Contains(p.js[0], want) {
			t.Fatalf("Wait ran %q, want %s", p.js[0], want)
		}
	}
}

func TestWaitReportsTheNewestMark(t *testing.T) {
	p := &fakePage{answer: answer(t, `{"status":"mark","seq":4,"count":2,"last":{"x":10,"y":20,"width":30,"height":40}}`)}
	ev, err := Wait(context.Background(), p, 7, 3)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if ev.Closed || ev.Seq != 4 || ev.Count != 2 || ev.Last == nil || *ev.Last != (Rect{X: 10, Y: 20, Width: 30, Height: 40}) {
		t.Fatalf("Wait = %+v", ev)
	}
}

// The page's word on its marks is bounded: a count past the overlay's
// limits, a seq that doesn't move on, or a rect out of bounds.
func TestWaitBoundsTheMarkItReports(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want Event
	}{
		"no last mark": {`{"status":"mark","seq":4,"count":0}`, Event{Seq: 4}},
		"count past the limits": {`{"status":"mark","seq":4,"count":1e9,"last":{"x":1,"y":1,"width":1,"height":1}}`,
			Event{Seq: 4, Count: maxElements + maxRegions, Last: &Rect{X: 1, Y: 1, Width: 1, Height: 1}}},
		"rect out of bounds": {`{"status":"mark","seq":4,"count":1,"last":{"x":-50,"y":1e12,"width":1e12,"height":5}}`,
			Event{Seq: 4, Count: 1, Last: &Rect{X: 0, Y: maxViewport, Width: maxViewport, Height: 0}}},
		"seq not moving on": {`{"status":"mark","seq":3,"count":1}`, Event{Closed: true}},
		"seq not a whole":   {`{"status":"mark","seq":4.5,"count":1}`, Event{Closed: true}},
		"oversized":         {`{"status":"mark","seq":4,"count":1,"pad":"` + strings.Repeat("x", maxPayload) + `"}`, Event{Closed: true}},
		"unknown status":    {`{"status":"submit","seq":4}`, Event{Closed: true}},
	} {
		ev, err := Wait(context.Background(), &fakePage{answer: answer(t, tc.raw)}, 7, 3)
		if err != nil {
			t.Fatalf("%s: Wait: %v", name, err)
		}
		if ev.Closed != tc.want.Closed || ev.Seq != tc.want.Seq || ev.Count != tc.want.Count ||
			(ev.Last == nil) != (tc.want.Last == nil) || (ev.Last != nil && *ev.Last != *tc.want.Last) {
			t.Errorf("%s: Wait = %+v (last %v), want %+v (last %v)", name, ev, ev.Last, tc.want, tc.want.Last)
		}
	}
}

func TestWaitPassesEvalErrors(t *testing.T) {
	boom := errors.New("page navigated")
	if _, err := Wait(context.Background(), &fakePage{err: boom}, 1, 0); !errors.Is(err, boom) {
		t.Fatalf("Wait err = %v, want %v", err, boom)
	}
}

func TestCollectReadsTheMarks(t *testing.T) {
	p := &fakePage{answer: answer(t, goodAnswer)}
	a, err := Collect(context.Background(), p, 7)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if a.Title != "Shop" || len(a.Elements) != 1 {
		t.Fatalf("Collect = %+v", a)
	}
	if !strings.Contains(p.js[0], `"op":"collect"`) || !strings.Contains(p.js[0], `"id":7`) {
		t.Fatalf("Collect ran %q", p.js[0])
	}
}

func TestStopAsksTheOverlayToClose(t *testing.T) {
	p := &fakePage{answer: true}
	if err := Stop(context.Background(), p, 7); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.js[0], `"op":"stop"`) || !strings.Contains(p.js[0], `"id":7`) {
		t.Fatalf("Stop ran %q", p.js[0])
	}
}

// within bounds the page's answer before anything re-encodes it.
func TestWithinCountsBeforeEncoding(t *testing.T) {
	small := map[string]any{"a": []any{"x", 1.0, true}}
	if b := 1000; !within(small, &b, 0) {
		t.Fatal("within refused a small answer")
	}
	if b := 10; within(map[string]any{"k": strings.Repeat("x", 20)}, &b, 0) {
		t.Fatal("within accepted a string past its budget")
	}
	var deep any = "leaf"
	for range maxDepth + 2 {
		deep = []any{deep}
	}
	if b := 1 << 20; within(deep, &b, 0) {
		t.Fatal("within accepted an answer nested past maxDepth")
	}
}
