package pages

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// projectSettingsState drives Settings -> Projects & setup: a list of
// projects that drills into one project's detail view.
type projectSettingsState struct {
	// SelectedProjectID is the project whose detail view is open; "" shows
	// the projects list.
	SelectedProjectID *ui.Signal[string]
	// RemovedProjectID remembers the open project after it left st.Projects.
	// If it comes back (failed removal or Undo) while the list is still
	// showing, Settings opens it again.
	RemovedProjectID string

	EnvVars          map[string][]protocol.EnvVar
	EnvVarsFetched   map[string]bool
	problems         map[string]string // why a list couldn't be loaded, by list and project
	EnvVarsLoading   map[string]bool
	Worktrees        map[string][]protocol.Worktree
	WorktreesFetched map[string]bool
	WorktreesLoading map[string]bool

	// EnvDraftProjID is the project that the env draft belongs to.
	EnvDraftProjID string
	setupDrafts    map[string]*setupDraft // By project.
	SetupSaving    *ui.Signal[bool]

	NewEnvKey    *ui.Signal[string]
	NewEnvVal    *ui.Signal[string]
	NewEnvSecret *ui.Signal[bool]

	projRev *ui.Signal[int]
	folders map[string]projectFolder // By project.
	asked   int                      // for a folder

	issueSync *issueSyncForm
}

func newProjectSettingsState() projectSettingsState {
	return projectSettingsState{
		issueSync:         newIssueSyncForm(),
		SelectedProjectID: ui.NewSignal(""),
		EnvVars:           make(map[string][]protocol.EnvVar),
		EnvVarsFetched:    make(map[string]bool),
		problems:          make(map[string]string),
		EnvVarsLoading:    make(map[string]bool),
		Worktrees:         make(map[string][]protocol.Worktree),
		WorktreesFetched:  make(map[string]bool),
		WorktreesLoading:  make(map[string]bool),
		SetupSaving:       ui.NewSignal(false),
		NewEnvKey:         ui.NewSignal(""),
		NewEnvVal:         ui.NewSignal(""),
		NewEnvSecret:      ui.NewSignal(false),
		projRev:           ui.NewSignal(0),
		folders:           make(map[string]projectFolder),
	}
}

// projectFolder is what the project's machine said of its folder last, with an
// empty path if it hasn't answered.
type projectFolder struct {
	path   string
	gone   bool
	cutOff int // the user's own worktrees that need a repair
}

// projectSummary is the comparable part of a Project that Settings shows.
type projectSummary struct {
	ID            string
	Name          string
	Machine       string // where its name alone doesn't tell
	Place         string // the same, with the folder or repository of one of several
	RootPath      string
	RepoIdentity  string
	DefaultBranch string
	InstallScript string
	RunScript     string
}

func summarizeProject(st *state.AppState, p protocol.Project) projectSummary {
	ps := projectSummary{ID: p.ID, Name: p.Name, Machine: st.ProjectMachine(p), Place: st.ProjectPlace(p), RootPath: p.RootPath, RepoIdentity: p.RepoIdentity, DefaultBranch: p.DefaultBranch}
	if p.Setup != nil {
		ps.InstallScript, ps.RunScript = p.Setup.InstallScript, p.Setup.RunScript
	}
	return ps
}

func (ps projectSummary) hasSetup() bool {
	return strings.TrimSpace(ps.InstallScript) != "" || strings.TrimSpace(ps.RunScript) != ""
}

func findProject(st *state.AppState, id string) (protocol.Project, bool) {
	i := slices.IndexFunc(st.Projects, func(p protocol.Project) bool { return p.ID == id })
	if i < 0 {
		return protocol.Project{}, false
	}
	return st.Projects[i], true
}

func (ss *projectSettingsState) bump() { ss.projRev.Set(ss.projRev.Peek() + 1) }

// reconcile follows st.Projects and the sidebar's "Project settings…"
// request, then loads the drafts and data of the open project.
func (ss *projectSettingsState) reconcile(st *state.AppState) {
	has := func(id string) bool { _, ok := findProject(st, id); return ok }
	if want := st.Sidebar.SettingsProjectID; want != "" {
		st.Sidebar.SettingsProjectID = ""
		if has(want) {
			ss.SelectedProjectID.Set(want)
		}
	}
	cur := ss.SelectedProjectID.Peek()
	if cur != "" && !has(cur) {
		ss.RemovedProjectID = cur
		ss.SelectedProjectID.Set("")
		cur = ""
	}
	if cur == "" && ss.RemovedProjectID != "" && has(ss.RemovedProjectID) {
		cur = ss.RemovedProjectID
		ss.SelectedProjectID.Set(cur)
	}
	if cur == "" {
		return
	}
	ss.RemovedProjectID = ""
	// Scripts nobody touched follow the hub.
	for pid, d := range ss.setupDrafts {
		if d.Install.Peek() == d.base[0] && d.Run.Peek() == d.base[1] {
			ss.resetSetupDrafts(st, pid)
		}
	}
	if ss.EnvDraftProjID != cur {
		ss.EnvDraftProjID = cur
		ss.NewEnvKey.Set("")
		ss.NewEnvVal.Set("")
		ss.NewEnvSecret.Set(false)
	}
	ss.fetchEnvVars(st, cur, false)
	ss.fetchWorktrees(st, cur, false)
}

