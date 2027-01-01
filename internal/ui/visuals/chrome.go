package visuals

import (
	"fmt"
	"math"
	"runtime"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

const (
	lightboxMinZoom  = 50
	lightboxMaxZoom  = 200
	lightboxZoomStep = 25

	lightboxMaxImageZoom = 400
	lightboxPanStep      = 80
)

// VisualChromeSpec configures the quiet frameless header and action affordances
// wrapped around an inline visual.
type VisualChromeSpec struct {
	VisualID    string
	ThreadID    string
	Kind        visual.Kind
	Version     int
	Title       string
	Description string
	SourceText  string
	PopoutURL   string
	CanPopout   bool
	CanSource   bool
	CanExpand   bool
}

// ChromeState retains per-visual chrome toggles such as source inspection mode.
type ChromeState struct {
	ShowSource *ui.Signal[bool]
}

// NewChromeState creates a ChromeState starting in visual view mode.
func NewChromeState() *ChromeState {
	return &ChromeState{
		ShowSource: ui.NewSignal(false),
	}
}

// RenderVisualChrome wraps a visual body in Nova's frameless presentation with
// ultra-quiet Source, Side Pane Popout, and Fullscreen Expand controls.
func RenderVisualChrome(key string, spec VisualChromeSpec, cs *ChromeState, actions HostActions, onExpand func(), body func()) ui.Element {
	if cs == nil {
		cs = NewChromeState()
	}
	showSourceBtn := spec.CanSource || spec.SourceText != ""
	showPopoutBtn := spec.CanPopout && spec.Kind == visual.KindHTML && actions.OpenSidePane != nil
	showExpandBtn := spec.CanExpand && onExpand != nil
	showHeader := spec.Title != "" || spec.Description != "" || spec.Version > 1 || showSourceBtn || showPopoutBtn || showExpandBtn

	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space6)).Children(func() {
		if showHeader {
			ui.Row().Key(key+"-header").Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(theme.Space8),
			).Children(func() {
				ui.Column().Style(s.Grow(1), s.Shrink(1), s.Gap(theme.Space2)).Children(func() {
					if spec.Title != "" || spec.Version > 1 {
						ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
							if spec.Title != "" {
								theme.BodyStrong.Apply(ui.Text(spec.Title)).Style(
									s.TextColor(func() s.Color { return theme.Current().Text }),
									s.SingleLine(true),
								)
							}
							if spec.Version > 1 {
								theme.NeutralChip(fmt.Sprintf("v%d", spec.Version))
							}
						})
					}
					if spec.Description != "" {
						theme.Small.Apply(ui.Text(spec.Description)).Style(
							s.TextColor(func() s.Color { return theme.Current().TextMuted }),
						)
					}
				})

				if showSourceBtn || showPopoutBtn || showExpandBtn {
					ui.Row().Key(key+"-actions").Style(s.Align(s.Center), s.Gap(theme.Space2), s.NoShrink(true)).Children(func() {
						if showSourceBtn {
							ui.DynamicOn(cs.ShowSource.Get, func(active bool) {
								tip := "View source"
								if active {
									tip = "View visual"
								}
								theme.Button(key+"-source", theme.ButtonSpec{
									Variant: theme.ButtonGhost,
									Size:    theme.SizeCompact,
									Icon:    "doc.text",
									Tooltip: tip,
									Active:  active,
								}).Label(tip).OnClick(func() {
									cs.ShowSource.Set(!cs.ShowSource.Peek())
								})
							})
						}
						if showPopoutBtn {
							theme.Button(key+"-popout", theme.ButtonSpec{
								Variant: theme.ButtonGhost,
								Size:    theme.SizeCompact,
								Icon:    "rectangle.split.2x1",
								Tooltip: "Open in side pane",
							}).Label("Open in side pane").OnClick(func() {
								actions.OpenSidePane(spec.ThreadID, spec.VisualID, spec.Title, spec.PopoutURL)
							})
						}
						if showExpandBtn {
							theme.Button(key+"-expand", theme.ButtonSpec{
								Variant: theme.ButtonGhost,
								Size:    theme.SizeCompact,
								Icon:    "arrow.up.left.and.arrow.down.right",
								Tooltip: "Expand fullscreen",
							}).Label("Expand fullscreen").OnClick(onExpand)
						}
					})
				}
			})
		}

		ui.DynamicOn(cs.ShowSource.Get, func(showSrc bool) {
			if !showSrc {
				if body != nil {
					body()
				}
				return
			}
			renderSourcePanel(key+"-source-panel", spec, actions)
		})
	})
}

