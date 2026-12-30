package thread_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

type testVisualFetcher struct {
	mu      sync.Mutex
	content map[string][]byte
	types   map[string]string
	saved   map[string]string
}

func (f *testVisualFetcher) FetchContent(_ context.Context, id string, version int, _ string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := id
	if data, ok := f.content[key]; ok {
		return data, f.types[key], nil
	}
	return nil, "", state.ErrBackendUnavailable
}

func (f *testVisualFetcher) SaveUIState(_ context.Context, id, uiStateJSON string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saved == nil {
		f.saved = make(map[string]string)
	}
	f.saved[id] = uiStateJSON
	return nil
}

type stubTimelineWebView struct {
	mu        sync.Mutex
	urls      []string
	destroyed bool
}

func (w *stubTimelineWebView) Element() ui.Element {
	return ui.Box().Children(func() { ui.Text("embedded-webview-stub") })
}
func (w *stubTimelineWebView) Page() *mygo.Page { return nil }
func (w *stubTimelineWebView) LoadURL(u string) error {
	w.mu.Lock()
	w.urls = append(w.urls, u)
	w.mu.Unlock()
	return nil
}
func (w *stubTimelineWebView) Eval(string)                                        {}
func (w *stubTimelineWebView) EvalContext(context.Context, string) (any, error)   { return nil, nil }
func (w *stubTimelineWebView) CapturePNG(context.Context) ([]byte, error)         { return nil, nil }
func (w *stubTimelineWebView) SetZoomFactor(float64)                              {}
func (w *stubTimelineWebView) Destroy()                                           { w.mu.Lock(); w.destroyed = true; w.mu.Unlock() }
func (w *stubTimelineWebView) IsDestroyed() bool                                  { w.mu.Lock(); defer w.mu.Unlock(); return w.destroyed }

func makeTestPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 80, G: 140, B: 230, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestTimelineShowVisualNativeWidgetAndInteraction(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "th-widget-1"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Widget Demo", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Show service metrics", CreatedAt: now, UpdatedAt: now},
	}

	spec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"region": "us-east"},
		Root: visual.Node{
			Type: visual.NodeColumn,
			Children: []visual.Node{
				{Type: visual.NodeText, Text: "Active region: {{region}}"},
				{
					Type: visual.NodeRow,
					Children: []visual.Node{
						{
							Type:   visual.NodeButton,
							Label:  "Switch to EU",
							Action: &visual.Action{Type: visual.ActionSet, StateKey: "region", Value: "eu-west"},
						},
						{
							Type:   visual.NodeButton,
							Label:  "Inspect config",
							Action: &visual.Action{Type: visual.ActionOpenFile, Path: "cmd/nova/gui.go", Line: 42},
						},
					},
				},
			},
		},
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("marshal widget spec: %v", err)
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{
			ID:            "ti-widget-1",
			ThreadID:      tid,
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "mcp__nova__show_visual",
			Title:         "show_visual",
			OutputPreview: `{"id":"vis_w_1","version":1,"kind":"widget_visual","visualKind":"widget","title":"Cluster Health","description":"Live regional status","spec":` + string(specJSON) + `}`,
			CreatedAt:     now,
		},
	}

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	for _, want := range []string{"Cluster Health", "Live regional status", "Active region: us-east", "Switch to EU"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in native inline widget; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("1 tool action") {
		t.Fatalf("expected show_visual broken out of ActivityCluster; texts=%q", tt.Texts())
	}

	// Click interactive set-state button and observe reactive update.
	if err := tt.Click("Switch to EU"); err != nil {
		t.Fatalf("click Switch to EU: %v", err)
	}
	if !tt.HasText("Active region: eu-west") {
		t.Fatalf("expected widget text updated to eu-west; texts=%q", tt.Texts())
	}

	// Click open_file action button and verify PaneFile opens at line 42.
	if err := tt.Click("Inspect config"); err != nil {
		t.Fatalf("click Inspect config: %v", err)
	}
	layout := st.LayoutForThread(tid)
	leaf := layout.Root.FindNode(layout.ActivePaneID)
	if leaf == nil || leaf.ActiveTab() == nil || leaf.ActiveTab().Kind != state.PaneFile || leaf.ActiveTab().Path != "cmd/nova/gui.go" {
		t.Fatalf("expected PaneFile cmd/nova/gui.go after widget open_file action, got leaf=%+v", leaf)
	}
	if gotLine := st.TakePendingFileLine(tid, leaf.ActiveTab().ID); gotLine != 42 {
		t.Fatalf("expected pending jump line 42, got %d", gotLine)
	}

	// Toggle source JSON viewer via chrome button.
	if err := tt.Click("View source"); err != nil {
		t.Fatalf("click View source: %v", err)
	}
	if !tt.HasText("WIDGET JSON") {
		t.Fatalf("expected WIDGET JSON source panel; texts=%q", tt.Texts())
	}
}

