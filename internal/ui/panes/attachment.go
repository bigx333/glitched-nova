package panes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// attachmentDownloader is optionally implemented by state.Backend adapters
// that fetch attachment bytes from novad's GET /api/attachments/{id}.
type attachmentDownloader interface {
	DownloadAttachment(ctx context.Context, attachmentID string) ([]byte, error)
}

const (
	// attachmentDownloadTimeout bounds an attachment pane download of up to
	// protocol.MaxAttachmentBytes.
	attachmentDownloadTimeout = 2 * time.Minute
	// attachmentTextPreviewMax caps a text attachment loaded into the editor;
	// larger ones show a "too large to preview" note instead.
	attachmentTextPreviewMax = 4 << 20
)

// attachmentName is the attachment's own filename. novad stores the blob
// under its hash with no extension, so tab.Path says nothing about its type.
func attachmentName(tab state.PaneTab) string {
	if tab.Title != "" {
		return tab.Title
	}
	return filepath.Base(tab.Path)
}

// loadAttachmentContent loads a message attachment pane: tab.ResourceID is
// the attachment ID, tab.Title its filename and tab.Path its absolute blob
// path on the hub. It downloads the blob from the hub, and reads tab.Path
// directly when the hub is local (readLocal) and the download is unavailable
// or fails. It returns the content shaped by the filename, and the raw bytes.
func loadAttachmentContent(ctx context.Context, backend state.Backend, tab state.PaneTab, readLocal bool) (protocol.FileContent, []byte, error) {
	var raw []byte
	err := state.ErrBackendUnavailable
	d, canDownload := backend.(attachmentDownloader)
	if canDownload {
		downloadCtx, cancel := context.WithTimeout(ctx, attachmentDownloadTimeout)
		raw, err = d.DownloadAttachment(downloadCtx, tab.ResourceID)
		cancel()
	}
	if err != nil && readLocal && filepath.IsAbs(tab.Path) {
		data, localErr := readAttachmentFile(tab.Path)
		switch {
		case localErr == nil:
			raw, err = data, nil
		case canDownload:
			err = errors.Join(err, localErr)
		default:
			err = localErr
		}
	}
	if err != nil {
		return protocol.FileContent{}, nil, err
	}
	fc := fileContentFromBytes(attachmentName(tab), raw)
	if fc.Kind == "text" && len(raw) > attachmentTextPreviewMax {
		fc = protocol.FileContent{Path: fc.Path, Kind: "binary", MimeType: "text/plain", Size: fc.Size, Truncated: true}
	}
	return fc, raw, nil
}

func readAttachmentFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > protocol.MaxAttachmentBytes {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", protocol.ErrAttachmentTooLarge, filepath.Base(path), protocol.MaxAttachmentBytes)
	}
	return os.ReadFile(path)
}

// fileContentFromBytes shapes raw file bytes as an FSRead result would, by
// name and sniffed content: images and binaries as binary (the caller keeps
// raw; Base64 stays empty), everything else as text. A sniffed image counts
// only if its header decodes and it isn't plain text, since text can start
// with an image signature: "BM25 notes" sniffs as a BMP, and "GIF89a is…"
// even has a GIF header Go accepts.
func fileContentFromBytes(name string, raw []byte) protocol.FileContent {
	sniffed, _, _ := mime.ParseMediaType(http.DetectContentType(raw))
	// What isn't UTF-8 would be spoiled by saving it as text.
	if isImagePath(name) || isLikelyBinary(raw) || !utf8.Valid(raw) ||
		strings.HasPrefix(sniffed, "application/") ||
		(strings.HasPrefix(sniffed, "image/") && hasControlBytes(raw) && isDecodableImage(raw)) {
		return protocol.FileContent{
			Path:     name,
			Kind:     "binary",
			MimeType: sniffed,
			Size:     int64(len(raw)),
		}
	}
	return protocol.FileContent{
		Path:    name,
		Kind:    "text",
		Content: string(raw),
		Size:    int64(len(raw)),
	}
}

// isDecodableImage reports whether raw has the header of an image Go can decode.
func isDecodableImage(raw []byte) bool {
	_, _, err := image.DecodeConfig(bytes.NewReader(raw))
	return err == nil
}

// hasControlBytes reports whether raw's first 512 bytes hold a control byte
// other than whitespace, as every binary image header does and text doesn't.
func hasControlBytes(raw []byte) bool {
	for _, b := range raw[:min(len(raw), 512)] {
		if (b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f') || b == 0x7f {
			return true
		}
	}
	return false
}

// isPreviewImage reports whether a binary file named name, of type mimeType,
// should be decoded for display.
func isPreviewImage(name, mimeType string) bool {
	return isImagePath(name) || strings.HasPrefix(mimeType, "image/")
}

// decodePreviewImage decodes raw for the image view, or nil when it isn't a
// decodable image or its dimensions exceed protocol.MaxPreviewImagePixels.
// Call it off the UI thread.
func decodePreviewImage(raw []byte) ui.ImageSource {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || int64(cfg.Width)*int64(cfg.Height) > protocol.MaxPreviewImagePixels {
		return nil
	}
	img, err := ui.DecodeImage(raw)
	if err != nil {
		return nil
	}
	return img
}
