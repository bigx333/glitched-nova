package thread

import (
	"cmp"
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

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
	hydrated, projID := consumeHomeComposeDraft(st)
	quotes := st.TakeChatQuotes("")

	snap := computeComposerDefaults(composerDefaultsSnapshot{}, st, "")
	if preHost != "" {
		snap.HostID = st.NormalizeLaunchHostID(preHost)
	} else if snap.HostID != "" {
		snap.HostID = st.NormalizeLaunchHostID(snap.HostID)
	}
	if host, ok := st.LaunchHostOf(projID, snap.HostID); ok {
		if host != snap.HostID { // It may have other models.
			snap = computeComposerDefaults(composerDefaultsSnapshot{HostID: host}, st, "")
		}
		snap.HostID, snap.ProjectID = host, projID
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

	cs := &composerState{
		Initialized:     snap.Initialized,
		UserPickedModel: snap.UserPickedModel,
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
	cs.initSignals()
	var start *protocol.ThreadCreateParams
	if preHost == "" && projID == "" {
		start = st.NewThreadStart()
		st.TakeAddedProject()
	}
	if start != nil {
		cs.resume(cs.takeDraft(st, state.NewThreadChat(start.ProjectID)), start)
	} else if d := cs.takeDraft(st, state.NewThreadChat(snap.ProjectID)); d.Start != nil && (preHost == "" || st.NormalizeLaunchHostID(d.Start.HostID) == snap.HostID) {
		cs.resume(d, nil)
	}
	draft, anns := quotesIntoDraft(withPrompt(hydrated, cs.Draft.Peek()), quotes)
	cs.Draft, cs.mountAnnotations = ui.NewSignal(draft), anns
	cs.PendingCaretEnd = cs.PendingCaretEnd || len(quotes) > 0
	return cs
}

// withPrompt puts a prompt from elsewhere above what is typed already.
func withPrompt(prompt, draft string) string {
	if draft == prompt || strings.HasPrefix(draft, prompt+"\n") {
		return draft
	}
	return state.JoinDrafts(prompt, draft)
}

// HomeView renders the New Thread (/new) screen:
//   - a responsive wave, a Display greeting and one line that states where the thread will run
//   - the hero composer (MinHeight 144)
//   - the Host / Project / Worktree / Branch row under the card
//   - with a project: up to four starters and "Jump back in"; without one:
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

	root := ui.Box().Key("nova-home-root").
		Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Background(canvasBgFn), s.Overflow(s.Clip))

	cs := newHomeComposerState(st)
	postMountAnnotations(c, st, cs, "")
	attachThreadDropTarget(root, st, cs, "", func() bool { return false })
	takeKeyboard := func() {
		if cs.Editor.Valid() && st.ConsumeComposerFocus("") {
			cs.Editor.Focus()
		}
	}
	c.Post(takeKeyboard)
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
			ver:    st.Track(state.DomainNav, state.DomainData, state.DomainThreads, state.DomainModal, state.DomainPalette),
			hostID: cs.HostID.Get(),
			projID: cs.ProjectID.Get(),
			skip:   cs.SkipProjectSetup.Get(),
		}
	}, func(_, _ homeSyncKey) {
		how, projectsKnown := draftPicked, len(st.Projects) > 0 || st.ProjectsListed
		if hub := st.ActiveHub.Key(); cs.place.hub == "" {
			cs.place.hub = hub
		} else if hub != cs.place.hub {
			// What was typed stays with the hub it was typed for.
			left, _ := st.LeftNewThread()
			d := st.Draft(state.NewThreadChat(left))
			cs.goTo(st, &draftPlace{hub: hub, chat: state.NewThreadChat(left)})
			cs.resume(d, &protocol.ThreadCreateParams{ProjectID: left})
			cs.loadDraft(d)
		}
		cs.takeArrived(st) // before the draft goes to another project
		if preHost := consumeHomeHostID(st); preHost != "" {
			selectHomeHost(st, cs, preHost)
		} else if hid := cs.HostID.Peek(); hid != "" && st.NormalizeLaunchHostID(hid) != hid {
			selectHomeHost(st, cs, hid)
		}
		hydrated, projID := consumeHomeComposeDraft(st)
		if _, ok := st.LaunchHostOf(projID, cs.HostID.Peek()); ok && hydrated != "" && cs.place.chat != state.NewThreadChat(projID) {
			cs.goToProject(st, projID)
			cs.pendingStart, how = nil, draftStays
		}
		if added := st.TakeAddedProject(); added != "" {
			cs.goToProject(st, added)
		}
		if cs.SkipProjectSetup.Peek() {
			cs.pendingStart = nil // Work without a project was chosen meanwhile.
		}
		if start := cs.pendingStart; start != nil && (projectsKnown || start.ProjectID == "") {
			cs.pendingStart = nil
			cs.startWith(st, start)
			if cs.ProjectID.Peek() != start.ProjectID {
				how = draftJoins // Its project is gone.
			}
		}
		hostProjects := st.ProjectsForHost(cs.HostID.Peek())
		if pid := cs.ProjectID.Peek(); pid != "" && !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == pid }) {
			if !projectsKnown {
				cs.pendingStart = ui.Untrack(cs.start) // The hub lists them again.
			}
			how = draftJoins
			cs.ProjectID.Set("")
			cs.WorktreePath.Set("")
			cs.UserPickedBranch = false
		}
		if cs.ProjectID.Peek() == "" && len(hostProjects) > 0 && !cs.SkipProjectSetup.Peek() {
			next := hostProjects[0].ID
			if start := st.NewThreadStart(); start != nil && slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == start.ProjectID }) {
				next = start.ProjectID
			}
			cs.ProjectID.Set(next)
			cs.UserPickedBranch = false
			how = draftJoins
		}
		if cs.pendingStart == nil {
			cs.moveDraft(st, how)
		}
		if hydrated != "" {
			cs.resetDraft(withPrompt(hydrated, cs.Draft.Peek()))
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
		takeKeyboard()
	})
	cs.keepDraft(c, st)

	root.Children(func() {
		winSize := c.Size()
		// Drawn last, over the whole view.
		defer renderThreadDropOverlay("home-link-drop", cs, pFn)

		scroll := ui.ScrollView().Key("nova-home-scroll").
			Style(s.Width(s.Fill), s.Height(s.Fill))
		place := scroll.Size()
		scroll.
			Children(func() {
				// Centered hero column lifted slightly above vertical center.
				centerCol := ui.Column().Key("nova-home-center").
					Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Padding(theme.Space12, theme.Space24, theme.Space32, theme.Space24),
						s.MinHeight(func() s.Length {
							// As high as its place, so there is nothing to scroll.
							if h := place.Get().Height; h > 0 {
								return s.Px(h)
							}
							return s.Percent(100)
						}),
					)
				centerCol.Children(func() {
					theme.Wave("home-wave", cs.Draft.Get, func() bool {
						st.Track(state.DomainThreads)
						for _, th := range st.Threads {
							if !th.Archived && th.Status == protocol.ThreadStatusWorking {
								return true
							}
						}
						return false
					}).Style(s.Width(s.Fill), s.MaxWidth(1080), s.Height(func() s.Length {
						return s.Px(min(max(72, (winSize.Get().Height-510)*0.50), 240))
					}), s.NoShrink(true))
					ui.Column().Key("nova-home-hero").
						Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingWidth)).
						Children(func() {
							ui.Column().Key("nova-home-greeting").
								Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8), s.Padding(theme.Space8, 0, theme.Space24, 0)).
								Children(func() {
									theme.Display.Apply(ui.Text("What should we build?")).
										Style(s.TextColor(func() s.Color { return pFn().Text }), s.SingleLine(true))
									theme.Body.Apply(ui.Text(func() string {
										st.Track(state.DomainData, state.DomainThreads)
										cs.BranchRev.Get()
										return homeTargetLine(st, cs)
									})).Style(s.TextColor(func() s.Color { return pFn().TextSecondary }), s.SingleLine(true))
								})

							renderComposer(st, cs, composerOptions{
								KeyPrefix:   "home",
								IsHome:      true,
								SubmitLabel: "Start",
								OnLaunch: func(prompt string) bool {
									return launchNewThread(st, cs, prompt)
								},
							})

							// Env row under the card: Host, Project, Worktree, Branch.
							renderHomeControlBar(st, cs, "home")

							ui.Column().Key("nova-home-below").
								Style(s.Width(s.Fill), s.Gap(theme.Space20), s.Padding(theme.Space20, 0, 0, 0)).
								Children(func() {
									ui.Dynamic(func() {
										st.Track(state.DomainData, state.DomainThreads)
										hostProjects := st.ProjectsForHost(cs.HostID.Get())
										if step, ok := UnansweredStep(st, cs.HostID.Get(), threadRunCall(st)); ok && len(hostProjects) == 0 {
											renderHomeStep(step)
											renderHomeJumpBackIn(st, HomeRecentThreads(st, HomeRecentShown))
											return
										}
										if len(hostProjects) == 0 && (!st.ProjectsKnown(cs.HostID.Get()) || st.ThreadsUnknown() != "") {
											renderHomeJumpBackIn(st, HomeRecentThreads(st, HomeRecentShown))
											return
										}
										if len(hostProjects) == 0 {
											renderHomeSetup(homeSetupSteps(st, cs))
											return
										}
										renderHomeStarters(cs, HomeStarters(st, homeActiveProject(st, cs)))
										renderHomeJumpBackIn(st, HomeRecentThreads(st, HomeRecentShown))
									})
								})
						})
				})
			})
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
		where = "on this computer"
		if runtime.GOOS == "darwin" {
			where = "on this Mac"
		}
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