func TestTimelineHTMLRenderLivePoolInPlaceDedupAndSidePane(t *testing.T) {
	fetcher := &testVisualFetcher{
		content: map[string][]byte{
			"vis_pipe": []byte("<html><body><h1>Pipeline v2</h1></body></html>"),
		},
		types: map[string]string{"vis_pipe": "text/html; charset=utf-8"},
	}
	var created []*stubTimelineWebView
	rt := visuals.NewRuntime(visuals.RuntimeConfig{
		Fetcher: fetcher,
	})
	defer rt.Close()
	rt.AttachFactory(func(opts mygo.WebViewOptions) (visuals.WebViewHandle, error) {
		wv := &stubTimelineWebView{urls: []string{opts.URL}}
		created = append(created, wv)
		return wv, nil
	}, nil)

	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.VisualRuntime = rt
	tid := "th-html-live"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Live HTML", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Render pipeline", CreatedAt: now, UpdatedAt: now},
		{ID: "m2", ThreadID: tid, Role: protocol.RoleAssistant, Text: "v1 rendered", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)},
		{ID: "m3", ThreadID: tid, Role: protocol.RoleUser, Text: "Add latency labels", CreatedAt: now.Add(2 * time.Second), UpdatedAt: now.Add(2 * time.Second)},
		{ID: "m4", ThreadID: tid, Role: protocol.RoleAssistant, Text: "v2 refined", CreatedAt: now.Add(3 * time.Second), UpdatedAt: now.Add(3 * time.Second)},
	}
	// Two completed html_render items sharing id="vis_pipe" (v1 -> v2) must deduplicate to ONE entry showing v2.
	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{
			ID:            "ti-v1",
			ThreadID:      tid,
			MessageID:     "m2",
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "html_render",
			OutputPreview: `{"id":"vis_pipe","version":1,"kind":"html_visual","visualKind":"html","title":"Pipeline v1","description":"Initial draft","fileUrl":"file:///tmp/pipe.html"}`,
			CreatedAt:     now.Add(500 * time.Millisecond),
		},
		{
			ID:            "ti-v2",
			ThreadID:      tid,
			MessageID:     "m4",
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "html_render",
			OutputPreview: `{"id":"vis_pipe","version":2,"kind":"html_visual","visualKind":"html","title":"Pipeline v2","description":"With latency labels","fileUrl":"file:///tmp/pipe.html"}`,
			CreatedAt:     now.Add(2500 * time.Millisecond),
		},
	}

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	if tt.HasText("Pipeline v1") || tt.HasText("Initial draft") {
		t.Fatalf("expected superseded v1 deduplicated out of timeline; texts=%q", tt.Texts())
	}
	for _, want := range []string{"Pipeline v2", "v2", "With latency labels", "embedded-webview-stub"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in live inline HTML visual; texts=%q", want, tt.Texts())
		}
	}
	if len(created) != 1 {
		t.Fatalf("expected exactly 1 pooled WebView created for deduplicated vis_pipe, got %d", len(created))
	}

	// Open in side pane binds a novavisual:// URL on PanePreview.
	if err := tt.Click("Open in side pane"); err != nil {
		t.Fatalf("click Open in side pane: %v", err)
	}
	if !strings.HasPrefix(st.PreviewURLs[tid], visuals.Scheme+"://v/vis_pipe/index.html") {
		t.Fatalf("expected novavisual:// side-pane URL, got %q", st.PreviewURLs[tid])
	}
}

