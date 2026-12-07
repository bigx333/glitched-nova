package pages

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// TODO(mygo 1.0): ui.OutlineState is gone: ui.Tree and ui.OutlineTable take the items, a key and their children; what is open is .Expanded(set), a *ui.Set of keys
// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
type drivePageState struct {
	ActiveTab        string // "files" | "memory" | "skills" | "mcp"
	LastRouteSection string
	LastRouteID      string
	LastRouteSubPath string

	ScopeFilter   protocol.DriveVolumeScope
	SelectedVolID string
	SelectedPath  string
	PreviewMode   bool // true = Markdown preview for .md files
	HistoryOpen   bool

	// Cached daemon volume contents & version snapshots
	Entries       map[string][]protocol.DriveEntry
	Contents      map[string]map[string]string
	Versions      map[string][]protocol.DriveVersion
	TreeFetched   map[string]bool
	TreeLoading   map[string]bool
	ReadFetched   map[string]bool
	ReadLoading   map[string]bool
	LoadedVolID   string
	LoadedPath    string
	EditorState   *editor.State
	Outline       ui.OutlineState[string]
	HistoryScroll ui.ScrollState

	// New File / Upload modal
	NewFileModal bool
	NewFilePath  string
	NewFileBody  string
	NewVolModal  bool
	NewVolName   string
}

func newDrivePageState() drivePageState {
	return drivePageState{
		ActiveTab:   "files",
		ScopeFilter: protocol.DriveScopeUser,
		HistoryOpen: true,
		Entries:     make(map[string][]protocol.DriveEntry),
		Contents:    make(map[string]map[string]string),
		Versions:    make(map[string][]protocol.DriveVersion),
		TreeFetched: make(map[string]bool),
		TreeLoading: make(map[string]bool),
		ReadFetched: make(map[string]bool),
		ReadLoading: make(map[string]bool),
	}
}

func normalizeDriveSection(sec string) string {
	switch strings.ToLower(strings.TrimSpace(sec)) {
	case "files":
		return "files"
	case "memory":
		return "memory"
	case "skills":
		return "skills"
	case "mcp":
		return "mcp"
	default:
		return ""
	}
}

func driveReadKey(volID, relPath string) string {
	return volID + "\x00" + relPath
}

func fetchDriveVolume(st *state.AppState, ds *drivePageState, volID string, refresh bool) {
	ensureDriveMaps(ds)
	if volID == "" {
		return
	}
	if !refresh && (ds.TreeFetched[volID] || ds.TreeLoading[volID]) {
		return
	}
	ds.TreeLoading[volID] = true
	var treeRes protocol.DriveTreeResult
	var treeOK bool
	var verRes protocol.DriveVersionsResult
	var verOK bool
	runRPC(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodDriveTree, protocol.DriveTreeParams{VolumeID: volID}, &treeRes); err == nil {
			treeOK = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodDriveVersions, protocol.IDParams{ID: volID}, &verRes); err == nil {
			verOK = true
		}
		return nil
	}, func(_ error) {
		ds.TreeLoading[volID] = false
		ds.TreeFetched[volID] = true
		if treeOK {
			ds.Entries[volID] = treeRes.Entries
			var totalBytes int64
			fileCount := 0
			for _, e := range treeRes.Entries {
				if !e.IsDir {
					fileCount++
					totalBytes += e.Size
				}
			}
			for i := range st.DriveVolumes {
				if st.DriveVolumes[i].ID == volID {
					st.DriveVolumes[i].FileCount = fileCount
					st.DriveVolumes[i].TotalBytes = totalBytes
					break
				}
			}
		}
		if verOK {
			ds.Versions[volID] = verRes.Versions
			if len(verRes.Versions) > 0 {
				maxVer := 0
				for _, v := range verRes.Versions {
					if v.Version > maxVer {
						maxVer = v.Version
					}
				}
				for i := range st.DriveVolumes {
					if st.DriveVolumes[i].ID == volID && maxVer > 0 {
						st.DriveVolumes[i].CurrentVersion = maxVer
						break
					}
				}
			}
		}
	})
}

