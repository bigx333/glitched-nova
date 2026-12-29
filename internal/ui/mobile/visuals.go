package mobile

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

type mobileCachedWidgetSpec struct {
	spec    visual.WidgetSpec
	hasSpec bool
	err     string
	loading bool
}

func (s *Shell) openVisualSheet(st *state.AppState, threadID string, vis state.VisualTurnData) {
	if s == nil {
		return
	}
	s.ensureSignals(st)
	s.closeVisualSheetWebView()

	title := strings.TrimSpace(vis.Title)
	if title == "" {
		title = "Interactive Visual"
	}
	version := vis.Version
	if version <= 0 {
		version = 1
	}
	uiState := ""
	if st != nil && vis.ID != "" {
		if meta, ok := st.LatestVisualMeta(vis.ID); ok {
			if meta.Version > version {
				version = meta.Version
			}
			uiState = meta.UIStateJSON
			if strings.TrimSpace(meta.Title) != "" {
				title = strings.TrimSpace(meta.Title)
			}
		}
	}

	targetURL := ""
	if vis.ID != "" && st != nil && st.VisualRuntime != nil {
		tok, rawURL := st.VisualRuntime.OpenSidePaneView(threadID, vis.ID, version, uiState, "")
		if rawURL != "" {
			targetURL = rawURL
			s.visualSheetWVToken = tok
			s.visualSheetRT = st.VisualRuntime
		}
	}
	if targetURL == "" {
		targetURL = state.NormalizeVisualURL(vis.FileURL)
	}

	s.VisualSheetTitle = title
	s.VisualSheetURL = targetURL
	s.VisualSheetVisualID = vis.ID
	s.VisualSheetVersion = version
	s.VisualSheetThreadID = threadID
	s.VisualSheetOpen = true
	s.visualSheetSig.Set(true)
	s.touch()
}

func (s *Shell) closeVisualSheet() {
	if s == nil {
		return
	}
	s.VisualSheetOpen = false
	if s.visualSheetSig != nil {
		s.visualSheetSig.Set(false)
	}
	s.closeVisualSheetWebView()
	s.touch()
}

func (s *Shell) closeVisualSheetWebView() {
	if s == nil {
		return
	}
	if s.visualSheetWVToken != "" && s.visualSheetRT != nil {
		s.visualSheetRT.ReleaseExternalWebView(s.visualSheetWVToken)
	}
	s.visualSheetWVToken = ""
	s.visualSheetRT = nil
	if s.visualSheetWV != nil && !s.visualSheetWV.IsDestroyed() {
		s.visualSheetWV.Destroy()
	}
	s.visualSheetWV = nil
	s.visualSheetWVURL = ""
}

func (s *Shell) ensureVisualSheetWebView(st *state.AppState) *mygo.WebView {
	if s == nil || st == nil || st.Window() == nil || strings.TrimSpace(s.VisualSheetURL) == "" {
		return nil
	}
	if s.visualSheetWV != nil && !s.visualSheetWV.IsDestroyed() && s.visualSheetWVURL == s.VisualSheetURL {
		return s.visualSheetWV
	}
	if s.visualSheetWV != nil && !s.visualSheetWV.IsDestroyed() {
		s.visualSheetWV.Destroy()
		s.visualSheetWV = nil
	}
	wv, err := st.Window().NewWebView(mygo.WebViewOptions{
		URL:  s.VisualSheetURL,
		Page: mygo.PageOptions{Untrusted: true},
	})
	if err != nil {
		return nil
	}
	s.visualSheetWV = wv
	s.visualSheetWVURL = s.VisualSheetURL
	if tok := visuals.ExtractVisualToken(s.VisualSheetURL); tok != "" && st.VisualRuntime != nil {
		s.visualSheetWVToken = tok
		s.visualSheetRT = st.VisualRuntime
		st.VisualRuntime.BindExternalWebView(tok, visuals.WrapMyGoWebView(wv))
	}
	return wv
}

