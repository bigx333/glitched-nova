package mobile

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const filesPage = "files"

func init() {
	registerPage(phonePage{Key: filesPage, Title: "Files", InThread: true, Render: renderFilesPage, ItemTitle: func(_ *state.AppState, id string) string {
		if at := parseFileAt(id); at.path != "" {
			return path.Base(at.path)
		}
		return "Files"
	}})
}

// fileAt is a folder or file of a thread: an item of the Files page. The path
// "" is the folder with all of them.
type fileAt struct {
	thread string
	path   string
	file   bool
	line   int       // to show in a file, from 1, or 0
	from   [2]string // the host and folder of unsaved text; others are looked for

	attachment string // the ID of a file sent with a message, whose name path is
}

func (a fileAt) id() string {
	kind := "dir"
	if a.attachment != "" {
		kind = sentFile + a.attachment
	} else if a.file {
		kind = strconv.Itoa(a.line)
	}
	id := a.thread + ":" + kind + ":" + a.path
	if a.from[1] != "" {
		id += "\x00" + a.from[0] + "\x00" + a.from[1]
	}
	return id
}

const sentFile = "sent-"

func parseFileAt(id string) fileAt {
	thread, rest, _ := strings.Cut(id, ":")
	kind, p, _ := strings.Cut(rest, ":")
	if sent, ok := strings.CutPrefix(kind, sentFile); ok {
		return fileAt{thread: thread, path: p, file: true, attachment: sent}
	}
	p, place, _ := strings.Cut(p, "\x00")
	host, root, _ := strings.Cut(place, "\x00")
	line, err := strconv.Atoi(kind)
	return fileAt{thread: thread, path: p, file: err == nil, line: line, from: [2]string{host, root}}
}

// openFiles shows the files of a thread.
func (s *Shell) openFiles(threadID string) { s.openPage(filesPage, fileAt{thread: threadID}.id()) }

// openFile shows a file of a thread, at a line if that isn't 0.
func (s *Shell) openFile(threadID, p string, line int) {
	s.openPage(filesPage, fileAt{thread: threadID, path: path.Clean(p), file: true, line: line}.id())
}

// openAttachment shows a file sent with a message of a thread.
func (s *Shell) openAttachment(threadID string, a protocol.Attachment) {
	s.openPage(filesPage, fileAt{thread: threadID, path: a.Filename, file: true, attachment: a.ID}.id())
}

// filesThread is the thread that a file named on the screen belongs to, or "".
func (s *Shell) filesThread(st *state.AppState) string {
	if id := s.currentChatThreadID(st); id != "" {
		return id
	}
	return s.shownFile().thread
}

// shownFile is the item of the Files page on the screen, if any.
func (s *Shell) shownFile() fileAt {
	if s.ActiveTab != TabMore || s.ActiveThreadID != "" || s.ComposingNew || s.Page.Key != filesPage {
		return fileAt{}
	}
	return parseFileAt(s.Page.ID)
}

// openFileLink opens the file that a link names, and reports whether it names
// one of a thread.
func (s *Shell) openFileLink(st *state.AppState, dest string) bool {
	p, line, ok := state.ParseFileTarget(dest)
	at := s.shownFile()
	if !ok && at.file && !state.IsWebLink(dest) {
		p, line, ok = state.ParseFileTarget("./" + dest) // LICENSE, or shot.png
	}
	thread := s.filesThread(st)
	if !ok || thread == "" {
		return false
	}
	if at.file && !path.IsAbs(p) {
		p = path.Join(path.Dir(at.path), p) // as Markdown files link to each other
	}
	mygo.Haptics.Selection()
	panes.OpenFileFromChat(st, thread, p, line)
	return true
}

const fileRowsFirst = 200 // of a folder, and more with each tap

// openFile is what the Files page holds of an item while it is on the screen
// or on the way back to it.
type openFile struct {
	at      fileAt
	loading *ui.Signal[bool]
	loaded  *ui.Signal[bool]
	failed  *ui.Signal[string]
	rev     *ui.Signal[int] // counts what was read
	reads   int
	from    [2]string // the host and folder it is read from
	placed  bool      // a file was found there, and is looked for nowhere else
	crew    string    // the title of the crew thread that has that folder

	entries []protocol.FileEntry
	rows    *ui.Signal[int]
	filter  *ui.Signal[string]
	found   *ui.Signal[foundFiles]
	finds   int

	file  panes.ThreadFile
	code  *editor.State
	table *panes.Table
	large bool             // too large for a table
	raw   *ui.Signal[bool] // shows the text of a file that has a view of its own
	edit  *fileEdit        // of a file that can be edited
	files *filesUI         // nil for a file that isn't a thread's
}

