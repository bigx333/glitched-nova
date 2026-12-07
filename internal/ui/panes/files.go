package panes

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/netimage"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// --- PaneFiles (Workspace + Drive file tree with ui.Outline) ---

// TODO(mygo 1.0): ui.OutlineState is gone: ui.Tree and ui.OutlineTable take the items, a key and their children; what is open is .Expanded(set), a *ui.Set of keys
// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
type filesPaneState struct {
	outline       ui.OutlineState[string]
	selectedIdx   int
	filter        string
	filterHandle  ui.Handle
	showNewFile   bool
	newFilePath   string
	newFileHandle ui.Handle

	rootPath string
	hostID   string
	loading  bool
	loaded   bool
	errMsg   string

	// Workspace entries keyed by normalized relative path.
	entries      map[string]protocol.FileEntry
	children     map[string][]string
	roots        []string
	driveEntries []protocol.DriveEntry
	driveVolID   string
}

func (m *Manager) filesStateFor(key string) *filesPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.fileTrees[key]; ok {
		return s
	}
	s := &filesPaneState{
		selectedIdx: -1,
		entries:     make(map[string]protocol.FileEntry),
		children:    make(map[string][]string),
	}
	s.outline.List.Selected = &s.selectedIdx
	s.outline.Indent = 14
	m.fileTrees[key] = s
	return s
}

// SetFilesEntries seeds workspace file entries directly for a PaneFiles tab
// (useful in tests and instant optimistic updates).
func (m *Manager) SetFilesEntries(threadID, tabID, rootPath string, entries []protocol.FileEntry) {
	fs := m.filesStateFor(paneKey(threadID, tabID))
	fs.rootPath = rootPath
	fs.loaded = true
	fs.loading = false
	fs.errMsg = ""
	fs.rebuildTree(entries)
}

func (fs *filesPaneState) rebuildTree(entries []protocol.FileEntry) {
	fs.entries = make(map[string]protocol.FileEntry, len(entries))
	fs.children = make(map[string][]string)
	fs.roots = nil

	for _, e := range entries {
		norm := strings.TrimPrefix(filepath.ToSlash(e.Path), "./")
		if norm == "" || norm == "." {
			continue
		}
		e.Path = norm
		if e.Name == "" {
			e.Name = filepath.Base(norm)
		}
		fs.entries[norm] = e
		// Ensure synthetic parent directory nodes exist for nested paths.
		dir := filepath.ToSlash(filepath.Dir(norm))
		for dir != "." && dir != "/" && dir != "" {
			if _, ok := fs.entries[dir]; !ok {
				fs.entries[dir] = protocol.FileEntry{
					Name:  filepath.Base(dir),
					Path:  dir,
					IsDir: true,
				}
			}
			next := filepath.ToSlash(filepath.Dir(dir))
			if next == dir {
				break
			}
			dir = next
		}
	}

	for path := range fs.entries {
		parent := filepath.ToSlash(filepath.Dir(path))
		if parent == "." || parent == "/" || parent == "" {
			fs.roots = append(fs.roots, path)
		} else {
			fs.children[parent] = append(fs.children[parent], path)
		}
	}

	sortPaths := func(paths []string) {
		slices.SortFunc(paths, func(a, b string) int {
			ea, eb := fs.entries[a], fs.entries[b]
			if ea.IsDir != eb.IsDir {
				if ea.IsDir {
					return -1
				}
				return 1
			}
			return strings.Compare(strings.ToLower(ea.Name), strings.ToLower(eb.Name))
		})
	}
	sortPaths(fs.roots)
	for parent, kids := range fs.children {
		sortPaths(kids)
		fs.children[parent] = kids
		if fs.entries[parent].IsDir {
			fs.outline.Open.Add(parent)
		}
	}
	fs.outline.Generation++
}

func (m *Manager) loadFilesTree(st *state.AppState, fs *filesPaneState, hostID, rootPath string) {
	if fs.loading {
		return
	}
	fs.loading = true
	fs.errMsg = ""
	fs.rootPath = rootPath
	fs.hostID = hostID
	backend := st.Backend
	isRemote := st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())

	go func() {
		var entries []protocol.FileEntry
		var loadErr error

		if backend != nil && rootPath != "" {
			var res protocol.FSListResult
			err := backend.Call(context.Background(), protocol.MethodFSList, protocol.FSListParams{
				HostID:   hostID,
				RootPath: rootPath,
				Depth:    4,
			}, &res)
			if err == nil {
				entries = res.Entries
			} else if !errors.Is(err, state.ErrBackendUnavailable) {
				loadErr = err
			}
		}

		// Local disk fallback when running without a live daemon RPC (never for remote/sandbox hosts).
		if !isRemote && len(entries) == 0 && loadErr == nil && rootPath != "" {
			if local, err := scanLocalEntries(rootPath, 3, 250); err == nil {
				entries = local
			}
		}

		m.postUI(st, func() {
			fs.loading = false
			fs.loaded = true
			if loadErr != nil {
				fs.errMsg = loadErr.Error()
				return
			}
			fs.rebuildTree(entries)
		})
	}()
}

