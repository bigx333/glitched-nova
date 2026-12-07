package thread_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

type downloadBackend struct {
	mockUploadBackend
	blobs     map[string][]byte
	errs      map[string]error // per-ID failure; a missing blob fails transiently
	downloads []string
}

var errHubUnreachable = errors.New("hub unreachable")

func (m *downloadBackend) DownloadAttachment(_ context.Context, attachmentID string) ([]byte, error) {
	m.downloads = append(m.downloads, attachmentID)
	if err := m.errs[attachmentID]; err != nil {
		return nil, err
	}
	data, ok := m.blobs[attachmentID]
	if !ok {
		return nil, errHubUnreachable
	}
	return data, nil
}

func setSentUserMessage(st *state.AppState, tid string, atts ...protocol.Attachment) {
	now := time.Now()
	st.ActiveMessages[tid] = []protocol.Message{{
		ID:          "m-user-att",
		ThreadID:    tid,
		Role:        protocol.RoleUser,
		Status:      "complete",
		Text:        "Look at this",
		Attachments: atts,
		CreatedAt:   now,
		UpdatedAt:   now,
	}}
	st.Touch(state.DomainMessages)
}

func findPaneTab(n *state.TileNode, kind state.PaneKind) *state.PaneTab {
	if n == nil {
		return nil
	}
	if n.IsSplit {
		if tab := findPaneTab(n.First, kind); tab != nil {
			return tab
		}
		return findPaneTab(n.Second, kind)
	}
	for i := range n.Tabs {
		if n.Tabs[i].Kind == kind {
			return &n.Tabs[i]
		}
	}
	return nil
}

func TestSentUserMessageImageShowsThumbnailNotChip(t *testing.T) {
	st, _, tt, dir := imageComposerFixture(t, true)
	shot, _ := writeTestPNG(t, dir, "screenshot.png")
	setSentUserMessage(st, "th-img-1", protocol.Attachment{
		ID: "att-sent-png", Filename: "screenshot.png", MimeType: "image/png", LocalPath: shot,
	})
	tt.Frame()

	if _, ok := tt.Find("Image screenshot.png"); !ok {
		t.Fatalf("expected thumbnail for screenshot.png; texts=%q", tt.Texts())
	}
	if slices.Contains(tt.Texts(), "screenshot.png") {
		t.Fatalf("image attachment must not render a file-name chip; texts=%q", tt.Texts())
	}
}

func TestSentUserMessageNonImageKeepsChip(t *testing.T) {
	st, _, tt, dir := imageComposerFixture(t, true)
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	setSentUserMessage(st, "th-img-1", protocol.Attachment{
		ID: "att-sent-txt", Filename: "notes.txt", MimeType: "text/plain", LocalPath: notes,
	})
	tt.Frame()

	if !slices.Contains(tt.Texts(), "notes.txt") {
		t.Fatalf("expected file chip for notes.txt; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Image notes.txt"); ok {
		t.Fatalf("non-image attachment must not get a thumbnail")
	}
}

func TestSentUserMessageThumbnailClickOpensAttachment(t *testing.T) {
	st, _, tt, dir := imageComposerFixture(t, true)
	// No MIME type: the filename's extension alone marks it as an image. The
	// blob itself has none, as novad stores it under its hash.
	shot, _ := writeTestPNG(t, dir, "8c1f0e7a")
	setSentUserMessage(st, "th-img-1", protocol.Attachment{
		ID: "att-sent-click", Filename: "diagram.png", LocalPath: shot,
	})
	tt.Frame()

	if err := tt.Click("Open diagram.png"); err != nil {
		t.Fatalf("click thumbnail: %v; texts=%q", err, tt.Texts())
	}
	tab := findPaneTab(st.LayoutForThread("th-img-1").Root, state.PaneAttachment)
	if tab == nil {
		t.Fatalf("expected an attachment pane tab after clicking the thumbnail")
	}
	if tab.ResourceID != "att-sent-click" || tab.Path != shot || tab.Title != "diagram.png" {
		t.Fatalf("unexpected attachment tab: %+v", *tab)
	}
	waitForPaneImage(t, st, "th-img-1", *tab, "Image diagram.png")
}

func TestSentUserMessageRemoteThumbnailClickDownloadsAttachment(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	db := &downloadBackend{blobs: map[string][]byte{"att-remote-click": testPNG(t)}}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1", protocol.Attachment{
		ID: "att-remote-click", Filename: "far.png", MimeType: "image/png", LocalPath: "/hub/only/far.png",
	})
	tt.Frame()

	if err := tt.Click("Open far.png"); err != nil {
		t.Fatalf("click thumbnail: %v; texts=%q", err, tt.Texts())
	}
	tab := findPaneTab(st.LayoutForThread("th-img-1").Root, state.PaneAttachment)
	if tab == nil {
		t.Fatalf("expected an attachment pane tab after clicking the thumbnail")
	}
	waitForPaneImage(t, st, "th-img-1", *tab, "Image far.png")
	if n := len(db.downloads); n != 2 {
		t.Fatalf("downloads = %v, want thumbnail + pane", db.downloads)
	}
}

