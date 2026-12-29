package thread

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

const visualTimelineMaxWidth float32 = 880

type cachedWidgetSpec struct {
	spec    visual.WidgetSpec
	hasSpec bool
	err     string
	loading bool
}

// analyzeVisualTurnItems parses each TurnItem in allItems once, returning the
// parsed visual payloads (keyed by turnItemSuppressKey) and the set of failed
// display visual calls superseded by a later successful call to the same
// canonical display tool within the same RunID.
func analyzeVisualTurnItems(st *state.AppState, allItems []protocol.TurnItem) (map[string]state.VisualTurnData, map[string]bool) {
	type parsedInfo struct {
		key     string
		vis     state.VisualTurnData
		isVis   bool
		running bool
		success bool
	}
	parsed := make([]parsedInfo, len(allItems))
	var parsedByKey map[string]state.VisualTurnData
	for i, it := range allItems {
		liveOut := ""
		if st != nil {
			liveOut = st.CommandOutputs[it.ID]
		}
		vis, ok := state.ParseVisualTurnItem(it, liveOut)
		if !ok {
			continue
		}
		key := turnItemSuppressKey(it)
		if parsedByKey == nil {
			parsedByKey = make(map[string]state.VisualTurnData)
		}
		parsedByKey[key] = vis
		running := it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning
		parsed[i] = parsedInfo{
			key:     key,
			vis:     vis,
			isVis:   true,
			running: running,
			success: !running && !vis.Failed,
		}
	}

	var suppressed map[string]bool
	if len(parsedByKey) > 0 {
		for i, it := range allItems {
			info := parsed[i]
			if !info.isVis || !info.vis.Failed || it.RunID == "" || info.vis.ToolKey == "" {
				continue
			}
			for j := i + 1; j < len(allItems); j++ {
				later := parsed[j]
				if later.isVis && later.success && allItems[j].RunID == it.RunID && later.vis.ToolKey == info.vis.ToolKey {
					if suppressed == nil {
						suppressed = make(map[string]bool)
					}
					suppressed[info.key] = true
					break
				}
			}
		}
	}
	return parsedByKey, suppressed
}

func turnItemSuppressKey(it protocol.TurnItem) string {
	if it.ID != "" {
		return "id:" + it.ID
	}
	return fmt.Sprintf("noid:%s|%s|%d|%s|%s", it.RunID, it.ToolName, it.CreatedAt.UnixNano(), it.Error, it.Title)
}

// isGroupRetrySuppressed checks adjacent retry suppression for items whose RunID
// is empty: a failed display tool call is suppressed if a later adjacent call
// (allowing only retries of the same tool or html_preview in between) succeeds.
func isGroupRetrySuppressed(parsedByKey map[string]state.VisualTurnData, group []protocol.TurnItem, idx int, vis state.VisualTurnData) bool {
	if !vis.Failed || vis.ToolKey == "" {
		return false
	}
	if group[idx].RunID != "" {
		return false
	}
	for j := idx + 1; j < len(group); j++ {
		next := group[j]
		if next.RunID != "" {
			break
		}
		if state.IsVisualPreviewTool(next.ToolName) {
			continue
		}
		nextVis, ok := parsedByKey[turnItemSuppressKey(next)]
		if !ok || nextVis.ToolKey != vis.ToolKey {
			break
		}
		running := next.Phase == protocol.TurnPhaseForming || next.Phase == protocol.TurnPhaseRunning
		if !running && !nextVis.Failed {
			return true
		}
	}
	return false
}

// dedupeVisualEntries keeps only the latest rendered version for any show_visual
// or html_render visual with a non-empty ID so in-place refinements (v1 -> v2)
// never leave duplicate timeline entries behind.
func dedupeVisualEntries(entries []timelineEntry) []timelineEntry {
	lastIdx := make(map[string]int)
	for i, e := range entries {
		if e.Kind != entryVisual || e.Visual.ID == "" {
			continue
		}
		if e.Visual.VisualKind != visual.KindWidget && e.Visual.VisualKind != visual.KindHTML {
			continue
		}
		dedupeKey := string(e.Visual.VisualKind) + ":" + e.Visual.ID
		lastIdx[dedupeKey] = i
	}
	if len(lastIdx) == 0 {
		return entries
	}
	out := make([]timelineEntry, 0, len(entries))
	for i, e := range entries {
		if e.Kind == entryVisual && e.Visual.ID != "" && (e.Visual.VisualKind == visual.KindWidget || e.Visual.VisualKind == visual.KindHTML) {
			dedupeKey := string(e.Visual.VisualKind) + ":" + e.Visual.ID
			if lastIdx[dedupeKey] != i {
				continue
			}
			e.Key = "visual-id-" + e.Visual.ID
		}
		out = append(out, e)
	}
	return out
}

