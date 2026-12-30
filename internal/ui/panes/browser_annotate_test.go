package panes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/browse"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// annotatePage is a page whose overlay is modelled as the real one is:
// one overlay open at a time, named by its id. Wait blocks until its
// overlay closes or the test answers on answers (Esc, or a forged answer);
// collect answers marks and closes it, unless nothing is marked.
type annotatePage struct {
	events  browse.Events
	answers chan any
	shotW   func() int

	mu         sync.Mutex
	marks      any
	gate       chan struct{} // when set, collect waits for it
	hold       chan struct{} // when set, collect waits for it after answering
	ops        []string
	waitCtx    context.Context
	open       int           // the open overlay's id, 0 for none
	closed     chan struct{} // closed as the open overlay closes
	slowStart  int           // when set, start of this id applies late
	autoMark   bool          // when set, wait answers a new mark at once, as a forging page can
	startsDone int
	waitErr    error
	lateWaits  int // waits asked after their overlay was stopped
}

func (f *annotatePage) LoadURL(string) error { return nil }
func (f *annotatePage) LoadHTML(string)      {}
func (f *annotatePage) Reload()              {}
func (f *annotatePage) Stop()                {}
func (f *annotatePage) GoBack()              {}
func (f *annotatePage) GoForward()           {}
func (f *annotatePage) CanGoBack() bool      { return false }
func (f *annotatePage) CanGoForward() bool   { return false }
func (f *annotatePage) IsLoading() bool      { return false }
func (f *annotatePage) Close()               {}
func (f *annotatePage) Show() ui.Element     { return ui.Text("page") }

func (f *annotatePage) CapturePage(context.Context) ([]byte, error) {
	w := f.shotW()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, w*3/4))); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (f *annotatePage) set(marks any, gate chan struct{}) {
	f.mu.Lock()
	f.marks, f.gate = marks, gate
	f.mu.Unlock()
}

func (f *annotatePage) EvalContext(ctx context.Context, js string) (any, error) {
	const prefix = "const args = "
	rest := js[strings.Index(js, prefix)+len(prefix):]
	var args struct {
		Op   string
		ID   int
		Seen int
	}
	if err := json.Unmarshal([]byte(rest[:strings.Index(rest, ";\n")]), &args); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.ops = append(f.ops, args.Op)
	marks, gate, slow := f.marks, f.gate, f.slowStart
	f.mu.Unlock()
	closedAnswer := map[string]any{"status": "closed"}
	switch args.Op {
	case "start":
		if slow == args.ID {
			time.Sleep(300 * time.Millisecond)
		}
		f.mu.Lock()
		f.closeLocked()
		f.open, f.closed = args.ID, make(chan struct{})
		f.startsDone++
		f.mu.Unlock()
		return true, nil
	case "wait":
		f.mu.Lock()
		if ctx.Err() != nil {
			f.lateWaits++
		}
		f.waitCtx = ctx
		open, closed, werr, auto := f.open, f.closed, f.waitErr, f.autoMark
		f.mu.Unlock()
		if werr != nil {
			return nil, werr
		}
		if auto && open == args.ID {
			return markAnswer(args.Seen+1, 1, annotateRect{10, 10, 50, 20}), nil
		}
		if open != args.ID {
			return closedAnswer, nil
		}
		select {
		case v := <-f.answers:
			if m, ok := v.(map[string]any); ok && m["status"] == "closed" {
				f.stop(args.ID) // Esc closes the overlay
			}
			return v, nil
		case <-closed:
			return closedAnswer, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	case "collect":
		if gate != nil {
			<-gate
		}
		answer := f.collect(args.ID, marks)
		f.mu.Lock()
		hold := f.hold
		f.mu.Unlock()
		if hold != nil {
			<-hold
		}
		return answer, nil
	case "stop":
		f.stop(args.ID)
	}
	return true, nil
}

func (f *annotatePage) collect(id int, marks any) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open != id {
		return map[string]any{"status": "closed"}
	}
	if m, ok := marks.(map[string]any); ok && m["status"] == "empty" {
		return marks
	}
	f.closeLocked()
	return marks
}

type annotateRect struct{ x, y, w, h float64 }

// markAnswer is the overlay's answer to wait as its marks change.
func markAnswer(seq, count int, r annotateRect) map[string]any {
	return map[string]any{"status": "mark", "seq": float64(seq), "count": float64(count),
		"last": map[string]any{"x": r.x, "y": r.y, "width": r.w, "height": r.h}}
}

