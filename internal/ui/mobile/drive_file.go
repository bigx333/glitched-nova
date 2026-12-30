package mobile

import (
	"cmp"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/drive"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// fileEdit is what a file that can be edited adds to the view of one.
type fileEdit struct {
	place          string
	read           func()
	tools, buttons func() // beside where it is, and beside its views
}

// fileAt returns the file at, as the Files page's viewer shows it.
func (ds *driveUI) fileAt(at driveAt) *openFile {
	key := drive.ReadKey(at.volume, at.file)
	f := ds.files[key]
	if f == nil {
		f = newOpenFile(fileAt{path: at.file, file: true})
		f.code.Placeholder = "Empty file"
		ds.files[key] = f
	}
	return f
}

// take has the viewer show what is known of the file: the unsaved text, or else
// what the hub has.
func (ds *driveUI) take(st *state.AppState, f *openFile, at driveAt) {
	key := drive.ReadKey(at.volume, at.file)
	why, shown := ds.Problem(at.volume, at.file), ""
	if ds.Modified(at.volume, at.file) != nil && ds.Gone(at.volume, at.file) {
		shown = "This file isn't in the volume any more. Save makes it anew."
	}
	f.loading.Set(ds.Loading(st, key))
	f.failed.Set(cmp.Or(why, shown))
	if of := ds.Open[key]; of != nil && (why == "" || of.Modified()) {
		if f.code.Buffer != of.Buffer {
			f.code.Buffer = of.Buffer
			f.code.Refresh()
		}
		f.loaded.Set(true)
	} else if why == "" && ds.ReadFetched[key] {
		text := ds.Contents[at.volume][at.file]
		// After Keep Both the copy has the buffer.
		if !f.loaded.Peek() || ds.Holds(f.code.Buffer) || f.code.Buffer.String() != text {
			f.file = panes.ThreadFile{}
			f.show(panes.ThreadFile{FileContent: protocol.FileContent{Kind: "text", Content: text, Size: int64(len(text))}}, f.loaded.Peek())
		}
		ds.Open[key] = &drive.OpenFile{Buffer: f.code.Buffer, Base: ds.Digests[key]}
		f.loaded.Set(true)
	} else if why != "" {
		f.loaded.Set(false)
	}
	f.code.ReadOnly = ds.Open[key] == nil // what is typed would be kept nowhere
	f.rev.Set(f.rev.Peek() + 1)
}

func renderDriveFile(st *state.AppState, s *Shell, ds *driveUI, at driveAt) {
	f := ds.fileAt(at)
	key := drive.ReadKey(at.volume, at.file)
	scroll := s.screenScroll(st)
	ui.Watch(func() string { return at.file }, func(p, _ string) { ds.SelectedPath.Set(p) })
	ui.OnCleanup(func() {
		if ds.SelectedPath.Peek() == at.file {
			ds.SelectedPath.Set("")
		}
	})
	ds.Follow(st, func() string { return at.volume })
	read := func(again bool) {
		ds.FetchFile(st, at.volume, at.file, again)
		f.loading.Set(ds.Loading(st, key))
	}
	ui.Watch(func() [3]int { return [3]int{ds.ReadRev.Get(), ds.SaveRev.Get(), ds.TreeRev.Get()} }, func(_, _ [3]int) {
		ds.take(st, f, at)
		read(false)
	})
	edited := func() bool {
		_, _ = f.rev.Get(), f.code.Version()
		return ds.Modified(at.volume, at.file) != nil
	}
	busy := ds.Changing(at.volume, at.file)
	shown := func() bool { return s.Page == PageRef{drivePage, at.id()} }

	f.edit = &fileEdit{
		place: path.Join(nonEmpty(volumeName(st, at.volume), "Volume"), path.Dir(at.file)),
		read:  func() { read(true) },
		tools: func() {
			ui.Dynamic(func() {
				Button("mobile-drive-delete", ButtonSpec{Variant: ButtonGhost, Tone: theme.ToneDanger, Compact: true, Icon: "trash", AccessLabel: "Delete file", Disabled: busy()}).OnClick(func() {
					mygo.Haptics.Light()
					ds.AskDelete(st, at.volume, at.file, true, func() {
						if shown() {
							s.goBack(st)
						}
					})
				})
			})
		},
		buttons: func() {
			saveButtons(st, "mobile-drive", edited, busy, func() bool { return ds.Problem(at.volume, at.file) == "" }, func() {
				delete(ds.Open, key)
				ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
			}, func() {
				ds.Save(st, at.volume, at.file, func(mine string) {
					if shown() {
						s.openPage(drivePage, driveAt{volume: at.volume, file: mine}.id())
					}
				})
			})
		},
	}
	ui.DynamicOn(func() [2]string {
		_ = st.Track(state.DomainConnection)
		switch why := f.failed.Get(); {
		case f.loaded.Get():
			return [2]string{"file"}
		case issuesOffline(st):
			return [2]string{"offline"}
		default:
			return [2]string{"", why}
		}
	}, func(is [2]string) {
		switch {
		case is[0] == "file":
			renderFileView(st, s, f, scroll)
		case is[0] == "offline":
			EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The file appears once the app reaches the hub again."})
		case is[1] == "":
			phoneLoading("Reading " + path.Base(at.file) + "…")
		default:
			EmptyState(theme.EmptyStateSpec{Icon: "doc.text", Title: "This file can't be shown here", Body: is[1], Action: func() {
				Button("mobile-drive-read-again", ButtonSpec{Variant: ButtonSecondary, Icon: "arrow.clockwise", Label: "Try again"}).OnClick(func() { read(true) })
			}})
		}
	})
}

func volumeName(st *state.AppState, id string) string {
	v, _ := drive.VolumeByID(st, id)
	return v.Name
}

// saveButtons are Save, and Discard while there is something to discard.
func saveButtons(st *state.AppState, key string, edited, busy, can func() bool, discard, save func()) {
	ui.Dynamic(func() {
		on, changing := edited(), busy()
		if on {
			Button(key+"-discard", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Discard", Disabled: changing}).OnClick(func() {
				st.Confirm("Discard your changes?", "What you wrote in this file since it was saved is lost.", "Discard", discard)
			})
		}
		Button(key+"-save", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Save", Loading: changing, Disabled: changing || !on || !can()}).OnClick(func() {
			mygo.Haptics.Light()
			save()
		})
	})
}

