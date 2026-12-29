package visuals

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

const (
	defaultMaxSourceCacheEntries = 24
	sourceFetchTimeout           = 10 * time.Second
	// lightboxImagesKept is how many images on each side of the shown one stay
	// loaded, so that going back and forth doesn't load them again.
	lightboxImagesKept = 2
)

// RuntimeConfig configures a cohesive visuals.Runtime facade shared by
// cmd/nova, thread, panes, and mobile.
type RuntimeConfig struct {
	Fetcher        ArtifactFetcher
	Actions        HostActions
	InitialPalette theme.Palette
	Factory        WebViewFactory
	OnUI           func(func())
	MaxLive        int
	MaxImages      int
}

type cachedSource struct {
	data        []byte
	contentType string
	err         string
	failedAt    time.Time
}

// visualRetryAfter is how long a visual that couldn't be loaded is left alone
// before it is asked for again as it comes into view.
var visualRetryAfter = 5 * time.Second

type lightboxWidgetTarget struct {
	threadID string
	spec     visual.WidgetSpec
	state    *WidgetState
}

type tokenPendingSlot struct {
	sig     *ui.Signal[*PendingBridgeAction]
	current *PendingBridgeAction
}

// Runtime coordinates Nova's generative UI runtime across inline timeline
// widgets, pooled inline HTML WebViews, side-pane previews, offscreen
// html_preview captures, image galleries, and the fullscreen lightbox.
type Runtime struct {
	Protocol    *ProtocolHandler
	Pool        *Pool
	PreviewHost *PreviewHost
	Widgets     *WidgetController
	Images      *ImageCache
	Lightbox    *LightboxState
	Actions     HostActions
	Fetcher     ArtifactFetcher

	mu           sync.Mutex
	factory      WebViewFactory
	onUI         func(func())
	palette      theme.Palette
	closed       bool
	chromeStates map[string]*ChromeState
	externalWVs  map[string]WebViewHandle
	tokenPending map[string]*tokenPendingSlot

	sourceLRU     *lruCache[cachedSource]
	sourceLoading map[string]bool
	sourceRev     *ui.Signal[uint64]
	bgCtx         context.Context
	bgCancel      context.CancelFunc
	bgWG          sync.WaitGroup

	lbMu        sync.Mutex
	lbWidget    *lightboxWidgetTarget
	lbHTMLWV    WebViewHandle
	lbHTMLToken string
	lbHTMLURL   string
	lbRev       *ui.Signal[uint64]
	lbLoaded    []ImageItem // what OpenImages last opened; UI thread only
}

// NewRuntime constructs a Runtime with its protocol handler, WebView pool,
// offscreen preview host, widget state controller, image cache, and lightbox.
// Register Protocol with protocol.Handle(Scheme, rt.Protocol) (github.com/egoist/mygo/protocol) before
// creating windows, then call AttachWindow(win) once the window exists.
func NewRuntime(cfg RuntimeConfig) *Runtime {
	initialPal := cfg.InitialPalette
	if initialPal == (theme.Palette{}) {
		initialPal = theme.DarkPalette(s.Color{})
	}
	tokens := ThemeTokensFromPalette(initialPal)
	proto := NewProtocolHandler(cfg.Fetcher, tokens, nil)
	pool := NewPool(PoolConfig{
		Protocol: proto,
		Fetcher:  cfg.Fetcher,
		Factory:  cfg.Factory,
		Actions:  cfg.Actions,
		OnUI:     cfg.OnUI,
		MaxLive:  cfg.MaxLive,
	})
	previewHost := NewPreviewHost(PreviewHostConfig{
		Protocol: proto,
		Factory:  cfg.Factory,
		OnUI:     cfg.OnUI,
	})
	widgets := NewWidgetController(cfg.Fetcher, 0)
	images := NewImageCache(cfg.Fetcher, cfg.OnUI, cfg.MaxImages)
	lightbox := NewLightboxState()
	bgCtx, bgCancel := context.WithCancel(context.Background())

	rt := &Runtime{
		Protocol:      proto,
		Pool:          pool,
		PreviewHost:   previewHost,
		Widgets:       widgets,
		Images:        images,
		Lightbox:      lightbox,
		Actions:       cfg.Actions,
		Fetcher:       cfg.Fetcher,
		factory:       cfg.Factory,
		onUI:          cfg.OnUI,
		palette:       initialPal,
		chromeStates:  make(map[string]*ChromeState),
		externalWVs:   make(map[string]WebViewHandle),
		tokenPending:  make(map[string]*tokenPendingSlot),
		sourceLRU:     newLRUCache[cachedSource](defaultMaxSourceCacheEntries),
		sourceLoading: make(map[string]bool),
		sourceRev:     ui.NewSignal(uint64(0)),
		bgCtx:         bgCtx,
		bgCancel:      bgCancel,
		lbRev:         ui.NewSignal(uint64(0)),
	}
	proto.SetBridgeHandler(rt.handleBridgeEvent)
	return rt
}