func renderSourcePanel(key string, spec VisualChromeSpec, actions HostActions) {
	langLabel := "SOURCE"
	switch spec.Kind {
	case visual.KindHTML:
		langLabel = "HTML"
	case visual.KindWidget:
		langLabel = "WIDGET JSON"
	}
	ui.Column().Key(key).Style(
		s.Width(s.Fill),
		s.Gap(theme.Space6),
		s.Padding(theme.Space8, theme.Space12),
		s.Radius(theme.RowRadius),
		s.Background(func() s.Color { return theme.Current().CodeBg }),
		s.BorderWidth(theme.HairlineWidth),
		s.BorderColor(func() s.Color { return theme.Current().Hairline }),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			theme.Caption.Apply(ui.Text(langLabel)).Style(
				s.TextColor(func() s.Color { return theme.Current().TextFaint }),
			)
			theme.Button(key+"-copy", theme.ButtonSpec{
				Variant: theme.ButtonGhost,
				Size:    theme.SizeCompact,
				Icon:    "doc.on.doc",
				Label:   "Copy source",
				Tooltip: "Copy source",
			}).OnClick(func() {
				if actions.CopyText != nil {
					actions.CopyText(spec.SourceText)
				}
				if actions.NotifyToast != nil {
					actions.NotifyToast("Copied", "Visual source copied to clipboard")
				}
			})
		})
		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(420)).Children(func() {
			theme.Mono.Apply(ui.Text(spec.SourceText)).Style(
				s.TextColor(func() s.Color { return theme.Current().Text }),
			)
		})
	})
}

// RenderActionConfirmBar displays a native inline confirmation strip whenever
// an untrusted HTML page (or a confirmed widget button) requests a privileged
// host action: send_prompt, open_link, open_file, or copy.
func RenderActionConfirmBar(key string, pending *ui.Signal[*PendingBridgeAction], onConfirm func(*PendingBridgeAction), onDismiss func()) ui.Element {
	return ui.Box().Key(key).Style(s.Width(s.Fill), s.NoShrink(true)).Children(func() {
		if pending == nil {
			return
		}
		ui.DynamicOn(pending.Get, func(act *PendingBridgeAction) {
			if act == nil {
				return
			}
			message, confirmLabel := actionConfirmPresentation(act)
			ui.Row().Key(key+"-bar").Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(theme.Space8),
				s.Padding(theme.Space8, theme.Space12),
				s.Background(func() s.Color { return theme.Current().AccentSoft }),
				s.BorderWidth(0, 0, 0, 3),
				s.BorderColor(func() s.Color { return theme.Current().Accent }),
				s.Radius(0, theme.ControlRadius, theme.ControlRadius, 0),
			).Children(func() {
				theme.Small.Apply(ui.Text(message)).Style(
					s.Grow(1),
					s.Shrink(1),
					s.TextColor(func() s.Color { return theme.Current().Text }),
				)
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6), s.NoShrink(true)).Children(func() {
					theme.Button(key+"-confirm", theme.ButtonSpec{
						Variant: theme.ButtonPrimary,
						Size:    theme.SizeCompact,
						Label:   confirmLabel,
					}).OnClick(func() {
						if onConfirm != nil {
							onConfirm(act)
						}
					})
					theme.Button(key+"-dismiss", theme.ButtonSpec{
						Variant: theme.ButtonGhost,
						Size:    theme.SizeCompact,
						Label:   "Dismiss",
					}).OnClick(func() {
						if onDismiss != nil {
							onDismiss()
						}
					})
				})
			})
		})
	})
}

func actionConfirmPresentation(act *PendingBridgeAction) (message string, confirmLabel string) {
	summary := strings.TrimSpace(act.Summary)
	switch act.Type {
	case "open_link":
		if summary == "" {
			summary = strings.TrimSpace(act.URL)
		}
		prefix := "Open external link: "
		if act.Label != "" {
			prefix = act.Label + ": "
		}
		return prefix + compactPreview(summary, 140), "Open link"
	case "open_file":
		if summary == "" {
			summary = strings.TrimSpace(act.Path)
			if act.Line > 0 {
				summary = fmt.Sprintf("%s:%d", summary, act.Line)
			}
		}
		prefix := "Open file: "
		if act.Label != "" {
			prefix = act.Label + ": "
		}
		return prefix + compactPreview(summary, 140), "Open file"
	case "copy":
		if summary == "" {
			summary = act.Text
		}
		prefix := "Copy to clipboard: "
		if act.Label != "" {
			prefix = act.Label + ": "
		}
		return prefix + compactPreview(summary, 140), "Copy"
	default:
		if summary == "" {
			summary = act.Prompt
		}
		prefix := "Send to agent: "
		if act.Label != "" {
			prefix = act.Label + ": "
		}
		return prefix + compactPreview(summary, 140), "Send"
	}
}

