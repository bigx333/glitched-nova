package mobile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/imagepicker"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// attachmentUploader is optionally implemented by state.Backend adapters that
// upload files to the hub.
type attachmentUploader interface {
	UploadAttachment(ctx context.Context, threadID, filename, mimeType string, data []byte) (protocol.Attachment, error)
}

// DraftFile is a file picked for the next message, or a thread that it links. A
// file is sent once its upload has given it an ID.
type DraftFile struct {
	Attachment protocol.Attachment
	Thread     protocol.LinkedThreadRef // the thread, for which only Chat is set too
	Path       string                   // the picker's copy, "" while the user picks; there until the file leaves the draft
	HubID      string                   // the hub it is for
	Chat       string                   // whose draft has it, as Shell.DraftChat
	Err        string                   // why it isn't uploaded

	key       int
	thumb     *ui.Bitmap
	uploading bool
}

func (f DraftFile) uploaded() bool { return f.Attachment.ID != "" || f.Thread.ThreadID != "" }
func (f DraftFile) waiting() bool  { return !f.uploaded() && f.Err == "" }

// pickFiles shows the system's picker of photos or of any files, which needs
// no permission, and returns copies of what the user chose.
func pickFiles(photos bool) ([]string, error) {
	if photos {
		return imagepicker.Pick(context.Background(), imagepicker.Options{Limit: -1})
	}
	return mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "Attach files", Multiple: true})
}

func (s *Shell) files() *ui.Signal[[]DraftFile] {
	if s.draftFiles == nil {
		s.draftFiles = ui.NewSignalFunc[[]DraftFile](nil, nil)
	}
	return s.draftFiles
}

// DraftFiles are the files picked for the next message of each chat, to keep while the
// system has the app closed.
func (s *Shell) DraftFiles() []DraftFile { return s.files().Peek() }

// RestoreDraftFiles puts back what DraftFiles gave before the app was closed.
func (s *Shell) RestoreDraftFiles(files []DraftFile) {
	files = slices.DeleteFunc(slices.Clone(files), func(f DraftFile) bool { return f.Path == "" && !f.uploaded() })
	for i := range files {
		s.draftFileKey++
		files[i].key = s.draftFileKey
		files[i].Chat = cmp.Or(files[i].Chat, s.DraftChat)
		if files[i].waiting() {
			files[i].Err = "The upload was interrupted."
		}
	}
	s.files().Set(files)
}

// clearDraft empties the composer.
func (s *Shell) clearDraft() {
	s.DraftText = ""
	if s.draftTextSig != nil {
		s.draftTextSig.Set("")
	}
	s.keepDraftFiles(func(f DraftFile) bool { return f.Chat != s.DraftChat })
}

// keepDraftFiles removes the draft files that keep says no to, with their
// uploads and the picker's copies.
func (s *Shell) keepDraftFiles(keep func(DraftFile) bool) {
	var left []DraftFile
	all := s.files().Peek()
	for _, f := range all {
		if keep(f) {
			left = append(left, f)
			continue
		}
		if f.uploading {
			s.cancelUpload()
		} else {
			removeCopies(f.Path)
		}
	}
	if len(left) != len(all) {
		s.files().Set(left)
	}
}

// removeCopies deletes copies that a picker made.
func removeCopies(paths ...string) {
	for _, path := range paths {
		if path != "" {
			_ = os.Remove(path)
		}
	}
}

func (s *Shell) changeDraftFile(key int, change func(*DraftFile)) (found bool) {
	files := slices.Clone(s.files().Peek())
	i := slices.IndexFunc(files, func(f DraftFile) bool { return f.key == key })
	if i < 0 {
		return false
	}
	change(&files[i])
	s.files().Set(files)
	return true
}

