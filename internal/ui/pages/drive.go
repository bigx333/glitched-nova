package pages

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

type drivePageState struct {
	ScopeFilter   protocol.DriveVolumeScope
	SelectedVolID string
	SelectedPath  string
	PreviewMode   bool // true = Markdown preview for .md files
	HistoryOpen   bool

	// Cached local volume contents & version snapshots
	Entries       map[string][]protocol.DriveEntry
	Contents      map[string]map[string]string
	Versions      map[string][]protocol.DriveVersion
	Snapshots     map[string]map[int]map[string]string
	LoadedVolID   string
	LoadedPath    string
	EditorState   *editor.State
	Outline       ui.OutlineState[string]
	HistoryScroll ui.ScrollState

	// New File / Upload modal
	NewFileModal  bool
	NewFilePath   string
	NewFileBody   string
	NewVolModal   bool
	NewVolName    string
}

func newDrivePageState() drivePageState {
	return drivePageState{
		ScopeFilter: protocol.DriveScopeUser,
		HistoryOpen: true,
		Entries:     make(map[string][]protocol.DriveEntry),
		Contents:    make(map[string]map[string]string),
		Versions:    make(map[string][]protocol.DriveVersion),
		Snapshots:   make(map[string]map[int]map[string]string),
	}
}

// RenderDrive renders Capy's local versioned Drive volumes with scope switcher,
// ui.Outline directory tree, inline ui/editor.View & ui/markdown.View, New File,
// and VolumeHistory panel with one-click version restore.
func (p *Pages) RenderDrive(c *ui.Context, st *state.AppState, route state.Route) ui.Element {
	pal := theme.Current(c)
	ds := &p.Drive
	ensureDriveMaps(ds)

	if route.ID != "" {
		ds.SelectedVolID = route.ID
	}
	if route.SubPath != "" {
		ds.SelectedPath = route.SubPath
	}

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

	root := pageShell(c, "page-drive")
	root.Children(func() {
		// Scope switcher toolbar
		pageToolbar(c, "drive-toolbar", func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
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
					filterChip(c, "drv-scope-"+string(s), sc.label, cnt, ds.ScopeFilter == s, func() {
						ds.ScopeFilter = s
						ds.SelectedVolID = ""
						ds.SelectedPath = ""
					})
				}
			})

			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				if activeVol != nil {
					subtleActionButton(c, "drv-toggle-hist", "clock", "History", false, func() {
						ds.HistoryOpen = !ds.HistoryOpen
					})
					subtleActionButton(c, "drv-upload-btn", "square.and.arrow.down", "Upload", false, func() {
						ds.NewFilePath = "uploads/attachment.txt"
						ds.NewFileBody = ""
						ds.NewFileModal = true
					})
					primaryActionButton(c, "drv-new-file-btn", "plus", "New File", func() {
						ds.NewFilePath = "notes/untitled.md"
						ds.NewFileBody = "# New Drive File\n\n"
						ds.NewFileModal = true
					})
				} else {
					primaryActionButton(c, "drv-new-vol-btn", "plus", "New Volume", func() {
						ds.NewVolName = capitalizeWord(string(ds.ScopeFilter)) + " Drive"
						ds.NewVolModal = true
					})
				}
			})
		})

		if activeVol == nil {
			theme.EmptyState(c, "externaldrive", "No Drive volumes in this scope", "Create a local versioned Drive volume to store shared files, instructions, and snapshots.", func() {
				primaryActionButton(c, "drv-empty-create", "plus", "Create Volume", func() {
					ds.NewVolName = capitalizeWord(string(ds.ScopeFilter)) + " Drive"
					ds.NewVolModal = true
				})
			})
			if ds.NewVolModal {
				renderNewDriveVolumeModal(c, st, ds)
			}
			return
		}

		// Ensure volume has initial file entries & history populated
		seedVolumeDefaultsIfEmpty(ds, activeVol)

		// Volume selector strip if multiple volumes exist in scope
		if len(volumes) > 1 {
			ui.Row(c.Key("drv-vol-strip")).FillWidth().Padding(6, 16).Gap(6).Background(pal.Surface).Shrink(0).Children(func() {
				for _, v := range volumes {
					vid := v.ID
					filterChip(c, "drv-vol-"+vid, v.Name, v.FileCount, ds.SelectedVolID == vid, func() {
						ds.SelectedVolID = vid
						ds.SelectedPath = ""
					})
				}
			})
			theme.Divider(c)
		}

		// 3-column layout: Outline Directory Tree | Inline Editor/Viewer | VolumeHistory
		ui.Row(c.Key("drv-body")).Grow(1).FillWidth().Clip().Children(func() {
			renderDriveTreeSidebar(c, ds, activeVol)
			theme.VerticalDivider(c)
			p.renderDriveEditorPane(c, st, ds, activeVol)
			if ds.HistoryOpen {
				theme.VerticalDivider(c)
				renderDriveHistoryPanel(c, st, ds, activeVol)
			}
		})

		if ds.NewFileModal {
			renderNewDriveFileModal(c, st, ds, activeVol)
		}
		if ds.NewVolModal {
			renderNewDriveVolumeModal(c, st, ds)
		}
	})

	return root
}