func (rt *Runtime) handleBridgeEvent(ev BridgeEvent) {
	if rt == nil {
		return
	}
	switch ev.Type {
	case "send_prompt", "open_link", "open_file", "copy":
		if ev.Token != "" && (rt.Pool == nil || !rt.Pool.MatchesToken(ev.VisualID, ev.Token)) {
			if pending := pendingActionFromBridgeEvent(ev); pending != nil {
				rt.setPendingTokenAction(ev.Token, pending)
			}
			return
		}
		if rt.Pool != nil {
			rt.Pool.HandleBridgeEvent(ev)
		}
	default:
		if rt.Pool != nil {
			rt.Pool.HandleBridgeEvent(ev)
		}
	}
}

// PendingActionFor returns the reactive pending-action signal bound to a
// non-inline HTML surface capability token (side pane, lightbox, or mobile sheet).
func (rt *Runtime) PendingActionFor(token string) *ui.Signal[*PendingBridgeAction] {
	if rt == nil || token == "" {
		return nil
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if slot, ok := rt.tokenPending[token]; ok {
		return slot.sig
	}
	slot := &tokenPendingSlot{
		sig: ui.NewSignal[*PendingBridgeAction](nil),
	}
	rt.tokenPending[token] = slot
	return slot.sig
}

func (rt *Runtime) setPendingTokenAction(token string, pending *PendingBridgeAction) {
	if rt == nil || token == "" {
		return
	}
	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	slot, ok := rt.tokenPending[token]
	if !ok {
		slot = &tokenPendingSlot{
			sig: ui.NewSignal[*PendingBridgeAction](nil),
		}
		rt.tokenPending[token] = slot
	}
	slot.current = pending
	onUI := rt.onUI
	rt.mu.Unlock()

	dispatchUI(onUI, func() {
		rt.mu.Lock()
		cur := slot.current
		rt.mu.Unlock()
		slot.sig.Set(cur)
	})
}

// ConfirmPendingAction executes and clears the pending bridge action queued for
// token only if expected still matches the currently pending action.
func (rt *Runtime) ConfirmPendingAction(token string, expected *PendingBridgeAction) {
	if rt == nil || token == "" || expected == nil {
		return
	}
	rt.mu.Lock()
	slot := rt.tokenPending[token]
	if slot == nil {
		rt.mu.Unlock()
		return
	}
	pending := slot.current
	onUI := rt.onUI
	actions := rt.Actions
	if pending != nil {
		if pending != expected {
			rt.mu.Unlock()
			return
		}
		slot.current = nil
		rt.mu.Unlock()
	} else {
		rt.mu.Unlock()
		if slot.sig.Peek() != expected {
			return
		}
		pending = expected
	}
	dispatchUI(onUI, func() {
		rt.mu.Lock()
		cur := slot.current
		rt.mu.Unlock()
		slot.sig.Set(cur)
	})
	executePendingBridgeAction(pending, actions)
}

// DismissPendingAction clears the pending bridge action queued for token without executing it.
func (rt *Runtime) DismissPendingAction(token string) {
	if rt == nil || token == "" {
		return
	}
	rt.mu.Lock()
	slot := rt.tokenPending[token]
	if slot == nil {
		rt.mu.Unlock()
		return
	}
	slot.current = nil
	onUI := rt.onUI
	rt.mu.Unlock()

	dispatchUI(onUI, func() {
		rt.mu.Lock()
		cur := slot.current
		rt.mu.Unlock()
		slot.sig.Set(cur)
	})
}

func (rt *Runtime) clearPendingToken(token string) {
	if rt == nil || token == "" {
		return
	}
	rt.mu.Lock()
	slot, ok := rt.tokenPending[token]
	if ok {
		delete(rt.tokenPending, token)
		slot.current = nil
	}
	onUI := rt.onUI
	rt.mu.Unlock()

	if ok && slot != nil {
		dispatchUI(onUI, func() {
			slot.sig.Set(nil)
		})
	}
}

// AttachWindow connects win's WebView factory and win.Update dispatcher to the
// Pool, PreviewHost, ImageCache, and lightbox, and binds Protocol bridge events.
// Passing nil detaches the window safely.
func (rt *Runtime) AttachWindow(win *mygo.Window) {
	if rt == nil {
		return
	}
	if win == nil {
		if rt.PreviewHost != nil {
			rt.PreviewHost.SetFrameFlusher(nil)
		}
		rt.AttachFactory(nil, nil)
		return
	}
	onUI := func(fn func()) {
		if fn == nil || win.IsDestroyed() {
			return
		}
		win.Update(fn)
	}
	rt.AttachFactory(MyGoWebViewFactory(win), onUI)
	if rt.PreviewHost != nil {
		rt.PreviewHost.SetFrameFlusher(func() {
			if !win.IsDestroyed() {
				_, _ = win.CapturePage()
			}
		})
	}
}

// AttachFactory connects a custom WebViewFactory and UI dispatcher (used by
// AttachWindow and deterministic headless unit tests).
func (rt *Runtime) AttachFactory(factory WebViewFactory, onUI func(func())) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.factory = factory
	rt.onUI = onUI
	rt.mu.Unlock()

	if rt.Protocol != nil {
		rt.Protocol.SetBridgeHandler(rt.handleBridgeEvent)
	}
	if rt.Pool != nil {
		rt.Pool.SetFactory(factory, onUI)
	}
	if rt.PreviewHost != nil {
		rt.PreviewHost.SetFactory(factory, onUI)
	}
	if rt.Images != nil {
		rt.Images.SetOnUI(onUI)
	}
}

