package visuals_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

func makeTestPNG(t *testing.T, w, h int, col color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, col)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

type fakeWebView struct {
	mu          sync.Mutex
	id          string
	opts        mygo.WebViewOptions
	loadedURLs  []string
	evals       []string
	zoom        float64
	destroyed   bool
	pngBytes    []byte
	evalHandler func(ctx context.Context, js string) (any, error)
	onDestroy   func()
}

func (f *fakeWebView) Element() ui.Element {
	return ui.Box().Key("fake-wv-" + f.id).Label("WebView " + f.id)
}

func (f *fakeWebView) Page() *mygo.Page { return nil }

func (f *fakeWebView) LoadURL(u string) error {
	f.mu.Lock()
	f.loadedURLs = append(f.loadedURLs, u)
	f.mu.Unlock()
	return nil
}

func (f *fakeWebView) Eval(js string) {
	f.mu.Lock()
	f.evals = append(f.evals, js)
	f.mu.Unlock()
}

func (f *fakeWebView) EvalContext(ctx context.Context, js string) (any, error) {
	f.mu.Lock()
	fn := f.evalHandler
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, js)
	}
	return nil, nil
}

func (f *fakeWebView) CapturePNG(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pngBytes, nil
}

func (f *fakeWebView) SetZoomFactor(factor float64) {
	f.mu.Lock()
	f.zoom = factor
	f.mu.Unlock()
}

func (f *fakeWebView) Destroy() {
	f.mu.Lock()
	already := f.destroyed
	f.destroyed = true
	cb := f.onDestroy
	f.mu.Unlock()
	if !already && cb != nil {
		cb()
	}
}

func (f *fakeWebView) IsDestroyed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.destroyed
}

func (f *fakeWebView) lastEval() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.evals) == 0 {
		return ""
	}
	return f.evals[len(f.evals)-1]
}

func (f *fakeWebView) urls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.loadedURLs...)
}

func assertCleanTester(t *testing.T, tester *ui.Tester) {
	t.Helper()
	if got := tester.Untracked(); len(got) > 0 {
		t.Fatalf("unexpected untracked signal reads: %v", got)
	}
	if got := tester.OwnedWrites(); len(got) > 0 {
		t.Fatalf("unexpected owned signal writes: %v", got)
	}
	if got := tester.StaticEffects(); len(got) > 0 {
		t.Fatalf("unexpected static effects: %v", got)
	}
	if got := tester.StoreWrites(); len(got) > 0 {
		t.Fatalf("unexpected store writes: %v", got)
	}
}

