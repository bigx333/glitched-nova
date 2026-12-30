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
	from [2]string // the host and folder it was read from, and is saved to
	crew string    // the title of the crew thread that has that folder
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

// hold has the view show the text that is open of its file, and returns that. What
// is open without edits can be of another folder, and then doesn't count.
func (f *openFile) hold() *editedFile {
	if !f.at.file {
		return nil
	}
	d := f.files.open[f.at.key()]
	if d == nil || !d.Modified() && (!f.placed || d.from != f.from) {
		f.code.ReadOnly = true // until it is read
		return nil
	}
	f.from, f.crew, f.placed = d.from, d.crew, true
	if f.code.Buffer != d.Buffer {
		f.code.Buffer = d.Buffer
		f.code.Refresh()
	}
	return d
}

// keep goes on with the text that is open, whatever the file is by now.
func (f *openFile) keep() {
	f.file = panes.ThreadFile{FileContent: protocol.FileContent{Kind: "text"}, FromCrew: f.crew}
	f.code.ReadOnly = false
	f.loaded.Set(true)
	if f.table == nil {
		f.tabulate()
	}
	f.rev.Set(f.rev.Peek() + 1)
}

func openFileErr(err error) string {
	if panes.IsFolderMissing(err) {
		return "The folder that this file was in isn't there any more."
	}
	return panes.FileErrText(err)
}

// took takes over what was read of a file. What the user has changed stays, with
// the version it began from, so that saving notices the other one.
func (f *openFile) took(file panes.ThreadFile, err error) {
	d := f.hold()
	if err != nil {
		f.failed.Set(openFileErr(err))
		if d != nil && panes.IsMissing(err) && !panes.IsFolderMissing(err) {
			if d.gone = true; d.Modified() {
				f.failed.Set("This file isn't there any more. Save makes it anew.")
			}
		}
		return
	}
	f.failed.Set("")
	if d != nil && (d.Modified() || d.Base == file.SHA256) {
		d.gone = false
		f.keep()
		return
	}
	delete(f.files.open, f.at.key())
	f.code.ReadOnly = file.Binary() || file.Truncated
	if !f.code.ReadOnly {
		f.file = panes.ThreadFile{} // to have a text of its own
	}
	f.show(file, f.loaded.Peek())
	if !f.code.ReadOnly {
		f.files.open[f.at.key()] = &editedFile{OpenFile: drive.OpenFile{Buffer: f.code.Buffer, Base: file.SHA256}, at: f.at, from: f.from, crew: f.crew}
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
			st.PushToast(state.ToastError, failed, openFileErr(err))
		default:
			done(res)
		}
		u.changed()
	})
}

// save writes the text of d to where the file is. If that isn't the version it
// began from, it asks. saved runs after it, also if a copy has the text.
func (u *filesUI) save(st *state.AppState, d *editedFile, saved func()) {
	host, root := d.from[0], d.from[1]
	key, name := d.at.key(), d.at.path
	sent, text := d.Sending()
	over := func(sha string) func(context.Context) panes.WrittenFile {
		hub := st.PinHub()
		return func(ctx context.Context) panes.WrittenFile {
			return panes.WriteFile(ctx, hub, protocol.FSWriteParams{HostID: host, RootPath: root, RelPath: name, Content: text, ExpectedSHA: sha})
		}
	}
	written := func(made panes.WrittenFile) {
		d.Saved(sent)
		d.Base, d.gone = made.SHA256, false
		st.PushToast(state.ToastSuccess, "Saved", path.Base(name))
		saved()
	}
	keepBoth := func() {
		var names []string
		for n := 2; n < 12; n++ {
			names = append(names, drive.CopyName(name, n))
		}
		u.write(st, key, "Save failed", panes.CreateFile(st, d.at.thread, host, root, text, names...), func(made panes.WrittenFile) {
			where := made.Path
			if d.crew != "" {
				where += ", in the crew's worktree"
			}
			st.PushToast(state.ToastSuccess, "Saved", "Your text is in "+where)
			// What was typed since is in no file yet, so it stays.
			if _, now := d.Sending(); u.open[key] == d && now == text {
				delete(u.open, key)
				saved()
			}
		}, func() {
			st.PushToast(state.ToastError, "Save failed", "There are files of all the names that were tried.")
		})
	}
	var ask func()
	ask = func() {
		drive.AskConflict(st, name, func() { u.write(st, key, "Save failed", over(""), written, ask) }, keepBoth)
	}
	switch {
	case d.gone:
		u.write(st, key, "Save failed", panes.CreateFile(st, d.at.thread, host, root, text, name), written, ask)
	case d.Base == "":
		ask() // It can't be told whether the file has changed.
	default:
		u.write(st, key, "Save failed", over(d.Base), written, ask)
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
						u.save(st, d, func() {
							f.failed.Set("")        // what was wrong with the file before
							if u.open[key] == nil { // the text is in a copy
								readAgain()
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