// setupDraft is what is being written in a project's setup scripts. It stays
// while other projects are open.
type setupDraft struct {
	Install, Run *ui.Signal[string]
	base         [2]string // The scripts that the edit began from.
}

// SetupDraft returns what is being written in the scripts of project pid.
func (ss *projectSettingsState) SetupDraft(st *state.AppState, pid string) *setupDraft {
	d := ss.setupDrafts[pid]
	if d == nil {
		if ss.setupDrafts == nil {
			ss.setupDrafts = make(map[string]*setupDraft)
		}
		proj, _ := findProject(st, pid)
		ps := summarizeProject(st, proj)
		d = &setupDraft{Install: ui.NewSignal(ps.InstallScript), Run: ui.NewSignal(ps.RunScript), base: [2]string{ps.InstallScript, ps.RunScript}}
		ss.setupDrafts[pid] = d
	}
	return d
}

func (ss *projectSettingsState) resetSetupDrafts(st *state.AppState, pid string) {
	proj, ok := findProject(st, pid)
	if !ok {
		return
	}
	ps, d := summarizeProject(st, proj), ss.SetupDraft(st, pid)
	d.base = [2]string{ps.InstallScript, ps.RunScript}
	d.Install.Set(ps.InstallScript)
	d.Run.Set(ps.RunScript)
}

// unsavedSetup names the projects whose scripts have unsaved changes.
func (ss *projectSettingsState) unsavedSetup(st *state.AppState) []string {
	var out []string
	for pid, d := range ss.setupDrafts {
		if d.Install.Peek() != d.base[0] || d.Run.Peek() != d.base[1] {
			out = append(out, "Setup scripts of "+projectName(st, pid))
		}
	}
	return out
}

func (ss *projectSettingsState) fetchEnvVars(st *state.AppState, pid string, refresh bool) {
	if pid == "" || ss.EnvVarsLoading[pid] || (!refresh && ss.EnvVarsFetched[pid]) {
		return
	}
	ss.EnvVarsLoading[pid] = true
	var res protocol.ProjectEnvListResult
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodProjectEnvList, protocol.ProjectEnvListParams{
			Scope:   protocol.EnvScopeProject,
			ScopeID: pid,
		}, &res)
	}, func(err error) {
		ss.EnvVarsLoading[pid] = false
		ss.EnvVarsFetched[pid] = true
		ss.problems["env "+pid] = errText(err)
		if err != nil {
			ss.bump()
			return
		}
		ss.EnvVars[pid] = res.Vars
		ss.bump()
	})
}

// listEmpty is what stands in the place of an empty list: that there is
// nothing, or why it couldn't be loaded.
func (ss *projectSettingsState) listEmpty(list, none, failed string) func() string {
	return func() string {
		_ = ss.projRev.Get()
		if why := ss.problems[list]; why != "" {
			return failed + why
		}
		return none
	}
}

// fetchFolder asks the project's machine about its folder.
func (ss *projectSettingsState) fetchFolder(st *state.AppState, pid string) {
	delete(ss.folders, pid)
	ss.asked++
	mine := ss.asked
	p, _ := findProject(st, pid)
	if p.RootPath == "" || st.IsCloudProviderHost(p.HostID) {
		return
	}
	var res protocol.ProjectInspectDirResult
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodProjectInspectDir, protocol.ProjectInspectDirParams{HostID: p.HostID, Path: p.RootPath}, &res)
	}, func(err error) {
		if mine != ss.asked || err != nil || res.Path == "" {
			return
		}
		ss.folders[pid] = projectFolder{p.RootPath, !res.IsDir, res.CutOffWorktrees}
		ss.bump()
	})
}

