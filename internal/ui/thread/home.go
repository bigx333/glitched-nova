package thread

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// OnAddProjectFolder is an optional native directory-picker hook wired by the
// desktop host (cmd/nova/gui.go) or tests. When set, clicking "Browse…" in
// HomeView's inline Add project panel or selecting "+ Add project…" in
// ComposerFooter opens a native folder picker and passes the chosen directory
// path to cb on the UI thread.
var OnAddProjectFolder func(cb func(path string))

// newHomeComposerState builds a composerState initialized for HomeView (or
// LaunchPickers) without writing signals during the view body pass.
func newHomeComposerState(st *state.AppState) *composerState {
	preHost := consumeHomeHostID(st)
	hydrated := consumeHomeComposeDraft(st)
	quotes := st.TakeChatQuotes("")

	snap := computeComposerDefaults(composerDefaultsSnapshot{}, st, "")
	if preHost != "" {
		snap.HostID = st.NormalizeLaunchHostID(preHost)
	} else if snap.HostID != "" {
		snap.HostID = st.NormalizeLaunchHostID(snap.HostID)
	}
	hostProjects := st.ProjectsForHost(snap.HostID)
	if len(hostProjects) > 0 {
		if snap.ProjectID == "" || !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == snap.ProjectID }) {
			snap.ProjectID = hostProjects[0].ID
		}
		if snap.RunOn == "" || snap.RunOn == "scratch" || snap.RunOn == "existing_worktree" {
			snap.RunOn = "worktree"
		}
	} else {
		snap.ProjectID = ""
		snap.RunOn = "scratch"
	}

	draft, anns := quotesIntoDraft(hydrated, quotes)
	caretEnd := len(quotes) > 0

	cs := &composerState{
		Initialized:     snap.Initialized,
		UserPickedModel: snap.UserPickedModel,
		PendingCaretEnd: caretEnd,
		Draft:           ui.NewSignal(draft),
		ProviderID:      ui.NewSignal(snap.ProviderID),
		ModelID:         ui.NewSignal(snap.ModelID),
		Effort:          ui.NewSignal(snap.Effort),
		Speed:           ui.NewSignal(snap.Speed),
		PermissionMode:  ui.NewSignal(snap.PermissionMode),
		FolderID:        ui.NewSignal(snap.FolderID),
		TagIDs:          ui.NewSignalFunc(snap.TagIDs, slices.Equal),
		HostID:          ui.NewSignal(snap.HostID),
		ProjectID:       ui.NewSignal(snap.ProjectID),
		RunOn:           ui.NewSignal(snap.RunOn),
		Branch:          ui.NewSignal(snap.Branch),
	}
	cs.mountAnnotations = anns
	cs.initSignals()
	return cs
}

// HomeView renders the New Thread (/new) screen:
//   - a Display greeting and one line that states where the thread will run
//   - the hero composer (MinHeight 156)
//   - the Host / Project / Worktree / Branch row under the card
//   - with a project: starters and, when the sidebar is hidden, recent threads. Otherwise:
//     the setup checklist
func HomeView(st *state.AppState) ui.Element {
	c := ui.Current()
	if st == nil {
		st = state.NewAppState(nil)
	}
	pFn := func() theme.Palette {
		st.Track(state.DomainTheme)
		return threadPaletteCtx(c, st)
	}
	canvasBgFn := func() s.Color {
		st.Track(state.DomainTheme)
		if st.HasCanvasBackground() {
			return s.Color{}
		}
		return pFn().Canvas
	}

	root := ui.Row().Key("nova-home-root").
		Style(s.Grow(1), s.Gap(theme.Space8), s.Width(s.Fill), s.Height(s.Fill), s.Background(canvasBgFn), s.Overflow(s.Clip))

	cs := newHomeComposerState(st)
	postMountAnnotations(c, st, cs, "")
	attachThreadDropTarget(root, st, cs, "", func() bool { return false })
	if cs.Draft.Peek() != "" {
		c.Post(func() {
			if cs.Editor.Valid() {
				cs.Editor.Focus()
			}
		})
	}
	// Trigger remote host provider load once after mount if needed.
	if hid := cs.HostID.Peek(); hid != "" {
		c.Post(func() { ensureHostProvidersLoaded(st, cs, hid) })
	}

	// Sync subsequent route navigation payloads, quotes, and host projects inside Watch's apply.
	type homeSyncKey struct {
		ver    uint64
		hostID string
		projID string
		skip   bool
	}
	ui.Watch(func() homeSyncKey {
		return homeSyncKey{
			ver:    st.Track(state.DomainNav, state.DomainData, state.DomainThreads),
			hostID: cs.HostID.Get(),
			projID: cs.ProjectID.Get(),
			skip:   cs.SkipProjectSetup.Get(),
		}
	}, func(_, _ homeSyncKey) {
		if preHost := consumeHomeHostID(st); preHost != "" {
			selectHomeHost(st, cs, preHost)
		} else if hid := cs.HostID.Peek(); hid != "" && st.NormalizeLaunchHostID(hid) != hid {
			selectHomeHost(st, cs, hid)
		}
		if hydrated := consumeHomeComposeDraft(st); hydrated != "" {
			cs.resetDraft(hydrated)
			ui.Flush()
			if cs.Editor.Valid() {
				cs.Editor.Focus()
			}
		}
		if applyChatQuotes(st, cs, "") && cs.Editor.Valid() {
			ui.Flush()
			cs.editor.caretToEnd()
			cs.Editor.Focus()
		}
		hostProjects := st.ProjectsForHost(cs.HostID.Peek())
		if pid := cs.ProjectID.Peek(); pid != "" && !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == pid }) {
			cs.ProjectID.Set("")
			cs.WorktreePath.Set("")
			cs.UserPickedBranch = false
		}
		if cs.ProjectID.Peek() == "" && len(hostProjects) > 0 && !cs.SkipProjectSetup.Peek() {
			cs.ProjectID.Set(hostProjects[0].ID)
			cs.UserPickedBranch = false
		}
	})

	root.Children(func() {
		size := root.Size()
		tide := func() bool {
			st.Track(state.DomainTheme, state.DomainData)
			return st.ActiveBackgroundMode() == theme.BgEffectTide
		}
		ui.Watch(cs.Draft.Get, func(next, prev string) {
			if next != prev && next != "" && !c.Preferences().ReduceMotion && tide() {
				cs.light.Pulse(c.Now())
			}
		})
		// Drawn last, over the whole view.
		defer renderThreadDropOverlay("home-link-drop", cs, pFn)

		ui.ScrollView().Key("nova-home-scroll").
			Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(s.Fill),
				s.Dynamic(func() s.Attr {
					if !tide() {
						return s.Attr{}
					}
					p := pFn()
					return s.Of(s.Radius(theme.PanelRadius), s.Background(p.Canvas), s.BorderWidth(theme.HairlineWidth), s.BorderColor(p.Border))
				})).
			Children(func() {
				centerCol := ui.Column().Key("nova-home-center").
					Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Padding(0, 0, theme.Space32, 0),
						s.MinHeight(func() s.Length {
							if heroMinH := size.Get().Height; heroMinH > 0 {
								return s.Length(heroMinH - 2*theme.HairlineWidth)
							}
							return s.Percent(100)
						}),
					)
				centerCol.Children(func() {
					ui.Show(tide, func() {
						ui.Box().Key("home-tide").PassThrough(true).Style(s.Width(s.Fill), s.Height(func() float32 {
							h := size.Get().Height
							st.Track(state.DomainData, state.DomainThreads)
							if len(st.ProjectsForHost(cs.HostID.Get())) == 0 {
								h -= 136
							}
							return min(max(h-448, 132), 420)
						}), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) { cs.light.Paint(p, r, ui.Untrack(pFn), false) })
					})
					ui.Column().Key("nova-home-hero").
						Style(s.Width(s.Fill), s.MaxWidth(768), s.Padding(0, theme.Space24), s.When(tide, s.Margin(-theme.Space24, 0, 0, 0))).
						Children(func() {
							ui.Column().Key("nova-home-greeting").
								Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8), s.Padding(0, 0, theme.Space24, 0)).
								Children(func() {
									theme.Display.Apply(ui.Text("What should we build?")).Style(s.FontSize(func() float32 { return min(theme.Display.Spec().Size, max(21, (size.Get().Width-54)/11)) })).
										Style(s.TextColor(func() s.Color { return pFn().Text }), s.SingleLine(true))
								})

							renderComposer(st, cs, composerOptions{
								KeyPrefix:         "home",
								IsHome:            true,
								KeepDraftOnSubmit: false,
								SubmitLabel:       "Start",
								Placeholder:       "Ask anything, / for commands, @ for context",
								OnSubmit: func(prompt string) {
									launchNewThread(st, cs, prompt)
								},
							})

							// Keep the project, worktree and branch together, opposite the host.
							renderHomeControlBar(st, cs, "home")
							homeWorkspaceHint(st, cs)

							ui.Column().Key("nova-home-below").
								Style(s.Width(s.Fill), s.Gap(theme.Space24), s.Padding(theme.Space24, 0, 0, 0)).
								Children(func() {
									ui.Dynamic(func() {
										st.Track(state.DomainData, state.DomainThreads)
										hostProjects := st.ProjectsForHost(cs.HostID.Get())
										if len(hostProjects) == 0 {
											renderHomeSetup(homeSetupSteps(st, cs))
											return
										}
										renderHomeStarters(cs, homeStarters(st, homeActiveProject(st, cs)))
										st.Track(state.DomainSidebar)
										if !st.Sidebar.Open {
											renderHomeJumpBackIn(st, homeRecentThreads(st, 3))
										}

									})
								})
						})
				})
			})
		renderProjectOverview(st, cs, size)
	})

	return root
}

