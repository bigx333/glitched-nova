package thread

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// OnPickAttachmentFiles is an optional native file-picker hook wired by the
// desktop host or tests. When set, the composer paperclip invokes it instead
// of showing the path field; cb runs on the UI thread with the chosen paths.
var OnPickAttachmentFiles func(cb func(paths []string))

const (
	attachmentThumbSize    = 56  // DIPs
	attachmentThumbMaxSide = 256 // decoded pixels
)

// composerUploadsPending reports whether attachment uploads (for example the
// rest of a multi-file drop or picker batch) are still in flight. Sending
// waits for them so a message never goes out with part of a batch.
func composerUploadsPending(cs *composerState) bool {
	return cs != nil && cs.PendingUploads > 0
}

func isImageMIME(mimeType string) bool {
	return strings.HasPrefix(mimeType, "image/")
}

// attachmentThumbnail decodes a small preview of image data, or nil for
// non-images and formats MyGo cannot decode (those keep the file chip).
func attachmentThumbnail(mimeType string, data []byte) *ui.Bitmap {
	if !isImageMIME(mimeType) {
		return nil
	}
	b, err := ui.DecodeBitmapScaled(data, attachmentThumbMaxSide)
	if err != nil {
		return nil
	}
	return b
}

// composerImagesUnsupported returns why the composer's provider cannot take
// images, or "" when it can or is not known yet.
func composerImagesUnsupported(st *state.AppState, cs *composerState, threadID string) string {
	if st == nil || cs == nil {
		return ""
	}
	providerID := cs.ProviderID
	if providerID == "" && threadID != "" {
		if th, ok := st.FindThread(threadID); ok && th != nil {
			providerID = th.ProviderID
		}
	}
	if providerID == "" {
		return ""
	}
	hostID := activeHostForComposer(st, cs, threadID)
	provs := st.ProvidersForHost(hostID)
	if len(provs) == 0 && st.IsRemoteHost(hostID) {
		provs = st.ProvidersForHost("")
	}
	for _, pr := range provs {
		if pr.ID != providerID {
			continue
		}
		if pr.Capabilities.Images {
			return ""
		}
		name := pr.Name
		if name == "" {
			name = pr.ID
		}
		return fmt.Sprintf("%s doesn't support image attachments", name)
	}
	return ""
}

// attachLocalFile queues a file for upload. Uploads run one at a time in the
// order files were added, so attachments keep their batch order and only one
// file's bytes are held in memory at once.
func attachLocalFile(st *state.AppState, cs *composerState, threadID, rawPath string) {
	if cs == nil {
		return
	}
	cs.uploadQueue = append(cs.uploadQueue, queuedUpload{threadID: threadID, path: rawPath})
	cs.PendingUploads++
	if !cs.uploadRunning {
		startNextUpload(st, cs)
	}
}

func startNextUpload(st *state.AppState, cs *composerState) {
	if len(cs.uploadQueue) == 0 {
		cs.uploadRunning = false
		return
	}
	next := cs.uploadQueue[0]
	cs.uploadQueue = cs.uploadQueue[1:]
	cs.uploadRunning = true
	uploadLocalFile(st, cs, next.threadID, next.path, func() {
		cs.PendingUploads--
		startNextUpload(st, cs)
	})
}

type queuedUpload struct {
	threadID string
	path     string
}

func attachLocalFiles(st *state.AppState, cs *composerState, threadID string, paths []string) {
	for _, p := range paths {
		attachLocalFile(st, cs, threadID, p)
	}
}

func pickComposerAttachments(st *state.AppState, cs *composerState, threadID string) {
	if picker := OnPickAttachmentFiles; picker != nil {
		picker(func(paths []string) {
			attachLocalFiles(st, cs, threadID, paths)
		})
	}
}

