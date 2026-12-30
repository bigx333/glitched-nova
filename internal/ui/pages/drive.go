package pages

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/drive"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/memory"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type drivePageState struct {
	*drive.State
	ActiveTab        *ui.Signal[string] // "files" | "memory" | "skills" | "mcp"
	LastRouteSection string
	LastRouteID      string
	LastRouteSubPath string
	lastVisit        uint64
	lastNavRev       uint64

	TreeSelected *ui.Signal[string]
	PreviewMode  *ui.Signal[bool] // true = Markdown preview for .md files
	HistoryOpen  *ui.Signal[bool]

	EditorState   *editor.State
	Outline       *ui.Set[string]
	HistoryScroll *ui.ScrollState

	editorRev *ui.Signal[int]

	// New File / Upload modal
	NewFileModal *ui.Signal[bool]
	NewFilePath  *ui.Signal[string]
	NewFileBody  *ui.Signal[string]
	NewVolModal  *ui.Signal[bool]
	NewVolName   *ui.Signal[string]
}

func newDrivePageState() drivePageState {
	return drivePageState{
		State:         drive.New(),
		ActiveTab:     ui.NewSignal("files"),
		TreeSelected:  ui.NewSignal(""),
		PreviewMode:   ui.NewSignal(false),
		HistoryOpen:   ui.NewSignal(true),
		Outline:       ui.NewSet[string](),
		HistoryScroll: ui.NewScrollState(),
		editorRev:     ui.NewSignal(0),
		NewFileModal:  ui.NewSignal(false),
		NewFilePath:   ui.NewSignal(""),
		NewFileBody:   ui.NewSignal(""),
		NewVolModal:   ui.NewSignal(false),
		NewVolName:    ui.NewSignal(""),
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

// openNewFile shows the New File dialog. What was typed in it and not created
// is still there.
func (ds *drivePageState) openNewFile(volID, relPath, body string) {
	if strings.TrimSpace(ds.NewFileBody.Peek()) == "" {
		ds.NewFilePath.Set(ds.FreePath(volID, relPath))
		ds.NewFileBody.Set(body)
	}
	ds.NewFileModal.Set(true)
}

// RenderDrive renders Nova's unified Drive workspace combining Files (versioned
// local volumes), Memory (agent memory topics), Skills (installed SKILL.md +
// skills.sh directory), and MCP Servers (custom local servers + starter templates).
func (p *Pages) RenderDrive(st *state.AppState, route state.Route) ui.Element {
	p.ensureMarkdownLinks(st)
	ds := &p.Drive
	pal := pagePalette(st)
	st.TrackUnsaved("drive", func() []string { return append(ds.ModifiedIn(""), p.Memory.Unsaved()...) })

	syncDriveRoute := func(r state.Route) {
		normSection := normalizeDriveSection(r.Section)
		// A link followed again leads to its place again.
		if n := st.Visits(r); n != 0 && n != ds.lastVisit {
			ds.lastVisit = n
			ds.LastRouteID, ds.LastRouteSubPath, ds.LastRouteSection = "", "", "\x00"
		}
		if r.ID != "" || r.SubPath != "" {
			if r.ID != ds.LastRouteID || r.SubPath != ds.LastRouteSubPath {
				ds.ActiveTab.Set("files")
				if r.ID != "" {
					ds.SelectedVolID.Set(r.ID)
				}
				if r.SubPath != "" {
					ds.SelectedPath.Set(r.SubPath)
				}
				ds.LastRouteID = r.ID
				ds.LastRouteSubPath = r.SubPath
				ds.LastRouteSection = normSection
			}
		} else {
			ds.LastRouteID = ""
			ds.LastRouteSubPath = ""
			if normSection != ds.LastRouteSection {
				if normSection == "" {
					ds.ActiveTab.Set("files")
				} else {
					ds.ActiveTab.Set(normSection)
				}
				ds.LastRouteSection = normSection
			}
		}
		if ds.ActiveTab.Peek() == "" {
			ds.ActiveTab.Set("files")
		}
	}

	type driveRouteKey struct {
		nav uint64
		r   state.Route
	}
	ui.Watch(func() driveRouteKey {
		return driveRouteKey{nav: st.Track(state.DomainNav), r: route}
	}, func(k, _ driveRouteKey) {
		cur := k.r
		if tab := st.ActiveTab(); tab != nil && tab.Route.Kind == state.RouteDrive && ds.lastNavRev != 0 && k.nav != ds.lastNavRev {
			cur = tab.Route
		}
		ds.lastNavRev = k.nav
		syncDriveRoute(cur)
	})

	root := pageShell("page-drive", pal)
	root.Children(func() {
		// Unified top-level 4-tab bar: Files | Memory (N) | Skills (N) | MCP Servers (N)
		pageTabRow("drive-tabs-bar", pal, func() {
			for _, t := range []struct {
				key, tab, icon, label string
				hasCount              bool
			}{
				{"drv-tab-files", "files", "externaldrive", "Files", false},
				{"drv-tab-memory", "memory", "brain", "Memory", true},
				{"drv-tab-skills", "skills", "sparkles", "Skills", true},
				{"drv-tab-mcp", "mcp", "bolt", "MCP Servers", true},
			} {
				tab := t.tab
				label := t.label
				spec := pageTabSpec{
					Key:     t.key,
					Group:   "drive",
					Icon:    t.icon,
					Label:   label,
					Active:  func() bool { return ds.ActiveTab.Get() == tab },
					OnClick: func() { ds.ActiveTab.Set(tab) },
				}
				if t.hasCount {
					countFn := func() int {
						st.Track(state.DomainData)
						switch tab {
						case "memory":
							return memory.Count(st.MemoryTopics, "", p.Memory.ShowForgotten.Get())
						case "skills":
							return len(st.Skills)
						case "mcp":
							return len(st.MCPServers)
						default:
							return 0
						}
					}
					spec.NameFn = func() string { return fmt.Sprintf("%s (%d)", label, countFn()) }
					spec.Count = func() string { return fmt.Sprintf("%d", countFn()) }
				}
				pageTab(spec, pal)
			}
			ui.DynamicOn(func() string {
				switch ds.ActiveTab.Get() {
				case "skills":
					return "Search skills..."
				case "mcp":
					return "Search MCP servers & templates..."
				default:
					return ""
				}
			}, func(placeholder string) {
				if placeholder == "" {
					return
				}
				ui.Box().Style(style.Grow(1))
				ui.Row().Style(style.Align(style.Center), style.Padding(0, theme.Space8, 0, 0), style.Shrink(1), style.MinWidth(0)).Children(func() {
					pageSearch("exp-search", p.Explore.Search, &p.Explore.SearchEl, placeholder, 260)
				})
			})
		})

		ui.DynamicOn(ds.ActiveTab.Get, func(tab string) {
			switch tab {
			case "memory":
				p.renderDriveMemoryTab(st)
			case "skills":
				p.renderExploreSkillsTab(st, &p.Explore, pal)
			case "mcp":
				renderExploreMCPTab(st, &p.Explore, pal)
			default:
				p.renderDriveFilesTab(st, ds, pal)
			}
		})
	})

	return root
}

func renderDriveMount(st *state.AppState, ds *drivePageState, activeVolID *ui.Memo[string], pal *ui.Memo[theme.Palette]) {
	type target struct{ id, worktree, project string }
	mountPath := ui.NewSignal("")
	busy := ui.NewSignal(false)
	var generation int
	ui.OnCleanup(func() { generation++ })
	request := func(threadID, action string) {
		generation++
		token := generation
		busy.Set(true)
		var res protocol.DriveSyncMountResult
		runRPC(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodDriveSyncMount, protocol.DriveSyncMountParams{ThreadID: threadID, Action: action}, &res)
		}, func(err error) {
			if token != generation {
				return
			}
			busy.Set(false)
			if err == nil {
				mountPath.Set(res.Path)
			}
			if action == "inspect" {
				return
			}
			if err != nil {
				st.PushToast(state.ToastError, "Drive sync failed", err.Error())
				return
			}
			if len(res.Warnings) > 0 {
				st.PushToast(state.ToastWarning, "Drive sync incomplete", res.Warnings[0])
			} else if res.Mounted {
				st.PushToast(state.ToastSuccess, "Drive synced", res.Path)
			}
			ds.FetchVolume(st, activeVolID.Peek(), true)
		})
	}
	ui.Watch(func() target {
		st.Track(state.DomainNav, state.DomainThreads, state.DomainConnection)
		if th, ok := st.FindThread(st.LastThreadID); ok && th != nil {
			return target{th.ID, th.WorktreePath, th.ProjectID}
		}
		return target{}
	}, func(t, _ target) {
		generation++
		mountPath.Set("")
		if t.id != "" {
			request(t.id, "inspect")
		}
	})
	ui.Show(func() bool { return mountPath.Get() != "" }, func() {
		ui.Row().Key("drv-mount").Style(style.Width(style.Fill), style.Align(style.Center), style.NoShrink(true),
			style.Padding(theme.Space4, theme.Space12), style.Gap(theme.Space8),
			style.Background(func() style.Color { return pal.Get().Panel })).Children(func() {
			theme.Small.Apply(ui.Text("Mount path")).Style(style.NoShrink(true), style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			theme.Mono.Apply(ui.Text(mountPath.Get)).Key("drv-mount-path").Tooltip(mountPath.Get).Style(
				style.TextColor(func() style.Color { return pal.Get().Text }), style.SingleLine(true), style.Grow(1), style.Basis(0), style.MinWidth(0))
			theme.Button("drv-sync-now", theme.ButtonSpec{Variant: theme.ButtonSecondary, Icon: "arrow.triangle.2.circlepath", Label: "Sync now"}).
				Disabled(busy.Get).OnClick(func() { request(st.LastThreadID, "sync") })
		})
		hairlineH()
	})
}

func (p *Pages) renderDriveFilesTab(st *state.AppState, ds *drivePageState, pal *ui.Memo[theme.Palette]) {
	activeVolID := ui.NewMemo(func() string {
		st.Track(state.DomainData)
		return ds.ActiveVolume(st)
	})

	// Keep SelectedVolID synced with scope/data and lazily fetch active volume.
	ui.Watch(activeVolID.Get, func(vid, _ string) {
		if vid != "" && ds.SelectedVolID.Peek() != vid {
			ds.SelectedVolID.Set(vid)
		}
		if vid != "" && !ds.TreeFetched[vid] && !ds.TreeLoading[vid] {
			ds.FetchVolume(st, vid, false)
		}
	})

	volumes := ui.NewMemoFunc(func() []protocol.DriveVolume {
		st.Track(state.DomainData)
		return drive.VolumesForScope(st.DriveVolumes, ds.ScopeFilter.Get())
	}, slices.Equal)

	// Realtime hints refresh the volume list. Invalidate cached files on a
	// version change, preserving an editor buffer with unsaved local changes.
	type revision struct {
		id      string
		version int
	}
	ui.Watch(func() revision {
		st.Track(state.DomainData)
		vol, _ := drive.VolumeByID(st, activeVolID.Get())
		return revision{vol.ID, vol.CurrentVersion}
	}, func(now, prev revision) {
		if now.id == "" || !ds.TreeFetched[now.id] || now.version == 0 {
			return
		}
		// Hints may have arrived while another page or volume was visible.
		if now.id != prev.id {
			if versions, ok := ds.Versions[now.id]; !ok || slices.ContainsFunc(versions, func(v protocol.DriveVersion) bool {
				return v.Version >= now.version
			}) {
				return
			}
		} else if now.version <= prev.version {
			return
		}
		ds.FetchVolume(st, now.id, true)
		for k := range ds.ReadFetched {
			if strings.HasPrefix(k, now.id+"\x00") {
				delete(ds.ReadFetched, k)
			}
		}
		if ds.Modified(now.id, ds.SelectedPath.Peek()) != nil {
			return
		}
		ds.FetchFile(st, now.id, ds.SelectedPath.Peek(), true)
	})

	// Scope switcher toolbar
	pageToolbar("drive-toolbar", pal, func() {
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
				scScope := sc.scope
				pageTab(pageTabSpec{
					Key:   "drv-scope-" + string(scScope),
					Group: "drive-scope",
					Label: sc.label,
					Count: func() string {
						st.Track(state.DomainData)
						return fmt.Sprintf("%d", len(drive.VolumesForScope(st.DriveVolumes, scScope)))
					},
					Active: func() bool { return ds.ScopeFilter.Get() == scScope },
					OnClick: func() {
						ds.ScopeFilter.Set(scScope)
						ds.SelectedVolID.Set("")
						ds.SelectedPath.Set("")
					},
				}, pal)
			}
		})

		toolbarGroup(func() {
			ghostActionButton("drv-new-vol-btn", "plus", "New Volume", func() {
				ds.NewVolName.Set(capitalizeWord(string(ds.ScopeFilter.Peek())) + " Drive")
				ds.NewVolModal.Set(true)
			})
			ui.Show(func() bool { return activeVolID.Get() != "" }, func() {
				ghostActionButton("drv-refresh-btn", "arrow.clockwise", "Refresh", func() {
					if vid := activeVolID.Peek(); vid != "" {
						ds.FetchVolume(st, vid, true)
					}
				})
				ui.DynamicOn(ds.HistoryOpen.Get, func(open bool) {
					theme.Button("drv-toggle-hist", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "clock", Label: "History", Active: open}).OnClick(func() {
						ds.HistoryOpen.Set(!ds.HistoryOpen.Peek())
					})
				})
				ghostActionButton("drv-upload-btn", "square.and.arrow.down", "Upload", func() {
					vid := activeVolID.Peek()
					if vid == "" {
						return
					}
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
							if !utf8.Valid(raw) {
								// It would travel as text, and arrive broken.
								st.PushToast(state.ToastError, "Upload failed", base+" isn't a text file, and Drive takes only text here.")
								return
							}
							relPath := ds.FreePath(vid, "uploads/"+base)
							ds.Write(st, vid, relPath, string(raw), "Uploaded "+path.Base(relPath), new(string), func() {
								ds.SelectedPath.Set(relPath)
								ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
								st.PushToast(state.ToastSuccess, "File uploaded", relPath)
							}, func() {
								ds.FetchVolume(st, vid, true)
								st.PushToast(state.ToastError, "Upload failed", relPath+" was made meanwhile. Upload it again to give it another name.")
							})
						})
						return
					}
					ds.openNewFile(vid, "uploads/attachment.txt", "")
				})
				newFile := func() {
					ds.openNewFile(activeVolID.Peek(), "notes/untitled.md", "# New Drive File\n\n")
				}
				ui.DynamicOn(func() bool { return ds.SelectedPath.Get() != "" }, func(hasSel bool) {
					if hasSel {
						subtleActionButton("drv-new-file-btn", "plus", "New File", false, newFile)
					} else {
						primaryActionButton("drv-new-file-btn", "plus", "New File", newFile)
					}
				})
			})
		})
	})
	hairlineH()

	renderDriveMount(st, ds, activeVolID, pal)

	ui.Show(func() bool { return activeVolID.Get() != "" }, func() {
		// Volume selector strip if multiple volumes exist in scope
		ui.Show(func() bool { return len(volumes.Get()) > 1 }, func() {
			ui.Row().Key("drv-vol-strip").
				Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12), style.Gap(theme.Space4), style.Background(func() style.Color { return pal.Get().Panel }), style.NoShrink(true)).
				Children(func() {
					ui.For(volumes.Get, func(v protocol.DriveVolume) string { return v.ID }, func(v protocol.DriveVolume) {
						vid := v.ID
						filterChip("drv-vol-"+vid, v.Name, func() int {
							st.Track(state.DomainData)
							if cur, ok := drive.VolumeByID(st, vid); ok {
								return cur.FileCount
							}
							return v.FileCount
						}, func() bool { return activeVolID.Get() == vid }, func() {
							ds.SelectedVolID.Set(vid)
							ds.SelectedPath.Set("")
							ds.FetchVolume(st, vid, false)
						}, pal)
					})
				})
			hairlineH()
		})

		// Below three comfortable columns, keep history underneath the
		// outline. The editor stays mounted, including any unsaved draft.
		body := ui.Row().Key("drv-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip))
		size := body.Size()
		stacked := ui.NewMemo(func() bool { w := size.Get().Width; return ds.HistoryOpen.Get() && w > 0 && w < 980 })
		body.Children(func() {
			ui.Column().Style(style.Height(style.Fill), style.NoShrink(true), style.Width(func() float32 {
				return max(180, min(248, size.Get().Width*0.255))
			})).Children(func() {
				renderDriveTreeSidebar(st, ds, activeVolID, pal)
				ui.Show(stacked.Get, func() {
					hairlineH()
					renderDriveHistoryPanel(st, ds, activeVolID, pal, true)
				})
			})
			hairlineV()
			p.renderDriveEditorPane(st, ds, activeVolID, pal)
			ui.Show(func() bool { return ds.HistoryOpen.Get() && !stacked.Get() }, func() {
				hairlineV()
				renderDriveHistoryPanel(st, ds, activeVolID, pal, false)
			})
		})
	}, func() {
		theme.EmptyStateWith(theme.EmptyStateSpec{
			Icon:  "externaldrive",
			Title: "No Drive volumes in this scope",
			Body:  "A volume is a versioned folder that agents and people share: notes, instructions, and snapshots.",
			Action: func() {
				primaryActionButton("drv-empty-create", "plus", "Create Volume", func() {
					ds.NewVolName.Set(capitalizeWord(string(ds.ScopeFilter.Peek())) + " Drive")
					ds.NewVolModal.Set(true)
				})
			},
		})
	})

	renderNewDriveFileModal(st, ds, activeVolID, pal)
	renderNewDriveVolumeModal(st, ds, pal)
}