func renderDriveTreeSidebar(c *ui.Context, ds *drivePageState, vol *protocol.DriveVolume) {
	pal := theme.Current(c)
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

	ui.Column(c.Key("drv-tree-col")).
		Width(240).
		FillHeight().
		Background(pal.Surface).
		Padding(10).
		Gap(8).
		Shrink(0).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					theme.Icon(c, "externaldrive", 13, pal.Accent)
					ui.Text(c, vol.Name).FontSize(12.5).Bold().TextColor(pal.Text).SingleLine()
				})
				theme.Badge(c, fmt.Sprintf("v%d", max(vol.CurrentVersion, 1)), pal.Accent, pal.AccentSoft)
			})

			ui.Outline(c.Key("drv-outline-"+vol.ID), &ds.Outline, roots, func(item string) []string {
				return childrenMap[item]
			}, func(item string) {
				nodePath := item
				isDir := isDirMap[nodePath]
				isSel := ds.SelectedPath == nodePath
				icon := "doc.text"
				ic := pal.TextMuted
				if isDir {
					icon = "folder"
					ic = pal.Accent
				}
				rowBtn := ui.ButtonBase(c.Key("drv-node-"+nodePath)).
					FillWidth().
					Height(26).
					Padding(0, 6).
					Radius(5).
					AlignItems(ui.Center).
					Gap(6).
					Label(path.Base(nodePath))
				if isSel {
					rowBtn.Background(pal.SurfaceActive)
				} else if rowBtn.Hovered() {
					rowBtn.Background(pal.SurfaceHover)
				}
				rowBtn.OnClick(func() {
					if !isDir {
						ds.SelectedPath = nodePath
					} else if ds.Outline.Open.Has(nodePath) {
						ds.Outline.Open.Remove(nodePath)
					} else {
						ds.Outline.Open.Add(nodePath)
					}
				})
				rowBtn.Children(func() {
					theme.Icon(c, icon, 12, ic)
					ui.Text(c, path.Base(nodePath)).FontSize(12).TextColor(pal.Text).SingleLine()
				})
			}).Grow(1).FillWidth()

			theme.Divider(c)
			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
				ui.Textf(c, "%d files", len(entries)).FontSize(11).TextColor(pal.TextFaint)
				ui.Text(c, formatBytes(vol.TotalBytes)).FontSize(11).TextColor(pal.TextFaint)
			})
		})
}