func scanLocalEntries(root string, maxDepth, maxItems int) ([]protocol.FileEntry, error) {
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, err
	}
	var out []protocol.FileEntry
	var walk func(abs, rel string, depth int)
	walk = func(abs, rel string, depth int) {
		if depth > maxDepth || len(out) >= maxItems {
			return
		}
		dirEntries, err := os.ReadDir(abs)
		if err != nil {
			return
		}
		for _, de := range dirEntries {
			if len(out) >= maxItems {
				return
			}
			name := de.Name()
			if name == ".git" || name == "node_modules" || name == ".DS_Store" {
				continue
			}
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			fi, _ := de.Info()
			entry := protocol.FileEntry{
				Name:  name,
				Path:  childRel,
				IsDir: de.IsDir(),
			}
			if fi != nil {
				entry.Size = fi.Size()
				entry.ModTime = fi.ModTime()
			}
			out = append(out, entry)
			if de.IsDir() && depth < maxDepth {
				walk(filepath.Join(abs, name), childRel, depth+1)
			}
		}
	}
	walk(root, "", 0)
	return out, nil
}

func (m *Manager) renderFiles(st *state.AppState, threadID string, tab state.PaneTab, leafID string, _ bool) ui.Element {
	c := ui.Current()
	p := theme.Current()
	key := paneKey(threadID, tab.ID)
	fs := m.filesStateFor(key)
	rootPath := workspaceRootForThread(st, threadID)
	hostID := resolveThreadHostID(st, threadID)
	isRemote := st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())
	if fs.rootPath == "" && rootPath != "" {
		fs.rootPath = rootPath
	}

	rootChanged := rootPath != "" && fs.rootPath != rootPath
	hostChanged := hostID != fs.hostID && (hostID != "" || fs.hostID != "")
	if (!fs.loaded || rootChanged || hostChanged) && !fs.loading {
		m.loadFilesTree(st, fs, hostID, rootPath)
	}

	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("pane-files-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Background(p.Panel))

	root.Children(func() {
		// Top toolbar: live filter + New File + Refresh + (local only) Finder + External Editor
		paneToolbar("files-bar-"+key, func() {
			filter := ui.Row().Key("files-filter-box-"+key).Style(style.Grow(1), style.Align(style.Center), style.Gap(theme.Space6))
			theme.FieldFrame(filter, p, theme.SizeCompact, filter.FocusWithin()).Children(func() {
				theme.Icon("magnifyingglass", 12, p.TextMuted)
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.Field(c.Key("files-filter-"+key), &fs.filter, theme.FieldSpec{Size: theme.SizeCompact, Bare: true}).
					Bind(&fs.filterHandle).
					Placeholder("Filter files...").
					Grow(1)
			})

			paneIconButton("files-new-"+key, "plus", "New", fs.showNewFile).OnClick(func() {
				fs.showNewFile = !fs.showNewFile
				if fs.showNewFile {
					fs.newFileHandle.Focus()
				}
			})
			paneIconButton("files-refresh-"+key, "arrow.clockwise", "Refresh file tree", false).
				OnClick(func() {
					m.loadFilesTree(st, fs, hostID, rootPath)
				})
			if !isRemote {
				paneIconButton("files-finder-"+key, "folder", "Reveal in Finder", false).
					OnClick(func() {
						target := selectedAbsPath(fs, rootPath)
						if target != "" {
							mygo.Shell.ShowItemInFolder(target)
						} else {
							st.PushToast(state.ToastInfo, "Reveal in Finder", "No local workspace path available.")
						}
					})
				paneIconButton("files-ext-"+key, "arrow.up.forward.square", "Open in External Editor", false).
					OnClick(func() {
						target := selectedAbsPath(fs, rootPath)
						if target == "" {
							return
						}
						if m.OnOpenExternalEditor != nil {
							m.OnOpenExternalEditor(target)
						} else {
							_ = mygo.Shell.OpenPath(target)
						}
					})
			}
		})
		theme.Divider()

		// Optional inline New File bar
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if fs.showNewFile {
			ui.Row().Key("files-new-row-"+key).
				Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space8), style.Gap(theme.Space6), style.Align(style.Center)).
				Children(func() {
					inp := theme.Field(c.Key("files-new-in-"+key), &fs.newFilePath, theme.FieldSpec{Size: theme.SizeCompact, Mono: true}).
						Bind(&fs.newFileHandle).
						Placeholder("path/to/file.go").
						Label("New file path").
						Grow(1)
					createFn := func() {
						rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(fs.newFilePath)), "/")
						if rel == "" {
							return
						}
						fs.newFilePath = ""
						fs.showNewFile = false
						if st.Backend != nil && rootPath != "" {
							backend := st.Backend
							go func() {
								var res protocol.FSWriteResult
								err := backend.Call(context.Background(), protocol.MethodFSWrite, protocol.FSWriteParams{
									HostID:   hostID,
									RootPath: rootPath,
									RelPath:  rel,
									Content:  "",
								}, &res)
								m.postUI(st, func() {
									if err != nil && (isRemote || !errors.Is(err, state.ErrBackendUnavailable)) {
										st.PushToast(state.ToastError, "Create file failed", err.Error())
										return
									}
									fs.entries[rel] = protocol.FileEntry{Name: filepath.Base(rel), Path: rel}
									all := make([]protocol.FileEntry, 0, len(fs.entries))
									for _, e := range fs.entries {
										all = append(all, e)
									}
									fs.rebuildTree(all)
									m.openFileTab(st, threadID, leafID, rel, 0)
								})
							}()
						} else if !isRemote {
							fs.entries[rel] = protocol.FileEntry{Name: filepath.Base(rel), Path: rel}
							all := make([]protocol.FileEntry, 0, len(fs.entries))
							for _, e := range fs.entries {
								all = append(all, e)
							}
							fs.rebuildTree(all)
							m.openFileTab(st, threadID, leafID, rel, 0)
						} else {
							st.PushToast(state.ToastError, "Create file failed", "Remote workspace backend unavailable.")
						}
					}
					inp.OnSubmit(createFn)
					paneButton("files-new-ok-"+key, theme.ButtonPrimary, "checkmark", "Create", false).OnClick(createFn)
				})
			theme.Divider()
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if fs.errMsg != "" {
			// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12), style.Background(p.DangerSoft)).Children(func() {
				theme.Label(theme.Small, fs.errMsg, p.DangerInk)
			})
		}

		// Compute filtered roots/children when a live filter is typed.
		filterQ := strings.ToLower(strings.TrimSpace(fs.filter))
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if filterQ != "" {
			var matches []string
			for path, e := range fs.entries {
				if !e.IsDir && strings.Contains(strings.ToLower(path), filterQ) {
					matches = append(matches, path)
				}
			}
			slices.Sort(matches)
			if len(matches) == 0 {
				theme.EmptyState("magnifyingglass", "No matching files", "No workspace files match \""+fs.filter+"\".", nil)
			} else {
				ui.ScrollView().Key("files-filtered-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space4)).Children(func() {
					for _, path := range matches {
						rel := path
						entry := fs.entries[rel]
						row := theme.ListRow("ff-"+key+"-"+rel, theme.ListRowSpec{Height: theme.RowHeightTree}).Gap(theme.Space6)
						row.OnClick(func() {
							m.openFileTab(st, threadID, leafID, rel, 0)
						})
						row.Children(func() {
							theme.Icon(fileIconName(rel, false), theme.IconControl, p.TextMuted)
							theme.Label(theme.Body, rel, p.TextSecondary).Grow(1).Shrink(1).SingleLine()
							if entry.GitStatus != "" {
								renderGitStatusBadge(p, entry.GitStatus)
							}
						})
					}
				})
			}
		} else if len(fs.roots) == 0 && !fs.loading {
			theme.EmptyState("folder", "Workspace files", "No files loaded for this workspace yet.", func() {
				paneButton("files-empty-ref-"+key, theme.ButtonSecondary, "arrow.clockwise", "Refresh", false).OnClick(func() {
					m.loadFilesTree(st, fs, hostID, rootPath)
				})
			})
		} else {
			// The workspace tree: 26px rows, a hairline guide per level, and
			// the row's icon in the rank of its name.
			selected := ""
			if fs.selectedIdx >= 0 && fs.selectedIdx < fs.outline.Rows() {
				selected = fs.outline.Item(fs.selectedIdx)
			}
			// TODO(mygo 1.0): ui.OutlineRow is ui.TreeRow in 1.0, the row function's second argument
			fs.outline.Prefix = func(r ui.OutlineRow) {
				for range r.Depth {
					ui.Box().Size(fs.outline.Indent, theme.RowHeightTree).Style(style.NoShrink(true)).Draw(func(pt *ui.Painter, b ui.Rect) {
						x := b.X + b.W/2
						pt.Line(x, b.Y, x, b.Y+b.H, theme.HairlineWidth, p.Hairline)
					})
				}
				arrow := r.Arrow().Size(18, theme.RowHeightTree).Center().Shrink(0)
				if r.Branch {
					arrow.Children(func() {
						chevron := theme.Icon("chevron.right", 9, p.TextMuted)
						if r.Open {
							chevron.Rotate(90)
						}
					})
				}
			}
			// TODO(mygo 1.0): ui.Outline is ui.Tree in 1.0: ui.Tree(roots, key, children, func(it T, r ui.TreeRow) { … }); what is open is .Expanded(set), a *ui.Set of keys
			ui.Outline(&fs.outline, fs.roots, func(path string) []string {
				e, ok := fs.entries[path]
				if !ok || !e.IsDir {
					return nil
				}
				kids := fs.children[path]
				if kids == nil {
					return []string{}
				}
				return kids
			}, func(path string) {
				rel := path
				entry := fs.entries[rel]
				row := ui.Row().Key("file-row-"+key+"-"+rel).
					Style(style.Grow(1), style.Height(theme.RowHeightTree), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space6, 0, theme.Space2))
				row.OnClick(func() {
					if entry.IsDir {
						if fs.outline.Open.Has(rel) {
							fs.outline.Open.Remove(rel)
						} else {
							fs.outline.Open.Add(rel)
						}
						return
					}
					m.openFileTab(st, threadID, leafID, rel, 0)
				})
				row.Children(func() {
					fg := p.TextSecondary
					if rel == selected {
						fg = p.Text
					}
					theme.Icon(fileIconName(rel, entry.IsDir), theme.IconControl, fg)
					theme.Label(theme.Body, entry.Name, fg).Grow(1).Shrink(1).SingleLine()
					if entry.GitStatus != "" {
						renderGitStatusBadge(p, entry.GitStatus)
					}
				})
			}).Key("files-outline-"+key).
				Style(style.Grow(1), style.Width(style.Fill))
		}

		// Optional Drive volumes footer strip
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(st.DriveVolumes) > 0 {
			theme.Divider()
			ui.Column().Key("files-drive-foot-"+key).
				Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8, theme.Space8, theme.Space8), style.Gap(theme.Space2), style.NoShrink(true)).
				Children(func() {
					theme.SectionLabel(theme.SectionLabelSpec{Title: "Drive volumes", Count: fmt.Sprintf("%d", len(st.DriveVolumes))})
					ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space2), style.Wrap(true)).Children(func() {
						for _, vol := range st.DriveVolumes {
							v := vol
							compactButton("fdrv-"+key+"-"+v.ID, "externaldrive", v.Name, false).OnClick(func() {
								st.OpenPaneTab(threadID, leafID, state.PaneTab{
									Kind:       state.PaneDriveFile,
									Title:      v.Name,
									ResourceID: v.ID,
									Path:       "README.md",
									Closable:   true,
								})
							})
						}
					})
				})
		}
	})

	return root
}