// newFileSheet asks for the name of a new file, or for one of the phone's.
func newFileSheet(st *state.AppState, s *Shell, ds *driveUI, at driveAt) {
	open := func(name string) {
		if ds.fileSheet.Peek() {
			ds.fileSheet.Set(false)
			ds.fileAt(driveAt{volume: at.volume, file: name}).raw.Set(true)
			s.openPage(drivePage, driveAt{volume: at.volume, file: name}.id())
		}
	}
	nameSheet(s, "mobile-drive", ds.fileSheet, ds.newPath, func(name string) bool { return ds.Changing(at.volume, name)() }, func(name string) {
		ds.Add(st, at.volume, name, "", open)
	}, func() {
		Button("mobile-drive-upload", ButtonSpec{Variant: ButtonTonal, Icon: "square.and.arrow.down", Label: "Upload a text file"}).Style(style.Width(style.Fill)).OnClick(func() {
			mygo.Haptics.Light()
			s.uploadToDrive(st, ds, at.volume, open)
		})
	})
}

// nameSheet asks for the name of a new file. more is below the name.
func nameSheet(s *Shell, key string, open *ui.Signal[bool], typed *ui.Signal[string], busy func(name string) bool, create func(name string), more func()) {
	ui.OnCleanup(func() { open.Set(false) })
	Sheet(s, open, SheetSpec{Detents: []float32{0.6}, Label: "New file"}, func() {
		// The button is up here, so that the keyboard doesn't cover it.
		ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			Label(SheetTitle, "New file", style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
			ui.Dynamic(func() {
				name := drive.CleanPath(typed.Get())
				busy := busy(name)
				Button(key+"-add", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Create", AccessLabel: "Create file", Loading: busy, Disabled: busy || name == ""}).OnClick(func() {
					mygo.Haptics.Light()
					create(name)
				})
			})
		})
		sheetInset().Style(style.Gap(16)).Children(func() {
			Field(key+"-path", typed, FieldSpec{Label: "Name, with its folder"})
			more()
		})
	})
}

// uploadToDrive puts files of the phone in the volume, unless the phone went to
// another hub while they were picked. The first one opens.
func (s *Shell) uploadToDrive(st *state.AppState, ds *driveUI, volume string, open func(name string)) {
	epoch := st.HubEpoch()
	pick := func() {
		paths, err := s.pickFiles(false)
		raw := make([][]byte, len(paths))
		for i := 0; i < len(paths) && err == nil; i++ {
			raw[i], err = readSmall(paths[i])
		}
		removeCopies(paths...)
		st.Dispatch(func() {
			switch {
			case err != nil:
				st.PushToast(state.ToastError, "Upload failed", err.Error())
			case len(paths) == 0:
			case epoch != st.HubEpoch():
				st.PushToast(state.ToastError, "Upload failed", "You changed to another hub meanwhile.")
			default:
				for i, p := range paths {
					ds.Upload(st, volume, filepath.Base(p), raw[i], open)
				}
			}
		})
	}
	if st.Window() == nil {
		pick()
		return
	}
	go pick()
}

// readSmall reads a file that isn't too large to be a text for Drive.
func readSmall(name string) ([]byte, error) {
	if info, err := os.Stat(name); err != nil {
		return nil, err
	} else if info.Size() > 8<<20 {
		return nil, fmt.Errorf("%s is larger than 8 MB", filepath.Base(name))
	}
	return os.ReadFile(name)
}

// shownText is the text of the file as it is now, with what was typed.
func (f *openFile) shownText() string {
	_ = f.rev.Get()
	if f.edit == nil {
		return f.file.Content
	}
	_ = f.code.Version()
	return f.code.Buffer.String()
}

// tabulate makes the table from what was typed.
func (f *openFile) tabulate() {
	if f.edit != nil && panes.IsTableFile(f.at.path) {
		f.table, f.large = panes.ReadTable(f.at.path, f.code.Buffer.String())
		f.rev.Set(f.rev.Peek() + 1)
	}
}