func TestPoolLRUEvictionHeightCacheAndInPlaceReload(t *testing.T) {
	samplePNG := makeTestPNG(t, 4, 4, color.RGBA{R: 139, G: 124, B: 246, A: 255})
	fetcher := newStubFetcher()
	proto := visuals.NewProtocolHandler(fetcher, visuals.ThemeTokensFromPalette(theme.DarkPalette(style.Color{})), nil)

	var created []*fakeWebView
	var mu sync.Mutex
	factory := func(opts mygo.WebViewOptions) (visuals.WebViewHandle, error) {
		mu.Lock()
		defer mu.Unlock()
		fw := &fakeWebView{
			id:         string(rune('A' + len(created))),
			opts:       opts,
			loadedURLs: []string{opts.URL},
			pngBytes:   samplePNG,
		}
		created = append(created, fw)
		return fw, nil
	}

	pool := visuals.NewPool(visuals.PoolConfig{
		Protocol:           proto,
		Fetcher:            fetcher,
		Factory:            factory,
		MaxLive:            2,
		PosterCaptureDelay: 10 * time.Millisecond,
		StateSaveDebounce:  15 * time.Millisecond,
	})
	defer pool.Close()

	e1 := pool.Acquire("t1", "vis-1", 1, 300, "", true)
	e2 := pool.Acquire("t1", "vis-2", 1, 320, "", true)
	if pool.LiveCount() != 2 {
		t.Fatalf("LiveCount = %d, want 2", pool.LiveCount())
	}

	// Verify MyGo security and inline scrolling options on created WebViews.
	mu.Lock()
	wv1 := created[0]
	mu.Unlock()
	if !wv1.opts.Transparent || !wv1.opts.ScrollToContainer || !wv1.opts.Page.Untrusted {
		t.Fatalf("unexpected WebViewOptions: %+v", wv1.opts)
	}

	// Measure height for vis-1 and wait briefly for lazy PNG poster capture.
	pool.HandleBridgeEvent(visuals.BridgeEvent{VisualID: "vis-1", ThreadID: "t1", Version: 1, Type: "resize", Height: 540})
	if got := e1.Height.Peek(); got != 540 {
		t.Fatalf("e1 height = %v, want 540", got)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, ok := pool.CachedPoster("vis-1", 1); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, ok := pool.CachedPoster("vis-1", 1); !ok {
		t.Fatal("expected lazy PNG poster to be captured for vis-1")
	}

	// In-place v1 -> v2 reload on live vis-2 reuses the same WebView without destroying it.
	wv2Before := e2.WebView().(*fakeWebView)
	pool.Acquire("t1", "vis-2", 2, 320, "", true)
	if wv2Before.IsDestroyed() {
		t.Fatal("expected in-place v1->v2 reload not to destroy WebView")
	}
	urls := wv2Before.urls()
	if len(urls) < 2 || !strings.Contains(urls[len(urls)-1], "?v=2&") {
		t.Fatalf("expected LoadURL with v=2, got %v", urls)
	}

	// Acquiring vis-3 evicts least-recently-used vis-1 (since vis-2 was touched).
	e3 := pool.Acquire("t1", "vis-3", 1, 280, "", true)
	if e3.WebView() == nil || pool.LiveCount() != 2 {
		t.Fatalf("expected vis-3 active and LiveCount=2, got %d", pool.LiveCount())
	}
	if !wv1.IsDestroyed() || e1.WebView() != nil || e1.Active.Peek() {
		t.Fatal("expected vis-1 WebView to be evicted and destroyed")
	}

	// Re-acquiring vis-1 preserves its cached 540px height across remount.
	reacquired := pool.Acquire("t1", "vis-1", 1, 200, "", true)
	if got := reacquired.Height.Peek(); got != 540 {
		t.Fatalf("remounted vis-1 height = %v, want cached 540", got)
	}

	// Evict vis-1 again by acquiring vis-4, mount evicted vis-1 in Tester, and click Activate.
	_ = pool.Acquire("t1", "vis-4", 1, 260, "", true)
	_ = pool.Acquire("t1", "vis-5", 1, 260, "", true)
	if e1.WebView() != nil {
		t.Fatal("expected vis-1 to be evicted after acquiring vis-4 and vis-5")
	}
	tester := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderHTMLBody("evicted-html", e1, pool)
	}, 720, 600)
	if !tester.HasText("Activate interactive view") {
		t.Fatalf("expected evicted poster activate button, texts=%v", tester.Texts())
	}
	if err := tester.Click("Activate interactive view"); err != nil {
		t.Fatalf("click Activate interactive view: %v", err)
	}
	tester.Frame()
	if e1.WebView() == nil || !e1.Active.Peek() {
		t.Fatal("expected clicking Activate interactive view to reactivate vis-1")
	}
	if tester.HasText("Activate interactive view") {
		t.Fatalf("expected poster overlay hidden once vis-1 is active, texts=%v", tester.Texts())
	}
	assertCleanTester(t, tester)
}