func renderMobileVisualSheet(st *state.AppState, s *Shell) {
	if s == nil || s.visualSheetSig == nil {
		return
	}
	ui.DialogBase(s.visualSheetSig, func(backdrop, panel ui.Element) {
		backdrop.Style(
			mygostyle.Background(func() mygostyle.Color { return theme.Current().Scrim }),
			mygostyle.Align(mygostyle.Stretch),
			mygostyle.Justify(mygostyle.End),
		)
		panel.Key("mobile-visual-sheet").Style(
			mygostyle.Width(mygostyle.Fill),
			mygostyle.Height(mygostyle.Percent(94)),
			mygostyle.Radius(16, 16, 0, 0),
			mygostyle.Background(func() mygostyle.Color { return theme.Current().Canvas }),
			mygostyle.Overflow(mygostyle.Clip),
		)

		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
			// Sheet top navigation header
			ui.Row().Key("mobile-visual-sheet-bar").Style(
				mygostyle.Width(mygostyle.Fill),
				mygostyle.Height(NavBarHeight),
				mygostyle.Padding(0, ScreenMargin),
				mygostyle.Align(mygostyle.Center),
				mygostyle.Justify(mygostyle.SpaceBetween),
				mygostyle.Gap(8),
				mygostyle.NoShrink(true),
			).Children(func() {
				ui.Dynamic(func() {
					_ = s.track()
					p := theme.Current()
					title := nonEmpty(s.VisualSheetTitle, "Interactive Visual")
					ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(6), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
						Label(RowTitle, title, p.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
						if s.VisualSheetVersion > 1 {
							Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: fmt.Sprintf("v%d", s.VisualSheetVersion)})
						}
					})
				})

				Button("mobile-visual-sheet-close", ButtonSpec{
					Variant:     ButtonGhost,
					Compact:     true,
					Label:       "Close",
					AccessLabel: "Close",
				}).OnClick(func() {
					mygo.Haptics.Selection()
					s.closeVisualSheet()
				})
			})
			theme.Divider()

			// Fullscreen WebView content stage (or headless test fallback)
			ui.Column().Key("mobile-visual-sheet-body").Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
				ui.Dynamic(func() {
					_ = s.track()
					if st == nil || st.VisualRuntime == nil {
						return
					}
					tok := visuals.ExtractTokenFromURL(s.VisualSheetURL)
					if tok == "" {
						return
					}
					visuals.RenderActionConfirmBar("mobile-visual-sheet-confirm", st.VisualRuntime.PendingActionFor(tok), func(act *visuals.PendingBridgeAction) {
						st.VisualRuntime.ConfirmPendingAction(tok, act)
					}, func() {
						st.VisualRuntime.DismissPendingAction(tok)
					})
				})
				ui.Dynamic(func() {
					_ = s.track()
					p := theme.Current()
					if wv := s.ensureVisualSheetWebView(st); wv != nil {
						ui.WebView(wv).Key("mobile-visual-sheet-wv").Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill))
						return
					}
					ui.Column().Style(
						mygostyle.Grow(1),
						mygostyle.Width(mygostyle.Fill),
						mygostyle.Padding(24, ScreenMargin),
						mygostyle.Align(mygostyle.Center),
						mygostyle.Justify(mygostyle.Center),
						mygostyle.Gap(8),
					).Children(func() {
						Label(RowTitle, nonEmpty(s.VisualSheetTitle, "Interactive Visual"), p.Text)
						if s.VisualSheetURL != "" {
							Label(Mono, s.VisualSheetURL, p.TextMuted).Style(mygostyle.MaxLines(2))
						}
					})
				})
			})
		})
	})
}

