package mermaid

import (
	"context"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/theme"
)

// Languages are the fence languages Mermaid blocks use.
var Languages = []string{"mermaid", "mmd"}

// defaultMaxHeight and defaultMaxWidth bound a diagram inline, in DIPs:
// the width is theme.ReadingWidth less a code block's padding.
const (
	defaultMaxHeight = 480
	defaultMaxWidth  = 680
)

// minSide is the least an inline diagram's box shrinks to, in DIPs.
const minSide = 16

// Options configure CodeBlock.
type Options struct {
	// Palette themes the diagram and the block's controls.
	Palette theme.Palette
	// PaletteFunc, when set, is read in place of Palette as the block
	// shows and again as what it reads changes, so diagrams follow a
	// theme switch without their view remaking. With neither set, blocks
	// follow theme.Current.
	PaletteFunc func() theme.Palette
	// Cache holds renders: the package's default cache when nil.
	Cache *Cache
	// MaxHeight bounds the inline diagram's height in DIPs: 480 when <= 0.
	MaxHeight float32
	// MaxWidth bounds the inline diagram's width in DIPs: 680 when <= 0.
	MaxWidth float32
	// OnExpand opens the diagram large. Nil hides the Expand action.
	OnExpand func(svg *ui.SVG, title string)
}

// CodeHooks returns markdown.Options.Code hooks rendering every Mermaid
// language with opts.
func CodeHooks(opts Options) map[string]func(*markdown.CodeBlockView) {
	f := CodeBlock(opts)
	hooks := make(map[string]func(*markdown.CodeBlockView), len(Languages))
	for _, lang := range Languages {
		hooks[lang] = f
	}
	return hooks
}