func (p *Pages) renderDriveEditorPane(c *ui.Context, st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume) {
	pal := theme.Current(c)
	curPath := ds.SelectedPath
	if curPath == "" {
		theme.EmptyState(c, "doc.text", "Select a file", "Choose a file from the Drive directory tree to inspect or edit.", nil)
		return
	}

	content := ds.Contents[vol.ID][curPath]
	if ds.LoadedVolID != vol.ID || ds.LoadedPath != curPath || ds.EditorState == nil {
		ds.LoadedVolID = vol.ID
		ds.LoadedPath = curPath
		ds.EditorState = editorStateFor(content, curPath, false, st.Preferences.CodeFontSize)
	}

	isMarkdown := strings.HasSuffix(strings.ToLower(curPath), ".md")

	ui.Column(c.Key("drv-editor-col")).Grow(1).FillHeight().Clip().Children(func() {
		// File header bar
		ui.Row(c).FillWidth().Height(40).Padding(0, 14).AlignItems(ui.Center).Justify(ui.SpaceBetween).Background(pal.Surface).Shrink(0).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				theme.Icon(c, "doc.text", 13, pal.TextMuted)
				ui.Text(c, curPath).FontSize(12.5).Font("monospace").Bold().TextColor(pal.Text)
				if ds.EditorState.Buffer.Modified() {
					theme.Badge(c, "Modified", pal.Warning, pal.WarningSoft)
				}
			})

			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				if isMarkdown {
					modeLbl := "Preview"
					if ds.PreviewMode {
						modeLbl = "Edit"
					}
					subtleActionButton(c, "drv-md-toggle", "doc.text", modeLbl, false, func() {
						ds.PreviewMode = !ds.PreviewMode
					})
				}
				primaryActionButton(c, "drv-save-file", "checkmark", "Save Version", func() {
					text := ds.EditorState.Buffer.String()
					ds.Contents[vol.ID][curPath] = text
					ds.EditorState.Buffer.MarkSaved()
					recordVolumeVersion(ds, vol, "Updated "+curPath)
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodDriveWrite, protocol.DriveWriteParams{
							VolumeID: vol.ID,
							Path:     curPath,
							Content:  text,
							Message:  "Updated " + curPath,
						}, nil)
					}, nil)
					st.PushToast(state.ToastSuccess, "Drive saved", fmt.Sprintf("Saved %s as v%d", curPath, vol.CurrentVersion))
				})
			})
		})
		theme.Divider(c)

		if isMarkdown && ds.PreviewMode {
			ui.Scroll(c.Key("drv-md-scroll")).Grow(1).FillWidth().Padding(18).Children(func() {
				markdown.View(c.Key("drv-md-view-"+curPath), ds.EditorState.Buffer.String(), &p.MarkdownOpts).FillWidth()
			})
		} else {
			editor.View(c.Key("drv-code-editor-"+vol.ID), ds.EditorState).Grow(1).FillWidth()
		}
	})
}

func renderDriveHistoryPanel(c *ui.Context, st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume) {
	pal := theme.Current(c)
	versions := ds.Versions[vol.ID]

	ui.Column(c.Key("drv-history-panel")).
		Width(270).
		FillHeight().
		Background(pal.Surface).
		Padding(12).
		Gap(10).
		Shrink(0).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, "Volume History").FontSize(12.5).Bold().TextColor(pal.Text)
				theme.Badge(c, fmt.Sprintf("%d snapshots", len(versions)), pal.TextMuted, pal.Panel)
			})
			theme.Divider(c)

			ui.Scroll(c.Key("drv-hist-scroll")).TrackScroll(&ds.HistoryScroll).Grow(1).FillWidth().Gap(8).Children(func() {
				for _, v := range versions {
					ver := v
					isCur := ver.Version == vol.CurrentVersion
					ui.Column(c.Key(fmt.Sprintf("drv-ver-%d", ver.Version))).
						FillWidth().
						Padding(10).
						Radius(8).
						Background(pal.Panel).
						Border(1, pal.BorderSubtle).
						Gap(6).
						Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
								theme.Badge(c, fmt.Sprintf("v%d", ver.Version), pal.Accent, pal.AccentSoft)
								ui.Text(c, formatRelTime(ver.CreatedAt)).FontSize(11).TextColor(pal.TextFaint)
							})
							ui.Text(c, nonEmpty(ver.Message, "Snapshot")).FontSize(12).TextColor(pal.Text)
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
								ui.Textf(c, "%d files", ver.FileCount).FontSize(11).TextColor(pal.TextMuted)
								if isCur {
									theme.Badge(c, "Current", pal.Success, pal.SuccessSoft)
								} else {
									subtleActionButton(c, fmt.Sprintf("drv-restore-%d", ver.Version), "arrow.clockwise", "Restore", false, func() {
										restoreVolumeVersion(st, ds, vol, ver.Version)
									})
								}
							})
						})
				}
			})
		})
}

