package artifacts_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/artifacts"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

type captureBackend struct {
	state.BaseBackend
	mu        sync.Mutex
	data      []byte
	hold      chan struct{} // a download waits for it
	holdScan  chan struct{} // and a scan for this
	items     []protocol.ThreadArtifact
	lastQuery protocol.ArtifactListParams
	listCalls int
}

func (b *captureBackend) DownloadArtifact(_ context.Context, _, _ string) ([]byte, error) {
	if b.hold != nil {
		<-b.hold
	}
	return b.data, nil
}

func (b *captureBackend) Call(_ context.Context, method string, p, out any) error {
	if method == protocol.MethodArtifactScan && b.holdScan != nil {
		<-b.holdScan
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch method {
	case protocol.MethodArtifactList:
		b.listCalls++
		b.lastQuery = p.(protocol.ArtifactListParams)
		out.(*protocol.ArtifactListResult).Artifacts = slices.Clone(b.items)
	case protocol.MethodArtifactScan:
		b.items = append(b.items, protocol.ThreadArtifact{ID: "new", Kind: protocol.ArtifactFile, FileName: "output.txt", SizeBytes: 123})
	case protocol.MethodArtifactDelete:
		b.items = slices.DeleteFunc(b.items, func(a protocol.ThreadArtifact) bool { return a.ID == p.(protocol.IDParams).ID })
	default:
		return state.ErrBackendUnavailable
	}
	return nil
}

func (b *captureBackend) has(name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.ContainsFunc(b.items, func(a protocol.ThreadArtifact) bool { return a.FileName == name })
}

func awaitView(t *testing.T, tt *ui.Tester, label string, visible bool) {
	t.Helper()
	end := time.Now().Add(3 * time.Second)
	for time.Now().Before(end) {
		runtime.Gosched()
		tt.Frame()
		if _, ok := tt.Find(label); ok == visible {
			return
		}
	}
	t.Fatalf("%s visibility != %v. Texts %v", label, visible, tt.Texts())
}

func awaitImage(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		tt.Frame()
		if _, ok := tt.AccessByRole(ui.RoleImage, name); ok {
			return
		}
	}
	t.Fatalf("image %s did not load. Texts %v", name, tt.Texts())
}

