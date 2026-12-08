package visuals_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

type stubFetcher struct {
	mu      sync.Mutex
	content map[string][]byte
	types   map[string]string
	saved   map[string]string
	err     error
}

func newStubFetcher() *stubFetcher {
	return &stubFetcher{
		content: make(map[string][]byte),
		types:   make(map[string]string),
		saved:   make(map[string]string),
	}
}

func (f *stubFetcher) set(id string, data []byte, contentType string) {
	f.mu.Lock()
	f.content[id] = data
	f.types[id] = contentType
	f.mu.Unlock()
}

func (f *stubFetcher) FetchContent(_ context.Context, id string, _ int, _ string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, "", f.err
	}
	data, ok := f.content[id]
	if !ok {
		return nil, "", os.ErrNotExist
	}
	return data, f.types[id], nil
}

func (f *stubFetcher) SaveUIState(_ context.Context, id string, uiStateJSON string) error {
	f.mu.Lock()
	f.saved[id] = uiStateJSON
	f.mu.Unlock()
	return nil
}

func (f *stubFetcher) savedState(id string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.saved[id]
	return v, ok
}

func TestThemeBridgeAndChartPalette(t *testing.T) {
	dark := theme.DarkPalette(style.Hex("#14b8a6"))
	tokens := visuals.ThemeTokensFromPalette(dark)
	if !tokens.Dark {
		t.Fatal("expected Dark=true for dark palette")
	}
	if tokens.Accent.Hex() != "#14b8a6" {
		t.Fatalf("accent = %s, want #14b8a6", tokens.Accent.Hex())
	}

	light := visuals.PaletteForAppearance("light", dark)
	if light.Dark {
		t.Fatal("expected PaletteForAppearance(light) to return light palette")
	}
	if theme.FormatHex(light.Accent) != "#14b8a6" {
		t.Fatalf("light accent = %s, want #14b8a6", theme.FormatHex(light.Accent))
	}

	gotColors := visuals.ChartColors(dark)
	wantRGB := visual.ChartPalette(tokens.Accent, tokens.Background, true)
	for i := range gotColors {
		gotHex := theme.FormatHex(gotColors[i])
		if gotHex != wantRGB[i].Hex() {
			t.Fatalf("chart color[%d] = %s, want %s", i, gotHex, wantRGB[i].Hex())
		}
	}

	for _, name := range visual.TokenNames {
		c := visuals.ToneColor(dark, name)
		if c == (style.Color{}) {
			t.Fatalf("ToneColor(%q) returned zero color", name)
		}
	}
}