// attachPicked has the user pick files and uploads them for the next message.
// Until the system has copied them, a tile holds their place, so that no
// message goes without them. Removing it leaves them out.
func (s *Shell) attachPicked(st *state.AppState, threadID string, photos bool) {
	s.draftFileKey++
	place := DraftFile{
		Attachment: protocol.Attachment{ThreadID: threadID, Filename: "Preparing…"},
		HubID:      st.ActiveHub.ID, Chat: s.DraftChat, key: s.draftFileKey,
	}
	s.files().Set(append(slices.Clone(s.files().Peek()), place))
	pick := func() {
		paths, err := s.pickFiles(photos)
		st.Dispatch(func() {
			if err != nil {
				st.PushToast(state.ToastError, "Could not attach files", err.Error())
			}
			files := slices.Clone(s.files().Peek())
			at := slices.IndexFunc(files, func(f DraftFile) bool { return f.key == place.key })
			if at < 0 {
				removeCopies(paths...)
				return
			}
			var picked []DraftFile
			for _, path := range paths {
				f := files[at] // Its chat may have changed.
				s.draftFileKey++
				f.key, f.Path, f.Attachment.Filename = s.draftFileKey, path, filepath.Base(path)
				picked = append(picked, f)
			}
			s.files().Set(slices.Replace(files, at, at+1, picked...))
			s.uploadNext(st)
		})
	}
	if st.Window() == nil {
		pick()
		return
	}
	go pick()
}

// uploadNext uploads the first file that waits for it and is for this hub. One
// at a time holds only one file in memory.
func (s *Shell) uploadNext(st *state.AppState) {
	files := s.files().Peek()
	i := slices.IndexFunc(files, func(f DraftFile) bool {
		return f.waiting() && f.Path != "" && cmp.Or(f.HubID, st.ActiveHub.ID) == st.ActiveHub.ID
	})
	// The watch of the state comes back here once the hub can be reached.
	if i < 0 || s.cancelUpload != nil || st.HubSwitching || st.Connection != state.ConnConnected {
		return
	}
	f := files[i]
	uploader, ok := st.PinHub().(attachmentUploader)
	if !ok {
		s.changeDraftFile(f.key, func(f *DraftFile) { f.Err = state.ErrBackendUnavailable.Error() })
		s.uploadNext(st)
		return
	}
	// A second for each 64 kB, as the client allows an upload.
	timeout := 30 * time.Second
	if info, err := os.Stat(f.Path); err == nil {
		timeout += time.Duration(info.Size()/(64<<10)) * time.Second
	}
	canceled, cancel := context.WithCancel(context.Background())
	s.cancelUpload = cancel
	s.changeDraftFile(f.key, func(f *DraftFile) { f.uploading = true })
	var att protocol.Attachment
	st.RunBackend(timeout, func(ctx context.Context) error {
		ctx, stop := context.WithCancel(ctx)
		defer stop()
		defer context.AfterFunc(canceled, stop)()
		name, mimeType, data, thumb, err := thread.ReadAttachment(f.Path)
		if err != nil {
			return err
		}
		if thumb != nil {
			st.Dispatch(func() { s.changeDraftFile(f.key, func(f *DraftFile) { f.thumb = thumb }) })
		}
		att, err = uploader.UploadAttachment(ctx, f.Attachment.ThreadID, name, mimeType, data)
		if err == nil && att.ID == "" {
			err = errors.New("the hub gave the file no ID")
		}
		// Its path is on the hub.
		att.LocalPath = ""
		return err
	}, func(err error) {
		cancel()
		s.cancelUpload = nil
		there := s.changeDraftFile(f.key, func(f *DraftFile) {
			f.uploading = false
			if err != nil {
				f.Err = err.Error()
				if noAnswer := (*url.Error)(nil); errors.As(err, &noAnswer) {
					f.Err = "the hub can't be reached: " + noAnswer.Err.Error()
				}
				return
			}
			f.Attachment = att
			thread.CacheAttachmentThumb(att, f.thumb)
		})
		if !there {
			removeCopies(f.Path)
		}
		s.uploadNext(st)
	})
}

// sendBlocked says to the user why the draft's files keep it from being sent
// now, if they do.
func (s *Shell) sendBlocked(st *state.AppState, providerID, hostID string) bool {
	files := s.shownFiles()
	if i := slices.IndexFunc(files, func(f DraftFile) bool { return f.Err != "" }); i >= 0 {
		st.PushToast(state.ToastWarning, "Not sent", files[i].Attachment.Filename+" isn't uploaded. Try it again or remove it.")
		return true
	}
	if slices.ContainsFunc(files, DraftFile.waiting) {
		st.PushToast(state.ToastInfo, "Files are still uploading", "You can send your message when they finish.")
		return true
	}
	if slices.ContainsFunc(files, func(f DraftFile) bool { return thread.IsImageAttachment(f.Attachment) }) {
		if reason := st.ImagesUnsupported(providerID, hostID); reason != "" {
			st.PushToast(state.ToastWarning, "Remove images to send", reason)
			return true
		}
	}
	return false
}

