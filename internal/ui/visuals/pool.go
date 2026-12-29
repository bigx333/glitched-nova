package visuals

import (
	"container/list"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/pagepic"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

const (
	defaultMaxLiveWebViews    = 6
	defaultMaxHeightCache     = 200
	defaultMaxPosters         = 32
	defaultPosterCaptureDelay = 450 * time.Millisecond
	defaultStateSaveDebounce  = 200 * time.Millisecond
)

// WebViewHandle abstracts *mygo.WebView so Pool and PreviewHost are fully
// testable without a live native window or display server.
type WebViewHandle interface {
	Element() ui.Element
	Page() *mygo.Page
	LoadURL(u string) error
	Eval(js string)
	EvalContext(ctx context.Context, js string) (any, error)
	CapturePNG(ctx context.Context) ([]byte, error)
	SetZoomFactor(factor float64)
	Destroy()
	IsDestroyed() bool
}

// WebViewFactory constructs a WebViewHandle from MyGo WebViewOptions.
type WebViewFactory func(opts mygo.WebViewOptions) (WebViewHandle, error)

type mygoWebViewHandle struct {
	wv *mygo.WebView
}

// WrapMyGoWebView wraps an already-created *mygo.WebView in a WebViewHandle
// so side-pane and modal WebViews participate in Protocol page binding and live theme sync.
func WrapMyGoWebView(wv *mygo.WebView) WebViewHandle {
	if wv == nil {
		return nil
	}
	return &mygoWebViewHandle{wv: wv}
}

// MyGoWebViewFactory returns a WebViewFactory backed by win.NewWebView.
func MyGoWebViewFactory(win *mygo.Window) WebViewFactory {
	return func(opts mygo.WebViewOptions) (WebViewHandle, error) {
		if win == nil {
			return nil, fmt.Errorf("visuals: window is nil")
		}
		wv, err := win.NewWebView(opts)
		if err != nil {
			return nil, err
		}
		return &mygoWebViewHandle{wv: wv}, nil
	}
}

func (h *mygoWebViewHandle) Element() ui.Element { return ui.WebView(h.wv) }
func (h *mygoWebViewHandle) Page() *mygo.Page    { return h.wv.Page() }
func (h *mygoWebViewHandle) LoadURL(u string) error {
	return h.wv.Page().LoadURL(u)
}

func (h *mygoWebViewHandle) Eval(js string) {
	if h.wv == nil || h.wv.IsDestroyed() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = h.wv.Page().EvalContext(ctx, js)
	}()
}

func (h *mygoWebViewHandle) EvalContext(ctx context.Context, js string) (any, error) {
	return h.wv.Page().EvalContext(ctx, js)
}

func (h *mygoWebViewHandle) CapturePNG(ctx context.Context) ([]byte, error) {
	return pagepic.Take(ctx, h.captureOnce, func(error) bool { return h.wv.IsDestroyed() })
}