func selectedAbsPath(fs *filesPaneState, rootPath string) string {
	if rootPath == "" {
		return ""
	}
	if fs.selectedIdx >= 0 && fs.selectedIdx < fs.outline.Rows() {
		rel := fs.outline.Item(fs.selectedIdx)
		if rel != "" {
			return filepath.Join(rootPath, filepath.FromSlash(rel))
		}
	}
	return rootPath
}

// renderGitStatusBadge shows a git status letter in its tone's ink, in a
// fixed column so the letters line up down the tree.
func renderGitStatusBadge(p theme.Palette, status string) {
	fg := p.TextMuted
	switch status {
	case "M":
		fg = p.WarningInk
	case "A", "?":
		fg = p.SuccessInk
	case "D":
		fg = p.DangerInk
	}
	theme.Tabular(theme.Label(theme.SmallStrong, status, fg)).Width(14).TextAlign(style.Center).Shrink(0)
}

// --- PaneFile / PaneDriveFile / PaneAttachment (Code editor, Markdown preview, CSV table, Image/Binary) ---

type fileViewMode int

const (
	fileViewCode fileViewMode = iota
	fileViewPreview
	fileViewTable
)

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
type filePaneState struct {
	path     string
	rootPath string // root the file was actually read from (and is saved to)
	// threadRoot is the thread's own workspace root the tab was loaded for;
	// reloads key off it, since rootPath may point at a crew worktree.
	threadRoot string
	// fromCrew names the crew thread whose worktree the file came from when it
	// wasn't found in the thread's own workspace.
	fromCrew    string
	hostID      string
	volumeID    string
	kind        state.PaneKind
	loading     bool
	loaded      bool
	saving      bool
	errMsg      string
	sha256      string
	mimeType    string
	fileKind    string // "text" | "binary"
	size        int64
	remoteURL   string
	viewMode    fileViewMode
	modeSeg     int // the Code/Preview or Raw/Table segment, mirrored from viewMode
	pendingLine int

	editorState    *editor.State
	tableState     ui.ListState
	csvRows        [][]string
	csvSortedRows  [][]string
	csvHeaders     []string
	csvSort        ui.SortOrder
	csvAppliedSort ui.SortOrder
	csvSortDirty   bool
	imageSrc       ui.ImageSource
	// tooLargeToPreview marks a binary-kind load that is really content too
	// large to show (a text attachment over attachmentTextPreviewMax).
	tooLargeToPreview bool
}

