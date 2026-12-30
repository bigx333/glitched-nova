package pages

import (
	"cmp"
	"context"
	"errors"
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
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type drivePageState struct {
	ActiveTab        *ui.Signal[string] // "files" | "memory" | "skills" | "mcp"
	LastRouteSection string
	LastRouteID      string
	LastRouteSubPath string
	lastVisit        uint64
	lastNavRev       uint64

	ScopeFilter   *ui.Signal[protocol.DriveVolumeScope]
	SelectedVolID *ui.Signal[string]
	SelectedPath  *ui.Signal[string]
	TreeSelected  *ui.Signal[string]
	PreviewMode   *ui.Signal[bool] // true = Markdown preview for .md files
	HistoryOpen   *ui.Signal[bool]

	// Cached daemon volume contents & version snapshots
	Entries       map[string][]protocol.DriveEntry
	Contents      map[string]map[string]string
	Versions      map[string][]protocol.DriveVersion
	TreeFetched   map[string]bool
	TreeLoading   map[string]bool
	ReadFetched   map[string]bool
	ReadLoading   map[string]bool
	Digests       map[string]string         // Of Contents, by driveReadKey.
	Problems      map[string]string         // Why a file can't be edited, by driveReadKey.
	Open          map[string]*driveOpenFile // By driveReadKey.
	EditorState   *editor.State
	Outline       *ui.Set[string]
	HistoryScroll *ui.ScrollState

	treeRev   *ui.Signal[int]
	readRev   *ui.Signal[int]
	saveRev   *ui.Signal[int]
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
		ActiveTab:     ui.NewSignal("files"),
		ScopeFilter:   ui.NewSignal(protocol.DriveScopeUser),
		SelectedVolID: ui.NewSignal(""),
		SelectedPath:  ui.NewSignal(""),
		TreeSelected:  ui.NewSignal(""),
		PreviewMode:   ui.NewSignal(false),
		HistoryOpen:   ui.NewSignal(true),
		Entries:       make(map[string][]protocol.DriveEntry),
		Contents:      make(map[string]map[string]string),
		Versions:      make(map[string][]protocol.DriveVersion),
		TreeFetched:   make(map[string]bool),
		TreeLoading:   make(map[string]bool),
		ReadFetched:   make(map[string]bool),
		ReadLoading:   make(map[string]bool),
		Outline:       ui.NewSet[string](),
		HistoryScroll: ui.NewScrollState(),
		treeRev:       ui.NewSignal(0),
		readRev:       ui.NewSignal(0),
		saveRev:       ui.NewSignal(0),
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

// driveOpenFile is a file as it is being edited. It stays while others are
// open, so nothing typed is lost on the way.
type driveOpenFile struct {
	Buffer *editor.Buffer
	Base   string // The digest of the file that the edit began from, or "" if unknown.
}

// modified returns the open file of volID at relPath if it has unsaved edits.
func (ds *drivePageState) modified(volID, relPath string) *driveOpenFile {
	if of := ds.Open[driveReadKey(volID, relPath)]; of != nil && of.Buffer.Modified() {
		return of
	}
	return nil
}

// modifiedIn returns the paths of volID with unsaved edits; of all volumes for "".
func (ds *drivePageState) modifiedIn(volID string) []string {
	var out []string
	for key, of := range ds.Open {
		vid, relPath, _ := strings.Cut(key, "\x00")
		if of.Buffer.Modified() && (volID == "" || vid == volID) {
			out = append(out, relPath)
		}
	}
	slices.Sort(out)
	return out
}

// freePath returns relPath, or a name like it that no file of volID has.
func (ds *drivePageState) freePath(volID, relPath string) string {
	taken := func(p string) bool {
		return slices.ContainsFunc(ds.Entries[volID], func(e protocol.DriveEntry) bool { return strings.EqualFold(strings.Trim(e.Path, "/"), p) })
	}
	ext := path.Ext(relPath)
	name, free := strings.TrimSuffix(relPath, ext), relPath
	for n := 2; taken(free); n++ {
		free = fmt.Sprintf("%s-%d%s", name, n, ext)
	}
	return free
}

// openNewFile shows the New File dialog. What was typed in it and not created
// is still there.
func (ds *drivePageState) openNewFile(volID, relPath, body string) {
	if strings.TrimSpace(ds.NewFileBody.Peek()) == "" {
		ds.NewFilePath.Set(ds.freePath(volID, relPath))
		ds.NewFileBody.Set(body)
	}
	ds.NewFileModal.Set(true)
}

func isConflict(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeConflict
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
			// The hub counts up from the first; what to go back to is near the end.
			slices.SortStableFunc(verRes.Versions, func(a, b protocol.DriveVersion) int { return cmp.Compare(b.Version, a.Version) })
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
		ds.treeRev.Set(ds.treeRev.Peek() + 1)
		st.Touch(state.DomainData)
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
		// What isn't the whole text must not be edited: saving would put it in
		// the file's place.
		delete(ds.Problems, k)
		switch {
		case err != nil:
			ds.Problems[k] = "It couldn't be read: " + err.Error()
		case fc.Kind != "" && fc.Kind != "text":
			ds.Problems[k] = "It isn't a text file."
		case fc.Truncated:
			ds.Problems[k] = "It is too large to edit here."
		default:
			if ds.Contents[volID] == nil {
				ds.Contents[volID] = make(map[string]string)
			}
			ds.Contents[volID][relPath] = fc.Content
			ds.Digests[k] = fc.SHA256
		}
		// A realtime refresh can finish after the user has started typing.
		// Their text stays, with the version it began from, so that saving
		// notices the other one.
		if ds.modified(volID, relPath) == nil {
			delete(ds.Open, k)
		}
		ds.readRev.Set(ds.readRev.Peek() + 1)
	})
}