func (ss *projectSettingsState) fetchWorktrees(st *state.AppState, pid string, refresh bool) {
	if pid == "" || ss.WorktreesLoading[pid] || (!refresh && ss.WorktreesFetched[pid]) {
		return
	}
	ss.WorktreesLoading[pid] = true
	var res protocol.WorktreeListResult
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodWorktreeList, protocol.WorktreeListParams{
			ProjectID:       pid,
			IncludeArchived: true,
		}, &res)
	}, func(err error) {
		ss.WorktreesLoading[pid] = false
		ss.WorktreesFetched[pid] = true
		ss.problems["worktrees "+pid] = errText(err)
		if err != nil {
			ss.bump()
			return
		}
		ss.Worktrees[pid] = res.Worktrees
		ss.bump()
	})
}

// openProject opens pid's detail view and refreshes its worktrees, which
// threads create in the background.
func (ss *projectSettingsState) openProject(st *state.AppState, pid string) {
	ss.SelectedProjectID.Set(pid)
	ss.fetchWorktrees(st, pid, true)
}

// setWorktree replaces worktree wid of pid in the cache.
func (ss *projectSettingsState) setWorktree(pid, wid string, update func(*protocol.Worktree)) {
	if i := slices.IndexFunc(ss.Worktrees[pid], func(w protocol.Worktree) bool { return w.ID == wid }); i >= 0 {
		update(&ss.Worktrees[pid][i])
	}
	ss.bump()
}

// projectPathLine is the second line of a project: its path, its repo, or
// a faint "No local path".
func projectPathLine(ps projectSummary, pal *ui.Memo[theme.Palette]) {
	if line := nonEmpty(ps.RootPath, ps.RepoIdentity); line != "" {
		if ps.Machine != "" {
			line = ps.Machine + " · " + line
		}
		if ps.RootPath == "" && ps.Place != ps.Machine {
			line = ps.Place
		}
		theme.Small.Apply(ui.Text(line)).
			Style(style.Font("monospace"), style.TextColor(func() style.Color { return pal.Get().TextMuted }), style.SingleLine(phoneKit() == nil), style.MinWidth(0))
		return
	}
	theme.Small.Apply(ui.Text(strings.TrimPrefix(ps.Machine+" · No local path", " · "))).
		Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.SingleLine(true))
}

func branchChip(ps projectSummary) ui.Element {
	return theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "arrow.triangle.branch", Label: nonEmpty(ps.DefaultBranch, "main")})
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func (p *Pages) renderSettingsProjectsWorktrees(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings.projectSettingsState
	if p.phone != nil { // each project has a screen of its own
		renderProjectsList(st, q, pal, p.phone.AddProject, p.phone.OpenProject)
		return
	}

	type reconcileKey struct {
		rev uint64
		sel string
	}
	ui.Watch(func() reconcileKey {
		return reconcileKey{st.Track(state.DomainData, state.DomainSidebar, state.DomainNav), ss.SelectedProjectID.Get()}
	}, func(_, _ reconcileKey) {
		ss.reconcile(st)
		st.TrackUnsaved("setup", func() []string { return ss.unsavedSetup(st) })
	})

	openAddModal := func() {
		st.OpenAddProjectModal("", "", func(proj protocol.Project) {
			if proj.ID == "" {
				return
			}
			st.UpsertProject(proj)
			ss.openProject(st, proj.ID)
			ss.fetchEnvVars(st, proj.ID, true)
		})
	}

	ui.DynamicOn(ss.SelectedProjectID.Get, func(pid string) {
		if pid == "" {
			renderProjectsList(st, q, pal, openAddModal, func(id string) { ss.openProject(st, id) })
			return
		}
		renderProjectDetail(st, ss, pid, q, pal)
	})
}

func renderProjectsList(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette], openAddModal func(), open func(id string)) {
	type headerKey struct {
		title string
		count int
	}
	ui.DynamicOn(func() headerKey {
		st.Track(state.DomainData, state.DomainConnection)
		title := "Linked Local Repositories"
		if st.IsRemoteHub() {
			title = phoneText("Linked Hub Repositories ("+st.ActiveHubLabel()+")", "On this hub")
		}
		return headerKey{title, len(st.Projects)}
	}, func(k headerKey) {
		var trailing func()
		if k.count > 0 {
			trailing = func() {
				theme.CountChip(k.count)
				setPrimaryButton("proj-open-add-modal", "plus", "Add Project", openAddModal)
			}
		}
		setGroupTitle(k.title, trailing)
	})

	projects := func() []projectSummary {
		st.Track(state.DomainData)
		out := make([]projectSummary, len(st.Projects))
		for i, pr := range st.Projects {
			out[i] = summarizeProject(st, pr)
		}
		return out
	}
	type listKey struct {
		empty      bool
		unanswered string
	}
	ui.DynamicOn(func() listKey { return listKey{len(projects()) == 0, st.UnansweredNames()} }, func(now listKey) {
		setCard("proj-list-card", func() {
			if now.empty && now.unanswered != "" {
				theme.EmptyState("folder", now.unanswered+" didn't answer", "What projects are there isn't known. No other machine has any.",
					func() {
						setPrimaryButton("proj-read-again", "arrow.clockwise", "Try Again", func() { st.ReadProjects(st.RunBackend) })
						setButton("proj-open-add-modal", "plus", "Add Project", false, openAddModal)
					})
				return
			}
			if now.empty {
				theme.EmptyState("folder", "No projects linked",
					"Add a local repository or clone from GitHub to configure setup scripts, environment variables, and git worktrees.",
					func() { setPrimaryButton("proj-open-add-modal", "plus", "Add Project", openAddModal) })
				return
			}
			ui.For(projects, func(ps projectSummary) string { return ps.ID }, func(ps projectSummary) {
				renderProjectRow(ps, q, pal, open)
			})
		})
	})
}