func compactPreview(raw string, maxLen int) string {
	preview := strings.Join(strings.Fields(raw), " ")
	if maxLen > 3 && len(preview) > maxLen {
		return preview[:maxLen-3] + "..."
	}
	return preview
}

// LightboxMode identifies what kind of visual content the fullscreen lightbox shows.
type LightboxMode uint8

const (
	LightboxNone LightboxMode = iota
	LightboxHTML
	LightboxWidget
	LightboxImageGallery
)

// LightboxState holds reactive state for Nova's in-app fullscreen visual lightbox.
type LightboxState struct {
	Open        *ui.Signal[bool]
	Mode        *ui.Signal[LightboxMode]
	Title       *ui.Signal[string]
	Description *ui.Signal[string]
	ZoomPercent *ui.Signal[int]
	Images      *ui.Signal[[]ImageItem]
	ImageIndex  *ui.Signal[int]

	// In image mode ZoomPercent is of the image's own size, one image pixel to
	// a DIP at 100, and follows the size that fits the stage while fit is set.
	fit       *ui.Signal[bool]
	pan       *ui.ScrollState
	stage     ui.Size // room for the image, as last laid out
	natural   ui.Size // the shown image's own size
	pinchRest float64 // zoom asked for by a pinch or wheel but below 1%
}

// NewLightboxState constructs a closed LightboxState at 100% zoom.
func NewLightboxState() *LightboxState {
	return &LightboxState{
		Open:        ui.NewSignal(false),
		Mode:        ui.NewSignal(LightboxNone),
		Title:       ui.NewSignal(""),
		Description: ui.NewSignal(""),
		ZoomPercent: ui.NewSignal(100),
		Images:      ui.NewSignalFunc([]ImageItem(nil), nil),
		ImageIndex:  ui.NewSignal(0),
		fit:         ui.NewSignal(true),
		pan:         ui.NewScrollState(),
		pinchRest:   1,
	}
}

// OpenHTML opens the lightbox for an HTML visual at 100% zoom.
func (l *LightboxState) OpenHTML(title, description string) {
	l.Mode.Set(LightboxHTML)
	l.Title.Set(title)
	l.Description.Set(description)
	l.ZoomPercent.Set(100)
	l.Open.Set(true)
}

// OpenWidget opens the lightbox for a declarative widget on a wide canvas.
func (l *LightboxState) OpenWidget(title, description string) {
	l.Mode.Set(LightboxWidget)
	l.Title.Set(title)
	l.Description.Set(description)
	l.ZoomPercent.Set(100)
	l.Open.Set(true)
}

// OpenImages opens the lightbox for one or more images starting at startIndex.
func (l *LightboxState) OpenImages(items []ImageItem, startIndex int) {
	if len(items) == 0 {
		return
	}
	idx := clampInt(startIndex, 0, len(items)-1)
	l.Images.Set(append([]ImageItem(nil), items...))
	l.ImageIndex.Set(idx)
	l.Mode.Set(LightboxImageGallery)
	l.Title.Set(items[idx].Title)
	l.Description.Set(items[idx].Description)
	l.ZoomPercent.Set(100)
	l.fit.Set(true)
	l.pan.ScrollTo(0, 0)
	l.pinchRest = 1
	l.Open.Set(true)
}

// image is the image shown in image mode.
func (l *LightboxState) image() (ImageItem, bool) {
	imgs, idx := l.Images.Get(), l.ImageIndex.Get()
	if l.Mode.Get() != LightboxImageGallery || idx < 0 || idx >= len(imgs) {
		return ImageItem{}, false
	}
	return imgs[idx], true
}

// Close dismisses the lightbox modal.
func (l *LightboxState) Close() {
	l.Open.Set(false)
}

// ZoomIn increases zoom by 25%, up to 200%, or 400% for images.
func (l *LightboxState) ZoomIn() {
	if l.Mode.Peek() == LightboxImageGallery {
		l.zoomImageTo((l.ZoomPercent.Peek()/lightboxZoomStep+1)*lightboxZoomStep, l.stageCenter())
		return
	}
	l.ZoomPercent.Set(min(lightboxMaxZoom, l.ZoomPercent.Peek()+lightboxZoomStep))
}

// ZoomOut decreases zoom by 25% down to 50%, or to where a larger image fits.
func (l *LightboxState) ZoomOut() {
	if l.Mode.Peek() == LightboxImageGallery {
		l.zoomImageTo((l.ZoomPercent.Peek()-1)/lightboxZoomStep*lightboxZoomStep, l.stageCenter())
		return
	}
	l.ZoomPercent.Set(max(lightboxMinZoom, l.ZoomPercent.Peek()-lightboxZoomStep))
}