func resolveVisualActions(st *state.AppState, c *ui.Context) visuals.HostActions {
	if st != nil && st.VisualRuntime != nil {
		act := st.VisualRuntime.Actions
		if act.OpenSidePane == nil {
			act.OpenSidePane = func(threadID, visualID, title, rawURL string) {
				st.OpenVisualSidePane(threadID, visualID, rawURL, title)
			}
		}
		if act.OpenFile == nil {
			act.OpenFile = func(threadID, path string, line int) {
				panes.OpenFileFromChat(st, threadID, path, line)
			}
		}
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
			runBackendWithTimeout(st, st.MessageTimeout(threadID, 20*time.Second), func(ctx context.Context) error {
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
		OpenFile: func(threadID, path string, line int) {
			if st != nil {
				panes.OpenFileFromChat(st, threadID, path, line)
			}
		},
		OpenURL: func(rawURL string) {
			if c != nil {
				c.OpenURL(rawURL)
			}
		},
		CopyText: func(text string) {
			if c != nil {
				c.WriteClipboard(text)
			}
		},
		OpenSidePane: func(threadID, visualID, title, rawURL string) {
			if st != nil {
				st.OpenVisualSidePane(threadID, visualID, rawURL, title)
			}
		},
		NotifyToast: func(title, body string) {
			if st != nil {
				st.PushToast(state.ToastInfo, title, body)
			}
		},
	}
}

func mergeVisualMeta(st *state.AppState, vis state.VisualTurnData) (merged state.VisualTurnData, uiState string, metaNewer bool) {
	merged = vis
	if st == nil || vis.ID == "" {
		return merged, "", false
	}
	meta, ok := st.LatestVisualMeta(vis.ID)
	if !ok {
		return merged, "", false
	}
	uiState = meta.UIStateJSON
	if meta.Version > merged.Version {
		merged.Version = meta.Version
		metaNewer = true
	}
	if strings.TrimSpace(meta.Title) != "" {
		merged.Title = strings.TrimSpace(meta.Title)
	}
	if strings.TrimSpace(meta.Description) != "" {
		merged.Description = strings.TrimSpace(meta.Description)
	}
	if meta.Height > 0 {
		merged.Height = meta.Height
	}
	if meta.Width > 0 {
		merged.Width = meta.Width
	}
	if meta.FileURL != "" && (merged.FileURL == "" || metaNewer) {
		merged.FileURL = state.NormalizeVisualURL(meta.FileURL)
	}
	if meta.APIURL != "" {
		merged.APIURL = meta.APIURL
	}
	if meta.ContentType != "" {
		merged.ContentType = meta.ContentType
	}
	return merged, uiState, metaNewer
}

func visualFallbackPath(vis state.VisualTurnData) string {
	if p := strings.TrimSpace(vis.ArtifactPath); p != "" {
		return p
	}
	raw := strings.TrimSpace(vis.FileURL)
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && strings.EqualFold(u.Scheme, "file") {
		return filepath.FromSlash(u.Path)
	}
	if filepath.IsAbs(raw) {
		return raw
	}
	return ""
}

func (ts *chatViewState) visualChromeFor(st *state.AppState, key string) *visuals.ChromeState {
	if st != nil && st.VisualRuntime != nil {
		return st.VisualRuntime.ChromeStateFor(key)
	}
	if ts == nil {
		return visuals.NewChromeState()
	}
	if ts.VisualChrome == nil {
		ts.VisualChrome = make(map[string]*visuals.ChromeState)
	}
	if cs, ok := ts.VisualChrome[key]; ok {
		return cs
	}
	cs := visuals.NewChromeState()
	ts.VisualChrome[key] = cs
	return cs
}

func (ts *chatViewState) widgetStateFor(st *state.AppState, visKey string, version int, spec visual.WidgetSpec, persistedUIState string) *visuals.WidgetState {
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Widgets != nil {
		return st.VisualRuntime.Widgets.StateFor(visKey, version, spec, persistedUIState)
	}
	if version <= 0 {
		version = 1
	}
	cacheKey := fmt.Sprintf("%s@v%d", visKey, version)
	if ts == nil {
		return visuals.NewWidgetState(visKey, version, spec.State, persistedUIState, nil)
	}
	if ts.VisualWidgetStates == nil {
		ts.VisualWidgetStates = make(map[string]*visuals.WidgetState)
	}
	if ws, ok := ts.VisualWidgetStates[cacheKey]; ok {
		ws.ApplyPersistedState(persistedUIState)
		return ws
	}
	ws := visuals.NewWidgetState(visKey, version, spec.State, persistedUIState, nil)
	ts.VisualWidgetStates[cacheKey] = ws
	return ws
}

func (ts *chatViewState) ensureWidgetSpec(st *state.AppState, vis state.VisualTurnData, version int) (visual.WidgetSpec, bool, string) {
	if vis.ID == "" {
		return visual.WidgetSpec{}, false, "Widget payload unavailable"
	}
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Fetcher != nil {
		if rev := st.VisualRuntime.SourceRev(); rev != nil {
			_ = rev.Get()
		}
		raw, _, errText, ready := st.VisualRuntime.LookupContent(vis.ID, version, visualFallbackPath(vis))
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

	if ts == nil {
		return visual.WidgetSpec{}, false, "Widget payload unavailable"
	}
	_ = ts.VisualSpecRev.Get()
	cacheKey := fmt.Sprintf("%s@v%d", vis.ID, version)
	if ts.VisualSpecs == nil {
		ts.VisualSpecs = make(map[string]*cachedWidgetSpec)
	}
	if entry, ok := ts.VisualSpecs[cacheKey]; ok {
		if entry.loading {
			return visual.WidgetSpec{}, false, ""
		}
		return entry.spec, entry.hasSpec, entry.err
	}
	if st == nil || st.Backend == nil {
		return visual.WidgetSpec{}, false, "Widget payload unavailable"
	}
	entry := &cachedWidgetSpec{loading: true}
	ts.VisualSpecs[cacheKey] = entry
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
		ts.VisualSpecRev.Set(ts.VisualSpecRev.Peek() + 1)
	})
	return visual.WidgetSpec{}, false, ""
}

// retryWidgetSpec asks again for a widget that couldn't be loaded.
func (ts *chatViewState) retryWidgetSpec(st *state.AppState, id string, version int) {
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Fetcher != nil {
		st.VisualRuntime.RetryContent(id, version)
		return
	}
	delete(ts.VisualSpecs, fmt.Sprintf("%s@v%d", id, version))
	ts.VisualSpecRev.Set(ts.VisualSpecRev.Peek() + 1)
}

type localFallbackImageFetcher struct {
	backend state.Backend
}

func (f localFallbackImageFetcher) FetchContent(ctx context.Context, id string, version int, fallbackPath string) ([]byte, string, error) {
	if f.backend != nil && id != "" {
		if data, ct, err := f.backend.VisualDownload(ctx, id, version); err == nil {
			return data, ct, nil
		}
	}
	if fallbackPath != "" {
		data, err := os.ReadFile(fallbackPath)
		if err != nil {
			return nil, "", err
		}
		meta, err := visual.ValidateImageBytes(data)
		if err != nil {
			return nil, "", err
		}
		return data, meta.MIMEType, nil
	}
	return nil, "", os.ErrNotExist
}

func (localFallbackImageFetcher) SaveUIState(context.Context, string, string) error {
	return nil
}

func (ts *chatViewState) imageCacheFor(st *state.AppState) *visuals.ImageCache {
	if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Images != nil {
		return st.VisualRuntime.Images
	}
	if ts == nil {
		return nil
	}
	if ts.VisualImages == nil {
		var be state.Backend
		if st != nil {
			be = st.Backend
		}
		var onUI func(func())
		if st != nil && st.Window() != nil {
			onUI = st.Dispatch
		}
		ts.VisualImages = visuals.NewImageCache(localFallbackImageFetcher{backend: be}, onUI, 16)
	}
	return ts.VisualImages
}

// renderVisualEntry renders a native show_visual widget or an inline html_render visual.
func renderVisualEntry(
	st *state.AppState,
	ts *chatViewState,
	threadID string,
	entry timelineEntry,
) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}

	ui.Column().Key(entry.Key).Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
		ui.Dynamic(func() {
			p := pFn()
			liveOut := ""
			if st != nil {
				st.Track(state.DomainData)
				st.TrackThreadMessages(threadID)
				if len(entry.Items) > 0 {
					liveOut = st.CommandOutputs[entry.Items[0].ID]
				}
			}
			vis := entry.Visual
			if len(entry.Items) > 0 {
				if reparsed, ok := state.ParseVisualTurnItem(entry.Items[0], liveOut); ok {
					vis = reparsed
				}
			}
			vis, persistedUIState, metaNewer := mergeVisualMeta(st, vis)
			actions := resolveVisualActions(st, c)

			switch vis.VisualKind {
			case visual.KindWidget:
				renderWidgetVisual(st, ts, threadID, entry.Key, vis, persistedUIState, metaNewer, p, actions)
			case visual.KindHTML:
				renderHTMLVisual(st, ts, threadID, entry.Key, entry.Items, vis, persistedUIState, p, actions)
			}
		})
	})
}

