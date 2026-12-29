package panes

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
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
	"github.com/egoist/mygo/ui/netimage"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// --- PaneFiles (Workspace + Drive file tree with ui.Tree) ---

// filesTreeDepth is how many levels of folders the tree reads at once.
const filesTreeDepth = 4

type fileSearch struct {
	query string
	files []string
}

type filesPaneState struct {
	expanded      *ui.Set[string]
	selected      *ui.Signal[string]
	treeRev       *ui.Signal[uint64]
	filter        *ui.Signal[string]
	filterHandle  ui.Element
	showNewFile   *ui.Signal[bool]
	newFilePath   *ui.Signal[string]
	newFileHandle ui.Element

	rootPath       string
	hostID         string
	loadSeq        uint64
	retryAfterLoad bool
	loading        *ui.Signal[bool]
	loaded         *ui.Signal[bool]
	errMsg         *ui.Signal[string]

	// Workspace entries keyed by normalized relative path.
	opened   bool            // the first list has come, with all folders open
	asked    map[string]bool // folders whose content was asked for on its own
	// found has the files that the hub's search gave for a filter.
	found *ui.Signal[fileSearch]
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
		expanded:    ui.NewSet[string](),
		selected:    ui.NewSignal(""),
		treeRev:     ui.NewSignal(uint64(0)),
		filter:      ui.NewSignal(""),
		showNewFile: ui.NewSignal(false),
		newFilePath: ui.NewSignal(""),
		loading:     ui.NewSignal(false),
		loaded:      ui.NewSignal(false),
		errMsg:      ui.NewSignal(""),
		entries:     make(map[string]protocol.FileEntry),
		children:    make(map[string][]string),
		asked:       make(map[string]bool),
		found:       ui.NewSignalFunc(fileSearch{}, func(a, b fileSearch) bool { return a.query == b.query && slices.Equal(a.files, b.files) }),
	}
	m.fileTrees[key] = s
	return s
}

// SetFilesEntries seeds workspace file entries directly for a PaneFiles tab
// (useful in tests and instant optimistic updates).
func (m *Manager) SetFilesEntries(threadID, tabID, rootPath string, entries []protocol.FileEntry) {
	fs := m.filesStateFor(paneKey(threadID, tabID))
	fs.rootPath = rootPath
	fs.loaded.Set(true)
	fs.loading.Set(false)
	fs.errMsg.Set("")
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
	// All folders open with the first list. After that they stay as the user
	// left them.
	first := !fs.opened && len(fs.entries) > 0
	fs.opened = fs.opened || first
	for parent, kids := range fs.children {
		sortPaths(kids)
		fs.children[parent] = kids
		if first && fs.entries[parent].IsDir {
			fs.expanded.Add(parent)
		}
	}
	fs.treeRev.Set(fs.treeRev.Peek() + 1)
}

func (m *Manager) loadFilesTree(c *ui.Context, st *state.AppState, fs *filesPaneState, hostID, rootPath string) {
	if fs.loading.Peek() {
		return
	}
	fs.loading.Set(true)
	fs.retryAfterLoad = false
	fs.loadSeq++
	seq := fs.loadSeq
	fs.errMsg.Set("")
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
				Depth:    filesTreeDepth,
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

		m.postUICtx(c, st, func() {
			if seq != fs.loadSeq {
				return
			}
			fs.loading.Set(false)
			retry := fs.retryAfterLoad
			fs.retryAfterLoad = false
			if retry {
				if st == nil || !st.BoatHostStatus(fs.hostID).DeferReads {
					m.loadFilesTree(c, st, fs, fs.hostID, fs.rootPath)
				}
				return
			}
			if loadErr != nil {
				fs.errMsg.Set(fileErrText(loadErr))
				return
			}
			fs.loaded.Set(true)
			clear(fs.asked)
			fs.rebuildTree(entries)
			m.loadFolders(c, st, fs)
			if q := strings.ToLower(strings.TrimSpace(fs.filter.Peek())); q != "" {
				m.searchFiles(c, st, fs, q)
			}
		})
	}()
}

// loadFolders asks for what is in folders that were opened below the four
// levels that loadFilesTree reads.
func (m *Manager) loadFolders(c *ui.Context, st *state.AppState, fs *filesPaneState) {
	backend := st.Backend
	if backend == nil || fs.rootPath == "" || (st != nil && st.BoatHostStatus(fs.hostID).DeferReads) {
		return
	}
	seq := fs.loadSeq
	hostID := fs.hostID
	root := fs.rootPath
	for _, dir := range fs.expanded.Keys() {
		if e, ok := fs.entries[dir]; !ok || !e.IsDir || len(fs.children[dir]) > 0 || fs.asked[dir] || strings.Count(dir, "/") < filesTreeDepth-1 {
			continue
		}
		fs.asked[dir] = true
		params := protocol.FSListParams{HostID: hostID, RootPath: root, RelPath: dir, Depth: 1}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var res protocol.FSListResult
			err := backend.Call(ctx, protocol.MethodFSList, params, &res)
			m.postUICtx(c, st, func() {
				if fs.loadSeq != seq || fs.hostID != hostID || fs.rootPath != root {
					return
				}
				if err != nil {
					delete(fs.asked, dir)
					fs.errMsg.Set(fileErrText(err))
					return
				}
				all := slices.Collect(maps.Values(fs.entries))
				fs.rebuildTree(append(all, res.Entries...))
				m.loadFolders(c, st, fs)
			})
		}()
	}
}

