package visuals

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"glitched-nova/internal/visual"
)

// Scheme is the custom URL scheme registered with github.com/egoist/mygo/protocol for sandboxed
// HTML visuals and offscreen previews.
const Scheme = "novavisual"

const (
	maxBridgeBodyBytes = 32 * 1024
	maxPromptChars     = 16 * 1024
	maxLabelChars      = 200
	maxConsoleChars    = 1000
	previewEntryTTL    = 5 * time.Minute
)

// BridgeEvent is a validated event posted by an embedded HTML visual through
// window.nova to novavisual://v/<id>/bridge.
type BridgeEvent struct {
	Token           string
	VisualID        string
	ThreadID        string
	Version         int
	Type            string // "resize"|"send_prompt"|"open_file"|"copy"|"open_link"|"set_state"|"console"|"preview_metrics"
	Height          int
	Text            string
	Label           string
	Path            string
	Line            int
	URL             string
	StateJSON       string
	UserActivated   bool
	ContentHeight   int
	ConsoleMessages []string
}

// ViewBindingOptions configures a registered inline or side-pane HTML visual.
type ViewBindingOptions struct {
	VisualID       string
	ThreadID       string
	Version        int
	Inline         bool
	InitialUIState string
	FallbackPath   string
}

type viewBinding struct {
	token          string
	visualID       string
	threadID       string
	version        int
	inline         bool
	initialUIState string
	fallbackPath   string
	page           *mygo.Page
}

type previewEntry struct {
	id        string
	token     string
	html      string
	theme     visual.ThemeTokens
	page      *mygo.Page
	createdAt time.Time
}

// ProtocolHandler serves sandboxed HTML visuals and validates bridge POSTs for
// the novavisual:// custom scheme.
type ProtocolHandler struct {
	mu            sync.RWMutex
	fetcher       ArtifactFetcher
	onBridgeEvent func(BridgeEvent)
	theme         visual.ThemeTokens
	byToken       map[string]*viewBinding
	byVisual      map[string][]*viewBinding
	previews      map[string]*previewEntry
	now           func() time.Time
}

// NewProtocolHandler constructs a ProtocolHandler initialized with fetcher,
// theme tokens, and bridge callback.
func NewProtocolHandler(fetcher ArtifactFetcher, tokens visual.ThemeTokens, onBridgeEvent func(BridgeEvent)) *ProtocolHandler {
	return &ProtocolHandler{
		fetcher:       fetcher,
		onBridgeEvent: onBridgeEvent,
		theme:         tokens,
		byToken:       make(map[string]*viewBinding),
		byVisual:      make(map[string][]*viewBinding),
		previews:      make(map[string]*previewEntry),
		now:           time.Now,
	}
}

// SetFetcher replaces the artifact content fetcher.
func (h *ProtocolHandler) SetFetcher(fetcher ArtifactFetcher) {
	h.mu.Lock()
	h.fetcher = fetcher
	h.mu.Unlock()
}

// SetBridgeHandler replaces the callback invoked for validated bridge events.
func (h *ProtocolHandler) SetBridgeHandler(fn func(BridgeEvent)) {
	h.mu.Lock()
	h.onBridgeEvent = fn
	h.mu.Unlock()
}

// SetTheme updates the active visual theme tokens injected into newly loaded HTML views.
func (h *ProtocolHandler) SetTheme(tokens visual.ThemeTokens) {
	h.mu.Lock()
	h.theme = tokens
	h.mu.Unlock()
}

// Theme returns the current visual theme tokens.
func (h *ProtocolHandler) Theme() visual.ThemeTokens {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.theme
}

// ViewURL formats the custom-scheme document URL for a registered HTML visual.
func ViewURL(visualID string, version int, token string) string {
	if version <= 0 {
		version = 1
	}
	return fmt.Sprintf("%s://v/%s/index.html?v=%d&t=%s", Scheme, url.PathEscape(visualID), version, url.QueryEscape(token))
}

// PreviewURL formats the custom-scheme document URL for an ephemeral preview.
func PreviewURL(previewID, token string) string {
	return fmt.Sprintf("%s://preview/%s/index.html?t=%s", Scheme, url.PathEscape(previewID), url.QueryEscape(token))
}

// RegisterView registers a view binding and returns its capability token and URL.
func (h *ProtocolHandler) RegisterView(opts ViewBindingOptions) (token string, rawURL string) {
	version := opts.Version
	if version <= 0 {
		version = 1
	}
	token = generateSecretToken(24)
	b := &viewBinding{
		token:          token,
		visualID:       opts.VisualID,
		threadID:       opts.ThreadID,
		version:        version,
		inline:         opts.Inline,
		initialUIState: opts.InitialUIState,
		fallbackPath:   opts.FallbackPath,
	}
	h.mu.Lock()
	h.byToken[token] = b
	h.byVisual[opts.VisualID] = append(h.byVisual[opts.VisualID], b)
	h.mu.Unlock()
	return token, ViewURL(opts.VisualID, version, token)
}