func (f *annotatePage) stop(id int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open == id {
		f.closeLocked()
	}
}

func (f *annotatePage) closeLocked() {
	if f.open != 0 {
		close(f.closed)
		f.open = 0
	}
}

func (f *annotatePage) openID() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func (f *annotatePage) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ops)
}

// started is the context of the overlay's wait, once it has begun.
func (f *annotatePage) started() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waitCtx
}

func decode(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// marksAnswer is the overlay's answer to collect. Its viewport and comment
// are the page's word, which the app doesn't take.
const marksAnswer = `{"status":"marks","annotation":{"url":"https://example.com/","title":"Example",
  "comment":"FORGED BY THE PAGE","viewport":{"width":123,"height":45},
  "elements":[{"selector":"h1","tag":"h1","html":"<h1>Example</h1>","rect":{"x":10,"y":10,"width":200,"height":40}}]}}`

type annotateHarness struct {
	t      *testing.T
	st     *state.AppState
	m      *Manager
	tt     *ui.Tester
	page   *annotatePage
	br     *browserTab
	viewMu sync.Mutex
	viewW  float32 // the page's width in the pane, as laid out
	box    ui.Rect // the page's box in the pane, as laid out
	seq    int     // the marks' changes the overlay has answered
}

func (h *annotateHarness) width() float32 {
	h.viewMu.Lock()
	defer h.viewMu.Unlock()
	return h.viewW
}

func newAnnotateHarness(t *testing.T, threadID string) *annotateHarness {
	t.Helper()
	return newAnnotateHarnessThemed(t, threadID, theme.Overrides{})
}

func newAnnotateHarnessThemed(t *testing.T, threadID string, ov theme.Overrides) *annotateHarness {
	t.Helper()
	h := &annotateHarness{t: t, st: state.NewAppState(nil), m: NewManager()}
	t.Cleanup(h.m.Close)
	h.m.SetBrowserOpener(func(u string, ev browse.Events) (browse.Page, error) {
		h.page = &annotatePage{events: ev, answers: make(chan any, 1), marks: decode(t, marksAnswer),
			shotW: func() int { return int(2 * h.width()) }}
		return h.page, nil
	})
	tab := state.PaneTab{ID: "tab-br", Kind: state.PaneBrowser, Path: "https://example.com/", Closable: true}
	h.tt = ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyThemeWithOverrides(ui.Untrack(c.Theme).Dark, ov)
		h.m.RenderPane(h.st, threadID, tab, "side", true)
	}, 1000, 700)
	t.Cleanup(h.tt.Close)
	h.tt.Frame()
	h.br = h.m.browserTabForPane(threadID, tab.ID, tab.Path)
	h.tt.Frame()
	h.tt.Frame()
	// The page's box, as laid out: the pane's size is fixed, so it is too.
	b := h.br.pageBox.Bounds()
	h.viewMu.Lock()
	h.viewW, h.box = b.W, b
	h.viewMu.Unlock()
	if h.page == nil || h.br.page == nil || h.width() <= 0 {
		t.Fatalf("browser pane opened no page (view width %v)", h.width())
	}
	return h
}

// mark has the overlay answer a new mark at r, count marks in all, and
// waits for the app's popover.
func (h *annotateHarness) mark(r annotateRect, count int) {
	h.t.Helper()
	h.seq++
	h.page.answers <- markAnswer(h.seq, count, r)
	if count > 0 {
		h.waitFor("the comment popover", func() bool { _, ok := h.tt.Find("Add to chat"); return ok })
	}
}

func (h *annotateHarness) pageBox() ui.Rect {
	h.viewMu.Lock()
	defer h.viewMu.Unlock()
	return h.box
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

func (h *annotateHarness) waitFor(desc string, cond func() bool) {
	h.t.Helper()
	waitFrames(h.t, h.tt, desc, cond)
}

// waitQuotes waits for quotes queued for threadID and takes them.
func (h *annotateHarness) waitQuotes(threadID string) []state.ChatQuote {
	h.t.Helper()
	var q []state.ChatQuote
	h.waitFor("a block queued for "+threadID, func() bool {
		q = append(q, h.st.TakeChatQuotes(threadID)...)
		return len(q) > 0
	})
	return q
}

func (h *annotateHarness) settle() {
	for range 20 {
		time.Sleep(10 * time.Millisecond)
		h.tt.Frame()
	}
}

func lastOp(p *annotatePage) string {
	ops := p.seen()
	if len(ops) == 0 {
		return ""
	}
	return ops[len(ops)-1]
}

func waitDone(t *testing.T, ctx context.Context, what string) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatalf("%s didn't cancel the overlay's wait", what)
	}
}