// searchFiles asks the hub for files that match the filter, as the tree has
// only the upper levels.
func (m *Manager) searchFiles(c *ui.Context, st *state.AppState, fs *filesPaneState, query string) {
	backend := st.Backend
	if backend == nil || fs.rootPath == "" || query == "" || (st != nil && st.BoatHostStatus(fs.hostID).DeferReads) {
		return
	}
	seq := fs.loadSeq
	hostID := fs.hostID
	root := fs.rootPath
	params := protocol.SearchFilesParams{HostID: hostID, RootPath: root, Query: query, Limit: 200}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var res protocol.SearchResult
		if err := backend.Call(ctx, protocol.MethodSearchFiles, params, &res); err != nil {
			return
		}
		m.postUICtx(c, st, func() {
			if fs.loadSeq == seq && fs.hostID == hostID && fs.rootPath == root && strings.ToLower(strings.TrimSpace(fs.filter.Peek())) == query {
				fs.found.Set(fileSearch{query, res.Files})
			}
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
	key := paneKey(threadID, tab.ID)
	fs := m.filesStateFor(key)

	type filesTargetKey struct {
		rootPath string
		hostID   string
		deferred bool
		rev      uint64
	}
	ui.Watch(func() filesTargetKey {
		rev := st.Track(state.DomainThreads, state.DomainData)
		hostID := resolveThreadHostID(st, threadID)
		return filesTargetKey{
			rootPath: workspaceRootForThread(st, threadID),
			hostID:   hostID,
			deferred: st != nil && st.BoatHostStatus(hostID).DeferReads,
			rev:      rev,
		}
	}, func(cur, prev filesTargetKey) {
		if fs.rootPath == "" && cur.rootPath != "" {
			fs.rootPath = cur.rootPath
		}
		rootChanged := cur.rootPath != "" && fs.rootPath != cur.rootPath
		hostChanged := cur.hostID != fs.hostID && (cur.hostID != "" || fs.hostID != "")
		if rootChanged || hostChanged {
			fs.hostID = cur.hostID
			fs.rootPath = cur.rootPath
			fs.loadSeq++
			fs.retryAfterLoad = false
			fs.loading.Set(false)
			fs.loaded.Set(false)
			fs.errMsg.Set("")
			fs.opened = false
			clear(fs.asked)
			fs.expanded.Clear()
			fs.found.Set(fileSearch{})
			fs.rebuildTree(nil)
		}
		if cur.deferred {
			if fs.errMsg.Peek() != "" {
				fs.errMsg.Set("")
				fs.loaded.Set(false)
			}
			return
		}
		wokeFromError := prev.deferred && fs.errMsg.Peek() != ""
		if fs.loading.Peek() {
			if prev.deferred {
				fs.retryAfterLoad = true
			}
			return
		}
		if (!fs.loaded.Peek() && fs.errMsg.Peek() == "") || wokeFromError || rootChanged || hostChanged {
			m.loadFilesTree(c, st, fs, cur.hostID, cur.rootPath)
		} else if prev.deferred {
			fs.loadSeq++
			clear(fs.asked)
			m.loadFolders(c, st, fs)
			if q := strings.ToLower(strings.TrimSpace(fs.filter.Peek())); q != "" && fs.found.Peek().query != q {
				m.searchFiles(c, st, fs, q)
			}
		}
	})

	isRemoteMemo := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		hostID := resolveThreadHostID(st, threadID)
		return st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())
	})

	root := ui.Column().Key("pane-files-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	root.Children(func() {
		// Top toolbar: live filter + New File + Refresh + (local only) Finder + External Editor
		paneToolbar("files-bar-"+key, func() {
			filter := ui.Row().Key("files-filter-box-"+key).Style(style.Grow(1), style.Align(style.Center), style.Gap(theme.Space6))
			theme.FieldFrame(filter, theme.Current(), theme.SizeCompact).Children(func() {
				theme.Icon("magnifyingglass", 12, style.Palette.TextMuted)
				inp := theme.Field(fs.filter, theme.FieldSpec{Size: theme.SizeCompact, Bare: true}).
					Placeholder("Filter files...")
				inp.Key("files-filter-"+key).
					Ref(&fs.filterHandle).
					Style(style.Grow(1))
			})

			ui.DynamicOn(fs.showNewFile.Get, func(open bool) {
				paneIconButton("files-new-"+key, "plus", "New", open).OnClick(func() {
					next := !fs.showNewFile.Peek()
					fs.showNewFile.Set(next)
					if next {
						ui.Flush()
						fs.newFileHandle.Focus()
					}
				})
			})
			paneIconButton("files-refresh-"+key, "arrow.clockwise", "Refresh file tree", false).
				OnClick(func() {
					m.loadFilesTree(c, st, fs, resolveThreadHostID(st, threadID), workspaceRootForThread(st, threadID))
				})
			ui.Show(func() bool { return !isRemoteMemo.Get() }, func() {
				paneIconButton("files-finder-"+key, "folder", "Reveal in Finder", false).
					OnClick(func() {
						target := selectedAbsPath(fs, workspaceRootForThread(st, threadID))
						if target != "" {
							mygo.Shell.ShowItemInFolder(target)
						} else {
							st.PushToast(state.ToastInfo, "Reveal in Finder", "No local workspace path available.")
						}
					})
				paneIconButton("files-ext-"+key, "arrow.up.forward.square", "Open in External Editor", false).
					OnClick(func() {
						target := selectedAbsPath(fs, workspaceRootForThread(st, threadID))
						if target == "" {
							return
						}
						if m.OnOpenExternalEditor != nil {
							m.OnOpenExternalEditor(target)
						} else {
							_ = mygo.Shell.OpenPath(target)
						}
					})
			})
		})
		theme.Divider()

		// Optional inline New File bar
		ui.Show(fs.showNewFile, func() {
			ui.Row().Key("files-new-row-"+key).
				Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space8), style.Gap(theme.Space6), style.Align(style.Center)).
				Children(func() {
					createFn := func() {
						rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(fs.newFilePath.Peek())), "/")
						if rel == "" {
							return
						}
						fs.newFilePath.Set("")
						fs.showNewFile.Set(false)
						rootPath := workspaceRootForThread(st, threadID)
						hostID := resolveThreadHostID(st, threadID)
						isRemote := st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())
						if st.Backend != nil && rootPath != "" {
							call := state.PinCall(st.Backend)
							isBoat := hostID != "" && st.BoatHostStatus(hostID).Label != ""
							needsWake := isBoat && st.BoatHostStatus(hostID).DeferReads
							wakeTimeout := st.MessageTimeout(threadID, 20*time.Second)
							epoch := st.HubEpoch()
							go func() {
								var connected protocol.Host
								var err error
								wakeHost := func() error {
									ctx, cancel := context.WithTimeout(context.Background(), wakeTimeout)
									defer cancel()
									return call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: hostID}, &connected)
								}
								if needsWake {
									err = wakeHost()
								}
								// The tree shows a few levels only, so the name may be
								// taken without the user seeing it. Ask first, as an
								// older daemon doesn't know CreateOnly.
								exists := true
								if err == nil {
									err = call(context.Background(), protocol.MethodFSStat, protocol.FSPathParams{
										HostID: hostID, RootPath: rootPath, RelPath: rel,
									}, nil)
									if err != nil && isBoat && !needsWake && strings.Contains(err.Error(), "Boat machine is asleep") {
										if err = wakeHost(); err == nil {
											err = call(context.Background(), protocol.MethodFSStat, protocol.FSPathParams{
												HostID: hostID, RootPath: rootPath, RelPath: rel,
											}, nil)
										}
									}
									if isNotFoundErr(err) {
										exists = false
										err = call(context.Background(), protocol.MethodFSWrite, protocol.FSWriteParams{
											HostID:     hostID,
											RootPath:   rootPath,
											RelPath:    rel,
											CreateOnly: true,
										}, nil)
									}
								}
								m.postUICtx(c, st, func() {
									if st.HubEpoch() != epoch {
										return
									}
									if connected.ID != "" {
										st.UpsertHost(connected)
									}
									if exists && err == nil {
										st.PushToast(state.ToastInfo, "This file is there already", rel)
									}
									if err != nil && (isRemote || !errors.Is(err, state.ErrBackendUnavailable)) {
										st.PushToast(state.ToastError, "Create file failed", fileErrText(err))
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
					inp := theme.Field(fs.newFilePath, theme.FieldSpec{Size: theme.SizeCompact, Mono: true}).
						Placeholder("path/to/file.go").
						OnSubmit(createFn)
					inp.Key("files-new-in-"+key).
						Ref(&fs.newFileHandle).
						Label("New file path").
						Style(style.Grow(1))
					paneButton("files-new-ok-"+key, theme.ButtonPrimary, "checkmark", "Create", false).OnClick(createFn)
				})
			theme.Divider()
		})

		ui.Show(func() bool { return fs.errMsg.Get() != "" }, func() {
			paneErrorBanner(fs.errMsg)
		})

		ui.Watch(func() string {
			_ = fs.treeRev.Get()
			return strings.Join(fs.expanded.Keys(), "\x00")
		}, func(_, _ string) { m.loadFolders(c, st, fs) })
		ui.Watch(func() string { return strings.ToLower(strings.TrimSpace(fs.filter.Get())) }, func(q, _ string) {
			m.searchFiles(c, st, fs, q)
		})

		// Compute filtered roots/children when a live filter is typed, else show empty state or persistent ui.Tree.
		ui.DynamicOn(func() string {
			q := strings.ToLower(strings.TrimSpace(fs.filter.Get()))
			if q != "" {
				_ = fs.treeRev.Get()
				return fmt.Sprintf("filter%d:%s", len(fs.found.Get().files), q)
			}
			_ = fs.treeRev.Get()
			if len(fs.roots) == 0 && !fs.loading.Get() {
				return "empty"
			}
			return "tree"
		}, func(mode string) {
			if strings.HasPrefix(mode, "filter") {
				_, filterQ, _ := strings.Cut(mode, ":")
				var matches []string
				for path, e := range fs.entries {
					if !e.IsDir && strings.Contains(strings.ToLower(path), filterQ) {
						matches = append(matches, path)
					}
				}
				if found := fs.found.Peek(); found.query == filterQ {
					matches = append(matches, found.files...)
				}
				slices.Sort(matches)
				matches = slices.Compact(matches)
				if len(matches) == 0 {
					theme.EmptyState("magnifyingglass", "No matching files", "No workspace files match \""+fs.filter.Peek()+"\".", nil)
					return
				}
				ui.ScrollView().Key("files-filtered-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space4)).Children(func() {
					for _, path := range matches {
						rel := path
						entry := fs.entries[rel]
						row := theme.ListRow("ff-"+key+"-"+rel, theme.ListRowSpec{Height: theme.RowHeightTree}).Style(style.Gap(theme.Space6))
						row.OnClick(func() {
							m.openFileTab(st, threadID, leafID, rel, 0)
						})
						row.Children(func() {
							theme.Icon(fileIconName(rel, false), theme.IconControl, style.Palette.TextMuted)
							theme.Label(theme.Body, rel, style.Color{}).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))
							if entry.GitStatus != "" {
								renderGitStatusBadge(entry.GitStatus)
							}
						})
					}
				})
				return
			}

			if mode == "empty" {
				theme.EmptyState("folder", "Workspace files", "No files loaded for this workspace yet.", func() {
					paneButton("files-empty-ref-"+key, theme.ButtonSecondary, "arrow.clockwise", "Refresh", false).OnClick(func() {
						m.loadFilesTree(c, st, fs, resolveThreadHostID(st, threadID), workspaceRootForThread(st, threadID))
					})
				})
				return
			}

			// The workspace tree: 26px rows, a hairline guide per level, and
			// the row's icon in the rank of its name.
			tree := ui.Tree(
				func() []string {
					_ = fs.treeRev.Get()
					return fs.roots
				},
				func(path string) string { return path },
				func(path string) []string {
					e, ok := fs.entries[path]
					if !ok || !e.IsDir {
						return nil
					}
					kids := fs.children[path]
					if kids == nil {
						return []string{}
					}
					return kids
				},
				func(path string, r ui.TreeRow) {
					rel := path
					entry := fs.entries[rel]
					row := ui.Row().Key("file-row-"+key+"-"+rel).
						Style(style.Grow(1), style.Height(theme.RowHeightTree), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space6, 0, theme.Space2))
					row.OnClick(func() {
						if entry.IsDir {
							r.Toggle()
							return
						}
						m.openFileTab(st, threadID, leafID, rel, 0)
					})
					row.Children(func() {
						theme.Icon(fileIconName(rel, entry.IsDir), theme.IconControl, style.Palette.TextMuted)
						dynLabel(theme.Body, entry.Name, func(p theme.Palette) style.Color {
							if r.Selected() {
								return p.Text
							}
							return p.TextSecondary
						}).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))
						if entry.GitStatus != "" {
							renderGitStatusBadge(entry.GitStatus)
						}
					})
				},
			).
				Expanded(fs.expanded).
				Indent(14).
				Select(fs.selected).
				RowHeight(theme.RowHeightTree).
				Prefix(func(r ui.TreeRow) {
					for range r.Depth() {
						ui.Box().Style(style.Width(14), style.Height(theme.RowHeightTree), style.NoShrink(true)).Draw(func(pt *ui.Painter, b ui.Rect) {
							x := b.X + b.W/2
							pt.Line(x, b.Y, x, b.Y+b.H, theme.HairlineWidth, theme.Current().Hairline)
						})
					}
					arrow := r.Arrow().Style(style.Width(18), style.Height(theme.RowHeightTree), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true))
					if r.HasChildren() {
						arrow.Children(func() {
							theme.Icon("chevron.right", 9, style.Palette.TextMuted).
								Style(style.Dynamic(func() style.Attr {
									if r.Expanded() {
										return style.Rotate(90)
									}
									return style.Rotate(0)
								}))
						})
					}
				}).
				Style(style.Grow(1), style.Width(style.Fill))
			tree.Key("files-outline-" + key)
		})

		// Optional Drive volumes footer strip
		ui.Show(func() bool {
			_ = st.Track(state.DomainData)
			return len(st.DriveVolumes) > 0
		}, func() {
			theme.Divider()
			ui.Column().Key("files-drive-foot-"+key).
				Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8, theme.Space8, theme.Space8), style.Gap(theme.Space2), style.NoShrink(true)).
				Children(func() {
					ui.Dynamic(func() {
						_ = st.Track(state.DomainData)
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
				})
		})
	})

	return root
}

