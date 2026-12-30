package thread

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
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

// OpenImageAttachments opens the images among atts in the lightbox, at the one
// with id. stillHere is as for panes.OpenAttachmentImages.
func OpenImageAttachments(st *state.AppState, threadID string, atts []protocol.Attachment, id string, stillHere bool) {
	images := slices.DeleteFunc(slices.Clone(atts), func(a protocol.Attachment) bool { return !IsImageAttachment(a) })
	at := slices.IndexFunc(images, func(a protocol.Attachment) bool { return a.ID == id })
	panes.OpenAttachmentImages(st, threadID, images, at, stillHere)
}

// MessagePreview is a message in one line: its attachments' names if it has no
// text.
func MessagePreview(text string, atts []protocol.Attachment) string {
	if text := strings.TrimSpace(linkedMessagePreview(text)); text != "" {
		return text
	}
	names := make([]string, len(atts))
	for i, a := range atts {
		names[i] = a.Filename
	}
	return strings.Join(names, ", ")
}

// PastedFiles returns the files to attach for a paste of clip into a message:
// files copied in Finder when at least one is an image, or image data when no
// text is pasted alongside it (so spreadsheet cells, which carry both, still
// paste as text). took says that text isn't to be pasted. keep are images from
// before that are still needed: others are deleted after a day.
func PastedFiles(clip transfer.Data, text string, keep ...string) (paths []string, took bool, err error) {
	if files, err := clip.Files(); err == nil {
		if slices.ContainsFunc(files, func(f string) bool { return isImageMIME(detectAttachmentMIME(f, nil)) }) {
			// Attach every copied file, as a drop of the same files would.
			// Finder copies carry the file names as text; any other text that
			// came along (a mixed paste) still pastes into the draft.
			return files, clipboardTextIsFileNames(text, files), nil
		}
	}
	if strings.TrimSpace(text) != "" && !isContentURI(text) {
		return nil, false, nil
	}
	png, err := clip.Read(transfer.PNG)
	if err != nil || len(png) == 0 {
		return nil, false, nil
	}
	path, err := savePastedImage(png, keep)
	if err != nil {
		return nil, true, err
	}
	return []string{path}, true, nil
}

// isContentURI reports whether text is only the address of an app's data on
// Android, which its clipboard gives as the text of a copied image.
func isContentURI(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "content://") && !strings.ContainsAny(text, " \t\r\n")
}
