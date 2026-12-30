package mobile

import (
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/drive"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const drivePage = string(state.RouteDrive)

func init() {
	registerPage(phonePage{
		Key: drivePage, Title: "Drive", Icon: "externaldrive", Order: 25,
		Render: renderDrivePage,
		ItemTitle: func(st *state.AppState, id string) string {
			at := parseDriveAt(id)
			if at.file != "" {
				return path.Base(at.file)
			}
			if at.folder != "" {
				return path.Base(at.folder)
			}
			v, _ := drive.VolumeByID(st, at.volume)
			return nonEmpty(v.Name, "Volume")
		},
	})
}

// driveAt is a file or a folder of a volume; "" for its top.
type driveAt struct{ volume, folder, file string }

func (a driveAt) id() string {
	if a.file != "" {
		return a.volume + "//" + a.file
	}
	return strings.TrimSuffix(a.volume+"/"+a.folder, "/")
}

func parseDriveAt(id string) driveAt {
	volume, folder, _ := strings.Cut(id, "/")
	if file, ok := strings.CutPrefix(folder, "/"); ok {
		return driveAt{volume: volume, file: file}
	}
	return driveAt{volume: volume, folder: strings.Trim(folder, "/")}
}

// driveUI is what the Drive page holds.
type driveUI struct {
	*drive.State
	history   *ui.Signal[bool]            // a volume shows its versions, not its files
	pulled    map[string]*ui.Signal[bool] // by volume: its list was pulled down, and is being read
	newSheet  *ui.Signal[bool]
	newName   *ui.Signal[string]
	files     map[string]*openFile // by drive.ReadKey, with where they are scrolled to
	fileSheet *ui.Signal[bool]
	newPath   *ui.Signal[string]
}

func newDriveUI() *driveUI {
	return &driveUI{State: drive.New(), history: ui.NewSignal(false), pulled: make(map[string]*ui.Signal[bool]), newSheet: ui.NewSignal(false), newName: ui.NewSignal(""),
		files: make(map[string]*openFile), fileSheet: ui.NewSignal(false), newPath: ui.NewSignal("")}
}

// onlyDrafts also has what is on its way of them: see drive.State.OnlyDrafts.
func (ds *driveUI) onlyDrafts() any {
	next := newDriveUI()
	next.State = ds.OnlyDrafts()
	return next
}

func (ds *driveUI) pulledOf(volume string) *ui.Signal[bool] {
	if ds.pulled[volume] == nil {
		ds.pulled[volume] = ui.NewSignal(false)
	}
	return ds.pulled[volume]
}

// openDriveLink opens the volume or the file that dest links to.
func (s *Shell) openDriveLink(dest string) bool {
	route, ok := state.ParseNovaEntityRoute(dest)
	if !ok || route.Kind != state.RouteDrive || route.Section != "" {
		return false
	}
	mygo.Haptics.Selection()
	at := driveAt{volume: route.ID}
	if at.volume != "" {
		at.file = strings.Trim(route.SubPath, "/")
	}
	perHub(s, newDriveUI).history.Set(false)
	s.openPage(drivePage, at.id())
	return true
}

func renderDrivePage(st *state.AppState, s *Shell, id string) {
	ds := perHub(s, newDriveUI)
	switch at := parseDriveAt(id); {
	case at.file != "":
		renderDriveFile(st, s, ds, at)
	case id != "":
		renderDriveVolume(st, s, ds, at)
	default:
		renderDriveVolumes(st, s, ds)
	}
}

// driveRow is a volume, a folder, a file or a version in a list.
type driveRow struct {
	key, icon, title, meta string
	opens                  string // the item of the page that it leads to
	volume                 string // of a version
	version                int
	current, file, edited  bool
	first, last            bool
}

func counted(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + one + "s"
}

func withAge(c *ui.Context, meta string, at time.Time) string {
	if at.IsZero() {
		return meta
	}
	return meta + " · " + shortAgo(c.Now(), at)
}

func endRows(rows []driveRow) []driveRow {
	if n := len(rows); n > 0 {
		rows[0].first, rows[n-1].last = true, true
	}
	return rows
}

func renderDriveVolumes(st *state.AppState, s *Shell, ds *driveUI) {
	c := ui.Current()
	rows := ui.NewMemoFunc(func() []driveRow {
		_ = st.Track(state.DomainData)
		var out []driveRow
		for _, v := range drive.VolumesForScope(st.DriveVolumes, ds.ScopeFilter.Get()) {
			meta := counted(v.FileCount, "file") + " · " + drive.Size(v.TotalBytes) + " · v" + strconv.Itoa(max(v.CurrentVersion, 1))
			out = append(out, driveRow{key: v.ID, icon: "externaldrive", title: v.Name, meta: withAge(c, meta, v.UpdatedAt), opens: v.ID})
		}
		return endRows(out)
	}, slices.Equal)
	mount := drive.NewMount(st, func() string { return s.LastThreadID }, func() {})
	add := func() {
		mygo.Haptics.Selection()
		if strings.TrimSpace(ds.newName.Peek()) == "" {
			ds.newName.Set(ds.NewName())
		}
		ds.newSheet.Set(true)
	}
	ui.Box().Key("mobile-drive").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(8, 0, 4, 0), style.Gap(8), style.NoShrink(true)).Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					cur := ds.ScopeFilter.Get()
					edgeScroll(ui.ScrollView().Key("mobile-drive-scopes").Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)), ScreenMargin, 8, func() {
						for _, sc := range drive.Scopes {
							n := strconv.Itoa(len(drive.VolumesForScope(st.DriveVolumes, sc.Scope)))
							ChoiceChip("drive-scope-"+string(sc.Scope), ChoiceChipSpec{Label: sc.Label + " " + n, Selected: sc.Scope == cur, AccessLabel: "Show " + sc.Label + ", " + n}).OnClick(func() {
								mygo.Haptics.Selection()
								ds.ScopeFilter.Set(sc.Scope)
							})
						}
					})
				})
				renderDriveOffline(st, func() bool { return len(rows.Get()) > 0 })
				ui.Dynamic(func() { renderDriveMountRow(st, s, mount) })
			})
			ui.Show(func() bool { return len(rows.Get()) > 0 }, func() {
				renderDriveRows(st, s, ds, rows, nil, nil)
			}, func() {
				ui.Dynamic(func() {
					if issuesOffline(st) {
						EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The volumes appear once the app reaches the hub again."})
						return
					}
					EmptyState(theme.EmptyStateSpec{Icon: "externaldrive", Title: "No Drive volumes in this scope", Body: "A volume is a versioned folder that agents and people share: notes, instructions, and snapshots."})
				})
			})
		})
		FloatingButton("New volume", plusIcon).Key("mobile-drive-fab").Style(style.Position(style.Absolute), style.Right(16), style.Bottom(16)).OnClick(add)
	})
	renderNewVolumeSheet(st, s, ds)
}

