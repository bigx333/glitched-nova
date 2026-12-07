package thread

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestComposerUploadsPendingBlocksSubmit(t *testing.T) {
	cs := newComposerState()
	if composerUploadsPending(cs) {
		t.Fatal("no uploads in flight must not block sending")
	}
	cs.PendingUploads.Set(2) // e.g. a two-file drop, neither finished
	if !composerUploadsPending(cs) {
		t.Fatal("in-flight batch uploads must block sending")
	}
	cs.PendingUploads.Set(cs.PendingUploads.Peek() - 1) // first upload done, second still pending
	if !composerUploadsPending(cs) {
		t.Fatal("sending must wait for the whole batch, not just the first upload")
	}
	cs.PendingUploads.Set(cs.PendingUploads.Peek() - 1)
	if composerUploadsPending(cs) {
		t.Fatal("sending must be allowed once every upload finished")
	}
}

func TestClipboardTextIsFileNames(t *testing.T) {
	files := []string{"/Users/me/Desktop/shot.png", "/Users/me/Desktop/two.png"}
	for text, want := range map[string]bool{
		"":                          true,
		"shot.png":                  true,
		"shot.png\ntwo.png":         true,
		"/Users/me/Desktop/two.png": true,
		"see the screenshot":        false,
		"shot.png\nand some notes":  false,
	} {
		if got := clipboardTextIsFileNames(text, files); got != want {
			t.Errorf("clipboardTextIsFileNames(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestPrunePastedImagesRemovesOnlyOldPastes(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	write := func(name string, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldPaste := write("pasted-image-old.png", 48*time.Hour)
	newPaste := write("pasted-image-new.png", time.Minute)
	other := write("keep-me.png", 48*time.Hour)

	prunePastedImages(dir, pastedImageRetention, now)

	if _, err := os.Stat(oldPaste); !os.IsNotExist(err) {
		t.Fatalf("expected old pasted image removed, stat err=%v", err)
	}
	for _, p := range []string{newPaste, other} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s kept: %v", filepath.Base(p), err)
		}
	}
}

func TestComposerUploadQueueKeepsOrderAndRunsOneAtATime(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	cs := newComposerState()

	// While an upload is in flight, new files wait in the queue unread.
	cs.uploadRunning = true
	attachLocalFiles(nil, cs, "", paths)
	if atts := cs.Attachments.Peek(); len(atts) != 0 || len(cs.uploadQueue) != 3 || cs.PendingUploads.Peek() != 3 {
		t.Fatalf("files must queue behind the running upload: attachments=%d queue=%d pending=%d",
			len(atts), len(cs.uploadQueue), cs.PendingUploads.Peek())
	}
	if !composerUploadsPending(cs) {
		t.Fatal("queued uploads must block sending")
	}

	// The running upload finishes: the queue drains in input order.
	cs.uploadRunning = false
	startNextUpload(nil, cs)
	var got []string
	for _, a := range cs.Attachments.Peek() {
		got = append(got, a.Filename)
	}
	if want := []string{"a.txt", "b.txt", "c.txt"}; !slices.Equal(got, want) {
		t.Fatalf("attachments out of order: got %v, want %v", got, want)
	}
	if cs.PendingUploads.Peek() != 0 || cs.uploadRunning || len(cs.uploadQueue) != 0 {
		t.Fatalf("queue must be drained: pending=%d running=%v queue=%d", cs.PendingUploads.Peek(), cs.uploadRunning, len(cs.uploadQueue))
	}
}

func TestComposerUploadQueueSkipsUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	ok := filepath.Join(dir, "ok.txt")
	if err := os.WriteFile(ok, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cs := newComposerState()
	attachLocalFiles(nil, cs, "", []string{filepath.Join(dir, "missing.txt"), ok})
	if atts := cs.Attachments.Peek(); len(atts) != 1 || atts[0].Filename != "ok.txt" {
		t.Fatalf("a failed read must not stall the queue: %+v", atts)
	}
	if cs.PendingUploads.Peek() != 0 || cs.uploadRunning {
		t.Fatalf("pending=%d running=%v after queue drained", cs.PendingUploads.Peek(), cs.uploadRunning)
	}
}