// writeDriveFile saves content. base is the digest of the version it was made
// from, or "" for a new file; the hub refuses to replace another one, and
// onConflict runs. A nil base replaces whatever is there.
func writeDriveFile(st *state.AppState, ds *drivePageState, volID, cleanPath, content, message string, base *string, onSuccess, onConflict func()) {
	ensureDriveMaps(ds)
	var entry protocol.DriveEntry
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodDriveWrite, protocol.DriveWriteParams{
			VolumeID: volID,
			Path:     cleanPath,
			Content:  content,
			Message:  message,

			BaseSHA256: base,
		}, &entry)
	}, func(err error) {
		if isConflict(err) && onConflict != nil {
			onConflict()
			return
		}
		if err != nil {
			st.PushToast(state.ToastError, "Drive write failed", err.Error())
			return
		}
		if ds.Contents[volID] == nil {
			ds.Contents[volID] = make(map[string]string)
		}
		ds.Contents[volID][cleanPath] = content
		k := driveReadKey(volID, cleanPath)
		ds.ReadFetched[k] = true
		ds.Digests[k] = entry.SHA256
		delete(ds.Problems, k)
		if of := ds.Open[k]; of != nil {
			of.Base = entry.SHA256
		}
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
		ds.treeRev.Set(ds.treeRev.Peek() + 1)
		ds.saveRev.Set(ds.saveRev.Peek() + 1)
		fetchDriveVolume(st, ds, volID, true)
	})
}