func renderProjectRow(ps projectSummary, q func() string, pal *ui.Memo[theme.Palette], open func(id string)) {
	matched := func() bool {
		query := q()
		return query != "" && matchesQuery(query, ps.Name, ps.RootPath, ps.DefaultBranch, ps.RepoIdentity)
	}
	ui.ButtonBase().Key("set-proj-"+ps.ID).
		Label(ps.Name).
		Style(
			style.Width(style.Fill),
			style.MinHeight(56),
			style.Padding(theme.Space12, theme.Space16),
			style.Align(style.Center),
			style.Justify(style.SpaceBetween),
			style.Gap(theme.Space12),
			style.Wrap(phoneKit() != nil),
			style.Cursor(style.CursorPointer),
			theme.HoverFade,
			style.Dynamic(func() style.Attr {
				cp := pal.Get()
				base := style.Transparent
				if matched() {
					base = cp.Accent.Alpha(0.07)
				}
				return style.Of(
					style.Background(base),
					style.Hover(style.Background(cp.Hover)),
					style.Pressed(style.Background(cp.Active)),
				)
			}),
		).
		OnClick(func() { open(ps.ID) }).
		Children(func() {
			ui.Row().Style(style.Grow(1), style.Shrink(1), setBeside(200), style.Align(style.Center), style.Gap(theme.Space12)).Children(func() {
				ui.DynamicOn(func() style.Color { return pal.Get().TextSecondary }, func(c style.Color) {
					theme.Icon("folder", theme.IconRow, c)
				})
				ui.Column().Style(style.Gap(theme.Space2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.MinWidth(0)).Children(func() {
						theme.Label(theme.BodyStrong, ps.Name, style.Color{}).Style(style.SingleLine(true))
						ui.Show(matched, func() { theme.TonalChip(theme.ToneAccent, "Match") })
					})
					projectPathLine(ps, pal)
				})
			})
			ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				if ps.hasSetup() {
					theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "terminal", Label: "Setup"})
				}
				branchChip(ps)
				ui.DynamicOn(func() style.Color { return pal.Get().TextMuted }, func(c style.Color) {
					theme.Icon("chevron.right", theme.IconControl, c)
				})
			})
		})
}

func renderProjectDetail(st *state.AppState, ss *projectSettingsState, pid string, q func() string, pal *ui.Memo[theme.Palette]) {
	proj := ui.NewMemo(func() projectSummary {
		st.Track(state.DomainData)
		p, _ := findProject(st, pid)
		return summarizeProject(st, p)
	})

	if phoneKit() == nil {
		renderProjectDetailNav(st, ss, pid)
	}

	ui.DynamicOn(proj.Get, func(ps projectSummary) {
		if ps.ID == "" {
			return
		}
		renderProjectHeader(st, ss, ps, pal)
	})
	renderProjectFolder(st, ss, pid, proj, q, pal)

	setGroupTitle("GitHub issues", nil)
	renderIssueSyncCard(st, ss.issueSync, pid, "Sync issues with GitHub", q, pal)

	renderProjectSetupScripts(st, ss, pid, proj, pal)
	renderProjectEnvVars(st, ss, pid, pal)
	renderProjectWorktrees(st, ss, pid, pal)

	setGroupTitle("Danger zone", nil)
	ui.DynamicOn(proj.Get, func(ps projectSummary) {
		setCard("proj-danger-card", func() {
			settingRowItem("proj-remove", "Remove project",
				"Unlink "+ps.Name+" from Nova. Local files and git history on disk stay untouched.",
				"remove delete unlink project", q, pal, func() {
					setButton("set-proj-rm-"+pid, "trash", "Remove project", true, func() {
						shell.ConfirmRemoveProject(st, pid)
					})
				})
		})
	})
}