func TestArtifactSectionLayoutAndActions(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 5, 5))); err != nil {
		t.Fatal(err)
	}
	const name = "very-long-screenshot-name-that-will-never-fit-in-a-narrow-pane.png"
	backend := &captureBackend{data: b.Bytes(), items: []protocol.ThreadArtifact{
		{ID: "first", ThreadID: "thread", Kind: protocol.ArtifactScreenshot, FileName: name, SizeBytes: int64(b.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(b.Bytes()))},
		{ID: "second", ThreadID: "thread", Kind: protocol.ArtifactRecording, FileName: "login.webm", SizeBytes: 5 << 20, DurationSeconds: 65},
	}}
	st := state.NewAppState(backend)
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	st.VisualRuntime = rt
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		rt.AttachFactory(nil, ui.Current().Post)
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(func() s.Color { return theme.Current().Card })).Children(func() {
			artifacts.Section(st, "artifacts", protocol.ArtifactListParams{ThreadID: "thread"})
		})
		rt.RenderLightbox()
	}, 240, 480)
	awaitView(t, tt, "Open "+name, true)
	for _, width := range []float32{240, 420} {
		tt.Resize(width, 480)
		tt.SetReduceMotion(width == 240)
		for _, dark := range []bool{false, true} {
			tt.SetDark(dark)
			tt.Advance(time.Second)
			box := func(label string) ui.Rect {
				r, ok := tt.Find(label)
				if !ok || r.W <= 0 || r.H <= 0 || r.X < 0 || r.X+r.W > width+0.5 {
					t.Fatalf("%s out of bounds %+v width %f", label, r, width)
				}
				return r
			}
			if row, del := box("Open "+name), box("Delete "+name); row.X+row.W > del.X || row.Y+row.H > box("Open login.webm").Y {
				t.Fatalf("overlap %+v %+v", row, del)
			}
			if badge, meta := box("Recording"), box("5.0 MiB · 1:05"); badge.X+badge.W > meta.X || meta.X+meta.W > box("Delete login.webm").X {
				t.Fatalf("metadata overlap %+v %+v", badge, meta)
			}
			if title, scan := box("Artifacts"), box("Scan"); title.X+title.W > scan.X {
				t.Fatalf("header overlap %+v %+v", title, scan)
			}
		}
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	click("Open " + name)
	awaitView(t, tt, "Close lightbox", true)
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	awaitView(t, tt, "Close lightbox", false)
	click("Scan")
	awaitView(t, tt, "output.txt", true)
	click("Delete output.txt")
	confirm := func(label string) {
		t.Helper()
		if st.Modal == nil || st.Modal.Title != `Delete "output.txt"?` || !st.Modal.Danger || label != st.Modal.ConfirmLabel {
			t.Fatalf("asks %+v", st.Modal)
		}
		st.Modal.OnConfirm()
	}
	if !backend.has("output.txt") {
		t.Fatal("deleted without asking")
	}
	confirm("Delete")
	awaitView(t, tt, "output.txt", false)
	backend.mu.Lock()
	backend.items = nil
	backend.mu.Unlock()
	st.ApplyHint(protocol.HintEvent{Table: protocol.TableThreadArtifacts, Scopes: protocol.HintScopes{ThreadID: "thread"}})
	awaitView(t, tt, "Open "+name, false)
	// No hint comes for a file that was saved while the hub's event stream was down.
	backend.mu.Lock()
	backend.items = []protocol.ThreadArtifact{{ID: "missed", Kind: protocol.ArtifactFile, FileName: "missed.txt", SizeBytes: 1}}
	backend.mu.Unlock()
	st.NoteEventStreamStarted()
	awaitView(t, tt, "missed.txt", true)
	// Unrelated Notify() dispatches (e.g. streaming text deltas) must not refetch artifacts.
	backend.mu.Lock()
	callsBefore := backend.listCalls
	backend.mu.Unlock()
	for range 5 {
		st.Notify()
		tt.Frame()
	}
	backend.mu.Lock()
	callsAfter := backend.listCalls
	backend.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("unrelated Notify() triggered %d extra artifact.list calls", callsAfter-callsBefore)
	}
	if len(tt.Untracked()) != 0 || len(tt.StaticEffects()) != 0 {
		t.Fatalf("untracked %v static %v", tt.Untracked(), tt.StaticEffects())
	}
}

func TestScreenshotOpensInTheLightbox(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2880, 1800))); err != nil {
		t.Fatal(err)
	}
	const name = "crew-locations-desktop.png"
	backend := &captureBackend{data: b.Bytes(), items: []protocol.ThreadArtifact{
		{ID: "shot", ThreadID: "thread", Kind: protocol.ArtifactScreenshot, FileName: name, SizeBytes: int64(b.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(b.Bytes()))},
	}}
	st := state.NewAppState(backend)
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	st.VisualRuntime = rt
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		rt.AttachFactory(nil, ui.Current().Post)
		ui.Column().Style(s.Width(420), s.Height(s.Fill)).Children(func() {
			artifacts.Section(st, "artifacts", protocol.ArtifactListParams{ThreadID: "thread"})
		})
		rt.RenderLightbox()
	}, 1200, 800)
	awaitView(t, tt, "Open "+name, true)

	// With the mouse, then with the keyboard; Escape closes it and gives the
	// focus back to the row.
	for _, open := range []func() error{
		func() error { return tt.Click("Open " + name) },
		func() error {
			if err := tt.Focus("Open " + name); err != nil {
				return err
			}
			tt.Key(0, ui.KeyEnter)
			return nil
		},
	} {
		if err := open(); err != nil {
			t.Fatal(err)
		}
		awaitView(t, tt, "Close lightbox", true)
		awaitImage(t, tt, name)
		if img, ok := tt.AccessByRole(ui.RoleImage, name); !ok || img.Bounds.W < 900 {
			t.Fatalf("enlarged image = %+v, %v", img, ok)
		}
		tt.Key(0, ui.KeyEscape)
		if rt.Lightbox.Open.Peek() {
			t.Fatal("Escape did not close the lightbox")
		}
		tt.Advance(time.Second) // it fades out
		awaitView(t, tt, "Close lightbox", false)
		if !tt.Focused("Open " + name) {
			t.Fatal("closing did not give the focus back to the row")
		}
	}
	if len(tt.Untracked()) != 0 || len(tt.StaticEffects()) != 0 {
		t.Fatalf("untracked %v static %v", tt.Untracked(), tt.StaticEffects())
	}
}