func fetchDriveFile(st *state.AppState, ds *drivePageState, volID, relPath string, refresh bool) {
	ensureDriveMaps(ds)
	if volID == "" || relPath == "" {
		return
	}
	k := driveReadKey(volID, relPath)
	if !refresh && (ds.ReadFetched[k] || ds.ReadLoading[k]) {
		return
	}
	ds.ReadLoading[k] = true
	var fc protocol.FileContent
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodDriveRead, protocol.DriveReadParams{
			VolumeID: volID,
			Path:     relPath,
		}, &fc)
	}, func(err error) {
		ds.ReadLoading[k] = false
		ds.ReadFetched[k] = true
		if err != nil {
			return
		}
		if ds.Contents[volID] == nil {
			ds.Contents[volID] = make(map[string]string)
		}
		ds.Contents[volID][relPath] = fc.Content
		if ds.SelectedVolID == volID && ds.SelectedPath == relPath {
			ds.LoadedPath = ""
		}
	})
}

func writeDriveFile(st *state.AppState, ds *drivePageState, volID, cleanPath, content, message string, onSuccess func()) {
	ensureDriveMaps(ds)
	var entry protocol.DriveEntry
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodDriveWrite, protocol.DriveWriteParams{
			VolumeID: volID,
			Path:     cleanPath,
			Content:  content,
			Message:  message,
		}, &entry)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Drive write failed", err.Error())
			return
		}
		if ds.Contents[volID] == nil {
			ds.Contents[volID] = make(map[string]string)
		}
		ds.Contents[volID][cleanPath] = content
		ds.ReadFetched[driveReadKey(volID, cleanPath)] = true
		if entry.Path == "" {
			entry = protocol.DriveEntry{
				VolumeID: volID,
				Path:     cleanPath,
				Size:     int64(len(content)),
			}
		}
		if idx := slices.IndexFunc(ds.Entries[volID], func(e protocol.DriveEntry) bool { return strings.Trim(e.Path, "/") == cleanPath }); idx >= 0 {
			ds.Entries[volID][idx] = entry
		} else {
			ds.Entries[volID] = append(ds.Entries[volID], entry)
		}
		if onSuccess != nil {
			onSuccess()
		}
		fetchDriveVolume(st, ds, volID, true)
	})
}

// RenderDrive renders Nova's unified Drive workspace combining Files (versioned
// local volumes), Memory (agent memory topics), Skills (installed SKILL.md +
// skills.sh directory), and MCP Servers (custom local servers + starter templates).
func (p *Pages) RenderDrive(st *state.AppState, route state.Route) ui.Element {
	p.ensureMarkdownLinks(st)
	ds := &p.Drive
	ensureDriveMaps(ds)

	normSection := normalizeDriveSection(route.Section)
	if route.ID != "" || route.SubPath != "" {
		if route.ID != ds.LastRouteID || route.SubPath != ds.LastRouteSubPath {
			ds.ActiveTab = "files"
			if route.ID != "" {
				ds.SelectedVolID = route.ID
			}
			if route.SubPath != "" {
				ds.SelectedPath = route.SubPath
			}
			ds.LastRouteID = route.ID
			ds.LastRouteSubPath = route.SubPath
			ds.LastRouteSection = normSection
		}
	} else {
		ds.LastRouteID = ""
		ds.LastRouteSubPath = ""
		if normSection != ds.LastRouteSection {
			if normSection == "" {
				ds.ActiveTab = "files"
			} else {
				ds.ActiveTab = normSection
			}
			ds.LastRouteSection = normSection
		}
	}
	if ds.ActiveTab == "" {
		ds.ActiveTab = "files"
	}

	memCount := countMemory(st.MemoryTopics, "", p.Memory.ShowForgotten)

	root := pageShell("page-drive")
	root.Children(func() {
		// Unified top-level 4-tab bar: Files | Memory (N) | Skills (N) | MCP Servers (N)
		pageTabRow("drive-tabs-bar", func() {
			for _, t := range []struct {
				key, tab, icon, label string
				n                     int
			}{
				{"drv-tab-files", "files", "externaldrive", "Files", -1},
				{"drv-tab-memory", "memory", "brain", "Memory", memCount},
				{"drv-tab-skills", "skills", "sparkles", "Skills", len(st.Skills)},
				{"drv-tab-mcp", "mcp", "bolt", "MCP Servers", len(st.MCPServers)},
			} {
				tab := t.tab
				spec := pageTabSpec{Key: t.key, Group: "drive", Icon: t.icon, Label: t.label, Active: ds.ActiveTab == tab, OnClick: func() {
					ds.ActiveTab = tab
				}}
				if t.n >= 0 {
					spec.Name = fmt.Sprintf("%s (%d)", t.label, t.n)
					spec.Count = fmt.Sprintf("%d", t.n)
				}
				pageTab(spec)
			}
			placeholder := ""
			switch ds.ActiveTab {
			case "skills":
				placeholder = "Search skills..."
			case "mcp":
				placeholder = "Search MCP servers & templates..."
			}
			if placeholder != "" {
				ui.Box().Style(style.Grow(1))
				ui.Row().Style(style.Align(style.Center), style.Padding(0, theme.Space8, 0, 0), style.Shrink(1), style.MinWidth(0)).Children(func() {
					pageSearch("exp-search", &p.Explore.Search, &p.Explore.SearchHandle, placeholder, 260)
				})
			}
		})

		switch ds.ActiveTab {
		case "memory":
			p.renderDriveMemoryTab(st)
		case "skills":
			p.renderExploreSkillsTab(st, &p.Explore)
		case "mcp":
			renderExploreMCPTab(st, &p.Explore)
		default:
			p.renderDriveFilesTab(st, ds)
		}
	})

	return root
}