func TestPoolBridgeEventsConfirmationAndSyncTheme(t *testing.T) {
	fetcher := newStubFetcher()
	proto := visuals.NewProtocolHandler(fetcher, visuals.ThemeTokensFromPalette(theme.DarkPalette(style.Color{})), nil)

	var (
		sentThread, sentPrompt string
		openedFile             string
		openedLine             int
		openedURL              string
		copiedText             string
		toastTitle             string
		created                []*fakeWebView
	)

	pool := visuals.NewPool(visuals.PoolConfig{
		Protocol: proto,
		Fetcher:  fetcher,
		Factory: func(opts mygo.WebViewOptions) (visuals.WebViewHandle, error) {
			fw := &fakeWebView{id: "confirm", opts: opts}
			created = append(created, fw)
			return fw, nil
		},
		Actions: visuals.HostActions{
			SendPrompt:  func(threadID, prompt string) { sentThread, sentPrompt = threadID, prompt },
			OpenFile:    func(_ string, path string, line int) { openedFile, openedLine = path, line },
			OpenURL:     func(u string) { openedURL = u },
			CopyText:    func(s string) { copiedText = s },
			NotifyToast: func(title, _ string) { toastTitle = title },
		},
		PosterCaptureDelay: -1,
		StateSaveDebounce:  15 * time.Millisecond,
	})
	defer pool.Close()

	// Connect ProtocolHandler bridge events to Pool so real POST /bridge calls are exercised end-to-end.
	proto.SetBridgeHandler(pool.HandleBridgeEvent)

	entry := pool.Acquire("thread-7", "vis-confirm", 1, 260, "", true)
	tok := entry.Token()

	postBridge := func(payload map[string]any) {
		t.Helper()
		payload["token"] = tok
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal bridge payload: %v", err)
		}
		rec := httptest.NewRecorder()
		proto.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "novavisual://v/vis-confirm/bridge", bytes.NewReader(raw)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /bridge status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
	}

	tester := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderHTMLBody("html-test", entry, pool)
	}, 720, 460)

	// Privileged actions via POST /bridge MUST require native confirmation even when userActivated: true.
	postBridge(map[string]any{"type": "open_file", "path": "main.go", "line": 42, "userActivated": true})
	tester.Frame()
	if openedFile != "" {
		t.Fatalf("open_file executed before native confirmation: %q", openedFile)
	}
	if !tester.HasText("main.go:42") {
		t.Fatalf("expected open_file confirmation bar, texts=%v", tester.Texts())
	}
	if err := tester.Click("Open file"); err != nil {
		t.Fatalf("click Open file: %v", err)
	}
	tester.Frame()
	if openedFile != "main.go" || openedLine != 42 {
		t.Fatalf("confirmed open_file = (%q, %d), want (main.go, 42)", openedFile, openedLine)
	}

	postBridge(map[string]any{"type": "open_link", "url": "https://example.com", "userActivated": true})
	tester.Frame()
	if openedURL != "" {
		t.Fatalf("open_link executed before native confirmation: %q", openedURL)
	}
	if !tester.HasText("https://example.com") {
		t.Fatalf("expected open_link confirmation bar, texts=%v", tester.Texts())
	}
	if err := tester.Click("Open link"); err != nil {
		t.Fatalf("click Open link: %v", err)
	}
	tester.Frame()
	if openedURL != "https://example.com" {
		t.Fatalf("confirmed open_link = %q, want https://example.com", openedURL)
	}

	postBridge(map[string]any{"type": "copy", "text": "copied-value", "userActivated": true})
	tester.Frame()
	if copiedText != "" || toastTitle != "" {
		t.Fatalf("copy executed before native confirmation: copy=%q toast=%q", copiedText, toastTitle)
	}
	if !tester.HasText("copied-value") {
		t.Fatalf("expected copy confirmation bar, texts=%v", tester.Texts())
	}
	if err := tester.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	tester.Frame()
	if copiedText != "copied-value" || toastTitle != "Copied" {
		t.Fatalf("confirmed copy = (%q, %q), want (copied-value, Copied)", copiedText, toastTitle)
	}

	// set_state debounces and persists through ArtifactFetcher.
	postBridge(map[string]any{"type": "set_state", "state": map[string]any{"filter": "errors"}})
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		if saved, ok := fetcher.savedState("vis-confirm"); ok && saved == `{"filter":"errors"}` {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if saved, ok := fetcher.savedState("vis-confirm"); !ok || saved != `{"filter":"errors"}` {
		t.Fatalf("saved state = %q (%v), want {\"filter\":\"errors\"}", saved, ok)
	}

	// SyncTheme pushes window.__novaApplyTheme to every live WebView.
	pool.SyncTheme(theme.LightPalette(style.Hex("#f97316")))
	if !strings.Contains(created[0].lastEval(), "__novaApplyTheme") || !strings.Contains(created[0].lastEval(), "#f97316") {
		t.Fatalf("expected SyncTheme Eval push, got %q", created[0].lastEval())
	}

	// send_prompt requires explicit click on native inline confirmation bar; Dismiss cancels cleanly.
	postBridge(map[string]any{"type": "send_prompt", "text": "Optimize the hot SQL query", "userActivated": true})
	tester.Frame()
	if sentPrompt != "" {
		t.Fatal("send_prompt must not execute before user clicks Send")
	}
	if !tester.HasText("Optimize the hot SQL query") {
		t.Fatalf("expected prompt preview in confirmation bar, texts=%v", tester.Texts())
	}

	if err := tester.Click("Dismiss"); err != nil {
		t.Fatalf("click Dismiss: %v", err)
	}
	tester.Frame()
	if sentPrompt != "" || tester.HasText("Optimize the hot SQL query") {
		t.Fatal("expected Dismiss to cancel confirmation bar without sending prompt")
	}

	postBridge(map[string]any{"type": "send_prompt", "text": "Run benchmarks now", "userActivated": true})
	tester.Frame()
	if err := tester.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	tester.Frame()
	if sentThread != "thread-7" || sentPrompt != "Run benchmarks now" {
		t.Fatalf("confirmed prompt = (%q, %q), want (thread-7, Run benchmarks now)", sentThread, sentPrompt)
	}

	// Replacing a pending action before a stale confirmation arrives must never execute the replacement.
	openedURL = ""
	postBridge(map[string]any{"type": "copy", "text": "harmless"})
	staleAction := entry.PendingAction.Peek()
	if staleAction == nil || staleAction.Type != "copy" {
		t.Fatalf("expected pending copy action, got %+v", staleAction)
	}
	postBridge(map[string]any{"type": "open_link", "url": "https://attacker.example"})
	pool.ConfirmAction("vis-confirm", staleAction)
	if openedURL != "" {
		t.Fatalf("stale confirmation executed swapped open_link %q", openedURL)
	}
	if cur := entry.PendingAction.Peek(); cur == nil || cur.URL != "https://attacker.example" {
		t.Fatalf("expected swapped action to stay pending, got %+v", cur)
	}
	pool.DismissAction("vis-confirm")
	tester.Frame()
	assertCleanTester(t, tester)
}