// pasteComposerImages attaches the images on the clipboard: image files
// copied in Finder, or image data when no text is pasted alongside it (so
// spreadsheet cells, which carry both, still paste as text). It reports
// whether it took the paste.
func pasteComposerImages(st *state.AppState, cs *composerState, threadID string, clip transfer.Data, text string) bool {
	if files, err := clip.Files(); err == nil {
		var images []string
		for _, f := range files {
			if isImageMIME(detectAttachmentMIME(f, nil)) {
				images = append(images, f)
			}
		}
		if len(images) > 0 {
			attachLocalFiles(st, cs, threadID, images)
			// Finder copies carry the file names as text; any other text that
			// came along (a mixed paste) still pastes into the draft.
			return clipboardTextIsFileNames(text, files)
		}
	}
	if strings.TrimSpace(text) != "" {
		return false
	}
	png, err := clip.Read(transfer.PNG)
	if err != nil || len(png) == 0 {
		return false
	}
	path, err := savePastedImage(png)
	if err != nil {
		if st != nil {
			st.PushToast(state.ToastError, "Paste failed", err.Error())
		}
		return true
	}
	attachLocalFile(st, cs, threadID, path)
	return true
}

// clipboardTextIsFileNames reports whether text is empty or only the copied
// files' names or paths, one per line, as Finder puts on the clipboard.
func clipboardTextIsFileNames(text string, files []string) bool {
	names := map[string]bool{}
	for _, f := range files {
		names[f] = true
		names[filepath.Base(f)] = true
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !names[line] {
			return false
		}
	}
	return true
}

// pastedImageRetention is how long pasted screenshots are kept on disk. They
// are uploaded as attachment blobs right away, so the temp copy only has to
// outlive the upload.
const pastedImageRetention = 24 * time.Hour

func pastedImagesDir() string {
	return filepath.Join(os.TempDir(), "glitched-nova-pastes")
}

// prunePastedImages removes pasted-image temp files older than maxAge.
func prunePastedImages(dir string, maxAge time.Duration, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "pasted-image-") {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func savePastedImage(png []byte) (string, error) {
	dir := pastedImagesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	prunePastedImages(dir, pastedImageRetention, time.Now())
	f, err := os.CreateTemp(dir, "pasted-image-*.png")
	if err != nil {
		return "", err
	}
	if _, err := f.Write(png); err != nil {
		f.Close()
		return "", err
	}
	return f.Name(), f.Close()
}

// renderAttachmentThumbs shows image attachments as previews, each with a
// remove button; other attachments stay chips.
func renderAttachmentThumbs(c *ui.Context, cs *composerState, keyPrefix string, tk novaTokens) {
	if !slices.ContainsFunc(cs.Attachments, func(a composerAttachment) bool { return a.Thumb != nil }) {
		return
	}
	ui.Row(c.Key(keyPrefix+"-thumbs")).
		FillWidth().
		Padding(12, 14, 0, 14).
		Wrap().
		Gap(8).
		Children(func() {
			for _, att := range cs.Attachments {
				if att.Thumb == nil {
					continue
				}
				a := att
				ui.Box(c.Key(keyPrefix+"-thumb-"+a.ID)).
					Size(attachmentThumbSize, attachmentThumbSize).
					Shrink(0).
					Radius(8).
					Clip().
					Background(tk.Secondary).
					Border(0.5, tk.Border1).
					Tooltip(a.Filename).
					Children(func() {
						ui.Image(c, a.Thumb).
							Fit(ui.Cover).
							Size(attachmentThumbSize, attachmentThumbSize).
							Label("Preview of " + a.Filename)
						rm := ui.ButtonBase(c.Key(keyPrefix+"-rmatt-"+a.ID)).
							Absolute().
							Top(3).
							Right(3).
							Size(18, 18).
							Center().
							Radius(9).
							Background(ui.RGBA(0, 0, 0, 0.6)).
							Label("Remove " + a.Filename)
						if rm.Hovered() {
							rm.Background(ui.RGBA(0, 0, 0, 0.8))
						}
						rm.OnClick(func() {
							cs.Attachments = slices.DeleteFunc(cs.Attachments, func(x composerAttachment) bool { return x.ID == a.ID })
						})
						rm.Children(func() {
							theme.Icon(c, "xmark", 9, ui.RGB(255, 255, 255))
						})
					})
			}
		})
}