// consumeHomeComposeDraft takes what the next new thread is to begin with, and
// the project it is for, if any.
func consumeHomeComposeDraft(st *state.AppState) (draft, projectID string) {
	if st == nil {
		return "", ""
	}
	if strings.TrimSpace(st.CommandPalette.ComposeDraft) != "" {
		draft = st.CommandPalette.ComposeDraft
		st.CommandPalette.ComposeDraft = ""
	}
	if tab := st.ActiveTab(); tab != nil && tab.Route.Kind == state.RouteNew {
		if strings.TrimSpace(tab.Route.Query) != "" {
			if draft == "" {
				draft, projectID = tab.Route.Query, tab.Route.Project
			}
			tab.Route.Query, tab.Route.Project = "", ""
			if tab.HistoryIdx >= 0 && tab.HistoryIdx < len(tab.History) && tab.History[tab.HistoryIdx].Kind == state.RouteNew {
				tab.History[tab.HistoryIdx].Query, tab.History[tab.HistoryIdx].Project = "", ""
			}
		}
	}
	return draft, projectID
}

// goToProject chooses a project, and its machine if the chosen one doesn't have
// it. It does nothing if the hub can't run a thread there.
func (cs *composerState) goToProject(st *state.AppState, id string) {
	if host, ok := st.LaunchHostOf(id, cs.HostID.Peek()); ok {
		cs.goToProjectOn(st, id, host)
	}
}

