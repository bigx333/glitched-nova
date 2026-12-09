// Package mermaid renders Mermaid fenced code blocks as native vector
// diagrams: pele-go lays the source out as SVG, Nova's palette themes it
// through pele's CSS custom properties, and MyGo draws it.
package mermaid

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	pele "github.com/Broderick-Westrope/pele-go"
	_ "github.com/Broderick-Westrope/pele-go/all" // registers every diagram type
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// Phase is where a block's diagram is in its life.
type Phase uint8

const (
	// PhaseStreaming: the fence is still open, so the source is incomplete.
	PhaseStreaming Phase = iota
	// PhaseRendering: the fence closed and the render runs off the UI thread.
	PhaseRendering
	// PhaseReady: SVG holds the diagram.
	PhaseReady
	// PhaseError: Err says why the source did not render.
	PhaseError
)

// ViewMode is what a ready block shows.
type ViewMode uint8

const (
	ViewDiagram ViewMode = iota
	ViewSource
)

// RenderResult is one render of a source in one palette.
type RenderResult struct {
	Phase         Phase
	SVG           *ui.SVG
	Width, Height float32
	DiagramType   string
	Err           string
}

// renderTimeout bounds a render whose context has no deadline.
const renderTimeout = 2 * time.Second

// maxErrLen bounds the error a block shows, in runes.
const maxErrLen = 160

// Render lays src out with pele-go, themes it with pal, and parses it for
// MyGo. It is pure and safe from any goroutine.
func Render(ctx context.Context, src string, pal theme.Palette) RenderResult {
	res, _ := render(ctx, src, themeCSS(pal))
	return res
}

// render is Render in the theme css makes. final is false for a render
// cut short by its context, which a later try may finish.
func render(ctx context.Context, src, css string) (res RenderResult, final bool) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, renderTimeout)
		defer cancel()
	}
	out, err := pele.Render(ctx, src, pele.Options{})
	if err != nil {
		cut := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		return RenderResult{Phase: PhaseError, Err: shortErr(err)}, !cut
	}
	doc, ok := injectStyle(out.SVG, css)
	if !ok {
		return RenderResult{Phase: PhaseError, Err: "malformed SVG output"}, true
	}
	svg, err := ui.ParseSVG([]byte(doc))
	if err != nil {
		return RenderResult{Phase: PhaseError, Err: shortErr(err)}, true
	}
	w, h := svg.Size()
	if w <= 0 || h <= 0 {
		return RenderResult{Phase: PhaseError, Err: "empty diagram"}, true
	}
	return RenderResult{Phase: PhaseReady, SVG: svg, Width: w, Height: h, DiagramType: string(out.Type)}, true
}

// injectStyle puts css right after the opening <svg …> tag of doc.
func injectStyle(doc, css string) (string, bool) {
	start := strings.Index(doc, "<svg")
	if start < 0 {
		return "", false
	}
	var quote byte
	for i := start; i < len(doc); i++ {
		switch c := doc[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return doc[:i+1] + css + doc[i+1:], true
		}
	}
	return "", false
}

// shortErr makes err one short line: pele's message without its snippet.
func shortErr(err error) string {
	var pe *pele.Error
	msg := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		msg = "timed out"
	case errors.Is(err, context.Canceled):
		msg = "canceled"
	case errors.As(err, &pe):
		msg = pe.Message
	}
	lines := strings.FieldsFunc(msg, func(r rune) bool { return r == '\n' || r == '\r' })
	switch {
	case len(lines) == 0:
		msg = "unknown error"
	case len(lines) == 1:
		msg = strings.TrimSpace(lines[0])
	default:
		// "Parse error on line 2:", the snippet and caret, then what was
		// expected: keep the first and last lines.
		msg = strings.TrimSpace(lines[0]) + " " + strings.TrimSpace(lines[len(lines)-1])
	}
	if r := []rune(msg); len(r) > maxErrLen {
		msg = string(r[:maxErrLen-1]) + "…"
	}
	return msg
}

// themeCSS maps pal onto pele's CSS custom properties, every color opaque
// over the code block's background so diagrams read the same on any theme.
func themeCSS(p theme.Palette) string {
	bg := opaque(p.CodeBg, p.Panel)
	c := func(col style.Color) string { return hex(opaque(col, bg)) }
	vars := []struct{ name, value string }{
		{"bg", hex(bg)},
		{"fg", c(p.Text)},
		{"muted", c(p.TextMuted)},
		{"line", c(p.TextSecondary)},
		{"surface", c(p.Hover)},
		{"surface-alt", c(p.Active)},
		{"border", c(p.BorderStrong)},
		{"accent", c(p.Accent)},
		{"error", c(p.DangerInk)},
		{"critical", c(p.DangerInk)},
		{"series-1", c(p.Accent)},
		{"series-2", c(p.InfoInk)},
		{"series-3", c(p.SuccessInk)},
		{"series-4", c(p.WarningInk)},
		{"series-5", c(p.DangerInk)},
		{"series-6", c(p.AccentInk)},
		{"series-7", c(p.TextSecondary)},
		{"series-8", c(p.TextMuted)},
	}
	var b strings.Builder
	b.WriteString("<style>:root{")
	for _, v := range vars {
		fmt.Fprintf(&b, "--pele-%s:%s;", v.name, v.value)
	}
	b.WriteString("}</style>")
	return b.String()
}

// opaque paints col over base, and over white when base is unset.
func opaque(col, base style.Color) style.Color {
	if !base.IsSet() || base.A < 255 {
		base = base.Over(style.RGB(255, 255, 255))
	}
	if !col.IsSet() {
		return base
	}
	return col.Over(base)
}

func hex(c style.Color) string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }
