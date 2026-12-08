package thread_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

// annotationJSON is a browser annotation as the browser pane attaches it.
const annotationJSON = `{
  "kind": "browser-annotation",
  "version": 1,
  "page": "Shop",
  "url": "https://example.com/shop",
  "comment": "Make the title red",
  "viewport": {"width": 800, "height": 600},
  "screenshot": {"file": "browser-annotation-7.png", "crop": {"x": 0, "y": 0, "width": 200, "height": 60}},
  "targets": [{"kind": "element", "tag": "h1", "selector": "#hero", "rect": {"x": 1, "y": 2, "width": 3, "height": 4}}]
}`

const composerPlaceholder = "Ask anything, / for commands, @ for context"

func waitTexts(t *testing.T, tt *ui.Tester, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; texts=%q", desc, tt.Texts())
}

func hasTextContaining(tt *ui.Tester, sub string) bool {
	return slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, sub) })
}

// An annotation added to chat shows as a card in the composer, not as
// text typed into the draft: the card has the screenshot, the comment and
// where it is; the JSON and the screenshot are attachments.
func TestComposerAnnotationShowsCardAndKeepsDraftClean(t *testing.T) {
	st, ub, tt, _ := imageComposerFixture(t, true)
	st.AddAnnotationToChat("th-img-1", "browser-annotation-7", []byte(annotationJSON), testPNG(t))
	waitTexts(t, tt, "the annotation card", func() bool { return tt.HasText("Make the title red") })

	if _, ok := tt.Find(composerPlaceholder); !ok {
		t.Fatalf("the draft isn't empty; texts=%q", tt.Texts())
	}
	for _, raw := range []string{"Browser annotation:", "```", `"kind"`, "browser-annotation-7.annotation.json"} {
		if hasTextContaining(tt, raw) {
			t.Fatalf("composer shows %q; texts=%q", raw, tt.Texts())
		}
	}
	if !tt.HasText("example.com · h1#hero") {
		t.Fatalf("card doesn't say where; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Annotation screenshot"); !ok {
		t.Fatalf("card has no screenshot thumbnail; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Preview of browser-annotation-7.png"); ok {
		t.Fatal("the annotation's screenshot also shows as a separate thumbnail")
	}
	if len(ub.uploads) != 2 || ub.uploads[0].MimeType != "image/png" || ub.uploads[1].MimeType != protocol.AnnotationMIME ||
		ub.uploads[1].Filename != "browser-annotation-7"+protocol.AnnotationFileSuffix || string(ub.uploads[1].Data) != annotationJSON {
		t.Fatalf("uploads = %+v", ub.uploads)
	}
}

// Sending carries the annotation's JSON and screenshot as attachments,
// with only what the user typed as the message's text.
func TestComposerAnnotationSendsJSONAndImage(t *testing.T) {
	st, ub, tt, _ := imageComposerFixture(t, true)
	st.AddAnnotationToChat("th-img-1", "browser-annotation-7", []byte(annotationJSON), testPNG(t))
	waitTexts(t, tt, "the annotation card", func() bool { return tt.HasText("Make the title red") })

	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	if len(ub.sentMessages) != 1 {
		t.Fatalf("sent %+v", ub.sentMessages)
	}
	sent := ub.sentMessages[0]
	if sent.Text != "" || len(sent.AttachmentIDs) != 2 || sent.AttachmentIDs[0] != "att-uploaded-42" || sent.AttachmentIDs[1] != "att-uploaded-43" {
		t.Fatalf("sent %+v, want no text and the image and JSON attachments", sent)
	}
	if tt.HasText("Make the title red") && hasTextContaining(tt, "Remove annotation") {
		t.Fatal("the card stayed in the composer after sending")
	}
}

// The card's remove button drops the annotation: its JSON and screenshot.
func TestComposerAnnotationRemove(t *testing.T) {
	st, ub, tt, _ := imageComposerFixture(t, true)
	st.AddAnnotationToChat("th-img-1", "browser-annotation-7", []byte(annotationJSON), testPNG(t))
	waitTexts(t, tt, "the annotation card", func() bool { return tt.HasText("Make the title red") })

	if err := tt.Click("Remove annotation Make the title red"); err != nil {
		t.Fatalf("click remove: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if tt.HasText("Make the title red") {
		t.Fatalf("card still shown; texts=%q", tt.Texts())
	}
	_ = tt.Click("Send")
	if len(ub.sentMessages) != 0 {
		t.Fatalf("a removed annotation was still sent: %+v", ub.sentMessages)
	}
}

// Opening the card shows its detail: the page, its URL and what it marks.
func TestComposerAnnotationExpands(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	st.AddAnnotationToChat("th-img-1", "browser-annotation-7", []byte(annotationJSON), testPNG(t))
	waitTexts(t, tt, "the annotation card", func() bool { return tt.HasText("Make the title red") })
	if tt.HasText("https://example.com/shop") {
		t.Fatal("detail shows before the card is opened")
	}
	if err := tt.Click("Open annotation Make the title red"); err != nil {
		t.Fatalf("click card: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"Shop", "https://example.com/shop", "1 element"} {
		if !tt.HasText(want) {
			t.Fatalf("detail lacks %q; texts=%q", want, tt.Texts())
		}
	}
	assertSignalHygiene(t, tt)
}

// assertSignalHygiene fails on MyGo 1.0 rule breaks since tt started: a
// view body writing a signal, an effect reading none, an untracked read.
func assertSignalHygiene(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("view bodies wrote signals: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

// A sent message shows its annotation as the same card, not JSON, and
// neither its screenshot nor its JSON as attachments of their own.
func TestSentUserMessageRendersAnnotationCard(t *testing.T) {
	st, _, tt, dir := imageComposerFixture(t, true)
	shot, _ := writeTestPNG(t, dir, "browser-annotation-7.png")
	ann := filepath.Join(dir, "blob-ann")
	if err := os.WriteFile(ann, []byte(annotationJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	setSentUserMessage(st, "th-img-1",
		protocol.Attachment{ID: "att-shot", Filename: "browser-annotation-7.png", MimeType: "image/png", LocalPath: shot},
		protocol.Attachment{ID: "att-ann", Filename: "browser-annotation-7" + protocol.AnnotationFileSuffix, MimeType: protocol.AnnotationMIME, LocalPath: ann},
	)
	waitTexts(t, tt, "the sent annotation card", func() bool { return tt.HasText("Make the title red") })
	if !tt.HasText("example.com · h1#hero") {
		t.Fatalf("card doesn't say where; texts=%q", tt.Texts())
	}
	for _, raw := range []string{"browser-annotation-7" + protocol.AnnotationFileSuffix, `"kind"`} {
		if hasTextContaining(tt, raw) {
			t.Fatalf("sent message shows %q; texts=%q", raw, tt.Texts())
		}
	}
	if _, ok := tt.Find("Image browser-annotation-7.png"); ok {
		t.Fatal("the annotation's screenshot also shows as a separate thumbnail")
	}
	waitTexts(t, tt, "the card's screenshot", func() bool { _, ok := tt.Find("Annotation screenshot"); return ok })
	assertSignalHygiene(t, tt)
}

// An annotation queued before the chat mounts is attached once it has:
// both files uploaded, shown as its card.
func TestAnnotationQueuedBeforeChatMountsIsAttached(t *testing.T) {
	_, ub, tt, _ := imageComposerFixtureView(t, true, func(st *state.AppState) {
		st.AddAnnotationToChat("th-img-1", "browser-annotation-7", []byte(annotationJSON), testPNG(t))
	}, nil)
	assertQueuedAnnotationAttached(t, ub, tt)
}

// So it is on Home.
func TestAnnotationQueuedBeforeHomeMountsIsAttached(t *testing.T) {
	_, ub, tt, _ := imageComposerFixtureView(t, true, func(st *state.AppState) {
		st.AddAnnotationToChat("", "browser-annotation-7", []byte(annotationJSON), testPNG(t))
	}, func(st *state.AppState) { thread.HomeView(st) })
	assertQueuedAnnotationAttached(t, ub, tt)
}

func assertQueuedAnnotationAttached(t *testing.T, ub *mockUploadBackend, tt *ui.Tester) {
	t.Helper()
	waitTexts(t, tt, "the annotation card", func() bool { return tt.HasText("Make the title red") })
	if len(ub.uploads) != 2 || ub.uploads[0].MimeType != "image/png" || ub.uploads[1].MimeType != protocol.AnnotationMIME {
		t.Fatalf("uploads = %+v, want the screenshot and the JSON", ub.uploads)
	}
	if _, ok := tt.Find("Annotation screenshot"); !ok {
		t.Fatalf("card has no screenshot; texts=%q", tt.Texts())
	}
	if hasTextContaining(tt, `"kind"`) {
		t.Fatalf("the JSON went into the draft; texts=%q", tt.Texts())
	}
}
