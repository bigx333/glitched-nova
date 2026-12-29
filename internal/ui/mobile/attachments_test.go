package mobile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// uploadBackend takes uploads. during, if set, runs while one is on its way.
type uploadBackend struct {
	*mockMobileBackend
	uploads []protocol.Attachment
	err     error
	during  func(ctx context.Context)
}

func (b *uploadBackend) UploadAttachment(ctx context.Context, threadID, filename, mimeType string, data []byte) (protocol.Attachment, error) {
	if b.during != nil {
		b.during(ctx)
	}
	if err := errors.Join(ctx.Err(), b.err); err != nil {
		return protocol.Attachment{}, err
	}
	a := protocol.Attachment{
		ID: fmt.Sprintf("att-%s-%d", filename, len(b.uploads)), ThreadID: threadID, Filename: filename, MimeType: mimeType,
		Size: int64(len(data)), LocalPath: "/hub/blobs/" + filename,
	}
	b.uploads = append(b.uploads, a)
	return a, nil
}

func (b *uploadBackend) DownloadAttachment(context.Context, string) ([]byte, error) {
	return testPhoto(40, 30), nil
}

// testPhoto is a PNG with a sky and a field.
func testPhoto(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.RGBA{R: 0x6a, G: uint8(0xa0 + 60*x/w), B: 0xe8, A: 0xff}
			if y > h*6/10 {
				c = color.RGBA{R: 0x4c, G: uint8(0x80 + 60*x/w), B: 0x50, A: 0xff}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// pickPhone is a narrow phone with thread open, whose pickers give files
// named names. It returns the paths of the picker's copies.
func pickPhone(t *testing.T, thread string, names ...string) (*uploadBackend, *state.AppState, *Shell, *ui.Tester, []string) {
	t.Helper()
	be := &uploadBackend{mockMobileBackend: &mockMobileBackend{}}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	for i := range st.Providers {
		st.Providers[i].Capabilities.Images = true
	}
	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ActiveThreadID, sh.LastThreadID, sh.ComposingNew = thread, thread, thread == ""
	sh.MessagesLoaded["th-1"] = true
	dir := t.TempDir()
	var paths []string
	for _, name := range names {
		data := []byte("notes")
		if strings.HasSuffix(name, ".png") {
			data = testPhoto(40, 30)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	sh.pickFiles = func(bool) ([]string, error) { return paths, nil }
	tt := newPhoneTester(st, sh)
	tt.Resize(320, 640)
	tt.Frame()
	return be, st, sh, tt, paths
}

func pickFrom(t *testing.T, tt *ui.Tester, row string) {
	t.Helper()
	tapByLabel(t, tt, "Attach photos or files")
	advanceFrames(tt, 1e9)
	tapByLabel(t, tt, row)
	advanceFrames(tt, 1e9)
}

func gone(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the picker's copy %s is still there: %v", filepath.Base(path), err)
		}
	}
}

func lastToast(st *state.AppState) string {
	if len(st.Toasts) == 0 {
		return ""
	}
	last := st.Toasts[len(st.Toasts)-1]
	return last.Title + ": " + last.Body
}

// Picked files show before sending, can be removed, go out without any text,
// and stay in the message.
func TestPhoneSendsPickedFiles(t *testing.T) {
	be, st, sh, tt, paths := pickPhone(t, "th-1", "beach.png", "notes.txt", "blurry.png")
	photos := true
	pick := sh.pickFiles
	sh.pickFiles = func(p bool) ([]string, error) { photos = p; return pick(p) }
	pickFrom(t, tt, "Files")
	if photos {
		t.Fatal("Files opened the picker of photos")
	}
	for _, name := range []string{"beach.png", "notes.txt", "blurry.png"} {
		if _, ok := tt.Find(name); !ok {
			t.Errorf("%s doesn't show in the composer", name)
		}
	}
	tile := findRect(t, tt, "beach.png")
	if r := findRect(t, tt, "Remove beach.png"); r.X+r.W != tile.X+tile.W || r.Y != tile.Y || r.W < HitMin || r.H < HitMin || r.X < 0 {
		t.Errorf("Remove is small or clipped: %+v", r)
	}
	sh.ComposerEl.Focus()
	tapByLabel(t, tt, "Remove blurry.png")
	tt.Frame()
	if _, ok := tt.Find("blurry.png"); ok {
		t.Fatal("the removed file still shows")
	}

	tapByLabel(t, tt, "Send message")
	tt.Frame()
	want := []string{be.uploads[0].ID, be.uploads[1].ID}
	if len(be.sent) != 1 || be.sent[0].Text != "" || !slices.Equal(be.sent[0].AttachmentIDs, want) || be.uploads[0].ThreadID != "th-1" {
		t.Fatalf("sent %+v, uploaded %+v", be.sent, be.uploads)
	}
	if _, ok := tt.Find("Remove beach.png"); ok || len(sh.DraftFiles()) != 0 {
		t.Fatal("the composer keeps what was sent")
	}
	gone(t, paths...)
	if r := findRect(t, tt, "Open beach.png"); r.H < HitMin || r.X+r.W > 320 {
		t.Errorf("the sent photo is at %+v", r)
	}
	if _, ok := tt.Find("notes.txt"); !ok {
		t.Error("the sent file doesn't show")
	}
	for _, m := range st.ActiveMessages["th-1"] {
		for _, a := range m.Attachments {
			if a.LocalPath != "" {
				t.Errorf("%s keeps the hub's path %s", a.Filename, a.LocalPath)
			}
		}
	}
}

// The other way to send a message to a busy agent takes the files along.
func TestPhoneQueuesPickedFiles(t *testing.T) {
	be, st, _, tt, _ := pickPhone(t, "th-1", "beach.png")
	changeChat(st, tt, func() {
		st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run-1"
		for i := range st.Providers {
			st.Providers[i].Capabilities.SteerInFlight = true
		}
	})
	pickFrom(t, tt, "Photos")
	stop, attach := findRect(t, tt, "Stop run"), findRect(t, tt, "Attach photos or files")
	if attach.X < 0 || attach.X+attach.W > stop.X || attach.W < HitMin || attach.H < HitMin {
		t.Errorf("Attach is at %+v, Stop at %+v", attach, stop)
	}
	holdByLabel(t, tt, "Send message")
	tapByLabel(t, tt, "Queue the message, Send it after this turn")
	if len(be.sent) != 1 || be.sent[0].Delivery != "queue" || len(be.sent[0].AttachmentIDs) != 1 {
		t.Fatalf("sent %+v", be.sent)
	}
	if q := st.QueuedMessages["th-1"]; len(q) != 1 || len(q[0].Attachments) != 1 {
		t.Fatalf("queued %+v", q)
	}
}

func TestPhoneStartsAChatWithAPhoto(t *testing.T) {
	be, _, _, tt, _ := pickPhone(t, "", "beach.png")
	pickFrom(t, tt, "Photos")
	tapByLabel(t, tt, "Send message")
	tt.Frame()
	be.mu.Lock()
	calls := slices.Clone(be.rpcCalls)
	be.mu.Unlock()
	i := slices.IndexFunc(calls, func(c rpcCallRecord) bool { return c.Method == protocol.MethodLaunchStart })
	if i < 0 {
		t.Fatalf("no launch; calls %+v", calls)
	}
	p := calls[i].Params.(protocol.LaunchStartParams)
	if p.Title != "New thread" || !slices.Equal(p.Thread.AttachmentIDs, []string{be.uploads[0].ID}) || p.Thread.InitialPrompt != "" {
		t.Fatalf("launched %+v %+v", p, p.Thread)
	}
}

// A failed upload says why, and leaves the text and the other files alone.
func TestPhoneFailedUploadKeepsTheDraft(t *testing.T) {
	be, st, sh, tt, paths := pickPhone(t, "th-1", "beach.png", "video.mp4", "notes.txt")
	if err := os.Truncate(paths[1], 17<<20); err != nil {
		t.Fatal(err)
	}
	sh.DraftText = "Look at these"
	sh.Sync()
	pickFrom(t, tt, "Files")
	if len(be.uploads) != 2 {
		t.Fatalf("uploaded %+v", be.uploads)
	}
	reason := func() string {
		i := slices.IndexFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, "isn't uploaded: ") })
		if i < 0 {
			t.Fatalf("no reason; texts=%q", tt.Texts())
		}
		return tt.Texts()[i]
	}
	if got := reason(); !strings.Contains(got, "video.mp4") || !strings.Contains(got, "larger than 16 MB") {
		t.Fatalf("the reason is %q", got)
	}
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 0 || sh.DraftText != "Look at these" || len(sh.DraftFiles()) != 3 || !strings.Contains(lastToast(st), "video.mp4") {
		t.Fatalf("sent %+v, draft %q with %d files, toast %q", be.sent, sh.DraftText, len(sh.DraftFiles()), lastToast(st))
	}

	// It works another time.
	if err := os.Truncate(paths[1], 100); err != nil {
		t.Fatal(err)
	}
	be.err = &url.Error{Op: "Post", URL: "http://hub/api/attachments", Err: errors.New("the network is down")}
	tapByLabel(t, tt, "Try the upload again")
	tt.Frame()
	if got := reason(); !strings.Contains(got, "video.mp4 isn't uploaded: the hub can't be reached: the network is down") {
		t.Fatalf("the reason is %q", got)
	}
	be.err = nil
	tapByLabel(t, tt, "Try the upload again")
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	gone(t, paths...)
	if len(be.sent) != 1 || be.sent[0].Text != "Look at these" || len(be.sent[0].AttachmentIDs) != 3 {
		t.Fatalf("sent %+v", be.sent)
	}
}

