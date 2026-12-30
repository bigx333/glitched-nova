package mobile

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/drive"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// filesUI has the texts of threads' files that are open. An unsaved one stays
// when its page is left.
type filesUI struct {
	open    map[string]*editedFile // by fileAt.key
	sending state.InFlight
	rev     *ui.Signal[int] // counts what was saved, made and dropped
	sheet   *ui.Signal[bool]
	newPath *ui.Signal[string]
}

type editedFile struct {
	drive.OpenFile
	at   fileAt
	from [2]string // the host and folder that its thread had
	root string    // the folder it was in: that one, or a crew thread's
	crew string    // the title of that crew thread
	gone bool
}

func newFilesUI() *filesUI {
	return &filesUI{open: make(map[string]*editedFile), rev: ui.NewSignal(0), sheet: ui.NewSignal(false), newPath: ui.NewSignal("")}
}

func (u *filesUI) onlyDrafts() any {
	next := newFilesUI()
	next.sending = u.sending
	for key, d := range u.open {
		if d.Modified() {
			next.open[key] = d
		}
	}
	return next
}

func (u *filesUI) changed() { u.rev.Set(u.rev.Peek() + 1) }

// forget drops the texts that no page in kept shows, unless they are unsaved.
func (u *filesUI) forget(kept map[string]*openFile) {
	shown := make(map[string]bool, len(kept))
	for _, f := range kept {
		shown[f.at.key()] = true
	}
	for key, d := range u.open {
		if !shown[key] && !d.Modified() {
			delete(u.open, key)
		}
	}
}

// key names the file, at whatever line it is shown.
func (a fileAt) key() string { return a.thread + ":" + a.path }

// hold has the view show the text that is open of its file, and returns that.
func (f *openFile) hold() *editedFile {
	d := f.files.open[f.at.key()]
	if d == nil || !f.at.file {
		return nil
	}
	if f.code.Buffer != d.Buffer {
		f.code.Buffer = d.Buffer
		f.code.Refresh()
	}
	return d
}

// keep goes on with the text that is open, whatever the file is by now.
func (f *openFile) keep(d *editedFile) {
	f.file = panes.ThreadFile{FileContent: protocol.FileContent{Kind: "text"}, FromCrew: d.crew}
	f.code.ReadOnly = false
	f.loaded.Set(true)
	if f.table == nil {
		f.tabulate()
	}
	f.rev.Set(f.rev.Peek() + 1)
}

// took takes over what was read of a file. What the user has changed stays, with
// the version it began from, so that saving notices the other one.
func (f *openFile) took(file panes.ThreadFile, err error) {
	d := f.hold()
	if err != nil {
		f.failed.Set(panes.FileErrText(err))
		if d != nil && panes.IsMissing(err) {
			if d.gone = true; d.Modified() {
				f.failed.Set("This file isn't there any more. Save makes it anew.")
			}
		}
		return
	}
	f.failed.Set("")
	if d != nil && (d.Modified() || d.Base == file.SHA256) {
		// Unsaved text stays with the file it is of, even if another one is found
		// first by now, unless the thread has moved.
		if !d.Modified() || d.from != f.from || d.root == file.Root {
			d.gone, d.from, d.root, d.crew = false, f.from, file.Root, file.FromCrew
		}
		f.keep(d)
		return
	}
	delete(f.files.open, f.at.key())
	f.code.ReadOnly = file.Binary() || file.Truncated
	if !f.code.ReadOnly {
		f.file = panes.ThreadFile{} // to have a text of its own
	}
	f.show(file, f.loaded.Peek())
	if !f.code.ReadOnly {
		f.files.open[f.at.key()] = &editedFile{OpenFile: drive.OpenFile{Buffer: f.code.Buffer, Base: file.SHA256}, at: f.at, from: f.from, root: file.Root, crew: file.FromCrew}
	}
	f.loaded.Set(true)
	f.rev.Set(f.rev.Peek() + 1)
}

// write does work for the file at key, one at a time. What comes back after a
// switch to another hub is dropped.
func (u *filesUI) write(st *state.AppState, key, failed string, work func(context.Context) panes.WrittenFile, done func(panes.WrittenFile), taken func()) {
	var res panes.WrittenFile
	u.sending.RunOnHub(st, key, func(ctx context.Context, _ state.Backend) error {
		// It can have to wake the machine first.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		res = work(ctx)
		return res.Err
	}, func(err error) {
		if res.Host.ID != "" {
			st.UpsertHost(res.Host)
		}
		switch {
		case res.Taken():
			taken()
		case err != nil:
			st.PushToast(state.ToastError, failed, panes.FileErrText(err))
		default:
			done(res)
		}
		u.changed()
	})
}

