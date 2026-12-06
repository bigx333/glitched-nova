package panes

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/browse"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// annotatePage is a page whose overlay answers when the test says so, as
// the real one does when the user sends or cancels.
type annotatePage struct {
	events  browse.Events
	answers chan any
	shot    []byte

	mu       sync.Mutex
	ops      []string
	startCtx context.Context
}

func (f *annotatePage) LoadURL(string) error          { return nil }
func (f *annotatePage) LoadHTML(string)               {}
func (f *annotatePage) Reload()                       {}
func (f *annotatePage) Stop()                         {}
func (f *annotatePage) GoBack()                       {}
func (f *annotatePage) GoForward()                    {}
func (f *annotatePage) CanGoBack() bool               { return false }
func (f *annotatePage) CanGoForward() bool            { return false }
func (f *annotatePage) IsLoading() bool               { return false }
func (f *annotatePage) Close()                        {}
func (f *annotatePage) Show(c *ui.Context) ui.Element { return ui.Text(c, "page") }

func (f *annotatePage) CapturePage(context.Context) ([]byte, error) { return f.shot, nil }

func (f *annotatePage) EvalContext(ctx context.Context, js string) (any, error) {
	const prefix = "const args = "
	rest := js[strings.Index(js, prefix)+len(prefix):]
	var args struct{ Op string }
	if err := json.Unmarshal([]byte(rest[:strings.Index(rest, ";\n")]), &args); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.ops = append(f.ops, args.Op)
	if args.Op == "start" {
		f.startCtx = ctx
	}
	f.mu.Unlock()
	if args.Op != "start" {
		return true, nil
	}
	select {
	case v := <-f.answers:
		return v, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *annotatePage) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ops...)
}

func (f *annotatePage) started() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startCtx
}

func screenshot(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const submitAnswer = `{"status":"submit","annotation":{"url":"https://example.com/","title":"Example",
  "comment":"Fix this","viewport":{"width":800,"height":600},
  "elements":[{"selector":"h1","tag":"h1","html":"<h1>Example</h1>","rect":{"x":10,"y":10,"width":200,"height":40}}]}}`

type annotateHarness struct {
	t    *testing.T
	st   *state.AppState
	m    *Manager
	tt   *ui.Tester
	page *annotatePage
	br   *browserTab
}

func newAnnotateHarness(t *testing.T) *annotateHarness {
	t.Helper()
	h := &annotateHarness{t: t, st: state.NewAppState(nil), m: NewManager()}
	t.Cleanup(h.m.Close)
	h.m.SetBrowserOpener(func(u string, ev browse.Events) (browse.Page, error) {
		h.page = &annotatePage{events: ev, answers: make(chan any, 1), shot: screenshot(t, 1600, 1200)}
		return h.page, nil
	})
	tab := state.PaneTab{ID: "tab-br", Kind: state.PaneBrowser, Path: "https://example.com/", Closable: true}
	h.tt = ui.NewTester(func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		h.m.RenderPane(c, h.st, "t1", tab, "side", true)
	}, 1000, 700)
	h.tt.Frame()
	h.br = h.m.browserTabForPane("t1", tab.ID, tab.Path)
	if h.page == nil || h.br.page == nil {
		t.Fatal("browser pane opened no page")
	}
	return h
}

func (h *annotateHarness) click(label string) {
	h.t.Helper()
	if err := h.tt.Click(label); err != nil {
		h.t.Fatalf("click %q: %v", label, err)
	}
	h.tt.Frame()
}

func (h *annotateHarness) waitStarted() context.Context {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ctx := h.page.started(); ctx != nil {
			return ctx
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatal("the overlay was not started")
	return nil
}

func (h *annotateHarness) waitIdle() {
	h.t.Helper()
	waitFrames(h.t, h.tt, "annotation to end", func() bool { return !h.br.annotating })
}

func (h *annotateHarness) answer(raw string) {
	h.t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		h.t.Fatal(err)
	}
	h.page.answers <- v
}