func renderProjectDetailNav(st *state.AppState, ss *projectSettingsState, pid string) {
	ui.Row().Key("proj-detail-nav").
		Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).
		Children(func() {
			setAction("proj-back-btn", theme.ButtonGhost, "chevron.left", "All projects", func() {
				ss.SelectedProjectID.Set("")
			})
			ui.DynamicOn(func() int {
				st.Track(state.DomainData)
				return len(st.Projects)
			}, func(n int) {
				if n < 2 {
					return
				}
				labelFor := func(id string) string {
					st.Track(state.DomainData)
					i := slices.IndexFunc(st.Projects, func(p protocol.Project) bool { return p.ID == id })
					if i < 0 {
						return ""
					}
					return st.ProjectLabel(st.Projects[i])
				}
				ids := func() []string {
					out := make([]string, len(st.Projects))
					for i, p := range st.Projects {
						out[i] = p.ID
					}
					return out
				}
				current := ui.NewSignal(pid)
				ui.SelectNamed(current, ids, labelFor).
					Key("proj-switcher").
					Label("Switch project").
					Style(style.Width(180), style.Height(28)).
					OnChange(func() {
						if id := current.Peek(); slices.Contains(ids(), id) {
							ss.openProject(st, id)
						}
					})
			})
		})
}

func renderProjectHeader(st *state.AppState, ss *projectSettingsState, ps projectSummary, pal *ui.Memo[theme.Palette]) {
	setBox("proj-header-card").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(phoneKit() != nil)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space12), style.Grow(1), style.Shrink(1), setBeside(200)).Children(func() {
				ui.DynamicOn(func() style.Color { return pal.Get().TextSecondary }, func(c style.Color) {
					theme.Icon("folder", theme.IconEmpty, c)
				})
				ui.Column().Style(style.Gap(theme.Space2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
						theme.Label(theme.Title, ps.Name, style.Color{}).
							Style(style.SingleLine(true), style.TextColor(func() style.Color { return pal.Get().Text }))
						branchChip(ps)
						ui.DynamicOn(func() string {
							st.Track(state.DomainConnection)
							if !st.IsRemoteHub() {
								return ""
							}
							return st.ActiveHubLabel()
						}, func(hub string) {
							if hub != "" {
								theme.NeutralChip(hub)
							}
						})
					})
					projectPathLine(ps, pal)
				})
			})
			ui.DynamicOn(func() [2]int {
				_ = ss.projRev.Get()
				return [2]int{len(ss.EnvVars[ps.ID]), len(ss.Worktrees[ps.ID])}
			}, func(n [2]int) {
				ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
					if n[0] > 0 {
						theme.NeutralChip(plural(n[0], "env", "env"))
					}
					if n[1] > 0 {
						theme.NeutralChip(plural(n[1], "worktree", "worktrees"))
					}
				})
			})
		})
	})
}

// renderProjectFolder has the user choose another folder, and says so if the
// project's is gone.
func renderProjectFolder(st *state.AppState, ss *projectSettingsState, pid string, proj *ui.Memo[projectSummary], q func() string, pal *ui.Memo[theme.Palette]) {
	path := func() string { return proj.Get().RootPath }
	ss.fetchFolder(st, pid)
	ui.Watch(path, func(_, _ string) {
		ss.fetchFolder(st, pid)
		ss.fetchWorktrees(st, pid, true)
	})
	type shown struct {
		projectFolder
		at string
	}
	ui.DynamicOn(func() shown {
		_ = ss.projRev.Get()
		return shown{ss.folders[pid], path()}
	}, func(f shown) {
		p, _ := findProject(st, pid)
		if f.at == "" || st.IsCloudProviderHost(p.HostID) {
			return
		}
		title, desc := "Project folder", "Choose where the project is after you moved or renamed its folder."
		if f.path == f.at && f.gone {
			title, desc = "Folder not found", "Nova can't find "+f.at+" on "+st.HostDisplayName(p.HostID)+". If you moved or renamed it, choose where it is now."
		} else if f.path == f.at && f.cutOff > 0 {
			desc += " " + plural(f.cutOff, "worktree that Nova didn't make has", "worktrees that Nova didn't make have") + " lost this repository: run git worktree repair in the folder, with their paths."
		}
		setGroupTitle("Folder", nil)
		setCard("proj-folder-card", func() {
			settingRowItem("proj-folder", title, desc, "folder path moved renamed change", q, pal, func() {
				setButton("set-proj-folder-"+pid, "folder", "Change Folder…", false, func() {
					p, _ := findProject(st, pid)
					if k := phoneKit(); k != nil {
						k.ChangeFolder(p)
						return
					}
					st.OpenChangeFolderModal(p)
				})
			})
		})
	})
}