// homeTargetLine states in plain words where a new thread will run.
func homeTargetLine(st *state.AppState, cs *composerState) string {
	hostID := cs.HostID.Get()
	where := "on " + st.HostDisplayName(hostID)
	switch {
	case st.IsCloudProviderHost(hostID):
		where = "in a cloud sandbox"
		if pid, ok := state.ParseCloudProviderHostID(hostID); ok && state.SandboxProviderIsLocal(pid) {
			where = "in a local Docker sandbox"
		}
	case st.IsLocalMacHost(hostID):
		where = "on this Mac"
	}
	proj := homeActiveProject(st, cs)
	if proj == nil {
		return "Runs in a scratch workspace " + where + "."
	}
	bs := currentHomeBranchState(st, cs)
	switch {
	case bs.Base && !st.IsCloudProviderHost(hostID):
		return "Runs in " + proj.Name + " on a new worktree from " + bs.Branch + ", " + where + "."
	case bs.Branch != "":
		return "Runs in " + proj.Name + " on " + bs.Branch + ", " + where + "."
	}
	return "Runs in " + proj.Name + ", " + where + "."
}

func consumeHomeComposeDraft(st *state.AppState) string {
	if st == nil {
		return ""
	}
	var draft string
	if strings.TrimSpace(st.CommandPalette.ComposeDraft) != "" {
		draft = st.CommandPalette.ComposeDraft
		st.CommandPalette.ComposeDraft = ""
	}
	if tab := st.ActiveTab(); tab != nil && tab.Route.Kind == state.RouteNew {
		if strings.TrimSpace(tab.Route.Query) != "" {
			if draft == "" {
				draft = tab.Route.Query
			}
			tab.Route.Query = ""
			if tab.HistoryIdx >= 0 && tab.HistoryIdx < len(tab.History) && tab.History[tab.HistoryIdx].Kind == state.RouteNew {
				tab.History[tab.HistoryIdx].Query = ""
			}
		}
	}
	return draft
}

func worktreeShortName(wt protocol.Worktree) string {
	if strings.TrimSpace(wt.Name) != "" {
		return strings.TrimSpace(wt.Name)
	}
	if strings.TrimSpace(wt.Path) != "" {
		return filepath.Base(wt.Path)
	}
	if strings.TrimSpace(wt.Branch) != "" {
		return strings.TrimSpace(wt.Branch)
	}
	return wt.ID
}

func worktreeMenuLabel(wt protocol.Worktree) string {
	label := worktreeShortName(wt)
	if wt.Branch != "" && wt.Branch != label {
		label += " (" + wt.Branch + ")"
	}
	if wt.Dirty {
		label += " · dirty"
	}
	return label
}

func consumeHomeHostID(st *state.AppState) string {
	if st == nil {
		return ""
	}
	tab := st.ActiveTab()
	if tab == nil || tab.Route.Kind != state.RouteNew || strings.TrimSpace(tab.Route.ID) == "" {
		return ""
	}
	hostID := strings.TrimSpace(tab.Route.ID)
	tab.Route.ID = ""
	if tab.HistoryIdx >= 0 && tab.HistoryIdx < len(tab.History) && tab.History[tab.HistoryIdx].Kind == state.RouteNew {
		tab.History[tab.HistoryIdx].ID = ""
	}
	return hostID
}

func ensureHostProvidersLoaded(st *state.AppState, cs *composerState, hostID string) {
	if st == nil || st.Backend == nil || cs == nil || !st.IsRemoteHost(hostID) || st.IsCloudProviderHost(hostID) || len(st.ProvidersForHost(hostID)) != 0 {
		return
	}
	if cs.HostProvidersRequested == nil {
		cs.HostProvidersRequested = make(map[string]bool)
	}
	if cs.HostProvidersRequested[hostID] {
		return
	}
	cs.HostProvidersRequested[hostID] = true
	var res protocol.ProviderListResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hostID}, &res)
	}, func(err error) {
		if err == nil && len(res.Providers) > 0 {
			st.SetHostProviders(hostID, res.Providers)
		}
	})
}