// ResetZoom resets zoom to 100%, or fits an image in the lightbox.
func (l *LightboxState) ResetZoom() {
	if l.Mode.Peek() == LightboxImageGallery {
		l.zoomImageTo(l.fitPercent(), l.stageCenter())
		return
	}
	l.ZoomPercent.Set(100)
}

// ActualSize shows an image at its own size.
func (l *LightboxState) ActualSize() {
	if l.Mode.Peek() == LightboxImageGallery {
		l.zoomImageTo(100, l.stageCenter())
	}
}

func (l *LightboxState) stageCenter() ui.Point {
	return ui.Point{X: l.stage.Width / 2, Y: l.stage.Height / 2}
}

// fitPercent is the zoom at which the whole image shows, never enlarging it.
func (l *LightboxState) fitPercent() int {
	if l.natural.Width <= 0 || l.natural.Height <= 0 || l.stage.Width <= 0 || l.stage.Height <= 0 {
		return 100
	}
	return clampInt(int(100*min(l.stage.Width/l.natural.Width, l.stage.Height/l.natural.Height)), 1, 100)
}

// zoomImageTo zooms the image, keeping what it shows at a point of the stage
// under that point.
func (l *LightboxState) zoomImageTo(percent int, at ui.Point) {
	fit := l.fitPercent()
	from, to := l.ZoomPercent.Peek(), clampInt(percent, min(lightboxMinZoom, fit), lightboxMaxImageZoom)
	l.fit.Set(to == fit)
	l.pinchRest = 1
	if to == from {
		return
	}
	along := func(scrolled, at, natural, stage float32) float32 {
		before, after := natural*float32(from)/100, natural*float32(to)/100
		onImage := (scrolled + at - max(0, (stage-before)/2)) / before
		return max(0, onImage*after+max(0, (stage-after)/2)-at)
	}
	// Several zooms can come before the first is laid out, as from a fast pinch.
	left, top := l.pan.X(), l.pan.Y()
	if x, y, ok := l.pan.Target(); ok {
		zoom := float32(from) / 100
		left = min(x, max(0, l.natural.Width*zoom-l.stage.Width))
		top = min(y, max(0, l.natural.Height*zoom-l.stage.Height))
	}
	x := along(left, at.X, l.natural.Width, l.stage.Width)
	y := along(top, at.Y, l.natural.Height, l.stage.Height)
	l.ZoomPercent.Set(to)
	l.pan.ScrollTo(x, y)
}

// zoomImageBy zooms the image by a pinch's or wheel's factor around a point of
// the stage, adding up steps too small to show.
func (l *LightboxState) zoomImageBy(factor float64, at ui.Point) {
	from := l.ZoomPercent.Peek()
	want := float64(from) * l.pinchRest * factor
	if to := int(math.Round(want)); to != from {
		l.zoomImageTo(to, at)
		return
	}
	l.pinchRest = want / float64(from)
}

// toggleImageZoom goes between the whole image and its own size, or twice that
// for an image that already fits at its own.
func (l *LightboxState) toggleImageZoom(at ui.Point) {
	switch {
	case !l.fit.Peek():
		l.zoomImageTo(l.fitPercent(), at)
	case l.fitPercent() < 100:
		l.zoomImageTo(100, at)
	default:
		l.zoomImageTo(200, at)
	}
}

// imageKey handles the keys of image mode: +, - and 0 zoom, 1 shows the actual
// size, the arrows move a zoomed image or else go through the gallery, and
// Escape closes.
func (l *LightboxState) imageKey(k ui.KeyEvent) bool {
	if k.Mods != 0 && !(k.Mods == ui.Shift && k.Key == ui.KeyEqual) {
		return false
	}
	pannable := l.pan.MaxX() > 0 || l.pan.MaxY() > 0
	move := func(dx, dy float32) bool {
		if pannable {
			l.pan.ScrollTo(max(0, l.pan.X()+dx), max(0, l.pan.Y()+dy))
		}
		return pannable
	}
	switch k.Key {
	case ui.KeyEqual:
		l.ZoomIn()
	case ui.KeyMinus:
		l.ZoomOut()
	case ui.Key0:
		l.ResetZoom()
	case ui.Key1:
		l.ActualSize()
	case ui.KeyEscape: // here, before a button's tip takes it
		l.Close()
	case ui.KeyUp:
		return move(0, -lightboxPanStep)
	case ui.KeyDown:
		return move(0, lightboxPanStep)
	case ui.KeyLeft:
		if !move(-lightboxPanStep, 0) {
			l.PrevImage()
		}
	case ui.KeyRight:
		if !move(lightboxPanStep, 0) {
			l.NextImage()
		}
	default:
		return false
	}
	return true
}