func renderWidgetVisual(
	st *state.AppState,
	ts *chatViewState,
	threadID, entryKey string,
	vis state.VisualTurnData,
	persistedUIState string,
	metaNewer bool,
	p theme.Palette,
	actions visuals.HostActions,
) {
	var (
		spec    visual.WidgetSpec
		hasSpec bool
		errText string
	)
	if vis.Widget != nil && !metaNewer {
		spec = *vis.Widget
		hasSpec = true
	} else {
		spec, hasSpec, errText = ts.ensureWidgetSpec(st, vis, vis.Version)
		if !hasSpec && errText == "" && vis.Widget != nil {
			spec = *vis.Widget
			hasSpec = true
		}
	}

	if !hasSpec {
		if errText != "" {
			renderVisualErrorRow(st, entryKey+"-load-err", state.VisualTurnData{
				Title:     vis.Title,
				ErrorText: errText,
				Failed:    true,
			}, func() { ts.retryWidgetSpec(st, vis.ID, vis.Version) })
			return
		}
		ui.Row().Key(entryKey+"-loading").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Padding(theme.Space8, 0)).Children(func() {
			theme.Spinner(14, p.Accent)
			theme.Small.Apply(ui.Text("Loading visual…")).Style(mygostyle.TextColor(p.TextMuted))
		})
		return
	}

	visKey := vis.ID
	if visKey == "" {
		visKey = entryKey
	}
	ws := ts.widgetStateFor(st, visKey, vis.Version, spec, persistedUIState)
	cs := ts.visualChromeFor(st, entryKey)

	sourceJSON := ""
	if pretty, err := json.MarshalIndent(spec, "", "  "); err == nil {
		sourceJSON = string(pretty)
	}

	var onExpand func()
	if st != nil && st.VisualRuntime != nil {
		rt := st.VisualRuntime
		specCopy := spec
		titleCopy := vis.Title
		descCopy := vis.Description
		onExpand = func() {
			rt.OpenWidgetLightbox(threadID, titleCopy, descCopy, specCopy, ws)
		}
	}

	chromeSpec := visuals.VisualChromeSpec{
		VisualID:    vis.ID,
		ThreadID:    threadID,
		Kind:        visual.KindWidget,
		Version:     vis.Version,
		Title:       vis.Title,
		Description: vis.Description,
		SourceText:  sourceJSON,
		CanSource:   sourceJSON != "",
		CanExpand:   onExpand != nil,
	}
	visuals.RenderVisualChrome(entryKey+"-chrome", chromeSpec, cs, actions, onExpand, func() {
		visuals.RenderWidget(entryKey+"-widget", spec, ws, p, threadID, actions)
	})
}

