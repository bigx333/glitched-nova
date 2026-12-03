package thread_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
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