// NextImage advances to the next image in gallery mode (wrapping around).
func (l *LightboxState) NextImage() {
	imgs := l.Images.Peek()
	if len(imgs) <= 1 {
		return
	}
	next := (l.ImageIndex.Peek() + 1) % len(imgs)
	l.ImageIndex.Set(next)
	l.Title.Set(imgs[next].Title)
	l.Description.Set(imgs[next].Description)
}

// PrevImage moves to the previous image in gallery mode (wrapping around).
func (l *LightboxState) PrevImage() {
	imgs := l.Images.Peek()
	if len(imgs) <= 1 {
		return
	}
	prev := (l.ImageIndex.Peek() - 1 + len(imgs)) % len(imgs)
	l.ImageIndex.Set(prev)
	l.Title.Set(imgs[prev].Title)
	l.Description.Set(imgs[prev].Description)
}

// RenderLightbox mounts the in-app fullscreen visual inspection dialog using
// ui.DialogBase (supporting Escape and backdrop dismissal plus zoom).
func RenderLightbox(st *LightboxState, cache *ImageCache, renderHTML func(zoom float64), renderWidget func()) {
	if st == nil {
		return
	}
	theme.CoverWhile(st.Open)
	ui.DialogBase(st.Open, func(backdrop, panel ui.Element) {
		backdrop.Style(
			s.Background(func() s.Color { return theme.Current().Scrim }),
			s.Padding(theme.Space24),
			s.Align(s.Center),
			s.Justify(s.Center),
		)
		theme.ModalSurface(panel, theme.Palette{}).Key("visual-lightbox-panel").Style(
			s.Width(s.Percent(92)),
			s.Height(s.Percent(90)),
			// An image takes all the room there is.
			s.MaxWidth(func() float32 {
				if st.Mode.Get() == LightboxImageGallery {
					return math.MaxInt16
				}
				return 1160
			}),
			s.MaxHeight(func() float32 {
				if st.Mode.Get() == LightboxImageGallery {
					return math.MaxInt16
				}
				return 860
			}),
			s.Overflow(s.Clip),
		)
		panel.OnKey(func(k ui.KeyEvent) bool {
			return st.Mode.Peek() == LightboxImageGallery && st.imageKey(k)
		})

		// Top lightbox toolbar
		theme.SurfaceRow(theme.Roles.Popover).Key("visual-lightbox-bar").Style(
			s.Width(s.Fill),
			s.Height(44),
			s.Padding(0, theme.Space12, 0, theme.Space16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(theme.Space12),
			s.NoShrink(true),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.Grow(1), s.Shrink(1)).Children(func() {
				theme.Title.Apply(ui.Text(func() string {
					if t := st.Title.Get(); t != "" {
						return t
					}
					return "Visual"
				})).Style(
					s.TextColor(func() s.Color { return theme.Current().Text }),
					s.SingleLine(true),
				)
				ui.Show(func() bool {
					return st.Mode.Get() == LightboxImageGallery && len(st.Images.Get()) > 1
				}, func() {
					theme.Tabular(theme.Small.Apply(ui.Text(func() string {
						return fmt.Sprintf("%d / %d", st.ImageIndex.Get()+1, len(st.Images.Get()))
					}))).Style(s.TextColor(func() s.Color { return theme.Current().TextMuted }))
				})
			})

			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space4), s.NoShrink(true)).Children(func() {
				ui.Show(func() bool {
					m := st.Mode.Get()
					return m == LightboxHTML || m == LightboxImageGallery
				}, func() {
					theme.Button("visual-lightbox-zoom-out", theme.ButtonSpec{
						Variant: theme.ButtonGhost,
						Size:    theme.SizeCompact,
						Label:   "-",
						Tooltip: "Zoom out",
					}).Label("Zoom out").OnClick(st.ZoomOut)

					ui.ButtonBase().Key("visual-lightbox-zoom-reset").Label("Reset zoom").Style(
						s.Height(theme.SizeCompact.Height()),
						s.Padding(0, theme.Space6),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(theme.ControlRadius),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(s.Palette.SurfaceHover)),
					).OnClick(st.ResetZoom).Children(func() {
						theme.Tabular(theme.SmallStrong.Apply(ui.Text(func() string {
							return fmt.Sprintf("%d%%", st.ZoomPercent.Get())
						}))).Style(s.TextColor(func() s.Color { return theme.Current().Text }))
					})

					theme.Button("visual-lightbox-zoom-in", theme.ButtonSpec{
						Variant: theme.ButtonGhost,
						Size:    theme.SizeCompact,
						Label:   "+",
						Tooltip: "Zoom in",
					}).Label("Zoom in").OnClick(st.ZoomIn)
				})
				ui.Show(func() bool { return st.Mode.Get() == LightboxImageGallery }, func() {
					theme.Button("visual-lightbox-actual-size", theme.ButtonSpec{
						Variant: theme.ButtonGhost,
						Size:    theme.SizeCompact,
						Label:   "1:1",
						Tooltip: "Actual size (1)",
					}).Label("Actual size").OnClick(st.ActualSize)
				})
				ui.Show(func() bool {
					item, ok := st.image()
					return ok && item.Reloads
				}, func() {
					theme.Button("visual-lightbox-reload", theme.ButtonSpec{
						Variant: theme.ButtonGhost,
						Size:    theme.SizeCompact,
						Icon:    "arrow.clockwise",
						Tooltip: "Reload image",
					}).Label("Reload image").OnClick(func() {
						cache.Reload(ui.Untrack(func() ImageItem { item, _ := st.image(); return item }))
					})
				})

				theme.Button("visual-lightbox-close", theme.ButtonSpec{
					Variant: theme.ButtonGhost,
					Size:    theme.SizeCompact,
					Icon:    "xmark",
					Tooltip: "Close lightbox",
				}).Label("Close lightbox").OnClick(st.Close)
			})
		})

		theme.Divider()

		// Lightbox content stage
		theme.SurfaceColumn(theme.Roles.Popover).Key("visual-lightbox-body").Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.DynamicOn(st.Mode.Get, func(mode LightboxMode) {
				switch mode {
				case LightboxHTML:
					renderLightboxHTML(st, renderHTML)
				case LightboxWidget:
					renderLightboxWidget(renderWidget)
				case LightboxImageGallery:
					renderLightboxGallery(st, cache)
				}
			})
		})
	})
}