func renderDriveTreeSidebar(st *state.AppState, ds *drivePageState, activeVolID *ui.Memo[string], pal *ui.Memo[theme.Palette]) {
	treeModel := ui.NewMemoFunc(func() drive.Tree {
		st.Track(state.DomainData)
		_ = ds.TreeRev.Get()
		vid := activeVolID.Get()
		return drive.BuildTree(ds.Entries[vid])
	}, func(a, b drive.Tree) bool {
		return slices.Equal(a.Roots, b.Roots) && a.FirstFile == b.FirstFile && maps.Equal(a.IsDir, b.IsDir) && maps.EqualFunc(a.Children, b.Children, slices.Equal[[]string])
	})

	// Auto-select first file when SelectedPath is empty.
	ui.Watch(func() string {
		if ds.SelectedPath.Get() != "" {
			return ""
		}
		return treeModel.Get().FirstFile
	}, func(first, _ string) {
		if first != "" && ds.SelectedPath.Peek() == "" {
			ds.SelectedPath.Set(first)
			ds.TreeSelected.Set(first)
		}
	})

	// Reveal a deep link or newly written file, including its ancestors.
	ui.Watch(ds.SelectedPath.Get, func(file, _ string) {
		for dir := path.Dir(file); dir != "." && dir != "/"; dir = path.Dir(dir) {
			ds.Outline.Add(dir)
		}
		if ds.TreeSelected.Peek() != file {
			ds.TreeSelected.Set(file)
		}
	})

	// Clicking a file in ui.Tree selects it and fetches content.
	ui.Watch(ds.TreeSelected.Get, func(nodePath, _ string) {
		if nodePath == "" || nodePath == ds.SelectedPath.Peek() {
			return
		}
		if treeModel.Peek().IsDir[nodePath] {
			return
		}
		vid := activeVolID.Peek()
		ds.SelectedPath.Set(nodePath)
		if vid != "" {
			ds.FetchFile(st, vid, nodePath, false)
		}
	})

	volInfo := func() protocol.DriveVolume {
		st.Track(state.DomainData)
		_ = ds.TreeRev.Get()
		if v, ok := drive.VolumeByID(st, activeVolID.Get()); ok {
			return v
		}
		return protocol.DriveVolume{}
	}

	ui.Column().Key("drv-tree-col").
		Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0), style.Background(func() style.Color { p := pal.Get(); return p.Panel.Mix(p.Chrome, 0.32) }), style.Padding(theme.Space8), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space4, 0, theme.Space8), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Shrink(1)).Children(func() {
					theme.Icon("externaldrive", theme.IconControl, style.Palette.Accent)
					theme.BodyStrong.Apply(ui.Text(func() string { return volInfo().Name })).
						Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
				})
				ui.DynamicOn(func() string {
					return fmt.Sprintf("v%d", max(volInfo().CurrentVersion, 1))
				}, func(v string) {
					theme.NeutralChip(v)
				})
			})

			ui.Show(func() bool { return len(treeModel.Get().Roots) == 0 }, func() {
				ui.Column().Key("drv-tree-empty").Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space8), style.Gap(theme.Space6)).Children(func() {
					ui.Text(func() string {
						_ = ds.TreeRev.Get()
						if ds.TreeLoading[activeVolID.Get()] {
							return "Loading files..."
						}
						return "No files in this volume yet."
					}).Style(style.TextColor(style.Palette.TextMuted))
				})
			}, func() {
				ui.Tree(
					func() []string { return treeModel.Get().Roots },
					func(item string) string { return item },
					func(item string) []string {
						m := treeModel.Get()
						if !m.IsDir[item] {
							return nil
						}
						kids := m.Children[item]
						if kids == nil {
							return []string{}
						}
						return kids
					},
					func(nodePath string, r ui.TreeRow) {
						isDir := treeModel.Peek().IsDir[nodePath]
						icon, ink := "doc.text", style.Palette.TextMuted
						if isDir {
							icon, ink = "folder", style.Palette.Accent
						}
						// The virtual tree owns the outer row key.
						ui.Row().Key("drv-node-"+nodePath).Tooltip(nodePath).
							Style(style.Height(theme.RowHeightTree), style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(theme.Space6)).
							Children(func() {
								theme.Icon(icon, theme.IconControl, ink)
								theme.Small.Apply(ui.Text(path.Base(nodePath))).Style(
									style.TextColor(func() style.Color {
										if r.Selected() || ds.SelectedPath.Get() == nodePath {
											return pal.Get().Text
										}
										return pal.Get().TextSecondary
									}),
									style.SingleLine(true),
								)
							})
					},
				).Expanded(ds.Outline).
					Select(ds.TreeSelected).
					RowHeight(theme.RowHeightTree).
					RowLabel(func(item string) string { return path.Base(item) }).
					OnActivate(func(item string) {
						if treeModel.Peek().IsDir[item] {
							ds.Outline.Toggle(item)
						} else {
							ds.SelectedPath.Set(item)
							if vid := activeVolID.Peek(); vid != "" {
								ds.FetchFile(st, vid, item, false)
							}
						}
					}).
					Style(style.Grow(1), style.Width(style.Fill)).
					Key("drv-outline")
			})

			hairlineH()
			ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Justify(style.SpaceBetween)).Children(func() {
				theme.Tabular(theme.Readout.Apply(ui.Text(func() string {
					st.Track(state.DomainData)
					_ = ds.TreeRev.Get()
					n := volInfo().FileCount
					if n == 1 {
						return "1 file"
					}
					return fmt.Sprintf("%d files", n)
				}))).Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }))
				theme.Tabular(theme.Readout.Apply(ui.Text(func() string {
					return formatBytes(volInfo().TotalBytes)
				}))).Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }))
			})
		})
}

