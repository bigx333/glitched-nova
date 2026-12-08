// Package annotate lets the user mark up a page in the browser pane and
// hand what they marked to the agent: the elements they picked and the
// regions they drew, a comment, and a screenshot cropped to the marks.
//
// The page's side is overlay.js, installed at document start beside
// webtarget's script under a per-run key and secret. The key is a
// non-enumerable property of window, which a page can still find
// (Object.getOwnPropertyNames); the secret, closed over in strict code,
// is what keeps the page's scripts from calling it. Its UI is in a closed
// shadow root that page CSS doesn't reach and page JS can't read, and it
// takes its events before the page's.
//
// The page can still forge what an evaluation answers: MyGo evaluates in
// the page's world, awaiting and stringifying the answer with built-ins
// the page can replace. So nothing here trusts an answer beyond what the
// page could fake by changing its own DOM. The comment and the decision to
// send come from the app, not the page. Wait's answer only says the overlay
// closed. Collect's answer is the marks, read once the user sends, and
// parse bounds and clips them. The screenshot is cropped at the scale of
// the app's own width for the view. Overlays are numbered by the caller,
// and every op names its overlay, so an op meant for one never closes or
// reads another.
package annotate

import (
	"context"
	cryptorand "crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

//go:embed overlay.js
var script string

// ErrClosed is Collect's error when the overlay is no longer open.
var ErrClosed = errors.New("annotate: the overlay is closed")

// ErrNoMarks is Collect's error when the overlay says nothing is marked;
// it stays open for the user to mark something.
var ErrNoMarks = errors.New("annotate: nothing is marked")

// key names the overlay's dispatcher on window, random to each run of the
// app; secret is closed over inside it, so only Go, which installs it at
// document start, can call it.
var (
	key    = "__nova_annotate_" + cryptorand.Text()
	secret = cryptorand.Text()
)

// Bounds of an annotation, which overlay.js keeps to and parse enforces.
const (
	maxTitle    = 300
	maxURL      = 2048
	maxComment  = 4000 // the user's, clipped by Block
	maxSelector = 512
	maxTag      = 64
	maxHTML     = 2000
	maxElements = 20
	maxRegions  = 20
	maxViewport = 16384
	// maxPayload bounds the page's whole answer, as JSON.
	maxPayload = 256 << 10
	// maxDepth bounds how deeply the page's answer nests.
	maxDepth = 16
)

// Page evaluates JavaScript in a page, as browse.Page does.
type Page interface {
	EvalContext(ctx context.Context, code string) (any, error)
}

// Theme colours the overlay as the app's theme does: CSS colours.
type Theme struct {
	Accent     string `json:"accent"`
	AccentText string `json:"accentText"`
	Surface    string `json:"surface"`
	Text       string `json:"text"`
	Muted      string `json:"muted"`
	Border     string `json:"border"`
}

// Rect is a box in the page's viewport, in CSS pixels.
type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Element is an element the user picked.
type Element struct {
	Selector string `json:"selector"`
	Tag      string `json:"tag"`
	// HTML is the element's outerHTML, trimmed to maxHTML characters.
	HTML string `json:"html"`
	Rect Rect   `json:"rect"`
}

// Size is the page's viewport, in CSS pixels.
type Size struct {
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Annotation is what the user marked on a page. Comment is the user's,
// typed in the app; the rest is the page's.
type Annotation struct {
	URL      string    `json:"url"`
	Title    string    `json:"title"`
	Comment  string    `json:"-"`
	Viewport Size      `json:"viewport"`
	Elements []Element `json:"elements"`
	Regions  []Rect    `json:"regions"`
}

// PreloadScript returns the document-start script that installs the
// overlay's dispatcher, capturing the DOM built-ins it uses before any of
// the page's scripts run. The overlay stays dormant until Start.
func PreloadScript() string {
	return "(function(){\n" + Script(map[string]any{"op": "install"}) + "\n})();"
}

// Open opens overlay id in p, closing any other.
func Open(ctx context.Context, p Page, th Theme, id int) error {
	_, err := p.EvalContext(ctx, Script(map[string]any{
		"op": "start", "id": id, "theme": th,
		"limits": map[string]any{
			"title": maxTitle, "url": maxURL, "selector": maxSelector, "html": maxHTML,
			"elements": maxElements, "regions": maxRegions,
		},
	}))
	return err
}

// Event is what Wait saw of an overlay: that it closed, or that its marks
// changed. Seq counts the changes, Count is how many marks it has, and
// Last is where the newest one shows in the viewport, in CSS pixels, nil
// when the change removed it. All of it is the page's word, bounded: only
// where to show the app's popover, never what is sent.
type Event struct {
	Closed     bool
	Seq, Count int
	Last       *Rect
}

// Wait returns once overlay id closes, by the user in the page (Esc or
// Cancel), by the page navigating, or by Collect or Stop, or once its
// marks change past seq, the Seq of the last Event; at once if it isn't
// open. Any answer but a mark is the overlay closing: a forged one only
// ends the wait. It returns ctx's error when ctx ends first, which
// doesn't close the overlay.
func Wait(ctx context.Context, p Page, id, seen int) (Event, error) {
	v, err := p.EvalContext(ctx, Script(map[string]any{"op": "wait", "id": id, "seen": seen}))
	if err != nil {
		return Event{}, err
	}
	return parseEvent(v, seen), nil
}

// maxSeq bounds an event's Seq, which the overlay counts up from 0.
const maxSeq = 1 << 30

func parseEvent(v any, seen int) Event {
	closed := Event{Closed: true}
	budget := 4096
	if !within(v, &budget, 0) {
		return closed
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return closed
	}
	var ans struct {
		Status string  `json:"status"`
		Seq    float64 `json:"seq"`
		Count  float64 `json:"count"`
		Last   *Rect   `json:"last"`
	}
	if json.Unmarshal(raw, &ans) != nil || ans.Status != "mark" {
		return closed
	}
	if ans.Seq != math.Trunc(ans.Seq) || ans.Seq <= float64(seen) || ans.Seq > maxSeq {
		return closed
	}
	ev := Event{Seq: int(ans.Seq), Count: int(math.Min(math.Max(ans.Count, 0), maxElements+maxRegions))}
	if ans.Last != nil && ev.Count > 0 {
		r := ans.Last.clip(Size{Width: maxViewport, Height: maxViewport})
		ev.Last = &r
	}
	return ev
}

// Collect reads the marks in overlay id and closes it. It returns
// ErrNoMarks, leaving it open, when nothing is marked, and ErrClosed when
// it isn't open.
func Collect(ctx context.Context, p Page, id int) (Annotation, error) {
	v, err := p.EvalContext(ctx, Script(map[string]any{"op": "collect", "id": id}))
	if err != nil {
		return Annotation{}, err
	}
	return parse(v)
}

// Stop closes overlay id in p, if it is open.
func Stop(ctx context.Context, p Page, id int) error {
	_, err := p.EvalContext(ctx, Script(map[string]any{"op": "stop", "id": id}))
	return err
}

// Script is the page's script for args, the body of an async function.
// Its args have no prototype, so reading one a call left out finds no
// getter the page put on Object.prototype.
func Script(args map[string]any) string {
	args["key"] = key
	args["__proto__"] = nil
	a, _ := json.Marshal(args)
	s, _ := json.Marshal(secret)
	return "const args = " + string(a) + ";\nconst secret = " + string(s) + ";\n" + script
}

func notScripts(format string, a ...any) error {
	return fmt.Errorf("annotate: the page's answer is not the overlay's: "+format, a...)
}

// parse decodes the page's answer to Collect.
func parse(v any) (Annotation, error) {
	budget := maxPayload
	if !within(v, &budget, 0) {
		return Annotation{}, notScripts("it is past %d bytes or %d levels", maxPayload, maxDepth)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return Annotation{}, notScripts("%v", err)
	}
	var ans struct {
		Status     string      `json:"status"`
		Annotation *Annotation `json:"annotation"` // Comment isn't decoded
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		return Annotation{}, notScripts("%v", err)
	}
	switch ans.Status {
	case "closed":
		return Annotation{}, ErrClosed
	case "empty":
		return Annotation{}, ErrNoMarks
	case "marks":
	default:
		return Annotation{}, notScripts("its status is %q", ans.Status)
	}
	if ans.Annotation == nil {
		return Annotation{}, notScripts("it has no annotation")
	}
	a := *ans.Annotation
	vp := a.Viewport
	if !(vp.Width >= 1 && vp.Width <= maxViewport && vp.Height >= 1 && vp.Height <= maxViewport) {
		return Annotation{}, notScripts("its viewport is %gx%g", vp.Width, vp.Height)
	}
	// The page's viewport is only its word: rects are kept in bounds here,
	// and Crop clips them to the view as the app laid it out.
	bounds := Size{Width: maxViewport, Height: maxViewport}
	a.URL = webURL(line(a.URL, maxURL))
	a.Title = line(a.Title, maxTitle)

	if len(a.Elements) > maxElements {
		a.Elements = a.Elements[:maxElements]
	}
	els := a.Elements[:0]
	for _, e := range a.Elements {
		e.Tag = strings.ToLower(e.Tag)
		if len(e.Tag) > maxTag || !tagPattern.MatchString(e.Tag) {
			continue
		}
		e.Selector = line(e.Selector, maxSelector)
		e.HTML = clip(strings.TrimSpace(strings.ToValidUTF8(e.HTML, "\uFFFD")), maxHTML)
		e.Rect = e.Rect.clip(bounds)
		els = append(els, e)
	}
	a.Elements = els
	if len(a.Regions) > maxRegions {
		a.Regions = a.Regions[:maxRegions]
	}
	for i := range a.Regions {
		a.Regions[i] = a.Regions[i].clip(bounds)
	}
	if len(a.Elements) == 0 && len(a.Regions) == 0 {
		// The overlay answers marks only when it has some, closing as it
		// does: these were the page's own.
		return Annotation{}, notScripts("none of the marks can be used")
	}
	return a, nil
}

// within reports whether v, as decoded from JSON, encodes in about
// budget bytes and nests at most maxDepth levels, counting before
// anything is encoded again.
func within(v any, budget *int, depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch x := v.(type) {
	case string:
		*budget -= len(x) + 2
	case []any:
		*budget -= 2
		for _, e := range x {
			*budget--
			if *budget < 0 || !within(e, budget, depth+1) {
				return false
			}
		}
	case map[string]any:
		*budget -= 2
		for k, e := range x {
			*budget -= len(k) + 4
			if *budget < 0 || !within(e, budget, depth+1) {
				return false
			}
		}
	default:
		*budget -= 8
	}
	return *budget >= 0
}

var tagPattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// webURL keeps an http(s) or file URL, the pages the browser shows.
func webURL(u string) string {
	l := strings.ToLower(u)
	if strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "file://") {
		return u
	}
	return ""
}

// line makes s one line of valid text no longer than n characters: control
// characters, newlines among them, become spaces.
func line(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
	return clip(strings.TrimSpace(s), n)
}

// clip cuts s to n characters, the last an ellipsis marking the cut;
// nothing at all for n of 0 or less.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// clip clips r to the viewport; a box of no width or height keeps its
// place with no area.
func (r Rect) clip(vp Size) Rect {
	fin := func(f float64) float64 {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0
		}
		return f
	}
	x0, y0 := fin(r.X), fin(r.Y)
	x1, y1 := x0+math.Max(fin(r.Width), 0), y0+math.Max(fin(r.Height), 0)
	clamp := func(f, hi float64) float64 { return math.Min(math.Max(f, 0), hi) }
	x0, x1 = clamp(x0, vp.Width), clamp(x1, vp.Width)
	y0, y1 = clamp(y0, vp.Height), clamp(y1, vp.Height)
	return Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}
}

func (r Rect) empty() bool { return r.Width <= 0 || r.Height <= 0 }

// cropPad is the margin left around the marks in the screenshot, in CSS
// pixels.
const cropPad = 8

// cropRect is the part of the viewport vp the screenshot is cropped to:
// the union of the marks with area, padded, within vp.
func (a Annotation) cropRect(vp Size) (Rect, bool) {
	var x0, y0, x1, y1 float64
	found := false
	add := func(r Rect) {
		if r.empty() {
			return
		}
		if !found {
			x0, y0, x1, y1 = r.X, r.Y, r.X+r.Width, r.Y+r.Height
			found = true
			return
		}
		x0, y0 = math.Min(x0, r.X), math.Min(y0, r.Y)
		x1, y1 = math.Max(x1, r.X+r.Width), math.Max(y1, r.Y+r.Height)
	}
	for _, e := range a.Elements {
		add(e.Rect)
	}
	for _, r := range a.Regions {
		add(r)
	}
	if !found {
		return Rect{}, false
	}
	return Rect{X: x0 - cropPad, Y: y0 - cropPad, Width: x1 - x0 + 2*cropPad, Height: y1 - y0 + 2*cropPad}.clip(vp), true
}