func (h *mygoWebViewHandle) captureOnce(ctx context.Context) ([]byte, error) {
	type res struct {
		png []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		png, err := h.wv.CapturePage()
		ch <- res{png: png, err: err}
	}()
	select {
	case r := <-ch:
		return r.png, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (h *mygoWebViewHandle) SetZoomFactor(factor float64) {
	if h.wv != nil && !h.wv.IsDestroyed() {
		h.wv.Page().SetZoomFactor(factor)
	}
}

func (h *mygoWebViewHandle) Destroy() {
	if h.wv != nil {
		h.wv.Destroy()
	}
}

func (h *mygoWebViewHandle) IsDestroyed() bool {
	return h.wv == nil || h.wv.IsDestroyed()
}

// PendingBridgeAction describes a privileged action requested by an untrusted
// HTML visual (or a confirmed widget button) awaiting explicit native MyGo
// user confirmation before executing host callbacks.
type PendingBridgeAction struct {
	Type     string // "send_prompt" | "open_link" | "open_file" | "copy"
	VisualID string
	ThreadID string
	Token    string
	Label    string
	Summary  string
	Prompt   string
	URL      string
	Path     string
	Line     int
	Text     string
}

func pendingActionFromBridgeEvent(ev BridgeEvent) *PendingBridgeAction {
	switch ev.Type {
	case "send_prompt":
		text := strings.TrimSpace(ev.Text)
		if text == "" {
			return nil
		}
		return &PendingBridgeAction{
			Type:     "send_prompt",
			VisualID: ev.VisualID,
			ThreadID: ev.ThreadID,
			Token:    ev.Token,
			Label:    ev.Label,
			Summary:  text,
			Prompt:   text,
		}
	case "open_link":
		rawURL := strings.TrimSpace(ev.URL)
		if !isSafeHTTPURL(rawURL) {
			return nil
		}
		return &PendingBridgeAction{
			Type:     "open_link",
			VisualID: ev.VisualID,
			ThreadID: ev.ThreadID,
			Token:    ev.Token,
			Label:    ev.Label,
			Summary:  rawURL,
			URL:      rawURL,
		}
	case "open_file":
		path := strings.TrimSpace(ev.Path)
		if path == "" || ev.Line < 0 {
			return nil
		}
		summary := path
		if ev.Line > 0 {
			summary = fmt.Sprintf("%s:%d", path, ev.Line)
		}
		return &PendingBridgeAction{
			Type:     "open_file",
			VisualID: ev.VisualID,
			ThreadID: ev.ThreadID,
			Token:    ev.Token,
			Label:    ev.Label,
			Summary:  summary,
			Path:     path,
			Line:     ev.Line,
		}
	case "copy":
		if ev.Text == "" {
			return nil
		}
		return &PendingBridgeAction{
			Type:     "copy",
			VisualID: ev.VisualID,
			ThreadID: ev.ThreadID,
			Token:    ev.Token,
			Label:    ev.Label,
			Summary:  ev.Text,
			Text:     ev.Text,
		}
	default:
		return nil
	}
}

func executePendingBridgeAction(act *PendingBridgeAction, actions HostActions) {
	if act == nil {
		return
	}
	switch act.Type {
	case "send_prompt":
		if strings.TrimSpace(act.Prompt) != "" && actions.SendPrompt != nil {
			actions.SendPrompt(act.ThreadID, act.Prompt)
		}
	case "open_link":
		if isSafeHTTPURL(act.URL) && actions.OpenURL != nil {
			actions.OpenURL(act.URL)
		}
	case "open_file":
		if strings.TrimSpace(act.Path) != "" && actions.OpenFile != nil {
			actions.OpenFile(act.ThreadID, act.Path, act.Line)
		}
	case "copy":
		if act.Text != "" {
			if actions.CopyText != nil {
				actions.CopyText(act.Text)
			}
			if actions.NotifyToast != nil {
				actions.NotifyToast("Copied", "Copied to clipboard")
			}
		}
	}
}

type posterEntry struct {
	bitmap *ui.Bitmap
	png    []byte
}

// LiveEntry holds the reactive UI state and active WebView handle for one HTML visual.
type LiveEntry struct {
	VisualID string
	ThreadID string
	Version  int
	Inline   bool

	Height        *ui.Signal[float32]
	Ready         *ui.Signal[bool]
	Active        *ui.Signal[bool]
	PendingAction *ui.Signal[*PendingBridgeAction]
	Error         *ui.Signal[string]
	Poster        *ui.Signal[*ui.Bitmap]
	Revision      *ui.Signal[uint64]

	mu             sync.RWMutex
	wv             WebViewHandle
	token          string
	url            string
	initialUIState string
	fallbackPath   string
	pendingAction  *PendingBridgeAction
}

// WebView returns the entry's active WebViewHandle, or nil when evicted or unloaded.
func (e *LiveEntry) WebView() WebViewHandle {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.wv
}

// URL returns the current novavisual:// document URL bound to this entry.
func (e *LiveEntry) URL() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.url
}

// Token returns the current capability token bound to this entry.
func (e *LiveEntry) Token() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.token
}