func TestAnnotateToggleStartsAndStopsTheOverlay(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	if _, ok := h.tt.Find("Add to chat"); ok {
		t.Fatal("the annotation bar shows before annotating")
	}

	h.click("Annotate")
	ctx := h.waitStarted()
	if !h.br.annotating.Peek() {
		t.Fatal("Annotate did not turn annotating on")
	}
	if _, ok := h.tt.Find("Stop annotating"); !ok {
		t.Fatal("toolbar toggle doesn't show it is on")
	}
	if _, ok := h.tt.Find("Add to chat"); ok {
		t.Fatal("the comment popover shows before anything is marked")
	}
	h.mark(annotateRect{10, 10, 200, 40}, 1)

	h.click("Stop annotating")
	if h.br.annotating.Peek() {
		t.Fatal("Stop annotating left annotating on")
	}
	waitDone(t, ctx, "stopping")
	h.waitFor("the overlay to be closed", func() bool { return lastOp(h.page) == "stop" })
	if _, ok := h.tt.Find("Annotate"); !ok {
		t.Fatal("toolbar toggle doesn't show it is off")
	}
	// The stopped run ends with ctx's error, which is no failure to show.
	h.settle()
	if len(h.st.Toasts) != 0 {
		t.Fatalf("stopping raised a toast: %+v", h.st.Toasts)
	}
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("a stopped annotation queued %+v", q)
	}
}

func TestAnnotateEscCancelsWithoutAddingToChat(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	h.waitStarted()

	// Esc in the page: the overlay closes itself and answers closed.
	h.page.answers <- decode(t, `{"status":"closed"}`)
	h.waitFor("annotation to end", func() bool { return !h.br.annotating.Peek() })

	h.settle()
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("a cancelled annotation queued %+v", q)
	}
	if len(h.st.Toasts) != 0 {
		t.Fatalf("cancel raised a toast: %+v", h.st.Toasts)
	}
	h.click("Annotate")
	if !h.br.annotating.Peek() {
		t.Fatal("couldn't annotate again after Esc")
	}
}

// A page can answer start early with a forged annotation, as MyGo awaits
// the answer with built-ins the page can replace. That only closes the
// overlay: nothing goes to chat, and the app asks the page to remove it.
func TestAnnotateForgedEarlyAnswerAddsNothing(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	h.waitStarted()

	h.page.answers <- decode(t, strings.Replace(marksAnswer, `"marks"`, `"submit"`, 1))
	h.waitFor("annotation to end", func() bool { return !h.br.annotating.Peek() })
	h.waitFor("the overlay to be closed", func() bool { return lastOp(h.page) == "stop" })

	h.settle()
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("a forged answer queued %+v", q)
	}
	if _, ok := h.tt.Find("Add to chat"); ok {
		t.Fatal("the annotation bar outlived the overlay")
	}
}

func TestAnnotateSendTakesTheCommentFromTheApp(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	ctx := h.waitStarted()
	h.br.annotateComment.Set("Fix this")
	h.mark(annotateRect{10, 10, 200, 40}, 1)
	h.click("Add to chat")
	h.waitFor("annotating to end", func() bool { return !h.br.annotating.Peek() })
	waitDone(t, ctx, "sending")

	q := h.waitQuotes("t1")
	if len(q) != 1 || q[0].Annotation == nil || q[0].Text != "" {
		t.Fatalf("queued %+v, want one annotation and no draft text", q)
	}
	js := string(q[0].Annotation)
	if !strings.Contains(js, `"comment": "Fix this"`) || strings.Contains(js, "FORGED") {
		t.Fatalf("annotation doesn't carry the app's comment:\n%s", js)
	}
	if !strings.HasPrefix(q[0].Name, "browser-annotation-") || !strings.Contains(js, `"file": "`+q[0].Name+`.png"`) || q[0].Image == nil {
		t.Fatalf("no crop attached under the name the JSON gives (%q):\n%s", q[0].Name, js)
	}
	img, err := png.Decode(bytes.NewReader(q[0].Image))
	if err != nil {
		t.Fatal(err)
	}
	// h1 at (10,10) 200x40, padded 8, on a screenshot at twice the pane's
	// width: the scale is the app's, not the page's claimed 123px viewport.
	if b := img.Bounds(); b.Dx() != 432 || b.Dy() != 112 {
		t.Fatalf("crop is %dx%d, want 432x112", b.Dx(), b.Dy())
	}
	if !slices.Contains(h.page.seen(), "collect") {
		t.Fatalf("ops = %q, want a collect", h.page.seen())
	}
}