// HasLiveWebViews reports whether live native WebViews can be embedded inline.
func (rt *Runtime) HasLiveWebViews() bool {
	if rt == nil || rt.Pool == nil {
		return false
	}
	return rt.Pool.HasFactory()
}

// CurrentPalette returns the most recently synced palette, safe to call from
// any goroutine outside a window view build.
func (rt *Runtime) CurrentPalette() theme.Palette {
	if rt == nil {
		return theme.DarkPalette(s.Color{})
	}
	rt.mu.Lock()
	p := rt.palette
	rt.mu.Unlock()
	if p == (theme.Palette{}) {
		return theme.DarkPalette(s.Color{})
	}
	return p
}

// SyncTheme updates Protocol theme tokens and pushes live CSS variable updates
// across all open inline, side-pane, and lightbox WebViews with zero reload.
func (rt *Runtime) SyncTheme(p theme.Palette) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.palette = p
	rt.mu.Unlock()
	tokens := ThemeTokensFromPalette(p)
	if rt.Protocol != nil {
		rt.Protocol.SetTheme(tokens)
	}
	if rt.Pool != nil {
		rt.Pool.SyncTheme(p)
	}

	js := fmt.Sprintf("window.__novaApplyTheme && window.__novaApplyTheme(%s)", visual.ThemeJSON(tokens))
	var targets []WebViewHandle

	rt.mu.Lock()
	for tok, wv := range rt.externalWVs {
		if wv == nil || wv.IsDestroyed() {
			delete(rt.externalWVs, tok)
			continue
		}
		targets = append(targets, wv)
	}
	rt.mu.Unlock()

	rt.lbMu.Lock()
	if rt.lbHTMLWV != nil && !rt.lbHTMLWV.IsDestroyed() {
		targets = append(targets, rt.lbHTMLWV)
	}
	rt.lbMu.Unlock()

	for _, wv := range targets {
		wv.Eval(js)
	}
}

// OpenSidePaneURL registers a side-pane novavisual:// binding (Inline: false)
// in Protocol so PanePreview loads the same hardened, theme-synced HTML.
func (rt *Runtime) OpenSidePaneURL(visualID string, version int, initialUIState string) string {
	_, rawURL := rt.OpenSidePaneView("", visualID, version, initialUIState, "")
	return rawURL
}

