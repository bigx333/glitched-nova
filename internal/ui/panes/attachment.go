package panes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// attachmentDownloader is optionally implemented by state.Backend adapters
// that fetch attachment bytes from novad's GET /api/attachments/{id}.
type attachmentDownloader interface {
	DownloadAttachment(ctx context.Context, attachmentID string) ([]byte, error)
}

// attachmentDownloadTimeout bounds an attachment pane download of up to
// protocol.MaxAttachmentBytes.
const attachmentDownloadTimeout = 2 * time.Minute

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
func loadAttachmentContent(backend state.Backend, tab state.PaneTab, readLocal bool) (protocol.FileContent, []byte, error) {
	var raw []byte
	err := state.ErrBackendUnavailable
	d, canDownload := backend.(attachmentDownloader)
	if canDownload {
		ctx, cancel := context.WithTimeout(context.Background(), attachmentDownloadTimeout)
		raw, err = d.DownloadAttachment(ctx, tab.ResourceID)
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
	return fileContentFromBytes(attachmentName(tab), raw), raw, nil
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
// raw; Base64 stays empty), everything else as text.
func fileContentFromBytes(name string, raw []byte) protocol.FileContent {
	sniffed, _, _ := mime.ParseMediaType(http.DetectContentType(raw))
	if isImagePath(name) || strings.HasPrefix(sniffed, "image/") || isLikelyBinary(raw) {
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
