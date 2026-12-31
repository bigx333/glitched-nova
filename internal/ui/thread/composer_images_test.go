package thread_test

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 6))
	for y := range 6 {
		for x := range 8 {
			img.Set(x, y, color.RGBA{R: 200, G: uint8(x * 30), B: 80, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// imageComposerFixture sets up a ChatView whose thread runs on a provider
// with the given image capability, backed by an upload-capable mock.
func imageComposerFixture(t *testing.T, images bool) (*state.AppState, *mockUploadBackend, *ui.Tester, string) {
	t.Helper()
	return imageComposerFixtureView(t, images, nil, nil)
}

// imageComposerFixtureView is imageComposerFixture with before run on the
// state before view, ChatView of the thread when nil, mounts.
func imageComposerFixtureView(t *testing.T, images bool, before func(st *state.AppState), view func(st *state.AppState)) (*state.AppState, *mockUploadBackend, *ui.Tester, string) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir()) // pasted images land here
	ub := &mockUploadBackend{}
	st := state.NewAppState(ub)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{
		ID:            "codex",
		Name:          "Codex",
		Available:     true,
		Authenticated: true,
		DefaultModel:  "gpt-5",
		Capabilities:  protocol.ProviderCapabilities{Images: images},
		Models:        []protocol.ModelInfo{{ID: "gpt-5", ProviderID: "codex", Name: "GPT-5", Enabled: true, SupportsEffort: true}},
	}})
	dir := t.TempDir()
	tid := "th-img-1"
	st.UpsertThread(protocol.Thread{
		ID:           tid,
		Title:        "Image composer test",
		Status:       protocol.ThreadStatusIdle,
		ProviderID:   "codex",
		ModelID:      "gpt-5",
		WorktreePath: dir,
	})
	if before != nil {
		before(st)
	}
	if view == nil {
		view = func(st *state.AppState) { thread.ChatView(st, tid) }
	}
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(ui.Untrack(c.Theme).Dark, s.Color{})
		view(st)
	}, 920, 760)
	t.Cleanup(tt.Close)
	return st, ub, tt, dir
}

func writeTestPNG(t *testing.T, dir, name string) (string, []byte) {
	t.Helper()
	data := testPNG(t)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	return path, data
}

func dropOnComposer(t *testing.T, tt *ui.Tester, paths ...string) {
	t.Helper()
	r, ok := tt.Find("Ask anything, / for commands, @ for context")
	if !ok {
		t.Fatalf("composer text area not found; texts=%q", tt.Texts())
	}
	if !tt.DropFiles(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}, paths...) {
		t.Fatalf("composer did not take dropped files")
	}
}