func (m *Manager) fileStateFor(key string) *filePaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.files[key]; ok {
		return s
	}
	buf := editor.NewBuffer("")
	s := &filePaneState{
		editorState: &editor.State{
			Buffer:         buf,
			LineNumbers:    editor.LineNumbersOn,
			KeepScrollbars: true,
		},
	}
	m.files[key] = s
	return s
}

// SetFileContent pre-populates a PaneFile tab with text (and optional diffBase
// for git gutter markers), bypassing async RPC load. Useful for tests and direct
// viewers.
func (m *Manager) SetFileContent(threadID, tabID, path, content, diffBase, sha string) {
	fs := m.fileStateFor(paneKey(threadID, tabID))
	fs.applyLoadedText(path, content, diffBase, sha)
}

func (fs *filePaneState) applyLoadedText(path, content, diffBase, sha string) {
	fs.path = path
	fs.fileKind = "text"
	fs.sha256 = sha
	fs.size = int64(len(content))
	fs.loaded = true
	fs.loading = false
	fs.errMsg = ""

	buf := editor.NewBuffer(content)
	if lang := editor.LanguageForText(path, content); lang != nil {
		buf.SetLanguage(lang)
	}
	buf.MarkSaved()
	fs.editorState.Buffer = buf
	if diffBase != "" {
		baseBuf := editor.NewBuffer(diffBase)
		if lang := editor.LanguageFor(path); lang != nil {
			baseBuf.SetLanguage(lang)
		}
		fs.editorState.DiffBase = baseBuf
	} else {
		fs.editorState.DiffBase = nil
	}

	if isCSVPath(path) {
		fs.parseCSV(content)
		fs.viewMode = fileViewTable
	} else if isMarkdownPath(path) {
		fs.viewMode = fileViewCode
	} else {
		fs.viewMode = fileViewCode
	}

	if fs.pendingLine > 0 {
		fs.editorState.GoTo(editor.Pos{Line: max(0, fs.pendingLine-1), Col: 0})
		fs.pendingLine = 0
	}
}

func (fs *filePaneState) parseCSV(content string) {
	r := csv.NewReader(strings.NewReader(content))
	r.FieldsPerRecord = -1
	if strings.HasSuffix(strings.ToLower(fs.path), ".tsv") {
		r.Comma = '\t'
	}
	records, err := r.ReadAll()
	if err != nil || len(records) == 0 {
		fs.csvHeaders = nil
		fs.csvRows = nil
		fs.csvSortedRows = nil
		fs.csvSort = ui.SortOrder{}
		fs.csvAppliedSort = ui.SortOrder{}
		fs.csvSortDirty = false
		return
	}
	fs.csvHeaders = records[0]
	fs.csvRows = records[1:]
	fs.csvSort = ui.SortOrder{}
	fs.csvAppliedSort = ui.SortOrder{}
	fs.csvSortDirty = true
	fs.ensureCSVSorted()
}

