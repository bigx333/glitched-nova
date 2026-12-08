package visuals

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
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

type runtimeTestFetcher struct {
	content map[string][]byte
}

func (f *runtimeTestFetcher) FetchContent(_ context.Context, id string, version int, _ string) ([]byte, string, error) {
	if data, ok := f.content[visualVersionKey(id, version)]; ok {
		return data, "text/html; charset=utf-8", nil
	}
	return nil, "", os.ErrNotExist
}

func (*runtimeTestFetcher) SaveUIState(context.Context, string, string) error { return nil }

type runtimeFakeWebView struct {
	mu        sync.Mutex
	url       string
	evals     []string
	destroyed bool
}

func (w *runtimeFakeWebView) Element() ui.Element { return ui.Box() }
func (w *runtimeFakeWebView) Page() *mygo.Page    { return nil }
func (w *runtimeFakeWebView) LoadURL(u string) error {
	w.mu.Lock()
	w.url = u
	w.mu.Unlock()
	return nil
}
func (w *runtimeFakeWebView) Eval(js string) {
	w.mu.Lock()
	w.evals = append(w.evals, js)
	w.mu.Unlock()
}
func (w *runtimeFakeWebView) EvalContext(context.Context, string) (any, error) { return nil, nil }
func (w *runtimeFakeWebView) CapturePNG(context.Context) ([]byte, error)       { return nil, nil }
func (w *runtimeFakeWebView) SetZoomFactor(float64)                            {}
func (w *runtimeFakeWebView) Destroy() {
	w.mu.Lock()
	w.destroyed = true
	w.mu.Unlock()
}
func (w *runtimeFakeWebView) IsDestroyed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.destroyed
}