// PoolConfig configures Pool limits, dependencies, and timings.
type PoolConfig struct {
	Protocol           *ProtocolHandler
	Fetcher            ArtifactFetcher
	Factory            WebViewFactory
	Actions            HostActions
	OnUI               func(func())
	MaxLive            int
	MaxHeightCache     int
	MaxPosters         int
	PosterCaptureDelay time.Duration
	StateSaveDebounce  time.Duration
}

// Pool manages a bounded LRU of live inline WebViews, a height cache that
// eliminates scroll-remount layout jumps, and a PNG poster cache for evicted views.
type Pool struct {
	mu                 sync.Mutex
	protocol           *ProtocolHandler
	fetcher            ArtifactFetcher
	factory            WebViewFactory
	actions            HostActions
	onUI               func(func())
	maxLive            int
	posterCaptureDelay time.Duration
	stateSaveDebounce  time.Duration
	closed             bool

	entries       map[string]*LiveEntry
	fallbackPaths map[string]string
	live          *lruCache[*LiveEntry]
	heights      *lruCache[float32]
	posters      *lruCache[*posterEntry]
	posterTimers map[string]*time.Timer
	saveTimers   map[string]*time.Timer
	pendingSaves map[string]string
	bgCtx        context.Context
	bgCancel     context.CancelFunc
	bgWG         sync.WaitGroup
}

// NewPool creates a Pool from cfg with sensible production defaults.
func NewPool(cfg PoolConfig) *Pool {
	maxLive := cfg.MaxLive
	if maxLive <= 0 {
		maxLive = defaultMaxLiveWebViews
	}
	maxHeights := cfg.MaxHeightCache
	if maxHeights <= 0 {
		maxHeights = defaultMaxHeightCache
	}
	maxPosters := cfg.MaxPosters
	if maxPosters <= 0 {
		maxPosters = defaultMaxPosters
	}
	posterDelay := cfg.PosterCaptureDelay
	if posterDelay == 0 {
		posterDelay = defaultPosterCaptureDelay
	}
	saveDebounce := cfg.StateSaveDebounce
	if saveDebounce == 0 {
		saveDebounce = defaultStateSaveDebounce
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Pool{
		protocol:           cfg.Protocol,
		fetcher:            cfg.Fetcher,
		factory:            cfg.Factory,
		actions:            cfg.Actions,
		onUI:               cfg.OnUI,
		maxLive:            maxLive,
		posterCaptureDelay: posterDelay,
		stateSaveDebounce:  saveDebounce,
		entries:            make(map[string]*LiveEntry),
		fallbackPaths:      make(map[string]string),
		live:               newLRUCache[*LiveEntry](maxLive),
		heights:            newLRUCache[float32](maxHeights),
		posters:            newLRUCache[*posterEntry](maxPosters),
		posterTimers:       make(map[string]*time.Timer),
		saveTimers:         make(map[string]*time.Timer),
		pendingSaves:       make(map[string]string),
		bgCtx:              bgCtx,
		bgCancel:           bgCancel,
	}
}

// SetActions updates the host callbacks invoked for bridge events.
func (p *Pool) SetActions(actions HostActions) {
	p.mu.Lock()
	p.actions = actions
	p.mu.Unlock()
}

// SetFactory updates the WebViewFactory and UI dispatcher used for new live WebViews.
func (p *Pool) SetFactory(factory WebViewFactory, onUI func(func())) {
	p.mu.Lock()
	p.factory = factory
	p.onUI = onUI
	p.mu.Unlock()
}

// HasFactory reports whether the pool can create live native WebViews.
func (p *Pool) HasFactory() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.factory != nil && !p.closed
}

// SetFallbackPath records an optional disk fallback path for visualID,
// preserving it even if called before Acquire creates the entry.
func (p *Pool) SetFallbackPath(visualID, fallbackPath string) {
	if visualID == "" {
		return
	}
	p.mu.Lock()
	if fallbackPath == "" {
		delete(p.fallbackPaths, visualID)
	} else {
		p.fallbackPaths[visualID] = fallbackPath
	}
	entry := p.entries[visualID]
	proto := p.protocol
	p.mu.Unlock()

	if entry != nil {
		entry.mu.Lock()
		entry.fallbackPath = fallbackPath
		tok := entry.token
		ver := entry.Version
		uiState := entry.initialUIState
		entry.mu.Unlock()
		if proto != nil && tok != "" && fallbackPath != "" {
			proto.UpdateView(tok, ver, uiState, fallbackPath)
		}
	}
}

