package panes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/toolview"
	"glitched-nova/internal/ui/theme"
)

// This file has what the Files page of the phone shares with the desktop's
// panes.

// ThreadFolder returns the folder with the files of a thread and the host that
// has it. The folder is "" for a thread without one.
func ThreadFolder(st *state.AppState, threadID string) (hostID, root string) {
	return resolveThreadHostID(st, threadID), workspaceRootForThread(st, threadID)
}

// Below returns the path of a file from the folder that it is in, as both are
// spelled. A ".." may lead elsewhere than it seems, so it is in none.
func Below(folder, file string) (string, bool) {
	if folder == "" || slices.Contains(strings.Split(file, "/"), "..") {
		return "", false
	}
	return strings.CutPrefix(path.Clean(file), strings.TrimSuffix(path.Clean(folder), "/")+"/")
}

// ShownPath is what to call a file that an agent changed: by its path from the
// thread's folder if it is there, or else as the agent did.
func ShownPath(st *state.AppState, threadID, file string) string {
	_, root := ThreadFolder(st, threadID)
	if inside, ok := Below(root, file); ok {
		return inside
	}
	return file
}

// ToolNames tells how to call the threads and files that tool calls of a thread
// are about.
func ToolNames(st *state.AppState, threadID string) toolview.Names {
	return toolview.Names{
		Thread: func(id string) string {
			if th, ok := st.FindThread(id); ok && th != nil {
				return th.Title
			}
			return ""
		},
		Path: func(file string) string { return ShownPath(st, threadID, file) },
	}
}

// ListFolder returns a function that reads what is in the folder dir of a
// thread's files, "" for all of them. Call it on the UI thread, and the
// function off it.
func ListFolder(st *state.AppState, threadID, dir string) func(context.Context) ([]protocol.FileEntry, error) {
	backend := st.PinHub()
	hostID, root := ThreadFolder(st, threadID)
	return func(ctx context.Context) ([]protocol.FileEntry, error) {
		return listFolder(ctx, backend, protocol.FSListParams{HostID: hostID, RootPath: root, RelPath: dir, Depth: 1})
	}
}

func listFolder(ctx context.Context, backend state.Backend, p protocol.FSListParams) ([]protocol.FileEntry, error) {
	var res protocol.FSListResult
	err := backend.Call(ctx, protocol.MethodFSList, p, &res)
	return res.Entries, err
}

// SearchFiles returns a function that finds files of a thread by their path. It
// is used as ListFolder is.
func SearchFiles(st *state.AppState, threadID, query string) func(context.Context) ([]string, error) {
	backend := st.PinHub()
	hostID, root := ThreadFolder(st, threadID)
	return func(ctx context.Context) ([]string, error) { return searchFiles(ctx, backend, hostID, root, query) }
}

func searchFiles(ctx context.Context, backend state.Backend, hostID, root, query string) ([]string, error) {
	var res protocol.SearchResult
	err := backend.Call(ctx, protocol.MethodSearchFiles, protocol.SearchFilesParams{HostID: hostID, RootPath: root, Query: query, Limit: 200}, &res)
	return res.Files, err
}

// ThreadFile is a file of a thread as the hub sent it.
type ThreadFile struct {
	protocol.FileContent
	FromCrew string // the title of the crew thread that has it, if this one doesn't
	Root     string // the folder it was found in
}

// Binary says that the file is no text.
func (f ThreadFile) Binary() bool { return isBinaryContent(f.FileContent) }

func isBinaryContent(fc protocol.FileContent) bool {
	return fc.Kind == "binary" || fc.Base64 != "" && fc.Content == ""
}

// ReadFile returns a function that reads a file of a thread, or of its crew if it
// has none of that name. It is used as ListFolder is.
func ReadFile(st *state.AppState, threadID, path string) func(context.Context) (ThreadFile, error) {
	hostID, root := ThreadFolder(st, threadID)
	return readFile(st, threadID, hostID, root, path)
}

// ReadFileIn is ReadFile for the file that is in the folder root, and no other one.
func ReadFileIn(st *state.AppState, hostID, root, path string) func(context.Context) (ThreadFile, error) {
	return readFile(st, "", hostID, root, path)
}

func readFile(st *state.AppState, threadID, hostID, root, path string) func(context.Context) (ThreadFile, error) {
	read := newPaneFileReader(st, threadID, state.PaneTab{Kind: state.PaneFile, Path: path}, hostID, root)
	return func(ctx context.Context) (ThreadFile, error) {
		res := read(ctx)
		return ThreadFile{FileContent: res.fc, FromCrew: res.fromCrew, Root: res.root}, res.err
	}
}