func selectedAbsPath(fs *filesPaneState, rootPath string) string {
	if rootPath == "" {
		return ""
	}
	if rel := fs.selected.Peek(); rel != "" {
		return filepath.Join(rootPath, filepath.FromSlash(rel))
	}
	return rootPath
}

// renderGitStatusBadge shows a git status letter in its tone's ink, in a
// fixed column so the letters line up down the tree.
func renderGitStatusBadge(status string) {
	theme.Tabular(dynLabel(theme.SmallStrong, status, func(p theme.Palette) style.Color {
		switch status {
		case "M":
			return p.WarningInk
		case "A", "?":
			return p.SuccessInk
		case "D":
			return p.DangerInk
		}
		return p.TextMuted
	})).Style(style.Width(14), style.TextAlign(style.Center), style.NoShrink(true))
}

// --- PaneFile / PaneDriveFile / PaneAttachment (Code editor, Markdown preview, CSV table, Image/Binary) ---

type fileViewMode int

const (
	fileViewCode fileViewMode = iota
	fileViewPreview
	fileViewTable
)

type csvTableRow struct {
	id    int
	cells []string
}

type filePaneState struct {
	path     string
	rootPath string // root the file was actually read from (and is saved to)
	// threadRoot is the thread's own workspace root the tab was loaded for;
	// reloads key off it, since rootPath may point at a crew worktree.
	threadRoot string
	cutOff *ui.Signal[bool] // only the beginning of a long file is here
	// fromCrew names the crew thread whose worktree the file came from when it
	// wasn't found in the thread's own workspace.
	fromCrew    *ui.Signal[string]
	hostID         string
	volumeID       string
	kind           state.PaneKind
	loadSeq        uint64
	retryAfterLoad bool
	loading        *ui.Signal[bool]
	loaded      *ui.Signal[bool]
	saving      *ui.Signal[bool]
	errMsg      *ui.Signal[string]
	sha256      string
	mimeType    string
	fileKind    *ui.Signal[string] // "text" | "binary"
	size        int64
	remoteURL   string
	viewMode    *ui.Signal[fileViewMode]
	modeSeg     *ui.Signal[int] // the Code/Preview or Raw/Table segment, mirrored from viewMode
	pendingLine int
	contentRev  *ui.Signal[uint64]
	dirty       *ui.Signal[bool]

	editorState    *editor.State
	csvRows        [][]string
	csvHeaders     []string
	csvSort        *ui.Signal[ui.SortOrder]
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
		cutOff:   ui.NewSignal(false),
		fromCrew:   ui.NewSignal(""),
		loading:    ui.NewSignal(false),
		loaded:     ui.NewSignal(false),
		saving:     ui.NewSignal(false),
		errMsg:     ui.NewSignal(""),
		fileKind:   ui.NewSignal(""),
		viewMode:   ui.NewSignal(fileViewCode),
		modeSeg:    ui.NewSignal(0),
		contentRev: ui.NewSignal(uint64(0)),
		dirty:      ui.NewSignal(false),
		csvSort:    ui.NewSignal(ui.SortOrder{}),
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
	fs.fileKind.Set("text")
	fs.sha256 = sha
	fs.size = int64(len(content))
	fs.loaded.Set(true)
	fs.loading.Set(false)
	fs.errMsg.Set("")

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
		fs.viewMode.Set(fileViewTable)
		fs.modeSeg.Set(1)
	} else {
		fs.viewMode.Set(fileViewCode)
		fs.modeSeg.Set(0)
	}

	fs.editorState.Refresh()
	if fs.pendingLine > 0 {
		fs.editorState.GoTo(editor.Pos{Line: max(0, fs.pendingLine-1), Col: 0})
		fs.pendingLine = 0
	}
	fs.dirty.Set(false)
	fs.contentRev.Set(fs.contentRev.Peek() + 1)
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
		fs.csvSort.Set(ui.SortOrder{})
		return
	}
	fs.csvHeaders = records[0]
	fs.csvRows = records[1:]
	fs.csvSort.Set(ui.SortOrder{})
}

