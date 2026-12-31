package thread

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // DecodeConfig for thumbnail size checks
	_ "image/jpeg" // DecodeConfig for thumbnail size checks
	_ "image/png"  // DecodeConfig for thumbnail size checks
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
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

// attachmentThumbMaxPixels caps the source size we decode for a preview: the
// decoder holds the full image before scaling, so a small but highly
// compressible file with huge dimensions would allocate gigabytes.
var attachmentThumbMaxPixels int64 = protocol.MaxPreviewImagePixels

// composerUploadsPending reports whether attachment uploads (for example the
// rest of a multi-file drop or picker batch) are still in flight. Sending
// waits for them so a message never goes out with part of a batch.
func composerUploadsPending(cs *composerState) bool {
	return cs != nil && cs.uploads.Get().Pending.Get() > 0
}

func isImageMIME(mimeType string) bool {
	return strings.HasPrefix(mimeType, "image/")
}

// attachmentThumbnail decodes a small preview of image data, or nil for
// non-images, formats whose size cannot be checked, and images too large to
// decode safely (those keep the file chip).
func attachmentThumbnail(mimeType string, data []byte) *ui.Bitmap {
	if !isImageMIME(mimeType) {
		return nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || int64(cfg.Width)*int64(cfg.Height) > attachmentThumbMaxPixels {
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
	providerID := cs.ProviderID.Get()
	if providerID == "" && threadID != "" {
		if th, ok := st.KnownThread(threadID); ok && th != nil {
			providerID = th.ProviderID
		}
	}
	return st.ImagesUnsupported(providerID, activeHostForComposer(st, cs, threadID))
}

// attachLocalFile queues a file for upload. Uploads run one at a time in the
// order files were added, so attachments keep their batch order and only one
// file's bytes are held in memory at once.
func attachLocalFile(st *state.AppState, cs *composerState, threadID, rawPath string) {
	queueUpload(st, cs, queuedUpload{threadID: threadID, path: rawPath})
}

func queueUpload(st *state.AppState, cs *composerState, up queuedUpload) {
	if cs == nil {
		return
	}
	up.hubEpoch, up.draft = st.HubEpoch(), cs.uploads.Peek()
	if up.text != "" && st.EditedMessage(up.threadID) != "" {
		up.paste(st, cs)
		return
	}
	if st.NoFilesInEdit(up.threadID) {
		return
	}
	cs.uploadQueue = append(cs.uploadQueue, up)
	up.draft.Pending.Set(up.draft.Pending.Peek() + 1)
	if !cs.uploadRunning {
		startNextUpload(st, cs)
	}
}

func startNextUpload(st *state.AppState, cs *composerState) {
	// Files queued before a hub switch are dropped, not sent to the new hub.
	for len(cs.uploadQueue) > 0 && cs.uploadQueue[0].hubEpoch != st.HubEpoch() {
		dropped := cs.uploadQueue[0]
		dropped.paste(st, cs)
		cs.uploadQueue = cs.uploadQueue[1:]
		cs.uploadDone(st, dropped.draft, false)
	}
	if len(cs.uploadQueue) == 0 {
		cs.uploadRunning = false
		return
	}
	next := cs.uploadQueue[0]
	cs.uploadQueue = cs.uploadQueue[1:]
	cs.uploadRunning = true
	uploadLocalFile(st, cs, next.threadID, next.path, next.draft, func(attached bool) {
		if !attached {
			next.paste(st, cs)
		}
		cs.uploadDone(st, next.draft, attached && next.hubEpoch == st.HubEpoch())
		startNextUpload(st, cs)
	})
}

type queuedUpload struct {
	threadID string
	path     string
	hubEpoch uint64
	draft    *state.DraftUploads // that it is for
	text     string              // of a paste, which is pasted after all if the upload fails
	// Where it was pasted, in that version of the draft.
	anchor, caret int
	version       uint64
}

// paste puts the text, if there is one, where it was pasted, or at the end of
// that draft if it has changed since, so that it replaces nothing else.
func (u queuedUpload) paste(st *state.AppState, cs *composerState) {
	if u.text == "" {
		return
	}
	if draft := st.UploadsNow(u.draft); cs.left(st, draft) {
		st.AddToDraft(draft.Hub, draft.Chat, state.ComposerDraft{Text: u.text})
		return
	}
	d := cs.editor.document(cs.Draft.Peek())
	if doc := d.Document(); doc.Version() == u.version {
		doc.SetSelection(u.anchor, u.caret)
	} else {
		cs.editor.caretToEnd()
	}
	d.PasteText(u.text)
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
			// The click on the paper clip took the keyboard from the draft.
			if cs.Editor.Valid() {
				cs.Editor.Focus()
			}
		})
	}
}