type foundFiles struct {
	query, failed string
	files         []string
}

func newOpenFile(at fileAt) *openFile {
	return &openFile{
		at: at, from: at.from, placed: at.from[1] != "",
		loading: ui.NewSignal(false), loaded: ui.NewSignal(false), failed: ui.NewSignal(""), rev: ui.NewSignal(0),
		rows: ui.NewSignal(fileRowsFirst), filter: ui.NewSignal(""),
		found: ui.NewSignalFunc(foundFiles{}, func(a, b foundFiles) bool {
			return a.query == b.query && a.failed == b.failed && slices.Equal(a.files, b.files)
		}),
		code: &editor.State{Buffer: editor.NewBuffer(""), ReadOnly: true, SoftWrap: true, LineNumbers: editor.LineNumbersOn, GutterDigits: 1},
		raw:  ui.NewSignal(at.line > 0),
	}
}

// openFileAt returns the item id, and forgets those that back doesn't lead to.
func (s *Shell) openFileAt(st *state.AppState, id string) *openFile {
	s.followPlace(st)
	kept := map[string]*openFile{}
	for _, v := range append(slices.Clone(s.trail), visited{place: s.at}) {
		if f := s.openedFiles[v.page.ID]; f != nil && v.page.Key == filesPage {
			kept[v.page.ID] = f
		}
	}
	if kept[id] == nil {
		at, files := parseFileAt(id), perHub(s, newFilesUI)
		// A folder that the page names counts only for unsaved text of this thread.
		if d := files.open[slot(at.from, at.path)]; !at.file || d == nil || !d.Modified() || d.at.thread != at.thread {
			at.from = [2]string{}
		}
		kept[id] = newOpenFile(at)
		kept[id].files = files
	}
	s.openedFiles = kept
	perHub(s, newFilesUI).forget(kept)
	return kept[id]
}

// place is where the item is read from: the files of its thread, wherever they are
// now, or where a file was found. The hub has what was sent with a message, so
// that has no place.
func (f *openFile) place(st *state.AppState) (host, root string) {
	if f.at.attachment != "" {
		return "", ""
	}
	if f.placed {
		return f.from[0], f.from[1]
	}
	return panes.ThreadFolder(st, f.at.thread)
}

// leftBehind reports whether a file of the thread is still open where the thread
// has moved away from.
func (f *openFile) leftBehind(st *state.AppState) bool {
	_, _ = st.Track(state.DomainThreads, state.DomainData), f.rev.Get()
	host, root := panes.ThreadFolder(st, f.at.thread)
	return f.placed && f.crew == "" && root != "" && f.from != [2]string{host, root}
}

// follow reads the item from its place. What came, or still comes, from another
// one doesn't count.
func (f *openFile) follow(st *state.AppState) {
	d := f.hold()
	host, root := f.place(st)
	if from := [2]string{host, root}; f.from != from {
		f.from = from
		f.loaded.Set(false)
		f.failed.Set("")
		f.finds++
		f.found.Set(foundFiles{})
	}
	if d != nil && d.Modified() {
		f.keep()
	}
	f.read(st)
	f.search(st, strings.TrimSpace(f.filter.Peek()))
}

