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

// HomeView renders the New Thread (/new) screen:
//   - a Display greeting and one line that states where the thread will run
//   - the hero composer (MinHeight 156)
//   - the Host / Project / Worktree / Branch row under the card
//   - with a project: up to four starters and "Jump back in"; without one:
//     the setup checklist
func HomeView(st *state.AppState) ui.Element {
	c := ui.Current()
	if st == nil {
		st = state.NewAppState(nil)
	}
	p := threadPalette(st)

	canvasBg := p.Canvas
	if st.HasCanvasBackground() {
		canvasBg = s.Color{}
	}

	// TODO(mygo 1.0): .Background(canvasBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Box().Key("nova-home-root").
		Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Background(canvasBg), s.Overflow(s.Clip))

	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	cs := ui.Local(root, composerStateKey{}, func() composerState {
		return composerState{}
	})

	// Consume RouteNew.ID when navigated from Settings ("Open Thread" on a sandbox/host).
	if preHost := consumeHomeHostID(st); preHost != "" {
		selectHomeHost(st, cs, preHost)
	} else if cs.HostID != "" && st.NormalizeLaunchHostID(cs.HostID) != cs.HostID {
		selectHomeHost(st, cs, cs.HostID)
	}

	resolveComposerDefaults(cs, st, "")

	// Consume RouteNew.Query / CommandPalette.ComposeDraft when navigated here
	// from Cmd+K quick-compose or Issues "Start thread".
	if hydrated := consumeHomeComposeDraft(st); hydrated != "" {
		cs.Draft = hydrated
		cs.InputHandle.Focus()
	}
	if applyChatQuotes(st, cs, "") {
		cs.InputHandle.Focus()
	}

	// Keep selected project synced to the active host's projects.
	hostProjects := st.ProjectsForHost(cs.HostID)
	if cs.ProjectID != "" && !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == cs.ProjectID }) {
		cs.ProjectID = ""
		cs.WorktreePath = ""
		cs.UserPickedBranch = false
	}
	if cs.ProjectID == "" && len(hostProjects) > 0 && !cs.SkipProjectSetup {
		cs.ProjectID = hostProjects[0].ID
		cs.UserPickedBranch = false
	}

	root.Children(func() {
		// TODO(mygo 1.0): c.Size() returns a ui.Reader[ui.Size] (.Get().Width, .Get().Height) in 1.0: read it with Get in a binding to follow it
		_, winH := c.Size()
		heroMinH := max(winH-86, 0)

		ui.ScrollView().Key("nova-home-scroll").
			Style(s.Width(s.Fill), s.Height(s.Fill)).
			Children(func() {
				// Centered hero column lifted slightly above vertical center.
				centerCol := ui.Column().Key("nova-home-center").
					Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(theme.Space32, theme.Space24, 96, theme.Space24))
				if heroMinH > 0 {
					// TODO(mygo 1.0): .MinHeight is an attribute now: put s.MinHeight(…) in the element's Style, given a signal or a function of the state
					centerCol.MinHeight(heroMinH)
				} else {
					// TODO(mygo 1.0): .MinHeightPercent is an attribute now: put s.MinHeightPercent(…) in the element's Style, given a signal or a function of the state
					centerCol.MinHeightPercent(100)
				}
				centerCol.Children(func() {
					ui.Column().Key("nova-home-hero").
						Style(s.Width(s.Fill), s.MaxWidth(712)).
						Children(func() {
							ui.Column().Key("nova-home-greeting").
								Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8), s.Padding(0, 0, theme.Space24, 0)).
								Children(func() {
									theme.Label(theme.Display, "What should we build?", p.Text).SingleLine()
									theme.Label(theme.Body, homeTargetLine(st, cs), p.TextSecondary).SingleLine()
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

							// Env row under the card: Host, Project, Worktree, Branch.
							renderHomeControlBar(st, cs, "home")

							ui.Column().Key("nova-home-below").
								Style(s.Width(s.Fill), s.Gap(theme.Space24), s.Padding(theme.Space24, 0, 0, 0)).
								Children(func() {
									if len(hostProjects) == 0 {
										renderHomeSetup(homeSetupSteps(st, cs))
										return
									}
									renderHomeStarters(cs, homeStarters(st, homeActiveProject(st, cs)))
									renderHomeJumpBackIn(st, homeRecentThreads(st, 3))
								})
						})
				})
			})
	})

	return root
}