func (p *Pages) renderDriveFilesTab(st *state.AppState, ds *drivePageState) {
	pal := theme.Current()

	// Filter volumes by active scope (or show all matching)
	volumes := volumesForScope(st.DriveVolumes, ds.ScopeFilter)
	if ds.SelectedVolID == "" && len(volumes) > 0 {
		ds.SelectedVolID = volumes[0].ID
	}
	var activeVol *protocol.DriveVolume
	for i := range st.DriveVolumes {
		if st.DriveVolumes[i].ID == ds.SelectedVolID {
			activeVol = &st.DriveVolumes[i]
			break
		}
	}
	if activeVol == nil && len(volumes) > 0 {
		ds.SelectedVolID = volumes[0].ID
		for i := range st.DriveVolumes {
			if st.DriveVolumes[i].ID == ds.SelectedVolID {
				activeVol = &st.DriveVolumes[i]
				break
			}
		}
	}

	// Scope switcher toolbar
	pageToolbar("drive-toolbar", func() {
		ui.Row().Style(style.Height(theme.PageBarHeight), style.Align(style.Stretch), style.Gap(theme.Space4), style.Margin(0, 0, 0, -theme.Space8)).Children(func() {
			scopes := []struct {
				scope protocol.DriveVolumeScope
				label string
			}{
				{protocol.DriveScopeUser, "User"},
				{protocol.DriveScopeProject, "Project"},
				{protocol.DriveScopeCaptain, "Captain"},
				{protocol.DriveScopeAutomation, "Automation"},
				{protocol.DriveScopeThread, "Thread"},
			}
			for _, sc := range scopes {
				s := sc.scope
				cnt := len(volumesForScope(st.DriveVolumes, s))
				pageTab(pageTabSpec{Key: "drv-scope-" + string(s), Group: "drive-scope", Label: sc.label, Count: fmt.Sprintf("%d", cnt), Active: ds.ScopeFilter == s, OnClick: func() {
					ds.ScopeFilter = s
					ds.SelectedVolID = ""
					ds.SelectedPath = ""
				}})
			}
		})

		toolbarGroup(func() {
			ghostActionButton("drv-new-vol-btn", "plus", "New Volume", func() {
				ds.NewVolName = capitalizeWord(string(ds.ScopeFilter)) + " Drive"
				ds.NewVolModal = true
			})
			if activeVol != nil {
				vid := activeVol.ID
				ghostActionButton("drv-refresh-btn", "arrow.clockwise", "Refresh", func() {
					fetchDriveVolume(st, ds, vid, true)
				})
				theme.Button("drv-toggle-hist", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "clock", Label: "History", Active: ds.HistoryOpen}).OnClick(func() {
					ds.HistoryOpen = !ds.HistoryOpen
				})
				ghostActionButton("drv-upload-btn", "square.and.arrow.down", "Upload", func() {
					if p.OnBrowseFile != nil {
						p.OnBrowseFile(func(picked string) {
							picked = strings.TrimSpace(picked)
							if picked == "" {
								return
							}
							raw, err := os.ReadFile(picked)
							if err != nil {
								st.PushToast(state.ToastError, "Upload failed", err.Error())
								return
							}
							base := path.Base(filepath.ToSlash(picked))
							if base == "" || base == "." || base == "/" {
								base = "uploaded.txt"
							}
							relPath := "uploads/" + base
							writeDriveFile(st, ds, vid, relPath, string(raw), "Uploaded "+base, func() {
								ds.SelectedPath = relPath
								ds.LoadedPath = ""
								st.PushToast(state.ToastSuccess, "File uploaded", relPath)
							})
						})
						return
					}
					ds.NewFilePath = "uploads/attachment.txt"
					ds.NewFileBody = ""
					ds.NewFileModal = true
				})
				newFile := func() {
					ds.NewFilePath = "notes/untitled.md"
					ds.NewFileBody = "# New Drive File\n\n"
					ds.NewFileModal = true
				}
				if ds.SelectedPath != "" {
					subtleActionButton("drv-new-file-btn", "plus", "New File", false, newFile)
				} else {
					primaryActionButton("drv-new-file-btn", "plus", "New File", newFile)
				}
			}
		})
	})
	hairlineH()

	if activeVol == nil {
		theme.EmptyStateWith(theme.EmptyStateSpec{
			Icon:  "externaldrive",
			Title: "No Drive volumes in this scope",
			Body:  "A volume is a versioned folder that agents and people share: notes, instructions, and snapshots.",
			Action: func() {
				primaryActionButton("drv-empty-create", "plus", "Create Volume", func() {
					ds.NewVolName = capitalizeWord(string(ds.ScopeFilter)) + " Drive"
					ds.NewVolModal = true
				})
			},
		})
		if ds.NewVolModal {
			renderNewDriveVolumeModal(st, ds)
		}
		return
	}

	// Lazily fetch real drive.tree & drive.versions for the active volume
	if !ds.TreeFetched[activeVol.ID] && !ds.TreeLoading[activeVol.ID] {
		fetchDriveVolume(st, ds, activeVol.ID, false)
	}

	// Volume selector strip if multiple volumes exist in scope
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(volumes) > 1 {
		// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("drv-vol-strip").Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12), style.Gap(theme.Space4), style.Background(pal.Panel), style.NoShrink(true)).Children(func() {
			for _, v := range volumes {
				vid := v.ID
				filterChip("drv-vol-"+vid, v.Name, v.FileCount, ds.SelectedVolID == vid, func() {
					ds.SelectedVolID = vid
					ds.SelectedPath = ""
					fetchDriveVolume(st, ds, vid, false)
				})
			}
		})
		hairlineH()
	}

	// 3-column layout: Outline Directory Tree | Inline Editor/Viewer | VolumeHistory
	ui.Row().Key("drv-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
		renderDriveTreeSidebar(st, ds, activeVol)
		hairlineV()
		p.renderDriveEditorPane(st, ds, activeVol)
		if ds.HistoryOpen {
			hairlineV()
			renderDriveHistoryPanel(st, ds, activeVol)
		}
	})

	if ds.NewFileModal {
		renderNewDriveFileModal(st, ds, activeVol)
	}
	if ds.NewVolModal {
		renderNewDriveVolumeModal(st, ds)
	}
}