func (fs *filePaneState) ensureCSVSorted() {
	if !fs.csvSortDirty && fs.csvSort == fs.csvAppliedSort && (len(fs.csvRows) == 0 || len(fs.csvSortedRows) == len(fs.csvRows)) {
		return
	}
	fs.csvAppliedSort = fs.csvSort
	fs.csvSortDirty = false
	if len(fs.csvRows) == 0 {
		fs.csvSortedRows = nil
		return
	}
	sorted := make([][]string, len(fs.csvRows))
	copy(sorted, fs.csvRows)

	colIdx := -1
	if strings.HasPrefix(fs.csvSort.Column, "col-") {
		if parsed, err := strconv.Atoi(strings.TrimPrefix(fs.csvSort.Column, "col-")); err == nil && parsed >= 0 && parsed < len(fs.csvHeaders) {
			colIdx = parsed
		}
	} else if fs.csvSort.Column != "" {
		for i, h := range fs.csvHeaders {
			if strings.TrimSpace(h) == fs.csvSort.Column {
				colIdx = i
				break
			}
		}
	}

	if colIdx >= 0 {
		desc := fs.csvSort.Descending
		slices.SortStableFunc(sorted, func(a, b []string) int {
			var va, vb string
			if colIdx < len(a) {
				va = strings.TrimSpace(a[colIdx])
			}
			if colIdx < len(b) {
				vb = strings.TrimSpace(b[colIdx])
			}
			cmp := compareCSVCells(va, vb)
			if desc {
				return -cmp
			}
			return cmp
		})
	}
	fs.csvSortedRows = sorted
}

func compareCSVCells(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return 1
	}
	if b == "" {
		return -1
	}
	fa, erra := strconv.ParseFloat(a, 64)
	fb, errb := strconv.ParseFloat(b, 64)
	if erra == nil && errb == nil {
		if fa < fb {
			return -1
		}
		if fa > fb {
			return 1
		}
		return 0
	}
	if cmp := strings.Compare(strings.ToLower(a), strings.ToLower(b)); cmp != 0 {
		return cmp
	}
	return strings.Compare(a, b)
}

func (m *Manager) loadFileContent(st *state.AppState, fs *filePaneState, threadID string, tab state.PaneTab, hostID, rootPath string) {
	if fs.loading {
		return
	}
	fs.loading = true
	fs.errMsg = ""
	fs.path = tab.Path
	fs.rootPath = rootPath
	fs.threadRoot = rootPath
	fs.fromCrew = ""
	fs.hostID = hostID
	fs.volumeID = tab.ResourceID
	fs.kind = tab.Kind
	backend := st.Backend
	isRemote := st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())
	// Files a crew member created live only in its own worktree until merged,
	// so a relative path missing here may still open from a crew worktree.
	var crewRoots []crewWorktree
	var isCaptain bool
	var projectHostIDs map[string]string
	checkCrewFallback := tab.Kind == state.PaneFile && tab.Path != "" && !filepath.IsAbs(tab.Path)
	if checkCrewFallback {
		crewRoots = crewWorktreesFor(st, threadID, hostID, rootPath)
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok && th != nil {
				isCaptain = th.Kind == protocol.ThreadKindCaptain || th.CaptainMeta != nil
			}
			if len(st.Projects) > 0 {
				projectHostIDs = make(map[string]string, len(st.Projects))
				for _, p := range st.Projects {
					projectHostIDs[p.ID] = strings.TrimSpace(p.HostID)
				}
			}
		}
	}
	readRoot, fromCrew := rootPath, ""

	go func() {
		var fc protocol.FileContent
		var raw []byte // binary bytes, when read directly rather than as fc.Base64
		var loadErr error
		name := tab.Path
		if tab.Kind == state.PaneAttachment {
			name = attachmentName(tab)
		}

		if tab.Kind == state.PaneAttachment && tab.ResourceID != "" {
			fc, raw, loadErr = loadAttachmentContent(backend, tab, !isRemote)
		} else if tab.Kind == state.PaneDriveFile && backend != nil && tab.ResourceID != "" {
			err := backend.Call(context.Background(), protocol.MethodDriveRead, protocol.DriveReadParams{
				VolumeID: tab.ResourceID,
				Path:     tab.Path,
			}, &fc)
			if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
				loadErr = err
			}
		} else if backend != nil && rootPath != "" && tab.Path != "" {
			err := backend.Call(context.Background(), protocol.MethodFSRead, protocol.FSReadParams{
				HostID:   hostID,
				RootPath: rootPath,
				RelPath:  tab.Path,
			}, &fc)
			if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
				loadErr = err
				// Only a missing file falls back; other failures (permission,
				// symlink rejection) must surface rather than open a different file.
				if checkCrewFallback && isNotFoundErr(err) {
					triedRoots := map[string]bool{rootPath: true}
					tryCrewRoots := func(candidates []crewWorktree) bool {
						for _, cw := range candidates {
							if triedRoots[cw.root] {
								continue
							}
							triedRoots[cw.root] = true
							readCtx, readCancel := context.WithTimeout(context.Background(), 10*time.Second)
							var crewFC protocol.FileContent
							crewErr := backend.Call(readCtx, protocol.MethodFSRead, protocol.FSReadParams{
								HostID:   hostID,
								RootPath: cw.root,
								RelPath:  tab.Path,
							}, &crewFC)
							readCancel()
							if crewErr == nil {
								fc, loadErr, readRoot, fromCrew = crewFC, nil, cw.root, cw.title
								return true
							}
							// Only skip to an older worktree when this one lacks the file
							// too; any other failure surfaces instead of opening a stale copy.
							if !isNotFoundErr(crewErr) {
								loadErr = crewErr
								return true
							}
						}
						return false
					}
					if !tryCrewRoots(crewRoots) && threadID != "" {
						// Subagent crew/child threads are absent from desktop st.Threads;
						// query the live crew roster and child threads as a fallback.
						var fetched []protocol.Thread
						if isCaptain {
							crewCtx, crewCancel := context.WithTimeout(context.Background(), 5*time.Second)
							var crewRes protocol.ThreadListResult
							if cerr := backend.Call(crewCtx, protocol.MethodCaptainCrewList, protocol.IDParams{ID: threadID}, &crewRes); cerr == nil {
								fetched = append(fetched, crewRes.Threads...)
							}
							crewCancel()
						}
						childCtx, childCancel := context.WithTimeout(context.Background(), 5*time.Second)
						var childRes protocol.ThreadChildrenResult
						if cerr := backend.Call(childCtx, protocol.MethodThreadChildren, protocol.IDParams{ID: threadID}, &childRes); cerr == nil {
							fetched = append(fetched, childRes.Children...)
						}
						childCancel()
						resolveFetchedHost := func(th protocol.Thread) string {
							if hid := strings.TrimSpace(th.HostID); hid != "" {
								return hid
							}
							if th.ProjectID != "" {
								return projectHostIDs[th.ProjectID]
							}
							return ""
						}
						liveRoots := collectCrewWorktrees(fetched, threadID, hostID, rootPath, resolveFetchedHost, triedRoots)
						tryCrewRoots(liveRoots)
					}
				}
			}
		}

		// Local disk fallback if backend is stubbed and local path exists (never for remote/sandbox hosts).
		if !isRemote && tab.Kind != state.PaneDriveFile && tab.Kind != state.PaneAttachment && fc.Content == "" && fc.Base64 == "" && loadErr == nil && rootPath != "" && tab.Path != "" {
			abs := filepath.Join(rootPath, filepath.FromSlash(tab.Path))
			if data, err := os.ReadFile(abs); err == nil {
				fc, raw = fileContentFromBytes(tab.Path, data), data
			}
		}

		// Decode images here, off the UI thread, rather than while rendering.
		binary := fc.Kind == "binary" || (fc.Base64 != "" && fc.Content == "")
		var img ui.ImageSource
		if binary && loadErr == nil && isPreviewImage(name, fc.MimeType) {
			if raw == nil && fc.Base64 != "" {
				raw, _ = base64.StdEncoding.DecodeString(fc.Base64)
			}
			img = decodePreviewImage(raw)
		}

		m.postUI(st, func() {
			fs.loading = false
			fs.loaded = true
			if loadErr != nil {
				fs.errMsg = loadErr.Error()
				return
			}
			fs.rootPath, fs.fromCrew = readRoot, fromCrew
			fs.mimeType = fc.MimeType
			fs.size = fc.Size
			if binary {
				fs.fileKind = "binary"
				fs.sha256 = fc.SHA256
				fs.imageSrc = img
				fs.tooLargeToPreview = fc.Truncated
				return
			}
			fs.imageSrc = nil
			// Detect the language (and Markdown/CSV) by name, but keep fs.path
			// on tab.Path so the pane doesn't see a path change and reload.
			fs.applyLoadedText(name, fc.Content, "", fc.SHA256)
			fs.path = tab.Path
		})
	}()
}