// LiveCount reports how many live WebViews are currently active in the pool.
func (p *Pool) LiveCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.live.len()
}

// CachedHeight returns the remembered height for visualID@v<version>, if present.
func (p *Pool) CachedHeight(visualID string, version int) (float32, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.heights.get(visualVersionKey(visualID, version))
}

// CachedPoster returns the cached PNG bytes for visualID@v<version>, if captured.
func (p *Pool) CachedPoster(visualID string, version int) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pe, ok := p.posters.get(visualVersionKey(visualID, version))
	if !ok || pe == nil {
		return nil, false
	}
	return pe.png, true
}

// Acquire returns a LiveEntry for visualID, promoting or creating a live WebView
// within the pool cap. When version increments on a live visual, the existing
// WebView reloads in place without being destroyed.
func (p *Pool) Acquire(threadID, visualID string, version int, initialHeight int, initialUIState string, inline bool) *LiveEntry {
	if version <= 0 {
		version = 1
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return newOfflineEntry(threadID, visualID, version, inline, initialHeight)
	}

	hKey := visualVersionKey(visualID, version)
	height := float32(visual.DefaultHTMLHeight)
	if initialHeight > 0 {
		height = float32(clampHeight(initialHeight))
	}
	if cachedH, ok := p.heights.get(hKey); ok {
		height = cachedH
	}
	var cachedBmp *ui.Bitmap
	if pe, ok := p.posters.get(hKey); ok && pe != nil {
		cachedBmp = pe.bitmap
	}

	storedFallback := p.fallbackPaths[visualID]
	entry, exists := p.entries[visualID]
	if !exists {
		entry = &LiveEntry{
			VisualID:       visualID,
			ThreadID:       threadID,
			Version:        version,
			Inline:         inline,
			Height:         ui.NewSignal(height),
			Ready:          ui.NewSignal(false),
			Active:         ui.NewSignal(true),
			PendingAction:  ui.NewSignal[*PendingBridgeAction](nil),
			Error:          ui.NewSignal(""),
			Poster:         ui.NewSignal(cachedBmp),
			Revision:       ui.NewSignal(uint64(0)),
			initialUIState: initialUIState,
			fallbackPath:   storedFallback,
		}
		p.entries[visualID] = entry
	}

	entry.mu.Lock()
	existingWV := entry.wv
	existingToken := entry.token
	prevVersion := entry.Version
	if storedFallback != "" {
		entry.fallbackPath = storedFallback
	}
	fallbackPath := entry.fallbackPath
	entry.ThreadID = threadID
	entry.Inline = inline
	if initialUIState != "" {
		entry.initialUIState = initialUIState
	}
	entry.mu.Unlock()

	// Fast path: already live -> touch LRU and reload in place on version change.
	if existingWV != nil && !existingWV.IsDestroyed() {
		p.live.put(visualID, entry)
		if prevVersion != version {
			entry.mu.Lock()
			entry.Version = version
			newURL := ViewURL(visualID, version, existingToken)
			entry.url = newURL
			entry.mu.Unlock()
			proto := p.protocol
			p.mu.Unlock()

			if proto != nil && existingToken != "" {
				proto.UpdateView(existingToken, version, initialUIState, fallbackPath)
			}
			err := existingWV.LoadURL(newURL)
			p.postUI(func() {
				if cachedH, ok := p.CachedHeight(visualID, version); ok {
					entry.Height.Set(cachedH)
				}
				if err != nil {
					entry.Error.Set(err.Error())
				} else {
					entry.Error.Set("")
				}
			})
			p.schedulePosterCapture(visualID, version)
			return entry
		}
		p.mu.Unlock()
		return entry
	}

	// Evict least-recently-used live WebViews until there is room for this visual.
	var toDestroy []evictedView
	for p.live.len() >= p.maxLive {
		evictedKey, evictedEntry, ok := p.live.evictOldest()
		if !ok {
			break
		}
		if evictedKey == visualID {
			continue
		}
		if ev := p.detachLocked(evictedEntry); ev != nil {
			toDestroy = append(toDestroy, *ev)
		}
	}

	proto := p.protocol
	factory := p.factory
	entry.mu.Lock()
	entry.Version = version
	uiState := entry.initialUIState
	entry.mu.Unlock()
	p.mu.Unlock()

	for _, ev := range toDestroy {
		p.finishEviction(ev)
	}

	if factory == nil {
		p.postUI(func() {
			entry.Active.Set(false)
			entry.Error.Set("webview factory unavailable")
		})
		return entry
	}

	var token, rawURL string
	if proto != nil {
		token, rawURL = proto.RegisterView(ViewBindingOptions{
			VisualID:       visualID,
			ThreadID:       threadID,
			Version:        version,
			Inline:         inline,
			InitialUIState: uiState,
			FallbackPath:   fallbackPath,
		})
	} else {
		token = generateSecretToken(16)
		rawURL = ViewURL(visualID, version, token)
	}

	wv, err := factory(mygo.WebViewOptions{
		URL:               rawURL,
		Transparent:       true,
		ScrollToContainer: inline,
		Page:              mygo.PageOptions{Untrusted: true},
	})
	if err != nil {
		if proto != nil {
			proto.UnregisterView(token)
		}
		p.postUI(func() {
			entry.Active.Set(false)
			entry.Error.Set(err.Error())
		})
		return entry
	}

	if proto != nil {
		proto.BindPage(token, wv.Page())
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		if proto != nil {
			proto.UnregisterView(token)
		}
		wv.Destroy()
		return entry
	}
	entry.mu.Lock()
	entry.wv = wv
	entry.token = token
	entry.url = rawURL
	entry.mu.Unlock()
	p.live.put(visualID, entry)
	p.mu.Unlock()

	if exists {
		p.postUI(func() {
			if entry.Height.Peek() != height {
				entry.Height.Set(height)
			}
			if entry.Poster.Peek() != cachedBmp {
				entry.Poster.Set(cachedBmp)
			}
			entry.Error.Set("")
			entry.Active.Set(true)
			entry.Revision.Set(entry.Revision.Peek() + 1)
		})
	}

	p.schedulePosterCapture(visualID, version)
	return entry
}