func selectHomeHost(st *state.AppState, cs *composerState, hostID string) {
	if cs == nil {
		return
	}
	cs.initSignals()
	norm := st.NormalizeLaunchHostID(hostID)
	cs.HostID.Set(norm)
	if len(cs.LinkedThreads.Peek()) > 0 {
		cs.LinkedThreads.Update(func(prev []protocol.LinkedThreadRef) []protocol.LinkedThreadRef {
			return slices.DeleteFunc(slices.Clone(prev), func(r protocol.LinkedThreadRef) bool {
				_, ok := linkableThread(st, cs, "", r.ThreadID)
				return !ok
			})
		})
	}
	cs.WorktreePath.Set("")
	cs.ShowCustomWorktreeInput.Set(false)
	cs.UserPickedBranch = false

	hostProjects := st.ProjectsForHost(norm)
	if len(hostProjects) > 0 {
		cs.ProjectID.Set(hostProjects[0].ID)
		cs.SkipProjectSetup.Set(false)
		if r := cs.RunOn.Peek(); r == "" || r == "scratch" || r == "existing_worktree" {
			cs.RunOn.Set("worktree")
		}
	} else {
		cs.ProjectID.Set("")
		if cs.RequireProject.Peek() {
			cs.RunOn.Set("")
		} else {
			cs.RunOn.Set("scratch")
		}
	}

	// Re-evaluate selected model against the newly selected host's providers.
	groups := groupedProvidersForHost(st, norm)
	provID := cs.ProviderID.Peek()
	modID := cs.ModelID.Peek()
	if len(groups) > 0 && !modelExistsInGroups(groups, provID, modID) {
		cs.UserPickedModel = false
		if pid, mid, ok := pickDefaultProviderModel(groups, provID); ok {
			provID, modID = pid, mid
			cs.ProviderID.Set(pid)
			cs.ModelID.Set(mid)
		}
	} else if len(groups) == 0 && st != nil && st.IsCloudProviderHost(norm) && provID != "" && !state.IsSandboxCompatibleProvider(provID) {
		cs.UserPickedModel = false
		provID, modID = "", ""
		cs.ProviderID.Set("")
		cs.ModelID.Set("")
	}
	if cs.Speed.Peek() != protocol.ModelSpeedStandard && modelExistsInGroups(groups, provID, modID) {
		if !slices.Contains(supportedSpeedsForModel(groups, provID, modID), cs.Speed.Peek()) {
			cs.Speed.Set(protocol.ModelSpeedStandard)
		}
	}

	ensureHostProvidersLoaded(st, cs, norm)
}

func hostMenuSubtitle(h protocol.Host) string {
	parts := make([]string, 0, 3)
	if h.Sandbox != nil && h.Sandbox.ProviderID != "" {
		parts = append(parts, state.SandboxProviderShortName(h.Sandbox.ProviderID))
	}
	if h.Status != "" {
		parts = append(parts, string(h.Status))
	}
	if h.Platform != "" || h.Arch != "" {
		parts = append(parts, strings.Trim(h.Platform+"/"+h.Arch, "/"))
	} else if h.Sandbox != nil && h.Sandbox.Size != "" {
		parts = append(parts, h.Sandbox.Size)
	}
	return strings.Join(parts, " · ")
}

// worktreeBranchPrefix is the prefix the daemon gives branches of new Nova
// worktrees (internal/daemon/runtime/git/worktree.go).
const worktreeBranchPrefix = "glitched-nova/"

// homeBranchState is the branch the launch bar shows and submits for the
// selected workspace mode.
type homeBranchState struct {
	// Base is set when Branch is the ref a new worktree or sandbox branches
	// from, which the user can pick. Otherwise Branch is the branch already
	// checked out in the target directory and is read-only; "" hides it.
	Base   bool
	Branch string
}

// resolveHomeBranchState is the one place that decides which branch a launch
// uses. A new worktree or sandbox branches from the user's pick or the
// project's default branch, never from whatever happens to be checked out.
// Checkout and existing-worktree launches run on the branch already on disk.
func resolveHomeBranchState(st *state.AppState, cs *composerState, proj *protocol.Project, selectedWT *protocol.Worktree, fetched protocol.GitBranchesResult, hasFetched bool) homeBranchState {
	if proj == nil {
		return homeBranchState{}
	}
	defaultBranch := strings.TrimSpace(proj.DefaultBranch)
	current := strings.TrimSpace(fetched.Current)
	hostID := cs.HostID.Get()
	runOn := cs.RunOn.Get()
	if !st.IsCloudProviderHost(hostID) {
		switch runOn {
		case "checkout":
			return homeBranchState{Branch: cmp.Or(current, defaultBranch, "main")}
		case "existing_worktree":
			if hasFetched && current != "" {
				return homeBranchState{Branch: current}
			}
			if selectedWT != nil && strings.TrimSpace(selectedWT.Branch) != "" {
				return homeBranchState{Branch: strings.TrimSpace(selectedWT.Branch)}
			}
			return homeBranchState{}
		}
	}

	known := func(b string) bool {
		return b != "" && (!hasFetched || len(fetched.Branches) == 0 || b == current || slices.Contains(fetched.Branches, b))
	}
	picked := strings.TrimSpace(cs.Branch.Get())
	firstPrimary := ""
	for _, b := range fetched.Branches {
		if b = strings.TrimSpace(b); b != "" && !strings.HasPrefix(b, worktreeBranchPrefix) {
			firstPrimary = b
			break
		}
	}
	base := cmp.Or(current, defaultBranch, "main")
	if strings.HasPrefix(current, worktreeBranchPrefix) && firstPrimary != "" {
		base = firstPrimary
	}
	switch {
	case cs.UserPickedBranch && known(picked):
		base = picked
	case known(defaultBranch):
		base = defaultBranch
	case slices.Contains(fetched.Branches, "main"):
		base = "main"
	case slices.Contains(fetched.Branches, "master"):
		base = "master"
	}
	return homeBranchState{Base: true, Branch: base}
}

// homeBranchLookupHostID returns the host that owns the checkout inspected by
// git.branches. Cloud sandboxes are synthetic until launch, so a local project
// launched in Cloud still reads its branch list from its source host.
func homeBranchLookupHostID(st *state.AppState, cs *composerState, proj *protocol.Project) string {
	hostID := cs.HostID.Get()
	if st != nil && st.IsCloudProviderHost(hostID) && proj != nil && strings.TrimSpace(proj.RootPath) != "" && !st.IsCloudProviderHost(proj.HostID) {
		return proj.HostID
	}
	return hostID
}

// currentHomeBranchState resolves the launch branch from cached git.branches
// results without starting a request.
func currentHomeBranchState(st *state.AppState, cs *composerState) homeBranchState {
	proj := homeActiveProject(st, cs)
	fetched, ok := cs.BranchCache[branchCacheKey(homeBranchLookupHostID(st, cs, proj), composerWorkspaceRoot(st, cs, ""), "")]
	return resolveHomeBranchState(st, cs, proj, selectedHomeWorktree(st, cs), fetched, ok)
}

func homeActiveProject(st *state.AppState, cs *composerState) *protocol.Project {
	hostProjects := st.ProjectsForHost(cs.HostID.Get())
	pid := cs.ProjectID.Get()
	for i := range hostProjects {
		if hostProjects[i].ID == pid {
			return &hostProjects[i]
		}
	}
	return nil
}