func (m *Manager) saveFileContent(st *state.AppState, threadID, leafID, tabID string, fs *filePaneState) {
	if fs.saving || fs.editorState == nil || fs.editorState.Buffer == nil {
		return
	}
	content := fs.editorState.Buffer.String()
	fs.saving = true
	fs.errMsg = ""
	backend := st.Backend
	rootPath := fs.rootPath
	hostID := fs.hostID
	if hostID == "" {
		hostID = resolveThreadHostID(st, threadID)
	}
	relPath := fs.path
	expectedSHA := fs.sha256
	kind := fs.kind
	volID := fs.volumeID

	go func() {
		var saveErr error
		var newSHA string

		if kind == state.PaneDriveFile && backend != nil && volID != "" {
			var ok protocol.OKResult
			saveErr = backend.Call(context.Background(), protocol.MethodDriveWrite, protocol.DriveWriteParams{
				VolumeID: volID,
				Path:     relPath,
				Content:  content,
			}, &ok)
		} else if backend != nil && rootPath != "" && relPath != "" {
			var res protocol.FSWriteResult
			saveErr = backend.Call(context.Background(), protocol.MethodFSWrite, protocol.FSWriteParams{
				HostID:      hostID,
				RootPath:    rootPath,
				RelPath:     relPath,
				Content:     content,
				ExpectedSHA: expectedSHA,
			}, &res)
			if saveErr == nil {
				newSHA = res.SHA256
			}
		} else {
			saveErr = state.ErrBackendUnavailable
		}

		m.postUI(st, func() {
			fs.saving = false
			if saveErr != nil {
				fs.errMsg = saveErr.Error()
				st.PushToast(state.ToastError, "Save failed", saveErr.Error())
				return
			}
			if newSHA != "" {
				fs.sha256 = newSHA
			}
			fs.editorState.Buffer.MarkSaved()
			setPaneTabDirty(st, threadID, leafID, tabID, false)
			st.PushToast(state.ToastSuccess, "Saved", filepath.Base(relPath))
		})
	}()
}