func mobileVisualActions(st *state.AppState, c *ui.Context) visuals.HostActions {
	if st != nil && st.VisualRuntime != nil {
		act := st.VisualRuntime.Actions
		if act.CopyText == nil && c != nil {
			act.CopyText = c.WriteClipboard
		}
		if act.OpenURL == nil && c != nil {
			act.OpenURL = c.OpenURL
		}
		if act.NotifyToast == nil {
			act.NotifyToast = func(title, body string) {
				st.PushToast(state.ToastInfo, title, body)
			}
		}
		return act
	}
	return visuals.HostActions{
		SendPrompt: func(threadID, prompt string) {
			if st == nil || st.Backend == nil || strings.TrimSpace(prompt) == "" {
				return
			}
			runBackendWithTimeout(st, st.MessageTimeout(threadID, 15*time.Second), func(ctx context.Context) error {
				_, err := st.Backend.SendMessage(ctx, protocol.MessageSendParams{
					ThreadID: threadID,
					Text:     prompt,
					Delivery: "auto",
				})
				return err
			}, func(err error) {
				if err != nil {
					st.PushToast(state.ToastError, "Prompt failed", err.Error())
				} else {
					st.Touch(state.DomainMessages, state.DomainThreads)
				}
			})
		},
		CopyText: func(text string) {
			if c != nil {
				c.WriteClipboard(text)
			}
		},
		OpenURL: func(rawURL string) {
			if c != nil {
				c.OpenURL(rawURL)
			}
		},
		NotifyToast: func(title, body string) {
			if st != nil {
				st.PushToast(state.ToastInfo, title, body)
			}
		},
	}
}

func (s *Shell) mobileWidgetStateFor(st *state.AppState, visKey string, version int, spec visual.WidgetSpec, persistedUIState string) *visuals.WidgetState {
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Widgets != nil {
		return st.VisualRuntime.Widgets.StateFor(visKey, version, spec, persistedUIState)
	}
	if version <= 0 {
		version = 1
	}
	cacheKey := fmt.Sprintf("%s@v%d", visKey, version)
	if s == nil {
		return visuals.NewWidgetState(visKey, version, spec.State, persistedUIState, nil)
	}
	if s.visualWidgetStates == nil {
		s.visualWidgetStates = make(map[string]*visuals.WidgetState)
	}
	if ws, ok := s.visualWidgetStates[cacheKey]; ok {
		ws.ApplyPersistedState(persistedUIState)
		return ws
	}
	ws := visuals.NewWidgetState(visKey, version, spec.State, persistedUIState, nil)
	s.visualWidgetStates[cacheKey] = ws
	return ws
}

func (s *Shell) mobileEnsureWidgetSpec(st *state.AppState, vis state.VisualTurnData, version int) (visual.WidgetSpec, bool, string) {
	if vis.ID == "" {
		return visual.WidgetSpec{}, false, "Widget payload unavailable"
	}
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Fetcher != nil {
		raw, _, errText, ready := st.VisualRuntime.LookupContent(vis.ID, version, "")
		if !ready {
			return visual.WidgetSpec{}, false, ""
		}
		if errText != "" {
			return visual.WidgetSpec{}, false, errText
		}
		spec, err := visual.ValidateWidgetRaw(raw)
		if err != nil {
			return visual.WidgetSpec{}, false, err.Error()
		}
		return spec, true, ""
	}
	if s == nil {
		return visual.WidgetSpec{}, false, "Widget payload unavailable"
	}
	s.ensureSignals(st)
	cacheKey := fmt.Sprintf("%s@v%d", vis.ID, version)
	if s.visualSpecs == nil {
		s.visualSpecs = make(map[string]*mobileCachedWidgetSpec)
	}
	if entry, ok := s.visualSpecs[cacheKey]; ok {
		if entry.loading {
			return visual.WidgetSpec{}, false, ""
		}
		return entry.spec, entry.hasSpec, entry.err
	}
	if st == nil || st.Backend == nil {
		return visual.WidgetSpec{}, false, "Widget payload unavailable"
	}
	entry := &mobileCachedWidgetSpec{loading: true}
	s.visualSpecs[cacheKey] = entry
	id := vis.ID
	ver := version
	var raw []byte
	runBackend(st, func(ctx context.Context) error {
		data, _, err := st.Backend.VisualDownload(ctx, id, ver)
		if err != nil {
			return err
		}
		raw = data
		return nil
	}, func(err error) {
		entry.loading = false
		if err != nil {
			entry.err = err.Error()
		} else {
			spec, valErr := visual.ValidateWidgetRaw(raw)
			if valErr != nil {
				entry.err = valErr.Error()
			} else {
				entry.spec = spec
				entry.hasSpec = true
			}
		}
		s.visualSpecRev.Set(s.visualSpecRev.Peek() + 1)
	})
	return visual.WidgetSpec{}, false, ""
}

type mobileImageFetcher struct {
	backend state.Backend
}