// OpenSidePaneView registers a side-pane novavisual:// binding with full thread
// and optional fallback disk path context, returning its token and URL.
func (rt *Runtime) OpenSidePaneView(threadID, visualID string, version int, initialUIState, fallbackPath string) (token, rawURL string) {
	if rt == nil || rt.Protocol == nil || strings.TrimSpace(visualID) == "" {
		return "", ""
	}
	return rt.Protocol.RegisterView(ViewBindingOptions{
		VisualID:       strings.TrimSpace(visualID),
		ThreadID:       strings.TrimSpace(threadID),
		Version:        version,
		Inline:         false,
		InitialUIState: initialUIState,
		FallbackPath:   fallbackPath,
	})
}

// BindExternalWebView binds a side-pane or modal WebView's Page to its Protocol
// capability token and tracks it for live theme sync.
func (rt *Runtime) BindExternalWebView(token string, wv WebViewHandle) {
	if rt == nil || token == "" || wv == nil {
		return
	}
	if rt.Protocol != nil {
		rt.Protocol.BindPage(token, wv.Page())
	}
	rt.mu.Lock()
	if !rt.closed {
		rt.externalWVs[token] = wv
	}
	rt.mu.Unlock()
}

// ReleaseExternalWebView unregisters token from Protocol and stops tracking its WebView.
func (rt *Runtime) ReleaseExternalWebView(token string) {
	if rt == nil || token == "" {
		return
	}
	rt.mu.Lock()
	delete(rt.externalWVs, token)
	rt.mu.Unlock()
	rt.clearPendingToken(token)
	if rt.Protocol != nil {
		rt.Protocol.UnregisterView(token)
	}
}

// ExtractVisualToken extracts the capability token query parameter ("t") from a
// novavisual:// URL, returning "" for non-matching URLs.
func ExtractVisualToken(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, Scheme) {
		return ""
	}
	return strings.TrimSpace(u.Query().Get("t"))
}

// ExtractTokenFromURL extracts the capability token query parameter ("t") from a
// novavisual:// URL, returning "" for non-matching URLs.
func ExtractTokenFromURL(rawURL string) string {
	return ExtractVisualToken(rawURL)
}