func (m *Manager) renderFile(st *state.AppState, threadID string, tab state.PaneTab, leafID string, active bool) ui.Element {
	c := ui.Current()
	p := theme.Current()
	key := paneKey(threadID, tab.ID)
	fs := m.fileStateFor(key)
	scroll := m.scrollFor(key)
	rootPath := workspaceRootForThread(st, threadID)
	hostID := resolveThreadHostID(st, threadID)
	isRemote := st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())
	if fs.rootPath == "" && rootPath != "" {
		fs.rootPath = rootPath
	}
	if fs.threadRoot == "" {
		fs.threadRoot = fs.rootPath
	}
	if fs.hostID == "" && hostID != "" {
		fs.hostID = hostID
	}

	// Reload if tab path, root, or host changed or not loaded yet.
	pathChanged := tab.Path != "" && fs.path != "" && fs.path != tab.Path
	rootChanged := rootPath != "" && fs.threadRoot != "" && fs.threadRoot != rootPath
	hostChanged := hostID != "" && fs.hostID != "" && fs.hostID != hostID
	if (!fs.loaded || pathChanged || rootChanged || hostChanged) && !fs.loading {
		if strings.HasPrefix(tab.Path, "http://") || strings.HasPrefix(tab.Path, "https://") {
			fs.path = tab.Path
			fs.remoteURL = tab.Path
			fs.fileKind = "binary"
			fs.loaded = true
		} else {
			m.loadFileContent(st, fs, threadID, tab, hostID, rootPath)
		}
	}

	dirty := fs.editorState != nil && fs.editorState.Buffer != nil && fs.editorState.Buffer.Modified()
	setPaneTabDirty(st, threadID, leafID, tab.ID, dirty)

	// Configure editor font size from preferences.
	if fs.editorState != nil {
		fontSize := st.Preferences.CodeFontSize
		if fontSize <= 0 {
			fontSize = 13
		}
		fs.editorState.Font = ui.Font{Family: "monospace", Size: fontSize}
		fs.editorState.ReadOnly = tab.Kind == state.PaneAttachment
	}

	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("pane-file-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Background(p.Panel))

	// Scoped Cmd+S save shortcut when this file pane is active.
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if active && fs.fileKind != "binary" && tab.Kind != state.PaneAttachment {
		ui.Shortcut(ui.Cmd, ui.KeyS, func() {
			m.saveFileContent(st, threadID, leafID, tab.ID, fs)
		})
	}

	displayPath := tab.Path
	if tab.Kind == state.PaneAttachment {
		displayPath = attachmentName(tab)
	}
	if displayPath == "" {
		displayPath = fs.path
	}
	if displayPath == "" {
		displayPath = tab.Title
	}
	isMD := isMarkdownPath(displayPath)
	isCSV := isCSVPath(displayPath)

	root.Children(func() {
		if isMD || isCSV {
			fs.modeSeg = 0
			if fs.viewMode != fileViewCode {
				fs.modeSeg = 1
			}
		}
		paneFileHeader("file-bar-"+key, displayPath, func() {
			if dirty {
				theme.TonalChip(theme.ToneWarning, "Modified")
			}
			if fs.saving {
				theme.Spinner(12, p.Accent)
			}

			if isMD {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				if theme.SegmentedItems(c.Key("file-md-mode-"+key), &fs.modeSeg, theme.SizeCompact,
					theme.SegmentedItem{Label: "Code"}, theme.SegmentedItem{Label: "Preview"}).Changed() {
					fs.viewMode = fileViewCode
					if fs.modeSeg == 1 {
						fs.viewMode = fileViewPreview
					}
				}
			}
			if isCSV {
				if theme.SegmentedItems(c.Key("file-csv-mode-"+key), &fs.modeSeg, theme.SizeCompact,
					theme.SegmentedItem{Label: "Raw"}, theme.SegmentedItem{Label: "Table"}).Changed() {
					fs.viewMode = fileViewCode
					if fs.modeSeg == 1 {
						if fs.editorState != nil && fs.editorState.Buffer != nil {
							fs.parseCSV(fs.editorState.Buffer.String())
						}
						fs.viewMode = fileViewTable
					}
				}
			}

			if fs.fileKind != "binary" && tab.Kind != state.PaneAttachment {
				variant := theme.ButtonGhost
				if dirty {
					variant = theme.ButtonPrimary
				}
				paneButton("file-save-"+key, variant, "square.and.arrow.down", "Save", false).OnClick(func() {
					m.saveFileContent(st, threadID, leafID, tab.ID, fs)
				})
			}
			paneIconButton("file-reload-"+key, "arrow.clockwise", "Reload file", false).
				OnClick(func() {
					fs.loaded = false
					m.loadFileContent(st, fs, threadID, tab, hostID, rootPath)
				})
		})

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if fs.errMsg != "" {
			// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12), style.Background(p.DangerSoft)).Children(func() {
				theme.Label(theme.Small, fs.errMsg, p.DangerInk)
			})
		} else if fs.fromCrew != "" {
			ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12)).Children(func() {
				theme.Label(theme.Small, "From crew worktree: "+fs.fromCrew, p.TextMuted)
			})
		}

		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch {
		case fs.loading && !fs.loaded:
			ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(theme.Space8)).Children(func() {
				theme.Spinner(theme.IconEmpty, p.Accent)
				theme.Label(theme.Small, "Loading "+filepath.Base(displayPath)+"...", p.TextMuted)
			})

		case fs.fileKind == "binary":
			renderBinaryOrMediaFile(p, fs, displayPath, fs.rootPath, key, isRemote)

		case isMD && fs.viewMode == fileViewPreview:
			src := ""
			if fs.editorState != nil && fs.editorState.Buffer != nil {
				src = fs.editorState.Buffer.String()
			}
			ui.ScrollView().Key("file-md-scroll-"+key).
				TrackScroll(scroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space16, theme.Space20)).
				Children(func() {
					markdown.View(c.Key("file-md-view-"+key), src, &m.mdOpts).FillWidth()
				})

		case isCSV && fs.viewMode == fileViewTable && len(fs.csvHeaders) > 0:
			fs.tableState.Sort = &fs.csvSort
			fs.ensureCSVSorted()
			rows := fs.csvSortedRows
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
			// TODO(mygo 1.0): ui.Table takes the items and a key in 1.0, not a *ListState: ui.Table(items, key, columns, func(it T, col int) { … }); selection is .Select or .SelectMany
			ui.Table(&fs.tableState, cols, len(rows), func(rowIdx, colIdx int) {
				val := ""
				if rowIdx >= 0 && rowIdx < len(rows) && colIdx >= 0 && colIdx < len(rows[rowIdx]) {
					val = rows[rowIdx][colIdx]
				}
				theme.Label(theme.Small, val, p.Text).SingleLine()
			}).Key("file-csv-table-"+key).
				Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))

		default:
			editor.View(c.Key("file-editor-"+key), fs.editorState).Grow(1).Fill()
		}
	})

	return root
}