func renderDriveOffline(st *state.AppState, any func() bool) {
	ui.Dynamic(func() {
		if issuesOffline(st) && any() {
			ui.Row().Style(style.Width(style.Fill), style.Padding(4, ScreenMargin)).Children(func() {
				Notice(theme.ToneWarning, "Not connected to the hub. This list may be out of date.")
			})
		}
	})
}

// renderDriveMountRow shows where the machine of the last chat has its volumes.
func renderDriveMountRow(st *state.AppState, s *Shell, mount *drive.Mount) {
	where := mount.Path.Get()
	if where == "" {
		return
	}
	_ = st.Track(state.DomainThreads)
	title := "Mount path"
	if th, ok := st.KnownThread(s.LastThreadID); ok {
		title = "Mount path of " + threadDisplayTitle(*th)
	}
	ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin)).Children(func() {
		Group(func() {
			GroupRow("drive-mount", GroupRowSpec{Title: title, Subtitle: where, Static: true, Trailing: func() {
				busy := mount.Busy.Get()
				Button("mobile-drive-sync", ButtonSpec{Variant: ButtonSecondary, Compact: true, Label: "Sync now", Loading: busy, Disabled: busy}).OnClick(func() {
					mygo.Haptics.Light()
					mount.Sync()
				})
			}})
		})
	})
}

func renderDriveVolume(st *state.AppState, s *Shell, ds *driveUI, at driveAt) {
	c := ui.Current()
	ds.Follow(st, func() string { return at.volume })
	volume := func() protocol.DriveVolume {
		_ = st.Track(state.DomainData)
		_ = ds.TreeRev.Get()
		v, _ := drive.VolumeByID(st, at.volume)
		return v
	}
	rows := ui.NewMemoFunc(func() []driveRow {
		cur := volume().CurrentVersion
		if ds.history.Get() {
			return versionRows(c, at.volume, ds.Versions[at.volume], cur)
		}
		_, _ = ds.ReadRev.Get(), ds.SaveRev.Get()
		return folderRows(c, ds, at)
	}, slices.Equal)
	pulled := ds.pulledOf(at.volume)
	refresh := func() {
		ds.FetchVolume(st, at.volume, true)
		pulled.Set(ds.Loading(st, at.volume))
	}
	ui.Watch(ds.TreeRev.Get, func(_, _ int) { // counts the loads that are done
		pulled.Set(pulled.Peek() && ds.Loading(st, at.volume))
	})
	ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		renderDriveList(st, s, ds, at, volume, rows, pulled, refresh)
		ui.Show(func() bool { return !ds.history.Get() && volume().ID != "" }, func() {
			FloatingButton("New file", plusIcon).Key("mobile-drive-file-fab").Style(style.Position(style.Absolute), style.Right(16), style.Bottom(16)).OnClick(func() {
				mygo.Haptics.Selection()
				ds.newPath.Set(ds.FreePath(at.volume, path.Join(at.folder, "untitled.md")))
				ds.fileSheet.Set(true)
			})
		})
	})
	newFileSheet(st, s, ds, at)
}