func renderDriveTreeSidebar(st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume) {
	pal := theme.Current()
	entries := ds.Entries[vol.ID]

	// Build parent -> children map for ui.Outline
	childrenMap := make(map[string][]string)
	isDirMap := make(map[string]bool)
	roots := make([]string, 0)
	seen := make(map[string]bool)

	addNode := func(p string, isDir bool) {
		p = strings.Trim(p, "/")
		if p == "" || seen[p] {
			if isDir {
				isDirMap[p] = true
			}
			return
		}
		seen[p] = true
		if isDir {
			isDirMap[p] = true
		}
		parent := path.Dir(p)
		if parent == "." || parent == "/" {
			roots = append(roots, p)
		} else {
			childrenMap[parent] = append(childrenMap[parent], p)
		}
	}

	for _, e := range entries {
		clean := strings.Trim(e.Path, "/")
		parts := strings.Split(clean, "/")
		for i := 0; i < len(parts)-1; i++ {
			dir := strings.Join(parts[:i+1], "/")
			addNode(dir, true)
		}
		addNode(clean, e.IsDir)
	}
	slices.Sort(roots)
	for k := range childrenMap {
		slices.Sort(childrenMap[k])
	}

	if ds.SelectedPath == "" {
		for _, e := range entries {
			if !e.IsDir {
				ds.SelectedPath = strings.Trim(e.Path, "/")
				break
			}
		}
	}

	// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("drv-tree-col").
		Style(style.Width(248), style.Height(style.Fill), style.Background(pal.Panel), style.Padding(theme.Space8), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space4, 0, theme.Space8), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Shrink(1)).Children(func() {
					theme.Icon("externaldrive", theme.IconControl, pal.TextMuted)
					theme.BodyStrong.Apply(ui.Text(vol.Name)).TextColor(pal.Text).SingleLine()
				})
				theme.NeutralChip(fmt.Sprintf("v%d", max(vol.CurrentVersion, 1)))
			})

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if len(roots) == 0 {
				ui.Column().Key("drv-tree-empty").Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space8), style.Gap(theme.Space6)).Children(func() {
					if ds.TreeLoading[vol.ID] {
						theme.Small.Apply(ui.Text("Loading files...")).TextColor(pal.TextMuted)
					} else {
						theme.Small.Apply(ui.Text("No files in this volume yet.")).TextColor(pal.TextMuted)
					}
				})
			} else {
				// TODO(mygo 1.0): ui.Outline is ui.Tree in 1.0: ui.Tree(roots, key, children, func(it T, r ui.TreeRow) { … }); what is open is .Expanded(set), a *ui.Set of keys
				ui.Outline(&ds.Outline, roots, func(item string) []string {
					return childrenMap[item]
				}, func(item string) {
					nodePath := item
					isDir := isDirMap[nodePath]
					isSel := ds.SelectedPath == nodePath
					icon := "doc.text"
					if isDir {
						icon = "folder"
					}
					rowBtn := theme.ListRow("drv-node-"+nodePath, theme.ListRowSpec{Height: theme.RowHeightTree, Selected: isSel}).
						Padding(0, theme.Space6).
						Gap(theme.Space6).
						Label(path.Base(nodePath))
					fg := pal.TextSecondary
					if isSel {
						fg = pal.Text
					}
					rowBtn.OnClick(func() {
						if !isDir {
							ds.SelectedPath = nodePath
							fetchDriveFile(st, ds, vol.ID, nodePath, false)
						} else if ds.Outline.Open.Has(nodePath) {
							ds.Outline.Open.Remove(nodePath)
						} else {
							ds.Outline.Open.Add(nodePath)
						}
					})
					rowBtn.Children(func() {
						theme.Icon(icon, theme.IconControl, pal.TextMuted)
						theme.Small.Apply(ui.Text(path.Base(nodePath))).TextColor(fg).SingleLine()
					})
				}).Key("drv-outline-"+vol.ID).
					Style(style.Grow(1), style.Width(style.Fill))
			}

			hairlineH()
			ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Justify(style.SpaceBetween)).Children(func() {
				theme.Tabular(theme.Caption.Apply(ui.Textf("%d files", len(entries)))).TextColor(pal.TextFaint)
				theme.Tabular(theme.Caption.Apply(ui.Text(formatBytes(vol.TotalBytes)))).TextColor(pal.TextFaint)
			})
		})
}

