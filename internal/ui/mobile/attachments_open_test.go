package mobile

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
)

// withLightbox gives the phone the lightbox, and returns the names of the
// images it was opened with, the shown one first. It closes it again.
func withLightbox(t *testing.T, st *state.AppState, tt *ui.Tester) (opened func() []string) {
	t.Helper()
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	st.VisualRuntime = rt
	rt.AttachFactory(nil, func(f func()) { f() })
	return func() []string {
		tt.Frame()
		if !rt.Lightbox.Open.Peek() {
			return nil
		}
		rt.Lightbox.Open.Set(false)
		images := rt.Lightbox.Images.Peek()
		names := []string{images[rt.Lightbox.ImageIndex.Peek()].Title}
		for _, im := range images {
			if im.Title != names[0] {
				names = append(names, im.Title)
			}
		}
		tt.Frame()
		return names
	}
}

// swipeDraftFiles brings the last of the picked files into view.
func swipeDraftFiles(t *testing.T, tt *ui.Tester, first string) {
	t.Helper()
	r := findRect(t, tt, first)
	at := ui.Point{X: 280, Y: r.Y + r.H/2}
	tt.FingerDown(at)
	for range 12 {
		at.X -= 20
		tt.FingerMove(at)
		advanceFrames(tt, 16*time.Millisecond)
	}
	advanceFrames(tt, time.Second)
	tt.FingerUp(at)
	advanceFrames(tt, time.Second)
}

func TestPhoneOpensASentFile(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "beach.png", "notes.md")
	opened := withLightbox(t, st, tt)
	pickFrom(t, tt, "Files")
	be.texts = map[string]string{be.uploads[1].ID: "# What we saw"}
	tapByLabel(t, tt, "Send message")
	advanceFrames(tt, time.Second)
	// Where the thread's own files are doesn't matter: the hub has this one.
	st.Threads[0].ProjectID, st.Threads[0].WorktreePath = "", ""
	st.Touch(state.DomainThreads)
	if r := findRect(t, tt, "Open notes.md"); r.H < HitMin || r.X+r.W > 320 {
		t.Errorf("the file is at %+v", r)
	}
	tapByLabel(t, tt, "Open notes.md")
	advanceFrames(tt, time.Second)
	if sh.Page.Key != filesPage || !tt.HasText("What we saw") || !tt.HasText("Sent in this chat") || opened() != nil {
		t.Fatalf("at %+v; texts=%q", sh.Page, tt.Texts())
	}

	// There is nothing to save it to, so it can't be edited like a thread's file.
	if f := sh.openedFiles[sh.Page.ID]; !f.code.ReadOnly || f.edit != nil || f.placed || len(f.files.open) != 0 || tt.HasText("Edit") || !tt.HasText("Code") {
		t.Errorf("read only %v, placed %v, %d texts open; texts=%q", f.code.ReadOnly, f.placed, len(f.files.open), tt.Texts())
	}

	// It opens again after the app was closed, and says when the hub lost it.
	be.texts = map[string]string{}
	at := parseFileAt(sh.Page.ID)
	if at != (fileAt{thread: "th-1", path: "notes.md", file: true, attachment: be.uploads[1].ID}) || at.id() != sh.Page.ID {
		t.Errorf("the page is of %+v", at)
	}
	tapByLabel(t, tt, "Reload file")
	advanceFrames(tt, time.Second)
	if !tt.HasText("The hub no longer has this file.") {
		t.Errorf("texts=%q", tt.Texts())
	}
	sh.goBack(st)
	advanceFrames(tt, time.Second)
	if _, ok := tt.Find("Open notes.md"); !ok || sh.ActiveThreadID != "th-1" {
		t.Error("back doesn't lead to the chat")
	}
}

type sentFileHub struct{ *filesHub }

func (sentFileHub) DownloadAttachment(context.Context, string) ([]byte, error) {
	return []byte("as it was sent"), nil
}

// A sent file and an unsaved one of the thread can have the same name.
func TestPhoneSentFileBesideAnUnsavedOne(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	st.Backend = sentFileHub{hub}
	mine := openThreadFile(tt, sh, "go.mod")
	typeInFile(tt, mine, "not saved yet")
	sh.openAttachment("th-1", protocol.Attachment{ID: "att-1", Filename: "go.mod"})
	advanceFrames(tt, 200*time.Millisecond)
	if sent := sh.openedFiles[sh.Page.ID]; sent == mine || !sent.code.ReadOnly || sent.code.Buffer.String() != "as it was sent" {
		t.Fatalf("shows %q; texts=%q", sent.code.Buffer.String(), tt.Texts())
	}
	wantNoTexts(t, tt, "Discard")
	back(tt)
	if d := unsavedFile(sh, "go.mod"); d == nil || d.Buffer.String() != "not saved yet" || len(hub.writes) != 0 {
		t.Errorf("the unsaved text is %+v, wrote %d", d, len(hub.writes))
	}
	wantTexts(t, tt, "Discard")
}