func selectedHomeWorktree(st *state.AppState, cs *composerState) *protocol.Worktree {
	if cs.RunOn.Get() != "existing_worktree" || strings.TrimSpace(cs.WorktreePath.Get()) == "" {
		return nil
	}
	wts := st.WorktreesForProject(cs.ProjectID.Get())
	wp := cs.WorktreePath.Get()
	for i := range wts {
		if wts[i].Path == wp {
			return &wts[i]
		}
	}
	return nil
}

// selectHomeRunOn switches the workspace mode. It keeps cs.Branch, the user's
// base branch, so a detour through another mode never changes it.
func selectHomeRunOn(cs *composerState, mode, worktreePath string) {
	cs.RunOn.Set(mode)
	cs.WorktreePath.Set(worktreePath)
	cs.ShowCustomWorktreeInput.Set(false)
}

// baseBranchMenuGroups orders base-branch choices: the default branch, the
// checked-out branch, then the rest. Nova worktree branches go in their own
// group so they never crowd out normal branches.
func baseBranchMenuGroups(proj *protocol.Project, fetched protocol.GitBranchesResult, selected string) (primary, worktree []string) {
	add := func(b string) {
		b = strings.TrimSpace(b)
		if b == "" || slices.Contains(primary, b) || slices.Contains(worktree, b) {
			return
		}
		if strings.HasPrefix(b, worktreeBranchPrefix) {
			worktree = append(worktree, b)
		} else {
			primary = append(primary, b)
		}
	}
	add(proj.DefaultBranch)
	add(fetched.Current)
	for _, b := range fetched.Branches {
		add(b)
	}
	add(selected)
	for _, r := range proj.Repos {
		add(r.BaseBranch)
	}
	return primary, worktree
}

type homeBarSnap struct {
	hostID           string
	hostProjects     []protocol.Project
	activeProject    *protocol.Project
	hasProject       bool
	isCloud          bool
	projLabel        string
	root             string
	lookupHost       string
	fetchedBranches  protocol.GitBranchesResult
	hasFetched       bool
	selectedWT       *protocol.Worktree
	branchState      homeBranchState
	showHostSelector bool
	runOn            string
	wtPath           string
}