func renderDriveList(st *state.AppState, s *Shell, ds *driveUI, at driveAt, volume func() protocol.DriveVolume, rows *ui.Memo[[]driveRow], pulled *ui.Signal[bool], refresh func()) {
	ui.Column().Key("mobile-drive-volume").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 4, ScreenMargin), style.Gap(8), style.NoShrink(true)).Children(func() {
			ui.Dynamic(func() {
				v, on := volume(), 0
				if ds.history.Get() {
					on = 1
				}
				SegmentedFit("mobile-drive-part", on, []Segment{{Label: "Files", Count: strconv.Itoa(v.FileCount)}, {Label: "History", Count: strconv.Itoa(len(ds.Versions[at.volume]))}}, func(i int) { ds.history.Set(i == 1) })
				place := drive.Size(v.TotalBytes) + " · v" + strconv.Itoa(max(v.CurrentVersion, 1))
				if at.folder != "" {
					place = v.Name + "/" + at.folder
				}
				Label(Meta, place, style.Color{}).Style(style.Padding(0, 4))
				if why := ds.Trouble[at.volume]; why != "" && len(rows.Get()) > 0 {
					Notice(theme.ToneDanger, "This couldn't be read again. "+why)
				}
			})
		})
		renderDriveOffline(st, func() bool { return len(rows.Get()) > 0 })
		ui.Show(func() bool { return len(rows.Get()) > 0 }, func() {
			renderDriveRows(st, s, ds, rows, pulled, refresh)
		}, func() {
			ui.ScrollView().Key("mobile-drive-empty").PullToRefresh(pulled, refresh).Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				ui.Dynamic(func() { renderVolumeEmpty(st, ds, at, volume(), refresh) })
			})
		})
	})
}

func renderVolumeEmpty(st *state.AppState, ds *driveUI, at driveAt, v protocol.DriveVolume, refresh func()) {
	why := ds.Trouble[at.volume]
	switch {
	case issuesOffline(st):
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The files appear once the app reaches the hub again."})
	case v.ID == "":
		EmptyState(theme.EmptyStateSpec{Icon: "externaldrive", Title: "This volume isn't here", Body: "It was removed, or belongs to another hub."})
	case !ds.TreeFetched[at.volume]:
		phoneLoading("Loading files…")
	case why != "":
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "This volume couldn't be read", Body: why, Action: func() {
			Button("mobile-drive-again", ButtonSpec{Variant: ButtonSecondary, Icon: "arrow.clockwise", Label: "Try again"}).OnClick(refresh)
		}})
	case ds.history.Get():
		EmptyState(theme.EmptyStateSpec{Icon: "clock", Title: "No versions yet", Body: "Each change of a file is kept as a version of the volume."})
	default:
		EmptyState(theme.EmptyStateSpec{Icon: "folder", Title: "No files here", Body: "Agents and people put files here."})
	}
}

// folderRows are the folders and then the files of at.
func folderRows(c *ui.Context, ds *driveUI, at driveAt) []driveRow {
	entries := ds.Listed(at.volume)
	tree := drive.BuildTree(entries)
	names := tree.Roots
	if at.folder != "" {
		names = tree.Children[at.folder]
	}
	files := make(map[string]protocol.DriveEntry, len(entries))
	for _, e := range entries {
		files[strings.Trim(e.Path, "/")] = e
	}
	var folders, rest []driveRow
	for _, p := range names {
		if tree.IsDir[p] {
			folders = append(folders, driveRow{key: "folder-" + p, icon: "folder", title: path.Base(p), meta: counted(len(tree.Children[p]), "item"), opens: driveAt{volume: at.volume, folder: p}.id()})
		} else {
			row := driveRow{key: "file-" + p, icon: "doc.text", title: path.Base(p), meta: withAge(c, drive.Size(files[p].Size), files[p].UpdatedAt), opens: driveAt{volume: at.volume, file: p}.id(), file: true, edited: ds.Modified(at.volume, p) != nil}
			if ds.Gone(at.volume, p) {
				row.meta = "No longer there"
			}
			rest = append(rest, row)
		}
	}
	return endRows(append(folders, rest...))
}

