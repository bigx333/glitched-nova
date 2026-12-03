package thread_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

type downloadBackend struct {
	mockUploadBackend
	blobs     map[string][]byte
	downloads []string
}

func (m *downloadBackend) DownloadAttachment(_ context.Context, attachmentID string) ([]byte, error) {
	m.downloads = append(m.downloads, attachmentID)
	data, ok := m.blobs[attachmentID]
	if !ok {
		return nil, os.ErrNotExist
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
	// No MIME type: the extension alone marks it as an image.
	shot, _ := writeTestPNG(t, dir, "diagram.png")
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
	pt := ui.NewTester(func(c *ui.Context) {
		mgr.RenderPane(c, st, threadID, tab, "side", true)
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