// BindPage binds the live MyGo Page to a registered view token so bridge calls
// enforce mygo.CallerPage(ctx) == page.
func (h *ProtocolHandler) BindPage(token string, page *mygo.Page) {
	h.mu.Lock()
	if b, ok := h.byToken[token]; ok {
		b.page = page
	}
	h.mu.Unlock()
}

// UpdateView updates version, initial UI state, or fallback path on an existing
// registered view binding without issuing a new WebView or token.
func (h *ProtocolHandler) UpdateView(token string, version int, initialUIState, fallbackPath string) {
	if version <= 0 {
		version = 1
	}
	h.mu.Lock()
	if b, ok := h.byToken[token]; ok {
		b.version = version
		if initialUIState != "" {
			b.initialUIState = initialUIState
		}
		if fallbackPath != "" {
			b.fallbackPath = fallbackPath
		}
	}
	h.mu.Unlock()
}

// UnregisterView removes a view binding by token.
func (h *ProtocolHandler) UnregisterView(token string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b, ok := h.byToken[token]
	if !ok {
		return
	}
	delete(h.byToken, token)
	list := h.byVisual[b.visualID]
	for i, item := range list {
		if item == b {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(h.byVisual, b.visualID)
	} else {
		h.byVisual[b.visualID] = list
	}
}

// RegisterPreview registers an ephemeral preview document and returns its ID,
// capability token, and document URL.
func (h *ProtocolHandler) RegisterPreview(html string, tokens visual.ThemeTokens) (previewID, token, rawURL string) {
	previewID = generateSecretToken(12)
	token = generateSecretToken(24)
	now := h.now()
	entry := &previewEntry{
		id:        previewID,
		token:     token,
		html:      html,
		theme:     tokens,
		createdAt: now,
	}
	h.mu.Lock()
	for id, existing := range h.previews {
		if now.Sub(existing.createdAt) > previewEntryTTL {
			delete(h.previews, id)
		}
	}
	h.previews[previewID] = entry
	h.mu.Unlock()
	return previewID, token, PreviewURL(previewID, token)
}

// BindPreviewPage associates a live MyGo Page with an ephemeral preview entry.
func (h *ProtocolHandler) BindPreviewPage(previewID string, page *mygo.Page) {
	h.mu.Lock()
	if entry, ok := h.previews[previewID]; ok {
		entry.page = page
	}
	h.mu.Unlock()
}

// UnregisterPreview deletes an ephemeral preview entry.
func (h *ProtocolHandler) UnregisterPreview(previewID string) {
	h.mu.Lock()
	delete(h.previews, previewID)
	h.mu.Unlock()
}

// HasPreview reports whether previewID is currently registered.
func (h *ProtocolHandler) HasPreview(previewID string) bool {
	h.mu.RLock()
	_, ok := h.previews[previewID]
	h.mu.RUnlock()
	return ok
}

// ServeHTTP handles novavisual://v/<id>/{index.html,bridge} and
// novavisual://preview/<previewId>/{index.html,bridge}.
func (h *ProtocolHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.URL.Host)
	id, leaf, ok := splitVisualPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch host {
	case "v":
		switch leaf {
		case "index.html":
			h.serveViewHTML(w, r, id)
		case "bridge":
			h.serveViewBridge(w, r, id)
		default:
			http.NotFound(w, r)
		}
	case "preview":
		switch leaf {
		case "index.html":
			h.servePreviewHTML(w, r, id)
		case "bridge":
			h.servePreviewBridge(w, r, id)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func splitVisualPath(rawPath string) (id, leaf string, ok bool) {
	trimmed := strings.TrimPrefix(rawPath, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	if strings.Contains(parts[0], "..") || strings.ContainsAny(parts[0], "\\\x00") {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func (h *ProtocolHandler) lookupBinding(visualID, token string) (viewBinding, bool) {
	if token == "" {
		return viewBinding{}, false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	var matched *viewBinding
	for _, b := range h.byVisual[visualID] {
		if constantTimeStringEqual(b.token, token) {
			matched = b
		}
	}
	if matched == nil {
		return viewBinding{}, false
	}
	return *matched, true
}

func (h *ProtocolHandler) lookupPreview(previewID, token string) (previewEntry, bool) {
	if token == "" {
		return previewEntry{}, false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	entry, ok := h.previews[previewID]
	if !ok || !constantTimeStringEqual(entry.token, token) {
		return previewEntry{}, false
	}
	return *entry, true
}

// serveVisualProblem answers a view with a page that says why there is
// nothing to see, in the app's colors, and loads it again on a click.
func serveVisualProblem(w http.ResponseWriter, status int, err error, tokens visual.ThemeTokens) {
	css := func(c visual.RGB) string { return fmt.Sprintf("rgb(%d,%d,%d)", c.R, c.G, c.B) }
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Visual unavailable</title>
<body style="margin:0;padding:16px;font:13px system-ui;background:%s;color:%s">
<p>This visual couldn't be loaded.</p><p style="color:%s">%s</p>
<button onclick="location.reload()">Load again</button></body>`, css(tokens.Surface), css(tokens.Text), css(tokens.TextMuted), html.EscapeString(err.Error()))
}

func (h *ProtocolHandler) serveViewHTML(w http.ResponseWriter, r *http.Request, visualID string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.URL.Query().Get("t")
	binding, ok := h.lookupBinding(visualID, token)
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	version := binding.version
	if rawV := r.URL.Query().Get("v"); rawV != "" {
		if parsed, err := strconv.Atoi(rawV); err == nil && parsed > 0 {
			version = parsed
		}
	}

	h.mu.RLock()
	fetcher := h.fetcher
	tokens := h.theme
	h.mu.RUnlock()
	if fetcher == nil {
		http.Error(w, "visual fetcher unavailable", http.StatusServiceUnavailable)
		return
	}

	data, _, err := fetcher.FetchContent(r.Context(), visualID, version, binding.fallbackPath)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		serveVisualProblem(w, status, err, tokens)
		return
	}

	doc := visual.InjectHTMLBootstrap(string(data), visual.BootstrapOptions{
		VisualID:           binding.visualID,
		Version:            version,
		BridgeURL:          fmt.Sprintf("%s://v/%s/bridge", Scheme, url.PathEscape(binding.visualID)),
		BridgeToken:        binding.token,
		Inline:             binding.inline,
		Preview:            false,
		Theme:              tokens,
		InitialUIStateJSON: binding.initialUIState,
	})
	writeHTMLDocument(w, doc, false)
}

func (h *ProtocolHandler) servePreviewHTML(w http.ResponseWriter, r *http.Request, previewID string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.URL.Query().Get("t")
	entry, ok := h.lookupPreview(previewID, token)
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	doc := visual.InjectHTMLBootstrap(entry.html, visual.BootstrapOptions{
		VisualID:    entry.id,
		Version:     1,
		BridgeURL:   fmt.Sprintf("%s://preview/%s/bridge", Scheme, url.PathEscape(entry.id)),
		BridgeToken: entry.token,
		Inline:      false,
		Preview:     true,
		Theme:       entry.theme,
	})
	writeHTMLDocument(w, doc, true)
}

func writeHTMLDocument(w http.ResponseWriter, doc string, preview bool) {
	hdr := w.Header()
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Content-Security-Policy", visual.CSPHeader(preview))
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, doc)
}

type bridgeRequest struct {
	Token           string          `json:"token"`
	VisualID        string          `json:"visualId"`
	Version         int             `json:"version"`
	Type            string          `json:"type"`
	Height          int             `json:"height"`
	Text            string          `json:"text"`
	Label           string          `json:"label"`
	Path            string          `json:"path"`
	Line            int             `json:"line"`
	URL             string          `json:"url"`
	State           json.RawMessage `json:"state"`
	StateJSON       string          `json:"stateJson"`
	UserActivated   bool            `json:"userActivated"`
	ContentHeight   int             `json:"contentHeight"`
	ConsoleMessages []string        `json:"consoleMessages"`
}

func (h *ProtocolHandler) serveViewBridge(w http.ResponseWriter, r *http.Request, visualID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	req, status, errMsg := decodeBridgeRequest(r)
	if status != 0 {
		http.Error(w, errMsg, status)
		return
	}

	binding, ok := h.lookupBinding(visualID, req.Token)
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if req.VisualID != "" && req.VisualID != binding.visualID {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if binding.page != nil && mygo.CallerPage(r.Context()) != binding.page {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	ev, err := validateBridgeEvent(binding, req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	h.mu.RLock()
	handler := h.onBridgeEvent
	h.mu.RUnlock()
	if handler != nil {
		handler(ev)
	}

	writeBridgeOK(w)
}

func (h *ProtocolHandler) servePreviewBridge(w http.ResponseWriter, r *http.Request, previewID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	req, status, errMsg := decodeBridgeRequest(r)
	if status != 0 {
		http.Error(w, errMsg, status)
		return
	}
	entry, ok := h.lookupPreview(previewID, req.Token)
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if entry.page != nil && mygo.CallerPage(r.Context()) != entry.page {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if req.Type != "preview_metrics" && req.Type != "resize" && req.Type != "console" {
		http.Error(w, "unsupported preview event type", http.StatusBadRequest)
		return
	}
	ev := BridgeEvent{
		Token:           entry.token,
		VisualID:        entry.id,
		Version:         1,
		Type:            req.Type,
		Height:          clampHeight(req.Height),
		ContentHeight:   clampInt(req.ContentHeight, 0, 10000),
		ConsoleMessages: sanitizeConsoleMessages(req.ConsoleMessages),
		Text:            truncateString(req.Text, maxConsoleChars),
	}
	h.mu.RLock()
	handler := h.onBridgeEvent
	h.mu.RUnlock()
	if handler != nil {
		handler(ev)
	}
	writeBridgeOK(w)
}

func decodeBridgeRequest(r *http.Request) (bridgeRequest, int, string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBridgeBodyBytes+1))
	if err != nil {
		return bridgeRequest{}, http.StatusBadRequest, "failed to read body"
	}
	if len(body) > maxBridgeBodyBytes {
		return bridgeRequest{}, http.StatusRequestEntityTooLarge, "request body exceeds 32 KiB limit"
	}
	var req bridgeRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return bridgeRequest{}, http.StatusBadRequest, "invalid JSON payload"
	}
	return req, 0, ""
}

func validateBridgeEvent(binding viewBinding, req bridgeRequest) (BridgeEvent, error) {
	version := req.Version
	if version <= 0 {
		version = binding.version
	}
	ev := BridgeEvent{
		Token:         binding.token,
		VisualID:      binding.visualID,
		ThreadID:      binding.threadID,
		Version:       version,
		Type:          req.Type,
		UserActivated: req.UserActivated,
	}
	switch req.Type {
	case "resize":
		ev.Height = clampHeight(req.Height)
		return ev, nil
	case "send_prompt":
		text := strings.TrimSpace(req.Text)
		if text == "" {
			return BridgeEvent{}, errors.New("send_prompt requires non-empty text")
		}
		if len(text) > maxPromptChars {
			return BridgeEvent{}, errors.New("send_prompt text exceeds limit")
		}
		ev.Text = text
		ev.Label = truncateString(strings.TrimSpace(req.Label), maxLabelChars)
		return ev, nil
	case "open_file":
		path := strings.TrimSpace(req.Path)
		if path == "" {
			return BridgeEvent{}, errors.New("open_file requires path")
		}
		if req.Line < 0 {
			return BridgeEvent{}, errors.New("open_file line must be >= 0")
		}
		ev.Path = path
		ev.Line = req.Line
		return ev, nil
	case "copy":
		if req.Text == "" {
			return BridgeEvent{}, errors.New("copy requires non-empty text")
		}
		ev.Text = req.Text
		return ev, nil
	case "open_link":
		rawURL := strings.TrimSpace(req.URL)
		if !isSafeHTTPURL(rawURL) {
			return BridgeEvent{}, errors.New("open_link requires an http:// or https:// URL")
		}
		ev.URL = rawURL
		return ev, nil
	case "set_state":
		canonical, err := validateStateObject(req.State, req.StateJSON)
		if err != nil {
			return BridgeEvent{}, err
		}
		ev.StateJSON = canonical
		return ev, nil
	case "console":
		ev.Text = truncateString(req.Text, maxConsoleChars)
		return ev, nil
	default:
		return BridgeEvent{}, fmt.Errorf("unsupported bridge event type %q", req.Type)
	}
}

func validateStateObject(raw json.RawMessage, fallback string) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		trimmed = strings.TrimSpace(fallback)
	}
	if trimmed == "" {
		return "", errors.New("set_state requires a JSON object")
	}
	if len(trimmed) > visual.MaxUIStateBytes {
		return "", errors.New("set_state exceeds 16 KiB limit")
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", errors.New("set_state must be a JSON object")
	}
	canonical, err := json.Marshal(obj)
	if err != nil || len(canonical) > visual.MaxUIStateBytes {
		return "", errors.New("set_state exceeds 16 KiB limit")
	}
	return string(canonical), nil
}

func isSafeHTTPURL(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Host != ""
}

func writeBridgeOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func clampHeight(h int) int {
	return clampInt(h, visual.MinHeight, visual.MaxHeight)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func constantTimeStringEqual(a, b string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func generateSecretToken(numBytes int) string {
	buf := make([]byte, numBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func sanitizeConsoleMessages(msgs []string) []string {
	if len(msgs) == 0 {
		return nil
	}
	limit := min(len(msgs), 20)
	out := make([]string, 0, limit)
	for _, m := range msgs[:limit] {
		out = append(out, truncateString(m, maxConsoleChars))
	}
	return out
}