func renderProjectSetupScripts(st *state.AppState, ss *projectSettingsState, pid string, proj *ui.Memo[projectSummary], pal *ui.Memo[theme.Palette]) {
	draft := ss.SetupDraft(st, pid)
	isDirty := func() bool {
		ps := proj.Get()
		return draft.Install.Get() != ps.InstallScript || draft.Run.Get() != ps.RunScript
	}
	helper := func(text string) {
		theme.Small.Apply(ui.Text(text)).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
	}
	save := func() {
		if ss.SetupSaving.Peek() {
			return
		}
		install, run := draft.Install.Peek(), draft.Run.Peek()
		ss.SetupSaving.Set(true)
		hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, protocol.MethodProjectSetupUpdate, protocol.ProjectSetupUpdateParams{
				ProjectID:     pid,
				InstallScript: install,
				RunScript:     run,
			}, nil)
		}, func(err error) {
			ss.SetupSaving.Set(false)
			if err != nil {
				st.PushToast(state.ToastError, "Save setup scripts failed", err.Error())
				return
			}
			if i := slices.IndexFunc(st.Projects, func(p protocol.Project) bool { return p.ID == pid }); i >= 0 {
				setup := protocol.ProjectSetup{ProjectID: pid}
				if old := st.Projects[i].Setup; old != nil {
					setup = *old
				}
				setup.InstallScript, setup.RunScript = install, run
				st.Projects[i].Setup = &setup
				draft.base = [2]string{install, run}
				st.Touch(state.DomainData)
			}
			ss.bump()
			st.PushToast(state.ToastSuccess, "Setup scripts saved", projectName(st, pid))
		})
	}

	setGroupTitle("Setup scripts", nil)
	setBox("proj-setup-card").Children(func() {
		setFieldLabel("Install script")
		helper("Runs automatically when Nova creates a new worktree.")
		setTextArea(draft.Install, 72).
			Placeholder("go mod download && npm ci").
			Key("proj-install-script").
			Style(style.Font("monospace"))
		setFieldLabel("Dev / run script")
		helper("Command used to start the project's dev server.")
		setTextArea(draft.Run, 60).
			Placeholder("go run ./cmd/server").
			Key("proj-run-script").
			Style(style.Font("monospace"))
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
			ui.Row().Style(style.Grow(1), style.Align(style.Center)).Children(func() {
				ui.Show(isDirty, func() {
					theme.Small.Apply(ui.Text("Unsaved changes")).
						Style(style.TextColor(func() style.Color { return pal.Get().Tone(theme.ToneWarning).Ink }))
				})
			})
			ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				ui.Show(isDirty, func() {
					setAction("proj-setup-reset", theme.ButtonGhost, "", "Reset", func() {
						ss.resetSetupDrafts(st, pid)
					})
				})
				ui.DynamicOn(func() [2]bool { return [2]bool{isDirty(), ss.SetupSaving.Get()} }, func(k [2]bool) {
					dirty, saving := k[0], k[1]
					v := theme.ButtonSecondary
					if dirty {
						v = theme.ButtonPrimary
					}
					b := setSpecButton("proj-setup-save", theme.ButtonSpec{Variant: v, Icon: "checkmark", Label: "Save scripts", Loading: saving, Disabled: !dirty})
					if dirty {
						b.OnClick(save)
					}
				})
			})
		})
	})
}