func (p *Pages) renderDriveEditorPane(st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume) {
	c := ui.Current()
	pal := theme.Current()
	curPath := ds.SelectedPath
	if curPath == "" {
		theme.EmptyState("doc.text", "No file selected", "Create a new file, upload a local file, or pick a file from the Drive directory tree.", func() {
			subtleActionButton("drv-empty-new-file", "plus", "New File", false, func() {
				ds.NewFilePath = "notes/untitled.md"
				ds.NewFileBody = "# New Drive File\n\n"
				ds.NewFileModal = true
			})
		})
		return
	}

	readKey := driveReadKey(vol.ID, curPath)
	if !ds.ReadFetched[readKey] && !ds.ReadLoading[readKey] {
		fetchDriveFile(st, ds, vol.ID, curPath, false)
	}

	content := ""
	if ds.Contents[vol.ID] != nil {
		content = ds.Contents[vol.ID][curPath]
	}
	if ds.LoadedVolID != vol.ID || ds.LoadedPath != curPath || ds.EditorState == nil {
		ds.LoadedVolID = vol.ID
		ds.LoadedPath = curPath
		ds.EditorState = editorStateFor(content, curPath, false, st.Preferences.CodeFontSize)
	}

	isMarkdown := strings.HasSuffix(strings.ToLower(curPath), ".md")
	vid := vol.ID

	// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("drv-editor-col").Style(style.Grow(1), style.Height(style.Fill), style.Background(pal.Panel), style.Overflow(style.Clip)).Children(func() {
		// File header bar
		// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(style.Width(style.Fill), style.Height(theme.PageBarHeight), style.Padding(0, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Background(pal.Panel), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Shrink(1)).Children(func() {
				theme.Icon("doc.text", theme.IconControl, pal.TextMuted)
				theme.Mono.Apply(ui.Text(curPath)).TextColor(pal.Text).SingleLine()
				if ds.EditorState.Buffer.Modified() {
					theme.TonalChip(theme.ToneWarning, "Modified")
				}
			})

			toolbarGroup(func() {
				if isMarkdown {
					modeLbl := "Preview"
					if ds.PreviewMode {
						modeLbl = "Edit"
					}
					ghostActionButton("drv-md-toggle", "doc.text", modeLbl, func() {
						ds.PreviewMode = !ds.PreviewMode
					})
				}
				subtleActionButton("drv-del-file", "trash", "Delete", true, func() {
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodDriveDelete, protocol.DriveDeleteParams{
							VolumeID: vid,
							Path:     curPath,
							Message:  "Deleted " + curPath,
						}, nil)
					}, func(err error) {
						if err != nil {
							st.PushToast(state.ToastError, "Delete failed", err.Error())
							return
						}
						if ds.Contents[vid] != nil {
							delete(ds.Contents[vid], curPath)
						}
						delete(ds.ReadFetched, driveReadKey(vid, curPath))
						ds.Entries[vid] = slices.DeleteFunc(ds.Entries[vid], func(e protocol.DriveEntry) bool {
							return strings.Trim(e.Path, "/") == curPath
						})
						if ds.SelectedPath == curPath {
							ds.SelectedPath = ""
							ds.LoadedPath = ""
						}
						fetchDriveVolume(st, ds, vid, true)
						st.PushToast(state.ToastInfo, "File deleted", curPath)
					})
				})
				saveVariant := theme.ButtonSecondary
				if ds.EditorState.Buffer.Modified() {
					saveVariant = theme.ButtonPrimary
				}
				theme.Button("drv-save-file", theme.ButtonSpec{Variant: saveVariant, Icon: "checkmark", Label: "Save Version"}).OnClick(func() {
					text := ds.EditorState.Buffer.String()
					writeDriveFile(st, ds, vid, curPath, text, "Updated "+curPath, func() {
						if ds.EditorState != nil {
							ds.EditorState.Buffer.MarkSaved()
						}
						st.PushToast(state.ToastSuccess, "Drive saved", fmt.Sprintf("Saved %s", curPath))
					})
				})
			})
		})
		hairlineH()

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if isMarkdown && ds.PreviewMode {
			ui.ScrollView().Key("drv-md-scroll").Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space20, theme.Space24)).Children(func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				markdown.View(c.Key("drv-md-view-"+curPath), ds.EditorState.Buffer.String(), &p.MarkdownOpts).FillWidth()
			})
		} else {
			editor.View(c.Key("drv-code-editor-"+vol.ID), ds.EditorState).Grow(1).FillWidth()
		}
	})
}