// Activate promotes an evicted or inactive visual back into the live WebView pool.
func (p *Pool) Activate(visualID string) *LiveEntry {
	p.mu.Lock()
	entry, ok := p.entries[visualID]
	p.mu.Unlock()
	if !ok {
		return nil
	}
	entry.mu.RLock()
	threadID := entry.ThreadID
	version := entry.Version
	uiState := entry.initialUIState
	inline := entry.Inline
	entry.mu.RUnlock()
	return p.Acquire(threadID, visualID, version, int(entry.Height.Peek()), uiState, inline)
}

// MatchesToken reports whether token is currently bound to the live inline
// pool entry for visualID.
func (p *Pool) MatchesToken(visualID, token string) bool {
	if token == "" {
		return false
	}
	p.mu.Lock()
	entry := p.entries[visualID]
	p.mu.Unlock()
	if entry == nil {
		return false
	}
	return constantTimeStringEqual(entry.Token(), token)
}

// HandleBridgeEvent processes a validated BridgeEvent coming from ProtocolHandler.
func (p *Pool) HandleBridgeEvent(ev BridgeEvent) {
	p.mu.Lock()
	entry := p.entries[ev.VisualID]
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return
	}

	switch ev.Type {
	case "resize":
		if ev.Token != "" && entry != nil {
			if tok := entry.Token(); tok != "" && !constantTimeStringEqual(tok, ev.Token) {
				return
			}
		}
		h := float32(clampHeight(ev.Height))
		p.mu.Lock()
		p.heights.put(visualVersionKey(ev.VisualID, ev.Version), h)
		p.mu.Unlock()
		if entry != nil {
			p.postUI(func() {
				entry.Height.Set(h)
				entry.Ready.Set(true)
			})
			p.schedulePosterCapture(ev.VisualID, ev.Version)
		}

	case "send_prompt", "open_link", "open_file", "copy":
		if entry == nil {
			return
		}
		if pending := pendingActionFromBridgeEvent(ev); pending != nil {
			p.setPendingAction(entry, pending)
		}

	case "set_state":
		if entry != nil {
			entry.mu.Lock()
			entry.initialUIState = ev.StateJSON
			entry.mu.Unlock()
		}
		p.scheduleStateSave(ev.VisualID, ev.StateJSON)
	}
}