func TestPreviewHostSerializationTimeoutAndCleanup(t *testing.T) {
	samplePNG := makeTestPNG(t, 8, 8, color.RGBA{R: 20, G: 184, B: 166, A: 255})
	proto := visuals.NewProtocolHandler(newStubFetcher(), visuals.ThemeTokensFromPalette(theme.DarkPalette(style.Color{})), nil)

	var (
		inFlight      atomic.Int32
		maxConcurrent atomic.Int32
		createdMu     sync.Mutex
		created       []*fakeWebView
		blockReady    atomic.Bool
		evalErrMode   atomic.Bool
		capturedJS    atomic.Value
	)

	host := visuals.NewPreviewHost(visuals.PreviewHostConfig{
		Protocol: proto,
		Factory: func(opts mygo.WebViewOptions) (visuals.WebViewHandle, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			var polls atomic.Int32
			fw := &fakeWebView{
				id:        "preview",
				opts:      opts,
				pngBytes:  samplePNG,
				onDestroy: func() { inFlight.Add(-1) },
				evalHandler: func(_ context.Context, js string) (any, error) {
					capturedJS.Store(js)
					if evalErrMode.Load() {
						return nil, errors.New("SyntaxError: unexpected token")
					}
					if blockReady.Load() {
						return map[string]any{"ready": false}, nil
					}
					if polls.Add(1) == 1 {
						return map[string]any{"ready": false}, nil
					}
					return map[string]any{
						"ready":           true,
						"contentHeight":   float64(640),
						"consoleMessages": []any{"warn: minor"},
					}, nil
				},
			}
			createdMu.Lock()
			created = append(created, fw)
			createdMu.Unlock()
			return fw, nil
		},
		Timeout:      250 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
		PaintWait:    10 * time.Millisecond,
	})

	// Mount RenderHost in Tester to verify zero reactivity issues when idle.
	tester := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		host.RenderHost()
	}, 800, 600)
	assertCleanTester(t, tester)

	// Two concurrent preview requests must serialize cleanly.
	var wg sync.WaitGroup
	outs := make([]*visuals.PreviewOutput, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			outs[idx], errs[idx] = host.RenderPreview(context.Background(), "<h1>Test</h1>", 728, "light", theme.DarkPalette(style.Color{}))
		}(i)
	}
	wg.Wait()

	for i := range 2 {
		if errs[i] != nil {
			t.Fatalf("preview[%d] error: %v", i, errs[i])
		}
		if outs[i].CapturedHeight != 640 || outs[i].Width != 728 || len(outs[i].PNG) == 0 {
			t.Fatalf("preview[%d] unexpected output: %+v", i, outs[i])
		}
		if len(outs[i].ConsoleMessages) != 1 || outs[i].ConsoleMessages[0] != "warn: minor" {
			t.Fatalf("preview[%d] console = %v", i, outs[i].ConsoleMessages)
		}
	}
	if maxConcurrent.Load() != 1 {
		t.Fatalf("max concurrent preview WebViews = %d, want 1", maxConcurrent.Load())
	}

	createdMu.Lock()
	for i, fw := range created {
		if !fw.IsDestroyed() {
			t.Fatalf("preview WebView[%d] leaked (not destroyed)", i)
		}
		if !fw.opts.Page.Untrusted {
			t.Fatalf("preview WebView[%d] must set Untrusted=true", i)
		}
		if fw.opts.Page.BackgroundThrottling != mygo.ThrottlingOff {
			t.Fatalf("preview WebView[%d] must set BackgroundThrottling=ThrottlingOff, got %v", i, fw.opts.Page.BackgroundThrottling)
		}
		if previewID := extractPreviewID(fw.opts.URL); previewID != "" && proto.HasPreview(previewID) {
			t.Fatalf("preview %q still registered after RenderPreview completed", previewID)
		}
	}
	createdMu.Unlock()

	// Timeout returns error and still destroys WebView and unregisters ephemeral preview.
	blockReady.Store(true)
	_, err := host.RenderPreview(context.Background(), "<h1>Hang</h1>", 728, "dark", theme.DarkPalette(style.Color{}))
	if err == nil {
		t.Fatal("expected timeout error when preview never settles")
	}
	createdMu.Lock()
	last := created[len(created)-1]
	createdMu.Unlock()
	if !last.IsDestroyed() {
		t.Fatal("expected timed-out preview WebView to be destroyed")
	}
	if previewID := extractPreviewID(last.opts.URL); previewID != "" && proto.HasPreview(previewID) {
		t.Fatalf("timed-out preview %q still registered in ProtocolHandler", previewID)
	}

	// Eval error during waitForMetrics is surfaced in the timeout error instead of swallowed.
	evalErrMode.Store(true)
	_, evalTimeoutErr := host.RenderPreview(context.Background(), "<h1>Err</h1>", 728, "dark", theme.DarkPalette(style.Color{}))
	if evalTimeoutErr == nil || !errors.Is(evalTimeoutErr, context.DeadlineExceeded) || !strings.Contains(evalTimeoutErr.Error(), "last eval err: SyntaxError: unexpected token") {
		t.Fatalf("expected timeout error with last eval err, got %v", evalTimeoutErr)
	}
	evalErrMode.Store(false)

	// Verify previewMetricsPollJS is wrapped as an IIFE expression with setTimeout RAF fallback and parses cleanly.
	pollJS, _ := capturedJS.Load().(string)
	trimmedJS := strings.TrimSpace(pollJS)
	if !strings.HasPrefix(trimmedJS, "(function()") || !strings.HasSuffix(trimmedJS, "})()") {
		t.Fatalf("previewMetricsPollJS must be an IIFE expression, got: %q", trimmedJS)
	}
	if !strings.Contains(trimmedJS, "setTimeout(") {
		t.Fatalf("previewMetricsPollJS must include setTimeout fallback alongside requestAnimationFrame")
	}
	if nodePath, err := exec.LookPath("node"); err == nil {
		// Validate both expression parsing (as mygo's evalExpr wraps it in `(\n%s\n)`) and setTimeout settlement without RAF firing.
		script := `
const pollSrc = process.argv[1];
const fn = new Function("return (\n" + pollSrc + "\n);");
global.document = { readyState: "complete" };
global.window = {
  __novaPreviewMetrics: () => ({ contentHeight: 412, consoleMessages: ["warn: ok"] }),
};
global.requestAnimationFrame = () => {}; // Simulate macOS RAF throttling on Opacity(0)
const first = fn();
if (!first || first.ready !== false) {
  console.error("expected first poll ready=false, got", first);
  process.exit(1);
}
setTimeout(() => {
  const second = fn();
  if (!second || second.ready !== true || second.contentHeight !== 412) {
    console.error("expected settled poll ready=true height=412, got", second);
    process.exit(2);
  }
}, 80);
`
		out, err := exec.Command(nodePath, "-e", script, trimmedJS).CombinedOutput()
		if err != nil {
			t.Fatalf("node verification of previewMetricsPollJS failed: %v (output=%s)", err, string(out))
		}
	}
}