func renderDriveHistoryPanel(st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume) {
	pal := theme.Current()
	versions := ds.Versions[vol.ID]

	// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("drv-history-panel").
		Style(style.Width(280), style.Height(style.Fill), style.Background(pal.Panel), style.Padding(theme.Space8, theme.Space12), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Volume History", Count: fmt.Sprintf("%d", len(versions))}).Padding(0)

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if len(versions) == 0 {
				theme.Small.Apply(ui.Text("No version snapshots recorded yet.")).TextColor(pal.TextMuted)
				return
			}

			ui.ScrollView().Key("drv-hist-scroll").TrackScroll(&ds.HistoryScroll).Style(style.Grow(1), style.Width(style.Fill), style.Gap(theme.Space8)).Children(func() {
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for i, v := range versions {
					ver := v
					isCur := ver.Version == vol.CurrentVersion
					verKey := fmt.Sprintf("drv-ver-%d-%d", ver.Version, i)
					theme.CardSurface(ui.Column().Key(verKey), pal).
						FillWidth().
						Padding(theme.Space8, theme.Space12).
						Gap(theme.Space4).
						Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
								theme.Tabular(theme.Mono.Apply(ui.Textf("v%d", ver.Version))).TextColor(pal.TextMuted)
								theme.Tabular(theme.Small.Apply(ui.Text(formatRelTime(ver.CreatedAt)))).TextColor(pal.TextFaint).Grow(1)
								if isCur {
									theme.NeutralChip("Current")
								}
							})
							theme.Body.Apply(ui.Text(nonEmpty(ver.Message, "Snapshot"))).TextColor(pal.Text)
							// TODO(mygo 1.0): .MinHeight(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.MinHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Row().Style(style.Width(style.Fill), style.MinHeight(theme.SizeCompact.Height()), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
								theme.Tabular(theme.Small.Apply(ui.Textf("%d files", ver.FileCount))).TextColor(pal.TextMuted)
								if !isCur {
									theme.Button(fmt.Sprintf("drv-restore-%d", ver.Version), theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Label: "Restore"}).OnClick(func() {
										restoreVolumeVersion(st, ds, vol, ver.Version)
									})
								}
							})
						})
				}
			})
		})
}

