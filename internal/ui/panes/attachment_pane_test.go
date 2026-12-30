package panes_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

type failingDownloadBackend struct {
	state.BaseBackend
	err error
}

func (b *failingDownloadBackend) DownloadAttachment(context.Context, string) ([]byte, error) {
	return nil, b.err
}

func attachmentPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	for i := range img.Pix {
		img.Pix[i] = 0x80
	}
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// hugePNGHeader is a PNG whose IHDR claims w×h pixels: enough for
// image.DecodeConfig, with no pixel data behind it.
func hugePNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6 // 8-bit RGBA
	chunk := append([]byte("IHDR"), ihdr...)
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	buf.Write(chunk)
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return buf.Bytes()
}

// writeBlob stores data as novad does: under a hash, with no extension.
func writeBlob(t *testing.T, data []byte) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "blobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "3f2a9c0d")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// renderAttachmentPane renders tab until done reports true or 5s pass.
func renderAttachmentPane(t *testing.T, st *state.AppState, tab state.PaneTab, done func(*ui.Tester) bool) *ui.Tester {
	t.Helper()
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tt := ui.NewTester(func() {
		mgr.RenderPane(st, "thread-att", tab, "side", true)
	}, 1000, 700)
	t.Cleanup(tt.Close)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if done(tt) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return tt
}

func attachmentTab(title, blob string) state.PaneTab {
	return state.PaneTab{ID: "tab-att", Kind: state.PaneAttachment, Title: title, ResourceID: "att-1", Path: blob, Closable: true}
}

func TestAttachmentPaneShowsExtensionlessImageBlob(t *testing.T) {
	st := state.NewAppState(nil)
	blob := writeBlob(t, attachmentPNG(t))
	for _, title := range []string{"photo.png", "screenshot"} { // by name, and sniffed
		tt := renderAttachmentPane(t, st, attachmentTab(title, blob), func(tt *ui.Tester) bool {
			_, ok := tt.Find("Image " + title)
			return ok
		})
		if _, ok := tt.Find("Image " + title); !ok {
			t.Fatalf("%s: expected image view; texts=%q", title, tt.Texts())
		}
		if !slices.Contains(tt.Texts(), title) || slices.Contains(tt.Texts(), blob) {
			t.Fatalf("%s: toolbar should name the attachment, not its blob; texts=%q", title, tt.Texts())
		}
	}
}

func TestAttachmentPaneDetectsTextKindByFilename(t *testing.T) {
	st := state.NewAppState(nil)
	blob := writeBlob(t, []byte("# Notes\n\nhello\n"))
	tt := renderAttachmentPane(t, st, attachmentTab("notes.md", blob), func(tt *ui.Tester) bool {
		return slices.Contains(tt.Texts(), "Preview")
	})
	if !slices.Contains(tt.Texts(), "notes.md") || !slices.Contains(tt.Texts(), "Preview") {
		t.Fatalf("expected a Markdown attachment named notes.md; texts=%q", tt.Texts())
	}
}

func TestAttachmentPaneSkipsImagesOverPixelCap(t *testing.T) {
	st := state.NewAppState(nil)
	blob := writeBlob(t, hugePNGHeader(20000, 20000))
	tt := renderAttachmentPane(t, st, attachmentTab("huge.png", blob), func(tt *ui.Tester) bool {
		return slices.Contains(tt.Texts(), "Binary or media file")
	})
	if _, ok := tt.Find("Image huge.png"); ok {
		t.Fatal("an image over the pixel cap must not be decoded")
	}
	if !slices.Contains(tt.Texts(), "Binary or media file") {
		t.Fatalf("expected the binary placeholder; texts=%q", tt.Texts())
	}
}

func TestAttachmentPaneReportsDownloadAndLocalErrors(t *testing.T) {
	st := state.NewAppState(&failingDownloadBackend{err: errors.New("hub said no")})
	missing := filepath.Join(t.TempDir(), "blobs", "gone")
	tt := renderAttachmentPane(t, st, attachmentTab("gone.png", missing), func(tt *ui.Tester) bool {
		return strings.Contains(strings.Join(tt.Texts(), "\n"), "hub said no")
	})
	text := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(text, "hub said no") || !strings.Contains(text, "no such file") {
		t.Fatalf("expected both the download and local-read errors; texts=%q", tt.Texts())
	}
}

// tinyBMP is a valid 1×1 24-bit BMP.
func tinyBMP() []byte {
	var buf bytes.Buffer
	le := binary.LittleEndian
	buf.WriteString("BM")
	_ = binary.Write(&buf, le, uint32(14+40+4)) // file size
	_ = binary.Write(&buf, le, uint32(0))       // reserved
	_ = binary.Write(&buf, le, uint32(14+40))   // pixel offset
	for _, v := range []any{uint32(40), int32(1), int32(1), uint16(1), uint16(24), uint32(0), uint32(4), int32(2835), int32(2835), uint32(0), uint32(0)} {
		_ = binary.Write(&buf, le, v)
	}
	buf.Write([]byte{0x20, 0x40, 0xff, 0}) // BGR + row padding
	return buf.Bytes()
}

func TestAttachmentPaneTextWithImageSignatureStaysText(t *testing.T) {
	st := state.NewAppState(nil)
	for _, tc := range []struct{ title, body, marker string }{
		{"bm25.md", "BM25 notes\n\nRanking by term frequency.\n", "Preview"},
		{"stats.csv", "BMI,age\n22.1,30\n", "Table"},
		{"anim.md", "GIF89a is the animated GIF version.\n", "Preview"},
	} {
		blob := writeBlob(t, []byte(tc.body))
		tt := renderAttachmentPane(t, st, attachmentTab(tc.title, blob), func(tt *ui.Tester) bool {
			return slices.Contains(tt.Texts(), tc.marker)
		})
		if !slices.Contains(tt.Texts(), tc.marker) || slices.Contains(tt.Texts(), "Binary or media file") {
			t.Fatalf("%s: text starting with an image signature should render as text; texts=%q", tc.title, tt.Texts())
		}
	}
}

func TestAttachmentPaneShowsSniffedBMP(t *testing.T) {
	st := state.NewAppState(nil)
	blob := writeBlob(t, tinyBMP())
	tt := renderAttachmentPane(t, st, attachmentTab("picture", blob), func(tt *ui.Tester) bool {
		_, ok := tt.Find("Image picture")
		return ok
	})
	if _, ok := tt.Find("Image picture"); !ok {
		t.Fatalf("expected a real BMP to show as an image; texts=%q", tt.Texts())
	}
}

func TestAttachmentPaneCapsTextPreview(t *testing.T) {
	st := state.NewAppState(nil)
	blob := writeBlob(t, bytes.Repeat([]byte("log line\n"), (5<<20)/9))
	tt := renderAttachmentPane(t, st, attachmentTab("big.log", blob), func(tt *ui.Tester) bool {
		return slices.Contains(tt.Texts(), "Too large to preview")
	})
	if !slices.Contains(tt.Texts(), "Too large to preview") {
		t.Fatalf("expected the too-large note for a 5 MiB text attachment; texts=%q", tt.Texts())
	}
}
