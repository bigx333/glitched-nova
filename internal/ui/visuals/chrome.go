package visuals

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

const (
	lightboxMinZoom  = 50
	lightboxMaxZoom  = 200
	lightboxZoomStep = 25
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
	l.Open.Set(true)
}

// Close dismisses the lightbox modal.
func (l *LightboxState) Close() {
	l.Open.Set(false)
}

// ZoomIn increases zoom by 25% up to 200%.
func (l *LightboxState) ZoomIn() {
	l.ZoomPercent.Set(min(lightboxMaxZoom, l.ZoomPercent.Peek()+lightboxZoomStep))
}

// ZoomOut decreases zoom by 25% down to 50%.
func (l *LightboxState) ZoomOut() {
	l.ZoomPercent.Set(max(lightboxMinZoom, l.ZoomPercent.Peek()-lightboxZoomStep))
}

// ResetZoom resets zoom to 100%.
func (l *LightboxState) ResetZoom() {
	l.ZoomPercent.Set(100)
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
// ui.DialogBase (supporting Escape and backdrop dismissal plus 50%..200% zoom).
func RenderLightbox(st *LightboxState, cache *ImageCache, renderHTML func(zoom float64), renderWidget func()) {
	if st == nil {
		return
	}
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
			s.MaxWidth(1160),
			s.MaxHeight(860),
			s.Overflow(s.Clip),
		)
		panel.OnKey(func(k ui.KeyEvent) bool {
			if k.Mods != 0 {
				return false
			}
			switch k.Key {
			case ui.KeyRight:
				if st.Mode.Peek() == LightboxImageGallery {
					st.NextImage()
					return true
				}
			case ui.KeyLeft:
				if st.Mode.Peek() == LightboxImageGallery {
					st.PrevImage()
					return true
				}
			}
			return false
		})

		// Top lightbox toolbar
		ui.Row().Key("visual-lightbox-bar").Style(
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
		ui.Column().Key("visual-lightbox-body").Style(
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

			ui.ScrollView().Style(s.Grow(1), s.Height(s.Fill)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(theme.Space8)).Children(func() {
					ui.DynamicOn(func() string {
						rev := uint64(0)
						if cache != nil {
							rev = cache.Rev().Get()
						}
						return fmt.Sprintf("%d:%d:%d", st.ImageIndex.Get(), st.ZoomPercent.Get(), rev)
					}, func(string) {
						imgs := st.Images.Peek()
						idx := st.ImageIndex.Peek()
						if idx < 0 || idx >= len(imgs) {
							return
						}
						item := imgs[idx]
						zoomScale := float32(st.ZoomPercent.Peek()) / 100.0
						cached, ok := cache.Lookup(item)
						if !ok {
							theme.Spinner(24, s.Palette.Accent)
							return
						}
						if !cached.Valid() {
							errText := cached.Err
							if errText == "" {
								errText = "Unable to load image"
							}
							theme.Small.Apply(ui.Text(errText)).Style(
								s.TextColor(func() s.Color { return theme.Current().TextMuted }),
							)
							theme.Button("visual-lightbox-retry", theme.ButtonSpec{
								Variant: theme.ButtonSecondary,
								Size:    theme.SizeCompact,
								Label:   "Try again",
							}).OnClick(func() { cache.Retry(item) })
							return
						}
						iw, ih := cached.Width, cached.Height
						if iw <= 0 || ih <= 0 {
							iw, ih = item.Width, item.Height
						}
						baseW, baseH := fittedImageBox(iw, ih, 840, 620)
						cached.imageElement().Fit(ui.Contain).Key("visual-lightbox-img").Style(
							s.Width(baseW*zoomScale),
							s.Height(baseH*zoomScale),
							s.Radius(theme.CardRadius),
						)
					})
				})
			})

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