// waitForPaneImage renders the attachment pane tab until it shows the image.
func waitForPaneImage(t *testing.T, st *state.AppState, threadID string, tab state.PaneTab, label string) {
	t.Helper()
	mgr := panes.NewManager()
	defer mgr.Close()
	pt := ui.NewTester(func() {
		mgr.RenderPane(st, threadID, tab, "side", true)
	}, 900, 700)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pt.Frame()
		if _, ok := pt.Find(label); ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("attachment pane never showed %q; texts=%q", label, pt.Texts())
}

func TestSentUserMessageRemoteHubDownloadsImage(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	db := &downloadBackend{blobs: map[string][]byte{"att-remote-png": testPNG(t)}}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1",
		protocol.Attachment{ID: "att-remote-png", Filename: "remote.png", MimeType: "image/png", LocalPath: "/hub/only/remote.png"},
		protocol.Attachment{ID: "att-remote-missing", Filename: "gone.png", MimeType: "image/png", LocalPath: "/hub/only/gone.png"},
	)
	tt.Frame()

	if _, ok := tt.Find("Image remote.png"); !ok {
		t.Fatalf("expected downloaded thumbnail for remote.png; downloads=%v texts=%q", db.downloads, tt.Texts())
	}
	if !slices.Contains(tt.Texts(), "gone.png") {
		t.Fatalf("unloadable remote image should fall back to a chip; texts=%q", tt.Texts())
	}
}

func TestSentUserMessageThumbnailRetriesFailedDownload(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	db := &downloadBackend{blobs: map[string][]byte{}}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1",
		protocol.Attachment{ID: "att-retry-png", Filename: "retry.png", MimeType: "image/png"})
	tt.Frame()
	if _, ok := tt.Find("Image retry.png"); ok {
		t.Fatalf("thumbnail must not show while the download fails")
	}
	if !slices.Contains(tt.Texts(), "retry.png") {
		t.Fatalf("failed download should show the chip; texts=%q", tt.Texts())
	}

	// Within the backoff a render does not download again.
	db.blobs["att-retry-png"] = testPNG(t)
	tt.Frame()
	if len(db.downloads) != 1 {
		t.Fatalf("downloads within backoff = %v, want one", db.downloads)
	}

	defer thread.SetSentThumbRetryAfter(0)()
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Image retry.png"); !ok {
		t.Fatalf("expected thumbnail after retry; downloads=%v texts=%q", db.downloads, tt.Texts())
	}
	if len(db.downloads) != 2 {
		t.Fatalf("downloads = %v, want a single retry", db.downloads)
	}
}

func TestSentUserMessageUndecodableImageIsNotRetried(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	db := &downloadBackend{blobs: map[string][]byte{"att-bad-png": []byte("not really a png")}}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1",
		protocol.Attachment{ID: "att-bad-png", Filename: "bad.png", MimeType: "image/png"})
	defer thread.SetSentThumbRetryAfter(0)()
	for range 3 {
		tt.Frame()
	}
	if !slices.Contains(tt.Texts(), "bad.png") {
		t.Fatalf("undecodable image should show the chip; texts=%q", tt.Texts())
	}
	if len(db.downloads) != 1 {
		t.Fatalf("an image that downloads but can't be previewed must not be re-downloaded; downloads=%v", db.downloads)
	}
}