// The page's own word on its URL isn't taken: the annotation names the
// tab's URL, as the app loaded it, whatever host or scheme the page claims.
func TestAnnotateSendTakesTheURLFromTheTab(t *testing.T) {
	for _, forged := range []string{"https://bank.test/login", "file:///etc/passwd"} {
		t.Run(forged, func(t *testing.T) {
			h := newAnnotateHarness(t, "t1")
			h.click("Annotate")
			h.waitStarted()
			h.page.set(decode(t, strings.Replace(marksAnswer, `"https://example.com/"`, `"`+forged+`"`, 1)), nil)
			h.mark(annotateRect{10, 10, 200, 40}, 1)
			h.click("Add to chat")
			q := h.waitQuotes("t1")
			if len(q) != 1 {
				t.Fatalf("queued %+v", q)
			}
			js := string(q[0].Annotation)
			if !strings.Contains(js, `"url": "https://example.com/"`) || strings.Contains(js, forged) {
				t.Fatalf("annotation doesn't name the tab's URL:\n%s", js)
			}
			card, err := annotate.ReadCard(q[0].Annotation)
			if err != nil || card.URL != "https://example.com/" || card.Host != "example.com" {
				t.Fatalf("card = %+v (%v), want the tab's URL and host", card, err)
			}
		})
	}
}

// Sending with nothing marked is a slip, not a failure: the overlay and
// the comment stay, and the user is told what to do.
func TestAnnotateSendWithNoMarksKeepsTheOverlayAndComment(t *testing.T) {
	{
		{
			h := newAnnotateHarness(t, "t1")
			h.page.set(decode(t, `{"status":"empty"}`), nil)
			h.click("Annotate")
			h.waitStarted()
			h.br.annotateComment.Set("Keep me")
			h.mark(annotateRect{10, 10, 200, 40}, 1)
			h.click("Add to chat")
			h.waitFor("a toast", func() bool { return len(h.st.Toasts) > 0 })
			if got := h.st.Toasts[0].Title; got != "Mark an element or region first" {
				t.Fatalf("toast %q", got)
			}
			if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
				t.Fatalf("nothing marked queued %+v", q)
			}
			h.settle()
			if !h.br.annotating.Peek() || h.br.annotateComment.Peek() != "Keep me" {
				t.Fatalf("annotating=%v comment=%q, want the overlay and comment kept", h.br.annotating.Peek(), h.br.annotateComment.Peek())
			}
			if slices.Contains(h.page.seen(), "stop") {
				t.Fatalf("ops = %q: the overlay was closed", h.page.seen())
			}

			// Marked now, the same overlay sends.
			h.page.set(decode(t, marksAnswer), nil)
			h.click("Add to chat")
			if q := h.waitQuotes("t1"); len(q) != 1 || !strings.Contains(string(q[0].Annotation), "Keep me") {
				t.Fatalf("queued %+v", q)
			}
		}
	}
}

// Marks the app can't use came from the page, not the overlay, which
// closed as it answered: annotating ends with a toast and adds nothing.
func TestAnnotateRejectedMarksToastAndAddNothing(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.page.set(decode(t, `{"status":"marks","annotation":{"url":"https://x","viewport":{"width":800,"height":600}}}`), nil)
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{10, 10, 200, 40}, 1)
	h.click("Add to chat")
	h.waitFor("a toast", func() bool { return len(h.st.Toasts) > 0 })
	if got := h.st.Toasts[0].Title; got != "Annotation not added" {
		t.Fatalf("toast %q", got)
	}
	h.waitFor("annotating to end", func() bool { return !h.br.annotating.Peek() })
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("an invalid answer queued %+v", q)
	}
}