func TestTimelineShowImageGroupingSilentRetryAndHTMLPreview(t *testing.T) {
	pngBytes := makeTestPNGBytes(t, 120, 80)
	fetcher := &testVisualFetcher{
		content: map[string][]byte{
			"img_1": pngBytes,
			"img_2": pngBytes,
		},
		types: map[string]string{
			"img_1": "image/png",
			"img_2": "image/png",
		},
	}
	rt := visuals.NewRuntime(visuals.RuntimeConfig{Fetcher: fetcher})
	defer rt.Close()
	bmp, err := ui.DecodeBitmap(pngBytes)
	if err != nil {
		t.Fatalf("decode png: %v", err)
	}
	rt.Images.Put("img_1", 1, bmp)
	rt.Images.Put("img_2", 1, bmp)

	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.VisualRuntime = rt
	tid := "th-gallery-retry"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Gallery & Retries", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Show screenshots", CreatedAt: now, UpdatedAt: now},
	}

	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		// 1. html_preview must stay tucked inside ActivityCluster with label "Previewed visual".
		{
			ID:            "ti-preview-1",
			ThreadID:      tid,
			RunID:         "run-1",
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "mcp__nova__html_preview",
			Title:         "mcp__nova__html_preview",
			OutputPreview: `{"rendered":true,"width":728,"contentHeight":400}`,
			CreatedAt:     now.Add(1 * time.Millisecond),
		},
		// 2. Failed show_image superseded by a later successful show_image in the same RunID -> silently suppressed!
		{
			ID:           "ti-img-fail-suppressed",
			ThreadID:     tid,
			RunID:        "run-1",
			Kind:         protocol.TurnItemMCPTool,
			Phase:        protocol.TurnPhaseFailed,
			ToolName:     "show_image",
			InputSummary: `{"title":"Suppressed Broken Image"}`,
			Error:        "file not found: wrong.png",
			CreatedAt:    now.Add(2 * time.Millisecond),
		},
		// 3. Two consecutive completed show_image items -> grouped into ONE gallery tray!
		{
			ID:            "ti-img-1",
			ThreadID:      tid,
			RunID:         "run-1",
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "show_image",
			OutputPreview: `{"id":"img_1","version":1,"kind":"image_visual","visualKind":"image","title":"Before","width":120,"height":80,"contentType":"image/png"}`,
			CreatedAt:     now.Add(3 * time.Millisecond),
		},
		{
			ID:            "ti-img-2",
			ThreadID:      tid,
			RunID:         "run-1",
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "show_image",
			OutputPreview: `{"id":"img_2","version":1,"kind":"image_visual","visualKind":"image","title":"After","width":120,"height":80,"contentType":"image/png"}`,
			CreatedAt:     now.Add(4 * time.Millisecond),
		},
		// 4. Unrecovered failed html_render -> quiet single-line error visual row!
		{
			ID:           "ti-html-fail-unrecovered",
			ThreadID:     tid,
			RunID:        "run-2",
			Kind:         protocol.TurnItemMCPTool,
			Phase:        protocol.TurnPhaseFailed,
			ToolName:     "html_render",
			InputSummary: `{"title":"Broken Canvas"}`,
			Error:        "banned CSS unit 100vh detected",
			CreatedAt:    now.Add(5 * time.Millisecond),
		},
	}

	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	// Suppressed retry must NOT appear anywhere.
	if tt.HasText("Suppressed Broken Image") || tt.HasText("file not found: wrong.png") {
		t.Fatalf("expected superseded failed show_image silently suppressed; texts=%q", tt.Texts())
	}

	// Consecutive show_image items grouped into a single gallery caption "Before · After".
	if !tt.HasText("Before · After") {
		t.Fatalf("expected grouped multi-image gallery caption 'Before · After'; texts=%q", tt.Texts())
	}

	// Clicking a gallery image opens the fullscreen lightbox in gallery mode.
	if err := tt.Click("After"); err != nil {
		t.Fatalf("click After gallery tile: %v", err)
	}
	if !rt.Lightbox.Open.Peek() || rt.Lightbox.Mode.Peek() != visuals.LightboxImageGallery || rt.Lightbox.ImageIndex.Peek() != 1 {
		t.Fatalf("expected LightboxImageGallery open at index 1, got open=%v mode=%v idx=%d", rt.Lightbox.Open.Peek(), rt.Lightbox.Mode.Peek(), rt.Lightbox.ImageIndex.Peek())
	}

	// Unrecovered failed html_render shows quiet muted error row.
	if !tt.HasText("Broken Canvas") || !tt.HasText("· banned CSS unit 100vh detected") {
		t.Fatalf("expected quiet error visual row for unrecovered failure; texts=%q", tt.Texts())
	}

	// html_preview stays collapsed in ActivityCluster (1 tool action) and expands to "Previewed visual".
	if !tt.HasText("1 tool action") {
		t.Fatalf("expected html_preview tucked inside ActivityCluster; texts=%q", tt.Texts())
	}
	if err := tt.Click("1 tool action"); err != nil {
		t.Fatalf("expand ActivityCluster: %v", err)
	}
	if !tt.HasText("Previewed visual") {
		t.Fatalf("expected expanded html_preview label 'Previewed visual'; texts=%q", tt.Texts())
	}
}