func (f mobileImageFetcher) FetchContent(ctx context.Context, id string, version int, _ string) ([]byte, string, error) {
	if f.backend == nil || id == "" {
		return nil, "", state.ErrBackendUnavailable
	}
	return f.backend.VisualDownload(ctx, id, version)
}

func (mobileImageFetcher) SaveUIState(context.Context, string, string) error {
	return nil
}

func (s *Shell) mobileImageCache(st *state.AppState) *visuals.ImageCache {
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Images != nil {
		return st.VisualRuntime.Images
	}
	if s == nil {
		return nil
	}
	if s.visualImages == nil {
		var be state.Backend
		var onUI func(func())
		if st != nil {
			be = st.Backend
			if st.Window() != nil {
				onUI = st.Dispatch
			}
		}
		s.visualImages = visuals.NewImageCache(mobileImageFetcher{backend: be}, onUI, 16)
	}
	return s.visualImages
}

func renderMobileWidgetVisual(st *state.AppState, s *Shell, p theme.Palette, threadID, key string, vis state.VisualTurnData) {
	c := ui.Current()
	s.ensureSignals(st)

	ui.Column().Key("m-widget-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6)).Children(func() {
		ui.Dynamic(func() {
			if st != nil && st.VisualRuntime != nil {
				if rev := st.VisualRuntime.SourceRev(); rev != nil {
					_ = rev.Get()
				}
			}
			if s != nil && s.visualSpecRev != nil {
				_ = s.visualSpecRev.Get()
			}
			version := vis.Version
			uiState := ""
			metaNewer := false
			curVis := vis
			if st != nil && curVis.ID != "" {
				if meta, ok := st.LatestVisualMeta(curVis.ID); ok {
					uiState = meta.UIStateJSON
					if meta.Version > version {
						version = meta.Version
						metaNewer = true
					}
					if strings.TrimSpace(meta.Title) != "" {
						curVis.Title = strings.TrimSpace(meta.Title)
					}
					if strings.TrimSpace(meta.Description) != "" {
						curVis.Description = strings.TrimSpace(meta.Description)
					}
				}
			}

			var (
				spec    visual.WidgetSpec
				hasSpec bool
				errText string
			)
			if curVis.Widget != nil && !metaNewer {
				spec = *curVis.Widget
				hasSpec = true
			} else {
				spec, hasSpec, errText = s.mobileEnsureWidgetSpec(st, curVis, version)
				if !hasSpec && errText == "" && curVis.Widget != nil {
					spec = *curVis.Widget
					hasSpec = true
				}
			}

			if curVis.Title != "" || version > 1 {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(6)).Children(func() {
					if curVis.Title != "" {
						Label(MetaStrong, curVis.Title, p.Text).Style(mygostyle.SingleLine(true))
					}
					if version > 1 {
						Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: fmt.Sprintf("v%d", version)})
					}
				})
			}
			if curVis.Description != "" {
				Label(Meta, curVis.Description, p.TextMuted)
			}
			if !hasSpec {
				if errText != "" {
					renderMobileVisualError(p, key+"-err", curVis.Title, errText, func() { s.retryWidgetSpec(st, curVis.ID, version) })
					return
				}
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
					theme.Spinner(14, p.Accent)
					Label(Meta, "Loading visual…", p.TextMuted)
				})
				return
			}
			visKey := nonEmpty(curVis.ID, key)
			ws := s.mobileWidgetStateFor(st, visKey, version, spec, uiState)
			visuals.RenderWidget("m-wbody-"+key, spec, ws, p, threadID, mobileVisualActions(st, c))
		})
	})
}