// An image can be looked at while it is still in the composer, also if it
// didn't get to the hub.
func TestPhoneOpensAnImageBeforeSending(t *testing.T) {
	be, st, _, tt, _ := pickPhone(t, "th-1", "beach.png", "notes.txt", "pier.png")
	opened := withLightbox(t, st, tt)
	be.err = errors.New("no space left")
	pickFrom(t, tt, "Files")
	open, remove := findRect(t, tt, "Open pier.png"), findRect(t, tt, "Remove pier.png")
	if left := remove.X - open.X; left < HitMin || open.H < HitMin {
		t.Errorf("Remove at %+v leaves too little of %+v", remove, open)
	}
	if _, ok := tt.Find("Open notes.txt"); ok {
		t.Error("a file that is no image opens")
	}
	tapByLabel(t, tt, "Open beach.png")
	if st.VisualRuntime.Lightbox.Images.Peek() == nil {
		t.Fatal("beach.png doesn't open")
	}
	load := st.VisualRuntime.Lightbox.Images.Peek()[0].Load()
	if got := opened(); !slices.Equal(got, []string{"beach.png", "pier.png"}) {
		t.Fatalf("opened %q", got)
	}
	if im, err := load(t.Context()); err != nil || len(im.Data) == 0 {
		t.Errorf("loaded %d bytes, %v", len(im.Data), err)
	}

	be.err = nil
	tapByLabel(t, tt, "Try the upload again")
	tt.Frame()
	swipeDraftFiles(t, tt, "Open beach.png")
	tapByLabel(t, tt, "Open pier.png")
	if got := opened(); !slices.Equal(got, []string{"pier.png", "beach.png"}) {
		t.Fatalf("opened %q", got)
	}
	if len(be.downloads) != 0 {
		t.Errorf("asked the hub for %q", be.downloads)
	}
	tapByLabel(t, tt, "Remove pier.png")
	tt.Frame()
	if _, ok := tt.Find("Open pier.png"); ok || opened() != nil {
		t.Error("Remove opens the image, or leaves it")
	}
}

func TestPhoneShowsPicturesOfWaitingMessages(t *testing.T) {
	be, st, _, tt, _ := pickPhone(t, "th-1")
	opened := withLightbox(t, st, tt)
	file := func(name string) protocol.Attachment { return protocol.Attachment{ID: "att-" + name, Filename: name} }
	changeChat(st, tt, func() {
		st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run-1"
		st.QueuedMessages["th-1"] = []protocol.QueuedMessage{
			{ID: "q-1", ThreadID: "th-1", Text: "Like this", Attachments: []protocol.Attachment{file("beach.png")}},
			{ID: "q-2", ThreadID: "th-1", Attachments: []protocol.Attachment{file("notes.txt"), file("pier.png"), file("harbor.png")}},
		}
	})
	if !tt.HasText("notes.txt, pier.png, harbor.png") || !tt.HasText("+1") {
		t.Errorf("texts=%q", tt.Texts())
	}
	for label, want := range map[string][]string{"Open beach.png": {"beach.png"}, "Open 2 images": {"pier.png", "harbor.png"}} {
		if r := findRect(t, tt, label); r.W < HitMin || r.H < HitMin {
			t.Errorf("%s is %+v", label, r)
		}
		tapByLabel(t, tt, label)
		if got := opened(); !slices.Equal(got, want) {
			t.Errorf("%s opened %q", label, got)
		}
	}
	if r := findRect(t, tt, "Cancel queued message: Like this"); r.X+r.W > 320 {
		t.Errorf("Cancel is at %+v", r)
	}

	// Also of messages that wait for the machine, and that didn't arrive.
	for name, put := range map[string]func(protocol.Attachment){
		"waiting": func(a protocol.Attachment) {
			st.UnsentMessages = nil
			st.QueuedMessages["th-1"] = []protocol.QueuedMessage{{ID: "w-1", ThreadID: "th-1", Text: "Later", Mode: protocol.QueuedMessageModeWaiting, Attachments: []protocol.Attachment{a}}}
		},
		"unsent": func(a protocol.Attachment) {
			st.QueuedMessages["th-1"] = nil
			st.UnsentMessages = map[string][]state.UnsentMessage{"th-1": {{CommandID: "c-1", Text: "Again", HubID: st.ActiveHub.ID, Attachments: []protocol.Attachment{a}}}}
		},
	} {
		changeChat(st, tt, func() { put(file(name + ".png")) })
		advanceFrames(tt, time.Second)
		open := findRect(t, tt, "Open "+name+".png")
		if r, ok := tt.Find(name + ".png"); !ok || r.W < 30 || r.X < open.X || r.X+r.W > open.X+open.W {
			t.Errorf("%s: the picture is at %+v (shown: %v), its button at %+v", name, r, ok, open)
		}
		if !slices.Contains(be.downloads, "att-"+name+".png") {
			t.Errorf("%s: its picture wasn't loaded: %q", name, be.downloads)
		}
		tapByLabel(t, tt, "Open "+name+".png")
		if got := opened(); !slices.Equal(got, []string{name + ".png"}) {
			t.Errorf("%s opened %q", name, got)
		}
	}
}