func (fs *filePaneState) sortedCSVRows(order ui.SortOrder) []csvTableRow {
	if len(fs.csvRows) == 0 {
		return nil
	}
	out := make([]csvTableRow, len(fs.csvRows))
	for i, row := range fs.csvRows {
		out[i] = csvTableRow{id: i, cells: row}
	}

	colIdx := -1
	if strings.HasPrefix(order.Column, "col-") {
		if parsed, err := strconv.Atoi(strings.TrimPrefix(order.Column, "col-")); err == nil && parsed >= 0 && parsed < len(fs.csvHeaders) {
			colIdx = parsed
		}
	} else if order.Column != "" {
		for i, h := range fs.csvHeaders {
			if strings.TrimSpace(h) == order.Column {
				colIdx = i
				break
			}
		}
	}

	if colIdx >= 0 {
		desc := order.Descending
		slices.SortStableFunc(out, func(a, b csvTableRow) int {
			var va, vb string
			if colIdx < len(a.cells) {
				va = strings.TrimSpace(a.cells[colIdx])
			}
			if colIdx < len(b.cells) {
				vb = strings.TrimSpace(b.cells[colIdx])
			}
			cmp := compareCSVCells(va, vb)
			if desc {
				return -cmp
			}
			return cmp
		})
	}
	return out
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

func (m *Manager) loadFileContent(c *ui.Context, st *state.AppState, fs *filePaneState, threadID string, tab state.PaneTab, hostID, rootPath string) {
	if fs.loading.Peek() {
		return
	}
	fs.loading.Set(true)
	fs.retryAfterLoad = false
	fs.loadSeq++
	seq := fs.loadSeq
	fs.errMsg.Set("")
	fs.path = tab.Path
	fs.rootPath = rootPath
	fs.threadRoot = rootPath
	fs.fromCrew.Set("")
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
	buf := fs.editorState.Buffer
	version := buf.Version()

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
			if err != nil && (isRemote || !errors.Is(err, state.ErrBackendUnavailable)) {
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
		} else if isRemote && tab.Path != "" {
			loadErr = state.ErrBackendUnavailable
		}

		// Local disk fallback if backend is stubbed and local path exists (never for remote/sandbox hosts).
		if !isRemote && tab.Kind != state.PaneDriveFile && tab.Kind != state.PaneAttachment && fc.Content == "" && fc.Base64 == "" && loadErr == nil && rootPath != "" && tab.Path != "" {
			abs := filepath.Join(rootPath, filepath.FromSlash(tab.Path))
			if data, err := os.ReadFile(abs); err == nil {
				fc, raw = fileContentFromBytes(tab.Path, data), data
				// With it, saving notices that the file changed meanwhile.
				sum := sha256.Sum256(data)
				fc.SHA256 = hex.EncodeToString(sum[:])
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

		m.postUICtx(c, st, func() {
			if seq != fs.loadSeq {
				return
			}
			fs.loading.Set(false)
			retry := fs.retryAfterLoad
			fs.retryAfterLoad = false
			if retry {
				if st == nil || !st.BoatHostStatus(fs.hostID).DeferReads {
					m.loadFileContent(c, st, fs, threadID, tab, fs.hostID, fs.threadRoot)
				}
				return
			}
			if loadErr != nil {
				fs.errMsg.Set(fileErrText(loadErr))
				return
			}
			fs.loaded.Set(true)
			fs.rootPath = readRoot
			fs.fromCrew.Set(fromCrew)
			if fs.editorState.Buffer == buf && buf.Version() != version && buf.Modified() {
				fs.errMsg.Set("The file was read again, but you typed meanwhile, so your text stays.")
				return
			}
			fs.mimeType = fc.MimeType
			fs.size = fc.Size
			if binary {
				fs.fileKind.Set("binary")
				fs.sha256 = fc.SHA256
				fs.imageSrc = img
				fs.tooLargeToPreview = fc.Truncated
				fs.contentRev.Set(fs.contentRev.Peek() + 1)
				return
			}
			fs.imageSrc = nil
			fs.cutOff.Set(fc.Truncated)
			fs.editorState.ReadOnly = fc.Truncated || tab.Kind == state.PaneAttachment
			// Detect the language (and Markdown/CSV) by name, but keep fs.path
			// on tab.Path so the pane doesn't see a path change and reload.
			fs.applyLoadedText(name, fc.Content, "", fc.SHA256)
			fs.path = tab.Path
		})
	}()
}

func (m *Manager) saveFileContent(c *ui.Context, st *state.AppState, threadID, leafID, tabID string, fs *filePaneState) {
	if !fs.loaded.Peek() || fs.saving.Peek() || fs.cutOff.Peek() || fs.editorState == nil || fs.editorState.Buffer == nil {
		return
	}
	// What is typed while the file is being saved isn't in it.
	buf := fs.editorState.Buffer
	sent := buf.Snapshot()
	// Each line with its own end, which String() writes as "\n" for all.
	var text strings.Builder
	_, _ = buf.WriteTo(&text)
	content := text.String()
	fs.saving.Set(true)
	fs.errMsg.Set("")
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

		m.postUICtx(c, st, func() {
			fs.saving.Set(false)
			if saveErr != nil {
				fs.errMsg.Set(fileErrText(saveErr))
				st.PushToast(state.ToastError, "Save failed", fileErrText(saveErr))
				return
			}
			if newSHA != "" {
				fs.sha256 = newSHA
			}
			buf.MarkSavedAt(sent)
			dirty := fs.editorState.Buffer.Modified()
			fs.editorState.Refresh()
			fs.dirty.Set(dirty)
			setPaneTabDirty(st, threadID, leafID, tabID, dirty)
			st.PushToast(state.ToastSuccess, "Saved", filepath.Base(relPath))
		})
	}()
}

func (m *Manager) renderFile(st *state.AppState, threadID string, tab state.PaneTab, leafID string, active bool) ui.Element {
	m.ensureMarkdownOpts(st)
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	fs := m.fileStateFor(key)
	if st != nil {
		if line := st.TakePendingFileLine(threadID, tab.ID); line > 0 {
			fs.pendingLine = line
			if fs.editorState != nil && fs.loaded.Peek() {
				fs.editorState.GoTo(editor.Pos{Line: max(0, line-1), Col: 0})
				fs.pendingLine = 0
			}
		}
	}
	scroll := m.scrollFor(key)

	type fileTargetKey struct {
		rootPath string
		hostID   string
		deferred bool
		fontSize float32
	}
	ui.Watch(func() fileTargetKey {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainTheme)
		fontSize := st.Preferences.CodeFontSize
		if fontSize <= 0 {
			fontSize = 13
		}
		hostID := resolveThreadHostID(st, threadID)
		return fileTargetKey{
			rootPath: workspaceRootForThread(st, threadID),
			hostID:   hostID,
			deferred: tab.Kind != state.PaneDriveFile && tab.Kind != state.PaneAttachment && st != nil && st.BoatHostStatus(hostID).DeferReads,
			fontSize: fontSize,
		}
	}, func(cur, prev fileTargetKey) {
		if fs.rootPath == "" && cur.rootPath != "" {
			fs.rootPath = cur.rootPath
		}
		if fs.threadRoot == "" {
			fs.threadRoot = fs.rootPath
		}
		if fs.hostID == "" && !fs.loaded.Peek() && cur.hostID != "" {
			fs.hostID = cur.hostID
		}
		pathChanged := tab.Path != "" && fs.path != "" && fs.path != tab.Path
		rootChanged := cur.rootPath != "" && fs.threadRoot != "" && fs.threadRoot != cur.rootPath
		hostChanged := cur.hostID != fs.hostID && (cur.hostID != "" || fs.hostID != "")
		if pathChanged || rootChanged || hostChanged {
			fs.hostID = cur.hostID
			fs.threadRoot = cur.rootPath
			fs.sha256 = ""
			fs.loadSeq++
			fs.retryAfterLoad = false
			fs.loading.Set(false)
			fs.loaded.Set(false)
			fs.errMsg.Set("")
			fs.cutOff.Set(false)
			fs.fromCrew.Set("")
			fs.fileKind.Set("text")
			if fs.editorState != nil {
				buf := editor.NewBuffer("")
				buf.MarkSaved()
				fs.editorState.Buffer = buf
				fs.editorState.DiffBase = nil
				fs.editorState.ReadOnly = true
				fs.editorState.Refresh()
			}
			fs.dirty.Set(false)
			fs.contentRev.Set(fs.contentRev.Peek() + 1)
		}
		if fs.editorState != nil {
			fs.editorState.Font = editor.Font{Family: "monospace", Size: cur.fontSize}
			fs.editorState.ReadOnly = !fs.loaded.Peek() || fs.cutOff.Peek() || tab.Kind == state.PaneAttachment
			fs.editorState.Refresh()
		}
		if cur.deferred {
			if fs.errMsg.Peek() != "" {
				fs.errMsg.Set("")
				fs.loaded.Set(false)
			}
			return
		}
		wokeFromError := prev.deferred && fs.errMsg.Peek() != ""
		if fs.loading.Peek() {
			if prev.deferred {
				fs.retryAfterLoad = true
			}
			return
		}
		if (!fs.loaded.Peek() && fs.errMsg.Peek() == "") || wokeFromError || pathChanged || rootChanged || hostChanged {
			if strings.HasPrefix(tab.Path, "http://") || strings.HasPrefix(tab.Path, "https://") {
				fs.path = tab.Path
				fs.remoteURL = tab.Path
				fs.fileKind.Set("binary")
				fs.loaded.Set(true)
			} else {
				m.loadFileContent(c, st, fs, threadID, tab, cur.hostID, cur.rootPath)
			}
		}
	})

	isRemoteMemo := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		hostID := resolveThreadHostID(st, threadID)
		return st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())
	})
	boatStatusMemo := ui.NewMemo(func() state.BoatStatus {
		if tab.Kind == state.PaneDriveFile || tab.Kind == state.PaneAttachment || st == nil {
			return state.BoatStatus{}
		}
		_ = st.Track(state.DomainThreads, state.DomainData)
		return st.BoatHostStatus(resolveThreadHostID(st, threadID))
	})

	ui.Watch(func() bool {
		_ = fs.contentRev.Get()
		if fs.editorState == nil || fs.editorState.Buffer == nil {
			return false
		}
		_ = fs.editorState.Version()
		return fs.editorState.Buffer.Modified()
	}, func(dirty, _ bool) {
		fs.dirty.Set(dirty)
		setPaneTabDirty(st, threadID, leafID, tab.ID, dirty)
	})

	root := ui.Column().Key("pane-file-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	// Scoped Cmd+S save shortcut when this file pane is active.
	if tab.Kind != state.PaneAttachment {
		activePane := activePaneMemo(st, threadID, leafID, active)
		ui.Show(func() bool { return activePane.Get() && fs.loaded.Get() && fs.fileKind.Get() != "binary" && !fs.cutOff.Get() }, func() {
			ui.Shortcut(ui.Cmd, ui.KeyS, func() {
				m.saveFileContent(c, st, threadID, leafID, tab.ID, fs)
			})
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
	// Mermaid files preview as their diagram, through the Markdown view.
	isMermaid := isMermaidPath(displayPath)
	isMD := isMarkdownPath(displayPath) || isMermaid
	isCSV := isCSVPath(displayPath)

	if isMD || isCSV {
		seg := 0
		if fs.viewMode.Peek() != fileViewCode {
			seg = 1
		}
		fs.modeSeg.Set(seg)
		ui.Watch(fs.modeSeg.Get, func(v, _ int) {
			if v == 0 {
				fs.viewMode.Set(fileViewCode)
				return
			}
			if isCSV {
				if fs.editorState != nil && fs.editorState.Buffer != nil {
					fs.parseCSV(fs.editorState.Buffer.String())
				}
				fs.viewMode.Set(fileViewTable)
			} else {
				fs.viewMode.Set(fileViewPreview)
			}
		})
	}

	root.Children(func() {
		paneFileHeader("file-bar-"+key, displayPath, func() {
			ui.Show(fs.dirty, func() {
				theme.TonalChip(theme.ToneWarning, "Modified")
			})
			ui.Show(fs.saving, func() {
				theme.Spinner(12, style.Palette.Accent)
			})

			if isMD {
				theme.SegmentedItems(fs.modeSeg, theme.SizeCompact,
					theme.SegmentedItem{Label: "Code"}, theme.SegmentedItem{Label: "Preview"}).
					Key("file-md-mode-" + key)
			}
			if isCSV {
				theme.SegmentedItems(fs.modeSeg, theme.SizeCompact,
					theme.SegmentedItem{Label: "Raw"}, theme.SegmentedItem{Label: "Table"}).
					Key("file-csv-mode-" + key)
			}

			ui.Show(func() bool { return fs.loaded.Get() && fs.fileKind.Get() != "binary" && !fs.cutOff.Get() && tab.Kind != state.PaneAttachment }, func() {
				ui.DynamicOn(fs.dirty.Get, func(dirty bool) {
					variant := theme.ButtonGhost
					if dirty {
						variant = theme.ButtonPrimary
					}
					paneButton("file-save-"+key, variant, "square.and.arrow.down", "Save", false).OnClick(func() {
						m.saveFileContent(c, st, threadID, leafID, tab.ID, fs)
					})
				})
			})
			paneIconButton("file-reload-"+key, "arrow.clockwise", "Reload file", false).
				OnClick(func() {
					if !fs.loaded.Peek() && boatStatusMemo.Peek().DeferReads {
						return
					}
					reload := func() {
						fs.loaded.Set(false)
						m.loadFileContent(c, st, fs, threadID, tab, resolveThreadHostID(st, threadID), workspaceRootForThread(st, threadID))
					}
					if !fs.dirty.Peek() {
						reload()
						return
					}
					st.Confirm(fmt.Sprintf("Reload %q?", filepath.Base(tab.Path)), "What you changed since the last save is lost.", "Reload", reload)
				})
		})

		ui.DynamicOn(func() string {
			if e := fs.errMsg.Get(); e != "" {
				return "err:" + e
			}
			if fs.cutOff.Get() {
				return "cut"
			}
			if fc := fs.fromCrew.Get(); fc != "" {
				return "crew:" + fc
			}
			return ""
		}, func(banner string) {
			if strings.HasPrefix(banner, "err:") {
				paneErrorBanner(strings.TrimPrefix(banner, "err:"))
			} else if banner == "cut" {
				ui.Row().Key("file-cut-"+key).Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12)).Children(func() {
					theme.Label(theme.Small, "This file is too long to show whole. This is its beginning, and it can't be edited here.", style.Color{})
				})
			} else if strings.HasPrefix(banner, "crew:") {
				ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12)).Children(func() {
					theme.Label(theme.Small, "From crew worktree: "+strings.TrimPrefix(banner, "crew:"), style.Color{})
				})
			}
		})

		type fileBodyKey struct {
			mode       string
			label      string
			detail     string
			contentRev uint64
		}
		ui.DynamicOn(func() fileBodyKey {
			if !fs.loaded.Get() {
				if fs.loading.Get() {
					return fileBodyKey{mode: "loading"}
				}
				if bs := boatStatusMemo.Get(); bs.DeferReads {
					return fileBodyKey{mode: "waiting", label: bs.Label, detail: bs.Detail}
				}
				if e := fs.errMsg.Get(); e != "" {
					return fileBodyKey{mode: "error", detail: e}
				}
				return fileBodyKey{mode: "loading"}
			}
			if fs.fileKind.Get() == "binary" {
				return fileBodyKey{mode: "binary", contentRev: fs.contentRev.Get()}
			}
			vm := fs.viewMode.Get()
			if isMD && vm == fileViewPreview {
				return fileBodyKey{mode: "md-preview"}
			}
			if isCSV && vm == fileViewTable {
				// Re-check headers when content loads.
				rev := fs.contentRev.Get()
				if len(fs.csvHeaders) > 0 {
					return fileBodyKey{mode: "csv-table", contentRev: rev}
				}
			}
			return fileBodyKey{mode: "code"}
		}, func(bk fileBodyKey) {
			switch bk.mode {
			case "loading":
				ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(theme.Space8)).Children(func() {
					theme.Spinner(theme.IconEmpty, style.Palette.Accent)
					theme.Label(theme.Small, "Loading "+filepath.Base(displayPath)+"...", style.Color{})
				})

			case "waiting":
				title := "Machine is sleeping"
				switch bk.label {
				case "Sleeping", "Waking", "Connecting", "Going to sleep":
					title = "Machine is " + strings.ToLower(bk.label)
				case "":
				default:
					title = "Machine " + strings.ToLower(bk.label)
				}
				detail := bk.detail
				if detail == "" {
					detail = "Wake the machine to load " + filepath.Base(displayPath) + "."
				}
				icon := "moon.zzz"
				if bk.label == "Waking" || bk.label == "Connecting" {
					icon = "cloud"
				}
				theme.EmptyState(icon, title, detail, nil)

			case "error":
				theme.EmptyState("exclamationmark.triangle", "Could not load "+filepath.Base(displayPath), bk.detail, func() {
					paneButton("file-err-retry-"+key, theme.ButtonSecondary, "arrow.clockwise", "Retry", false).OnClick(func() {
						fs.errMsg.Set("")
						m.loadFileContent(c, st, fs, threadID, tab, resolveThreadHostID(st, threadID), workspaceRootForThread(st, threadID))
					})
				})

			case "binary":
				renderBinaryOrMediaFile(fs, displayPath, key, isRemoteMemo.Peek())

			case "md-preview":
				src := func() string {
					_ = fs.contentRev.Get()
					text := ""
					if fs.editorState != nil && fs.editorState.Buffer != nil {
						_ = fs.editorState.Version()
						text = fs.editorState.Buffer.String()
					}
					if isMermaid {
						if strings.TrimSpace(text) == "" {
							return ""
						}
						return mermaid.WrapFence(text)
					}
					return text
				}
				ui.ScrollView().Key("file-md-scroll-"+key).
					TrackScroll(scroll).
					Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space16, theme.Space20)).
					Children(func() {
						markdown.View(src, &m.mdOpts).Key("file-md-view-"+key).Style(style.Width(style.Fill))
					})

			case "csv-table":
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
				tb.Key("file-csv-table-" + key)

			default:
				editor.View(fs.editorState).Key("file-editor-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
			}
		})
	})

	return root
}