func (p *Pool) setPendingAction(entry *LiveEntry, pending *PendingBridgeAction) {
	entry.mu.Lock()
	entry.pendingAction = pending
	entry.mu.Unlock()
	p.postUI(func() {
		entry.mu.RLock()
		cur := entry.pendingAction
		entry.mu.RUnlock()
		entry.PendingAction.Set(cur)
	})
}

// ConfirmAction executes and clears the pending bridge action confirmation bar
// for visualID only if expected still matches the currently pending action.
func (p *Pool) ConfirmAction(visualID string, expected *PendingBridgeAction) {
	if expected == nil {
		return
	}
	p.mu.Lock()
	entry := p.entries[visualID]
	actions := p.actions
	p.mu.Unlock()
	if entry == nil {
		return
	}
	entry.mu.Lock()
	pending := entry.pendingAction
	if pending != nil {
		if pending != expected {
			entry.mu.Unlock()
			return
		}
		entry.pendingAction = nil
		entry.mu.Unlock()
	} else {
		entry.mu.Unlock()
		if entry.PendingAction.Peek() != expected {
			return
		}
		pending = expected
	}
	p.postUI(func() {
		entry.mu.RLock()
		cur := entry.pendingAction
		entry.mu.RUnlock()
		entry.PendingAction.Set(cur)
	})
	executePendingBridgeAction(pending, actions)
}

// DismissAction cancels the pending bridge action confirmation bar for visualID.
func (p *Pool) DismissAction(visualID string) {
	p.mu.Lock()
	entry := p.entries[visualID]
	p.mu.Unlock()
	if entry == nil {
		return
	}
	p.setPendingAction(entry, nil)
}

// SyncTheme updates ProtocolHandler's theme and pushes live CSS variable updates
// to every active WebView via window.__novaApplyTheme with zero page reload.
func (p *Pool) SyncTheme(pal theme.Palette) {
	tokens := ThemeTokensFromPalette(pal)
	js := fmt.Sprintf("window.__novaApplyTheme && window.__novaApplyTheme(%s)", visual.ThemeJSON(tokens))

	p.mu.Lock()
	proto := p.protocol
	var active []WebViewHandle
	for _, entry := range p.live.values() {
		if wv := entry.WebView(); wv != nil && !wv.IsDestroyed() {
			active = append(active, wv)
		}
	}
	p.mu.Unlock()

	if proto != nil {
		proto.SetTheme(tokens)
	}
	for _, wv := range active {
		wv.Eval(js)
	}
}

// Close cancels timers, waits for background jobs, destroys every live
// WebView, and unregisters all bindings.
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.bgCancel()
	for k, t := range p.posterTimers {
		t.Stop()
		delete(p.posterTimers, k)
	}
	for k, t := range p.saveTimers {
		t.Stop()
		delete(p.saveTimers, k)
	}
	var toDestroy []evictedView
	for _, entry := range p.live.values() {
		if ev := p.detachLocked(entry); ev != nil {
			toDestroy = append(toDestroy, *ev)
		}
	}
	p.live.clear()
	p.mu.Unlock()

	p.bgWG.Wait()

	for _, ev := range toDestroy {
		if p.protocol != nil && ev.token != "" {
			p.protocol.UnregisterView(ev.token)
		}
		if ev.wv != nil {
			ev.wv.Destroy()
		}
	}
}

type evictedView struct {
	entry *LiveEntry
	wv    WebViewHandle
	token string
}