// homeTargetLine states in plain words where a new thread will run.
func homeTargetLine(st *state.AppState, cs *composerState) string {
	where := "on " + st.HostDisplayName(cs.HostID)
	switch {
	case st.IsCloudProviderHost(cs.HostID):
		where = "in a cloud sandbox"
		if pid, ok := state.ParseCloudProviderHostID(cs.HostID); ok && state.SandboxProviderIsLocal(pid) {
			where = "in a local Docker sandbox"
		}
	case st.IsLocalMacHost(cs.HostID):
		where = "on this Mac"
	}
	proj := homeActiveProject(st, cs)
	if proj == nil {
		return "Runs in a scratch workspace " + where + "."
	}
	bs := currentHomeBranchState(st, cs)
	switch {
	case bs.Base && !st.IsCloudProviderHost(cs.HostID):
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

func selectHomeHost(st *state.AppState, cs *composerState, hostID string) {
	if cs == nil {
		return
	}
	cs.HostID = st.NormalizeLaunchHostID(hostID)
	cs.WorktreePath = ""
	cs.ShowCustomWorktreeInput = false
	cs.UserPickedBranch = false

	hostProjects := st.ProjectsForHost(cs.HostID)
	if len(hostProjects) > 0 {
		cs.ProjectID = hostProjects[0].ID
		cs.SkipProjectSetup = false
		if cs.RunOn == "" || cs.RunOn == "scratch" || cs.RunOn == "existing_worktree" {
			cs.RunOn = "worktree"
		}
	} else {
		cs.ProjectID = ""
		if cs.RequireProject {
			cs.RunOn = ""
		} else {
			cs.RunOn = "scratch"
		}
	}

	// Re-evaluate selected model against the newly selected host's providers.
	groups := groupedProvidersForHost(st, cs.HostID)
	if len(groups) > 0 && !modelExistsInGroups(groups, cs.ProviderID, cs.ModelID) {
		cs.UserPickedModel = false
		if pid, mid, ok := pickDefaultProviderModel(groups, cs.ProviderID); ok {
			cs.ProviderID = pid
			cs.ModelID = mid
		}
	} else if len(groups) == 0 && st != nil && st.IsCloudProviderHost(cs.HostID) && cs.ProviderID != "" && !state.IsSandboxCompatibleProvider(cs.ProviderID) {
		cs.UserPickedModel = false
		cs.ProviderID = ""
		cs.ModelID = ""
	}
	if cs.Speed != protocol.ModelSpeedStandard && modelExistsInGroups(groups, cs.ProviderID, cs.ModelID) {
		if !slices.Contains(supportedSpeedsForModel(groups, cs.ProviderID, cs.ModelID), cs.Speed) {
			cs.Speed = protocol.ModelSpeedStandard
		}
	}

	// Lazily load remote host providers once if not yet cached.
	if st != nil && st.Backend != nil && st.IsRemoteHost(cs.HostID) && !st.IsCloudProviderHost(cs.HostID) && len(st.ProvidersForHost(cs.HostID)) == 0 {
		if cs.HostProvidersRequested == nil {
			cs.HostProvidersRequested = make(map[string]bool)
		}
		hid := cs.HostID
		if !cs.HostProvidersRequested[hid] {
			cs.HostProvidersRequested[hid] = true
			var res protocol.ProviderListResult
			runBackend(st, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hid}, &res)
			}, func(err error) {
				if err == nil && len(res.Providers) > 0 {
					st.SetHostProviders(hid, res.Providers)
				}
			})
		}
	}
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
	if !st.IsCloudProviderHost(cs.HostID) {
		switch cs.RunOn {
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
	picked := strings.TrimSpace(cs.Branch)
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
	if st != nil && st.IsCloudProviderHost(cs.HostID) && proj != nil && strings.TrimSpace(proj.RootPath) != "" && !st.IsCloudProviderHost(proj.HostID) {
		return proj.HostID
	}
	return cs.HostID
}

// currentHomeBranchState resolves the launch branch from cached git.branches
// results without starting a request.
func currentHomeBranchState(st *state.AppState, cs *composerState) homeBranchState {
	proj := homeActiveProject(st, cs)
	fetched, ok := cs.BranchCache[branchCacheKey(homeBranchLookupHostID(st, cs, proj), composerWorkspaceRoot(st, cs, ""), "")]
	return resolveHomeBranchState(st, cs, proj, selectedHomeWorktree(st, cs), fetched, ok)
}

func homeActiveProject(st *state.AppState, cs *composerState) *protocol.Project {
	hostProjects := st.ProjectsForHost(cs.HostID)
	for i := range hostProjects {
		if hostProjects[i].ID == cs.ProjectID {
			return &hostProjects[i]
		}
	}
	return nil
}

func selectedHomeWorktree(st *state.AppState, cs *composerState) *protocol.Worktree {
	if cs.RunOn != "existing_worktree" || strings.TrimSpace(cs.WorktreePath) == "" {
		return nil
	}
	wts := st.WorktreesForProject(cs.ProjectID)
	for i := range wts {
		if wts[i].Path == cs.WorktreePath {
			return &wts[i]
		}
	}
	return nil
}

// selectHomeRunOn switches the workspace mode. It keeps cs.Branch, the user's
// base branch, so a detour through another mode never changes it.
func selectHomeRunOn(cs *composerState, mode, worktreePath string) {
	cs.RunOn = mode
	cs.WorktreePath = worktreePath
	cs.ShowCustomWorktreeInput = false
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

func renderHomeControlBar(st *state.AppState, cs *composerState, keyPrefix string) {
	c := ui.Current()
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "home"
	}
	p := threadPalette(st)

	hostProjects := st.ProjectsForHost(cs.HostID)
	activeProject := homeActiveProject(st, cs)
	hasProject := activeProject != nil
	isCloud := st.IsCloudProviderHost(cs.HostID)

	projLabel := "No project (Scratch)"
	if cs.RequireProject {
		projLabel = "Select project…"
	}
	if hasProject {
		projLabel = activeProject.Name
	}

	var fetchedBranches protocol.GitBranchesResult
	hasFetchedBranches := false
	if hasProject {
		if root := composerWorkspaceRoot(st, cs, ""); root != "" {
			fetchedBranches, hasFetchedBranches = ensureBranchesLoaded(st, cs, homeBranchLookupHostID(st, cs, activeProject), root, "")
		}
	}
	selectedWT := selectedHomeWorktree(st, cs)
	branchState := resolveHomeBranchState(st, cs, activeProject, selectedWT, fetchedBranches, hasFetchedBranches)
	if branchState.Base {
		cs.Branch = branchState.Branch
	}

	showHostSelector := len(st.Hosts) > 1 || st.HasConfiguredSandboxProvider() || st.IsRemoteHost(cs.HostID) || st.IsRemoteHub()

	// Wrap is only a fallback for narrow windows. Truncated labels keep the
	// 712px Home column on one row.
	// TODO(mygo 1.0): .MinHeight(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.MinHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	bar := ui.Row().Key(keyPrefix+"-control-bar").
		Style(s.Width(s.Fill), s.MinHeight(theme.SizeDefault.Height()), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8))
	if keyPrefix == "home" {
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		bar.Padding(theme.Space8, theme.Space6, 0, theme.Space6)
	}
	bar.Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space2), s.Wrap(true)).Children(func() {
			// 0. Host selector pill (shown when multiple hosts, remote hub, or configured sandbox providers exist)
			if showHostSelector {
				hostLabel := st.HostDisplayName(cs.HostID)
				hostIcon := "laptopcomputer"
				if pid, ok := state.ParseCloudProviderHostID(cs.HostID); ok {
					hostIcon = state.SandboxProviderIcon(pid)
				} else if h, ok := st.HostByID(cs.HostID); ok && h.Kind == protocol.HostKindSandbox {
					if h.Sandbox != nil {
						hostIcon = state.SandboxProviderIcon(h.Sandbox.ProviderID)
					} else {
						hostIcon = "cloud"
					}
				} else if st.IsRemoteHub() && !st.IsRemoteHost(cs.HostID) {
					hostIcon = "server.rack"
				}
				// TODO(mygo 1.0): envControl no longer takes a context: give the key to the element it makes with .Key
				hostBtn := envControl(hostIcon, truncateLabel(hostLabel, 18), "Host: "+hostLabel, "Host: "+hostLabel, true)
				hostBtn.PopoverMenuButton(func(m *ui.Menu) {
					localName := st.HostDisplayName("")
					localSub := "This computer"
					if st.IsRemoteHub() {
						localSub = "Active VPS hub"
					}
					if m.Item(localName).Subtitle(localSub).Radio(!st.IsRemoteHost(cs.HostID)).Chosen() {
						selectHomeHost(st, cs, "")
					}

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
						if m.Item(state.SandboxProviderShortName(sp.ID)).Subtitle(state.SandboxProviderSubtitle(sp.ID)).Radio(cs.HostID == cloudID).Chosen() {
							selectHomeHost(st, cs, cloudID)
						}
					}
					if len(cloudSandboxes) == 1 {
						sp := cloudSandboxes[0]
						cloudID := state.CloudProviderHostID(sp.ID)
						if m.Item("Cloud").Subtitle("New " + state.SandboxProviderShortName(sp.ID) + " sandbox").Radio(cs.HostID == cloudID).Chosen() {
							selectHomeHost(st, cs, cloudID)
						}
					} else if len(cloudSandboxes) > 1 {
						m.Separator()
						m.Item("Cloud").Disabled(true)
						for _, sp := range cloudSandboxes {
							cloudID := state.CloudProviderHostID(sp.ID)
							if m.Item(state.SandboxProviderShortName(sp.ID)).Subtitle(state.SandboxProviderSubtitle(sp.ID)).Radio(cs.HostID == cloudID).Chosen() {
								selectHomeHost(st, cs, cloudID)
							}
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
							if m.Item(name).Subtitle(hostMenuSubtitle(host)).Radio(cs.HostID == host.ID).Chosen() {
								selectHomeHost(st, cs, host.ID)
							}
						}
					}

					m.Separator()
					if m.Item("Manage Sandboxes").Chosen() {
						st.CloseNewCaptainModal()
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
					}
				}, ui.PopoverMenuButtonOptions{
					At:   s.AnchorBottomStart,
					Self: s.AnchorTopStart,
				})
			}

			// 1. ProjectSelect (bare Nova selector, scoped to selected HostID)
			// TODO(mygo 1.0): envControl no longer takes a context: give the key to the element it makes with .Key
			projBtn := envControl("folder", truncateLabel(projLabel, 22), "Project: "+projLabel, "Project: "+projLabel, true)
			projBtn.PopoverMenuButton(func(m *ui.Menu) {
				if !cs.RequireProject {
					if m.Item("No project (Scratch)").Radio(cs.ProjectID == "").Chosen() {
						cs.ProjectID = ""
						cs.RunOn = "scratch"
						cs.WorktreePath = ""
						cs.ShowCustomWorktreeInput = false
						cs.SkipProjectSetup = true
						cs.UserPickedBranch = false
					}
					if len(hostProjects) > 0 {
						m.Separator()
					}
				}
				for _, pr := range hostProjects {
					proj := pr
					projSub := strings.TrimSpace(proj.RootPath)
					if projSub == "" {
						projSub = strings.TrimSpace(proj.RepoIdentity)
					}
					if m.Item(proj.Name).Subtitle(projSub).Radio(cs.ProjectID == proj.ID).Chosen() {
						cs.ProjectID = proj.ID
						cs.SkipProjectSetup = false
						cs.UserPickedBranch = false
						cs.WorktreePath = ""
						cs.ShowCustomWorktreeInput = false
						if cs.RunOn == "scratch" || cs.RunOn == "" || cs.RunOn == "existing_worktree" {
							cs.RunOn = "worktree"
						}
					}
				}
				if !cs.RequireProject || len(hostProjects) > 0 {
					m.Separator()
				}
				addProjLabel := "+ Add project…"
				if !st.IsLocalMacHost(cs.HostID) && !st.IsCloudProviderHost(cs.HostID) {
					addProjLabel = "+ Add project on " + st.HostDisplayName(cs.HostID) + "…"
				}
				if m.Item(addProjLabel).Chosen() {
					targetHostID := cs.HostID
					st.OpenAddProjectModal(targetHostID, "", func(proj protocol.Project) {
						if proj.ID == "" {
							return
						}
						cs.ProjectID = proj.ID
						cs.SkipProjectSetup = false
						cs.UserPickedBranch = false
						cs.WorktreePath = ""
						cs.ShowCustomWorktreeInput = false
						if st.IsCloudProviderHost(cs.HostID) {
							cs.RunOn = "checkout"
						} else if cs.RunOn == "" || cs.RunOn == "scratch" || cs.RunOn == "existing_worktree" {
							cs.RunOn = "worktree"
						}
					})
				}
			}, ui.PopoverMenuButtonOptions{
				At:   s.AnchorBottomStart,
				Self: s.AnchorTopStart,
			})

			if !hasProject {
				if !cs.RequireProject {
					theme.Label(theme.Small, "Scratch workspace", p.TextFaint).SingleLine().Padding(0, theme.Space6)
				}
			} else if pid, ok := state.ParseCloudProviderHostID(cs.HostID); ok {
				sbLabel := "Cloud sandbox"
				if state.SandboxProviderIsLocal(pid) {
					sbLabel = "Local Docker sandbox"
				}
				theme.Label(theme.Small, sbLabel, p.TextFaint).SingleLine().Padding(0, theme.Space6)
			} else {
				renderHomeWorkspaceSelect(st, cs, keyPrefix, activeProject, selectedWT)
			}
		})

		// 3. Branch, right-aligned: a base-branch picker for new worktrees
		// and sandboxes, or the branch already checked out, read-only.
		if hasProject {
			renderHomeBranchControl(cs, keyPrefix, activeProject, fetchedBranches, branchState, isCloud)
		}
	})

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if hasProject && !isCloud && cs.RunOn == "existing_worktree" && cs.ShowCustomWorktreeInput {
		ui.Row().Key(keyPrefix+"-wt-custom-row").Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8), s.Padding(theme.Space6, theme.Space6, 0, theme.Space6)).Children(func() {
			theme.Label(theme.Small, "Path:", p.TextMuted).SingleLine()
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			theme.Field(c.Key(keyPrefix+"-wt-path-input"), &cs.WorktreePath, theme.FieldSpec{Mono: true}).
				Grow(1).
				Placeholder("/path/to/existing/worktree")
			if OnAddProjectFolder != nil && st.IsLocalMacHost(cs.HostID) {
				theme.Button(keyPrefix+"-wt-browse", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Browse…"}).
					OnClick(func() {
						OnAddProjectFolder(func(picked string) {
							if picked = strings.TrimSpace(picked); picked != "" {
								selectHomeRunOn(cs, "existing_worktree", picked)
							}
						})
					})
			}
		})
	}
}