func (f *openFile) read(st *state.AppState) {
	f.reads++ // what was asked before doesn't count any more, also if nothing is asked now
	host, root := f.place(st)
	if f.at.attachment == "" && (root == "" || st.MachineAsleep(host)) {
		f.loading.Set(false)
		return
	}
	this, epoch := f.reads, st.HubEpoch()
	f.loading.Set(true)
	var entries []protocol.FileEntry
	var file panes.ThreadFile
	work := func(ctx context.Context) (err error) { return nil }
	timeout := 30 * time.Second
	if f.at.attachment != "" {
		timeout = 2 * time.Minute // as it can have 16 MB
		read := panes.ReadAttachment(st, f.at.thread, f.at.attachment, f.at.path)
		work = func(ctx context.Context) (err error) { file, err = read(ctx); return err }
	} else if f.at.file {
		read := panes.ReadFile(st, f.at.thread, f.at.path)
		if f.placed {
			read = panes.ReadFileIn(st, host, root, f.at.path)
		}
		work = func(ctx context.Context) (err error) { file, err = read(ctx); return err }
	} else {
		list := panes.ListFolder(st, f.at.thread, f.at.path)
		work = func(ctx context.Context) (err error) { entries, err = list(ctx); return err }
	}
	runBackendWithTimeout(st, timeout, work, func(err error) {
		if this != f.reads || epoch != st.HubEpoch() {
			return
		}
		f.loading.Set(false)
		if f.at.attachment != "" {
			f.tookSent(file, err)
			return
		}
		if f.at.file {
			if err == nil && !f.placed {
				f.from, f.crew, f.placed = [2]string{host, file.Root}, file.FromCrew, true
			}
			file.FromCrew = f.crew
			f.took(file, err)
			return
		}
		if err != nil {
			f.failed.Set(panes.FileErrText(err))
			return
		}
		f.failed.Set("")
		slices.SortFunc(entries, panes.CompareEntries)
		f.entries = entries
		f.loaded.Set(true)
		f.rev.Set(f.rev.Peek() + 1)
	})
}

// tookSent takes over a file sent with a message, which can only be read.
func (f *openFile) tookSent(file panes.ThreadFile, err error) {
	if err != nil {
		f.failed.Set(panes.FileErrText(err))
		return
	}
	f.failed.Set("")
	f.show(file, f.loaded.Peek())
	f.loaded.Set(true)
	f.rev.Set(f.rev.Peek() + 1)
}

// show takes over a file that was read. If it was read before, the text stays
// where it was scrolled to.
func (f *openFile) show(file panes.ThreadFile, again bool) {
	if again && file.SHA256 != "" && file.SHA256 == f.file.SHA256 {
		return
	}
	f.file = file
	if file.Binary() {
		return
	}
	y := f.code.ScrollY()
	f.code.Buffer = fileBuffer(f.at.path, file.Content)
	f.code.Refresh()
	switch {
	case again:
		f.code.SetScrollY(y)
	case f.at.line > 0:
		f.code.GoTo(editor.Pos{Line: f.at.line - 1})
	}
	f.table, f.large = nil, false
	if panes.IsTableFile(f.at.path) {
		f.table, f.large = panes.ReadTable(f.at.path, file.Content)
	}
}

// fileBuffer is a buffer with the text of a file, coloured by its language.
func fileBuffer(name, text string) *editor.Buffer {
	buf := editor.NewBuffer(text)
	if lang := editor.LanguageForText(name, text); lang != nil {
		buf.SetLanguage(lang)
	}
	return buf
}

func machineWakeAction(st *state.AppState, hostID string) func() {
	label := st.SandboxStatus(hostID).WakeLabel()
	if label == "" {
		return nil
	}
	return func() {
		Button("mobile-machine-wake", ButtonSpec{Variant: ButtonSecondary, Label: label}).OnClick(func() { st.WakeMachine(hostID) })
	}
}