func renderHomeControlBar(st *state.AppState, cs *composerState, keyPrefix string) {
	c := ui.Current()
	cs.initSignals()
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "home"
	}
	pFn := func() theme.Palette {
		st.Track(state.DomainTheme)
		return threadPaletteCtx(c, st)
	}

	snapFn := func() homeBarSnap {
		st.Track(state.DomainData, state.DomainThreads)
		cs.BranchRev.Get()
		hostID := cs.HostID.Get()
		hostProjects := st.ProjectsForHost(hostID)
		activeProject := homeActiveProject(st, cs)
		hasProject := activeProject != nil
		isCloud := st.IsCloudProviderHost(hostID)
		projLabel := "No project (Scratch)"
		if cs.RequireProject.Get() {
			projLabel = "Select project…"
		}
		if hasProject {
			projLabel = activeProject.Name
		}
		root := ""
		lookupHost := ""
		var fetchedBranches protocol.GitBranchesResult
		hasFetched := false
		if hasProject {
			root = composerWorkspaceRoot(st, cs, "")
			if root != "" {
				lookupHost = homeBranchLookupHostID(st, cs, activeProject)
				if key := branchCacheKey(lookupHost, root, ""); key != "" && cs.BranchCache != nil {
					fetchedBranches, hasFetched = cs.BranchCache[key]
				}
			}
		}
		selectedWT := selectedHomeWorktree(st, cs)
		branchState := resolveHomeBranchState(st, cs, activeProject, selectedWT, fetchedBranches, hasFetched)
		showHostSelector := len(st.Hosts) > 1 || st.HasConfiguredSandboxProvider() || st.IsRemoteHost(hostID) || st.IsRemoteHub()
		return homeBarSnap{
			hostID:           hostID,
			hostProjects:     hostProjects,
			activeProject:    activeProject,
			hasProject:       hasProject,
			isCloud:          isCloud,
			projLabel:        projLabel,
			root:             root,
			lookupHost:       lookupHost,
			fetchedBranches:  fetchedBranches,
			hasFetched:       hasFetched,
			selectedWT:       selectedWT,
			branchState:      branchState,
			showHostSelector: showHostSelector,
			runOn:            cs.RunOn.Get(),
			wtPath:           cs.WorktreePath.Get(),
		}
	}

	// Trigger lazy git.branches load cleanly on mount and whenever project/host/root changes.
	c.Post(func() {
		s := ui.Untrack(snapFn)
		if s.hasProject && s.root != "" {
			ensureBranchesLoaded(st, cs, s.lookupHost, s.root, "")
		}
		if s.branchState.Base && cs.Branch.Peek() != s.branchState.Branch {
			cs.Branch.Set(s.branchState.Branch)
		}
	})
	type branchSyncKey struct {
		hasProject bool
		lookupHost string
		root       string
		base       bool
		branch     string
	}
	ui.Watch(func() branchSyncKey {
		s := snapFn()
		return branchSyncKey{
			hasProject: s.hasProject,
			lookupHost: s.lookupHost,
			root:       s.root,
			base:       s.branchState.Base,
			branch:     s.branchState.Branch,
		}
	}, func(cur, _ branchSyncKey) {
		if cur.hasProject && cur.root != "" {
			ensureBranchesLoaded(st, cs, cur.lookupHost, cur.root, "")
		}
		if cur.base && cs.Branch.Peek() != cur.branch {
			cs.Branch.Set(cur.branch)
		}
	})

	// Wrap is only a fallback for narrow windows. Truncated labels keep the
	// 712px Home column on one row.
	bar := ui.Row().Key(keyPrefix+"-control-bar").
		Style(s.Width(s.Fill), s.MinHeight(theme.SizeDefault.Height()), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8))
	if keyPrefix == "home" {
		bar.Style(s.Padding(theme.Space8, theme.Space6, 0, theme.Space6))
	}
	bar.Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space2), s.Wrap(true)).Children(func() {
			// 1. ProjectSelect (bare Nova selector, scoped to selected HostID)
			projBtn := envControl(
				keyPrefix+"-proj-btn",
				"folder",
				func() string { return truncateLabel(snapFn().projLabel, 22) },
				func() string { return "Project: " + snapFn().projLabel },
				func() string { return "Project: " + snapFn().projLabel },
				true,
			)
			projBtn.PopoverMenuButton(func(m *ui.Menu) {
				sn := ui.Untrack(snapFn)
				curProjID := cs.ProjectID.Peek()
				curHostID := sn.hostID
				if !cs.RequireProject.Peek() {
					m.Item("No project (Scratch)").Radio(curProjID == "").OnClick(func() {
						cs.ProjectID.Set("")
						cs.RunOn.Set("scratch")
						cs.WorktreePath.Set("")
						cs.ShowCustomWorktreeInput.Set(false)
						cs.SkipProjectSetup.Set(true)
						cs.UserPickedBranch = false
					})
					if len(sn.hostProjects) > 0 {
						m.Separator()
					}
				}
				for _, pr := range sn.hostProjects {
					proj := pr
					projSub := strings.TrimSpace(proj.RootPath)
					if projSub == "" {
						projSub = strings.TrimSpace(proj.RepoIdentity)
					}
					m.Item(proj.Name).Subtitle(projSub).Radio(curProjID == proj.ID).OnClick(func() {
						cs.ProjectID.Set(proj.ID)
						cs.SkipProjectSetup.Set(false)
						cs.UserPickedBranch = false
						cs.WorktreePath.Set("")
						cs.ShowCustomWorktreeInput.Set(false)
						if r := cs.RunOn.Peek(); r == "scratch" || r == "" || r == "existing_worktree" {
							cs.RunOn.Set("worktree")
						}
					})
				}
				if !cs.RequireProject.Peek() || len(sn.hostProjects) > 0 {
					m.Separator()
				}
				addProjLabel := "+ Add project…"
				if !st.IsLocalMacHost(curHostID) && !st.IsCloudProviderHost(curHostID) {
					addProjLabel = "+ Add project on " + st.HostDisplayName(curHostID) + "…"
				}
				m.Item(addProjLabel).OnClick(func() {
					targetHostID := cs.HostID.Peek()
					st.OpenAddProjectModal(targetHostID, "", func(proj protocol.Project) {
						if proj.ID == "" {
							return
						}
						cs.ProjectID.Set(proj.ID)
						cs.SkipProjectSetup.Set(false)
						cs.UserPickedBranch = false
						cs.WorktreePath.Set("")
						cs.ShowCustomWorktreeInput.Set(false)
						if st.IsCloudProviderHost(cs.HostID.Peek()) {
							cs.RunOn.Set("checkout")
						} else if r := cs.RunOn.Peek(); r == "" || r == "scratch" || r == "existing_worktree" {
							cs.RunOn.Set("worktree")
						}
					})
				})
			}, ui.PopoverMenuButtonOptions{
				Placement: ui.Placement{Side: ui.SideBottom, Align: s.Start},
			})

			ui.DynamicOn(func() string {
				sn := snapFn()
				if !sn.hasProject {
					if cs.RequireProject.Get() {
						return "none"
					}
					return "scratch"
				}
				if pid, ok := state.ParseCloudProviderHostID(sn.hostID); ok {
					return "cloud:" + string(pid)
				}
				return "workspace"
			}, func(mode string) {
				switch {
				case mode == "none":
					return
				case mode == "scratch":
					theme.Small.Apply(ui.Text("Scratch workspace")).
						Style(s.TextColor(func() s.Color { return pFn().TextFaint }), s.SingleLine(true), s.Padding(0, theme.Space6))
				case strings.HasPrefix(mode, "cloud:"):
					pid := protocol.SandboxProviderID(strings.TrimPrefix(mode, "cloud:"))
					sbLabel := "Cloud sandbox"
					if state.SandboxProviderIsLocal(pid) {
						sbLabel = "Local Docker sandbox"
					}
					theme.Small.Apply(ui.Text(sbLabel)).
						Style(s.TextColor(func() s.Color { return pFn().TextFaint }), s.SingleLine(true), s.Padding(0, theme.Space6))
				case mode == "workspace":
					renderHomeWorkspaceSelect(st, cs, keyPrefix, snapFn)
				}
			})
			ui.Show(func() bool { return snapFn().hasProject }, func() {
				renderHomeBranchControl(cs, keyPrefix, snapFn)
			})
		})
		// 0. Host selector pill (shown when multiple hosts, remote hub, or configured sandbox providers exist)
		ui.Show(func() bool { return snapFn().showHostSelector }, func() {
			hostIconKeyFn := func() string {
				s := snapFn()
				hostIcon := "laptopcomputer"
				if pid, ok := state.ParseCloudProviderHostID(s.hostID); ok {
					hostIcon = state.SandboxProviderIcon(pid)
				} else if h, ok := st.HostByID(s.hostID); ok && h.Kind == protocol.HostKindSandbox {
					if h.Sandbox != nil {
						hostIcon = state.SandboxProviderIcon(h.Sandbox.ProviderID)
					} else {
						hostIcon = "cloud"
					}
				} else if st.IsRemoteHub() && !st.IsRemoteHost(s.hostID) {
					hostIcon = "server.rack"
				}
				return hostIcon
			}
			ui.DynamicOn(hostIconKeyFn, func(hostIcon string) {
				hostBtn := envControl(
					keyPrefix+"-host-btn",
					hostIcon,
					func() string { return truncateLabel(st.HostDisplayName(snapFn().hostID), 18) },
					func() string { return "Host: " + st.HostDisplayName(snapFn().hostID) },
					func() string { return "Host: " + st.HostDisplayName(snapFn().hostID) },
					true,
				)
				hostBtn.PopoverMenuButton(func(m *ui.Menu) {
					curHost := cs.HostID.Peek()
					localName := st.HostDisplayName("")
					localSub := "This computer"
					if st.IsRemoteHub() {
						localSub = "Active VPS hub"
					}
					m.Item(localName).Subtitle(localSub).Radio(!st.IsRemoteHost(curHost)).OnClick(func() {
						selectHomeHost(st, cs, "")
					})

					configured := st.ConfiguredSandboxProviders()
					var localSandboxes, cloudSandboxes []protocol.SandboxProviderInfo
					for _, sp := range configured {
						if state.SandboxProviderIsLocal(sp.ID) {
							localSandboxes = append(localSandboxes, sp)
						} else {
							cloudSandboxes = append(cloudSandboxes, sp)
						}
					}
					for _, sp := range localSandboxes {
						cloudID := state.CloudProviderHostID(sp.ID)
						m.Item(state.SandboxProviderShortName(sp.ID)).Subtitle(state.SandboxProviderSubtitle(sp.ID)).Radio(curHost == cloudID).OnClick(func() {
							selectHomeHost(st, cs, cloudID)
						})
					}
					if len(cloudSandboxes) == 1 {
						sp := cloudSandboxes[0]
						cloudID := state.CloudProviderHostID(sp.ID)
						m.Item("Cloud").Subtitle("New " + state.SandboxProviderShortName(sp.ID) + " sandbox").Radio(curHost == cloudID).OnClick(func() {
							selectHomeHost(st, cs, cloudID)
						})
					} else if len(cloudSandboxes) > 1 {
						m.Separator()
						m.Item("Cloud").Disabled(true)
						for _, sp := range cloudSandboxes {
							cloudID := state.CloudProviderHostID(sp.ID)
							m.Item(state.SandboxProviderShortName(sp.ID)).Subtitle(state.SandboxProviderSubtitle(sp.ID)).Radio(curHost == cloudID).OnClick(func() {
								selectHomeHost(st, cs, cloudID)
							})
						}
					}

					var machines []protocol.Host
					for _, h := range st.Hosts {
						if h.IsLocal || h.Kind == protocol.HostKindLocal || h.Kind == protocol.HostKindSandbox {
							continue
						}
						machines = append(machines, h)
					}

					if len(machines) > 0 {
						m.Separator()
						m.Item("Remote machines").Disabled(true)
						for _, h := range machines {
							host := h
							name := host.Name
							if name == "" {
								name = host.ID
							}
							m.Item(name).Subtitle(hostMenuSubtitle(host)).Radio(curHost == host.ID).OnClick(func() {
								selectHomeHost(st, cs, host.ID)
							})
						}
					}

					m.Separator()
					m.Item("Manage Sandboxes").OnClick(func() {
						st.CloseNewCaptainModal()
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
					})
				}, ui.PopoverMenuButtonOptions{
					Placement: ui.Placement{Side: ui.SideBottom, Align: s.Start},
				})
			})
		})

	})

	ui.Show(func() bool {
		sn := snapFn()
		return sn.hasProject && !sn.isCloud && sn.runOn == "existing_worktree" && cs.ShowCustomWorktreeInput.Get()
	}, func() {
		ui.Row().Key(keyPrefix+"-wt-custom-row").Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8), s.Padding(theme.Space6, theme.Space6, 0, theme.Space6)).Children(func() {
			theme.Small.Apply(ui.Text("Path:")).
				Style(s.TextColor(func() s.Color { return pFn().TextMuted }), s.SingleLine(true))
			theme.Field(cs.WorktreePath, theme.FieldSpec{Mono: true}).
				Placeholder("/path/to/existing/worktree").
				Key(keyPrefix + "-wt-path-input").
				Style(s.Grow(1))
			ui.Show(func() bool { return OnAddProjectFolder != nil && st.IsLocalMacHost(cs.HostID.Get()) }, func() {
				theme.Button(keyPrefix+"-wt-browse", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Browse…"}).
					OnClick(func() {
						OnAddProjectFolder(func(picked string) {
							if picked = strings.TrimSpace(picked); picked != "" {
								selectHomeRunOn(cs, "existing_worktree", picked)
							}
						})
					})
			})
		})
	})
}