func (p *Pages) renderDriveEditorPane(st *state.AppState, ds *drivePageState, activeVolID *ui.Memo[string], pal *ui.Memo[theme.Palette]) {
	c := ui.Current()
	// Fetch file content whenever active volume or selected path changes.
	type fileTarget struct {
		vid  string
		path string
	}
	ui.Watch(func() fileTarget {
		_ = ds.ReadRev.Get()
		return fileTarget{vid: activeVolID.Get(), path: ds.SelectedPath.Get()}
	}, func(t, _ fileTarget) {
		if t.vid == "" || t.path == "" {
			return
		}
		k := drive.ReadKey(t.vid, t.path)
		if !ds.ReadFetched[k] && !ds.ReadLoading[k] {
			ds.FetchFile(st, t.vid, t.path, false)
		}
	})

	// Markdown and Mermaid files have a rendered preview.
	isMarkdown := func() bool {
		ext := strings.ToLower(path.Ext(ds.SelectedPath.Get()))
		return ext == ".md" || isMermaidExt(ext)
	}

	isModified := func() bool {
		_ = ds.SaveRev.Get()
		_ = ds.ReadRev.Get()
		_ = ds.editorRev.Get()
		vid, curPath := activeVolID.Get(), ds.SelectedPath.Get()
		if ds.EditorState != nil {
			_ = ds.EditorState.Version()
		}
		return ds.Modified(vid, curPath) != nil
	}
	// Why the selected file can't be edited, or "".
	problem := func() string {
		_ = ds.ReadRev.Get()
		return ds.Problems[drive.ReadKey(activeVolID.Get(), ds.SelectedPath.Get())]
	}
	save := func() {
		vid := activeVolID.Peek()
		curPath := ds.SelectedPath.Peek()
		of := ds.Open[drive.ReadKey(vid, curPath)]
		if vid == "" || curPath == "" || of == nil || ds.Problems[drive.ReadKey(vid, curPath)] != "" {
			return
		}
		// What is typed while the file is being saved isn't in it.
		sent := of.Buffer.Snapshot()
		var lines strings.Builder // each with its own end
		_, _ = sent.WriteTo(&lines)
		text := lines.String()
		saved := func() {
			of.Buffer.MarkSavedAt(sent)
			st.PushToast(state.ToastSuccess, "Drive saved", fmt.Sprintf("Saved %s", curPath))
		}
		var base *string
		if of.Base != "" {
			base = &of.Base
		}
		ds.Write(st, vid, curPath, text, "Updated "+curPath, base, saved, func() {
			st.Modal = &state.ModalState{
				Kind:         "confirm",
				Title:        fmt.Sprintf("%q has changed", path.Base(curPath)),
				Body:         "A newer version was saved since you began to edit, by an agent or in another window. Replace it with yours, or keep both?",
				ConfirmLabel: "Replace",
				Danger:       true,
				OnConfirm: func() {
					ds.Write(st, vid, curPath, text, "Updated "+curPath, nil, saved, nil)
				},
				AltLabel: "Keep Both",
				OnAlt: func() {
					mine := ds.FreePath(vid, curPath)
					ds.Write(st, vid, mine, text, "Added "+mine, new(string), func() {
						// What was typed since goes along, unsaved.
						of.Buffer.MarkSavedAt(sent)
						delete(ds.Open, drive.ReadKey(vid, curPath))
						k := drive.ReadKey(vid, mine) // The same if the file is gone by now.
						ds.Open[k] = &drive.OpenFile{Buffer: of.Buffer, Base: ds.Digests[k]}
						ds.FetchFile(st, vid, curPath, true)
						if ds.SelectedVolID.Peek() == vid && ds.SelectedPath.Peek() == curPath {
							ds.SelectedPath.Set(mine)
						}
						st.PushToast(state.ToastSuccess, "Drive saved", "Your text is in "+mine)
					}, nil)
				},
			}
			st.Touch(state.DomainModal)
		})
	}

	ui.Show(func() bool { return ds.SelectedPath.Get() != "" }, func() {
		ui.Column().Key("drv-editor-col").
			Style(style.Grow(1), style.MinWidth(0), style.Basis(0), style.Height(style.Fill), style.Background(func() style.Color { return pal.Get().Panel }), style.Overflow(style.Clip)).
			Children(func() {
				// File header bar
				ui.Row().Style(style.Width(style.Fill), style.MinHeight(theme.PageBarHeight), style.Wrap(true), style.Padding(0, theme.Space12), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Background(func() style.Color { return pal.Get().Panel }), style.NoShrink(true)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Height(theme.RowHeight), style.MinWidth(0), style.Shrink(1)).Children(func() {
						theme.Icon("doc.text", theme.IconControl, style.Palette.TextMuted)
						theme.Mono.Apply(ui.Text(ds.SelectedPath.Get)).Tooltip(ds.SelectedPath.Get).
							Style(style.TextColor(style.Palette.Text), style.SingleLine(true), style.MinWidth(0), style.Shrink(1))
						ui.Show(isModified, func() {
							theme.TonalChip(theme.ToneWarning, "Modified")
						})
					})

					toolbarGroup(func() {
						ui.Show(isMarkdown, func() {
							ui.DynamicOn(ds.PreviewMode.Get, func(preview bool) {
								modeLbl := "Preview"
								if preview {
									modeLbl = "Edit"
								}
								ghostActionButton("drv-md-toggle", "doc.text", modeLbl, func() {
									ds.PreviewMode.Set(!ds.PreviewMode.Peek())
								})
							})
						})
						subtleActionButton("drv-del-file", "trash", "Delete", true, func() {
							vid := activeVolID.Peek()
							curPath := ds.SelectedPath.Peek()
							if vid == "" || curPath == "" {
								return
							}
							remove := func() {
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
									delete(ds.ReadFetched, drive.ReadKey(vid, curPath))
									delete(ds.Open, drive.ReadKey(vid, curPath))
									ds.Entries[vid] = slices.DeleteFunc(ds.Entries[vid], func(e protocol.DriveEntry) bool {
										return strings.Trim(e.Path, "/") == curPath
									})
									if ds.SelectedPath.Peek() == curPath {
										ds.SelectedPath.Set("")
									}
									ds.TreeRev.Set(ds.TreeRev.Peek() + 1)
									ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
									ds.FetchVolume(st, vid, true)
									st.PushToast(state.ToastInfo, "File deleted", curPath)
								})
							}
							if ds.Modified(vid, curPath) == nil {
								remove()
								return
							}
							st.Confirm(fmt.Sprintf("Delete %q?", path.Base(curPath)), "Your unsaved changes are lost. The saved versions stay in the volume's history.", "Delete", remove)
						})
						ui.DynamicOn(isModified, func(mod bool) {
							saveVariant := theme.ButtonSecondary
							if mod {
								saveVariant = theme.ButtonPrimary
							}
							theme.Button("drv-save-file", theme.ButtonSpec{Variant: saveVariant, Icon: "checkmark", Label: "Save Version"}).
								Disabled(func() bool { return problem() != "" }).OnClick(save)
						})
					})
				})
				hairlineH()

				ui.Show(func() bool { return isMarkdown() && ds.PreviewMode.Get() }, func() {
					ui.ScrollView().Key("drv-md-scroll").Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space20, theme.Space24)).Children(func() {
						markdown.View(func() string {
							_ = ds.ReadRev.Get()
							vid := activeVolID.Get()
							curPath := ds.SelectedPath.Get()
							text := ""
							loaded := false
							if of := ds.Open[drive.ReadKey(vid, curPath)]; of != nil {
								_ = ds.EditorState.Version()
								text = of.Buffer.String()
								loaded = true
							} else if ds.Contents[vid] != nil {
								if v, ok := ds.Contents[vid][curPath]; ok {
									text = v
									loaded = true
								}
							}
							if isMermaidExt(strings.ToLower(path.Ext(curPath))) {
								if !loaded || strings.TrimSpace(text) == "" {
									return ""
								}
								return mermaid.WrapFence(text)
							}
							return text
						}, &p.MarkdownOpts).Key("drv-md-view").Style(style.Width(style.Fill))
					})
				}, func() {
					ui.DynamicOn(func() string {
						st.Track(state.DomainTheme)
						return fmt.Sprintf("%s\x00%s\x00%d\x00%.1f", activeVolID.Get(), ds.SelectedPath.Get(), ds.ReadRev.Get(), st.Preferences.CodeFontSize)
					}, func(_ string) {
						vid := activeVolID.Peek()
						curPath := ds.SelectedPath.Peek()
						if vid == "" || curPath == "" {
							return
						}
						k := drive.ReadKey(vid, curPath)
						if ds.Modified(vid, curPath) == nil {
							if why := ds.Problems[k]; why != "" {
								theme.EmptyState("doc.text", "This file can't be edited here", why, func() {
									subtleActionButton("drv-read-again", "arrow.clockwise", "Try Again", false, func() {
										ds.FetchFile(st, vid, curPath, true)
									})
								})
								return
							}
							if !ds.ReadFetched[k] {
								theme.EmptyState("doc.text", "Reading "+path.Base(curPath), "", nil)
								return
							}
						}
						content := ""
						if ds.Contents[vid] != nil {
							content = ds.Contents[vid][curPath]
						}
						// A State per mount: DynamicOn makes this view before the
						// old one's cleanup clears the State it was given. The
						// open file keeps its buffer and unsaved edits.
						ed := editorStateFor(content, curPath, false, st.Preferences.CodeFontSize)
						if of := ds.Open[k]; of != nil {
							ed.Buffer = of.Buffer
						} else {
							ds.Open[k] = &drive.OpenFile{Buffer: ed.Buffer, Base: ds.Digests[k]}
						}
						ds.EditorState = ed
						c.Post(func() { ds.editorRev.Set(ds.editorRev.Peek() + 1) })
						editor.View(ds.EditorState).Key("drv-code-editor-"+vid).Style(style.Grow(1), style.Width(style.Fill))
					})
				})
			})
	}, func() {
		theme.EmptyState("doc.text", "No file selected", "Create a new file, upload a local file, or pick a file from the Drive directory tree.", func() {
			subtleActionButton("drv-empty-new-file", "plus", "New File", false, func() {
				ds.openNewFile(activeVolID.Peek(), "notes/untitled.md", "# New Drive File\n\n")
			})
		})
	})
}