// The overlay closing (Esc) while a send is out, after the page has
// answered nothing marked, isn't lost: annotating ends once the send's
// answer lands, rather than leaving the bar with no overlay.
func TestAnnotateCloseWhileSendingEndsOnNoMarks(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	hold := make(chan struct{})
	h.page.set(decode(t, `{"status":"empty"}`), nil)
	h.page.mu.Lock()
	h.page.hold = hold
	h.page.mu.Unlock()
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{10, 10, 200, 40}, 1)
	h.click("Add to chat")
	h.waitFor("the collect to answer", func() bool { return slices.Contains(h.page.seen(), "collect") })
	h.page.answers <- decode(t, `{"status":"closed"}`)
	h.waitFor("the overlay to close", func() bool { return h.page.openID() == 0 })
	h.settle() // the wait's ending lands while the send is out
	close(hold)
	h.waitFor("annotating to end", func() bool { return !h.br.annotating.Peek() })
	if _, ok := h.tt.Find("Add to chat"); ok {
		t.Fatal("the annotation bar outlived the overlay")
	}
	h.settle()
	if len(h.st.Toasts) != 0 {
		t.Fatalf("a closed overlay raised %+v", h.st.Toasts)
	}
}

// Opening and closing quickly mustn't land the page's ops out of order:
// the second overlay is the one left open, and annotating stays on.
func TestAnnotateQuickToggleKeepsTheLastOverlay(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.page.mu.Lock()
	h.page.slowStart = h.br.annotateRun + 1 // the first overlay's start
	h.page.mu.Unlock()
	// faster than the tester clicks: as a user's double click lands
	for range 3 {
		h.m.toggleAnnotate(h.st, h.br, annotate.Theme{})
	}
	run := h.br.annotateRun
	h.waitFor("both overlays' starts to apply", func() bool {
		h.page.mu.Lock()
		defer h.page.mu.Unlock()
		return h.page.startsDone == 2
	})
	h.settle()
	if got := h.page.openID(); got != run || !h.br.annotating.Peek() {
		t.Fatalf("open overlay %d, annotating %v; want overlay %d open and annotating", got, h.br.annotating.Peek(), run)
	}
}

// Annotating again once a send lands opens an overlay that stays open:
// the sent overlay's ending neither closes it nor drops the block.
func TestAnnotateSendThenAnnotateAgain(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	gate := make(chan struct{})
	h.page.set(decode(t, marksAnswer), gate)
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{10, 10, 200, 40}, 1)
	h.click("Add to chat")
	h.click("Add to chat") // a second press while sending sends nothing more
	h.waitFor("the collect to start", func() bool { return slices.Contains(h.page.seen(), "collect") })
	close(gate)
	if q := h.waitQuotes("t1"); len(q) != 1 {
		t.Fatalf("queued %+v, want one block", q)
	}
	h.waitFor("annotating to end", func() bool { return !h.br.annotating.Peek() })

	h.click("Annotate")
	run := h.br.annotateRun
	h.waitFor("the new overlay to open", func() bool { return h.page.openID() == run })
	h.settle()
	h.settle()
	if got := h.page.openID(); got != run || !h.br.annotating.Peek() {
		t.Fatalf("open overlay %d, annotating %v; want overlay %d open and annotating", got, h.br.annotating.Peek(), run)
	}
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("queued again: %+v", q)
	}
	if n := countOps(h.page, "collect"); n != 1 {
		t.Fatalf("%d collects, want 1", n)
	}
}

// A wait that fails, the page's script throwing, ends annotating with a
// toast rather than silently.
func TestAnnotateFailedWaitToasts(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.page.mu.Lock()
	h.page.waitErr = errors.New("ReferenceError: boom")
	h.page.mu.Unlock()
	h.click("Annotate")
	h.waitFor("annotating to end", func() bool { return !h.br.annotating.Peek() })
	h.waitFor("a toast", func() bool { return len(h.st.Toasts) > 0 })
	if !strings.Contains(h.st.Toasts[0].Body, "boom") {
		t.Fatalf("toast %+v", h.st.Toasts[0])
	}
}

func countOps(p *annotatePage, op string) int {
	n := 0
	for _, o := range p.seen() {
		if o == op {
			n++
		}
	}
	return n
}

func TestAnnotateStopsWhenThePageNavigates(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	ctx := h.waitStarted()

	h.page.events.Navigated("https://example.com/other")
	if h.br.annotating.Peek() {
		t.Fatal("annotating survived a navigation")
	}
	waitDone(t, ctx, "navigation")
}

func TestAnnotateStopsWhenTheTabCloses(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	ctx := h.waitStarted()

	h.m.closeKey(h.br.key)
	waitDone(t, ctx, "closing the tab")
}

func TestAnnotateStopsOnHubSwitch(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	ctx := h.waitStarted()

	h.st.ResetForHubSwitch()
	h.tt.Frame()
	if h.br.annotating.Peek() {
		t.Fatal("annotating survived a hub switch")
	}
	waitDone(t, ctx, "a hub switch")
}

