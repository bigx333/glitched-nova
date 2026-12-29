package thread

import (
	"fmt"
	"os"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// What the phone's composer and chat share with the desktop's.

// ReadAttachment reads the file at path to upload it. It refuses what is too
// large for an attachment. thumb is nil for a file without a preview.
func ReadAttachment(path string) (filename, mimeType string, data []byte, thumb *ui.Bitmap, err error) {
	if info, err := os.Stat(path); err == nil && info.Size() > maxAttachmentBytes {
		return "", "", nil, nil, fmt.Errorf("it is larger than %d MB", maxAttachmentBytes>>20)
	}
	_, filename, mimeType, data, err = readAttachmentFile(nil, nil, "", path)
	if err != nil {
		return "", "", nil, nil, err
	}
	return filename, mimeType, data, attachmentThumbnail(mimeType, data), nil
}

// IsImageAttachment reports whether a is an image.
func IsImageAttachment(a protocol.Attachment) bool { return isImageMIME(sentAttachmentMIME(a)) }

// CacheAttachmentThumb keeps a preview, so that the message sent with a shows
// it without loading the image.
func CacheAttachmentThumb(a protocol.Attachment, thumb *ui.Bitmap) {
	cacheSentThumb(a.ID, a.SHA256, thumb)
}

// AttachmentThumb returns the preview of an uploaded image, loading it from
// the hub on first use. The view that calls it runs again once it is there.
// thumb is nil while loading, and for a file without a preview.
func AttachmentThumb(c *ui.Context, st *state.AppState, a protocol.Attachment) (thumb *ui.Bitmap, loading bool) {
	_ = sentThumbsRev.Get()
	thumb = sentAttachmentThumbCtx(c, st, a)
	return thumb, thumb == nil && sentThumbLoading(a)
}