func renderLightboxHTML(st *LightboxState, renderHTML func(zoom float64)) {
	ui.Column().Key("visual-lightbox-html").Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Padding(theme.Space12)).Children(func() {
		ui.DynamicOn(st.ZoomPercent.Get, func(zoomPct int) {
			if renderHTML != nil {
				renderHTML(float64(zoomPct) / 100.0)
			}
		})
	})
}

func renderLightboxWidget(renderWidget func()) {
	ui.ScrollView().Key("visual-lightbox-widget").Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(960),
			s.Padding(theme.Space20, theme.Space24),
			s.AlignSelf(s.Center),
		).Children(func() {
			if renderWidget != nil {
				renderWidget()
			}
		})
	})
}

func renderLightboxGallery(st *LightboxState, cache *ImageCache) {
	ui.Column().Key("visual-lightbox-gallery").Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Padding(theme.Space16),
		s.Gap(theme.Space12),
	).Children(func() {
		ui.Row().Style(s.Grow(1), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space12)).Children(func() {
			ui.Show(func() bool { return len(st.Images.Get()) > 1 }, func() {
				theme.Button("visual-lightbox-prev", theme.ButtonSpec{
					Variant: theme.ButtonSecondary,
					Size:    theme.SizeDefault,
					Icon:    "chevron.left",
					Tooltip: "Previous image",
				}).Label("Previous image").OnClick(st.PrevImage)
			})

			renderLightboxImageStage(st, cache)

			ui.Show(func() bool { return len(st.Images.Get()) > 1 }, func() {
				theme.Button("visual-lightbox-next", theme.ButtonSpec{
					Variant: theme.ButtonSecondary,
					Size:    theme.SizeDefault,
					Icon:    "chevron.right",
					Tooltip: "Next image",
				}).Label("Next image").OnClick(st.NextImage)
			})
		})

		ui.Show(func() bool { return st.Description.Get() != "" }, func() {
			theme.Small.Apply(ui.Text(st.Description)).Style(
				s.TextColor(func() s.Color { return theme.Current().TextMuted }),
				s.AlignSelf(s.Center),
			)
		})
	})
}