// RenderDrive renders Nova's unified Drive workspace combining Files (versioned
// local volumes), Memory (agent memory topics), Skills (installed SKILL.md +
// skills.sh directory), and MCP Servers (custom local servers + starter templates).
func (p *Pages) RenderDrive(st *state.AppState, route state.Route) ui.Element {
	p.ensureMarkdownLinks(st)
	p.forHub(st)
	ds := &p.Drive
	ensureDriveMaps(ds)
	pal := pagePalette(st)
	st.TrackUnsaved("drive", func() []string { return append(ds.modifiedIn(""), p.Memory.unsaved()...) })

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
							return countMemory(st.MemoryTopics, "", p.Memory.ShowForgotten.Get())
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

func driveActiveVolID(st *state.AppState, ds *drivePageState) string {
	volumes := volumesForScope(st.DriveVolumes, ds.ScopeFilter.Get())
	if len(volumes) == 0 {
		return ""
	}
	sel := ds.SelectedVolID.Get()
	for _, v := range volumes {
		if v.ID == sel {
			return v.ID
		}
	}
	return volumes[0].ID
}

func driveVolumeByID(st *state.AppState, volID string) (protocol.DriveVolume, bool) {
	for _, v := range st.DriveVolumes {
		if v.ID == volID {
			return v, true
		}
	}
	return protocol.DriveVolume{}, false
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
			fetchDriveVolume(st, ds, activeVolID.Peek(), true)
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
		return driveActiveVolID(st, ds)
	})

	// Keep SelectedVolID synced with scope/data and lazily fetch active volume.
	ui.Watch(activeVolID.Get, func(vid, _ string) {
		if vid != "" && ds.SelectedVolID.Peek() != vid {
			ds.SelectedVolID.Set(vid)
		}
		if vid != "" && !ds.TreeFetched[vid] && !ds.TreeLoading[vid] {
			fetchDriveVolume(st, ds, vid, false)
		}
	})

	volumes := ui.NewMemoFunc(func() []protocol.DriveVolume {
		st.Track(state.DomainData)
		return volumesForScope(st.DriveVolumes, ds.ScopeFilter.Get())
	}, slices.Equal)

	// Realtime hints refresh the volume list. Invalidate cached files on a
	// version change, preserving an editor buffer with unsaved local changes.
	type revision struct {
		id      string
		version int
	}
	ui.Watch(func() revision {
		st.Track(state.DomainData)
		vol, _ := driveVolumeByID(st, activeVolID.Get())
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
		fetchDriveVolume(st, ds, now.id, true)
		for k := range ds.ReadFetched {
			if strings.HasPrefix(k, now.id+"\x00") {
				delete(ds.ReadFetched, k)
			}
		}
		if ds.modified(now.id, ds.SelectedPath.Peek()) != nil {
			return
		}
		fetchDriveFile(st, ds, now.id, ds.SelectedPath.Peek(), true)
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
						return fmt.Sprintf("%d", len(volumesForScope(st.DriveVolumes, scScope)))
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
						fetchDriveVolume(st, ds, vid, true)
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
							relPath := ds.freePath(vid, "uploads/"+base)
							writeDriveFile(st, ds, vid, relPath, string(raw), "Uploaded "+path.Base(relPath), new(string), func() {
								ds.SelectedPath.Set(relPath)
								ds.readRev.Set(ds.readRev.Peek() + 1)
								st.PushToast(state.ToastSuccess, "File uploaded", relPath)
							}, func() {
								fetchDriveVolume(st, ds, vid, true)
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
							if cur, ok := driveVolumeByID(st, vid); ok {
								return cur.FileCount
							}
							return v.FileCount
						}, func() bool { return activeVolID.Get() == vid }, func() {
							ds.SelectedVolID.Set(vid)
							ds.SelectedPath.Set("")
							fetchDriveVolume(st, ds, vid, false)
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

type driveTreeModel struct {
	roots       []string
	childrenMap map[string][]string
	isDirMap    map[string]bool
	firstFile   string
}

func buildDriveTreeModel(entries []protocol.DriveEntry) driveTreeModel {
	m := driveTreeModel{
		childrenMap: make(map[string][]string),
		isDirMap:    make(map[string]bool),
		roots:       make([]string, 0),
	}
	seen := make(map[string]bool)
	addNode := func(p string, isDir bool) {
		p = strings.Trim(p, "/")
		if p == "" || seen[p] {
			if isDir {
				m.isDirMap[p] = true
			}
			return
		}
		seen[p] = true
		if isDir {
			m.isDirMap[p] = true
		}
		parent := path.Dir(p)
		if parent == "." || parent == "/" {
			m.roots = append(m.roots, p)
		} else {
			m.childrenMap[parent] = append(m.childrenMap[parent], p)
		}
	}

	for _, e := range entries {
		clean := strings.Trim(e.Path, "/")
		if !e.IsDir && m.firstFile == "" && clean != "" {
			m.firstFile = clean
		}
		parts := strings.Split(clean, "/")
		for i := 0; i < len(parts)-1; i++ {
			dir := strings.Join(parts[:i+1], "/")
			addNode(dir, true)
		}
		addNode(clean, e.IsDir)
	}
	slices.Sort(m.roots)
	for k := range m.childrenMap {
		slices.Sort(m.childrenMap[k])
	}
	return m
}

func renderDriveTreeSidebar(st *state.AppState, ds *drivePageState, activeVolID *ui.Memo[string], pal *ui.Memo[theme.Palette]) {
	treeModel := ui.NewMemoFunc(func() driveTreeModel {
		st.Track(state.DomainData)
		_ = ds.treeRev.Get()
		vid := activeVolID.Get()
		return buildDriveTreeModel(ds.Entries[vid])
	}, func(a, b driveTreeModel) bool {
		return slices.Equal(a.roots, b.roots) && a.firstFile == b.firstFile && maps.Equal(a.isDirMap, b.isDirMap) && maps.EqualFunc(a.childrenMap, b.childrenMap, slices.Equal[[]string])
	})

	// Auto-select first file when SelectedPath is empty.
	ui.Watch(func() string {
		if ds.SelectedPath.Get() != "" {
			return ""
		}
		return treeModel.Get().firstFile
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
		if treeModel.Peek().isDirMap[nodePath] {
			return
		}
		vid := activeVolID.Peek()
		ds.SelectedPath.Set(nodePath)
		if vid != "" {
			fetchDriveFile(st, ds, vid, nodePath, false)
		}
	})

	volInfo := func() protocol.DriveVolume {
		st.Track(state.DomainData)
		_ = ds.treeRev.Get()
		if v, ok := driveVolumeByID(st, activeVolID.Get()); ok {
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

			ui.Show(func() bool { return len(treeModel.Get().roots) == 0 }, func() {
				ui.Column().Key("drv-tree-empty").Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space8), style.Gap(theme.Space6)).Children(func() {
					ui.Text(func() string {
						_ = ds.treeRev.Get()
						if ds.TreeLoading[activeVolID.Get()] {
							return "Loading files..."
						}
						return "No files in this volume yet."
					}).Style(style.TextColor(style.Palette.TextMuted))
				})
			}, func() {
				ui.Tree(
					func() []string { return treeModel.Get().roots },
					func(item string) string { return item },
					func(item string) []string {
						m := treeModel.Get()
						if !m.isDirMap[item] {
							return nil
						}
						kids := m.childrenMap[item]
						if kids == nil {
							return []string{}
						}
						return kids
					},
					func(nodePath string, r ui.TreeRow) {
						isDir := treeModel.Peek().isDirMap[nodePath]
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
						if treeModel.Peek().isDirMap[item] {
							ds.Outline.Toggle(item)
						} else {
							ds.SelectedPath.Set(item)
							if vid := activeVolID.Peek(); vid != "" {
								fetchDriveFile(st, ds, vid, item, false)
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
					_ = ds.treeRev.Get()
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
		_ = ds.readRev.Get()
		return fileTarget{vid: activeVolID.Get(), path: ds.SelectedPath.Get()}
	}, func(t, _ fileTarget) {
		if t.vid == "" || t.path == "" {
			return
		}
		k := driveReadKey(t.vid, t.path)
		if !ds.ReadFetched[k] && !ds.ReadLoading[k] {
			fetchDriveFile(st, ds, t.vid, t.path, false)
		}
	})

	// Markdown and Mermaid files have a rendered preview.
	isMarkdown := func() bool {
		ext := strings.ToLower(path.Ext(ds.SelectedPath.Get()))
		return ext == ".md" || isMermaidExt(ext)
	}

	isModified := func() bool {
		_ = ds.saveRev.Get()
		_ = ds.readRev.Get()
		_ = ds.editorRev.Get()
		vid, curPath := activeVolID.Get(), ds.SelectedPath.Get()
		if ds.EditorState != nil {
			_ = ds.EditorState.Version()
		}
		return ds.modified(vid, curPath) != nil
	}
	// Why the selected file can't be edited, or "".
	problem := func() string {
		_ = ds.readRev.Get()
		return ds.Problems[driveReadKey(activeVolID.Get(), ds.SelectedPath.Get())]
	}
	save := func() {
		vid := activeVolID.Peek()
		curPath := ds.SelectedPath.Peek()
		of := ds.Open[driveReadKey(vid, curPath)]
		if vid == "" || curPath == "" || of == nil || ds.Problems[driveReadKey(vid, curPath)] != "" {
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
		writeDriveFile(st, ds, vid, curPath, text, "Updated "+curPath, base, saved, func() {
			st.Modal = &state.ModalState{
				Kind:         "confirm",
				Title:        fmt.Sprintf("%q has changed", path.Base(curPath)),
				Body:         "A newer version was saved since you began to edit, by an agent or in another window. Replace it with yours, or keep both?",
				ConfirmLabel: "Replace",
				Danger:       true,
				OnConfirm: func() {
					writeDriveFile(st, ds, vid, curPath, text, "Updated "+curPath, nil, saved, nil)
				},
				AltLabel: "Keep Both",
				OnAlt: func() {
					mine := ds.freePath(vid, curPath)
					writeDriveFile(st, ds, vid, mine, text, "Added "+mine, new(string), func() {
						// What was typed since goes along, unsaved.
						of.Buffer.MarkSavedAt(sent)
						delete(ds.Open, driveReadKey(vid, curPath))
						k := driveReadKey(vid, mine) // The same if the file is gone by now.
						ds.Open[k] = &driveOpenFile{Buffer: of.Buffer, Base: ds.Digests[k]}
						fetchDriveFile(st, ds, vid, curPath, true)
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
									delete(ds.ReadFetched, driveReadKey(vid, curPath))
									delete(ds.Open, driveReadKey(vid, curPath))
									ds.Entries[vid] = slices.DeleteFunc(ds.Entries[vid], func(e protocol.DriveEntry) bool {
										return strings.Trim(e.Path, "/") == curPath
									})
									if ds.SelectedPath.Peek() == curPath {
										ds.SelectedPath.Set("")
									}
									ds.treeRev.Set(ds.treeRev.Peek() + 1)
									ds.readRev.Set(ds.readRev.Peek() + 1)
									fetchDriveVolume(st, ds, vid, true)
									st.PushToast(state.ToastInfo, "File deleted", curPath)
								})
							}
							if ds.modified(vid, curPath) == nil {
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
							_ = ds.readRev.Get()
							vid := activeVolID.Get()
							curPath := ds.SelectedPath.Get()
							text := ""
							loaded := false
							if of := ds.Open[driveReadKey(vid, curPath)]; of != nil {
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
						return fmt.Sprintf("%s\x00%s\x00%d\x00%.1f", activeVolID.Get(), ds.SelectedPath.Get(), ds.readRev.Get(), st.Preferences.CodeFontSize)
					}, func(_ string) {
						vid := activeVolID.Peek()
						curPath := ds.SelectedPath.Peek()
						if vid == "" || curPath == "" {
							return
						}
						k := driveReadKey(vid, curPath)
						if ds.modified(vid, curPath) == nil {
							if why := ds.Problems[k]; why != "" {
								theme.EmptyState("doc.text", "This file can't be edited here", why, func() {
									subtleActionButton("drv-read-again", "arrow.clockwise", "Try Again", false, func() {
										fetchDriveFile(st, ds, vid, curPath, true)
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
							ds.Open[k] = &driveOpenFile{Buffer: ed.Buffer, Base: ds.Digests[k]}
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
		_ = ds.treeRev.Get()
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
						_ = ds.treeRev.Get()
						if v, ok := driveVolumeByID(st, activeVolID.Get()); ok {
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
										if v, ok := driveVolumeByID(st, activeVolID.Peek()); ok {
											restore := func() { restoreVolumeVersion(st, ds, &v, ver.Version) }
											unsaved := ds.modifiedIn(v.ID)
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
			if v, ok := driveVolumeByID(st, activeVolID.Get()); ok {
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
				writeDriveFile(st, ds, vid, clean, body, "Added "+clean, new(string), func() {
					ds.SelectedPath.Set(clean)
					ds.readRev.Set(ds.readRev.Peek() + 1)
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
					fetchDriveVolume(st, ds, created.ID, true)
					st.PushToast(state.ToastSuccess, "Volume created", created.Name)
				})
			})
		})
	})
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
	if ds.Digests == nil {
		ds.Digests = make(map[string]string)
	}
	if ds.Problems == nil {
		ds.Problems = make(map[string]string)
	}
	if ds.Open == nil {
		ds.Open = make(map[string]*driveOpenFile)
	}
	if ds.editorRev == nil {
		ds.editorRev = ui.NewSignal(0)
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
		for k := range ds.Open {
			if strings.HasPrefix(k, prefix) {
				delete(ds.Open, k)
			}
		}
		ds.readRev.Set(ds.readRev.Peek() + 1)
		st.Touch(state.DomainData)
		fetchDriveVolume(st, ds, vid, true)
		if sel := ds.SelectedPath.Peek(); sel != "" {
			fetchDriveFile(st, ds, vid, sel, true)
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

// isMermaidExt reports whether ext, lowercased, names a Mermaid file.
func isMermaidExt(ext string) bool { return ext == ".mmd" || ext == ".mermaid" }