// draftAttachments are the draft's uploaded files, as a message has them.
func (s *Shell) draftAttachments() []protocol.Attachment {
	var atts []protocol.Attachment
	for _, f := range s.shownFiles() {
		if f.Thread.ThreadID == "" {
			atts = append(atts, f.Attachment)
		}
	}
	return atts
}

func attachmentIDs(atts []protocol.Attachment) []string {
	return state.UnsentMessage{Attachments: atts}.AttachmentIDs()
}

// renderAttachButton opens the sheet to pick photos or files for the message.
func renderAttachButton(st *state.AppState, s *Shell, threadID string) {
	open := ui.NewSignal(false)
	Button("mobile-attach-btn", ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "paperclip", AccessLabel: "Attach photos or files"}).
		Style(mygostyle.NoShrink(true)).
		OnClick(func() {
			mygo.Haptics.Selection()
			open.Set(true)
		})

	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	const height = sheetGrabberHeight + 48 + 2*RowHeight + sheetScrollBottom
	Sheet(open, SheetSpec{
		DetentsFunc: func() []float32 {
			return []float32{min((height+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Title: "Attach to this message",
	}, func() {
		sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
			Group(func() {
				row := func(key, icon, title string, photos bool) {
					GroupRow(key, GroupRowSpec{Leading: func() { IconTile(icon, nil) }, Title: title}).OnClick(func() {
						mygo.Haptics.Selection()
						open.Set(false)
						s.attachPicked(st, threadID, photos)
					})
				}
				row("mobile-attach-photos", "photo", "Photos", true)
				row("mobile-attach-files", "doc.text", "Files", false)
			})
		})
	})
}

// draftFileSize is the side of a picked file's tile, which holds a remove
// button of HitMin.
const draftFileSize float32 = 64

// renderDraftFiles shows the picked files above the text, each to remove, and
// why one of them couldn't be uploaded.
func renderDraftFiles(st *state.AppState, s *Shell) {
	c := ui.Current()
	ui.Show(func() bool { return len(s.shownFiles()) > 0 }, func() {
		strip := ui.ScrollView().Key("mobile-draft-files").
			Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true))
		edgeScroll(strip, 6, 8, func() {
			ui.For(s.shownFiles, func(f DraftFile) int { return f.key }, func(f DraftFile) {
				ui.Dynamic(func() { renderDraftFile(c, st, s, f) })
			})
		})

		failed := func() (failed []DraftFile) {
			for _, f := range s.shownFiles() {
				if f.Err != "" {
					failed = append(failed, f)
				}
			}
			return failed
		}
		ui.Show(func() bool { return len(failed()) > 0 }, func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 0, 0, 6), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
				LabelBind(Meta, func() string {
					files := failed()
					if len(files) == 0 {
						return ""
					}
					text := files[0].Attachment.Filename + " isn't uploaded: " + files[0].Err
					if len(files) > 1 {
						text = fmt.Sprintf("%d files aren't uploaded. %s: %s", len(files), files[0].Attachment.Filename, files[0].Err)
					}
					return text
				}, mygostyle.Color{}).Style(
					mygostyle.TextColor(func() mygostyle.Color { return theme.Current().DangerInk }),
					mygostyle.MaxLines(3), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0),
				)
				Button("mobile-retry-files", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Try again", AccessLabel: "Try the upload again"}).OnClick(func() {
					mygo.Haptics.Light()
					for _, f := range failed() {
						s.changeDraftFile(f.key, func(f *DraftFile) { f.Err = "" })
					}
					s.uploadNext(st)
				})
			})
		})
	})
}