func renderDriveHistoryPanel(st *state.AppState, ds *drivePageState, activeVolID *ui.Memo[string], pal *ui.Memo[theme.Palette], stacked bool) {
	versionsMemo := ui.NewMemoFunc(func() []protocol.DriveVersion {
		st.Track(state.DomainData)
		_ = ds.TreeRev.Get()
		vid := activeVolID.Get()
		return slices.Clone(ds.Versions[vid])
	}, slices.Equal)

	panel := ui.Column().Key("drv-history-panel").Style(style.Background(func() style.Color { return pal.Get().Panel }), style.Padding(theme.Space8, theme.Space12), style.Gap(theme.Space6), style.NoShrink(true))
	if stacked {
		panel.Style(style.Width(style.Fill), style.Height(style.Percent(46)))
	} else {
		panel.Style(style.Width(266), style.Height(style.Fill))
	}
	panel.Children(func() {
		ui.DynamicOn(func() int { return len(versionsMemo.Get()) }, func(n int) {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Volume History", Count: fmt.Sprint(n)}).Style(style.Padding(0))
		})
		ui.Show(func() bool { return len(versionsMemo.Get()) == 0 }, func() {
			theme.Small.Apply(ui.Text("No version snapshots recorded yet.")).
				Style(style.TextColor(style.Palette.TextMuted))
		}, func() {
			ui.ScrollView().Key("drv-hist-scroll").TrackScroll(ds.HistoryScroll).Style(style.Grow(1), style.Width(style.Fill), style.Gap(theme.Space8)).Children(func() {
				ui.For(versionsMemo.Get, func(v protocol.DriveVersion) int { return v.Version }, func(ver protocol.DriveVersion) {
					isCur := func() bool {
						st.Track(state.DomainData)
						_ = ds.TreeRev.Get()
						if v, ok := drive.VolumeByID(st, activeVolID.Get()); ok {
							return ver.Version == v.CurrentVersion
						}
						return false
					}
					verKey := fmt.Sprintf("drv-ver-%d", ver.Version)
					theme.CardSurface(ui.Column().Key(verKey), theme.Palette{}).
						Style(style.Width(style.Fill), style.Padding(theme.Space8), style.Gap(theme.Space4), style.Dynamic(func() style.Attr {
							if isCur() {
								return style.BorderColor(pal.Get().Accent.Alpha(0.45))
							}
							return style.Attr{}
						})).
						Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
								theme.Tabular(theme.Readout.Apply(ui.Textf("v%d", ver.Version))).Style(style.TextColor(style.Palette.Text))
								theme.Tabular(theme.Small.Apply(ui.Text(formatRelTime(ver.CreatedAt)))).
									Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.Grow(1))
								ui.Show(isCur, func() {
									theme.TonalChip(theme.ToneAccent, "Current")
								})
							})
							theme.Body.Apply(ui.Text(nonEmpty(ver.Message, "Snapshot"))).Style(style.TextColor(style.Palette.Text))
							ui.Row().Style(style.Width(style.Fill), style.MinHeight(theme.SizeCompact.Height()), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
								theme.Tabular(theme.Small.Apply(ui.Textf("%d files", ver.FileCount))).Style(style.TextColor(style.Palette.TextMuted))
								ui.Show(func() bool { return !isCur() }, func() {
									theme.Button(fmt.Sprintf("drv-restore-%d", ver.Version), theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Label: "Restore"}).OnClick(func() {
										if v, ok := drive.VolumeByID(st, activeVolID.Peek()); ok {
											restore := func() { ds.Restore(st, &v, ver.Version) }
											unsaved := ds.ModifiedIn(v.ID)
											if len(unsaved) == 0 {
												restore()
												return
											}
											st.Confirm(fmt.Sprintf("Restore v%d?", ver.Version), "Your unsaved changes are lost in "+strings.Join(unsaved, ", ")+".", "Restore", restore)
										}
									})
								})
							})
						})
				})
			})
		})
	})
}