// While a file uploads, Send says so and sends nothing, and removing the file
// ends the upload.
func TestPhoneSendWaitsForUploads(t *testing.T) {
	be, st, sh, tt, paths := pickPhone(t, "th-1", "beach.png", "notes.txt")
	be.during = func(ctx context.Context) {
		be.during = nil
		sh.DraftText = "Look"
		sh.Sync()
		sendMobileMessage(st, sh, "th-1", "claude", "", "", "", "", "", "", "")
		if len(be.sent) != 0 || sh.DraftText != "Look" || !strings.Contains(lastToast(st), "still uploading") {
			t.Errorf("sent %+v, draft %q, toast %q", be.sent, sh.DraftText, lastToast(st))
		}
		sh.keepDraftFiles(func(f DraftFile) bool { return f.Attachment.Filename != "beach.png" })
		<-ctx.Done()
	}
	pickFrom(t, tt, "Photos")
	if len(be.uploads) != 1 || be.uploads[0].Filename != "notes.txt" {
		t.Fatalf("uploaded %+v", be.uploads)
	}
	gone(t, paths[0])
}

// Android shows the app again while it still copies what the user picked.
// Send waits for that too, and removing it leaves the files out.
func TestPhoneSendWaitsForThePicker(t *testing.T) {
	be, st, sh, tt, paths := pickPhone(t, "th-1", "beach.png")
	pick := sh.pickFiles
	sh.pickFiles = func(photos bool) ([]string, error) {
		sh.DraftText = "Look"
		sh.Sync()
		sendMobileMessage(st, sh, "th-1", "claude", "", "", "", "", "", "", "")
		if len(be.sent) != 0 || sh.DraftText != "Look" {
			t.Errorf("sent %+v", be.sent)
		}
		sh.clearDraft()
		return pick(photos)
	}
	pickFrom(t, tt, "Photos")
	if len(be.uploads) != 0 || len(sh.DraftFiles()) != 0 {
		t.Fatalf("uploaded %+v, draft %+v", be.uploads, sh.DraftFiles())
	}
	gone(t, paths...)
}