// awayWidgetFetcher has a widget on a machine that is away at first.
type awayWidgetFetcher struct {
	mu   sync.Mutex
	why  error
	data []byte
}

func (f *awayWidgetFetcher) FetchContent(context.Context, string, int, string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data, "application/json", f.why
}

func (*awayWidgetFetcher) SaveUIState(context.Context, string, string) error { return nil }

// A widget whose machine is away says so, and "Try again" loads it.
func TestWidgetThatFailedIsRetried(t *testing.T) {
	const why = "build-box is asleep. Wake it, then try again."
	f := &awayWidgetFetcher{why: errors.New(why), data: []byte(`{"version":1,"root":{"type":"text","text":"Back again"}}`)}
	onUI := make(chan func(), 64)
	rt := visuals.NewRuntime(visuals.RuntimeConfig{Fetcher: f, OnUI: func(fn func()) { onUI <- fn }})
	defer rt.Close()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.VisualRuntime = rt
	tid, now := "th-away-widget", time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Away", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages[tid] = []protocol.Message{{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Show it", CreatedAt: now, UpdatedAt: now}}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{
		ID: "ti-1", ThreadID: tid, Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone, ToolName: "show_visual", CreatedAt: now,
		OutputPreview: `{"id":"vis_away","version":1,"kind":"widget_visual","visualKind":"widget","title":"Crew load"}`,
	}}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 980, 900)
	defer tt.Close()
	wait := func(text string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !strings.Contains(strings.Join(tt.Texts(), "\n"), text); time.Sleep(5 * time.Millisecond) {
			for len(onUI) > 0 {
				(<-onUI)()
			}
			tt.Frame()
			if time.Now().After(end) {
				t.Fatalf("no %q; texts=%q", text, tt.Texts())
			}
		}
	}
	wait(why)
	tt.Frame()
	f.mu.Lock()
	f.why = nil
	f.mu.Unlock()
	if err := tt.Click("Try again"); err != nil {
		t.Fatal(err)
	}
	wait("Back again")
}