func renderNewDriveFileModal(st *state.AppState, ds *drivePageState, activeVolID *ui.Memo[string], pal *ui.Memo[theme.Palette]) {
	ui.DialogBase(ds.NewFileModal, func(backdrop, panel ui.Element) {
		backdrop.Style(style.Background(func() style.Color { return pal.Get().Scrim }), style.Align(style.Center), style.Justify(style.Center), style.Padding(theme.Space24))
		theme.ModalSurface(panel, theme.Palette{}).
			Key("drv-new-file-modal").
			Style(style.Width(480), style.Padding(theme.Space20), style.Gap(theme.Space12), theme.Enter(theme.EnterPop))

		volName := func() string {
			st.Track(state.DomainData)
			if v, ok := drive.VolumeByID(st, activeVolID.Get()); ok {
				return "New File in " + v.Name
			}
			return "New File"
		}
		theme.Heading.Apply(ui.Text(volName)).Style(style.TextColor(style.Palette.Text))
		theme.Field(ds.NewFilePath, theme.FieldSpec{Mono: true}).
			Placeholder("path/to/file.md").
			Key("drv-nf-path").
			Style(style.Width(style.Fill))
		ui.TextArea(ds.NewFileBody).
			Placeholder("File contents...").
			Key("drv-nf-body").
			Style(style.Width(style.Fill), style.Height(120))
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(theme.Space8)).Children(func() {
			ghostActionButton("drv-nf-cancel", "", "Cancel", func() { ds.NewFileModal.Set(false) })
			primaryActionButton("drv-nf-create", "plus", "Create File", func() {
				vid := activeVolID.Peek()
				clean := strings.Trim(strings.TrimSpace(ds.NewFilePath.Peek()), "/")
				if vid == "" || clean == "" {
					return
				}
				body := ds.NewFileBody.Peek()
				ds.Write(st, vid, clean, body, "Added "+clean, new(string), func() {
					ds.SelectedPath.Set(clean)
					ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
					ds.NewFileBody.Set("")
					ds.NewFileModal.Set(false)
					st.PushToast(state.ToastSuccess, "File added", clean)
				}, func() {
					st.PushToast(state.ToastError, "Create file failed", clean+" is there already. Choose another name.")
				})
			})
		})
	})
}