func renderHTMLVisual(
	st *state.AppState,
	ts *chatViewState,
	threadID, entryKey string,
	items []protocol.TurnItem,
	vis state.VisualTurnData,
	persistedUIState string,
	p theme.Palette,
	actions visuals.HostActions,
) {
	rt := (*visuals.Runtime)(nil)
	if st != nil {
		rt = st.VisualRuntime
	}

	if rt != nil && rt.HasLiveWebViews() {
		visID := vis.ID
		if visID == "" && len(items) > 0 && items[0].ID != "" {
			visID = items[0].ID
		}
		if visID == "" {
			visID = entryKey
		}
		fallbackPath := visualFallbackPath(vis)
		if fallbackPath != "" {
			rt.Pool.SetFallbackPath(visID, fallbackPath)
		}

		liveEntry := rt.Pool.Acquire(threadID, visID, vis.Version, vis.Height, persistedUIState, true)
		cs := rt.ChromeStateFor(entryKey)

		sourceText := ""
		if cs.ShowSource.Get() {
			if rev := rt.SourceRev(); rev != nil {
				_ = rev.Get()
			}
			raw, _, errText, ready := rt.LookupContent(visID, vis.Version, fallbackPath)
			switch {
			case !ready:
				sourceText = "Loading HTML source…"
			case errText != "":
				sourceText = "Unable to load source: " + errText
			default:
				sourceText = string(raw)
			}
		}

		titleCopy := vis.Title
		descCopy := vis.Description
		versionCopy := vis.Version
		uiStateCopy := persistedUIState
		onExpand := func() {
			rt.OpenHTMLLightbox(threadID, visID, versionCopy, titleCopy, descCopy, uiStateCopy, fallbackPath)
		}

		chromeSpec := visuals.VisualChromeSpec{
			VisualID:    visID,
			ThreadID:    threadID,
			Kind:        visual.KindHTML,
			Version:     vis.Version,
			Title:       vis.Title,
			Description: vis.Description,
			SourceText:  sourceText,
			PopoutURL:   vis.FileURL,
			CanPopout:   true,
			CanSource:   rt.Fetcher != nil,
			CanExpand:   true,
		}
		visuals.RenderVisualChrome(entryKey+"-chrome", chromeSpec, cs, actions, onExpand, func() {
			visuals.RenderHTMLBody(entryKey+"-html", liveEntry, rt.Pool)
		})
		return
	}

	// Headless / no-window fallback: clean frameless card with Open Visual action
	// preserving deterministic behavior in ui.NewTester tests.
	hasTarget := strings.TrimSpace(vis.FileURL) != "" || strings.TrimSpace(vis.ID) != ""
	card := theme.CardSurface(ui.Row().Key(entryKey+"-card"), theme.Palette{}).
		Style(
			mygostyle.Width(mygostyle.Fill),
			mygostyle.Padding(theme.Space12),
			mygostyle.Align(mygostyle.Center),
			mygostyle.Justify(mygostyle.SpaceBetween),
			mygostyle.Gap(theme.Space12),
		)
	card.Children(func() {
		ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space12), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
			ui.Row().
				Style(
					mygostyle.Width(theme.SizeLarge.Height()),
					mygostyle.Height(theme.SizeLarge.Height()),
					mygostyle.Align(mygostyle.Center),
					mygostyle.Justify(mygostyle.Center),
					mygostyle.Radius(theme.RowRadius),
					mygostyle.Background(p.AccentSoft),
					mygostyle.NoShrink(true),
				).
				Children(func() {
					theme.Icon("sparkles", theme.IconRow, p.AccentInk)
				})

			ui.Column().Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
					theme.Label(theme.BodyStrong, vis.Title, p.Text).Style(mygostyle.SingleLine(true))
					theme.TonalChip(theme.ToneAccent, "Interactive Visual")
					if vis.Version > 1 {
						theme.NeutralChip(fmt.Sprintf("v%d", vis.Version))
					}
				})
				if vis.Description != "" {
					theme.Label(theme.Small, vis.Description, p.TextSecondary)
				}
				if path := visualFallbackPath(vis); vis.ID == "" && path != "" {
					// The agent chose the file and the title, so say which file it is.
					theme.Label(theme.Small, path, p.TextSecondary)
				}
			})
		})

		b := theme.Button(entryKey+"-open-visual", theme.ButtonSpec{
			Variant:  theme.ButtonPrimary,
			Icon:     "sparkles",
			Label:    "Open Visual",
			Disabled: !hasTarget,
		})
		if !hasTarget {
			b.Style(ui.LiveOpacity(0.45))
		} else {
			b.OnClick(func() {
				if st == nil {
					return
				}
				if strings.TrimSpace(vis.FileURL) != "" && (vis.ID == "" || st.VisualRuntime == nil) {
					st.OpenVisualArtifact(threadID, vis.FileURL, vis.Title)
				} else {
					st.OpenVisualSidePane(threadID, vis.ID, vis.FileURL, vis.Title)
				}
			})
		}
	})
}