// renderHomeWorkspaceSelect renders the one Worktree menu: a new worktree,
// the current checkout, or any existing worktree of the project.
func renderHomeWorkspaceSelect(st *state.AppState, cs *composerState, keyPrefix string, snapFn func() homeBarSnap) {
	wsMetaFn := func() (icon, text, name, tooltip string) {
		sn := snapFn()
		icon, text, name, tooltip = "arrow.triangle.branch", "New Worktree", "New Worktree", "New Worktree: isolated git worktree on a new branch"
		switch sn.runOn {
		case "checkout":
			rootPath := ""
			if sn.activeProject != nil {
				rootPath = sn.activeProject.RootPath
			}
			icon, text, name, tooltip = "folder", "Current Checkout", "Current Checkout", "Current Checkout: "+rootPath
		case "existing_worktree":
			path := strings.TrimSpace(sn.wtPath)
			switch {
			case sn.selectedWT != nil:
				name = worktreeShortName(*sn.selectedWT)
				tooltip = "Worktree: " + name + " — " + sn.selectedWT.Path
			case path != "":
				name = filepath.Base(path)
				tooltip = "Worktree: " + path
			default:
				name = "Custom Worktree"
				tooltip = "Enter an existing worktree path below"
			}
			text = truncateLabel(name, 22)
		}
		return icon, text, name, tooltip
	}

	ui.DynamicOn(func() string {
		icon, _, _, _ := wsMetaFn()
		return icon
	}, func(icon string) {
		btn := envControl(
			keyPrefix+"-runon-btn",
			icon,
			func() string { _, t, _, _ := wsMetaFn(); return t },
			func() string { _, _, n, _ := wsMetaFn(); return "Run on: " + n },
			func() string { _, _, _, tip := wsMetaFn(); return tip },
			true,
		)
		btn.PopoverMenuButton(func(m *ui.Menu) {
			runOn := cs.RunOn.Peek()
			wtPath := cs.WorktreePath.Peek()
			m.Item("New Worktree").Subtitle("Isolated git worktree on a new branch").Radio(runOn == "worktree").OnClick(func() {
				selectHomeRunOn(cs, "worktree", "")
			})
			m.Item("Current Checkout").Subtitle("Edit directly in the project's active working tree").Radio(runOn == "checkout").OnClick(func() {
				selectHomeRunOn(cs, "checkout", "")
			})

			m.Separator()
			if wts := st.WorktreesForProject(cs.ProjectID.Peek()); len(wts) > 0 {
				m.Item("Existing worktrees").Disabled(true)
				for _, wtItem := range wts {
					wt := wtItem
					m.Item(worktreeMenuLabel(wt)).Subtitle(wt.Path).Radio(runOn == "existing_worktree" && wtPath == wt.Path).OnClick(func() {
						selectHomeRunOn(cs, "existing_worktree", wt.Path)
					})
				}
			} else {
				m.Item("No existing worktrees yet").Disabled(true)
			}

			m.Separator()
			if OnAddProjectFolder != nil && st.IsLocalMacHost(cs.HostID.Peek()) {
				m.Item("Browse worktree folder…").OnClick(func() {
					OnAddProjectFolder(func(picked string) {
						if picked = strings.TrimSpace(picked); picked != "" {
							selectHomeRunOn(cs, "existing_worktree", picked)
						}
					})
				})
			}
			m.Item("Enter custom path…").Checked(cs.ShowCustomWorktreeInput.Peek()).OnClick(func() {
				next := !cs.ShowCustomWorktreeInput.Peek()
				cs.ShowCustomWorktreeInput.Set(next)
				if next {
					cs.RunOn.Set("existing_worktree")
				}
			})
		}, ui.PopoverMenuButtonOptions{
			Placement: ui.Placement{Side: ui.SideBottom, Align: s.Start},
		})
	})

	ui.Show(func() bool {
		sn := snapFn()
		return sn.selectedWT != nil && sn.selectedWT.Dirty
	}, func() {
		theme.TonalChip(theme.ToneWarning, "dirty")
	})
}

func renderHomeBranchControl(cs *composerState, keyPrefix string, snapFn func() homeBarSnap) {
	ui.DynamicOn(func() bool {
		sn := snapFn()
		return sn.branchState.Base
	}, func(isBase bool) {
		if !isBase {
			ui.Show(func() bool { return snapFn().branchState.Branch != "" }, func() {
				tipFn := func() string {
					sn := snapFn()
					if sn.runOn == "existing_worktree" {
						return "Worktree branch: " + sn.branchState.Branch
					}
					return "Current checkout branch: " + sn.branchState.Branch
				}
				envControl(
					keyPrefix+"-branch-ro",
					"arrow.triangle.pull",
					func() string { return truncateLabel(snapFn().branchState.Branch, 22) },
					func() string { return "Branch: " + snapFn().branchState.Branch },
					tipFn,
					false,
				)
			})
			return
		}

		labelFn := func() string { return "Base branch: " + snapFn().branchState.Branch }
		tipFn := func() string {
			sn := snapFn()
			l := "Base branch: " + sn.branchState.Branch
			if sn.isCloud {
				return l + " (sandbox clones this ref)"
			}
			return l + " (new worktree branches from this ref)"
		}
		btn := envControl(
			keyPrefix+"-branch-btn",
			"arrow.triangle.pull",
			func() string { return "from " + truncateLabel(snapFn().branchState.Branch, 20) },
			labelFn,
			tipFn,
			true,
		)
		btn.PopoverMenuButton(func(m *ui.Menu) {
			sn := ui.Untrack(snapFn)
			if sn.activeProject == nil {
				return
			}
			primary, worktree := baseBranchMenuGroups(sn.activeProject, sn.fetchedBranches, sn.branchState.Branch)
			item := func(b string) {
				sub := ""
				switch b {
				case sn.activeProject.DefaultBranch:
					sub = "default"
				case sn.fetchedBranches.Current:
					sub = "checked out"
				}
				m.Item(b).Subtitle(sub).Radio(b == sn.branchState.Branch).OnClick(func() {
					cs.Branch.Set(b)
					cs.UserPickedBranch = true
				})
			}
			m.Item("Base branch").Disabled(true)
			for _, b := range primary {
				item(b)
			}
			if len(worktree) > 0 {
				m.Separator()
				m.Item("Worktree branches").Disabled(true)
				for _, b := range worktree {
					item(b)
				}
			}
		}, ui.PopoverMenuButtonOptions{
			Placement: ui.Placement{Side: ui.SideBottom, Align: s.End},
		})
	})
}