func (p *Pool) detachLocked(entry *LiveEntry) *evictedView {
	if t, ok := p.posterTimers[entry.VisualID]; ok {
		t.Stop()
		delete(p.posterTimers, entry.VisualID)
	}
	entry.mu.Lock()
	wv := entry.wv
	token := entry.token
	entry.wv = nil
	entry.token = ""
	entry.url = ""
	entry.mu.Unlock()
	if wv == nil && token == "" {
		return nil
	}
	return &evictedView{entry: entry, wv: wv, token: token}
}

func (p *Pool) finishEviction(ev evictedView) {
	if p.protocol != nil && ev.token != "" {
		p.protocol.UnregisterView(ev.token)
	}
	if ev.wv != nil {
		ev.wv.Destroy()
	}
	ev.entry.mu.RLock()
	curVer := ev.entry.Version
	ev.entry.mu.RUnlock()

	var poster *ui.Bitmap
	p.mu.Lock()
	if pe, ok := p.posters.get(visualVersionKey(ev.entry.VisualID, curVer)); ok && pe != nil {
		poster = pe.bitmap
	}
	p.mu.Unlock()
	p.postUI(func() {
		ev.entry.Poster.Set(poster)
		ev.entry.Active.Set(false)
		ev.entry.Revision.Set(ev.entry.Revision.Peek() + 1)
	})
}

func (p *Pool) schedulePosterCapture(visualID string, version int) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if prev, ok := p.posterTimers[visualID]; ok {
		prev.Stop()
	}
	delay := p.posterCaptureDelay
	if delay < 0 {
		p.mu.Unlock()
		return
	}
	p.posterTimers[visualID] = time.AfterFunc(delay, func() {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return
		}
		p.bgWG.Add(1)
		p.mu.Unlock()
		defer p.bgWG.Done()
		p.capturePoster(visualID, version)
	})
	p.mu.Unlock()
}

func (p *Pool) capturePoster(visualID string, version int) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	entry := p.entries[visualID]
	p.mu.Unlock()
	if entry == nil {
		return
	}
	entry.mu.RLock()
	wv := entry.wv
	curVersion := entry.Version
	entry.mu.RUnlock()
	if wv == nil || wv.IsDestroyed() || curVersion != version {
		return
	}

	ctx, cancel := context.WithTimeout(p.bgCtx, 3*time.Second)
	defer cancel()
	pngBytes, err := wv.CapturePNG(ctx)
	if err != nil || len(pngBytes) == 0 {
		return
	}

	bmp, _ := ui.DecodeBitmap(pngBytes)
	pe := &posterEntry{bitmap: bmp, png: pngBytes}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	evictedKey, evicted := p.posters.put(visualVersionKey(visualID, version), pe)
	var evictedEntry *LiveEntry
	if evicted {
		if evID, ok := splitVisualVersionKey(evictedKey); ok {
			if cand, ok := p.entries[evID]; ok {
				cand.mu.RLock()
				curKey := visualVersionKey(cand.VisualID, cand.Version)
				cand.mu.RUnlock()
				if _, stillCached := p.posters.items[curKey]; !stillCached {
					evictedEntry = cand
				}
			}
		}
	}
	onUI := p.onUI
	p.mu.Unlock()

	if onUI != nil {
		if evictedEntry != nil {
			ev := evictedEntry
			onUI(func() {
				p.mu.Lock()
				ev.mu.RLock()
				curKey := visualVersionKey(ev.VisualID, ev.Version)
				ev.mu.RUnlock()
				_, stillCached := p.posters.items[curKey]
				p.mu.Unlock()
				if !stillCached {
					ev.Poster.Set(nil)
				}
			})
		}
		if bmp != nil {
			onUI(func() {
				entry.Poster.Set(bmp)
			})
		}
	}
}