func TestComposerDroppedImageShowsThumbnailAndSendsID(t *testing.T) {
	_, ub, tt, dir := imageComposerFixture(t, true)
	shot, data := writeTestPNG(t, dir, "shot.png")
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	dropOnComposer(t, tt, shot, notes)

	if len(ub.uploads) != 2 {
		t.Fatalf("expected 2 uploads, got %d", len(ub.uploads))
	}
	if up := ub.uploads[0]; up.Filename != "shot.png" || up.MimeType != "image/png" || !bytes.Equal(up.Data, data) {
		t.Fatalf("unexpected image upload: %+v", up.Filename)
	}
	if _, ok := tt.Find("Preview of shot.png"); !ok {
		t.Fatalf("expected thumbnail for shot.png; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Preview of notes.txt"); ok {
		t.Fatalf("non-image attachment must not get a thumbnail")
	}
	if !tt.HasText("notes.txt") {
		t.Fatalf("expected file chip for notes.txt; texts=%q", tt.Texts())
	}

	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	if len(ub.sentMessages) != 1 || len(ub.sentMessages[0].AttachmentIDs) != 2 {
		t.Fatalf("expected one send with 2 attachment IDs, got %+v", ub.sentMessages)
	}
	if _, ok := tt.Find("Preview of shot.png"); ok {
		t.Fatalf("thumbnail should clear after send")
	}
}

func TestComposerThumbnailRemoveButton(t *testing.T) {
	_, _, tt, dir := imageComposerFixture(t, true)
	shot, _ := writeTestPNG(t, dir, "shot.png")
	dropOnComposer(t, tt, shot)

	if _, ok := tt.Find("Preview of shot.png"); !ok {
		t.Fatalf("expected thumbnail; texts=%q", tt.Texts())
	}
	if err := tt.Click("Remove shot.png"); err != nil {
		t.Fatalf("click remove: %v", err)
	}
	if _, ok := tt.Find("Preview of shot.png"); ok {
		t.Fatalf("thumbnail still shown after remove; texts=%q", tt.Texts())
	}
}

// COMP-19. The entire paste goes out as the file shown in the composer.
func TestComposerPastedLongTextIsAttached(t *testing.T) {
	_, ub, tt, _ := imageComposerFixture(t, true)
	ub.uploadAtt.ID = "pasted-file"
	const field = "Ask anything, / for commands, @ for context"
	if err := tt.Click(field); err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("0123456789 é\n", 5000)
	tt.SetClipboard(text)
	tt.Key(ui.Cmd, ui.KeyV)
	if len(ub.uploads) != 1 {
		t.Fatalf("%d uploads", len(ub.uploads))
	}
	up := ub.uploads[0]
	if string(up.Data) != text || !strings.HasPrefix(up.Filename, "pasted-text-") || !strings.HasPrefix(up.MimeType, "text/plain") {
		t.Errorf("uploaded %d bytes as %s, %s", len(up.Data), up.Filename, up.MimeType)
	}
	if info, _ := tt.AccessNamed(field); info.Value != "" {
		t.Errorf("%d bytes are in the field too", len(info.Value))
	}
	tt.Frame()
	if _, ok := tt.Find("Remove " + up.Filename); !ok {
		t.Fatalf("no chip for %s", up.Filename)
	}
	if err := tt.Click("Send"); err != nil {
		t.Fatal(err)
	}
	if sent := ub.sentMessages; len(sent) != 1 || sent[0].Text != "" || !slices.Equal(sent[0].AttachmentIDs, []string{"pasted-file"}) {
		t.Fatalf("sent %+v", sent)
	}
}

func TestComposerPastedLongTextIsNotLost(t *testing.T) {
	const field = "Ask anything, / for commands, @ for context"
	text := strings.Repeat("0123456789\n", 4000) + "end"
	paste := func(t *testing.T, tt *ui.Tester) {
		if err := tt.Click(field); err != nil {
			t.Fatal(err)
		}
		tt.SetClipboard(text)
		tt.Key(ui.Cmd, ui.KeyV)
		tt.Frame()
	}
	t.Run("the upload fails", func(t *testing.T) {
		_, ub, tt, _ := imageComposerFixture(t, true)
		ub.uploadErr = errors.New("no hub")
		paste(t, tt)
		if err := tt.Click("Send"); err != nil {
			t.Fatal(err)
		}
		if len(ub.sentMessages) != 1 || ub.sentMessages[0].Text != text {
			t.Errorf("the text isn't sent in full: %d messages", len(ub.sentMessages))
		}
	})
	t.Run("the thread is being made", func(t *testing.T) {
		st, ub, tt, _ := imageComposerFixture(t, true)
		if err := tt.Click(field); err != nil {
			t.Fatal(err)
		}
		st.PendingLaunches["th-img-1"] = &state.PendingLaunch{}
		tt.SetClipboard(text)
		tt.Key(ui.Cmd, ui.KeyV)
		if len(ub.uploads) != 0 {
			t.Errorf("%d uploads to a thread that isn't there", len(ub.uploads))
		}
	})
}

func TestComposerPastedImageUploadsAndAttaches(t *testing.T) {
	_, ub, tt, _ := imageComposerFixture(t, true)
	data := testPNG(t)

	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, data))))
	tt.Key(ui.Cmd, ui.KeyV)

	if len(ub.uploads) != 1 {
		t.Fatalf("expected 1 upload from paste, got %d", len(ub.uploads))
	}
	up := ub.uploads[0]
	if up.MimeType != "image/png" || !strings.HasPrefix(up.Filename, "pasted-image-") || !bytes.Equal(up.Data, data) {
		t.Fatalf("unexpected paste upload: %s %s", up.Filename, up.MimeType)
	}
	if _, ok := tt.Find("Preview of " + up.Filename); !ok {
		t.Fatalf("expected thumbnail for pasted image; texts=%q", tt.Texts())
	}

	// Text still pastes as text.
	tt.SetClipboard("plain words")
	tt.Key(ui.Cmd, ui.KeyV)
	if len(ub.uploads) != 1 {
		t.Fatalf("text paste must not upload, got %d uploads", len(ub.uploads))
	}
	if info, _ := tt.AccessNamed("Ask anything, / for commands, @ for context"); info.Value != "plain words" {
		t.Fatalf("expected pasted text in draft, got %q", info.Value)
	}

	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	if len(ub.sentMessages) != 1 || !slices.Equal(ub.sentMessages[0].AttachmentIDs, []string{"att-uploaded-42"}) {
		t.Fatalf("expected send with pasted attachment ID, got %+v", ub.sentMessages)
	}
}