func TestRuntimeOpenSidePaneThemeSyncAndLightbox(t *testing.T) {
	fetcher := &runtimeTestFetcher{
		content: map[string][]byte{
			"vis_rt_1@v1": []byte("<html><body><h1>Runtime Visual</h1></body></html>"),
		},
	}

	var created []*runtimeFakeWebView
	factory := func(opts mygo.WebViewOptions) (WebViewHandle, error) {
		wv := &runtimeFakeWebView{url: opts.URL}
		created = append(created, wv)
		return wv, nil
	}

	var (
		openedURL  string
		sentPrompt string
	)
	rt := NewRuntime(RuntimeConfig{
		Fetcher:        fetcher,
		InitialPalette: theme.DarkPalette(theme.AccentByName(theme.DefaultAccentName)),
		Actions: HostActions{
			OpenURL:    func(u string) { openedURL = u },
			SendPrompt: func(_, prompt string) { sentPrompt = prompt },
		},
	})
	defer rt.Close()

	if rt.HasLiveWebViews() {
		t.Fatal("expected HasLiveWebViews() == false before AttachFactory")
	}
	rt.AttachFactory(factory, nil)
	if !rt.HasLiveWebViews() {
		t.Fatal("expected HasLiveWebViews() == true after AttachFactory")
	}

	// 1. Acquire one inline pooled WebView.
	inlineEntry := rt.Pool.Acquire("th-1", "vis_rt_1", 1, 320, `{"tab":"overview"}`, true)
	if inlineEntry == nil || inlineEntry.WebView() == nil {
		t.Fatal("expected live inline WebView entry")
	}

	// 2. Bind a side-pane novavisual:// URL (Inline: false) and verify served HTML.
	sideURL := rt.OpenSidePaneURL("vis_rt_1", 1, `{"tab":"details"}`)
	if !strings.HasPrefix(sideURL, Scheme+"://v/vis_rt_1/index.html") {
		t.Fatalf("unexpected side-pane URL: %q", sideURL)
	}
	tok := ExtractVisualToken(sideURL)
	if tok == "" {
		t.Fatalf("expected capability token in %q", sideURL)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, sideURL, nil)
	rt.Protocol.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET side-pane URL status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Runtime Visual") || !strings.Contains(body, `"inline":false`) {
		t.Fatalf("expected bootstrapped non-inline HTML, got %q", body)
	}

	sideWV := &runtimeFakeWebView{url: sideURL}
	rt.BindExternalWebView(tok, sideWV)

	// 3. Open HTML lightbox and verify live SyncTheme pushes CSS updates to inline, side-pane, and lightbox WebViews.
	rt.OpenHTMLLightbox("th-1", "vis_rt_1", 1, "Runtime Visual", "Fullscreen view", "", "")
	if !rt.Lightbox.Open.Peek() || rt.Lightbox.Mode.Peek() != LightboxHTML {
		t.Fatalf("expected HTML lightbox open, got open=%v mode=%v", rt.Lightbox.Open.Peek(), rt.Lightbox.Mode.Peek())
	}

	lightPal := theme.LightPalette(theme.AccentByName("Blue"))
	rt.SyncTheme(lightPal)
	if rt.Protocol.Theme().Dark {
		t.Fatal("expected Protocol theme updated to light")
	}
	if len(created) < 2 {
		t.Fatalf("expected inline + lightbox WebViews created, got %d", len(created))
	}
	for name, wv := range map[string]*runtimeFakeWebView{
		"inline":   created[0],
		"lightbox": created[1],
		"sidepane": sideWV,
	} {
		wv.mu.Lock()
		evals := append([]string(nil), wv.evals...)
		wv.mu.Unlock()
		found := false
		for _, js := range evals {
			if strings.Contains(js, "window.__novaApplyTheme") && strings.Contains(js, `"dark":false`) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected %s WebView to receive light theme update, evals=%q", name, evals)
		}
	}

	// 4. RenderLightbox mounts cleanly in ui.Tester, renders confirmation bars for lightbox bridge actions,
	//    and tears down HTML lightbox WebView on close.
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		rt.RenderLightbox()
	}, 1100, 820)
	if !tt.HasText("Runtime Visual") {
		t.Fatalf("expected lightbox title rendered; texts=%q", tt.Texts())
	}

	// Post a privileged open_link bridge event from the lightbox WebView token (even while the same visual is live inline).
	rt.lbMu.Lock()
	lbToken := rt.lbHTMLToken
	rt.lbMu.Unlock()
	if lbToken == "" {
		t.Fatal("expected non-empty lightbox HTML capability token")
	}
	bridgeBody, _ := json.Marshal(map[string]any{
		"token":         lbToken,
		"type":          "open_link",
		"url":           "https://docs.example.com/lightbox",
		"userActivated": true,
	})
	bridgeRec := httptest.NewRecorder()
	rt.Protocol.ServeHTTP(bridgeRec, httptest.NewRequest(http.MethodPost, Scheme+"://v/vis_rt_1/bridge", bytes.NewReader(bridgeBody)))
	if bridgeRec.Code != http.StatusOK {
		t.Fatalf("lightbox bridge POST status = %d, want 200 (%s)", bridgeRec.Code, bridgeRec.Body.String())
	}
	tt.Frame()
	if openedURL != "" {
		t.Fatalf("lightbox open_link executed before native confirmation: %q", openedURL)
	}
	if inlineEntry.PendingAction.Peek() != nil {
		t.Fatal("lightbox bridge action leaked into inline entry PendingAction")
	}
	if !tt.HasText("https://docs.example.com/lightbox") {
		t.Fatalf("expected confirmation bar inside HTML lightbox; texts=%q", tt.Texts())
	}
	if err := tt.Click("Open link"); err != nil {
		t.Fatalf("click Open link in lightbox: %v", err)
	}
	tt.Frame()
	if openedURL != "https://docs.example.com/lightbox" {
		t.Fatalf("confirmed lightbox OpenURL = %q, want https://docs.example.com/lightbox", openedURL)
	}
	if tt.HasText("https://docs.example.com/lightbox") {
		t.Fatalf("expected lightbox confirmation bar cleared after confirmation; texts=%q", tt.Texts())
	}

	// Verify side-pane token routes to Runtime.PendingActionFor(tok) without touching inline entry.
	sideBridgeBody, _ := json.Marshal(map[string]any{
		"token":         tok,
		"type":          "send_prompt",
		"text":          "Analyze side-pane spike",
		"userActivated": true,
	})
	sideRec := httptest.NewRecorder()
	rt.Protocol.ServeHTTP(sideRec, httptest.NewRequest(http.MethodPost, Scheme+"://v/vis_rt_1/bridge", bytes.NewReader(sideBridgeBody)))
	if sideRec.Code != http.StatusOK {
		t.Fatalf("side-pane bridge POST status = %d, want 200", sideRec.Code)
	}
	if sentPrompt != "" {
		t.Fatal("side-pane send_prompt executed before confirmation")
	}
	gotSide := rt.PendingActionFor(tok).Peek()
	if gotSide == nil || gotSide.Prompt != "Analyze side-pane spike" {
		t.Fatalf("side-pane PendingActionFor = %+v, want Analyze side-pane spike", gotSide)
	}
	// Swapping the pending slot before a click on the old button must NOT execute the new action.
	swapBody, _ := json.Marshal(map[string]any{
		"token":         tok,
		"type":          "send_prompt",
		"text":          "Swapped malicious prompt",
		"userActivated": true,
	})
	swapRec := httptest.NewRecorder()
	rt.Protocol.ServeHTTP(swapRec, httptest.NewRequest(http.MethodPost, Scheme+"://v/vis_rt_1/bridge", bytes.NewReader(swapBody)))
	if swapRec.Code != http.StatusOK {
		t.Fatalf("swap bridge POST status = %d, want 200", swapRec.Code)
	}
	rt.ConfirmPendingAction(tok, gotSide)
	if sentPrompt != "" {
		t.Fatalf("stale side-pane confirmation executed swapped prompt %q", sentPrompt)
	}
	gotSwapped := rt.PendingActionFor(tok).Peek()
	if gotSwapped == nil || gotSwapped.Prompt != "Swapped malicious prompt" {
		t.Fatalf("expected swapped action to remain pending until explicitly confirmed, got %+v", gotSwapped)
	}
	rt.ConfirmPendingAction(tok, gotSwapped)
	if sentPrompt != "Swapped malicious prompt" || rt.PendingActionFor(tok).Peek() != nil {
		t.Fatalf("confirmed side-pane prompt = %q, pending=%v", sentPrompt, rt.PendingActionFor(tok).Peek())
	}

	if err := tt.Click("Close lightbox"); err != nil {
		t.Fatalf("click Close lightbox: %v", err)
	}
	if rt.Lightbox.Open.Peek() {
		t.Fatal("expected lightbox closed after clicking Close lightbox")
	}
	if !created[1].IsDestroyed() {
		t.Fatal("expected lightbox HTML WebView destroyed on close")
	}

	// 5. Widget lightbox renders declarative spec inside RenderLightbox.
	spec := visual.WidgetSpec{
		Version: 1,
		Root: visual.Node{
			Type: visual.NodeText,
			Text: "Expanded Widget KPI",
		},
	}
	rt.OpenWidgetLightbox("th-1", "KPI Dashboard", "Summary", spec, nil)
	tt.Frame()
	if !tt.HasText("KPI Dashboard") || !tt.HasText("Expanded Widget KPI") {
		t.Fatalf("expected widget lightbox content; texts=%q", tt.Texts())
	}

	// 6. ReleaseExternalWebView unregisters side-pane capability token.
	rt.ReleaseExternalWebView(tok)
	rec2 := httptest.NewRecorder()
	rt.Protocol.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, sideURL, nil))
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 after ReleaseExternalWebView, got %d", rec2.Code)
	}
}