func (p *Pool) scheduleStateSave(visualID, stateJSON string) {
	p.mu.Lock()
	if p.closed || p.fetcher == nil {
		p.mu.Unlock()
		return
	}
	p.pendingSaves[visualID] = stateJSON
	if prev, ok := p.saveTimers[visualID]; ok {
		prev.Stop()
	}
	delay := p.stateSaveDebounce
	p.saveTimers[visualID] = time.AfterFunc(delay, func() {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return
		}
		p.bgWG.Add(1)
		p.mu.Unlock()
		defer p.bgWG.Done()
		p.flushStateSave(visualID)
	})
	p.mu.Unlock()
}

func (p *Pool) flushStateSave(visualID string) {
	p.mu.Lock()
	if p.closed || p.fetcher == nil {
		p.mu.Unlock()
		return
	}
	stateJSON, ok := p.pendingSaves[visualID]
	delete(p.pendingSaves, visualID)
	delete(p.saveTimers, visualID)
	fetcher := p.fetcher
	p.mu.Unlock()
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(p.bgCtx, 5*time.Second)
	defer cancel()
	_ = fetcher.SaveUIState(ctx, visualID, stateJSON)
}

func (p *Pool) postUI(fn func()) {
	p.mu.Lock()
	onUI := p.onUI
	p.mu.Unlock()
	dispatchUI(onUI, fn)
}

func newOfflineEntry(threadID, visualID string, version int, inline bool, initialHeight int) *LiveEntry {
	h := float32(visual.DefaultHTMLHeight)
	if initialHeight > 0 {
		h = float32(clampHeight(initialHeight))
	}
	return &LiveEntry{
		VisualID:      visualID,
		ThreadID:      threadID,
		Version:       version,
		Inline:        inline,
		Height:        ui.NewSignal(h),
		Ready:         ui.NewSignal(false),
		Active:        ui.NewSignal(false),
		PendingAction: ui.NewSignal[*PendingBridgeAction](nil),
		Error:         ui.NewSignal("pool closed"),
		Poster:        ui.NewSignal[*ui.Bitmap](nil),
		Revision:      ui.NewSignal(uint64(0)),
	}
}

func visualVersionKey(visualID string, version int) string {
	return fmt.Sprintf("%s@v%d", visualID, version)
}

func splitVisualVersionKey(key string) (string, bool) {
	idx := strings.LastIndex(key, "@v")
	if idx <= 0 {
		return "", false
	}
	return key[:idx], true
}

type lruNode[V any] struct {
	key   string
	value V
}

type lruCache[V any] struct {
	cap   int
	order *list.List
	items map[string]*list.Element
}

func newLRUCache[V any](capacity int) *lruCache[V] {
	return &lruCache[V]{
		cap:   capacity,
		order: list.New(),
		items: make(map[string]*list.Element, capacity),
	}
}

func (c *lruCache[V]) len() int { return c.order.Len() }

func (c *lruCache[V]) get(key string) (V, bool) {
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*lruNode[V]).value, true
	}
	var zero V
	return zero, false
}

func (c *lruCache[V]) put(key string, val V) (evictedKey string, evicted bool) {
	if el, ok := c.items[key]; ok {
		el.Value.(*lruNode[V]).value = val
		c.order.MoveToFront(el)
		return "", false
	}
	if c.cap > 0 && c.order.Len() >= c.cap {
		evictedKey, _, evicted = c.evictOldest()
	}
	el := c.order.PushFront(&lruNode[V]{key: key, value: val})
	c.items[key] = el
	return evictedKey, evicted
}

func (c *lruCache[V]) remove(key string) {
	if el, ok := c.items[key]; ok {
		c.order.Remove(el)
		delete(c.items, key)
	}
}

func (c *lruCache[V]) evictOldest() (string, V, bool) {
	back := c.order.Back()
	if back == nil {
		var zero V
		return "", zero, false
	}
	c.order.Remove(back)
	node := back.Value.(*lruNode[V])
	delete(c.items, node.key)
	return node.key, node.value, true
}

func (c *lruCache[V]) values() []V {
	out := make([]V, 0, c.order.Len())
	for el := c.order.Front(); el != nil; el = el.Next() {
		out = append(out, el.Value.(*lruNode[V]).value)
	}
	return out
}

func (c *lruCache[V]) clear() {
	c.order.Init()
	clear(c.items)
}