func renderFilesPage(st *state.AppState, s *Shell, id string) {
	f := ui.Untrack(func() *openFile { return s.openFileAt(st, id) })
	scroll := s.screenScroll(st)
	at := f.at

	// It is read as it opens, as its folder or machine changes, and as events
	// come again after a break.
	type source struct {
		host, root string
		asleep     bool
		events     uint64
	}
	where := func() source {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		host, root := f.place(st)
		return source{host, root, st.MachineAsleep(host), st.EventStreamSeq}
	}
	if at.file && at.attachment == "" {
		f.edit = f.editParts(st, s)
	}
	ui.Watch(where, func(_, _ source) { f.follow(st) })

	type shown struct{ what, icon, title, detail string }
	body := ui.NewMemo(func() shown {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		if d := f.files.open[f.slot()]; f.placed && f.loaded.Get() && d != nil && d.Modified() {
			return shown{what: "loaded"} // wherever its thread and machine are
		}
		if _, ok := st.KnownThread(at.thread); !ok {
			return shown{"empty", "folder", "This thread is gone", "It was deleted, or belongs to another hub."}
		}
		host, root := f.place(st)
		if root == "" && at.attachment == "" {
			return shown{"empty", "folder", "No files", "This thread has no project folder."}
		}
		if f.loaded.Get() {
			return shown{what: "loaded"}
		}
		name := "the files"
		if at.path != "" {
			name = path.Base(at.path)
		}
		if bs := st.SandboxStatus(host); bs.DeferReads && at.attachment == "" {
			icon, title, detail := panes.AsleepText(bs, name)
			return shown{"waiting", icon, title, detail}
		}
		if why := f.failed.Get(); why != "" && !f.loading.Get() {
			return shown{"failed", "exclamationmark.triangle", "Could not load " + name, why}
		}
		return shown{what: "loading"}
	})
	ui.DynamicOn(body.Get, func(b shown) {
		switch {
		case b.what == "loading":
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				theme.Spinner(24, style.Palette.Accent)
			})
		case b.what != "loaded":
			var again func()
			if b.what == "waiting" {
				host, _ := f.place(st)
				again = machineWakeAction(st, host)
			} else if b.what == "failed" {
				again = func() {
					Button("mobile-files-retry", ButtonSpec{Variant: ButtonTonal, Label: "Retry", Icon: "arrow.clockwise"}).OnClick(func() { f.read(st) })
				}
			}
			ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				EmptyState(theme.EmptyStateSpec{Icon: b.icon, Title: b.title, Body: b.detail, Action: again})
				ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, ScreenMargin, ScreenMargin), style.Gap(12)).Children(func() {
					ui.DynamicOn(f.files.rev.Get, func(int) { renderUnsaved(s, f) })
				})
			})
		case at.file:
			renderFileView(st, s, f, scroll)
		default:
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				renderFolder(st, s, f, scroll)
				f.newFile(st, s)
			})
		}
	})
}

// fileProblem says why what is shown could not be read again.
func fileProblem(st *state.AppState, f *openFile) {
	ui.DynamicOn(func() string {
		if issuesOffline(st) {
			return "Not connected to the hub. This may be out of date."
		}
		return f.failed.Get()
	}, func(why string) {
		if why != "" {
			Notice(theme.ToneWarning, why)
		}
	})
}

// filePlace names the folder that the page is about, from the project's.
func filePlace(f *openFile) {
	ui.DynamicOn(func() int { return f.rev.Get() }, func(int) {
		where := f.at.path
		if f.edit != nil && f.edit.place != "" {
			where = f.edit.place
		} else if f.at.attachment != "" {
			where = "Sent in this chat"
		} else if !path.IsAbs(where) {
			where = path.Join(filepath.Base(f.from[1]), where)
		}
		Label(Meta, where, style.Color{}).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
	})
}

func renderFolder(st *state.AppState, s *Shell, f *openFile, scroll *ui.ScrollState) {
	query := func() string { return strings.TrimSpace(f.filter.Get()) }
	pulled := ui.NewSignal(false)
	ui.Watch(f.loading.Get, func(on, _ bool) {
		if !on {
			pulled.Set(false)
		}
	})
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		if f.at.path == "" {
			ui.Row().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 4, ScreenMargin), style.NoShrink(true)).Children(func() {
				Field("mobile-files-filter", f.filter, FieldSpec{
					Leading: func() {
						theme.Icon("magnifyingglass", IconRow, style.Palette.TextMuted).Style(style.NoShrink(true))
					},
					Trailing: func() {
						ui.Show(func() bool { return query() != "" }, func() {
							Button("mobile-files-filter-clear", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Clear", AccessLabel: "Clear filter"}).
								OnClick(func() { f.filter.Set("") })
						}, func() { ui.Box().Style(style.Width(10)) })
					},
				}).Placeholder("Filter files…").ReturnKey(ui.ReturnSearch).Label("Filter files")
			})
			ui.Watch(query, func(q, before string) {
				if q != before {
					scroll.ScrollTo(0, 0)
				}
				f.search(st, q)
			})
		}
		ui.ScrollView().Key("mobile-files-scroll").TrackScroll(scroll).
			PullToRefresh(pulled, func() {
				pulled.Set(true)
				f.read(st)
				pulled.Set(f.loading.Peek())
			}).
			Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, ScreenMargin+FloatingButtonSize+16, ScreenMargin), style.Gap(12)).Children(func() {
					fileProblem(st, f)
					ui.DynamicOn(func() bool { return query() != "" }, func(searching bool) {
						if searching {
							ui.Dynamic(func() { renderFoundFiles(st, f, query()) })
							return
						}
						if f.at.path == "" {
							ui.DynamicOn(f.files.rev.Get, func(int) { renderUnsaved(s, f) })
						}
						ui.Row().Style(style.Width(style.Fill), style.Padding(0, 4)).Children(func() { filePlace(f) })
						ui.Dynamic(func() {
							_, _ = f.rev.Get(), f.files.rev.Get()
							renderEntries(st, s, f, f.rows.Get())
						})
					})
				})
			})
	})
}

