// Package annotate lets the user mark up a page in the browser pane and
// hand what they marked to the agent: the elements they picked, the
// regions they drew, and a comment, plus a screenshot cropped to the marks.
//
// The page's side is overlay.js, installed at document start beside
// webtarget's script with a closed-over per-run secret, so the page's own
// scripts can neither start the overlay nor answer for it. Its UI lives in
// a closed shadow root that page CSS doesn't reach and page JS can't read.
// Go starts it with one EvalContext call whose promise settles when the
// user sends or cancels, so nothing polls while it is open.
//
// Everything the page answers is untrusted: parse decodes it into fixed
// types, refuses an oversized or malformed answer, and clips every string
// and rect to the bounds the script keeps to.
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

// ErrCanceled is Start's error when the user cancels (Esc or Cancel).
var ErrCanceled = errors.New("annotate: canceled")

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
	maxComment  = 4000
	maxSelector = 512
	maxTag      = 64
	maxHTML     = 2000
	maxElements = 20
	maxRegions  = 20
	maxViewport = 16384
	// maxPayload bounds the page's whole answer, as JSON.
	maxPayload = 256 << 10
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

// Annotation is what the user marked on a page.
type Annotation struct {
	URL      string    `json:"url"`
	Title    string    `json:"title"`
	Comment  string    `json:"comment"`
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

// Start opens the overlay in p and waits for the user: it returns what
// they marked when they send, ErrCanceled when they cancel, and ctx's
// error when ctx ends first, which doesn't close the overlay (Stop does).
func Start(ctx context.Context, p Page, th Theme) (Annotation, error) {
	v, err := p.EvalContext(ctx, Script(map[string]any{
		"op": "start", "theme": th,
		"limits": map[string]any{
			"title": maxTitle, "url": maxURL, "comment": maxComment,
			"selector": maxSelector, "html": maxHTML,
			"elements": maxElements, "regions": maxRegions,
		},
	}))
	if err != nil {
		return Annotation{}, err
	}
	return parse(v)
}

// Stop closes the overlay in p, if it is open.
func Stop(ctx context.Context, p Page) error {
	_, err := p.EvalContext(ctx, Script(map[string]any{"op": "stop"}))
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

// parse decodes the page's answer to Start.
func parse(v any) (Annotation, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return Annotation{}, notScripts("%v", err)
	}
	if len(raw) > maxPayload {
		return Annotation{}, notScripts("it is %d bytes, past %d", len(raw), maxPayload)
	}
	var ans struct {
		Status     string      `json:"status"`
		Annotation *Annotation `json:"annotation"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		return Annotation{}, notScripts("%v", err)
	}
	switch ans.Status {
	case "cancel":
		return Annotation{}, ErrCanceled
	case "submit":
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
	a.URL = webURL(line(a.URL, maxURL))
	a.Title = line(a.Title, maxTitle)
	a.Comment = clip(strings.TrimSpace(strings.ToValidUTF8(a.Comment, "\uFFFD")), maxComment)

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
		e.Rect = e.Rect.clip(vp)
		els = append(els, e)
	}
	a.Elements = els
	if len(a.Regions) > maxRegions {
		a.Regions = a.Regions[:maxRegions]
	}
	for i := range a.Regions {
		a.Regions[i] = a.Regions[i].clip(vp)
	}
	if len(a.Elements) == 0 && len(a.Regions) == 0 {
		return Annotation{}, notScripts("it marks nothing")
	}
	return a, nil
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

// clip cuts s to n characters, the last an ellipsis marking the cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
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

// cropRect is the part of the viewport the screenshot is cropped to: the
// union of the marks with area, padded, within the viewport.
func (a Annotation) cropRect() (Rect, bool) {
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
	return Rect{X: x0 - cropPad, Y: y0 - cropPad, Width: x1 - x0 + 2*cropPad, Height: y1 - y0 + 2*cropPad}.clip(a.Viewport), true
}