func renderNewDriveFileModal(c *ui.Context, st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume) {
	pal := theme.Current(c)
	open := true
	ui.DialogBase(c.Key("drv-new-file-modal"), &open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.45)).Center().Padding(24)
		panel.Width(480).Radius(12).Background(pal.SurfaceElevated).Border(1, pal.Border).Padding(20).Gap(12)

		ui.Text(c, "New File in "+vol.Name).FontSize(15).Bold().TextColor(pal.Text)
		ui.TextInput(c.Key("drv-nf-path"), &ds.NewFilePath).FillWidth().Placeholder("path/to/file.md")
		ui.TextArea(c.Key("drv-nf-body"), &ds.NewFileBody).FillWidth().Height(120).Placeholder("File contents...")
		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
			ui.Button(c.Key("drv-nf-cancel"), "Cancel").OnClick(func() { ds.NewFileModal = false })
			primaryActionButton(c, "drv-nf-create", "plus", "Create File", func() {
				clean := strings.Trim(strings.TrimSpace(ds.NewFilePath), "/")
				if clean == "" {
					return
				}
				ds.Contents[vol.ID][clean] = ds.NewFileBody
				if !slices.ContainsFunc(ds.Entries[vol.ID], func(e protocol.DriveEntry) bool { return e.Path == clean }) {
					ds.Entries[vol.ID] = append(ds.Entries[vol.ID], protocol.DriveEntry{
						VolumeID:  vol.ID,
						Path:      clean,
						Size:      int64(len(ds.NewFileBody)),
						UpdatedAt: time.Now(),
					})
				}
				recordVolumeVersion(ds, vol, "Added "+clean)
				ds.SelectedPath = clean
				ds.LoadedPath = ""
				ds.NewFileModal = false
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodDriveWrite, protocol.DriveWriteParams{
						VolumeID: vol.ID,
						Path:     clean,
						Content:  ds.Contents[vol.ID][clean],
						Message:  "Added " + clean,
					}, nil)
				}, nil)
				st.PushToast(state.ToastSuccess, "File added", clean)
			})
		})
	})
	if !open {
		ds.NewFileModal = false
	}
}