// renderImageGalleryEntry renders one or more consecutive show_image visuals
// using visuals.RenderImageGroup and opens the fullscreen lightbox on click.
func renderImageGalleryEntry(
	st *state.AppState,
	ts *chatViewState,
	entry timelineEntry,
) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}

	ui.Column().Key(entry.Key).Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
		ui.Dynamic(func() {
			p := pFn()
			if st != nil {
				st.Track(state.DomainData)
			}
			items := make([]visuals.ImageItem, 0, len(entry.Visuals))
			for idx, rawVis := range entry.Visuals {
				vis, _, _ := mergeVisualMeta(st, rawVis)
				id := vis.ID
				if id == "" && idx < len(entry.Items) && entry.Items[idx].ID != "" {
					id = entry.Items[idx].ID
				}
				if id == "" {
					id = fmt.Sprintf("%s-%d", entry.Key, idx)
				}
				items = append(items, visuals.ImageItem{
					ID:           id,
					Version:      vis.Version,
					Title:        vis.Title,
					Description:  vis.Description,
					Width:        vis.Width,
					Height:       vis.Height,
					ContentType:  vis.ContentType,
					FallbackPath: visualFallbackPath(vis),
				})
			}
			cache := ts.imageCacheFor(st)
			var onLightbox func(int)
			if st != nil && st.VisualRuntime != nil && st.VisualRuntime.Lightbox != nil {
				lb := st.VisualRuntime.Lightbox
				itemsCopy := append([]visuals.ImageItem(nil), items...)
				onLightbox = func(idx int) {
					lb.OpenImages(itemsCopy, idx)
				}
			}
			visuals.RenderImageGroup(entry.Key+"-group", items, cache, p, onLightbox)
		})
	})
}