// ReadAttachment returns a function that reads a file sent with a message. It
// is used as ListFolder is.
func ReadAttachment(st *state.AppState, threadID, id, name string) func(context.Context) (ThreadFile, error) {
	hostID, root := ThreadFolder(st, threadID)
	read := newPaneFileReader(st, threadID, state.PaneTab{Kind: state.PaneAttachment, Title: name, ResourceID: id}, hostID, root)
	return func(ctx context.Context) (ThreadFile, error) {
		res := read(ctx)
		if errors.Is(res.err, protocol.ErrAttachmentUnavailable) {
			return ThreadFile{}, errors.New(attachmentGone)
		}
		return ThreadFile{FileContent: res.fc}, res.err
	}
}

// WrittenFile is how writing a file went.
type WrittenFile struct {
	Path   string
	SHA256 string        // of the file as it is now
	Exists bool          // nothing was written, as there is one of that name
	Host   protocol.Host // the machine, if it was woken for this
	Err    error
}

// Taken says that nothing was written because of what is there.
func (w WrittenFile) Taken() bool {
	var rpcErr *protocol.RPCError
	return w.Exists && w.Err == nil || state.IsConflict(w.Err) || errors.As(w.Err, &rpcErr) && rpcErr.Code == protocol.ErrCodeAlreadyExists
}

// WriteFile writes a file over the one that ExpectedSHA is the digest of. Without
// one it replaces whatever is there.
func WriteFile(ctx context.Context, hub state.Backend, p protocol.FSWriteParams) WrittenFile {
	var res protocol.FSWriteResult
	err := hub.Call(ctx, protocol.MethodFSWrite, p, &res)
	return WrittenFile{SHA256: res.SHA256, Err: err}
}

// CreateFile returns a function that writes a new file under the first of names
// that is free, and never replaces one. It wakes the machine for it. It is used as
// ListFolder is.
func CreateFile(st *state.AppState, threadID, hostID, rootPath, content string, names ...string) func(context.Context) WrittenFile {
	call := state.PinCall(st.Backend)
	needsWake := st.MachineAsleep(hostID)
	wakeTimeout := st.MessageTimeout(threadID, 20*time.Second)
	create := func(ctx context.Context, rel string) (made WrittenFile) {
		made.Path = rel
		wakeHost := func() error {
			ctx, cancel := context.WithTimeout(ctx, wakeTimeout)
			defer cancel()
			return call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: hostID}, &made.Host)
		}
		stat := func() error {
			return call(ctx, protocol.MethodFSStat, protocol.FSPathParams{HostID: hostID, RootPath: rootPath, RelPath: rel}, nil)
		}
		if needsWake {
			if made.Err = wakeHost(); made.Err != nil {
				return made
			}
		}
		// The tree shows a few levels only, so the name may be taken without the
		// user seeing it. Ask first, as an older daemon doesn't know CreateOnly.
		err := stat()
		if err != nil && !needsWake && strings.Contains(err.Error(), "machine is asleep") {
			if err = wakeHost(); err == nil {
				err = stat()
			}
		}
		if !isNotFoundErr(err) {
			made.Exists, made.Err = err == nil, err
			return made
		}
		var res protocol.FSWriteResult
		made.Err = call(ctx, protocol.MethodFSWrite, protocol.FSWriteParams{
			HostID: hostID, RootPath: rootPath, RelPath: rel, Content: content, CreateOnly: true,
		}, &res)
		made.SHA256 = res.SHA256
		return made
	}
	return func(ctx context.Context) (made WrittenFile) {
		for _, rel := range names {
			if made = create(ctx, rel); !made.Taken() {
				break
			}
		}
		return made
	}
}

// IsMissing says that a file or folder couldn't be read as it isn't there.
func IsMissing(err error) bool { return isNotFoundErr(err) }

// LeftBehindText says that a file is open where its thread has moved away from.
const LeftBehindText = "This thread has moved. This file is still in its old folder."

// IsFolderMissing says that not even the folder of the thread is there.
func IsFolderMissing(err error) bool {
	return isNotFoundErr(err) && strings.Contains(err.Error(), "workspace fs: resolve root")
}

// FileErrText says in the user's words why a file or folder can't be read.
func FileErrText(err error) string { return fileErrText(err) }

// OpenFileErrText is FileErrText for a file that was read before from its folder.
func OpenFileErrText(err error) string {
	if IsFolderMissing(err) {
		return "The folder that this file was in isn't there any more."
	}
	return fileErrText(err)
}