func renderMobileImageVisualGroup(st *state.AppState, s *Shell, p theme.Palette, key string, list []state.VisualTurnData) {
	items := make([]visuals.ImageItem, 0, len(list))
	for idx, vis := range list {
		if st != nil && vis.ID != "" {
			if meta, ok := st.LatestVisualMeta(vis.ID); ok {
				if meta.Version > vis.Version {
					vis.Version = meta.Version
				}
				if strings.TrimSpace(meta.Title) != "" {
					vis.Title = strings.TrimSpace(meta.Title)
				}
				if strings.TrimSpace(meta.Description) != "" {
					vis.Description = strings.TrimSpace(meta.Description)
				}
				if meta.Width > 0 {
					vis.Width = meta.Width
				}
				if meta.Height > 0 {
					vis.Height = meta.Height
				}
			}
		}
		items = append(items, visuals.ImageItem{
			ID:          nonEmpty(vis.ID, fmt.Sprintf("%s-%d", key, idx)),
			Version:     vis.Version,
			Title:       vis.Title,
			Description: vis.Description,
			Width:       vis.Width,
			Height:      vis.Height,
			ContentType: vis.ContentType,
		})
	}
	cache := s.mobileImageCache(st)
	var onLightbox func(int)
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Lightbox != nil {
		lb := st.VisualRuntime.Lightbox
		itemsCopy := append([]visuals.ImageItem(nil), items...)
		onLightbox = func(idx int) {
			lb.OpenImages(itemsCopy, idx)
		}
	}
	visuals.RenderImageGroup("m-img-"+key, items, cache, p, onLightbox)
}

// retryWidgetSpec asks again for a widget that couldn't be loaded.
func (s *Shell) retryWidgetSpec(st *state.AppState, id string, version int) {
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Fetcher != nil {
		st.VisualRuntime.RetryContent(id, version)
		return
	}
	delete(s.visualSpecs, fmt.Sprintf("%s@v%d", id, version))
	s.visualSpecRev.Set(s.visualSpecRev.Peek() + 1)
}

func renderMobileVisualError(p theme.Palette, key, title, errText string, onRetry func()) {
	maxLines := 2
	if onRetry != nil {
		maxLines = 4
	}
	ui.Row().Key("m-viserr-"+key).Style(
		mygostyle.Width(mygostyle.Fill),
		mygostyle.Align(mygostyle.Center),
		mygostyle.Gap(8),
		mygostyle.Padding(8, 12),
		mygostyle.Radius(RadiusChip),
		mygostyle.Background(p.Hover),
	).Children(func() {
		theme.Icon("exclamationmark.triangle", 13, p.TextMuted).Style(mygostyle.NoShrink(true))
		Label(Meta, nonEmpty(title, "Visual")+" · "+nonEmpty(errText, "Failed to render"), p.TextMuted).Style(mygostyle.MaxLines(maxLines), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
		if onRetry != nil {
			Button("m-viserr-retry-"+key, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Try again"}).OnClick(onRetry)
		}
	})
}

func hydrateMobileThreadVisuals(st *state.AppState, threadID string) {
	if st == nil || st.Backend == nil || strings.TrimSpace(threadID) == "" || state.IsPendingLaunchID(threadID) {
		return
	}
	var list []protocol.VisualArtifact
	runBackend(st, func(ctx context.Context) error {
		vCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		res, err := st.Backend.VisualList(vCtx, protocol.VisualListParams{ThreadID: threadID})
		if err != nil || res == nil {
			return err
		}
		list = res.Visuals
		return nil
	}, func(err error) {
		if err == nil && len(list) > 0 {
			st.ApplyVisualArtifacts(threadID, list)
		}
	})
}

func mobileVisualSuppressed(st *state.AppState, items []protocol.TurnItem, idx int, vis state.VisualTurnData) bool {
	if !vis.Failed || vis.ToolKey == "" {
		return false
	}
	cur := items[idx]
	for j := idx + 1; j < len(items); j++ {
		next := items[j]
		if cur.RunID != "" {
			if next.RunID != cur.RunID {
				continue
			}
		} else {
			if next.RunID != "" {
				break
			}
			if state.IsVisualPreviewTool(next.ToolName) {
				continue
			}
		}
		liveOut := ""
		if st != nil {
			liveOut = st.CommandOutputs[next.ID]
		}
		nextVis, ok := state.ParseVisualTurnItem(next, liveOut)
		if !ok || nextVis.ToolKey != vis.ToolKey {
			if cur.RunID == "" {
				break
			}
			continue
		}
		running := next.Phase == protocol.TurnPhaseForming || next.Phase == protocol.TurnPhaseRunning
		if !running && !nextVis.Failed {
			return true
		}
	}
	return false
}