func renderNewDriveFileModal(st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume) {
	c := ui.Current()
	pal := theme.Current()
	open := true
	vid := vol.ID
	// TODO(mygo 1.0): ui.DialogBase takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	ui.DialogBase(&open, func(backdrop, panel ui.Element) {
		backdrop.Background(pal.Scrim).Center().Padding(theme.Space24)
		theme.ModalSurface(panel, pal).Width(480).Padding(theme.Space20).Gap(theme.Space12).Transition(theme.Enter(theme.EnterPop))

		theme.Heading.Apply(ui.Text("New File in " + vol.Name)).TextColor(pal.Text)
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		theme.Field(c.Key("drv-nf-path"), &ds.NewFilePath, theme.FieldSpec{Mono: true}).FillWidth().Placeholder("path/to/file.md")
		// TODO(mygo 1.0): ui.TextArea takes a signal in 1.0, not a pointer: keep ds.NewFileBody in a *ui.Signal and pass it
		ui.TextArea(&ds.NewFileBody).Placeholder("File contents...").Key("drv-nf-body").Style(style.Width(style.Fill), style.Height(120))
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(theme.Space8)).Children(func() {
			ghostActionButton("drv-nf-cancel", "", "Cancel", func() { ds.NewFileModal = false })
			primaryActionButton("drv-nf-create", "plus", "Create File", func() {
				clean := strings.Trim(strings.TrimSpace(ds.NewFilePath), "/")
				if clean == "" {
					return
				}
				body := ds.NewFileBody
				writeDriveFile(st, ds, vid, clean, body, "Added "+clean, func() {
					ds.SelectedPath = clean
					ds.LoadedPath = ""
					ds.NewFileModal = false
					st.PushToast(state.ToastSuccess, "File added", clean)
				})
			})
		})
	}).Key("drv-new-file-modal")

	if !open {
		ds.NewFileModal = false
	}
}