func versionRows(c *ui.Context, volume string, versions []protocol.DriveVersion, current int) []driveRow {
	var out []driveRow
	for _, v := range versions {
		n := strconv.Itoa(v.Version)
		out = append(out, driveRow{key: "v" + n, title: nonEmpty(v.Message, "Snapshot"), meta: withAge(c, "v"+n+" · "+counted(v.FileCount, "file"), v.CreatedAt), volume: volume, version: v.Version, current: v.Version == current})
	}
	return endRows(out)
}

func renderDriveRows(st *state.AppState, s *Shell, ds *driveUI, rows *ui.Memo[[]driveRow], pulled *ui.Signal[bool], refresh func()) {
	ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
		list := ui.List(rows.Get, func(r driveRow) string { return r.key }, func(r driveRow, _ ui.ListRow) {
			renderDriveRow(st, s, ds, r)
		}).Key("mobile-drive-scroll").TrackScroll(s.screenScroll(st)).
			Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(8, ScreenMargin, 96, ScreenMargin))
		if refresh != nil {
			list.PullToRefresh(pulled, refresh)
		}
	})
}

func renderDriveRow(st *state.AppState, s *Shell, ds *driveUI, r driveRow) {
	cardRow(ui.Column(), r.first, r.last).Children(func() {
		inset := ScreenMargin
		if r.icon != "" {
			inset += IconRow + rowGap
		}
		if !r.first {
			theme.Divider().Style(style.Margin(0, 0, 0, inset))
		}
		row := ui.Row().Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center))
		if r.opens != "" {
			row.Role(ui.RoleButton).Label(r.title + ", " + r.meta).OnClick(func() {
				mygo.Haptics.Selection()
				if !strings.Contains(r.opens, "/") {
					ds.history.Set(false) // a volume opens at its files
				}
				s.openPage(drivePage, r.opens)
			})
			PressFill(row, theme.Palette{})
		}
		row.Children(func() {
			if r.icon != "" {
				ink := style.Palette.TextMuted
				if r.opens != "" && !r.file {
					ink = style.Palette.Accent
				}
				theme.Icon(r.icon, IconRow, ink).Style(style.NoShrink(true))
			}
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
				Label(RowTitle, r.title, style.Color{}).Style(style.MaxLines(2))
				theme.Tabular(Label(Meta, r.meta, style.Color{})).Style(style.SingleLine(true))
			})
			switch {
			case r.current:
				Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneAccent, Label: "Current"})
			case r.version != 0:
				ui.Dynamic(func() {
					Button("mobile-drive-restore", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Restore", AccessLabel: "Restore v" + strconv.Itoa(r.version), Disabled: ds.Restoring(r.volume)()}).OnClick(func() {
						mygo.Haptics.Light()
						ds.AskRestore(st, r.volume, r.version)
					})
				})
			case r.edited:
				Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneInfo, Label: "Not saved"})
			case r.opens != "":
				theme.Icon("chevron.right", 13, style.Palette.TextMuted).Style(style.NoShrink(true))
			}
		})
	})
}

func renderNewVolumeSheet(st *state.AppState, s *Shell, ds *driveUI) {
	ui.OnCleanup(func() { ds.newSheet.Set(false) })
	Sheet(ds.newSheet, SheetSpec{Detents: []float32{0.6}, Label: "New volume"}, func() {
		// The button is up here, so that the keyboard doesn't cover it.
		ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			Label(SheetTitle, "New volume", style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
			ui.Dynamic(func() {
				busy := ds.Creating()()
				off := busy || strings.TrimSpace(ds.newName.Get()) == ""
				Button("mobile-drive-create", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Create", AccessLabel: "Create volume", Loading: busy, Disabled: off}).OnClick(func() {
					mygo.Haptics.Light()
					ds.Create(st, ds.newName.Peek(), func(id string) {
						ds.newName.Set("")
						if ds.newSheet.Peek() {
							ds.newSheet.Set(false)
							s.openPage(drivePage, id)
						}
					})
				})
			})
		})
		sheetInset().Style(style.Gap(8)).Children(func() {
			Field("mobile-drive-name", ds.newName, FieldSpec{Label: "Name"})
			ui.Dynamic(func() {
				i := slices.IndexFunc(drive.Scopes, func(sc struct {
					Scope protocol.DriveVolumeScope
					Label string
				}) bool {
					return sc.Scope == ds.ScopeFilter.Get()
				})
				Label(Meta, "Scope: "+drive.Scopes[i].Label, style.Color{}).Style(style.Padding(0, 4))
			})
		})
	})
}