func renderProjectEnvVars(st *state.AppState, ss *projectSettingsState, pid string, pal *ui.Memo[theme.Palette]) {
	add := func() {
		k := strings.TrimSpace(ss.NewEnvKey.Peek())
		if k == "" {
			return
		}
		val, sec := ss.NewEnvVal.Peek(), ss.NewEnvSecret.Peek()
		var saved protocol.EnvVar
		hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, protocol.MethodProjectEnvSet, protocol.ProjectEnvSetParams{
				Scope: protocol.EnvScopeProject, ScopeID: pid, Key: k, Value: val, Secret: sec,
			}, &saved)
		}, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, "Save env var failed", err.Error())
				return
			}
			if saved.Key == "" {
				saved = protocol.EnvVar{ID: nextLocalID("env"), Scope: protocol.EnvScopeProject, ScopeID: pid, Key: k, Value: val, Secret: sec}
			}
			if i := slices.IndexFunc(ss.EnvVars[pid], func(x protocol.EnvVar) bool { return x.Key == saved.Key }); i >= 0 {
				ss.EnvVars[pid][i] = saved
			} else {
				ss.EnvVars[pid] = append(ss.EnvVars[pid], saved)
			}
			if ss.SelectedProjectID.Peek() == pid {
				ss.NewEnvKey.Set("")
				ss.NewEnvVal.Set("")
				ss.NewEnvSecret.Set(false)
			}
			ss.bump()
			st.PushToast(state.ToastSuccess, "Environment variable saved", saved.Key)
		})
	}
	del := func(key string) {
		hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, protocol.MethodProjectEnvDelete, protocol.ProjectEnvDeleteParams{
				Scope: protocol.EnvScopeProject, ScopeID: pid, Key: key,
			}, nil)
		}, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, "Delete env var failed", err.Error())
				return
			}
			ss.EnvVars[pid] = slices.DeleteFunc(ss.EnvVars[pid], func(x protocol.EnvVar) bool { return x.Key == key })
			ss.bump()
		})
	}

	setGroupTitle("Environment variables", func() {
		setAction("env-refresh", theme.ButtonGhost, "arrow.clockwise", "Refresh", func() {
			ss.fetchEnvVars(st, pid, true)
		})
	})
	setBox("proj-env-card").Children(func() {
		theme.Small.Apply(ui.Text("Injected into agent runs and setup scripts for this project.")).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
		setForget(ss.NewEnvVal)
		setLine(theme.Space6).Children(func() {
			setMonoField(ss.NewEnvKey).Placeholder("KEY").Key("env-new-key").Label("Environment variable key").Style(style.Width(170))
			setMonoField(ss.NewEnvVal).Placeholder("value").Key("env-new-val").Label("Environment variable value").Style(style.Grow(1))
			setCheckbox(ss.NewEnvSecret, "Secret").Key("env-sec")
			setAction("env-add", theme.ButtonSecondary, "plus", "Add", add)
		})
		envList := ui.NewMemoFunc(func() []protocol.EnvVar {
			_ = ss.projRev.Get()
			return slices.Clone(ss.EnvVars[pid])
		}, slices.Equal)
		ui.Show(func() bool { return len(envList.Get()) == 0 }, func() {
			theme.Small.Apply(ui.Text(ss.listEmpty("env "+pid, "No environment variables configured for this project.", "Couldn't load the environment variables: "))).
				Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }))
		}, func() {
			setRows("env-rows", func() {
				ui.For(envList.Get, func(ev protocol.EnvVar) string { return nonEmpty(ev.ID, ev.Key) }, func(item protocol.EnvVar) {
					rowKey := nonEmpty(item.ID, item.Key)
					setListItem("env-row-"+rowKey).Style(style.MinHeight(theme.RowHeight), style.Padding(theme.Space2, 0)).Children(func() {
						valDisp := item.Value
						if item.Secret {
							valDisp = "••••••••"
						}
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Shrink(1), setBeside(180), style.Wrap(phoneKit() != nil)).Children(func() {
							theme.Mono.Apply(ui.Text(item.Key)).Style(style.TextColor(func() style.Color { return pal.Get().Text }))
							theme.Mono.Apply(ui.Text(valDisp)).Style(style.TextColor(func() style.Color { return pal.Get().TextMuted }), style.SingleLine(phoneKit() == nil), style.MinWidth(0))
							if item.Secret {
								theme.NeutralChip("Secret")
							}
						})
						setIconButton("env-del-"+rowKey, "xmark", phoneText("Delete env var", "Delete "+item.Key)).
							OnClick(func() { del(item.Key) })
					})
				})
			})
		})
	})
}

func renderProjectWorktrees(st *state.AppState, ss *projectSettingsState, pid string, pal *ui.Memo[theme.Palette]) {
	setGroupTitle("Managed git worktrees", func() {
		setAction("wt-refresh", theme.ButtonGhost, "arrow.clockwise", "Refresh", func() {
			ss.fetchWorktrees(st, pid, true)
		})
	})
	setBox("proj-worktrees-card").Children(func() {
		theme.Small.Apply(ui.Text("Isolated git checkouts created by Nova threads for this project.")).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
		wtList := ui.NewMemoFunc(func() []protocol.Worktree {
			_ = ss.projRev.Get()
			return slices.Clone(ss.Worktrees[pid])
		}, func(a, b []protocol.Worktree) bool {
			return slices.EqualFunc(a, b, func(x, y protocol.Worktree) bool {
				return x.ID == y.ID && x.Branch == y.Branch && x.Path == y.Path && x.Dirty == y.Dirty && (x.ArchivedAt == nil) == (y.ArchivedAt == nil)
			})
		})
		ui.Show(func() bool { return len(wtList.Get()) == 0 }, func() {
			theme.Small.Apply(ui.Text(ss.listEmpty("worktrees "+pid, "No active Nova worktrees for this project yet.", "Couldn't load the worktrees: "))).
				Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }))
		}, func() {
			setRows("wt-rows", func() {
				ui.For(wtList.Get, func(wt protocol.Worktree) string { return wt.ID }, func(w protocol.Worktree) {
					renderWorktreeRow(st, ss, pid, w, pal)
				})
			})
		})
	})
}