func renderBinaryOrMediaFile(fs *filePaneState, displayPath, key string, isRemote bool) {
	if fs.remoteURL != "" && isImagePath(displayPath) {
		ui.Column().Key("file-netimg-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(16)).Children(func() {
			// Not ui.Contain: netimage takes that, its zero value, for Cover.
			netimage.Image(fs.remoteURL, netimage.Options{Fit: ui.ScaleDown}).
				Key("netimg-" + fs.remoteURL).
				Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
		})
		return
	}

	if fs.imageSrc != nil {
		ui.Column().Key("file-img-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(16)).Children(func() {
			ui.Image(func() ui.ImageSource { return fs.imageSrc }).
				Fit(ui.Contain).
				Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).
				Label("Image " + filepath.Base(displayPath))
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
		if !isRemote && fs.path != "" && (fs.rootPath != "" || filepath.IsAbs(fs.path)) {
			paneButton("bin-reveal-"+key, theme.ButtonSecondary, "folder", "Reveal in Finder", false).OnClick(func() {
				fullPath := fs.path
				if !filepath.IsAbs(fullPath) {
					fullPath = filepath.Join(fs.rootPath, filepath.FromSlash(fs.path))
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

func isMermaidPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".mmd" || ext == ".mermaid"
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

// fileErrText is what the panes say about a failed file request. Paths that the
// hub refuses to open get a plain sentence instead of its internal error.
func fileErrText(err error) string {
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) && (rpcErr.Code == protocol.ErrCodeForbidden || strings.Contains(rpcErr.Message, "path escapes workspace root")) {
		return "Nova can’t open this location. It is outside the project, or holds private data of Nova or Git."
	}
	return err.Error()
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