// ChromeStateFor returns a persistent ChromeState retained across virtualized
// timeline rebuilds.
func (rt *Runtime) ChromeStateFor(key string) *ChromeState {
	if rt == nil {
		return NewChromeState()
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if cs, ok := rt.chromeStates[key]; ok {
		return cs
	}
	cs := NewChromeState()
	rt.chromeStates[key] = cs
	return cs
}

// SourceRev returns the reactive revision signal bumped whenever async visual
// source content finishes loading.
func (rt *Runtime) SourceRev() *ui.Signal[uint64] {
	if rt == nil {
		return nil
	}
	return rt.sourceRev
}

// LookupContent returns cached raw artifact bytes for visualID@v<version>,
// kicking off one deduplicated async fetch off the UI thread when missing.
func (rt *Runtime) LookupContent(visualID string, version int, fallbackPath string) (data []byte, contentType string, errText string, ready bool) {
	if rt == nil || strings.TrimSpace(visualID) == "" {
		return nil, "", "", false
	}
	if version <= 0 {
		version = 1
	}
	cacheKey := visualVersionKey(visualID, version)

	rt.mu.Lock()
	if entry, ok := rt.sourceLRU.get(cacheKey); ok && (entry.err == "" || time.Since(entry.failedAt) < visualRetryAfter) {
		rt.mu.Unlock()
		return entry.data, entry.contentType, entry.err, true
	}
	if rt.closed || rt.Fetcher == nil || rt.sourceLoading[cacheKey] {
		rt.mu.Unlock()
		return nil, "", "", false
	}
	rt.sourceLoading[cacheKey] = true
	fetcher := rt.Fetcher
	rt.bgWG.Add(1)
	rt.mu.Unlock()

	go func() {
		defer rt.bgWG.Done()
		ctx, cancel := context.WithTimeout(rt.bgCtx, sourceFetchTimeout)
		defer cancel()
		raw, ct, err := fetcher.FetchContent(ctx, visualID, version, fallbackPath)
		var entry cachedSource
		if err != nil {
			entry.err, entry.failedAt = err.Error(), time.Now()
		} else {
			entry.data = raw
			entry.contentType = ct
		}
		rt.mu.Lock()
		delete(rt.sourceLoading, cacheKey)
		if !rt.closed {
			rt.sourceLRU.put(cacheKey, entry)
		}
		closed := rt.closed
		onUI := rt.onUI
		rt.mu.Unlock()
		if !closed {
			dispatchUI(onUI, func() {
				rt.sourceRev.Set(rt.sourceRev.Peek() + 1)
			})
		}
	}()
	return nil, "", "", false
}

// RetryContent asks again for content that couldn't be loaded.
func (rt *Runtime) RetryContent(visualID string, version int) {
	if rt == nil {
		return
	}
	key := visualVersionKey(visualID, max(version, 1))
	rt.mu.Lock()
	if entry, ok := rt.sourceLRU.get(key); ok && entry.err != "" {
		rt.sourceLRU.remove(key)
	}
	onUI := rt.onUI
	rt.mu.Unlock()
	dispatchUI(onUI, func() {
		rt.sourceRev.Set(rt.sourceRev.Peek() + 1)
	})
}

// OpenWidgetLightbox opens the fullscreen lightbox displaying a native widget.
func (rt *Runtime) OpenWidgetLightbox(threadID, title, description string, spec visual.WidgetSpec, ws *WidgetState) {
	if rt == nil || rt.Lightbox == nil {
		return
	}
	rt.releaseLightboxHTML()
	rt.lbMu.Lock()
	rt.lbWidget = &lightboxWidgetTarget{
		threadID: threadID,
		spec:     spec,
		state:    ws,
	}
	rt.lbMu.Unlock()
	rt.lbRev.Set(rt.lbRev.Peek() + 1)
	rt.Lightbox.OpenWidget(title, description)
}

// SVGLightbox returns OpenSVGLightbox, nil when rt has no image lightbox.
func (rt *Runtime) SVGLightbox() func(svg *ui.SVG, title string) {
	if rt == nil || rt.Lightbox == nil || rt.Images == nil {
		return nil
	}
	return rt.OpenSVGLightbox
}

// OpenSVGLightbox opens the fullscreen zoomable image lightbox on an
// in-memory SVG, as a rendered diagram.
func (rt *Runtime) OpenSVGLightbox(svg *ui.SVG, title string) {
	if rt.SVGLightbox() == nil || svg == nil {
		return
	}
	rt.releaseLightboxHTML()
	id := fmt.Sprintf("svg-%p", svg)
	rt.Images.PutSVG(id, 1, svg)
	w, h := svg.Size()
	rt.Lightbox.OpenImages([]ImageItem{{ID: id, Version: 1, Title: title, Width: int(w), Height: int(h), ContentType: "image/svg+xml"}}, 0)
}

// OpenImages opens the fullscreen zoomable image lightbox at once on
// items[index], loading each image as it shows. Images with a Load are full
// size, so they are kept only while it is open.
func (rt *Runtime) OpenImages(items []ImageItem, index int) {
	if rt == nil || rt.Lightbox == nil || rt.Images == nil || len(items) == 0 {
		return
	}
	rt.releaseLightboxHTML()
	rt.forgetLoaded()
	rt.lbLoaded = slices.Clone(items)
	rt.Lightbox.OpenImages(items, index)
}

// forgetLoaded drops the images that OpenImages loaded, and stops loading them.
func (rt *Runtime) forgetLoaded() { rt.forgetLoadedExcept(func(int) bool { return false }) }

func (rt *Runtime) forgetLoadedExcept(keep func(i int) bool) {
	for i, it := range rt.lbLoaded {
		if it.Load != nil && !keep(i) {
			rt.Images.Forget(it)
		}
	}
}

// OpenHTMLLightbox opens the fullscreen lightbox displaying an HTML visual in
// a dedicated full-size sandboxed WebView.
func (rt *Runtime) OpenHTMLLightbox(threadID, visualID string, version int, title, description, initialUIState, fallbackPath string) {
	if rt == nil || rt.Lightbox == nil {
		return
	}
	rt.releaseLightboxHTML()

	token, rawURL := rt.OpenSidePaneView(threadID, visualID, version, initialUIState, fallbackPath)
	rt.mu.Lock()
	factory := rt.factory
	rt.mu.Unlock()

	var wv WebViewHandle
	if factory != nil && rawURL != "" {
		created, err := factory(mygo.WebViewOptions{
			URL:               rawURL,
			Transparent:       false,
			ScrollToContainer: false,
			Page:              mygo.PageOptions{Untrusted: true},
		})
		if err == nil && created != nil {
			wv = created
			if rt.Protocol != nil && token != "" {
				rt.Protocol.BindPage(token, wv.Page())
			}
		} else if rt.Protocol != nil && token != "" {
			rt.Protocol.UnregisterView(token)
			token = ""
		}
	}

	rt.lbMu.Lock()
	rt.lbWidget = nil
	rt.lbHTMLWV = wv
	rt.lbHTMLToken = token
	rt.lbHTMLURL = rawURL
	rt.lbMu.Unlock()
	rt.lbRev.Set(rt.lbRev.Peek() + 1)
	rt.Lightbox.OpenHTML(title, description)
}

func (rt *Runtime) releaseLightboxHTML() {
	if rt == nil {
		return
	}
	rt.lbMu.Lock()
	wv := rt.lbHTMLWV
	tok := rt.lbHTMLToken
	rt.lbHTMLWV = nil
	rt.lbHTMLToken = ""
	rt.lbHTMLURL = ""
	rt.lbMu.Unlock()

	if tok != "" {
		rt.clearPendingToken(tok)
		if rt.Protocol != nil {
			rt.Protocol.UnregisterView(tok)
		}
	}
	if wv != nil && !wv.IsDestroyed() {
		wv.Destroy()
	}
}

// RenderLightbox mounts Nova's root-level fullscreen visual lightbox dialog and
// automatically tears down ephemeral HTML lightbox WebViews when dismissed.
func (rt *Runtime) RenderLightbox() {
	if rt == nil || rt.Lightbox == nil {
		return
	}
	ui.Watch(rt.Lightbox.Open.Get, func(open, prev bool) {
		if !open && prev {
			rt.releaseLightboxHTML()
			rt.forgetLoaded()
		}
	})
	// Going through many large images keeps only those nearest to the one shown.
	ui.Watch(rt.Lightbox.ImageIndex.Get, func(at, _ int) {
		rt.forgetLoadedExcept(func(i int) bool {
			away := max(i-at, at-i)
			return min(away, len(rt.lbLoaded)-away) <= lightboxImagesKept
		})
	})
	RenderLightbox(rt.Lightbox, rt.Images, func(zoom float64) {
		_ = rt.lbRev.Get()
		rt.lbMu.Lock()
		wv := rt.lbHTMLWV
		tok := rt.lbHTMLToken
		rawURL := rt.lbHTMLURL
		rt.lbMu.Unlock()
		ui.Column().Key("visual-lightbox-html-stage").Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Gap(theme.Space8)).Children(func() {
			if tok != "" {
				RenderActionConfirmBar("visual-lightbox-confirm-"+tok, rt.PendingActionFor(tok), func(act *PendingBridgeAction) {
					rt.ConfirmPendingAction(tok, act)
				}, func() {
					rt.DismissPendingAction(tok)
				})
			}
			if wv != nil && !wv.IsDestroyed() {
				wv.SetZoomFactor(zoom)
				wv.Element().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Radius(theme.CardRadius))
				return
			}
			theme.Small.Apply(ui.Text(rawURL)).Style(s.TextColor(func() s.Color { return theme.Current().TextMuted }))
		})
	}, func() {
		_ = rt.lbRev.Get()
		rt.lbMu.Lock()
		target := rt.lbWidget
		rt.lbMu.Unlock()
		if target == nil {
			return
		}
		RenderWidget("visual-lightbox-widget-body", target.spec, target.state, theme.Current(), target.threadID, rt.Actions)
	})
}

// Close cleanly shuts down the Pool, PreviewHost, ImageCache, WidgetController,
// and any active lightbox or source-fetch jobs.
func (rt *Runtime) Close() {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	rt.closed = true
	rt.bgCancel()
	extTokens := make([]string, 0, len(rt.externalWVs))
	for tok := range rt.externalWVs {
		extTokens = append(extTokens, tok)
	}
	clear(rt.externalWVs)
	clear(rt.tokenPending)
	rt.mu.Unlock()

	rt.releaseLightboxHTML()
	for _, tok := range extTokens {
		if rt.Protocol != nil {
			rt.Protocol.UnregisterView(tok)
		}
	}

	rt.bgWG.Wait()

	if rt.Pool != nil {
		rt.Pool.Close()
	}
	if rt.Images != nil {
		rt.Images.Close()
	}
	if rt.Widgets != nil {
		rt.Widgets.Close()
	}
}
