package thread_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/visuals"
)

const testSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="30"><rect width="40" height="30"/></svg>`

// lightboxBackend serves attachments, workspace files, drive files and visual
// artifacts from blobs, by attachment ID, path or visual ID.
type lightboxBackend struct {
	mockUploadBackend
	blobs map[string][]byte

	lbMu  sync.Mutex
	errs  map[string]error
	wait  chan struct{} // when set, downloads wait for it to close
	reads []string
	hosts []string // of the workspace files read
}

func (b *lightboxBackend) get(ctx context.Context, name string) ([]byte, error) {
	b.lbMu.Lock()
	b.reads = append(b.reads, name)
	err, wait := b.errs[name], b.wait
	b.lbMu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	data, ok := b.blobs[name]
	if !ok {
		return nil, errHubUnreachable
	}
	return data, nil
}

func (b *lightboxBackend) set(name string, err error, wait chan struct{}) {
	b.lbMu.Lock()
	defer b.lbMu.Unlock()
	b.errs, b.wait = map[string]error{name: err}, wait
}

func (b *lightboxBackend) count(name string) int {
	b.lbMu.Lock()
	defer b.lbMu.Unlock()
	n := 0
	for _, r := range b.reads {
		if r == name {
			n++
		}
	}
	return n
}

func (b *lightboxBackend) DownloadAttachment(ctx context.Context, id string) ([]byte, error) {
	return b.get(ctx, id)
}

func (b *lightboxBackend) VisualDownload(ctx context.Context, id string, _ int) ([]byte, string, error) {
	data, err := b.get(ctx, id)
	return data, "image/png", err
}

// backendFetcher gets visual artifacts from the backend st has at the time.
type backendFetcher struct{ st *state.AppState }

func (f backendFetcher) FetchContent(ctx context.Context, id string, version int, _ string) ([]byte, string, error) {
	return f.st.Backend.VisualDownload(ctx, id, version)
}

func (backendFetcher) SaveUIState(context.Context, string, string) error { return nil }

func (b *lightboxBackend) Call(ctx context.Context, method string, params, out any) error {
	var path string
	switch p := params.(type) {
	case protocol.FSReadParams:
		path = p.RelPath
		b.lbMu.Lock()
		b.hosts = append(b.hosts, p.HostID)
		b.lbMu.Unlock()
	case protocol.DriveReadParams:
		path = p.VolumeID + ":" + p.Path
	default:
		return b.mockUploadBackend.Call(ctx, method, params, out)
	}
	data, err := b.get(ctx, path)
	if err != nil {
		return err
	}
	if filepath.Ext(path) == ".svg" { // the hub reads it as text
		*out.(*protocol.FileContent) = protocol.FileContent{Path: path, Kind: "text", MimeType: "image/svg+xml", Size: int64(len(data)), Content: string(data)}
		return nil
	}
	*out.(*protocol.FileContent) = protocol.FileContent{Path: path, Kind: "binary", MimeType: "image/png", Size: int64(len(data)), Base64: base64.StdEncoding.EncodeToString(data)}
	return nil
}

// lightboxFixture is imageComposerFixture with the lightbox over the chat, as
// the app has it.
func lightboxFixture(t *testing.T) (*state.AppState, *mockUploadBackend, *ui.Tester, string) {
	t.Helper()
	return imageComposerFixtureView(t, true, func(st *state.AppState) {
		rt := visuals.NewRuntime(visuals.RuntimeConfig{Fetcher: backendFetcher{st}})
		t.Cleanup(rt.Close)
		st.VisualRuntime = rt
	}, func(st *state.AppState) {
		st.VisualRuntime.AttachFactory(nil, ui.Current().Post)
		thread.ChatView(st, "th-img-1")
		st.VisualRuntime.RenderLightbox()
	})
}

func assertNoFileTab(t *testing.T, st *state.AppState) {
	t.Helper()
	for _, kind := range []state.PaneKind{state.PaneAttachment, state.PaneFile, state.PaneDriveFile} {
		if tab := findPaneTab(st.LayoutForThread("th-img-1").Root, kind); tab != nil {
			t.Fatalf("a tab opened beside the chat: %+v", *tab)
		}
	}
}

// waitLightboxImage waits for the lightbox to show the image called title, and
// checks that nothing opened beside the chat.
func waitLightboxImage(t *testing.T, st *state.AppState, tt *ui.Tester, title string) {
	t.Helper()
	waitTexts(t, tt, title+" in the lightbox", func() bool {
		img, ok := tt.AccessByRole(ui.RoleImage, title)
		return ok && img.Bounds.W > 0 && st.VisualRuntime.Lightbox.Open.Peek()
	})
	assertNoFileTab(t, st)
}

func imageTurnItem(id string, at time.Time) protocol.TurnItem {
	return protocol.TurnItem{ID: "ti-" + id, ThreadID: "th-img-1", RunID: "run-1", MessageID: "m-asst", Kind: protocol.TurnItemToolCall,
		Phase: protocol.TurnPhaseDone, ToolName: "show_image", CreatedAt: at, UpdatedAt: at,
		OutputPreview: fmt.Sprintf(`{"id":%q,"version":1,"kind":"image_visual","visualKind":"image","title":"%s.png","width":8,"height":6,"contentType":"image/png"}`, id, id)}
}

func setReply(st *state.AppState, msg protocol.Message, items ...protocol.TurnItem) {
	now := time.Now()
	msg.ID, msg.ThreadID, msg.RunID, msg.Role, msg.Status = "m-asst", "th-img-1", "run-1", protocol.RoleAssistant, "complete"
	msg.CreatedAt, msg.UpdatedAt = now, now
	st.ActiveMessages["th-img-1"] = []protocol.Message{msg}
	st.ActiveTurnItems["th-img-1"] = items
	st.Touch(state.DomainMessages, state.DomainData)
}

// Wherever the chat shows or names an image, a click opens it in the lightbox
// and no tab, and Escape or a click outside goes back to the chat.
func TestEveryImageInTheChatOpensInTheLightbox(t *testing.T) {
	const tid = "th-img-1"
	click := func(label string) func(*testing.T, *ui.Tester) error {
		return func(t *testing.T, tt *ui.Tester) error {
			waitTexts(t, tt, label, func() bool { _, ok := tt.AccessByRole(ui.RoleButton, label); return ok })
			return tt.Click(label)
		}
	}
	att := func(name string) protocol.Attachment {
		return protocol.Attachment{ID: t.Name() + name, Filename: name, MimeType: "image/png"}
	}
	for _, c := range []struct {
		name, title string
		show        func(t *testing.T, st *state.AppState, tt *ui.Tester, dir string)
		click       func(*testing.T, *ui.Tester) error
	}{
		{"sent", "sent.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			setSentUserMessage(st, tid, att("sent.png"))
		}, click("Open sent.png")},
		{"in the composer", "draft.png", func(t *testing.T, _ *state.AppState, tt *ui.Tester, dir string) {
			shot, _ := writeTestPNG(t, dir, "draft.png")
			dropOnComposer(t, tt, shot)
		}, click("Open draft.png")},
		{"in the composer without a preview", "vector.svg", func(t *testing.T, _ *state.AppState, tt *ui.Tester, dir string) {
			path := filepath.Join(dir, "vector.svg")
			if err := os.WriteFile(path, []byte(testSVG), 0o600); err != nil {
				t.Fatal(err)
			}
			dropOnComposer(t, tt, path)
		}, click("Open vector.svg")},
		{"queued", "queued.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			st.QueuedMessages[tid] = []protocol.QueuedMessage{{ID: "q", ThreadID: tid, Text: "And this", Attachments: []protocol.Attachment{att("queued.png")}}}
			st.Touch(state.DomainMessages)
		}, click("Open queued.png")},
		{"queued beyond the previews", "q4.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			st.QueuedMessages[tid] = []protocol.QueuedMessage{{ID: "q", ThreadID: tid, Attachments: []protocol.Attachment{att("q1.png"), att("q2.png"), att("q3.png"), att("q4.png"), att("q5.png")}}}
			st.Touch(state.DomainMessages)
		}, click("Open 2 more images")},
		{"annotation in the composer", "browser-annotation-7.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			st.AddAnnotationToChat(tid, "browser-annotation-7", []byte(annotationJSON), testPNG(t))
		}, click("Open screenshot of Make the title red")},
		{"sent annotation", "browser-annotation-7.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, dir string) {
			setSentUserMessage(st, tid, att("browser-annotation-7.png"),
				protocol.Attachment{ID: t.Name() + "json", Filename: "browser-annotation-7" + protocol.AnnotationFileSuffix, MimeType: protocol.AnnotationMIME})
		}, click("Open screenshot of Make the title red")},
		{"shown by the agent", "agent-shot.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			setReply(st, protocol.Message{Text: "Here it is."}, imageTurnItem("agent-shot", time.Now()))
		}, click("agent-shot.png")},
		{"linked in a reply", "linked.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			setReply(st, protocol.Message{Text: "See [the shot](shots/linked.png)."})
		}, func(t *testing.T, tt *ui.Tester) error { tt.Frame(); return clickMarkdownLink(tt, "the shot") }},
		{"SVG linked in a reply", "logo.svg", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			setReply(st, protocol.Message{Text: "See [the logo](shots/logo.svg)."})
		}, func(t *testing.T, tt *ui.Tester) error { tt.Frame(); return clickMarkdownLink(tt, "the logo") }},
		{"touched by a tool", "made.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			now := time.Now()
			setReply(st, protocol.Message{}, protocol.TurnItem{ID: "ti-made", ThreadID: tid, RunID: "run-1", MessageID: "m-asst", Kind: protocol.TurnItemFileEdit,
				Phase: protocol.TurnPhaseRunning, ToolName: "edit_file", Title: "Draw a chart", TouchedPaths: []string{"shots/made.png"}, CreatedAt: now, UpdatedAt: now})
		}, func(t *testing.T, tt *ui.Tester) error {
			tt.Frame()
			if _, ok := tt.AccessByRole(ui.RoleButton, "Open shots/made.png"); !ok { // the tools are folded
				i := slices.IndexFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, "Edited a file") })
				if i < 0 {
					return fmt.Errorf("no tools")
				}
				if err := tt.Click(tt.Texts()[i]); err != nil {
					return err
				}
				if err := tt.Click("Edited shots/made.png"); err != nil {
					return err
				}
			}
			return click("Open shots/made.png")(t, tt)
		}},
		{"file of a reply", "part.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			setReply(st, protocol.Message{Text: "Done.", Parts: []protocol.ContentPart{{Type: "mention", Path: "shots/part.png"}}})
		}, click("shots/part.png")},
		{"drive file of a reply", "drive.png", func(t *testing.T, st *state.AppState, _ *ui.Tester, _ string) {
			setReply(st, protocol.Message{Text: "Done.", Parts: []protocol.ContentPart{{Type: "drive_ref", VolumeID: "vol", Path: "shots/drive.png"}}})
		}, click("shots/drive.png")},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, _, tt, dir := lightboxFixture(t)
			db := &lightboxBackend{blobs: map[string][]byte{
				"agent-shot": testPNG(t), "shots/linked.png": testPNG(t), "shots/part.png": testPNG(t), "shots/made.png": testPNG(t), "shots/logo.svg": []byte(testSVG), "vol:shots/drive.png": testPNG(t),
				t.Name() + "json": []byte(annotationJSON),
			}}
			outer := "TestEveryImageInTheChatOpensInTheLightbox"
			for _, n := range []string{"sent.png", "queued.png", "q1.png", "q2.png", "q3.png", "q4.png", "q5.png", "browser-annotation-7.png"} {
				db.blobs[outer+n] = testPNG(t)
			}
			st.Backend = db
			c.show(t, st, tt, dir)

			for _, dismiss := range []func(){
				func() { tt.Key(0, ui.KeyEscape) },
				func() { tt.ClickAt(ui.Point{X: 5, Y: 5}) },
			} {
				if err := c.click(t, tt); err != nil {
					t.Fatalf("%v; texts=%q", err, tt.Texts())
				}
				waitLightboxImage(t, st, tt, c.title)
				dismiss()
				if st.VisualRuntime.Lightbox.Open.Peek() {
					t.Fatal("the lightbox stays open")
				}
				tt.Advance(time.Second)
			}
			assertSignalHygiene(t, tt)
		})
	}
}

// A message's images open together, and closing gives the focus back to the
// image that was clicked.
func TestImagesOfAMessageAreAGallery(t *testing.T) {
	st, _, tt, dir := lightboxFixture(t)
	var atts []protocol.Attachment
	for _, name := range []string{"one.png", "two.png"} {
		path, _ := writeTestPNG(t, dir, name)
		atts = append(atts, protocol.Attachment{ID: "gallery-" + name, Filename: name, MimeType: "image/png", LocalPath: path})
	}
	setSentUserMessage(st, "th-img-1", atts[0], protocol.Attachment{ID: "gallery-notes", Filename: "notes.txt", MimeType: "text/plain"}, atts[1])
	tt.Frame()
	if err := tt.Focus("Open two.png"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyEnter)
	waitLightboxImage(t, st, tt, "two.png")
	if !tt.HasText("2 / 2") {
		t.Fatalf("no place in the gallery: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyRight)
	waitLightboxImage(t, st, tt, "one.png")
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	if !tt.Focused("Open two.png") {
		t.Fatal("closing did not give the focus back to the image")
	}
}

// The composer shows the image that is sent, also if its file changed since.
func TestComposerOpensTheImageThatIsSent(t *testing.T) {
	st, ub, tt, dir := lightboxFixture(t)
	shot, data := writeTestPNG(t, dir, "shot.png")
	ub.uploadAtt = protocol.Attachment{ID: "att-shot", SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	dropOnComposer(t, tt, shot)
	st.Backend = &lightboxBackend{blobs: map[string][]byte{"att-shot": data}}
	load := func() []byte {
		t.Helper()
		if err := tt.Click("Open shot.png"); err != nil {
			t.Fatal(err)
		}
		im, err := st.VisualRuntime.Lightbox.Images.Peek()[0].Load()(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		tt.Key(0, ui.KeyEscape)
		tt.Advance(time.Second)
		return im.Data
	}
	if !bytes.Equal(load(), data) {
		t.Error("shows another image")
	}
	if err := os.WriteFile(shot, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(load(), data) {
		t.Error("shows the changed file, which isn't sent")
	}
	// Nor if the hub can't be asked.
	st.Backend = &lightboxBackend{errs: map[string]error{"att-shot": errors.New("the connection dropped")}}
	if err := tt.Click("Open shot.png"); err != nil {
		t.Fatal(err)
	}
	if im, err := st.VisualRuntime.Lightbox.Images.Peek()[0].Load()(t.Context()); err == nil || len(im.Data) != 0 {
		t.Errorf("shows %q, %v", im.Data, err)
	}
}

// On a remote hub, the lightbox opens at once and says that it loads, then why
// it could not, and loads again when asked.
func TestRemoteImageLoadsFailsAndRetries(t *testing.T) {
	st, _, tt, _ := lightboxFixture(t)
	db := &lightboxBackend{blobs: map[string][]byte{"att-slow": testPNG(t)}}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1", protocol.Attachment{ID: "att-slow", Filename: "slow.png", MimeType: "image/png", LocalPath: "/hub/only/slow.png"})
	waitTexts(t, tt, "the preview", func() bool { _, ok := tt.Find("Image slow.png"); return ok })

	wait := make(chan struct{})
	db.set("att-slow", errors.New("the connection dropped"), wait)
	if err := tt.Click("Open slow.png"); err != nil {
		t.Fatal(err)
	}
	waitTexts(t, tt, "the loading state", func() bool { return tt.HasText("Loading image…") })
	close(wait)
	waitTexts(t, tt, "the error", func() bool { return tt.HasText("the connection dropped") })
	if tt.HasText("Reveal in Finder") {
		t.Fatal("offers a file that is on another computer")
	}
	db.set("", nil, nil)
	if err := tt.Click("Try again"); err != nil {
		t.Fatal(err)
	}
	waitLightboxImage(t, st, tt, "slow.png")
}

// An image that has no preview keeps its chip, and the lightbox says why it
// doesn't show and offers the file, as the pane tab did.
func TestImageThatCannotBeShownOffersItsFile(t *testing.T) {
	st, _, tt, dir := lightboxFixture(t)
	path := filepath.Join(dir, "broken.png")
	if err := os.WriteFile(path, []byte("not really a png"), 0o600); err != nil {
		t.Fatal(err)
	}
	setSentUserMessage(st, "th-img-1", protocol.Attachment{ID: "att-broken", Filename: "broken.png", MimeType: "image/png", LocalPath: path})
	waitTexts(t, tt, "the chip", func() bool { return tt.HasText("broken.png") })
	if err := tt.Click("broken.png"); err != nil {
		t.Fatal(err)
	}
	waitTexts(t, tt, "the error", func() bool { return tt.HasText("Couldn’t load this image") })
	if !tt.HasText("Reveal in Finder") {
		t.Fatalf("no way to the file: %q", tt.Texts())
	}
	assertNoFileTab(t, st)
}

// moveToFarHost puts the fixture's thread on a remote host.
func moveToFarHost(t *testing.T, st *state.AppState) {
	t.Helper()
	st.Hosts = []protocol.Host{{ID: "far", Name: "Far", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline}}
	th, ok := st.FindThread("th-img-1")
	if !ok {
		t.Fatal("no thread")
	}
	moved := *th
	moved.HostID = "far"
	st.UpsertThread(moved)
}

// An attachment's path is on the thread's host, so for a remote one the
// lightbox doesn't take a file of this computer that has the same path.
func TestImageOfARemoteThreadIsNotReadFromThisComputer(t *testing.T) {
	st, _, tt, dir := lightboxFixture(t)
	st.Backend = &lightboxBackend{}
	moveToFarHost(t, st)
	path, _ := writeTestPNG(t, dir, "far.png")
	setSentUserMessage(st, "th-img-1", protocol.Attachment{ID: "att-far-path", Filename: "far.png", MimeType: "image/png", LocalPath: path})
	waitTexts(t, tt, "the image", func() bool { _, ok := tt.AccessByRole(ui.RoleButton, "Open far.png"); return ok })
	if err := tt.Click("Open far.png"); err != nil {
		t.Fatal(err)
	}
	waitTexts(t, tt, "the error", func() bool { return tt.HasText(errHubUnreachable.Error()) })
	if tt.HasText("Reveal in Finder") {
		t.Fatal("offers a file that is on another computer")
	}
}

// An image file is read from the thread's host, and again each time it is
// opened or reloaded, as it may have changed.
func TestLinkedImageIsReadFromTheThreadsHost(t *testing.T) {
	st, _, tt, _ := lightboxFixture(t)
	db := &lightboxBackend{blobs: map[string][]byte{"shots/shot.png": testPNG(t)}}
	st.Backend = db
	moveToFarHost(t, st)
	setReply(st, protocol.Message{Text: "See [the shot](shots/shot.png)."})
	for range 2 {
		tt.Frame()
		if err := clickMarkdownLink(tt, "the shot"); err != nil {
			t.Fatal(err)
		}
		waitLightboxImage(t, st, tt, "shot.png")
		reads := db.count("shots/shot.png")
		if err := tt.Click("Reload image"); err != nil {
			t.Fatal(err)
		}
		waitTexts(t, tt, "another read", func() bool { return db.count("shots/shot.png") == reads+1 })
		waitLightboxImage(t, st, tt, "shot.png")
		tt.Key(0, ui.KeyEscape)
		tt.Advance(time.Second)
	}
	db.lbMu.Lock()
	defer db.lbMu.Unlock()
	if want := []string{"far", "far", "far", "far"}; !slices.Equal(db.hosts, want) {
		t.Fatalf("read from hosts %q, want %q", db.hosts, want)
	}
}

// Other files still open beside the chat.
func TestOtherFilesStillOpenInATab(t *testing.T) {
	st, _, tt, dir := lightboxFixture(t)
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	setSentUserMessage(st, "th-img-1", protocol.Attachment{ID: "att-notes", Filename: "notes.txt", MimeType: "text/plain", LocalPath: notes})
	tt.Frame()
	if err := tt.Click("notes.txt"); err != nil {
		t.Fatal(err)
	}
	if tab := findPaneTab(st.LayoutForThread("th-img-1").Root, state.PaneAttachment); tab == nil || tab.Title != "notes.txt" {
		t.Fatalf("tab = %+v", tab)
	}
	setReply(st, protocol.Message{Text: "See [the code](main.go)."})
	tt.Frame()
	if err := clickMarkdownLink(tt, "the code"); err != nil {
		t.Fatal(err)
	}
	if tab := findPaneTab(st.LayoutForThread("th-img-1").Root, state.PaneFile); tab == nil || tab.Path != "main.go" {
		t.Fatalf("tab = %+v", tab)
	}
	if st.VisualRuntime.Lightbox.Open.Peek() {
		t.Fatal("the lightbox opened")
	}
}