// renderLightboxImageStage shows the gallery's current image, which the wheel, a
// drag and the arrow keys move once it is zoomed beyond the stage.
func renderLightboxImageStage(st *LightboxState, cache *ImageCache) {
	// The stage takes the focus as the lightbox opens: on the first button of
	// the bar, that button's tip would take the first Escape.
	stage := ui.Box().Key("visual-lightbox-stage").Label("Image viewer").TrackScroll(st.pan).
		TabStop(false).AutoFocus(ui.FocusOptions{NoRing: true}).
		Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(s.Fill), s.Overflow(s.ScrollBoth))
	size := stage.Size()
	current := func() (ImageItem, CachedImage, bool) {
		if cache != nil {
			cache.Rev().Get()
		}
		item, ok := st.image()
		if !ok {
			return ImageItem{}, CachedImage{}, false
		}
		cached, ok := cache.Lookup(item)
		return item, cached, ok
	}
	type view struct {
		natural, stage ui.Size
		fit            bool
	}
	ui.Watch(func() view {
		item, cached, _ := current()
		return view{naturalImageSize(item, cached), size.Get(), st.fit.Get()}
	}, func(v, _ view) {
		st.natural, st.stage = v.natural, v.stage
		if v.fit {
			st.ZoomPercent.Set(st.fitPercent())
		}
	})
	// at is a point of the window on the stage.
	at := func(p ui.Point) ui.Point {
		b := stage.LayoutBounds()
		return ui.Point{X: p.X - b.X, Y: p.Y - b.Y}
	}
	stage.OnScroll(func(ev ui.ScrollEvent) bool {
		if ev.Mods&(ui.Cmd|ui.Ctrl) == 0 {
			return false
		}
		st.zoomImageBy(math.Exp(-float64(ev.DY)/200), ui.Point{X: ev.X, Y: ev.Y})
		return true
	})
	stage.OnPinch(func(p ui.Pinch) { st.zoomImageBy(float64(p.Scale), ui.Point{X: p.X, Y: p.Y}) })

	stage.Children(func() {
		ui.DynamicOn(func() string {
			rev := uint64(0)
			if cache != nil {
				rev = cache.Rev().Get()
			}
			return fmt.Sprintf("%d:%d:%t", st.ImageIndex.Get(), rev, size.Get().Width > 0)
		}, func(string) {
			if size.Peek().Width <= 0 {
				return
			}
			var item ImageItem
			var cached CachedImage
			var ok bool
			ui.Untrack(func() bool { item, cached, ok = current(); return ok })
			natural := naturalImageSize(item, cached)
			zoomed := func() ui.Size {
				zoom := float32(st.ZoomPercent.Get()) / 100
				return ui.Size{Width: natural.Width * zoom, Height: natural.Height * zoom}
			}
			if !ok || !cached.Valid() {
				zoomed = func() ui.Size { return ui.Size{} }
			}
			canvas := ui.Row().Key("visual-lightbox-canvas").Style(
				s.Width(func() float32 { return max(size.Get().Width, zoomed().Width) }),
				s.Height(func() float32 { return max(size.Get().Height, zoomed().Height) }),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Justify(s.Center),
			)
			canvas.Children(func() {
				if !ok {
					ui.Column().Style(s.Align(s.Center), s.Gap(theme.Space12)).Children(func() {
						theme.Spinner(24, s.Palette.Accent)
						theme.Small.Apply(ui.Text("Loading image…")).Style(
							s.TextColor(func() s.Color { return theme.Current().TextSecondary }),
						)
					})
					return
				}
				if !cached.Valid() {
					renderLightboxImageError(cache, item, cached)
					return
				}
				label := item.Title
				if label == "" {
					label = "Image"
				}
				img := cached.imageElement().Fit(ui.Contain).Key("visual-lightbox-img").Label(label).Style(
					s.Width(func() float32 { return zoomed().Width }),
					s.Height(func() float32 { return zoomed().Height }),
					s.NoShrink(true),
					s.Cursor(func() s.CursorShape {
						if st.fit.Get() {
							return s.CursorZoomIn
						}
						return s.CursorGrab
					}),
				)
				var pressed, scrolled ui.Point
				var dragged bool
				img.OnPointer(func(ev ui.PointerEvent) {
					if ev.Button != 0 {
						return
					}
					switch ev.Kind {
					case ui.PointerPress:
						pressed, scrolled, dragged = ev.Window, ui.Point{X: st.pan.X(), Y: st.pan.Y()}, false
					case ui.PointerMove:
						dx, dy := ev.Window.X-pressed.X, ev.Window.Y-pressed.Y
						if dragged = dragged || max(dx, -dx, dy, -dy) > 4; dragged {
							st.pan.ScrollTo(max(0, scrolled.X-dx), max(0, scrolled.Y-dy))
						}
					case ui.PointerRelease:
						// A finger taps twice, as in photo apps.
						if !dragged && (ev.Pointer != ui.PointerTouch || ev.Clicks == 2) {
							st.toggleImageZoom(at(ev.Window))
						}
					}
				})
			})
		})
	})
}

// hasFileManager is false on phones, which show no file in its folder.
const hasFileManager = runtime.GOOS != "android" && runtime.GOOS != "ios"