func renderEntries(st *state.AppState, s *Shell, f *openFile, most int) {
	if len(f.entries) == 0 {
		EmptyState(theme.EmptyStateSpec{Icon: "folder", Title: "This folder is empty"})
		return
	}
	Group(func() {
		for _, e := range f.entries[:min(most, len(f.entries))] {
			value := e.GitStatus
			if d := f.files.open[slot(f.from, e.Path)]; d != nil && d.Modified() {
				value = "Not saved"
			}
			GroupRow("file-"+e.Path, GroupRowSpec{
				Leading: func() { IconTile(panes.FileIcon(e.Path, e.IsDir), nil) },
				Title:   e.Name, Value: value, Chevron: e.IsDir,
			}).OnClick(func() {
				mygo.Haptics.Selection()
				if e.IsDir {
					s.openPage(filesPage, fileAt{thread: f.at.thread, path: e.Path}.id())
					return
				}
				panes.OpenFileFromChat(st, f.at.thread, e.Path, 0)
			})
		}
	})
	if left := len(f.entries) - most; left > 0 {
		Button("mobile-files-more", ButtonSpec{Variant: ButtonGhost, Label: fmt.Sprintf("Show %d more", min(left, fileRowsFirst))}).
			OnClick(func() { f.rows.Set(most + fileRowsFirst) })
	}
}

func (f *openFile) search(st *state.AppState, query string) {
	host, _ := panes.ThreadFolder(st, f.at.thread)
	if query == "" || f.found.Peek().query == query && f.found.Peek().failed == "" {
		return
	}
	if bs := st.SandboxStatus(host); bs.DeferReads {
		_, title, _ := panes.AsleepText(bs, "")
		f.found.Set(foundFiles{query: query, failed: title + "."})
		return
	}
	f.finds++
	this := f.finds
	find, epoch := panes.SearchFiles(st, f.at.thread, query), st.HubEpoch()
	var files []string
	runBackendWithTimeout(st, 20*time.Second, func(ctx context.Context) (err error) {
		files, err = find(ctx)
		return err
	}, func(err error) {
		if this != f.finds || strings.TrimSpace(f.filter.Peek()) != query || epoch != st.HubEpoch() {
			return
		}
		found := foundFiles{query: query, files: files}
		if err != nil {
			found.failed = panes.FileErrText(err)
		}
		f.found.Set(found)
	})
}

func renderFoundFiles(st *state.AppState, f *openFile, query string) {
	found := f.found.Get()
	switch {
	case found.query != query:
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(24)).Children(func() {
			theme.Spinner(24, style.Palette.Accent)
		})
	case found.failed != "":
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Could not search", Body: found.failed, Action: func() {
			Button("mobile-files-search-retry", ButtonSpec{Variant: ButtonTonal, Label: "Retry", Icon: "arrow.clockwise"}).OnClick(func() { f.search(st, query) })
		}})
	case len(found.files) == 0:
		EmptyState(theme.EmptyStateSpec{Icon: "magnifyingglass", Title: "No matching files", Body: "No workspace files match “" + query + "”."})
	default:
		Group(func() {
			for _, p := range found.files {
				dir := path.Dir(p)
				if dir == "." {
					dir = ""
				}
				GroupRow("found-"+p, GroupRowSpec{Leading: func() { IconTile(panes.FileIcon(p, false), nil) }, Title: path.Base(p), Subtitle: dir}).OnClick(func() {
					mygo.Haptics.Selection()
					panes.OpenFileFromChat(st, f.at.thread, p, 0)
				})
			}
		})
	}
}