// A screenshot that arrives damaged is not shown, and the lightbox says why.
func TestDamagedScreenshotSaysWhy(t *testing.T) {
	backend := &captureBackend{data: []byte("cut off"), items: []protocol.ThreadArtifact{
		{ID: "shot", ThreadID: "thread", Kind: protocol.ArtifactScreenshot, FileName: "shot.png", SizeBytes: 100, SHA256: fmt.Sprintf("%x", sha256.Sum256(nil))},
	}}
	st := state.NewAppState(backend)
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	st.VisualRuntime = rt
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		rt.AttachFactory(nil, ui.Current().Post)
		artifacts.Section(st, "artifacts", protocol.ArtifactListParams{ThreadID: "thread"})
		rt.RenderLightbox()
	}, 900, 700)
	awaitView(t, tt, "Open shot.png", true)
	if err := tt.Click("Open shot.png"); err != nil {
		t.Fatal(err)
	}
	awaitView(t, tt, "artifact download failed integrity check", true)
	awaitView(t, tt, "Try again", true)
}

func TestPRArtifactsAreReadOnly(t *testing.T) {
	q := protocol.ArtifactListParams{ProjectID: "project", PRNumber: 42}
	backend := &captureBackend{items: []protocol.ThreadArtifact{{ID: "1", Kind: protocol.ArtifactFile, FileName: "test.log"}}}
	st := state.NewAppState(backend)
	pg := pages.NewPages()
	st.Pulls = []protocol.PullRequest{{ID: "repo#42", ProjectID: q.ProjectID, Number: q.PRNumber, Title: "Review"}}
	route := state.Route{Kind: state.RoutePullDetail, ID: "repo#42"}
	st.Navigate(route)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		pg.RenderPulls(st, route)
	}, 1200, 1100)
	awaitView(t, tt, "Open test.log", true)
	if _, ok := tt.Find("Delete test.log"); ok || tt.HasText("Scan") {
		t.Fatal("unexpected mutation controls on PR")
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.lastQuery != q {
		t.Fatalf("query=%+v", backend.lastQuery)
	}
}

func TestThreadOverviewLoadsVerificationArtifacts(t *testing.T) {
	backend := &captureBackend{items: []protocol.ThreadArtifact{{ID: "1", Kind: protocol.ArtifactRecording, FileName: "demo.mov", SizeBytes: 1024}}}
	st := state.NewAppState(backend)
	st.Threads = []protocol.Thread{{ID: "thread", Title: "Check the dashboard"}}
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, "thread", state.PaneTab{ID: "overview", Kind: state.PaneOverview}, "side", true)
	}, 600, 1200)
	awaitView(t, tt, "Open demo.mov", true)
	if !tt.HasText("Artifacts") || !tt.HasText("Scan") {
		t.Fatalf("overview %v", tt.Texts())
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.lastQuery.ThreadID != "thread" || backend.lastQuery.PRNumber != 0 {
		t.Fatalf("query %+v", backend.lastQuery)
	}
}

// hubBackend is a captureBackend whose calls must go through the hub on screen.
type hubBackend struct {
	*captureBackend
	deleted *[]string // by hub
	pinned  string
}

func (b hubBackend) PinHub(shown state.HubProfileView) state.Backend {
	b.pinned = shown.ID
	return b
}

func (b hubBackend) Call(ctx context.Context, method string, p, out any) error {
	if b.pinned == "" {
		return fmt.Errorf("%s goes to any hub", method)
	}
	if method == protocol.MethodArtifactDelete {
		b.mu.Lock()
		defer b.mu.Unlock()
		*b.deleted = append(*b.deleted, b.pinned)
		return nil
	}
	return b.captureBackend.Call(ctx, method, p, out)
}