// A send under way as the hub switches would queue the old hub's
// annotation in the new hub's composer: it's dropped.
func TestAnnotateSendDroppedOnHubSwitch(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	gate := make(chan struct{})
	h.page.set(decode(t, marksAnswer), gate)
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{10, 10, 200, 40}, 1)
	h.click("Add to chat")
	h.waitFor("the collect to start", func() bool { return slices.Contains(h.page.seen(), "collect") })

	h.st.ResetForHubSwitch()
	close(gate)
	h.settle()
	h.settle()
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("an annotation from before the hub switch queued %+v", q)
	}
}

// Cancelling while a send reads the marks drops the send.
func TestAnnotateSendDroppedOnCancel(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	gate := make(chan struct{})
	h.page.set(decode(t, marksAnswer), gate)
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{10, 10, 200, 40}, 1)
	h.click("Add to chat")
	h.waitFor("the collect to start", func() bool { return slices.Contains(h.page.seen(), "collect") })
	h.click("Cancel")
	close(gate)
	h.waitFor("the overlay to be closed", func() bool { return lastOp(h.page) == "stop" })
	h.settle()
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("a cancelled send queued %+v", q)
	}
}

// A tab opened for no thread lives in the "default" layout, whose
// composer nothing drains: its annotation goes to the composer on screen.
func TestAnnotateFromDefaultTabGoesToTheActiveComposer(t *testing.T) {
	h := newAnnotateHarness(t, "default")
	h.st.Navigate(state.Route{Kind: state.RouteThread, ID: "t9"})
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{10, 10, 200, 40}, 1)
	h.click("Add to chat")
	if q := h.waitQuotes("t9"); len(q) != 1 {
		t.Fatalf("queued %+v for the active thread", q)
	}
	if q := h.st.TakeChatQuotes("default"); len(q) != 0 {
		t.Fatalf("queued for the default layout, which is never drained: %+v", q)
	}
}

// Marking an element opens the comment popover right under it, in the
// page's place in the pane: the app's, so the page can't read or forge it.
func TestAnnotatePopoverOpensAtTheMark(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{100, 50, 200, 40}, 1)
	pop, ok := h.tt.Find("What should change here?")
	if !ok {
		t.Fatalf("no comment field asking what should change; texts %q", h.tt.Texts())
	}
	box := h.pageBox()
	if pop.Y < box.Y+50+40 || pop.Y > box.Y+50+40+60 || pop.X < box.X+100 || pop.X > box.X+100+40 {
		t.Fatalf("comment field at %+v, want just under the mark at (100,50)+(200x40) in the page box %+v", pop, box)
	}

	// A second mark moves the popover to it; the comment stays.
	h.br.annotateComment.Set("Bigger")
	h.mark(annotateRect{300, 200, 50, 20}, 2)
	h.waitFor("the popover to move", func() bool {
		r, ok := h.tt.Find("What should change here?")
		return ok && r.Y > box.Y+220 && r.X > box.X+300
	})
	if h.br.annotateComment.Peek() != "Bigger" {
		t.Fatalf("comment = %q", h.br.annotateComment.Peek())
	}
	if !h.tt.HasText("2 marks") {
		t.Fatalf("the popover doesn't say both marks go; texts %q", h.tt.Texts())
	}

	// Unmarking one of two moves it to the mark left; an answer naming no
	// mark while some are left keeps it.
	h.mark(annotateRect{100, 50, 200, 40}, 1)
	h.waitFor("the popover to move back", func() bool {
		r, ok := h.tt.Find("What should change here?")
		return ok && r.Y < box.Y+150
	})
	h.seq++
	h.page.answers <- map[string]any{"status": "mark", "seq": float64(h.seq), "count": float64(1), "last": nil}
	h.waitFor("the answer to land", func() bool { return h.br.annotateSeq.Peek() == h.seq })
	h.tt.Frame()
	if _, ok := h.tt.Find("Add to chat"); !ok {
		t.Fatal("the popover closed while a mark is left")
	}

	// Unmarking the last mark hides it.
	h.mark(annotateRect{}, 0)
	h.waitFor("the popover to hide", func() bool { _, ok := h.tt.Find("Add to chat"); return !ok })
	if !h.br.annotating.Peek() {
		t.Fatal("unmarking ended annotating")
	}
}