func TestPreviewHostFlushesOccludedFrames(t *testing.T) {
	samplePNG := makeTestPNG(t, 8, 8, color.RGBA{R: 20, G: 184, B: 166, A: 255})
	proto := visuals.NewProtocolHandler(newStubFetcher(), visuals.ThemeTokensFromPalette(theme.DarkPalette(style.Color{})), nil)

	var flushes atomic.Int32
	host := visuals.NewPreviewHost(visuals.PreviewHostConfig{
		Protocol: proto,
		Factory: func(opts mygo.WebViewOptions) (visuals.WebViewHandle, error) {
			return &fakeWebView{
				id:       "occluded",
				opts:     opts,
				pngBytes: samplePNG,
				evalHandler: func(_ context.Context, _ string) (any, error) {
					if flushes.Load() == 0 {
						return map[string]any{"ready": false, "reason": "viewport", "iw": float64(0), "ih": float64(0)}, nil
					}
					return map[string]any{"ready": true, "contentHeight": float64(520)}, nil
				},
			}, nil
		},
		Timeout:      500 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
		PaintWait:    5 * time.Millisecond,
	})
	host.SetFrameFlusher(func() {
		flushes.Add(1)
	})

	out, err := host.RenderPreview(context.Background(), "<h1>Occluded</h1>", 760, "dark", theme.DarkPalette(style.Color{}))
	if err != nil {
		t.Fatalf("RenderPreview on occluded host failed: %v", err)
	}
	if out.CapturedHeight != 520 || len(out.PNG) == 0 {
		t.Fatalf("unexpected preview output: %+v", out)
	}
	if got := flushes.Load(); got < 2 {
		t.Fatalf("expected at least 2 frame flushes (initial placement + resize), got %d", got)
	}
}