// An artifact of one hub isn't deleted on another, whose artifacts may have the
// same ID.
func TestArtifactsStayWithTheirHub(t *testing.T) {
	var deleted []string
	backend := &captureBackend{items: []protocol.ThreadArtifact{{ID: "1", Kind: protocol.ArtifactFile, FileName: "test.log"}}}
	st := state.NewAppState(hubBackend{captureBackend: backend, deleted: &deleted})
	st.ActiveHub.ID = "first"
	var list *artifacts.List
	tt := ui.NewTester(func() {
		list = artifacts.NewList(st, protocol.ArtifactListParams{ThreadID: "thread"})
		ui.Dynamic(func() {
			for _, a := range list.Items.Get() {
				ui.Text(a.FileName)
			}
		})
	}, 400, 400)
	awaitView(t, tt, "test.log", true)

	st.ResetForHubSwitch()
	st.ActiveHub.ID = "second"
	list.Delete("1")
	if list.Busy.Peek() {
		t.Fatal("asked the second hub to delete it")
	}
	st.Touch(state.DomainConnection)
	tt.Frame()
	awaitView(t, tt, "test.log", true)
	list.Delete("1")
	for end := time.Now().Add(3 * time.Second); list.Busy.Peek() && time.Now().Before(end); tt.Frame() {
		runtime.Gosched()
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if !slices.Equal(deleted, []string{"second"}) {
		t.Fatalf("deleted on %q", deleted)
	}
}

// What was opened on one hub doesn't show or start an app once another is chosen.
func TestOpeningStopsAtAHubSwitch(t *testing.T) {
	data := []byte("content")
	shot := protocol.ThreadArtifact{ID: "1", Kind: protocol.ArtifactScreenshot, FileName: "shot.png", SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	backend := &captureBackend{data: data, hold: make(chan struct{})}
	st := state.NewAppState(hubBackend{captureBackend: backend})
	st.ActiveHub.ID = "first"
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	st.VisualRuntime = rt
	loading := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		rt.AttachFactory(nil, ui.Current().Post)
		ui.Button("Recording").OnClick(func() {
			// Its size is wrong, which the user would be told.
			artifacts.Open(t.Context(), st, protocol.ThreadArtifact{Kind: protocol.ArtifactRecording, FileName: "demo.mov"}, loading)
		})
		ui.Button("Screenshot").OnClick(func() { artifacts.Open(t.Context(), st, shot, loading) })
		rt.RenderLightbox()
	}, 900, 700)
	for _, label := range []string{"Recording", "Screenshot"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	awaitView(t, tt, "Close lightbox", true)
	if !loading.Peek() {
		t.Fatal("the recording isn't on its way")
	}
	load := rt.Lightbox.Images.Peek()[0].Load()

	st.ResetForHubSwitch()
	st.ActiveHub.ID = "second"
	close(backend.hold)
	if rt.Lightbox.Open.Peek() {
		t.Error("the first hub's screenshot stays open")
	}
	if _, err := load(t.Context()); err == nil {
		t.Error("the first hub's screenshot still loads")
	}
	for end := time.Now().Add(3 * time.Second); loading.Peek() && time.Now().Before(end); tt.Frame() {
		runtime.Gosched()
	}
	if loading.Peek() || len(st.Toasts) != 0 {
		t.Errorf("loading %v, toasts %+v", loading.Peek(), st.Toasts)
	}
}

func named(names ...string) (out []protocol.ThreadArtifact) {
	for _, n := range names {
		out = append(out, protocol.ThreadArtifact{ID: n, ThreadID: "thread", Kind: protocol.ArtifactFile, FileName: n, SizeBytes: 1})
	}
	return out
}

// sectionTester shows the section with the app's dialog over it.
func sectionTester(t *testing.T, backend *captureBackend, width float32) (*state.AppState, *ui.Tester, func(want ...string)) {
	t.Helper()
	st := state.NewAppState(backend)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			artifacts.Section(st, "artifacts", protocol.ArtifactListParams{ThreadID: "thread"})
		})
		shell.GlobalModal(st)
	}, width, 900)
	return st, tt, func(want ...string) {
		t.Helper()
		var got []string
		for _, a := range tt.AccessAll() {
			if name, ok := strings.CutPrefix(a.Name, "Open "); ok && a.Role == ui.RoleButton {
				got = append(got, name)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("shows %q, want %q; %q", got, want, tt.Texts())
		}
	}
}