func renderWorktreeRow(st *state.AppState, ss *projectSettingsState, pid string, w protocol.Worktree, pal *ui.Memo[theme.Palette]) {
	wid := w.ID
	setListItem("wt-row-" + wid).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1), setBeside(200), style.Gap(theme.Space2)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(phoneKit() != nil)).Children(func() {
				theme.BodyStrong.Apply(ui.Text(w.Branch)).Style(style.TextColor(func() style.Color { return pal.Get().Text }), style.SingleLine(phoneKit() == nil))
				switch {
				case w.ArchivedAt != nil:
					theme.TonalChip(theme.ToneNeutral, "Archived")
				case w.Dirty:
					theme.TonalChip(theme.ToneWarning, "Dirty")
				default:
					theme.TonalChip(theme.ToneSuccess, "Clean")
				}
			})
			theme.Small.Apply(ui.Text(w.Path)).
				Style(style.TextColor(func() style.Color { return pal.Get().TextMuted }), style.Font("monospace"), style.SingleLine(phoneKit() == nil), style.MinWidth(0))
		})
		ui.Row().Style(style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
			if w.ArchivedAt != nil {
				setButton("wt-rest-"+wid, "arrow.clockwise", "Restore", false, func() {
					var updated protocol.Worktree
					hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
						return hub.Call(ctx, protocol.MethodWorktreeRestore, protocol.IDParams{ID: wid}, &updated)
					}, func(err error) {
						if err != nil {
							st.PushToast(state.ToastError, "Restore worktree failed", err.Error())
							return
						}
						ss.setWorktree(pid, wid, func(x *protocol.Worktree) {
							if updated.ID != "" {
								*x = updated
							} else {
								x.ArchivedAt = nil
							}
						})
						st.PushToast(state.ToastSuccess, "Worktree restored", w.Branch)
					})
				})
			} else {
				setButton("wt-arch-"+wid, "tray.full", "Archive", false, func() {
					var updated protocol.Worktree
					hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
						return hub.Call(ctx, protocol.MethodWorktreeArchive, protocol.IDParams{ID: wid}, &updated)
					}, func(err error) {
						if err != nil {
							st.PushToast(state.ToastError, "Archive worktree failed", err.Error())
							return
						}
						now := time.Now()
						ss.setWorktree(pid, wid, func(x *protocol.Worktree) {
							if updated.ID != "" {
								*x = updated
							} else {
								x.ArchivedAt = &now
							}
						})
						st.PushToast(state.ToastInfo, "Worktree archived", w.Branch)
					})
				})
			}
			setButton("wt-del-"+wid, "trash", "Delete", true, func() {
				confirmDeleteWorktree(st, ss, pid, w)
			})
		})
	})
}

// confirmDeleteWorktree asks before removing a worktree folder from disk.
func confirmDeleteWorktree(st *state.AppState, ss *projectSettingsState, pid string, w protocol.Worktree) {
	st.Modal = &state.ModalState{
		Kind:         "confirm",
		Title:        fmt.Sprintf("Delete worktree %q?", w.Branch),
		Body:         "This removes the worktree folder from disk. The branch " + w.Branch + " is kept. Files that Git ignores, such as .env, are deleted with the folder.",
		ConfirmLabel: "Delete",
		Danger:       true,
		TargetID:     w.ID,
		OnConfirm: func() {
			hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
				return hub.Call(ctx, protocol.MethodWorktreeDelete, protocol.WorktreeDeleteParams{ID: w.ID}, nil)
			}, func(err error) {
				if err != nil {
					st.PushToast(state.ToastError, "Delete worktree failed", err.Error())
					return
				}
				ss.Worktrees[pid] = slices.DeleteFunc(ss.Worktrees[pid], func(x protocol.Worktree) bool { return x.ID == w.ID })
				ss.bump()
				st.PushToast(state.ToastInfo, "Worktree deleted", w.Branch)
			})
		},
	}
	st.Touch(state.DomainModal)
}