// WrapFence makes src, a Mermaid file's text, a Markdown document of one
// mermaid code block, its fence longer than any backtick run in src.
func WrapFence(src string) string {
	run, longest := 0, 0
	for _, r := range src {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	if !strings.HasSuffix(src, "\n") {
		src += "\n"
	}
	return fence + "mermaid\n" + src + fence + "\n"
}

// bodyKey decides what a block's body shows.
type bodyKey struct {
	phase Phase
	mode  ViewMode
	svg   *ui.SVG
}

// CodeBlock returns a markdown code block hook that renders Mermaid
// source as a diagram once its fence closes, with the source a toggle
// away. While the block streams it shows the source, so half-written
// diagrams never flash errors.
func CodeBlock(opts Options) func(*markdown.CodeBlockView) {
	cache := opts.Cache
	if cache == nil {
		cache = defaultCache
	}
	if opts.MaxHeight <= 0 {
		opts.MaxHeight = defaultMaxHeight
	}
	if opts.MaxWidth <= 0 {
		opts.MaxWidth = defaultMaxWidth
	}
	// look is a block's palette and the diagram theme made of it.
	type look struct {
		pal theme.Palette
		css string
	}
	palFn := opts.PaletteFunc
	var fixed look
	if palFn == nil {
		if p := opts.Palette; p.Text.IsSet() {
			fixed = look{p, themeCSS(p)}
		} else {
			palFn = theme.Current
		}
	}

	return func(b *markdown.CodeBlockView) {
		c := ui.Current()
		res := ui.NewSignalFunc(RenderResult{Phase: PhaseStreaming}, nil)
		mode := ui.NewSignal(ViewDiagram)

		cur := ui.NewSignal(fixed)
		if palFn != nil {
			ui.Watch(palFn, func(p, _ theme.Palette) { cur.Set(look{p, themeCSS(p)}) })
		}
		muted := func() style.Color { return cur.Get().pal.TextMuted }

		// gen numbers renders; a result posts only while its render is the
		// newest and the block lives. Both are touched on the UI thread only.
		gen, alive := 0, true
		cancel := func() {}
		ui.OnCleanup(func() {
			alive = false
			cancel()
		})

		type source struct {
			open      bool
			code, css string
		}
		ui.Watch(func() source { return source{b.Open(), b.Code(), cur.Get().css} }, func(s, _ source) {
			gen++
			cancel()
			cancel = func() {}
			if s.open {
				res.Set(RenderResult{Phase: PhaseStreaming})
				return
			}
			if hit, ok := cache.get(keyOf(s.code, s.css)); ok {
				res.Set(hit)
				return
			}
			res.Set(RenderResult{Phase: PhaseRendering})
			ctx, stop := context.WithCancel(context.Background())
			cancel = stop
			my := gen
			post := c.Post
			go func() {
				out := cache.renderCached(ctx, s.code, s.css)
				post(func() {
					if alive && my == gen {
						res.Set(out)
					}
				})
			}()
		})

		caption := func() string {
			r := res.Get()
			if r.Phase == PhaseReady && r.DiagramType != "" {
				return "mermaid · " + r.DiagramType
			}
			return "mermaid"
		}
		expand := func() {
			r := res.Peek()
			if r.Phase == PhaseReady && opts.OnExpand != nil {
				opts.OnExpand(r.SVG, title(r))
			}
		}
		actions := func() {
			ui.Show(func() bool { return res.Get().Phase == PhaseReady }, func() {
				headerButton(muted, func() string {
					if mode.Get() == ViewDiagram {
						return "Code"
					}
					return "Diagram"
				}, func() string {
					if mode.Get() == ViewDiagram {
						return "Show code"
					}
					return "Show diagram"
				}, func() {
					if mode.Peek() == ViewDiagram {
						mode.Set(ViewSource)
					} else {
						mode.Set(ViewDiagram)
					}
				})
				if opts.OnExpand != nil {
					headerButton(muted, func() string { return "Expand" }, func() string { return "Expand diagram" }, expand).
						Tooltip("Expand diagram")
				}
			})
		}
		body := func() {
			ui.DynamicOn(func() bodyKey {
				r := res.Get()
				return bodyKey{phase: r.Phase, mode: mode.Get(), svg: r.SVG}
			}, func(k bodyKey) {
				r := res.Peek()
				switch {
				case k.phase == PhaseReady && k.mode == ViewDiagram:
					diagram(r, opts.MaxWidth, opts.MaxHeight, opts.OnExpand != nil, expand)
				case k.phase == PhaseError:
					theme.Small.Apply(ui.Text("Unable to render diagram: "+r.Err)).Style(
						style.TextColor(muted),
						style.Padding(theme.Space8, theme.Space12, 0, theme.Space12),
					)
					b.Body()
				default:
					b.Body()
				}
			})
		}
		markdown.CodeBlockFrame(b, caption, actions, body)
	}
}

// fitSize scales w×h down, its shape kept, to fit maxW×maxH, and no side
// below minSide.
func fitSize(w, h, maxW, maxH float32) (float32, float32) {
	if k := min(1, maxW/w, maxH/h); k < 1 {
		w, h = w*k, h*k
	}
	return max(w, minSide), max(h, minSide)
}

// diagram shows r's SVG at its natural size, fitted to maxW×maxH. Its box
// has a fixed height so a list measuring the row at any width reserves
// what the row draws; a narrower view letterboxes the drawing within it.
func diagram(r RenderResult, maxW, maxH float32, clickable bool, expand func()) {
	w, h := fitSize(r.Width, r.Height, maxW, maxH)
	frame := style.Of(style.Direction(style.Vertical), style.AlignSelf(style.Stretch),
		style.Align(style.Center), style.Justify(style.Center), style.Padding(theme.Space12))
	img := func() {
		ui.Image(r.SVG).Fit(ui.Contain).Style(
			style.Width(w), style.MaxWidth(style.Percent(100)), style.Height(h),
		)
	}
	if !clickable {
		ui.Column().Style(frame).Role(ui.RoleImage).Label(title(r)).Children(img)
		return
	}
	ui.ButtonBase().Style(frame, style.Cursor(style.CursorPointer)).
		Label("Expand mermaid diagram").OnClick(expand).Children(img)
}

// headerButton is a compact text action matching the copy button. A
// state's colors are constants, so hover takes the theme's Text.
func headerButton(muted func() style.Color, text, label func() string, onClick func()) ui.Element {
	btn := ui.ButtonBase().Style(
		style.Height(theme.SizeCompact.Height()), style.Padding(0, theme.Space8),
		style.Radius(theme.ControlRadius), style.Align(style.Center),
		style.Cursor(style.CursorPointer), style.TextColor(muted),
		style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
		theme.HoverFade,
	).Label(label).OnClick(onClick)
	return btn.Children(func() { theme.Small.Apply(ui.Text(text)) })
}

// title names r for the lightbox.
func title(r RenderResult) string {
	if r.DiagramType == "" {
		return "Mermaid diagram"
	}
	return "Mermaid " + r.DiagramType
}