// renderHomeWorkspaceSelect renders the one Worktree menu: a new worktree,
// the current checkout, or any existing worktree of the project.
func renderHomeWorkspaceSelect(st *state.AppState, cs *composerState, keyPrefix string, proj *protocol.Project, selectedWT *protocol.Worktree) {
	icon, text, name, tooltip := "arrow.triangle.branch", "New Worktree", "New Worktree", "New Worktree: isolated git worktree on a new branch"
	switch cs.RunOn {
	case "checkout":
		icon, text, name, tooltip = "folder", "Current Checkout", "Current Checkout", "Current Checkout: "+proj.RootPath
	case "existing_worktree":
		path := strings.TrimSpace(cs.WorktreePath)
		switch {
		case selectedWT != nil:
			name = worktreeShortName(*selectedWT)
			tooltip = "Worktree: " + name + " — " + selectedWT.Path
		case path != "":
			name = filepath.Base(path)
			tooltip = "Worktree: " + path
		default:
			name = "Custom Worktree"
			tooltip = "Enter an existing worktree path below"
		}
		text = truncateLabel(name, 22)
	}

	// TODO(mygo 1.0): envControl no longer takes a context: give the key to the element it makes with .Key
	btn := envControl(icon, text, "Run on: "+name, tooltip, true)
	btn.PopoverMenuButton(func(m *ui.Menu) {
		if m.Item("New Worktree").Subtitle("Isolated git worktree on a new branch").Radio(cs.RunOn == "worktree").Chosen() {
			selectHomeRunOn(cs, "worktree", "")
		}
		if m.Item("Current Checkout").Subtitle("Edit directly in the project's active working tree").Radio(cs.RunOn == "checkout").Chosen() {
			selectHomeRunOn(cs, "checkout", "")
		}

		m.Separator()
		if wts := st.WorktreesForProject(cs.ProjectID); len(wts) > 0 {
			m.Item("Existing worktrees").Disabled(true)
			for _, wt := range wts {
				if m.Item(worktreeMenuLabel(wt)).Subtitle(wt.Path).Radio(cs.RunOn == "existing_worktree" && cs.WorktreePath == wt.Path).Chosen() {
					selectHomeRunOn(cs, "existing_worktree", wt.Path)
				}
			}
		} else {
			m.Item("No existing worktrees yet").Disabled(true)
		}

		m.Separator()
		if OnAddProjectFolder != nil && st.IsLocalMacHost(cs.HostID) {
			if m.Item("Browse worktree folder…").Chosen() {
				OnAddProjectFolder(func(picked string) {
					if picked = strings.TrimSpace(picked); picked != "" {
						selectHomeRunOn(cs, "existing_worktree", picked)
					}
				})
			}
		}
		if m.Item("Enter custom path…").Checked(cs.ShowCustomWorktreeInput).Chosen() {
			cs.ShowCustomWorktreeInput = !cs.ShowCustomWorktreeInput
			if cs.ShowCustomWorktreeInput {
				cs.RunOn = "existing_worktree"
			}
		}
	}, ui.PopoverMenuButtonOptions{
		At:   s.AnchorBottomStart,
		Self: s.AnchorTopStart,
	})

	if selectedWT != nil && selectedWT.Dirty {
		theme.TonalChip(theme.ToneWarning, "dirty")
	}
}

