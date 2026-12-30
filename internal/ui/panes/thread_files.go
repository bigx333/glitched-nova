package panes

import (
	"context"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// This file has what the Files page of the phone shares with the desktop's
// panes.

// ThreadFolder returns the folder with the files of a thread and the host that
// has it. The folder is "" for a thread without one.
func ThreadFolder(st *state.AppState, threadID string) (hostID, root string) {
	return resolveThreadHostID(st, threadID), workspaceRootForThread(st, threadID)
}

// ChangedPath turns the name that an agent gives a file, a whole path or one
// from its folder, into its path from there, which begins with "./" or "../".
// Changes.Path makes it the hub's, once the hub has said where the folder is in
// the repository. It returns false if the app doesn't know the folder.
func ChangedPath(st *state.AppState, threadID, name string) (string, bool) {
	if path.IsAbs(name) {
		_, root := ThreadFolder(st, threadID)
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return "", false
		}
		name = filepath.ToSlash(rel)
	}
	name = path.Clean(name)
	if name == ".." || strings.HasPrefix(name, "../") {
		return name, true
	}
	return "./" + name, true
}

// FindChanged is ChangedPath for what the user chose in the chat, "" for all
// changes. It tells the user if there is nothing to show.
func FindChanged(st *state.AppState, threadID, name string) (string, bool) {
	if name == "" {
		return "", true
	}
	file, ok := ChangedPath(st, threadID, name)
	if !ok {
		st.PushToast(state.ToastInfo, "No changes to show", name+" isn’t among this thread’s changes.")
	}
	return file, ok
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
}

// Binary says that the file is no text.
func (f ThreadFile) Binary() bool { return isBinaryContent(f.FileContent) }

func isBinaryContent(fc protocol.FileContent) bool {
	return fc.Kind == "binary" || fc.Base64 != "" && fc.Content == ""
}

// ReadFile returns a function that reads a file of a thread. It is used as
// ListFolder is.
func ReadFile(st *state.AppState, threadID, path string) func(context.Context) (ThreadFile, error) {
	hostID, root := ThreadFolder(st, threadID)
	read := newPaneFileReader(st, threadID, state.PaneTab{Kind: state.PaneFile, Path: path}, hostID, root)
	return func(ctx context.Context) (ThreadFile, error) {
		res := read(ctx)
		return ThreadFile{FileContent: res.fc, FromCrew: res.fromCrew}, res.err
	}
}

// FileErrText says in the user's words why a file or folder can't be read.
func FileErrText(err error) string { return fileErrText(err) }

// FileIcon is the icon of a file or folder.
func FileIcon(path string, isDir bool) string { return fileIconName(path, isDir) }

func IsMarkdownFile(path string) bool { return isMarkdownPath(path) }
func IsMermaidFile(path string) bool  { return isMermaidPath(path) }
func IsTableFile(path string) bool    { return isCSVPath(path) }

// CompareEntries puts folders before files, and each by name.
func CompareEntries(a, b protocol.FileEntry) int {
	if a.IsDir != b.IsDir {
		if a.IsDir {
			return -1
		}
		return 1
	}
	return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
}

// AsleepText says why the file or folder name can't be read from a machine
// that is asleep.
func AsleepText(bs state.BoatStatus, name string) (icon, title, detail string) {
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