func TestAnnotateToggleStartsAndStopsTheOverlay(t *testing.T) {
	h := newAnnotateHarness(t)
	if _, ok := h.tt.Find("Stop annotating"); ok {
		t.Fatal("toolbar shows Stop annotating before annotating")
	}

	h.click("Annotate")
	ctx := h.waitStarted()
	if !h.br.annotating {
		t.Fatal("Annotate did not turn annotating on")
	}
	if _, ok := h.tt.Find("Stop annotating"); !ok {
		t.Fatal("toolbar toggle doesn't show it is on")
	}

	h.click("Stop annotating")
	if h.br.annotating {
		t.Fatal("Stop annotating left annotating on")
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("stopping didn't cancel the overlay's wait")
	}
	waitFrames(t, h.tt, "the overlay to be closed", func() bool {
		ops := h.page.seen()
		return len(ops) > 0 && ops[len(ops)-1] == "stop"
	})
	if _, ok := h.tt.Find("Annotate"); !ok {
		t.Fatal("toolbar toggle doesn't show it is off")
	}
	// The stopped run ends with ctx's error, which is no failure to show.
	for range 20 {
		time.Sleep(10 * time.Millisecond)
		h.tt.Frame()
	}
	if len(h.st.Toasts) != 0 {
		t.Fatalf("stopping raised a toast: %+v", h.st.Toasts)
	}
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("a stopped annotation queued %+v", q)
	}
}

func TestAnnotateEscCancelsWithoutAddingToChat(t *testing.T) {
	h := newAnnotateHarness(t)
	h.click("Annotate")
	h.waitStarted()

	// Esc in the page: the overlay closes itself and answers cancel.
	h.answer(`{"status":"cancel"}`)
	h.waitIdle()

	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("a cancelled annotation queued %+v", q)
	}
	if len(h.st.Toasts) != 0 {
		t.Fatalf("cancel raised a toast: %+v", h.st.Toasts)
	}
	if _, ok := h.tt.Find("Annotate"); !ok {
		t.Fatal("toggle not back off after Esc")
	}
	// Annotate again starts a fresh overlay.
	h.click("Annotate")
	if !h.br.annotating {
		t.Fatal("couldn't annotate again after Esc")
	}
}

func TestAnnotateSendAddsBlockAndCropToChat(t *testing.T) {
	h := newAnnotateHarness(t)
	h.click("Annotate")
	h.waitStarted()
	h.answer(submitAnswer)
	h.waitIdle()

	q := h.st.TakeChatQuotes("t1")
	if len(q) != 1 || !q[0].Verbatim {
		t.Fatalf("queued %+v, want one verbatim block", q)
	}
	if !strings.Contains(q[0].Text, "```annotation\n") || !strings.Contains(q[0].Text, `"comment": "Fix this"`) ||
		!strings.Contains(q[0].Text, `"screenshot": "attached image`) {
		t.Fatalf("block = %s", q[0].Text)
	}
	if len(q[0].Images) != 1 {
		t.Fatalf("attached %d images, want the crop", len(q[0].Images))
	}
	img, err := png.Decode(bytes.NewReader(q[0].Images[0]))
	if err != nil {
		t.Fatal(err)
	}
	// h1 at (10,10) 200x40, padded 8, on a 2x screenshot.
	if b := img.Bounds(); b.Dx() != 432 || b.Dy() != 112 {
		t.Fatalf("crop is %dx%d, want 432x112", b.Dx(), b.Dy())
	}
}

func TestAnnotateRejectedAnswerToastsAndAddsNothing(t *testing.T) {
	h := newAnnotateHarness(t)
	h.click("Annotate")
	h.waitStarted()
	h.answer(`{"status":"submit","annotation":{"url":"https://x","viewport":{"width":800,"height":600}}}`)
	h.waitIdle()
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("an invalid answer queued %+v", q)
	}
	if len(h.st.Toasts) != 1 {
		t.Fatalf("toasts = %+v, want one error", h.st.Toasts)
	}
}

func TestAnnotateStopsWhenThePageNavigates(t *testing.T) {
	h := newAnnotateHarness(t)
	h.click("Annotate")
	ctx := h.waitStarted()

	h.page.events.Navigated("https://example.com/other")
	if h.br.annotating {
		t.Fatal("annotating survived a navigation")
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("navigation didn't cancel the overlay's wait")
	}
}

func TestAnnotateStopsWhenTheTabCloses(t *testing.T) {
	h := newAnnotateHarness(t)
	h.click("Annotate")
	ctx := h.waitStarted()

	h.m.closeKey(h.br.key)
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("closing the tab didn't cancel the overlay's wait")
	}
}

func TestAnnotateTheme(t *testing.T) {
	th := annotateTheme(theme.Palette{Accent: ui.Color{R: 1, G: 2, B: 3, A: 255}, PopoverBorder: ui.Color{R: 255, A: 51}})
	if th.Accent != "rgba(1,2,3,1)" || th.Border != "rgba(255,0,0,0.2)" {
		t.Fatalf("theme = %+v", th)
	}
	var _ = annotate.Theme(th)
}

func waitFrames(t *testing.T, tt *ui.Tester, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}