func TestComposerPickerAttachesMultipleFiles(t *testing.T) {
	_, ub, tt, dir := imageComposerFixture(t, true)
	a, _ := writeTestPNG(t, dir, "a.png")
	b, _ := writeTestPNG(t, dir, "b.png")
	prev := thread.OnPickAttachmentFiles
	defer func() { thread.OnPickAttachmentFiles = prev }()
	thread.OnPickAttachmentFiles = func(cb func(paths []string)) { cb([]string{a, b}) }

	if err := tt.Click("Attach files"); err != nil {
		t.Fatalf("click paperclip: %v", err)
	}
	if len(ub.uploads) != 2 {
		t.Fatalf("expected 2 uploads, got %d", len(ub.uploads))
	}
	for _, name := range []string{"a.png", "b.png"} {
		if _, ok := tt.Find("Preview of " + name); !ok {
			t.Fatalf("expected thumbnail for %s; texts=%q", name, tt.Texts())
		}
	}
}

func TestComposerImagesDisabledForProviderWithoutImages(t *testing.T) {
	st, ub, tt, dir := imageComposerFixture(t, false)

	info, ok := tt.AccessNamed("Attach files")
	if !ok {
		t.Fatalf("paperclip not found")
	}
	if !strings.Contains(info.Description, "Codex doesn't support image attachments") {
		t.Fatalf("expected paperclip tooltip to explain images are unsupported, got %q", info.Description)
	}

	shot, _ := writeTestPNG(t, dir, "shot.png")
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	dropOnComposer(t, tt, shot, notes)

	if len(ub.uploads) != 1 || ub.uploads[0].Filename != "notes.txt" {
		t.Fatalf("expected only notes.txt uploaded, got %+v", ub.uploads)
	}
	if _, ok := tt.Find("Preview of shot.png"); ok {
		t.Fatalf("image must not attach for a provider without images")
	}
	warned := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastWarning && strings.Contains(toast.Body, "doesn't support image") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("expected unsupported-image toast, got %+v", st.Toasts)
	}

	// Pasted image data is refused too.
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, testPNG(t)))))
	tt.Key(ui.Cmd, ui.KeyV)
	if len(ub.uploads) != 1 {
		t.Fatalf("pasted image must not upload, got %d uploads", len(ub.uploads))
	}
}

// A clipboard carrying an image file plus unrelated text attaches the image
// and still pastes the text; a Finder-style copy (text = file name) does not
// paste the name.
func TestComposerMixedFileAndTextPasteKeepsText(t *testing.T) {
	_, ub, tt, dir := imageComposerFixture(t, true)
	shot, _ := writeTestPNG(t, dir, "shot.png")
	u := (&url.URL{Scheme: "file", Path: filepath.ToSlash(shot)}).String()
	clipWith := func(text string) transfer.Data {
		return transfer.New(transfer.NewItem(
			transfer.Bytes(transfer.FileList, []byte(u)),
			transfer.Bytes(transfer.URIList, []byte(u)),
			transfer.Bytes(transfer.Text, []byte(text)),
		))
	}
	const placeholder = "Ask anything, / for commands, @ for context"
	if err := tt.Click(placeholder); err != nil {
		t.Fatalf("focus composer: %v", err)
	}

	tt.SetClipboardData(clipWith("shot.png"))
	tt.Key(ui.Cmd, ui.KeyV)
	if len(ub.uploads) != 1 {
		t.Fatalf("expected Finder-style paste to upload the image, got %d uploads", len(ub.uploads))
	}
	if info, _ := tt.AccessNamed(placeholder); info.Value != "" {
		t.Fatalf("Finder-style paste must not insert the file name, draft=%q", info.Value)
	}

	tt.SetClipboardData(clipWith("see the screenshot"))
	tt.Key(ui.Cmd, ui.KeyV)
	if len(ub.uploads) != 2 {
		t.Fatalf("expected mixed paste to upload the image too, got %d uploads", len(ub.uploads))
	}
	if info, _ := tt.AccessNamed(placeholder); info.Value != "see the screenshot" {
		t.Fatalf("mixed paste must keep its text, draft=%q", info.Value)
	}
}

// A Finder copy of an image plus another file attaches both, as dropping the
// same files does.
func TestComposerFinderPasteImageAndOtherFileAttachesBoth(t *testing.T) {
	_, ub, tt, dir := imageComposerFixture(t, true)
	shot, _ := writeTestPNG(t, dir, "a.png")
	spec := filepath.Join(dir, "spec.pdf")
	if err := os.WriteFile(spec, []byte("%PDF-1.4"), 0o644); err != nil {
		t.Fatal(err)
	}
	clip, err := transfer.FileData(shot, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.SetClipboardData(clip)
	tt.Key(ui.Cmd, ui.KeyV)

	var got []string
	for _, up := range ub.uploads {
		got = append(got, up.Filename)
	}
	if want := []string{"a.png", "spec.pdf"}; !slices.Equal(got, want) {
		t.Fatalf("expected both copied files attached, got %v", got)
	}
	if !tt.HasText("spec.pdf") {
		t.Fatalf("expected file chip for spec.pdf; texts=%q", tt.Texts())
	}
}