func renderNewDriveVolumeModal(c *ui.Context, st *state.AppState, ds *drivePageState) {
	pal := theme.Current(c)
	open := true
	ui.DialogBase(c.Key("drv-new-vol-modal"), &open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.45)).Center().Padding(24)
		panel.Width(420).Radius(12).Background(pal.SurfaceElevated).Border(1, pal.Border).Padding(20).Gap(12)

		ui.Text(c, "Create Drive Volume").FontSize(15).Bold().TextColor(pal.Text)
		ui.TextInput(c.Key("drv-nv-name"), &ds.NewVolName).FillWidth().Placeholder("Volume name...")
		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
			ui.Button(c.Key("drv-nv-cancel"), "Cancel").OnClick(func() { ds.NewVolModal = false })
			primaryActionButton(c, "drv-nv-create", "plus", "Create", func() {
				name := strings.TrimSpace(ds.NewVolName)
				if name == "" {
					return
				}
				now := time.Now()
				vol := protocol.DriveVolume{
					ID:             nextLocalID("vol"),
					Scope:          ds.ScopeFilter,
					Name:           name,
					CurrentVersion: 1,
					CreatedAt:      now,
					UpdatedAt:      now,
				}
				st.DriveVolumes = append(st.DriveVolumes, vol)
				ds.SelectedVolID = vol.ID
				ds.NewVolModal = false
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodDriveVolumeCreate, protocol.DriveVolumeCreateParams{
						Scope: vol.Scope,
						Name:  vol.Name,
					}, nil)
				}, nil)
			})
		})
	})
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
	if ds.Snapshots == nil {
		ds.Snapshots = make(map[string]map[int]map[string]string)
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

func seedVolumeDefaultsIfEmpty(ds *drivePageState, vol *protocol.DriveVolume) {
	if len(ds.Entries[vol.ID]) > 0 {
		return
	}
	now := time.Now()
	ds.Contents[vol.ID] = map[string]string{
		"README.md":         fmt.Sprintf("# %s\n\nLocal versioned Capy Drive volume (`%s` scope).\n", vol.Name, vol.Scope),
		"prompts/review.md": "# Review Guidelines\n\n- Check edge cases\n- Verify tests pass\n",
	}
	ds.Entries[vol.ID] = []protocol.DriveEntry{
		{VolumeID: vol.ID, Path: "README.md", Size: int64(len(ds.Contents[vol.ID]["README.md"])), UpdatedAt: now},
		{VolumeID: vol.ID, Path: "prompts/review.md", Size: int64(len(ds.Contents[vol.ID]["prompts/review.md"])), UpdatedAt: now},
	}
	vol.FileCount = len(ds.Entries[vol.ID])
	if vol.CurrentVersion <= 0 {
		vol.CurrentVersion = 1
	}
	ds.Snapshots[vol.ID] = map[int]map[string]string{
		vol.CurrentVersion: cloneStringMap(ds.Contents[vol.ID]),
	}
	ds.Versions[vol.ID] = []protocol.DriveVersion{
		{
			ID:        nextLocalID("dv"),
			VolumeID:  vol.ID,
			Version:   vol.CurrentVersion,
			Message:   "Initial volume snapshot",
			FileCount: vol.FileCount,
			CreatedAt: now,
		},
	}
	ds.Outline.Open.Add("prompts")
}

func recordVolumeVersion(ds *drivePageState, vol *protocol.DriveVolume, message string) {
	vol.CurrentVersion++
	vol.FileCount = len(ds.Entries[vol.ID])
	var total int64
	for _, body := range ds.Contents[vol.ID] {
		total += int64(len(body))
	}
	vol.TotalBytes = total
	vol.UpdatedAt = time.Now()
	if ds.Snapshots[vol.ID] == nil {
		ds.Snapshots[vol.ID] = make(map[int]map[string]string)
	}
	ds.Snapshots[vol.ID][vol.CurrentVersion] = cloneStringMap(ds.Contents[vol.ID])
	ds.Versions[vol.ID] = append([]protocol.DriveVersion{{
		ID:        nextLocalID("dv"),
		VolumeID:  vol.ID,
		Version:   vol.CurrentVersion,
		Message:   message,
		FileCount: vol.FileCount,
		CreatedAt: vol.UpdatedAt,
	}}, ds.Versions[vol.ID]...)
}

func restoreVolumeVersion(st *state.AppState, ds *drivePageState, vol *protocol.DriveVolume, targetVersion int) {
	if snap, ok := ds.Snapshots[vol.ID][targetVersion]; ok {
		ds.Contents[vol.ID] = cloneStringMap(snap)
		entries := make([]protocol.DriveEntry, 0, len(snap))
		now := time.Now()
		for p, body := range snap {
			entries = append(entries, protocol.DriveEntry{
				VolumeID:  vol.ID,
				Path:      p,
				Size:      int64(len(body)),
				UpdatedAt: now,
			})
		}
		ds.Entries[vol.ID] = entries
		recordVolumeVersion(ds, vol, fmt.Sprintf("Restored from v%d", targetVersion))
		ds.LoadedPath = ""
	}
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodDriveRestore, protocol.DriveRestoreParams{
			VolumeID: vol.ID,
			Version:  targetVersion,
		}, nil)
	}, nil)
	st.PushToast(state.ToastSuccess, "Version restored", fmt.Sprintf("Restored %s to v%d", vol.Name, targetVersion))
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func capitalizeWord(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