func TestPhoneSaysWhenTheProviderTakesNoImages(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "beach.png")
	pickFrom(t, tt, "Photos")
	for i := range st.Providers {
		st.Providers[i].Capabilities.Images = false
	}
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 0 || len(sh.DraftFiles()) != 1 || !strings.Contains(lastToast(st), "doesn't support image attachments") {
		t.Fatalf("sent %+v, toast %q", be.sent, lastToast(st))
	}
}

// Another hub doesn't show the files, and a closed app comes back with them.
func TestPhoneDraftFilesStayWithTheirHub(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "beach.png")
	pickFrom(t, tt, "Photos")

	back := NewShell()
	back.ActiveThreadID, back.LastThreadID = "th-1", "th-1"
	back.MessagesLoaded["th-1"] = true
	back.RestoreDraftFiles(append(sh.DraftFiles(), DraftFile{Attachment: protocol.Attachment{Filename: "late.txt"}, Path: "late.txt", HubID: st.ActiveHub.ID}))
	tt = newPhoneTester(st, back)
	if _, ok := tt.Find("beach.png"); !ok || !tt.HasText("late.txt isn't uploaded: The upload was interrupted.") {
		t.Fatalf("the files didn't come back; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Remove late.txt")
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 1 || len(be.sent[0].AttachmentIDs) != 1 {
		t.Fatalf("sent %+v", be.sent)
	}

	sh.RestoreDraftFiles([]DraftFile{{Attachment: protocol.Attachment{ID: "att-1", Filename: "beach.png"}, HubID: "hub-old"}})
	sh.DraftChat = "hub-old th-1"
	sh.files().Update(func(files []DraftFile) []DraftFile { files[0].Chat = sh.DraftChat; return files })
	sh.syncDraft(st)
	if len(sh.shownFiles()) != 0 || len(sh.DraftFiles()) != 1 {
		t.Fatal("a file of another hub shows here, or is gone")
	}
}
