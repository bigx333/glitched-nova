package mermaid

import (
	"context"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/theme"
)

// Languages are the fence languages Mermaid blocks use.
var Languages = []string{"mermaid", "mmd"}

// defaultMaxHeight is how tall a diagram shows inline, in DIPs.
const defaultMaxHeight = 480

// Options configure CodeBlock.
type Options struct {
	// Palette themes the diagram and the block's controls.
	Palette theme.Palette
	// Cache holds renders: the package's default cache when nil.
	Cache *Cache
	// MaxHeight bounds the inline diagram's height in DIPs: 480 when <= 0.
	MaxHeight float32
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
	css := themeCSS(opts.Palette)
	p := opts.Palette

	return func(b *markdown.CodeBlockView) {
		c := ui.Current()
		res := ui.NewSignalFunc(RenderResult{Phase: PhaseStreaming}, nil)
		mode := ui.NewSignal(ViewDiagram)

		// gen numbers renders; a result posts only while its render is the
		// newest and the block lives. Both are touched on the UI thread only.
		gen, alive := 0, true
		cancel := func() {}
		ui.OnCleanup(func() {
			alive = false
			cancel()
		})

		type source struct {
			open bool
			code string
		}
		ui.Watch(func() source { return source{b.Open(), b.Code()} }, func(s, _ source) {
			gen++
			cancel()
			cancel = func() {}
			if s.open {
				res.Set(RenderResult{Phase: PhaseStreaming})
				return
			}
			if hit, ok := cache.get(keyOf(s.code, css)); ok {
				res.Set(hit)
				return
			}
			res.Set(RenderResult{Phase: PhaseRendering})
			ctx, stop := context.WithCancel(context.Background())
			cancel = stop
			my := gen
			post := c.Post
			go func() {
				out := cache.renderCached(ctx, s.code, css)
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
				headerButton(p, func() string {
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
					headerButton(p, func() string { return "Expand" }, func() string { return "Expand diagram" }, expand).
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
					diagram(r, opts.MaxHeight, opts.OnExpand != nil, expand)
				case k.phase == PhaseError:
					theme.Small.Apply(ui.Text("Unable to render diagram: "+r.Err)).Style(
						style.TextColor(p.TextMuted),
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

// diagram shows r's SVG at its natural size, no taller than maxH, its
// shape kept as the view narrows it.
func diagram(r RenderResult, maxH float32, clickable bool, expand func()) {
	w, h := r.Width, r.Height
	if h > maxH {
		w, h = w*maxH/h, maxH
	}
	frame := style.Of(style.AlignSelf(style.Stretch), style.Align(style.Center), style.Justify(style.Center),
		style.Padding(theme.Space12))
	img := func() {
		ui.Image(r.SVG).Fit(ui.Contain).Style(
			style.Width(w), style.MaxWidth(style.Percent(100)),
			style.Height(style.Auto), style.AspectRatio(w/h),
		)
	}
	if !clickable {
		ui.Column().Style(frame).Role(ui.RoleImage).Label(title(r)).Children(img)
		return
	}
	ui.ButtonBase().Style(frame, style.Cursor(style.CursorPointer)).
		Label("Expand mermaid diagram").OnClick(expand).Children(img)
}

// headerButton is a compact text action matching the copy button.
func headerButton(p theme.Palette, text, label func() string, onClick func()) ui.Element {
	btn := ui.ButtonBase().Style(
		style.Height(theme.SizeCompact.Height()), style.Padding(0, theme.Space8),
		style.Radius(theme.ControlRadius), style.Align(style.Center),
		style.Cursor(style.CursorPointer), style.TextColor(p.TextMuted),
		style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(p.Text)),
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