func renderBinaryOrMediaFile(p theme.Palette, fs *filePaneState, displayPath, rootPath, key string, isRemote bool) {
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if fs.remoteURL != "" && isImagePath(displayPath) {
		ui.Column().Key("file-netimg-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(16)).Children(func() {
			netimage.Image(fs.remoteURL, netimage.Options{Fit: ui.Contain}).Grow(1).Fill()
		})
		return
	}

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if fs.imageSrc != nil {
		ui.Column().Key("file-img-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(16)).Children(func() {
			ui.Image(fs.imageSrc).Fit(ui.Contain).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).Label("Image " + filepath.Base(displayPath))
		})
		return
	}

	meta := fmt.Sprintf("%s · %d bytes", displayPath, fs.size)
	if fs.mimeType != "" {
		meta = fs.mimeType + " · " + meta
	}
	title := "Binary or media file"
	if fs.tooLargeToPreview {
		title = "Too large to preview"
	}
	theme.EmptyState("doc", title, meta, func() {
		if !isRemote && fs.path != "" && (rootPath != "" || filepath.IsAbs(fs.path)) {
			paneButton("bin-reveal-"+key, theme.ButtonSecondary, "folder", "Reveal in Finder", false).OnClick(func() {
				fullPath := fs.path
				if !filepath.IsAbs(fullPath) {
					fullPath = filepath.Join(rootPath, filepath.FromSlash(fs.path))
				}
				mygo.Shell.ShowItemInFolder(fullPath)
			})
		}
	})
}

func setPaneTabDirty(st *state.AppState, threadID, leafID, tabID string, dirty bool) {
	if st == nil || threadID == "" || leafID == "" || tabID == "" {
		return
	}
	layout := st.LayoutForThread(threadID)
	leaf := layout.Root.FindNode(leafID)
	if leaf == nil || leaf.IsSplit {
		return
	}
	for i := range leaf.Tabs {
		if leaf.Tabs[i].ID == tabID {
			leaf.Tabs[i].Dirty = dirty
			return
		}
	}
}

func fileIconName(path string, isDir bool) string {
	if isDir {
		return "folder"
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".md", ".markdown", ".txt":
		return "doc.text"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
		return "photo"
	case ".csv", ".tsv":
		return "tablecells"
	case ".json", ".yaml", ".yml", ".toml":
		return "curlybraces"
	default:
		return "doc.text"
	}
}

func isMarkdownPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".md" || ext == ".markdown" || ext == ".mdx"
}

func isCSVPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".csv" || ext == ".tsv"
}

func isImagePath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

func isLikelyBinary(data []byte) bool {
	limit := min(len(data), 512)
	for i := 0; i < limit; i++ {
		if data[i] == 0 {
			return true
		}
	}
	return false
}

// isNotFoundErr reports whether err is the hub's not_found error.
func isNotFoundErr(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound
}

// crewWorktree is a candidate root for files a crew member created.
type crewWorktree struct {
	root  string
	title string
}

// crewWorktreesFor lists the worktrees of threadID's crew and child threads on
// the same host (excluding ownRoot), most recently updated first.
func crewWorktreesFor(st *state.AppState, threadID, hostID, ownRoot string) []crewWorktree {
	if st == nil || threadID == "" {
		return nil
	}
	return collectCrewWorktrees(st.Threads, threadID, hostID, ownRoot, func(th protocol.Thread) string {
		return resolveThreadHostID(st, th.ID)
	}, nil)
}

func collectCrewWorktrees(threads []protocol.Thread, threadID, hostID, ownRoot string, resolveHost func(protocol.Thread) string, exclude map[string]bool) []crewWorktree {
	if threadID == "" {
		return nil
	}
	var crew []protocol.Thread
	for _, th := range threads {
		if th.ID == threadID || th.Archived || (th.ParentThreadID != threadID && th.CaptainID != threadID) {
			continue
		}
		root := strings.TrimSpace(th.WorktreePath)
		if root == "" || root == ownRoot || exclude[root] {
			continue
		}
		if resolveHost(th) != hostID {
			continue
		}
		crew = append(crew, th)
	}
	slices.SortStableFunc(crew, func(a, b protocol.Thread) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	out := make([]crewWorktree, 0, len(crew))
	seen := make(map[string]bool, len(crew))
	for _, th := range crew {
		root := strings.TrimSpace(th.WorktreePath)
		if seen[root] {
			continue
		}
		seen[root] = true
		title := th.Title
		if title == "" {
			title = th.ID
		}
		out = append(out, crewWorktree{root: root, title: title})
	}
	return out
}