func renderNewDriveVolumeModal(st *state.AppState, ds *drivePageState, pal *ui.Memo[theme.Palette]) {
	ui.DialogBase(ds.NewVolModal, func(backdrop, panel ui.Element) {
		backdrop.Style(style.Background(func() style.Color { return pal.Get().Scrim }), style.Align(style.Center), style.Justify(style.Center), style.Padding(theme.Space24))
		theme.ModalSurface(panel, theme.Palette{}).
			Key("drv-new-vol-modal").
			Style(style.Width(420), style.Padding(theme.Space20), style.Gap(theme.Space12), theme.Enter(theme.EnterPop))

		theme.Heading.Apply(ui.Text("Create Drive Volume")).Style(style.TextColor(style.Palette.Text))
		theme.Field(ds.NewVolName, theme.FieldSpec{}).
			Placeholder("Volume name...").
			Key("drv-nv-name").
			Style(style.Width(style.Fill))
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(theme.Space8)).Children(func() {
			ghostActionButton("drv-nv-cancel", "", "Cancel", func() { ds.NewVolModal.Set(false) })
			primaryActionButton("drv-nv-create", "plus", "Create", func() {
				name := strings.TrimSpace(ds.NewVolName.Peek())
				if name == "" {
					return
				}
				scope := ds.ScopeFilter.Peek()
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
					ds.SelectedVolID.Set(created.ID)
					ds.SelectedPath.Set("")
					ds.NewVolModal.Set(false)
					st.Touch(state.DomainData)
					ds.FetchVolume(st, created.ID, true)
					st.PushToast(state.ToastSuccess, "Volume created", created.Name)
				})
			})
		})
	})
}

func capitalizeWord(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// isMermaidExt reports whether ext, lowercased, names a Mermaid file.
func isMermaidExt(ext string) bool { return ext == ".mmd" || ext == ".mermaid" }