// pasteComposerImages attaches the images on the clipboard and reports whether
// it took the paste.
func pasteComposerImages(st *state.AppState, cs *composerState, threadID string, clip transfer.Data, text string) bool {
	if LongPaste(text) && st.PendingLaunch(threadID) != nil {
		return false // The thread to attach it to is still to come, and the draft goes there.
	}
	files, took, err := PastedFiles(clip, text)
	if err != nil && st != nil {
		st.PushToast(state.ToastError, "Paste failed", err.Error())
	}
	if took && len(files) == 1 && LongPaste(text) {
		up := queuedUpload{threadID: threadID, path: files[0], text: text}
		doc := cs.editor.document(cs.Draft.Peek()).Document()
		up.anchor, up.caret = doc.Selection()
		up.version = doc.Version()
		queueUpload(st, cs, up)
		return true
	}
	attachLocalFiles(st, cs, threadID, files)
	return took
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

// prunePastedImages removes the temp files of pastes older than maxAge, but for
// the paths in keep.
func prunePastedImages(dir string, maxAge time.Duration, now time.Time, keep ...string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "pasted-") && !strings.HasPrefix(e.Name(), "browser-annotation-") {
			continue
		}
		if slices.Contains(keep, filepath.Join(dir, e.Name())) {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// pastedTextFileBytes is from where a pasted text is attached as a file
// instead of filling the message field.
const pastedTextFileBytes = 32 << 10

// LongPaste reports whether PastedFiles makes a file of text.
func LongPaste(text string) bool { return len(text) >= pastedTextFileBytes }

func savePasted(name string, data []byte, keep []string) (string, error) {
	dir := pastedImagesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	prunePastedImages(dir, pastedImageRetention, time.Now(), keep...)
	f, err := os.CreateTemp(dir, name)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	return f.Name(), f.Close()
}

// renderAttachmentThumbs shows image attachments as previews that open the
// image, each with a remove button; other attachments stay chips.
func renderAttachmentThumbs(st *state.AppState, cs *composerState, keyPrefix string, tkFn func() novaTokens) {
	// An annotation's screenshot shows in its card, not here.
	thumbItems := func() []composerAttachment {
		var out []composerAttachment
		atts := cs.Attachments.Get()
		cardImages := annotationImages(attachmentCards(atts))
		for _, att := range atts {
			if att.Thumb != nil && shownApart(att, cardImages) {
				out = append(out, att)
			}
		}
		return out
	}
	hasThumbs := func() bool { return len(thumbItems()) > 0 }
	ui.Show(hasThumbs, func() {
		ui.Row().Key(keyPrefix+"-thumbs").
			Style(s.Width(s.Fill), s.Padding(theme.Space12, theme.Space12, 0, theme.Space12), s.Wrap(true), s.Gap(theme.Space8)).
			Children(func() {
				ui.For(thumbItems, func(a composerAttachment) string { return a.ID }, func(a composerAttachment) {
					attachmentThumbFrame(ui.Box().Key(keyPrefix+"-thumb-"+a.ID), a.Filename, tkFn).
						Children(func() {
							ui.ButtonBase().Key(keyPrefix+"-openatt-"+a.ID).
								Style(s.Width(s.Fill), s.Height(s.Fill), s.Radius(theme.RowRadius)).
								Label("Open " + a.Filename).
								OnClick(func() { openComposerImage(st, cs, a.ID) }).
								Children(func() { attachmentThumbImage(a.Thumb, "Preview of "+a.Filename) })
							rm := ui.ButtonBase().Key(keyPrefix+"-rmatt-"+a.ID).
								Style(
									s.Position(s.Absolute),
									s.Top(theme.Space4),
									s.Right(theme.Space4),
									s.Width(18),
									s.Height(18),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.Radius(theme.PillRadius),
									s.Background(s.RGBA(0, 0, 0, 0.6)),
									s.Hover(s.Background(s.RGBA(0, 0, 0, 0.8))),
								).
								Label("Remove " + a.Filename)
							rm.OnClick(func() {
								cs.Attachments.Update(func(prev []composerAttachment) []composerAttachment {
									return slices.DeleteFunc(slices.Clone(prev), func(x composerAttachment) bool { return x.ID == a.ID })
								})
							})
							rm.Children(func() {
								theme.Icon("xmark", 9, s.RGB(255, 255, 255))
							})
						})
				})
			})
	})
}

// attachmentThumbFrame styles el as an attachment thumbnail tile, shared by
// the composer and sent user messages.
func attachmentThumbFrame(el ui.Element, filename string, tkFn func() novaTokens) ui.Element {
	return el.
		Style(
			s.Width(attachmentThumbSize),
			s.Height(attachmentThumbSize),
			s.NoShrink(true),
			s.Radius(theme.RowRadius),
			s.Overflow(s.Clip),
			s.Background(func() s.Color { return tkFn().Secondary }),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(func() s.Color { return tkFn().Border2 }),
		).
		Tooltip(filename)
}

func attachmentThumbImage(thumb *ui.Bitmap, label string) {
	ui.Image(thumb).
		Fit(ui.Cover).
		Style(s.Width(attachmentThumbSize), s.Height(attachmentThumbSize)).
		Label(label)
}

// attachmentDownloader is optionally implemented by state.Backend adapters
// that fetch attachment bytes from novad's GET /api/attachments/{id}.
type attachmentDownloader interface {
	DownloadAttachment(ctx context.Context, attachmentID string) ([]byte, error)
}

// sentAttachmentMIME returns a's MIME type, falling back to its extension.
func sentAttachmentMIME(a protocol.Attachment) string {
	if isImageMIME(a.MimeType) {
		return a.MimeType
	}
	return detectAttachmentMIME(a.Filename, nil)
}

// sentThumbRetryAfter is how long a failed preview load waits before a later
// render tries again; each further failure doubles it, up to
// sentThumbMaxAttempts loads in all.
var sentThumbRetryAfter = 30 * time.Second

const (
	sentThumbMaxAttempts = 5
	// sentThumbLoadTimeout bounds one load once it holds its slots: a
	// download of up to protocol.MaxAttachmentBytes from a remote hub can
	// take a while.
	sentThumbLoadTimeout = 2 * time.Minute
	// sentThumbQueueTimeout bounds the whole load, waiting for slots included.
	sentThumbQueueTimeout = 15 * time.Minute
)

// Slots bound how many full-size images are in memory at once while a thread
// full of photos loads its previews: a load holds a decode slot from reading
// the file through decoding it, and a download slot from starting a download
// through decoding it.
var (
	sentThumbDecodeSlots   = make(chan struct{}, 2)
	sentThumbDownloadSlots = make(chan struct{}, 2)
)

// takeSlot waits for a free slot in slots and returns its release.
func takeSlot(ctx context.Context, slots chan struct{}) (release func(), err error) {
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// errNoPreview reports image data that loaded but cannot be previewed.
var errNoPreview = errors.New("cannot preview image")

// sentThumb is the preview state of one sent image attachment.
type sentThumb struct {
	bitmap    *ui.Bitmap
	loading   bool
	failures  int
	failedAt  time.Time
	failedHub string // hub the failures came from; another hub starts afresh
	permanent bool   // retrying won't help: undecodable, too large, or gone
}

// retryDue reports whether a load should start now.
func (e sentThumb) retryDue(now time.Time) bool {
	if e.failures == 0 {
		return true
	}
	if e.permanent || e.failures >= sentThumbMaxAttempts {
		return false
	}
	return now.Sub(e.failedAt) >= sentThumbRetryAfter<<(e.failures-1)
}

// sentThumbLoadPermanent reports whether a failed load would fail again.
func sentThumbLoadPermanent(err error) bool {
	return errors.Is(err, errNoPreview) ||
		errors.Is(err, protocol.ErrAttachmentTooLarge) ||
		errors.Is(err, protocol.ErrAttachmentUnavailable) ||
		errors.Is(err, os.ErrNotExist)
}

// sentThumbs caches previews of image attachments on sent messages by
// attachment ID.
var (
	sentThumbsRev = ui.NewSignal(uint64(0))
	sentThumbs    = struct {
		sync.Mutex
		m map[string]sentThumb
	}{m: map[string]sentThumb{}}
)

// attachmentContentKey keys the sent preview caches by a file's content. A
// message for a thread on another host comes back with new attachment IDs, and
// its previews must not go away for that. "" when the content isn't known.
func attachmentContentKey(sha256 string) string {
	if sha256 == "" {
		return ""
	}
	return "sha256:" + strings.ToLower(sha256)
}

// cacheSentThumb records a preview the composer already decoded, so the sent
// message shows it without reloading the image.
func cacheSentThumb(attachmentID, sha256 string, thumb *ui.Bitmap) {
	if attachmentID == "" || thumb == nil {
		return
	}
	sentThumbs.Lock()
	storeSentThumbLocked(attachmentID, sha256, thumb)
	sentThumbs.Unlock()
}

func storeSentThumbLocked(attachmentID, sha256 string, thumb *ui.Bitmap) {
	sentThumbs.m[attachmentID] = sentThumb{bitmap: thumb}
	if key := attachmentContentKey(sha256); key != "" {
		sentThumbs.m[key] = sentThumb{bitmap: thumb}
	}
}

// sentThumbLoading reports whether a's preview is on its way for the first
// time, so the message can keep its place.
func sentThumbLoading(a protocol.Attachment) bool {
	sentThumbs.Lock()
	defer sentThumbs.Unlock()
	entry := sentThumbs.m[a.ID]
	return entry.loading && entry.failures == 0
}

// sentAttachmentThumb returns the preview of an image attachment on a sent
// message, starting a load on first use. It reads LocalPath when the hub is
// local and otherwise downloads the blob from the hub. nil means not an
// image, still loading, or unloadable; a failed load retries with backoff
// unless it failed permanently.
func sentAttachmentThumb(st *state.AppState, a protocol.Attachment) *ui.Bitmap {
	return sentAttachmentThumbCtx(nil, st, a)
}

func sentAttachmentThumbCtx(c *ui.Context, st *state.AppState, a protocol.Attachment) *ui.Bitmap {
	mimeType := sentAttachmentMIME(a)
	if st == nil || a.ID == "" || !isImageMIME(mimeType) || a.Size > protocol.MaxAttachmentBytes {
		return nil
	}
	localPath := ""
	if !st.IsRemoteHub() {
		localPath = a.LocalPath
	}
	downloader, canDownload := st.Backend.(attachmentDownloader)
	if localPath == "" && !canDownload {
		return nil
	}

	hubID := st.ActiveHub.ID
	sentThumbs.Lock()
	entry := sentThumbs.m[a.ID]
	if same := sentThumbs.m[attachmentContentKey(a.SHA256)]; entry.bitmap == nil && same.bitmap != nil {
		entry = same
		sentThumbs.m[a.ID] = same
	}
	if entry.bitmap == nil && entry.failures > 0 && entry.failedHub != hubID {
		entry = sentThumb{}
	}
	if entry.bitmap != nil || entry.loading || !entry.retryDue(time.Now()) {
		sentThumbs.Unlock()
		return entry.bitmap
	}
	sentThumbs.m[a.ID] = sentThumb{loading: true, failures: entry.failures, failedAt: entry.failedAt}
	sentThumbs.Unlock()

	var thumb *ui.Bitmap
	// decode runs here, off the UI thread: MyGo bitmaps are plain pixels until drawn.
	decode := func(data []byte) error {
		if thumb = attachmentThumbnail(mimeType, data); thumb == nil {
			return fmt.Errorf("%w: %s", errNoPreview, a.Filename)
		}
		return nil
	}
	work := func(queueCtx context.Context) error {
		if localPath != "" {
			release, err := takeSlot(queueCtx, sentThumbDecodeSlots)
			if err != nil {
				return err
			}
			data, err := readLimitedFile(localPath)
			if err == nil {
				err = decode(data)
				release()
				return err
			}
			release()
			if !canDownload {
				return err
			}
		}
		releaseDownload, err := takeSlot(queueCtx, sentThumbDownloadSlots)
		if err != nil {
			return err
		}
		defer releaseDownload()
		// The load timeout starts once a slot is held, so queueing behind
		// other previews doesn't eat into it.
		ctx, cancel := context.WithTimeout(queueCtx, sentThumbLoadTimeout)
		data, err := downloader.DownloadAttachment(ctx, a.ID)
		cancel()
		if err != nil {
			return err
		}
		releaseDecode, err := takeSlot(queueCtx, sentThumbDecodeSlots)
		if err != nil {
			return err
		}
		defer releaseDecode()
		return decode(data)
	}
	recordResult := func(err error) {
		sentThumbs.Lock()
		if err != nil {
			sentThumbs.m[a.ID] = sentThumb{
				failures:  entry.failures + 1,
				failedAt:  time.Now(),
				failedHub: hubID,
				permanent: sentThumbLoadPermanent(err),
			}
		} else {
			storeSentThumbLocked(a.ID, a.SHA256, thumb)
		}
		sentThumbs.Unlock()
	}
	notifyRev := func() {
		sentThumbsRev.Set(sentThumbsRev.Peek() + 1)
	}

	if st.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), sentThumbQueueTimeout)
		err := work(ctx)
		cancel()
		recordResult(err)
		if c != nil {
			c.Post(notifyRev)
		}
	} else {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), sentThumbQueueTimeout)
			err := work(ctx)
			cancel()
			switch {
			case st.Window() != nil:
				st.Dispatch(func() {
					recordResult(err)
					notifyRev()
				})
			case c != nil:
				c.Post(func() {
					recordResult(err)
					notifyRev()
				})
			default:
				recordResult(err)
			}
		}()
	}
	sentThumbs.Lock()
	defer sentThumbs.Unlock()
	return sentThumbs.m[a.ID].bitmap
}

func readLimitedFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > protocol.MaxAttachmentBytes {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", protocol.ErrAttachmentTooLarge, filepath.Base(path), protocol.MaxAttachmentBytes)
	}
	return os.ReadFile(path)
}

// renderSentAttachmentThumb shows an image attachment on a sent message as a
// thumbnail that open opens. A nil thumb is still loading and shows the
// file's name in a tile of the same size.
func renderSentAttachmentThumb(key string, a protocol.Attachment, thumb *ui.Bitmap, tkFn func() novaTokens, open func()) {
	btn := attachmentThumbFrame(ui.ButtonBase().Key(key), a.Filename, tkFn).
		Style(s.Hover(s.BorderWidth(1))).
		Label("Open " + a.Filename)
	btn.OnClick(open)
	btn.Children(func() {
		if thumb != nil {
			attachmentThumbImage(thumb, "Image "+a.Filename)
			return
		}
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(theme.Space4), s.Justify(s.Center)).Children(func() {
			theme.Label(theme.Small, a.Filename, s.Palette.TextMuted).Style(s.SingleLine(true))
		})
	})
}

// openSentAttachment opens an attachment of a message: an image in the
// lightbox, together with the message's other images, and any other file in a
// pane tab.
func openSentAttachment(st *state.AppState, threadID string, atts []protocol.Attachment, a protocol.Attachment) {
	if !isImageMIME(sentAttachmentMIME(a)) {
		openAttachmentPane(st, threadID, a)
		return
	}
	OpenImageAttachments(st, threadID, atts, a.ID, false)
}

// openComposerImage opens an image that is still in the composer, whose path
// is always on this computer.
func openComposerImage(st *state.AppState, cs *composerState, id string) {
	var atts []protocol.Attachment
	for _, a := range cs.Attachments.Peek() {
		atts = append(atts, protocol.Attachment{ID: a.ID, Filename: a.Filename, MimeType: a.MimeType, SHA256: a.SHA256, LocalPath: a.Path})
	}
	OpenImageAttachments(st, "", atts, id, true)
}

func openAttachmentPane(st *state.AppState, threadID string, a protocol.Attachment) {
	st.OpenPaneTab(threadID, "", state.PaneTab{
		Kind:       state.PaneAttachment,
		Title:      a.Filename,
		ResourceID: a.ID,
		Path:       a.LocalPath,
		Closable:   true,
	})
}