// save writes the text of d to where the file is. If that isn't the version it
// began from, it asks; moved gets the file to show after it, that one or a copy.
func (u *filesUI) save(st *state.AppState, d *editedFile, moved func(to fileAt)) {
	host, folder := panes.ThreadFolder(st, d.at.thread)
	from, root := [2]string{host, folder}, folder
	if d.from == from {
		root = d.root
	}
	key, name := d.at.key(), d.at.path
	was := d.Buffer.String()
	sent, text := d.Sending()
	over := func(sha string) func(context.Context) panes.WrittenFile {
		hub := st.PinHub()
		return func(ctx context.Context) panes.WrittenFile {
			return panes.WriteFile(ctx, hub, protocol.FSWriteParams{HostID: host, RootPath: root, RelPath: name, Content: text, ExpectedSHA: sha})
		}
	}
	saved := func(made panes.WrittenFile) {
		d.Saved(sent)
		d.Base, d.from, d.root, d.gone = made.SHA256, from, root, false
		st.PushToast(state.ToastSuccess, "Saved", path.Base(name))
		moved(d.at)
	}
	keepBoth := func() {
		var names []string
		for n := 2; n < 12; n++ {
			names = append(names, drive.CopyName(name, n))
		}
		u.write(st, key, "Save failed", panes.CreateFile(st, d.at.thread, host, root, text, names...), func(made panes.WrittenFile) {
			to := fileAt{thread: d.at.thread, path: made.Path, file: true}
			where := to.path
			if root != folder {
				where += ", in the crew's worktree"
			}
			st.PushToast(state.ToastSuccess, "Saved", "Your text is in "+where)
			// The path leads to the copy unless that is in a crew thread's folder, as
			// its thread's comes first, or text of such a file is open under it.
			c, now := u.open[to.key()], d.Buffer.String()
			leads := root == folder && (c == nil || c.root == root)
			// What was typed since goes along, unsaved, if the copy isn't open. What is
			// open stays as it is, and then that stays here.
			if u.open[key] != d || now != was && (c != nil || !leads) {
				return
			}
			delete(u.open, key)
			if !leads {
				moved(d.at)
				return
			}
			if c == nil {
				c = &editedFile{OpenFile: drive.OpenFile{Buffer: fileBuffer(to.path, text), Base: made.SHA256}, at: to, from: from, root: root}
				if now != was {
					c.Buffer.Set(now)
				}
				u.open[to.key()] = c
			}
			moved(to)
		}, func() {
			st.PushToast(state.ToastError, "Save failed", "There are files of all the names that were tried.")
		})
	}
	var ask func()
	ask = func() {
		drive.AskConflict(st, name, func() { u.write(st, key, "Save failed", over(""), saved, ask) }, keepBoth)
	}
	switch {
	case d.gone:
		u.write(st, key, "Save failed", panes.CreateFile(st, d.at.thread, host, root, text, name), saved, ask)
	case d.Base == "":
		ask() // It can't be told whether the file has changed.
	default:
		u.write(st, key, "Save failed", over(d.Base), saved, ask)
	}
}

// editParts are Save and Discard, for a file that can be edited.
func (f *openFile) editParts(st *state.AppState, s *Shell) *fileEdit {
	u, key := f.files, f.at.key()
	open := func() *editedFile {
		_, _, _ = u.rev.Get(), f.rev.Get(), f.code.Version()
		return u.open[key]
	}
	readAgain := func() {
		for _, f := range s.openedFiles { // The user can have come back to it.
			if f.at.key() == key {
				f.loaded.Set(false)
				f.read(st)
			}
		}
	}
	return &fileEdit{
		read:  func() { f.read(st) },
		tools: func() {},
		buttons: func() {
			ui.DynamicOn(func() bool { return open() != nil }, func(can bool) {
				if !can {
					return
				}
				saveButtons(st, "mobile-file", func() bool { d := open(); return d != nil && d.Modified() }, u.sending.Has(key), func() bool { return true }, func() {
					delete(u.open, key)
					readAgain()
					u.changed()
				}, func() {
					if d := u.open[key]; d != nil {
						u.save(st, d, func(to fileAt) {
							if to.key() == key {
								f.failed.Set("")        // what was wrong with the file before
								if u.open[key] == nil { // the text is in a copy
									readAgain()
								}
							} else if s.shownFile() == f.at {
								s.openFile(to.thread, to.path, 0)
							}
						})
					}
				})
			})
		},
	}
}

// newFile is the button for a file in the folder, and the sheet with its name.
func (f *openFile) newFile(st *state.AppState, s *Shell) {
	const making = "a new file" // no fileAt.key
	u := f.files
	FloatingButton("New file", plusIcon).Key("mobile-file-fab").Style(style.Position(style.Absolute), style.Right(16), style.Bottom(16)).OnClick(func() {
		mygo.Haptics.Selection()
		u.newPath.Set(path.Join(f.at.path, "untitled.md"))
		u.sheet.Set(true)
	})
	nameSheet("mobile-file", u.sheet, u.newPath, func(string) bool { return u.sending.Has(making)() }, func(name string) {
		host, root := panes.ThreadFolder(st, f.at.thread)
		open := func(line int) {
			if u.sheet.Peek() {
				u.sheet.Set(false)
				s.openFile(f.at.thread, name, line)
			}
		}
		u.write(st, making, "Create file failed", panes.CreateFile(st, f.at.thread, host, root, "", name), func(panes.WrittenFile) {
			open(1) // to write in, also if it has a preview
		}, func() {
			st.PushToast(state.ToastInfo, "This file is there already", name)
			open(0)
		})
	}, func() {})
}

// renderUnsaved lists the thread's files with unsaved edits, wherever they are.
func renderUnsaved(s *Shell, f *openFile) {
	var unsaved []fileAt
	for _, d := range f.files.open {
		if d.at.thread == f.at.thread && d.Modified() {
			unsaved = append(unsaved, d.at)
		}
	}
	if len(unsaved) == 0 {
		return
	}
	slices.SortFunc(unsaved, func(a, b fileAt) int { return strings.Compare(a.path, b.path) })
	SectionLabel(theme.SectionLabelSpec{Title: "Not saved"})
	Group(func() {
		for _, at := range unsaved {
			dir := strings.TrimPrefix(path.Dir(at.path), ".")
			GroupRow("unsaved-"+at.path, GroupRowSpec{Leading: func() { IconTile(panes.FileIcon(at.path, false), nil) }, Title: path.Base(at.path), Subtitle: dir, Chevron: true}).OnClick(func() {
				mygo.Haptics.Selection()
				s.openFile(at.thread, at.path, 0)
			})
		}
	})
}