// FileIcon is the icon of a file or folder.
func FileIcon(path string, isDir bool) string { return fileIconName(path, isDir) }

func IsMarkdownFile(path string) bool { return isMarkdownPath(path) }
func IsMermaidFile(path string) bool  { return isMermaidPath(path) }
func IsTableFile(path string) bool    { return isCSVPath(path) }

// novaFolder is where Nova keeps things of its own in a thread's folder.
const novaFolder = ".nova"

// CompareEntries puts folders before files, and each by name. Nova's own folder
// comes last.
func CompareEntries(a, b protocol.FileEntry) int {
	if aNova, bNova := a.IsDir && a.Name == novaFolder, b.IsDir && b.Name == novaFolder; aNova != bNova {
		if aNova {
			return 1
		}
		return -1
	}
	if a.IsDir != b.IsDir {
		if a.IsDir {
			return -1
		}
		return 1
	}
	return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
}

func paneWakeAction(st *state.AppState, hostID, key string, machine state.MachineStatus) func() {
	label := machine.WakeLabel()
	if label == "" {
		return nil
	}
	return func() {
		paneButton("wake-"+key, theme.ButtonSecondary, "", label, false).OnClick(func() { st.WakeMachine(hostID) })
	}
}

// AsleepText says why the file or folder name can't be read from a machine
// that is asleep.
func AsleepText(bs state.MachineStatus, name string) (icon, title, detail string) {
	title = "Machine is sleeping"
	switch bs.Label {
	case "Sleeping", "Waking", "Connecting", "Going to sleep":
		title = "Machine is " + strings.ToLower(bs.Label)
	case "":
	default:
		title = "Machine " + strings.ToLower(bs.Label)
	}
	icon = "moon.zzz"
	if bs.Label == "Waking" || bs.Label == "Connecting" {
		icon = "cloud"
	}
	if detail = bs.Detail; detail == "" {
		detail = "Wake the machine to load " + name + "."
	}
	return icon, title, detail
}

// Table is the content of a CSV or TSV file.
type Table struct{ fs filePaneState }

// What ReadTable takes. A line of a file can hold any number of columns.
const (
	tableMaxBytes   = 512 << 10
	tableMaxColumns = 50
	tableMaxRows    = 5000
)

// ReadTable reads a CSV or TSV file. It returns nil if there is nothing to show
// as a table, or too much of it.
func ReadTable(path, content string) (t *Table, tooLarge bool) {
	if len(content) > tableMaxBytes {
		return nil, true
	}
	t = &Table{filePaneState{path: path, contentRev: ui.NewSignal(uint64(0)), csvSort: ui.NewSignal(ui.SortOrder{})}}
	for r := t.fs.csvReader(content); ; {
		record, err := r.Read()
		switch {
		case err == io.EOF && t.fs.csvHeaders != nil:
			return t, false
		case err != nil:
			return nil, false
		case t.fs.csvHeaders == nil:
			if len(record) > tableMaxColumns {
				return nil, true
			}
			t.fs.csvHeaders = record
		case len(t.fs.csvRows) == tableMaxRows:
			return nil, true
		default:
			t.fs.csvRows = append(t.fs.csvRows, record)
		}
	}
}

// View builds the table, which keeps its order between views.
func (t *Table) View(key string) ui.Element { return t.fs.csvTable(key) }

func (fs *filePaneState) csvTable(key string) ui.Element {
	cols := make([]ui.TableColumn, len(fs.csvHeaders))
	for i, h := range fs.csvHeaders {
		title := strings.TrimSpace(h)
		if title == "" {
			title = fmt.Sprintf("Col %d", i+1)
		}
		cols[i] = ui.TableColumn{
			ID:       fmt.Sprintf("col-%d", i),
			Title:    title,
			MinWidth: 90,
			Sortable: true,
		}
	}
	tb := ui.Table(
		func() []csvTableRow {
			_ = fs.contentRev.Get()
			return fs.sortedCSVRows(fs.csvSort.Get())
		},
		func(r csvTableRow) int { return r.id },
		cols,
		func(row csvTableRow, colIdx int) {
			val := ""
			if colIdx >= 0 && colIdx < len(row.cells) {
				val = row.cells[colIdx]
			}
			dynLabel(theme.Small, val, func(p theme.Palette) style.Color { return p.Text }).Style(style.SingleLine(true))
		},
	).Sort(fs.csvSort).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
	return tb.Key(key)
}