func TestProtocolHandlerViewAndPreviewHTML(t *testing.T) {
	fetcher := newStubFetcher()
	fetcher.set("vis-1", []byte("<!doctype html><html><head></head><body><h1>Hello</h1></body></html>"), "text/html")

	tokens := visuals.ThemeTokensFromPalette(theme.DarkPalette(style.Color{}))
	h := visuals.NewProtocolHandler(fetcher, tokens, nil)

	token, rawURL := h.RegisterView(visuals.ViewBindingOptions{
		VisualID:       "vis-1",
		ThreadID:       "thread-1",
		Version:        2,
		Inline:         true,
		InitialUIState: `{"tab":"metrics"}`,
	})

	// Valid request injects bootstrap and strict inline CSP.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, rawURL, nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET view status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != visual.CSPHeader(false) {
		t.Fatalf("CSP = %q, want %q", got, visual.CSPHeader(false))
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="nova-visual-theme"`) || !strings.Contains(body, `id="nova-visual-bridge"`) {
		t.Fatalf("expected injected theme and bridge tags in HTML response")
	}
	if !strings.Contains(body, token) {
		t.Fatalf("expected capability token injected into bridge config")
	}

	// Wrong token rejected with 403.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "novavisual://v/vis-1/index.html?v=2&t=wrong", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong token status = %d, want 403", rec.Code)
	}

	// Ephemeral preview uses stricter preview CSP and disappears after unregister.
	previewID, _, previewURL := h.RegisterPreview("<html><body>Preview</body></html>", tokens)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, previewURL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET preview status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != visual.CSPHeader(true) {
		t.Fatalf("preview CSP = %q, want %q", got, visual.CSPHeader(true))
	}
	if !strings.Contains(rec.Body.String(), `"preview":true`) {
		t.Fatalf("expected preview flag in bootstrap config")
	}

	h.UnregisterPreview(previewID)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, previewURL, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unregistered preview status = %d, want 403", rec.Code)
	}
}

func TestProtocolHandlerBridgeValidation(t *testing.T) {
	var events []visuals.BridgeEvent
	h := visuals.NewProtocolHandler(newStubFetcher(), visuals.ThemeTokensFromPalette(theme.DarkPalette(style.Color{})), func(ev visuals.BridgeEvent) {
		events = append(events, ev)
	})
	token, _ := h.RegisterView(visuals.ViewBindingOptions{
		VisualID: "vis-bridge",
		ThreadID: "thread-9",
		Version:  1,
		Inline:   true,
	})

	postBridge := func(payload any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "novavisual://v/vis-bridge/bridge", bytes.NewReader(raw))
		h.ServeHTTP(rec, req)
		return rec
	}

	// Valid resize clamps extreme height to visual.MaxHeight.
	rec := postBridge(map[string]any{"token": token, "type": "resize", "height": 99999})
	if rec.Code != http.StatusOK {
		t.Fatalf("resize status = %d, want 200", rec.Code)
	}
	if len(events) != 1 || events[0].Height != visual.MaxHeight || events[0].ThreadID != "thread-9" || events[0].Token != token {
		t.Fatalf("unexpected resize event: %+v", events)
	}

	// Valid open_link passes; javascript: URL rejected with 400.
	rec = postBridge(map[string]any{"token": token, "type": "open_link", "url": "https://example.com/docs", "userActivated": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid open_link status = %d, want 200", rec.Code)
	}
	for _, badURL := range []string{"javascript:alert(1)", "data:text/html,<h1>x</h1>", "file:///etc/passwd", "novavisual://v/vis-bridge/index.html"} {
		rec = postBridge(map[string]any{"token": token, "type": "open_link", "url": badURL, "userActivated": true})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad url %q status = %d, want 400", badURL, rec.Code)
		}
	}

	// Valid set_state object passes; array and oversized state rejected.
	rec = postBridge(map[string]any{"token": token, "type": "set_state", "state": map[string]any{"env": "prod", "n": 42}})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid set_state status = %d, want 200", rec.Code)
	}
	rec = postBridge(map[string]any{"token": token, "type": "set_state", "state": []int{1, 2, 3}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("array set_state status = %d, want 400", rec.Code)
	}
	rec = postBridge(map[string]any{"token": token, "type": "set_state", "state": map[string]any{"big": strings.Repeat("a", visual.MaxUIStateBytes+10)}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized set_state status = %d, want 400", rec.Code)
	}

	// Oversized request body (> 32 KiB) rejected.
	huge := bytes.Repeat([]byte("x"), 33*1024)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "novavisual://v/vis-bridge/bridge", bytes.NewReader(huge)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", rec.Code)
	}

	// Invalid token rejected with 403.
	rec = postBridge(map[string]any{"token": "bad-token", "type": "resize", "height": 300})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad token status = %d, want 403", rec.Code)
	}

	// CallerPage verification rejects mismatched page when BindPage is set.
	h.BindPage(token, &mygo.Page{})
	rec = postBridge(map[string]any{"token": token, "type": "resize", "height": 300})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("mismatched CallerPage status = %d, want 403", rec.Code)
	}
}

func TestThemeTokensAccentForegroundContrast(t *testing.T) {
	for _, tc := range []struct {
		name string
		pal  theme.Palette
	}{
		{name: "dark", pal: theme.DarkPalette(style.Color{})},
		{name: "light", pal: theme.LightPalette(style.Color{})},
	} {
		tokens := visuals.ThemeTokensFromPalette(tc.pal)
		ratio := visual.ContrastRatio(tokens.AccentInk, tokens.Accent)
		if ratio < 3.0 {
			t.Fatalf("%s: ContrastRatio(AccentInk=%s, Accent=%s) = %.2f, want >= 3.0", tc.name, tokens.AccentInk.Hex(), tokens.Accent.Hex(), ratio)
		}
	}
}