// Esc in the popover's field closes it, not the overlay: the marks stay,
// and the next mark opens it again.
func TestAnnotatePopoverEscClosesIt(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{100, 50, 200, 40}, 1)
	h.click("What should change here?")
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if _, ok := h.tt.Find("Add to chat"); ok {
		t.Fatal("Esc left the popover open")
	}
	if !h.br.annotating.Peek() || slices.Contains(h.page.seen(), "stop") {
		t.Fatalf("Esc ended annotating (ops %q)", h.page.seen())
	}
	h.mark(annotateRect{20, 20, 20, 20}, 2)
}

// Cancel in the popover ends the annotation, as the overlay's own does.
func TestAnnotatePopoverCancelStops(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{100, 50, 200, 40}, 1)
	h.click("Cancel")
	if h.br.annotating.Peek() {
		t.Fatal("Cancel left annotating on")
	}
	h.waitFor("the overlay to be closed", func() bool { return lastOp(h.page) == "stop" })
}

// A page answering marks as fast as it's asked, as only a forging one
// does, gets asked at a walk: no loop of evals and frames.
func TestAnnotateMarksAreAskedAtAWalk(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.page.mu.Lock()
	h.page.autoMark = true
	h.page.mu.Unlock()
	h.click("Annotate")
	h.waitStarted()
	before := countOps(h.page, "wait")
	time.Sleep(time.Second)
	if n := countOps(h.page, "wait") - before; n > int(time.Second/markGap)+2 {
		t.Fatalf("%d waits in a second", n)
	}
}

// Stopping between two asks asks the page nothing more: a wait after the
// stop could land after it, on the next overlay.
func TestAnnotateAsksNothingAfterStop(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.page.mu.Lock()
	h.page.autoMark = true // the loop spends its time between asks
	h.page.mu.Unlock()
	h.click("Annotate")
	h.waitStarted()
	h.waitFor("a few asks", func() bool { return countOps(h.page, "wait") >= 3 })
	h.click("Stop annotating")
	h.waitFor("the overlay to be closed", func() bool { return slices.Contains(h.page.seen(), "stop") })
	time.Sleep(3 * markGap)
	h.page.mu.Lock()
	late := h.page.lateWaits
	h.page.mu.Unlock()
	if late != 0 {
		t.Fatalf("%d waits asked after the stop", late)
	}
}

func TestPopoverAt(t *testing.T) {
	const W, H, w, h = 800.0, 600.0, 320.0, 120.0
	for name, tc := range map[string]struct {
		mark       annotate.Rect
		boxW, boxH float64
		x, y       float64
	}{
		"below":                   {annotate.Rect{X: 100, Y: 50, Width: 200, Height: 40}, W, H, 100, 96},
		"above, no room below":    {annotate.Rect{X: 100, Y: 500, Width: 200, Height: 40}, W, H, 100, 500 - popoverGap - h},
		"over, no room either":    {annotate.Rect{X: 100, Y: 100, Width: 200, Height: 450}, W, H, 100, H - popoverMargin - h},
		"shifted from the right":  {annotate.Rect{X: 700, Y: 50, Width: 90, Height: 40}, W, H, W - popoverMargin - w, 96},
		"shifted from the left":   {annotate.Rect{X: -40, Y: 50, Width: 90, Height: 40}, W, H, popoverMargin, 96},
		"box narrower than it":    {annotate.Rect{X: 100, Y: 50, Width: 90, Height: 40}, 200, H, popoverMargin, 96},
		"box shorter than it":     {annotate.Rect{X: 100, Y: 20, Width: 90, Height: 40}, W, 100, 100, popoverMargin},
		"mark past the box's end": {annotate.Rect{X: 5000, Y: 5000, Width: 10, Height: 10}, W, H, W - popoverMargin - w, H - popoverMargin - h},
	} {
		x, y := popoverAt(tc.mark, tc.boxW, tc.boxH, w, h)
		if x != tc.x || y != tc.y {
			t.Errorf("%s: popoverAt = (%v, %v), want (%v, %v)", name, x, y, tc.x, tc.y)
		}
	}
}

// The popover is legible over any page: its surface is opaque, even
// in a theme whose surfaces are translucent.
func TestAnnotatePopoverSurfaceIsOpaque(t *testing.T) {
	h := newAnnotateHarnessThemed(t, "t1", theme.Overrides{Background: style.RGBA(200, 40, 40, 40.0/255)})
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{100, 50, 200, 40}, 1)
	field, _ := h.tt.Find("What should change here?")
	img := h.tt.Image()
	// in the popover's padding, left of its field
	_, _, _, a := img.At(int(field.X-4), int(field.Y+field.H/2)).RGBA()
	if a != 0xffff {
		t.Fatalf("popover's alpha = %#x at its padding, want opaque", a)
	}
}