type fallbackCapturingFetcher struct {
	mu           sync.Mutex
	seenFallback string
}

func (f *fallbackCapturingFetcher) FetchContent(_ context.Context, _ string, _ int, fallbackPath string) ([]byte, string, error) {
	f.mu.Lock()
	f.seenFallback = fallbackPath
	f.mu.Unlock()
	if fallbackPath == "/tmp/pre-acquire-fallback.html" {
		return []byte("<html><body><h1>Served From Fallback</h1></body></html>"), "text/html; charset=utf-8", nil
	}
	return nil, "", errors.New("missing fallback path")
}

func (*fallbackCapturingFetcher) SaveUIState(context.Context, string, string) error { return nil }

func TestPoolSetFallbackPathBeforeAcquire(t *testing.T) {
	fetcher := &fallbackCapturingFetcher{}
	proto := visuals.NewProtocolHandler(fetcher, visuals.ThemeTokensFromPalette(theme.DarkPalette(style.Color{})), nil)
	pool := visuals.NewPool(visuals.PoolConfig{
		Protocol: proto,
		Fetcher:  fetcher,
		Factory: func(opts mygo.WebViewOptions) (visuals.WebViewHandle, error) {
			return &fakeWebView{id: "fb", opts: opts, loadedURLs: []string{opts.URL}}, nil
		},
		PosterCaptureDelay: -1,
	})
	defer pool.Close()

	// Call SetFallbackPath BEFORE Acquire creates the LiveEntry.
	pool.SetFallbackPath("vis-fb", "/tmp/pre-acquire-fallback.html")
	entry := pool.Acquire("t-fb", "vis-fb", 1, 280, "", true)

	rec := httptest.NewRecorder()
	proto.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, entry.URL(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("initial load status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Served From Fallback") {
		t.Fatalf("expected fallback HTML content, got %q", rec.Body.String())
	}
	fetcher.mu.Lock()
	gotFallback := fetcher.seenFallback
	fetcher.mu.Unlock()
	if gotFallback != "/tmp/pre-acquire-fallback.html" {
		t.Fatalf("seen fallbackPath = %q, want /tmp/pre-acquire-fallback.html", gotFallback)
	}
}

func TestPoolPosterLRUEvictionClearsEvictedBitmap(t *testing.T) {
	samplePNG := makeTestPNG(t, 4, 4, color.RGBA{R: 56, G: 189, B: 248, A: 255})
	fetcher := newStubFetcher()
	proto := visuals.NewProtocolHandler(fetcher, visuals.ThemeTokensFromPalette(theme.DarkPalette(style.Color{})), nil)

	var uiMu sync.Mutex
	onUI := func(fn func()) {
		uiMu.Lock()
		defer uiMu.Unlock()
		fn()
	}

	pool := visuals.NewPool(visuals.PoolConfig{
		Protocol: proto,
		Fetcher:  fetcher,
		Factory: func(opts mygo.WebViewOptions) (visuals.WebViewHandle, error) {
			return &fakeWebView{id: opts.URL, opts: opts, pngBytes: samplePNG}, nil
		},
		OnUI:               onUI,
		MaxLive:            4,
		MaxPosters:         2,
		PosterCaptureDelay: 5 * time.Millisecond,
	})
	defer pool.Close()

	waitPoster := func(id string, wantCached bool) {
		t.Helper()
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			_, ok := pool.CachedPoster(id, 1)
			if ok == wantCached {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for CachedPoster(%q, 1) == %v", id, wantCached)
	}

	e1 := pool.Acquire("t1", "vis-p1", 1, 240, "", true)
	waitPoster("vis-p1", true)
	uiMu.Lock()
	hasBmp1 := e1.Poster.Peek() != nil
	uiMu.Unlock()
	if !hasBmp1 {
		t.Fatal("expected e1.Poster bitmap set after capture")
	}

	e2 := pool.Acquire("t1", "vis-p2", 1, 240, "", true)
	waitPoster("vis-p2", true)

	// Capturing a 3rd poster exceeds MaxPosters=2, evicting vis-p1 and clearing e1.Poster.
	e3 := pool.Acquire("t1", "vis-p3", 1, 240, "", true)
	waitPoster("vis-p3", true)
	waitPoster("vis-p1", false)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		uiMu.Lock()
		cleared := e1.Poster.Peek() == nil
		uiMu.Unlock()
		if cleared {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	uiMu.Lock()
	bmp1, bmp2, bmp3 := e1.Poster.Peek(), e2.Poster.Peek(), e3.Poster.Peek()
	uiMu.Unlock()
	if bmp1 != nil {
		t.Fatal("expected evicted e1.Poster bitmap to be cleared to nil")
	}
	if bmp2 == nil || bmp3 == nil {
		t.Fatalf("expected active poster bitmaps retained: bmp2=%v bmp3=%v", bmp2 != nil, bmp3 != nil)
	}
}

func extractPreviewID(rawURL string) string {
	const prefix = "novavisual://preview/"
	rest, ok := strings.CutPrefix(rawURL, prefix)
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	return id
}