// A pasted image that didn't get to the hub yet is only on the phone, however
// long that takes.
func TestPhoneKeepsAPastedImageThatWaits(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	be, _, sh, tt, _ := pickPhone(t, "th-1")
	be.err = errors.New("no space left")
	paste := func() {
		sh.ComposerEl.Focus()
		tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, testPhoto(40, 30)))))
		tt.Key(ui.Cmd, ui.KeyV)
		tt.Frame()
	}
	paste()
	first := sh.DraftFiles()[0].Path
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(first, old, old); err != nil {
		t.Fatal(err)
	}
	paste()
	if _, err := os.Stat(first); err != nil || len(sh.DraftFiles()) != 2 {
		t.Errorf("%d drafts, the first is gone: %v", len(sh.DraftFiles()), err)
	}
}

// What is sent is what the hub has, also if the file changed since.
func TestPhoneOpensTheImageThatIsSent(t *testing.T) {
	be, st, _, tt, paths := pickPhone(t, "th-1", "beach.png")
	opened := withLightbox(t, st, tt)
	pickFrom(t, tt, "Files")
	load := func() []byte {
		t.Helper()
		tapByLabel(t, tt, "Open beach.png")
		im, err := st.VisualRuntime.Lightbox.Images.Peek()[0].Load()(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		opened()
		return im.Data
	}
	if load(); len(be.downloads) != 0 {
		t.Errorf("asked the hub for %q", be.downloads)
	}
	if err := os.WriteFile(paths[0], testPhoto(8, 8), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := load(); !bytes.Equal(got, testPhoto(40, 30)) || len(be.downloads) != 1 {
		t.Errorf("shows %d bytes of another image, asked the hub for %q", len(got), be.downloads)
	}
}

func TestPhonePastesAnImage(t *testing.T) {
	be, _, sh, tt, _ := pickPhone(t, "th-1")
	photo := transfer.Bytes(transfer.PNG, testPhoto(40, 30))
	paste := func(reps ...transfer.Representation) {
		sh.ComposerEl.Focus()
		tt.SetClipboardData(transfer.New(transfer.NewItem(reps...)))
		tt.Key(ui.Cmd, ui.KeyV)
		tt.Frame()
	}
	paste(photo)
	if len(be.uploads) != 1 || !strings.HasPrefix(be.uploads[0].Filename, "pasted-image-") || be.uploads[0].MimeType != "image/png" || be.uploads[0].ThreadID != "th-1" {
		t.Fatalf("uploaded %+v", be.uploads)
	}
	// Android has the address of a copied image as text.
	paste(photo, transfer.Bytes(transfer.Text, []byte("content://media/external/images/7")))
	if len(be.uploads) != 2 || sh.DraftText != "" {
		t.Errorf("uploaded %+v, the draft is %q", be.uploads, sh.DraftText)
	}
	tapByLabel(t, tt, "Remove "+be.uploads[1].Filename)
	be.uploads = be.uploads[:1]
	// Cells of a table come as both.
	paste(photo, transfer.Bytes(transfer.Text, []byte("a cell")))
	if len(be.uploads) != 1 || sh.DraftText != "a cell" {
		t.Errorf("uploaded %+v, the draft is %q", be.uploads, sh.DraftText)
	}
	path := sh.DraftFiles()[0].Path
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 1 || !slices.Equal(be.sent[0].AttachmentIDs, []string{be.uploads[0].ID}) {
		t.Errorf("sent %+v", be.sent)
	}
	gone(t, path)
}