type homeLaunchSnapshot struct {
	Params          protocol.ThreadCreateParams
	Prompt          string
	Title           string
	ProjectName     string
	IsCloud         bool
	CloudProviderID protocol.SandboxProviderID
	SelectedProj    protocol.Project
	HasSelectedProj bool
	CloudRepoURL    string
}

func launchNewThread(st *state.AppState, cs *composerState, prompt string) {
	if st == nil || cs == nil {
		return
	}
	wtMode := cs.RunOn.Peek()
	wtPath := strings.TrimSpace(cs.WorktreePath.Peek())
	baseBranch := currentHomeBranchState(st, cs).Branch
	projID := cs.ProjectID.Peek()
	if projID == "" {
		wtMode = "scratch"
		wtPath = ""
		baseBranch = ""
	} else if wtMode == "" || wtMode == "scratch" {
		wtMode = "worktree"
	}
	curAtts := cs.Attachments.Peek()
	attIDs := make([]string, 0, len(curAtts))
	for _, a := range curAtts {
		attIDs = append(attIDs, a.ID)
	}
	links, body := protocol.SplitMessageLinkedThreads(prompt)
	title := strings.TrimSpace(body)
	if len(title) > 56 {
		title = title[:56] + "…"
	}
	if title == "" && len(links) > 0 {
		title = "Linked: " + linkedThreadTitle(links[0])
	}
	if title == "" {
		title = "New thread"
	}
	params := protocol.ThreadCreateParams{
		HostID:         cs.HostID.Peek(),
		Kind:           protocol.ThreadKindThread,
		ProjectID:      projID,
		FolderID:       cs.FolderID.Peek(),
		Tags:           slices.Clone(cs.TagIDs.Peek()),
		Title:          title,
		ProviderID:     cs.ProviderID.Peek(),
		ModelID:        cs.ModelID.Peek(),
		Effort:         cs.Effort.Peek(),
		Speed:          cs.Speed.Peek(),
		PermissionMode: cs.PermissionMode.Peek(),
		WorktreeMode:   wtMode,
		WorktreePath:   wtPath,
		BaseBranch:     baseBranch,
		InitialPrompt:  prompt,
		AttachmentIDs:  attIDs,
	}

	cloudProviderID, isCloud := state.ParseCloudProviderHostID(params.HostID)
	var (
		selectedProj    protocol.Project
		hasSelectedProj bool
		cloudRepoURL    string
		projName        string
	)
	if params.ProjectID != "" {
		for _, pr := range st.Projects {
			if pr.ID == params.ProjectID {
				selectedProj = pr
				hasSelectedProj = true
				projName = strings.TrimSpace(pr.Name)
				if isCloud {
					cloudRepoURL = state.ProjectCloneURL(pr)
				}
				break
			}
		}
	}

	// Clear Home draft immediately so the user can start other threads if they return.
	cs.resetDraft("")
	cs.Attachments.Set(nil)
	cs.LinkedThreads.Set(nil)

	snap := homeLaunchSnapshot{
		Params:          params,
		Prompt:          prompt,
		Title:           title,
		ProjectName:     projName,
		IsCloud:         isCloud,
		CloudProviderID: cloudProviderID,
		SelectedProj:    selectedProj,
		HasSelectedProj: hasSelectedProj,
		CloudRepoURL:    cloudRepoURL,
	}
	pendingID := st.NextPendingLaunchID()
	runHomeThreadLaunch(st, pendingID, snap)
}