func TestArtifactFilter(t *testing.T) {
	backend := &captureBackend{items: named("a.md", "b.zip", "c.md", "d.go")}
	st, tt, rows := sectionTester(t, backend, 240)
	awaitView(t, tt, "Open a.md", true)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
	}
	reload := func(names ...string) {
		t.Helper()
		backend.mu.Lock()
		backend.items = named(names...)
		calls := backend.listCalls
		backend.mu.Unlock()
		st.ApplyHint(protocol.HintEvent{Table: protocol.TableThreadArtifacts, Scopes: protocol.HintScopes{ThreadID: "thread"}})
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			tt.Frame()
			backend.mu.Lock()
			done := backend.listCalls > calls
			backend.mu.Unlock()
			if done {
				break
			}
		}
		for range 20 {
			time.Sleep(time.Millisecond)
			tt.Frame()
		}
	}
	rows("a.md", "b.zip", "c.md", "d.go")
	if tt.HasText("Media 0") || tt.HasText("Docs 0") || tt.HasText("Other 0") || !tt.HasText("Binaries 1") {
		t.Fatalf("offers %q", tt.Texts())
	}
	click("Markdown 2")
	rows("a.md", "c.md")
	if !tt.HasText("4") {
		t.Errorf("the heading lost the total: %q", tt.Texts())
	}
	click("Code 1")
	rows("d.go")
	click("Code 1")
	rows("a.md", "b.zip", "c.md", "d.go")

	// The type chosen stays with a new file, and goes with its last one for good.
	click("Code 1")
	reload("a.md", "b.zip", "d.go", "e.go")
	rows("d.go", "e.go")
	reload("a.md", "b.zip")
	rows("a.md", "b.zip")
	reload("a.md", "b.zip", "d.go")
	rows("a.md", "b.zip", "d.go")
	// One type needs no filter.
	click("Markdown 1")
	reload("a.md", "c.md")
	rows("a.md", "c.md")
	if tt.HasText("Markdown 2") {
		t.Errorf("filters one type: %q", tt.Texts())
	}
	if len(tt.Untracked()) != 0 || len(tt.StaticEffects()) != 0 {
		t.Fatalf("untracked %v static %v", tt.Untracked(), tt.StaticEffects())
	}
}

func TestArtifactPaging(t *testing.T) {
	names := []string{"0.md", "1.md", "2.md", "3.md", "4.md", "5.md", "6.md"}
	backend := &captureBackend{items: named(names...)}
	_, tt, rows := sectionTester(t, backend, 420)
	awaitView(t, tt, "Open 0.md", true)
	rows(names...) // Two more than a page aren't worth a button.

	names = append(names, "7.go")
	backend = &captureBackend{items: named(names...)}
	_, tt, rows = sectionTester(t, backend, 420)
	awaitView(t, tt, "Open 0.md", true)
	rows(names[:5]...)
	for _, step := range []struct {
		press string
		want  []string
	}{
		{"Show more (3 left)", names}, {"Show less", names[:5]}, {"Show more (3 left)", names},
		{"Markdown 7", names[:7]}, {"Markdown 7", names[:5]},
	} {
		if err := tt.Click(step.press); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		rows(step.want...)
	}
}

// Nothing goes before the question has its yes, which Enter alone isn't.
func TestArtifactDeleteAsks(t *testing.T) {
	backend := &captureBackend{items: named("a.md")}
	st, tt, _ := sectionTester(t, backend, 900)
	awaitView(t, tt, "Open a.md", true)
	for _, no := range []func(){
		func() { _ = tt.Click("Cancel") },
		func() { tt.Key(0, ui.KeyEnter) },
		func() { tt.Key(0, ui.KeyEscape) },
	} {
		if err := tt.Click("Delete a.md"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
		if !tt.HasText(`Delete "a.md"?`) || !tt.HasText("This deletes the copy that Nova saved, and can't be undone.") {
			t.Fatalf("asks %q", tt.Texts())
		}
		no()
		tt.Advance(time.Second)
		if st.Modal != nil || !backend.has("a.md") {
			t.Fatalf("modal %+v, still there %v", st.Modal, backend.has("a.md"))
		}
	}
	if err := tt.Click("Delete a.md"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if err := tt.Click("Delete"); err != nil {
		t.Fatal(err)
	}
	awaitView(t, tt, "Open a.md", false)
	if backend.has("a.md") {
		t.Fatal("it is still there")
	}
}

// A yes counts while a scan still runs.
func TestArtifactDeleteDuringAScan(t *testing.T) {
	backend := &captureBackend{items: named("a.md"), holdScan: make(chan struct{})}
	st, tt, _ := sectionTester(t, backend, 420)
	awaitView(t, tt, "Open a.md", true)
	for _, press := range []string{"Scan", "Delete a.md"} {
		if err := tt.Click(press); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	st.Modal.OnConfirm()
	awaitView(t, tt, "Open a.md", false)
	close(backend.holdScan)
	awaitView(t, tt, "Open output.txt", true)
}