func renderNewDriveVolumeModal(st *state.AppState, ds *drivePageState) {
	c := ui.Current()
	pal := theme.Current()
	open := true
	// TODO(mygo 1.0): ui.DialogBase takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	ui.DialogBase(&open, func(backdrop, panel ui.Element) {
		backdrop.Background(pal.Scrim).Center().Padding(theme.Space24)
		theme.ModalSurface(panel, pal).Width(420).Padding(theme.Space20).Gap(theme.Space12).Transition(theme.Enter(theme.EnterPop))

		theme.Heading.Apply(ui.Text("Create Drive Volume")).TextColor(pal.Text)
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		theme.Field(c.Key("drv-nv-name"), &ds.NewVolName, theme.FieldSpec{}).FillWidth().Placeholder("Volume name...")
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(theme.Space8)).Children(func() {
			ghostActionButton("drv-nv-cancel", "", "Cancel", func() { ds.NewVolModal = false })
			primaryActionButton("drv-nv-create", "plus", "Create", func() {
				name := strings.TrimSpace(ds.NewVolName)
				if name == "" {
					return
				}
				scope := ds.ScopeFilter
				var created protocol.DriveVolume
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodDriveVolumeCreate, protocol.DriveVolumeCreateParams{
						Scope: scope,
						Name:  name,
					}, &created)
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Create volume failed", err.Error())
						return
					}
					if created.ID == "" {
						st.PushToast(state.ToastError, "Create volume failed", "daemon returned empty volume ID")
						return
					}
					st.DriveVolumes = append(st.DriveVolumes, created)
					ds.SelectedVolID = created.ID
					ds.SelectedPath = ""
					ds.NewVolModal = false
					fetchDriveVolume(st, ds, created.ID, true)
					st.PushToast(state.ToastSuccess, "Volume created", created.Name)
				})
			})
		})
	}).Key("drv-new-vol-modal")

	if !open {
		ds.NewVolModal = false
	}
}

func ensureDriveMaps(ds *drivePageState) {
	if ds.Entries == nil {
		ds.Entries = make(map[string][]protocol.DriveEntry)
	}
	if ds.Contents == nil {
		ds.Contents = make(map[string]map[string]string)
	}
	if ds.Versions == nil {
		ds.Versions = make(map[string][]protocol.DriveVersion)
	}
	if ds.TreeFetched == nil {
		ds.TreeFetched = make(map[string]bool)
	}
	if ds.TreeLoading == nil {
		ds.TreeLoading = make(map[string]bool)
	}
	if ds.ReadFetched == nil {
		ds.ReadFetched = make(map[string]bool)
	}
	if ds.ReadLoading == nil {
		ds.ReadLoading = make(map[string]bool)
	}
}

func volumesForScope(vols []protocol.DriveVolume, scope protocol.DriveVolumeScope) []protocol.DriveVolume {
	out := make([]protocol.DriveVolume, 0)
	for _, v := range vols {
		if scope == "" || v.Scope == scope {
			out = append(out, v)
		}
	}
	return out
}

func restoreVolumeVersion(st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume, targetVersion int) {
	vid := vol.ID
	vname := vol.Name
	var restored protocol.DriveVolume
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodDriveRestore, protocol.DriveRestoreParams{
			VolumeID: vid,
			Version:  targetVersion,
		}, &restored)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Restore failed", err.Error())
			return
		}
		if restored.ID != "" {
			for i := range st.DriveVolumes {
				if st.DriveVolumes[i].ID == vid {
					st.DriveVolumes[i] = restored
					break
				}
			}
		}
		delete(ds.Contents, vid)
		prefix := vid + "\x00"
		for k := range ds.ReadFetched {
			if strings.HasPrefix(k, prefix) {
				delete(ds.ReadFetched, k)
			}
		}
		ds.LoadedPath = ""
		fetchDriveVolume(st, ds, vid, true)
		if ds.SelectedPath != "" {
			fetchDriveFile(st, ds, vid, ds.SelectedPath, true)
		}
		st.PushToast(state.ToastSuccess, "Version restored", fmt.Sprintf("Restored %s to v%d", vname, targetVersion))
	})
}

func capitalizeWord(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