func runHomeThreadLaunch(st *state.AppState, pendingID string, snap homeLaunchSnapshot) {
	if st == nil || st.Backend == nil {
		return
	}
	now := time.Now()
	params := snap.Params
	params.LaunchID = pendingID

	var steps []state.LaunchStep
	switch {
	case snap.IsCloud:
		steps = append(steps, state.LaunchStep{
			Key:       "sandbox",
			Label:     "Setting up " + state.SandboxProviderShortName(snap.CloudProviderID) + " sandbox",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
		if snap.HasSelectedProj && snap.CloudRepoURL != "" {
			cloneLabel := "Cloning repository"
			if snap.ProjectName != "" {
				cloneLabel = "Cloning " + snap.ProjectName
			}
			steps = append(steps, state.LaunchStep{
				Key:    "clone_repo",
				Label:  cloneLabel,
				Status: state.LaunchStepPending,
			})
		}
		steps = append(steps, state.LaunchStep{
			Key:    "create_thread",
			Label:  "Starting thread",
			Status: state.LaunchStepPending,
		})
	case params.WorktreeMode == "worktree":
		steps = append(steps,
			state.LaunchStep{
				Key:       "create_worktree",
				Label:     "Creating git worktree",
				Detail:    params.BaseBranch,
				Status:    state.LaunchStepRunning,
				StartedAt: now,
			},
			state.LaunchStep{
				Key:    "create_thread",
				Label:  "Starting thread",
				Status: state.LaunchStepPending,
			},
		)
	default:
		steps = append(steps, state.LaunchStep{
			Key:       "create_thread",
			Label:     "Starting thread",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
	}

	pl := &state.PendingLaunch{
		ID:            pendingID,
		Kind:          protocol.ThreadKindThread,
		Title:         snap.Title,
		HostID:        params.HostID,
		HostLabel:     st.HostDisplayName(params.HostID),
		ProjectID:     params.ProjectID,
		ProjectName:   snap.ProjectName,
		WorktreeMode:  params.WorktreeMode,
		Branch:        params.BaseBranch,
		ProviderID:    params.ProviderID,
		ModelID:       params.ModelID,
		InitialPrompt: snap.Prompt,
		StartedAt:     now,
		Steps:         steps,
		RetryFn: func() {
			runHomeThreadLaunch(st, pendingID, snap)
		},
	}
	st.StartPendingLaunch(pl)

	timeout := 20 * time.Second
	if snap.IsCloud {
		timeout = state.SandboxProvisionTimeout
	}

	reportStep := func(stepKey, label, detail, phase, errMsg string) {
		st.Dispatch(func() {
			st.ApplySetupProgress(pendingID, stepKey, label, detail, phase, errMsg)
		})
	}

	var (
		created       protocol.Thread
		createdSB     protocol.SandboxCreateResult
		createdHostID string
		hasCreatedSB  bool
		remoteProj    protocol.Project
		hasRemoteProj bool
		refreshedWTs  []protocol.Worktree
		refreshed     bool
	)
	runBackendWithTimeout(st, timeout, func(ctx context.Context) error {
		if snap.IsCloud {
			reportStep("sandbox", "", "Provisioning sandbox environment", "running", "")
			sbRes, targetHostID, err := state.EnsureCloudSandboxWithLaunchID(ctx, st.Backend, snap.CloudProviderID, snap.Title, snap.CloudRepoURL, pendingID)
			if err != nil {
				return err
			}
			createdSB = sbRes
			createdHostID = targetHostID
			hasCreatedSB = true
			params.HostID = targetHostID
			params.WorktreePath = ""
			reportStep("sandbox", "", "Sandbox ready", "done", "")
			if snap.HasSelectedProj && snap.CloudRepoURL != "" {
				reportStep("clone_repo", "", state.RedactCloneURL(snap.CloudRepoURL), "running", "")
				if rp, err := state.PrepareCloudSandboxProjectWithLaunchID(ctx, st.Backend, targetHostID, snap.SelectedProj, snap.CloudRepoURL, params.BaseBranch, pendingID); err == nil {
					remoteProj = rp
					hasRemoteProj = true
					params.ProjectID = rp.ID
					params.WorktreeMode = "checkout"
					if rp.DefaultBranch != "" && params.BaseBranch == "" {
						params.BaseBranch = rp.DefaultBranch
					}
					reportStep("clone_repo", "", rp.RootPath, "done", "")
				} else {
					params.ProjectID = ""
					params.WorktreeMode = "scratch"
					params.BaseBranch = ""
					reportStep("clone_repo", "", "Continuing in scratch workspace", "done", "")
				}
			} else {
				params.ProjectID = ""
				params.WorktreeMode = "scratch"
				params.BaseBranch = ""
			}
			reportStep("create_thread", "", "", "running", "")
		} else if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", params.BaseBranch, "running", "")
		} else {
			reportStep("create_thread", "", "", "running", "")
		}

		th, err := st.Backend.CreateThread(ctx, params)
		if err != nil || strings.TrimSpace(th.ID) == "" {
			if hasCreatedSB {
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				hasRemoteProj = false
			}
			if err != nil {
				return err
			}
			return errors.New("daemon returned an empty thread ID")
		}
		if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", th.Branch, "done", "")
		}
		reportStep("create_thread", "", "", "done", "")
		created = th
		if th.WorktreeMode == "worktree" || th.WorktreeMode == "existing_worktree" {
			var wtRes protocol.WorktreeListResult
			if werr := st.Backend.Call(ctx, protocol.MethodWorktreeList, protocol.WorktreeListParams{}, &wtRes); werr == nil {
				refreshedWTs = wtRes.Worktrees
				refreshed = true
			}
		}
		return nil
	}, func(err error) {
		if err != nil {
			st.FailPendingLaunch(pendingID, err.Error())
			st.PushToast(state.ToastError, "Could not create thread", err.Error())
			return
		}
		if created.ID == "" {
			msg := "daemon returned an empty thread ID"
			st.FailPendingLaunch(pendingID, msg)
			st.PushToast(state.ToastError, "Could not create thread", msg)
			return
		}
		if hasCreatedSB {
			st.ApplyCreatedSandbox(createdSB)
		}
		if hasRemoteProj {
			st.UpsertProject(remoteProj)
		}
		if refreshed {
			st.Worktrees = refreshedWTs
			st.Touch(state.DomainData)
		}
		st.CompletePendingLaunch(pendingID, created)
	})
}

// Keep the full launch description available without repeating each picker.
func homeWorkspaceHint(st *state.AppState, cs *composerState) {
	c := ui.Current()
	type hint struct {
		line, after, detail string
		fork                bool
	}
	ui.DynamicOn(func() hint {
		st.Track(state.DomainData, state.DomainThreads)
		cs.BranchRev.Get()
		h := hint{detail: homeTargetLine(st, cs)}
		branch := currentHomeBranchState(st, cs)
		switch {
		case homeActiveProject(st, cs) == nil:
			h.line, h.after = "Scratch workspace.", "Nothing to accidentally push."
		case st.IsCloudProviderHost(cs.HostID.Get()):
			h.line = h.detail
		case branch.Base:
			h.line, h.after, h.fork = "Changes stay in a new worktree.", truncateLabel(branch.Branch, 24)+" suspects nothing.", true
		case cs.RunOn.Get() == "existing_worktree":
			h.line, h.after = "Using the existing worktree.", "Previous decisions included."
		case branch.Branch != "":
			h.line, h.after = "Editing "+truncateLabel(branch.Branch, 24)+" directly.", "A vote of confidence."
		default:
			h.line = h.detail
		}
		return h
	}, func(h hint) {
		ui.Row().Key("home-workspace-hint").Tooltip(h.detail).Style(s.Width(s.Fill), s.Justify(s.Center), s.Align(s.Center), s.Gap(theme.Space6), s.Margin(theme.Space16, 0, 0, 0), s.Wrap(true)).Children(func() {
			theme.Label(theme.Small, h.line, s.Palette.TextMuted).Style(s.SingleLine(true))
			if h.after == "" {
				return
			}
			born := c.Now()
			if h.fork {
				ui.Box().Style(s.Width(36), s.Height(20)).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
					pal := ui.Untrack(theme.Current)
					k := float32(1)
					if !p.Preferences().ReduceMotion && p.Accelerated() {
						k = min(1, max(0, float32(p.Now().Sub(born).Seconds())*1.65))
						if k < 1 {
							p.AnimationFrameRate(30)
						}
					}
					p.Line(r.X+2, r.Y+14, r.X+34, r.Y+14, 1.25, pal.TextFaint)
					var fork ui.Path
					fork.MoveTo(r.X+8, r.Y+14).CubeTo(r.X+18, r.Y+14, r.X+12, r.Y+5, r.X+24, r.Y+5).LineTo(r.X+32, r.Y+5).Trim(0, k)
					p.StrokePath(&fork, 1.5, pal.AccentInk)
					for _, pt := range []ui.Point{{X: 8, Y: 14}, {X: 32, Y: 5}} {
						if pt.Y == 5 && k < .97 {
							continue
						}
						p.Fill(ui.Rect{X: r.X + pt.X - 2.25, Y: r.Y + pt.Y - 2.25, W: 4.5, H: 4.5}, pal.AccentInk, 2.25)
					}
				})
			}
			line := theme.Label(theme.Small, h.after, s.Palette.TextMuted).Style(s.SingleLine(true))
			if !ui.Untrack(c.Preferences).ReduceMotion {
				opacity := ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 550 * time.Millisecond, Value: 0}, {At: 840 * time.Millisecond, Value: 1, Ease: theme.EaseOut}}, ui.KeyframeOptions{})
				line.Style(ui.LiveOpacity(opacity), s.Y(func() float32 { return (1 - opacity.Get()) * 3 }))
			}
		})
	})
}