// renderVisualErrorRow displays a quiet single-line muted row when a display
// visual tool failed and no later retry in the run succeeded. With onRetry it
// is about a visual that couldn't be loaded: its text wraps, to say what to do.
func renderVisualErrorRow(st *state.AppState, key string, vis state.VisualTurnData, onRetry func()) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	p := ui.Untrack(pFn)

	title := strings.TrimSpace(vis.Title)
	if title == "" {
		title = "Visual"
	}
	errText := strings.TrimSpace(vis.ErrorText)
	if errText == "" {
		errText = "Failed to render visual"
	}

	ui.Row().Key(key).Style(
		mygostyle.Width(mygostyle.Fill),
		mygostyle.Align(mygostyle.Center),
		mygostyle.Justify(mygostyle.SpaceBetween),
		mygostyle.Gap(theme.Space8),
		mygostyle.Padding(theme.Space4, theme.Space8),
		mygostyle.Radius(theme.ControlRadius),
		mygostyle.Background(func() mygostyle.Color { return pFn().Hover }),
	).Children(func() {
		ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
			theme.Icon("exclamationmark.triangle", 12, p.TextMuted).Style(mygostyle.NoShrink(true))
			theme.SmallStrong.Apply(ui.Text(title)).Style(
				mygostyle.TextColor(func() mygostyle.Color { return pFn().TextMuted }),
				mygostyle.SingleLine(true),
				mygostyle.NoShrink(true),
			)
			theme.Small.Apply(ui.Text("· "+errText)).Style(
				mygostyle.TextColor(func() mygostyle.Color { return pFn().TextFaint }),
				mygostyle.SingleLine(onRetry == nil),
				mygostyle.Grow(1),
				mygostyle.MinWidth(0),
			)
		})
		if onRetry != nil {
			theme.Button(key+"-retry", theme.ButtonSpec{
				Variant: theme.ButtonGhost,
				Size:    theme.SizeCompact,
				Label:   "Try again",
			}).OnClick(onRetry)
		}
		theme.Button(key+"-copy-err", theme.ButtonSpec{
			Variant: theme.ButtonGhost,
			Size:    theme.SizeCompact,
			Icon:    "doc.on.doc",
			Tooltip: "Copy error",
		}).Label("Copy error").OnClick(func() {
			if c != nil {
				c.WriteClipboard(errText)
			}
			if st != nil {
				st.PushToast(state.ToastInfo, "Copied", "Visual error copied to clipboard")
			}
		})
	})
}

func hydrateThreadVisualsAsync(st *state.AppState, threadID string) {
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