// renderLightboxImageError says why an image does not show.
func renderLightboxImageError(cache *ImageCache, item ImageItem, cached CachedImage) {
	ui.Column().Key("visual-lightbox-error").Style(
		s.MaxWidth(440),
		s.Padding(theme.Space16),
		s.Align(s.Center),
		s.Gap(theme.Space8),
	).Children(func() {
		theme.BodyStrong.Apply(ui.Text("Couldn’t load this image")).Style(
			s.TextColor(func() s.Color { return theme.Current().Text }),
		)
		if cached.Err != "" {
			theme.Small.Apply(ui.Text(cached.Err)).Style(
				s.TextColor(func() s.Color { return theme.Current().TextSecondary }),
				s.TextAlign(s.Center),
			)
		}
		ui.Row().Style(s.Gap(theme.Space8), s.Padding(theme.Space4, 0, 0, 0)).Children(func() {
			theme.Button("visual-lightbox-retry", theme.ButtonSpec{
				Variant: theme.ButtonSecondary,
				Icon:    "arrow.clockwise",
				Label:   "Try again",
			}).OnClick(func() { cache.Retry(item) })
			if cached.LocalPath != "" && hasFileManager {
				theme.Button("visual-lightbox-reveal", theme.ButtonSpec{
					Variant: theme.ButtonSecondary,
					Icon:    "folder",
					Label:   "Reveal in Finder",
				}).OnClick(func() { mygo.Shell.ShowItemInFolder(cached.LocalPath) })
			}
		})
	})
}

// naturalImageSize is the size an image shows at 100%.
func naturalImageSize(item ImageItem, cached CachedImage) ui.Size {
	w, h := cached.Width, cached.Height
	if w <= 0 || h <= 0 {
		w, h = item.Width, item.Height
	}
	if w <= 0 || h <= 0 {
		w, h = 480, 280
	}
	return ui.Size{Width: float32(w), Height: float32(h)}
}

// RenderHTMLBody renders an inline HTML visual's live WebView (or cached PNG
// poster with one-click activation when evicted) plus its prompt confirm bar.
func RenderHTMLBody(key string, entry *LiveEntry, pool *Pool) ui.Element {
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space6)).Children(func() {
		ui.Box().Key(key+"-stage").Style(
			s.Width(s.Fill),
			s.Height(entry.Height),
			s.Radius(theme.CardRadius),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.DynamicOn(entry.Revision.Get, func(uint64) {
				if wv := entry.WebView(); wv != nil && !wv.IsDestroyed() {
					wv.Element().Style(s.Width(s.Fill), s.Height(s.Fill), s.Radius(theme.CardRadius))
					return
				}
				renderEvictedPoster(key+"-poster", entry, pool)
			})
		})
		RenderActionConfirmBar(key+"-confirm", entry.PendingAction, func(act *PendingBridgeAction) {
			if pool != nil && act != nil {
				pool.ConfirmAction(act.VisualID, act)
			}
		}, func() {
			if pool != nil {
				pool.DismissAction(entry.VisualID)
			}
		})
	})
}

func renderEvictedPoster(key string, entry *LiveEntry, pool *Pool) {
	ui.Box().Key(key).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Radius(theme.CardRadius),
		s.Background(func() s.Color { return theme.Current().Surface }),
		s.BorderWidth(theme.HairlineWidth),
		s.BorderColor(func() s.Color { return theme.Current().Hairline }),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.DynamicOn(entry.Poster.Get, func(bmp *ui.Bitmap) {
			if bmp != nil {
				ui.Image(bmp).Fit(ui.Contain).Style(
					s.Position(s.Absolute),
					s.Left(0),
					s.Top(0),
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.Opacity(0.88),
				)
			}
		})
		ui.Column().Style(
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(theme.Space6),
			s.Padding(theme.Space12, theme.Space16),
			s.Radius(theme.RowRadius),
			s.Background(func() s.Color { return theme.Current().Popover.Alpha(0.92) }),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(func() s.Color { return theme.Current().Border }),
		).Children(func() {
			ui.Show(func() bool { return entry.Error.Get() != "" }, func() {
				theme.Small.Apply(ui.Text(entry.Error)).Style(
					s.TextColor(func() s.Color { return theme.Current().DangerInk }),
				)
			})
			theme.Button(key+"-activate", theme.ButtonSpec{
				Variant: theme.ButtonSecondary,
				Size:    theme.SizeCompact,
				Icon:    "play",
				Label:   "Activate interactive view",
			}).OnClick(func() {
				if pool != nil {
					pool.Activate(entry.VisualID)
				}
			})
		})
	})
}