func renderHomeBranchControl(cs *composerState, keyPrefix string, proj *protocol.Project, fetched protocol.GitBranchesResult, bs homeBranchState, isCloud bool) {
	if !bs.Base {
		if bs.Branch == "" {
			return
		}
		tooltip := "Current checkout branch: " + bs.Branch
		if cs.RunOn == "existing_worktree" {
			tooltip = "Worktree branch: " + bs.Branch
		}
		// TODO(mygo 1.0): envControl no longer takes a context: give the key to the element it makes with .Key
		envControl("arrow.triangle.pull", truncateLabel(bs.Branch, 22), "Branch: "+bs.Branch, tooltip, false)
		return
	}

	label := "Base branch: " + bs.Branch
	tooltip := label + " (new worktree branches from this ref)"
	if isCloud {
		tooltip = label + " (sandbox clones this ref)"
	}
	// TODO(mygo 1.0): envControl no longer takes a context: give the key to the element it makes with .Key
	btn := envControl("arrow.triangle.pull", "from "+truncateLabel(bs.Branch, 20), label, tooltip, true)
	primary, worktree := baseBranchMenuGroups(proj, fetched, bs.Branch)
	btn.PopoverMenuButton(func(m *ui.Menu) {
		item := func(b string) {
			sub := ""
			switch b {
			case proj.DefaultBranch:
				sub = "default"
			case fetched.Current:
				sub = "checked out"
			}
			if m.Item(b).Subtitle(sub).Radio(b == bs.Branch).Chosen() {
				cs.Branch = b
				cs.UserPickedBranch = true
			}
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
		At:   s.AnchorBottomEnd,
		Self: s.AnchorTopEnd,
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
	wtMode := cs.RunOn
	wtPath := strings.TrimSpace(cs.WorktreePath)
	baseBranch := currentHomeBranchState(st, cs).Branch
	if cs.ProjectID == "" {
		wtMode = "scratch"
		wtPath = ""
		baseBranch = ""
	} else if wtMode == "" || wtMode == "scratch" {
		wtMode = "worktree"
	}
	attIDs := make([]string, 0, len(cs.Attachments))
	for _, a := range cs.Attachments {
		attIDs = append(attIDs, a.ID)
	}
	title := strings.TrimSpace(prompt)
	if len(title) > 56 {
		title = title[:56] + "…"
	}
	if title == "" {
		title = "New thread"
	}
	params := protocol.ThreadCreateParams{
		HostID:         cs.HostID,
		Kind:           protocol.ThreadKindThread,
		ProjectID:      cs.ProjectID,
		FolderID:       cs.FolderID,
		Tags:           slices.Clone(cs.TagIDs),
		Title:          title,
		ProviderID:     cs.ProviderID,
		ModelID:        cs.ModelID,
		Effort:         cs.Effort,
		Speed:          cs.Speed,
		PermissionMode: cs.PermissionMode,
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
	cs.Draft = ""
	cs.Attachments = nil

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
				reportStep("clone_repo", "", snap.CloudRepoURL, "running", "")
				if rp, ok := state.PrepareCloudSandboxProjectWithLaunchID(ctx, st.Backend, targetHostID, snap.SelectedProj, snap.CloudRepoURL, params.BaseBranch, pendingID); ok {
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
		}
		st.CompletePendingLaunch(pendingID, created)
	})
}