func TestSentUserMessageThumbnailPermanentFailuresAreNotRetried(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	db := &downloadBackend{
		blobs: map[string][]byte{"att-huge-png": testPNG(t)},
		errs: map[string]error{
			"att-gone-png":  fmt.Errorf("%w: HTTP 404", protocol.ErrAttachmentUnavailable),
			"att-large-png": fmt.Errorf("%w: over limit", protocol.ErrAttachmentTooLarge),
		},
	}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1",
		protocol.Attachment{ID: "att-gone-png", Filename: "gone.png", MimeType: "image/png"},
		protocol.Attachment{ID: "att-large-png", Filename: "large.png", MimeType: "image/png"},
		// Too large by its recorded size: never fetched at all.
		protocol.Attachment{ID: "att-huge-png", Filename: "huge.png", MimeType: "image/png", Size: protocol.MaxAttachmentBytes + 1},
	)
	defer thread.SetSentThumbRetryAfter(0)()
	for range 4 {
		tt.Frame()
	}
	for _, name := range []string{"gone.png", "large.png", "huge.png"} {
		if !slices.Contains(tt.Texts(), name) {
			t.Fatalf("%s should show the chip; texts=%q", name, tt.Texts())
		}
	}
	if !slices.Equal(db.downloads, []string{"att-gone-png", "att-large-png"}) {
		t.Fatalf("permanent failures must be fetched once and oversize ones never; downloads=%v", db.downloads)
	}
}

func TestSentUserMessageThumbnailStopsRetryingAfterMaxAttempts(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	db := &downloadBackend{blobs: map[string][]byte{}}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1",
		protocol.Attachment{ID: "att-flaky-png", Filename: "flaky.png", MimeType: "image/png"})
	defer thread.SetSentThumbRetryAfter(0)()
	for range 10 {
		tt.Frame()
	}
	if n := len(db.downloads); n != 5 {
		t.Fatalf("downloads = %d, want 5 attempts then give up", n)
	}
}

// blockingDownloadBackend holds each download until release is closed.
type blockingDownloadBackend struct {
	mockUploadBackend
	data    []byte
	started chan string
	release chan struct{}
	mu      sync.Mutex
	count   int
}

func (m *blockingDownloadBackend) DownloadAttachment(ctx context.Context, attachmentID string) ([]byte, error) {
	m.mu.Lock()
	m.count++
	m.mu.Unlock()
	m.started <- attachmentID
	select {
	case <-m.release:
		return m.data, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// With a live window the load runs off the render goroutine: rendering
// doesn't wait for the download, and frames while it is in flight don't
// start another.
func TestSentUserMessageThumbnailLoadsAsyncWithWindow(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	db := &blockingDownloadBackend{data: testPNG(t), started: make(chan string, 4), release: make(chan struct{})}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1",
		protocol.Attachment{ID: "att-async-png", Filename: "async.png", MimeType: "image/png"})

	st.AttachWindow(&mygo.Window{})
	tt.Frame() // returns although the download blocks
	select {
	case <-db.started:
	case <-time.After(5 * time.Second):
		t.Fatal("download never started")
	}
	tt.Frame()
	if !slices.Contains(tt.Texts(), "async.png") {
		t.Fatalf("chip should show while loading; texts=%q", tt.Texts())
	}
	// Detach before releasing so the apply step runs inline (Dispatch with
	// no window) instead of posting to a main loop the test doesn't run.
	st.AttachWindow(nil)
	close(db.release)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if _, ok := tt.Find("Image async.png"); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := tt.Find("Image async.png"); !ok {
		t.Fatalf("expected thumbnail after async load; texts=%q", tt.Texts())
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.count != 1 {
		t.Fatalf("downloads = %d, want 1", db.count)
	}
}