func renderDraftFile(c *ui.Context, st *state.AppState, s *Shell, f DraftFile) {
	a := f.Attachment
	icon := "doc.text"
	if f.Thread.ThreadID != "" {
		a.Filename, icon = thread.LinkedThreadTitle(f.Thread), thread.LinkedThreadIcon(f.Thread)
	}
	thumb := f.thumb
	if thumb == nil && a.ID != "" {
		thumb, _ = thread.AttachmentThumb(c, st, a) // after the app was closed
	}
	label := a.Filename
	switch {
	case f.Err != "":
		label += ", not uploaded"
	case f.waiting():
		label += ", uploading"
	}
	// An image has nothing in it for a screen reader, which needs the button.
	attachmentTile(ui.Box().Role(ui.RoleGroup).Label(label), icon, a.Filename, thumb, draftFileSize, HitMin-12, func() {
		cover := func(content func()) {
			ui.Row().Style(
				mygostyle.Position(mygostyle.Absolute), mygostyle.Left(0), mygostyle.Top(0), mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill),
				mygostyle.Align(mygostyle.End), mygostyle.Padding(6),
				mygostyle.Background(func() mygostyle.Color { return theme.Current().Card.Alpha(0.6) }),
			).Children(content)
		}
		switch {
		case f.Err != "":
			cover(func() { theme.Icon("exclamationmark.triangle", 16, mygostyle.Palette.Danger) })
		case f.waiting():
			cover(func() { theme.Spinner(16, ui.Untrack(theme.Current).Accent) })
		}
		ui.ButtonBase().Key("mobile-remove-file").
			Style(
				mygostyle.Position(mygostyle.Absolute), mygostyle.Right(0), mygostyle.Top(0),
				mygostyle.Width(HitMin), mygostyle.Height(HitMin),
				mygostyle.Align(mygostyle.Start), mygostyle.Justify(mygostyle.End), mygostyle.Padding(4),
			).
			Label("Remove " + a.Filename).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.keepDraftFiles(func(x DraftFile) bool { return x.key != f.key })
			}).
			Children(func() {
				ui.Row().Style(
					mygostyle.Width(22), mygostyle.Height(22), mygostyle.Radius(11), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
					mygostyle.Background(mygostyle.RGBA(0, 0, 0, 0.6)),
				).Children(func() { theme.Icon("xmark", 11, mygostyle.RGB(255, 255, 255)) })
			})
	})
}

// attachmentTile draws a file into el: its preview, as a square of size, or
// its name beside icon. clear is the room that the name leaves at the end.
func attachmentTile(el ui.Element, icon, name string, thumb *ui.Bitmap, size, clear float32, over func()) ui.Element {
	el.Style(
		mygostyle.Height(size), mygostyle.NoShrink(true), mygostyle.Radius(RadiusChip), mygostyle.Overflow(mygostyle.Clip),
		mygostyle.Background(func() mygostyle.Color { return theme.Current().Hover }),
	)
	return el.Children(func() {
		if thumb != nil {
			ui.Image(thumb).Fit(ui.Cover).Style(mygostyle.Width(size), mygostyle.Height(size)).Label(name)
		} else {
			ui.Row().Style(mygostyle.Height(size), mygostyle.MaxWidth(200), mygostyle.Padding(0, 10+clear, 0, 10), mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).Children(func() {
				theme.Icon(icon, 18, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
				Label(Meta, name, mygostyle.Color{}).Style(
					mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }),
					mygostyle.MaxLines(2), mygostyle.MinWidth(0),
				)
			})
		}
		if over != nil {
			over()
		}
	})
}

// renderSentAttachments shows a message's files above its text. An image
// opens in full.
func renderSentAttachments(st *state.AppState, threadID, key string, atts func() []protocol.Attachment) {
	c := ui.Current()
	ui.Show(func() bool { return len(atts()) > 0 }, func() {
		ui.Row().Key("u-files-"+key).
			Style(mygostyle.MaxWidth(mygostyle.Percent(82)), mygostyle.Wrap(true), mygostyle.Gap(6), mygostyle.Justify(mygostyle.End)).
			Children(func() {
				ui.For(atts, func(a protocol.Attachment) string { return a.ID }, func(a protocol.Attachment) {
					ui.Dynamic(func() {
						const size float32 = 72
						thumb, loading := thread.AttachmentThumb(c, st, a)
						if !thread.IsImageAttachment(a) {
							attachmentTile(ui.Box().Label(a.Filename), "doc.text", a.Filename, nil, HitMin, 0, nil)
							return
						}
						tile := ui.ButtonBase().Label("Open " + a.Filename)
						tile.OnClick(func() {
							images := slices.DeleteFunc(slices.Clone(atts()), func(a protocol.Attachment) bool { return !thread.IsImageAttachment(a) })
							at := slices.IndexFunc(images, func(x protocol.Attachment) bool { return x.ID == a.ID })
							if st.VisualRuntime != nil && at >= 0 {
								panes.OpenAttachmentImages(st, threadID, images, at, false)
							}
						})
						if loading {
							tile.Style(mygostyle.Width(size))
						}
						attachmentTile(tile, "doc.text", a.Filename, thumb, size, 0, nil)
					})
				})
			})
	})
}