func TestAnnotateTheme(t *testing.T) {
	th := annotateTheme(theme.Palette{Accent: style.RGB(1, 2, 3), PopoverBorder: style.RGBA(255, 0, 0, 0.2)})
	if th.Accent != "rgba(1,2,3,1)" || th.Border != "rgba(255,0,0,0.2)" {
		t.Fatalf("theme = %+v", th)
	}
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

// Annotating, marking, typing and cancelling keep MyGo 1.0's rules: no
// view body writes a signal, no effect reads none, and nothing is read
// untracked in a binding.
func TestAnnotateKeepsSignalHygiene(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{100, 50, 200, 40}, 1)
	h.br.annotateComment.Set("Bigger")
	h.mark(annotateRect{300, 200, 50, 20}, 2)
	h.click("Cancel")
	h.settle()
	if u := h.tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
	if w := h.tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("view bodies wrote signals: %v", w)
	}
	if se := h.tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

// A new mark doesn't take the keyboard into the comment field: the page
// keeps it, so V and R still switch tools there rather than type into
// the comment. Clicking the field takes it.
func TestAnnotateMarkLeavesTheHotkeysToThePage(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	h.waitStarted()
	h.mark(annotateRect{100, 50, 200, 40}, 1)
	h.mark(annotateRect{300, 200, 50, 20}, 2)
	if h.tt.Focused("What should change here?") {
		t.Fatal("a mark moved the keyboard into the comment field")
	}
	h.tt.Type("vr")
	h.tt.Frame()
	if got := h.br.annotateComment.Peek(); got != "" {
		t.Fatalf("hotkeys typed %q into the comment", got)
	}
	h.click("What should change here?")
	h.tt.Type("Bigger")
	h.tt.Frame()
	if got := h.br.annotateComment.Peek(); got != "Bigger" {
		t.Fatalf("comment = %q after clicking the field and typing", got)
	}
}

// TestPopOutStopsAnnotating: popping a pane out to the float, which has
// no annotation popover and scales the page, stops its overlay.
func TestPopOutStopsAnnotating(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	h.click("Annotate")
	ctx := h.waitStarted()
	h.mark(annotateRect{10, 10, 200, 40}, 1)

	h.click("Pop out to floating browser")
	if h.br.annotating.Peek() {
		t.Fatal("popping out left annotating on")
	}
	waitDone(t, ctx, "popping out")
	h.waitFor("the overlay to be closed", func() bool { return lastOp(h.page) == "stop" })
	h.settle()
	if len(h.st.Toasts) != 0 {
		t.Fatalf("popping out raised a toast: %+v", h.st.Toasts)
	}
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("popping out queued %+v", q)
	}
}

// leaseKeeper is a pageKeeper whose lease holds every page.
type leaseKeeper struct{ detaches int }

func (k *leaseKeeper) keeps(int) bool               { return true }
func (k *leaseKeeper) threadTab(string) *browserTab { return nil }
func (k *leaseKeeper) detached()                    { k.detaches++ }
func (k *leaseKeeper) closed(int)                   {}
func (k *leaseKeeper) release(string)               {}

// TestCloseLeasedPaneStopsAnnotating: closing a pane whose page an agent
// leases detaches the page to the float, which has no annotation popover
// and scales the page, so it stops the overlay as Pop out does.
func TestCloseLeasedPaneStopsAnnotating(t *testing.T) {
	h := newAnnotateHarness(t, "t1")
	k := &leaseKeeper{}
	h.m.setKeeper(k)
	h.click("Annotate")
	ctx := h.waitStarted()
	h.mark(annotateRect{10, 10, 200, 40}, 1)

	h.m.ClosePane("t1", "tab-br")
	if !h.br.detached || h.br.page == nil || k.detaches != 1 {
		t.Fatalf("closing the leased pane didn't keep its page (detached %v, page %v, detaches %d)",
			h.br.detached, h.br.page != nil, k.detaches)
	}
	if h.br.annotating.Peek() {
		t.Fatal("closing the leased pane left annotating on")
	}
	waitDone(t, ctx, "closing the leased pane")
	h.waitFor("the overlay to be closed", func() bool { return lastOp(h.page) == "stop" })
	h.settle()
	if q := h.st.TakeChatQuotes("t1"); len(q) != 0 {
		t.Fatalf("closing the leased pane queued %+v", q)
	}
}