func (cs *composerState) goToProjectOn(st *state.AppState, id, host string) {
	if host != cs.HostID.Peek() {
		selectHomeHost(st, cs, host)
		if len(st.ProvidersForHost(host)) == 0 {
			// The hub's models stand in for the machine's. Once those are known,
			// the choice is checked again.
			cs.UserPickedModel = false
		}
	}
	cs.pickProject(id)
}

// pickProject chooses a project of the chosen machine.
func (cs *composerState) pickProject(id string) {
	cs.ProjectID.Set(id)
	cs.SkipProjectSetup.Set(false)
	cs.UserPickedBranch = false
	cs.WorktreePath.Set("")
	cs.ShowCustomWorktreeInput.Set(false)
	if r := cs.RunOn.Peek(); r == "scratch" || r == "" || r == "existing_worktree" {
		cs.RunOn.Set("worktree")
	}
}

// pickScratch chooses to work without a project.
func (cs *composerState) pickScratch() {
	cs.ProjectID.Set("")
	cs.RunOn.Set("scratch")
	cs.WorktreePath.Set("")
	cs.ShowCustomWorktreeInput.Set(false)
	cs.SkipProjectSetup.Set(true)
	cs.UserPickedBranch = false
}

// WorktreeShortName names a worktree without its branch.
func WorktreeShortName(wt protocol.Worktree) string {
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
	label := WorktreeShortName(wt)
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
	norm := cs.launchHost(st, hostID)
	cs.HostID.Set(norm)
	if st.HostDisabled(hostID) {
		where := "Choose where to run this."
		if norm != "" || !cs.Captain {
			where = "This now runs on " + st.HostDisplayName(norm) + "."
		}
		st.PushToast(state.ToastWarning, st.HostDisplayName(hostID)+" is disabled", where)
	}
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
	if len(groups) > 0 && !canRunModel(groups, provID, modID) {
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

// isWorktreeBranch reports whether Nova named a branch, as usual or with the
// user's own prefix.
func isWorktreeBranch(st *state.AppState, branch string) bool {
	own := st.Preferences.BranchPref
	return strings.HasPrefix(branch, worktreeBranchPrefix) || own != "" && strings.HasPrefix(branch, own)
}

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

	picked := cs.Branch.Get() // Read in any case, to be told of a pick.
	if !cs.UserPickedBranch {
		picked = ""
	}
	if st.IsCloudProviderHost(hostID) {
		// The hub looks for the branch on the Git remote, not in this list.
		fetched, hasFetched = protocol.GitBranchesResult{}, false
	}
	return homeBranchState{Base: true, Branch: newWorktreeBase(st, defaultBranch, picked, fetched, hasFetched)}
}

// newWorktreeBase is the branch a new worktree starts from: the picked one, or
// the project's default.
func newWorktreeBase(st *state.AppState, defaultBranch, picked string, fetched protocol.GitBranchesResult, hasFetched bool) string {
	defaultBranch, picked, current := strings.TrimSpace(defaultBranch), strings.TrimSpace(picked), strings.TrimSpace(fetched.Current)
	known := func(b string) bool {
		return b != "" && (!hasFetched || len(fetched.Branches) == 0 || b == current || slices.Contains(fetched.Branches, b))
	}
	firstPrimary := ""
	for _, b := range fetched.Branches {
		if b = strings.TrimSpace(b); b != "" && !isWorktreeBranch(st, b) {
			firstPrimary = b
			break
		}
	}
	base := cmp.Or(current, defaultBranch, "main")
	if isWorktreeBranch(st, current) && firstPrimary != "" {
		base = firstPrimary
	}
	switch {
	case known(picked):
		base = picked
	case known(defaultBranch):
		base = defaultBranch
	case slices.Contains(fetched.Branches, "main"):
		base = "main"
	case slices.Contains(fetched.Branches, "master"):
		base = "master"
	}
	return base
}

// homeBranchLookupHostID returns the host that owns the checkout inspected by
// git.branches. Cloud sandboxes are synthetic until launch, so a local project
// launched in Cloud still reads its branch list from its source host.
func homeBranchLookupHostID(st *state.AppState, cs *composerState, proj *protocol.Project) string {
	return projectLookupHost(st, cs.HostID.Get(), proj)
}

// projectLookupHost is the machine to look in for the files of proj, for a new
// chat that is to run on hostID: a sandbox that isn't made yet has none.
func projectLookupHost(st *state.AppState, hostID string, proj *protocol.Project) string {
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

// launchBranch is the branch to send with a launch. For a sandbox it is only
// one that the user picked, which has to be on the Git remote. Without one, the
// hub finds a default branch that is there.
func launchBranch(st *state.AppState, cs *composerState) string {
	if st.IsCloudProviderHost(cs.HostID.Get()) && !cs.UserPickedBranch {
		return ""
	}
	return currentHomeBranchState(st, cs).Branch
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
	wts := st.WorktreesOn(cs.ProjectID.Get(), cs.HostID.Get())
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

// BaseBranchMenuGroups orders base-branch choices: the default branch, the
// checked-out branch, then the rest. Nova worktree branches go in their own
// group so they never crowd out normal branches.
func BaseBranchMenuGroups(st *state.AppState, proj *protocol.Project, fetched protocol.GitBranchesResult, selected string) (primary, worktree []string) {
	add := func(b string) {
		b = strings.TrimSpace(b)
		if b == "" || slices.Contains(primary, b) || slices.Contains(worktree, b) {
			return
		}
		if isWorktreeBranch(st, b) {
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

// BranchNote says what is special about a branch of BaseBranchMenuGroups.
func BranchNote(proj *protocol.Project, fetched protocol.GitBranchesResult, branch string) string {
	switch branch {
	case proj.DefaultBranch:
		return "default"
	case fetched.Current:
		return "checked out"
	}
	return ""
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
		showHostSelector := cs.Captain || len(st.Hosts) > 1 || st.HasConfiguredSandboxProvider() || st.IsRemoteHost(hostID) || st.IsRemoteHub()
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
			// 0. Host selector pill (shown when multiple hosts, remote hub, or configured sandbox providers exist)
			ui.Show(func() bool { return snapFn().showHostSelector }, func() {
				hostIconKeyFn := func() string {
					s := snapFn()
					hostIcon := "laptopcomputer"
					if cs.Captain && s.hostID == "" {
						hostIcon = "cloud"
					} else if pid, ok := state.ParseCloudProviderHostID(s.hostID); ok {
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
				hostLabel := func() string {
					id := snapFn().hostID
					if cs.Captain && id == "" {
						return "Select sandbox…"
					}
					return st.HostDisplayName(id)
				}
				ui.DynamicOn(hostIconKeyFn, func(hostIcon string) {
					hostBtn := envControl(
						keyPrefix+"-host-btn",
						hostIcon,
						func() string { return truncateLabel(hostLabel(), 18) },
						func() string { return "Host: " + hostLabel() },
						func() string { return "Host: " + hostLabel() },
						true,
					)
					hostBtn.PopoverMenuButton(func(m *ui.Menu) {
						curHost := cs.HostID.Peek()
						if !cs.Captain {
							localName := st.HostDisplayName("")
							localSub := "This computer"
							if st.IsRemoteHub() {
								localSub = "Active hub"
							}
							m.Item(localName).Subtitle(localSub).Radio(!st.IsRemoteHost(curHost)).OnClick(func() {
								selectHomeHost(st, cs, "")
							})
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
							if !cs.Captain || len(localSandboxes) > 0 {
								m.Separator()
							}
							m.Item("Cloud").Disabled(true)
							for _, sp := range cloudSandboxes {
								cloudID := state.CloudProviderHostID(sp.ID)
								m.Item(state.SandboxProviderShortName(sp.ID)).Subtitle(state.SandboxProviderSubtitle(sp.ID)).Radio(curHost == cloudID).OnClick(func() {
									selectHomeHost(st, cs, cloudID)
								})
							}
						}

						var machines []protocol.Host
						machinesTitle := "Remote machines"
						if cs.Captain {
							machinesTitle = "Existing sandboxes"
							for _, id := range st.CaptainSandboxes() {
								if h, ok := st.HostByID(id); ok {
									machines = append(machines, *h)
								}
							}
						}
						if !cs.Captain {
							machines = st.LaunchMachines()
						}

						if len(machines) > 0 {
							if !cs.Captain || len(configured) > 0 {
								m.Separator()
							}
							m.Item(machinesTitle).Disabled(true)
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

						if !cs.Captain || curHost != "" {
							m.Separator()
						}
						m.Item("Manage Sandboxes").OnClick(func() {
							st.CloseNewCaptainModal()
							st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
						})
					}, ui.PopoverMenuButtonOptions{
						Placement: ui.Placement{Side: ui.SideBottom, Align: s.Start},
					})
				})
			})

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
						cs.pickScratch()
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
						cs.pickProject(proj.ID)
					})
				}
				if !cs.RequireProject.Peek() || len(sn.hostProjects) > 0 {
					m.Separator()
				}
				if step, ok := UnansweredStep(st, curHostID, threadRunCall(st)); ok && len(sn.hostProjects) == 0 {
					m.Item(step.Title).Subtitle(step.Hint).OnClick(step.Do)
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
				if cs.Captain && sn.hostID == "" {
					return "none"
				}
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
		})

		// 3. Branch, right-aligned: a base-branch picker for new worktrees
		// and sandboxes, or the branch already checked out, read-only.
		ui.Show(func() bool { sn := snapFn(); return sn.hasProject && (!cs.Captain || sn.hostID != "") }, func() {
			renderHomeBranchControl(st, cs, keyPrefix, snapFn)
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
				name = WorktreeShortName(*sn.selectedWT)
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
			if wts := st.WorktreesOn(cs.ProjectID.Peek(), cs.HostID.Peek()); len(wts) > 0 {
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

func renderHomeBranchControl(st *state.AppState, cs *composerState, keyPrefix string, snapFn func() homeBarSnap) {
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
			primary, worktree := BaseBranchMenuGroups(st, sn.activeProject, sn.fetchedBranches, sn.branchState.Branch)
			item := func(b string) {
				m.Item(b).Subtitle(BranchNote(sn.activeProject, sn.fetchedBranches, b)).Radio(b == sn.branchState.Branch).OnClick(func() {
					cs.Branch.Set(b)
					cs.UserPickedBranch = true
					cs.BranchRev.Update(func(n uint64) uint64 { return n + 1 }) // The pick may be the branch shown already.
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

func launchNewThread(st *state.AppState, cs *composerState, prompt string) bool {
	if st == nil || cs == nil {
		return false
	}
	wtMode := cs.RunOn.Peek()
	wtPath := strings.TrimSpace(cs.WorktreePath.Peek())
	baseBranch := launchBranch(st, cs)
	projID := cs.ProjectID.Peek()
	attIDs, atts := messageAttachments("", cs.Attachments.Peek())
	// The params have no title: the hub makes one, and keeps a given one as it is.
	params := NewThreadParams(st, protocol.ThreadCreateParams{
		HostID:         cs.HostID.Peek(),
		ProjectID:      projID,
		FolderID:       cs.FolderID.Peek(),
		Tags:           slices.Clone(cs.TagIDs.Peek()),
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
	}, ProjectGit{})
	params.AccessBeforePlan = cs.beforePlan
	if st.IsCloudProviderHost(params.HostID) {
		params.BaseBranch = baseBranch
	}

	projName := ""
	for _, pr := range st.Projects {
		if params.ProjectID != "" && pr.ID == params.ProjectID {
			projName = strings.TrimSpace(pr.Name)
			break
		}
	}

	if st.StartLaunch(protocol.LaunchStartParams{Title: LaunchTitle(prompt), ProjectName: projName, Thread: &params}, atts...) == "" {
		return false
	}
	if cs.gone { // Opening the chat already unmounted the composer.
		st.SetDraft(cs.place.hub, cs.place.chat, state.ComposerDraft{})
	} else {
		cs.loadDraft(state.ComposerDraft{})
	}
	return true
}