// renderFileView shows a file: its text with line numbers, a Markdown or
// Mermaid file as it reads, or a table.
func renderFileView(st *state.AppState, s *Shell, f *openFile, scroll *ui.ScrollState) {
	s.ensureMarkdownLinks(st)
	s.bindMarkdownTheme(st)
	isMermaid := panes.IsMermaidFile(f.at.path)
	views := []Segment{{Label: "Code"}, {Label: "Preview"}}
	if !f.code.ReadOnly {
		views[0].Label = "Edit"
	}
	if panes.IsTableFile(f.at.path) {
		views = []Segment{{Label: "Raw"}, {Label: "Table"}}
	} else if !isMermaid && !panes.IsMarkdownFile(f.at.path) {
		views = nil
	}
	ui.Watch(func() float32 {
		_ = st.Track(state.DomainTheme)
		return st.Preferences.CodeFontSize
	}, func(size, _ float32) {
		if size <= 0 {
			size = 13
		}
		f.code.Font = editor.Font{Family: "monospace", Size: size}
		f.code.Refresh()
	})

	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(4), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Padding(0, 0, 0, 4)).Children(func() {
				filePlace(f)
				ui.DynamicOn(f.loading.Get, func(on bool) {
					Button("mobile-file-reload", ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "arrow.clockwise", AccessLabel: "Reload file", Loading: on, Disabled: on}).
						OnClick(func() {
							if f.edit != nil {
								f.edit.read()
							} else {
								f.read(st)
							}
						})
				})
				if f.edit != nil {
					f.edit.tools()
				}
			})
			fileProblem(st, f)
			ui.DynamicOn(func() bool { return f.leftBehind(st) }, func(left bool) {
				if left {
					Notice(theme.ToneWarning, panes.LeftBehindText)
				}
			})
			ui.DynamicOn(func() [3]string {
				_ = f.rev.Get()
				cut := ""
				if f.file.Truncated && !f.file.Binary() {
					cut = "This file is too long to show whole. This is its beginning, and it can't be edited here."
				}
				return [3]string{cut, f.file.FromCrew, fmt.Sprint(f.large)}
			}, func(n [3]string) {
				if f.large {
					Notice(theme.ToneWarning, "This file is too large to show as a table here.")
				}
				if n[0] != "" {
					Notice(theme.ToneWarning, n[0])
				}
				if n[1] != "" {
					Label(Meta, "From crew worktree: "+n[1], style.Color{}).Style(style.Padding(0, 4))
				}
			})
			ui.DynamicOn(func() [2]bool { _ = f.rev.Get(); return [2]bool{f.file.Binary() || f.large, f.raw.Get()} }, func(v [2]bool) {
				choose := func() {
					if one, raw := v[0], v[1]; views != nil && !one {
						on := 1
						if raw {
							on = 0
						}
						Segmented("mobile-file-view", on, views, func(i int) {
							if i != 0 {
								f.tabulate()
							}
							f.raw.Set(i == 0)
						})
					}
				}
				if f.edit == nil {
					choose()
					return
				}
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(choose)
					f.edit.buttons()
				})
			})
		})
		type view struct {
			kind string
			rev  int
		}
		ui.DynamicOn(func() view {
			rev := f.rev.Get()
			switch {
			case f.file.Binary():
				return view{"binary", rev}
			case views == nil || f.raw.Get():
				return view{kind: "code"}
			case panes.IsTableFile(f.at.path):
				if f.table == nil {
					return view{kind: "code"}
				}
				return view{"table", rev}
			}
			return view{kind: "preview"}
		}, func(v view) {
			fill := style.Of(style.Grow(1), style.Basis(0), style.Width(style.Fill))
			switch v.kind {
			case "binary":
				title := "Binary or media file"
				if f.file.Truncated {
					title = "Too large to preview"
				}
				meta := fmt.Sprintf("%d bytes", f.file.Size)
				if f.file.MimeType != "" {
					meta = f.file.MimeType + " · " + meta
				}
				EmptyState(theme.EmptyStateSpec{Icon: "doc", Title: title, Body: meta})
			case "table":
				f.table.View("mobile-file-table").Style(fill)
			case "preview":
				ui.ScrollView().Key("mobile-file-preview").TrackScroll(scroll).Style(fill).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 36, ScreenMargin)).Children(func() {
						s.markdownView(func(o *markdown.Options) {
							markdown.View(func() string {
								text := f.shownText()
								if isMermaid && strings.TrimSpace(text) != "" {
									return mermaid.WrapFence(text)
								}
								return text
							}, o).Style(style.Width(style.Fill))
						})
					})
				})
			default:
				editor.View(f.code).Key("mobile-file-code").Style(fill)
			}
		})
	})
}
