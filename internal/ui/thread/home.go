package thread

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

// OnAddProjectFolder is an optional native directory-picker hook wired by the
// desktop host (cmd/capy/gui.go) or tests. When set, selecting "+ Add project
// folder…" in ProjectSelect, ComposerFooter, or HomeWelcome opens a native
// folder picker and passes the chosen directory path to cb on the UI thread.
var OnAddProjectFolder func(cb func(path string))

// HomeView renders Capy's centered hero New Thread (/new) screen with:
//   - Welcome empty-state project picker when st.Projects is empty
//   - Above-composer control bar (ProjectSelect, RunOnSelect, BranchSelect)
//   - Full rich composer (multiline TextArea, @ mentions, / commands, + menu,
//     ModelPicker grouped by Claude Code & Codex, Effort selector, Start button)
func HomeView(c *ui.Context, st *state.AppState) ui.Element {
	if st == nil {
		st = state.NewAppState(nil)
	}
	p := theme.Current(c)
	tk := capyStyle(p)

	root := ui.Scroll(c.Key("capy-home-scroll")).
		Grow(1).
		Fill().
		Background(p.Panel).
		Gradient(p.Panel, p.Chrome, 180)

	cs := ui.Local(root, composerStateKey{}, func() composerState {
		return composerState{}
	})

	// Consume RouteNew.ID when navigated from Settings ("Open Thread" on a sandbox/host).
	if preHost := consumeHomeHostID(st); preHost != "" {
		selectHomeHost(st, cs, preHost)
	}

	resolveComposerDefaults(cs, st, "")

	// Consume RouteNew.Query / CommandPalette.ComposeDraft when navigated here
	// from Cmd+K quick-compose or Issues "Start thread".
	if hydrated := consumeHomeComposeDraft(st); hydrated != "" {
		cs.Draft = hydrated
		cs.InputHandle.Focus(c)
	}

	// Keep selected project synced to the active host's projects.
	hostProjects := st.ProjectsForHost(cs.HostID)
	if cs.ProjectID != "" && !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == cs.ProjectID }) {
		cs.ProjectID = ""
		cs.WorktreePath = ""
	}
	if cs.ProjectID == "" && len(hostProjects) > 0 && !cs.SkipProjectSetup {
		cs.ProjectID = hostProjects[0].ID
		if hostProjects[0].DefaultBranch != "" {
			cs.Branch = hostProjects[0].DefaultBranch
		}
	}

	root.Children(func() {
		// Centered airy column with Capy's exact 712px max width, lifted slightly above
		// vertical center (~10dvh bottom offset) and zero hero headline above the composer.
		ui.Column(c.Key("capy-home-center")).
			FillWidth().
			MinHeightPercent(100).
			AlignItems(ui.Center).
			Justify(ui.Center).
			Padding(32, 24, 96, 24).
			Children(func() {
				ui.Column(c.Key("capy-home-hero")).
					FillWidth().
					MaxWidth(712).
					Gap(0).
					Children(func() {
						// Empty-state welcome project picker when no local projects are configured yet.
						if !st.IsRemoteHost(cs.HostID) && len(hostProjects) == 0 && !cs.SkipProjectSetup {
							ui.Column(c).FillWidth().Padding(0, 0, 14, 0).Children(func() {
								renderHomeWelcomeCard(c, st, cs)
							})
						}

						// Above-composer bare control strip: ProjectSelect, RunOnSelect, BranchSelect
						renderHomeControlBar(c, st, cs)

						// Full rich Capy composer card
						renderComposer(c, st, cs, composerOptions{
							KeyPrefix:         "home",
							IsHome:            true,
							KeepDraftOnSubmit: true,
							SubmitLabel:       "Start",
							Placeholder:       "Ask anything, / for commands, @ for context",
							OnSubmit: func(prompt string) {
								launchNewThread(st, cs, prompt)
							},
						})

						// Subtle starter prompt suggestions below composer card
						renderHomeStarterChips(c, cs, tk)
					})
			})
	})

	return root
}

func renderHomeWelcomeCard(c *ui.Context, st *state.AppState, cs *composerState) {
	p := theme.Current(c)
	tk := capyStyle(p)

	card := applyCardChrome(
		ui.Column(c.Key("home-welcome-card")).
			FillWidth().
			Padding(16).
			Gap(10),
		tk,
	)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				theme.Icon(c, "folder", 14, tk.Muted1)
				ui.Text(c, "Link your first local repository").
					FontSize(14).
					FontWeight(500).
					TextColor(p.Text)
			})
			theme.Badge(c, "Local-first", p.Accent, p.AccentSoft)
		})
		ui.Text(c, "Add a local Git repository so Capy can spin up clean worktrees, track turn-by-turn diffs, and run setup hooks.").
			FontSize(12.5).
			TextColor(tk.Muted1)

		ui.Row(c.Key("welcome-inputs")).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("welcome-proj-name"), &cs.NewProjectName).
				Width(180).
				Height(28).
				Radius(capyRadiusControl).
				Placeholder("Project name (e.g. capy)").
				FontSize(12.5)
			ui.TextInput(c.Key("welcome-proj-path"), &cs.NewProjectPath).
				Grow(1).
				Height(28).
				Radius(capyRadiusControl).
				Placeholder("Repository path (e.g. /Users/dev/capy)").
				FontSize(12.5)
			if OnAddProjectFolder != nil {
				browseBtn := ui.Button(c.Key("welcome-browse-folder"), "Browse…").
					Height(28).
					Padding(0, 10).
					Radius(capyRadiusControl).
					FontSize(12)
				browseBtn.OnClick(func() {
					OnAddProjectFolder(func(picked string) {
						addProjectFromFolder(st, cs, picked)
					})
				})
			}
		})

		ui.Row(c.Key("welcome-actions")).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			scratchBtn := ui.Button(c.Key("welcome-skip"), "Use scratch workspace").
				Height(28).
				Radius(capyRadiusControl).
				FontSize(12)
			scratchBtn.OnClick(func() {
				cs.SkipProjectSetup = true
				cs.ProjectID = ""
				cs.RunOn = "scratch"
				cs.WorktreePath = ""
			})

			addBtn := ui.PrimaryButton(c.Key("welcome-add-proj"), "Add Project").
				Height(28).
				Padding(0, 12).
				Radius(capyRadiusControl).
				FontSize(12)
			addBtn.OnClick(func() {
				rootPath := strings.TrimSpace(cs.NewProjectPath)
				name := strings.TrimSpace(cs.NewProjectName)
				if rootPath == "" && OnAddProjectFolder != nil {
					OnAddProjectFolder(func(picked string) {
						picked = strings.TrimSpace(picked)
						if picked == "" {
							return
						}
						projName := name
						if projName == "" {
							projName = filepath.Base(picked)
						}
						createLocalProject(st, cs, projName, picked)
					})
					return
				}
				if rootPath == "" {
					rootPath = "/workspace/project"
				}
				if name == "" {
					name = filepath.Base(rootPath)
				}
				createLocalProject(st, cs, name, rootPath)
			})
		})
	})
}

func addProjectFromFolder(st *state.AppState, cs *composerState, picked string) {
	rootPath := strings.TrimSpace(picked)
	if rootPath == "" {
		return
	}
	name := filepath.Base(rootPath)
	if name == "" || name == "." || name == "/" {
		name = rootPath
	}
	createLocalProject(st, cs, name, rootPath)
}

func upsertProjectInState(st *state.AppState, proj protocol.Project) {
	if st == nil || proj.ID == "" {
		return
	}
	if idx := slices.IndexFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == proj.ID }); idx >= 0 {
		st.Projects[idx] = proj
		return
	}
	st.Projects = append(st.Projects, proj)
}

func createLocalProject(st *state.AppState, cs *composerState, name, rootPath string) {
	params := protocol.ProjectCreateParams{
		Name:     name,
		RootPath: rootPath,
	}
	var created protocol.Project
	runBackend(st, func(ctx context.Context) error {
		proj, err := st.Backend.CreateProject(ctx, params)
		if err != nil {
			return err
		}
		created = proj
		return nil
	}, func(err error) {
		if err != nil {
			if !errors.Is(err, state.ErrBackendUnavailable) {
				st.PushToast(state.ToastError, "Failed to add project", err.Error())
				return
			}
			now := time.Now()
			created = protocol.Project{
				ID:            fmt.Sprintf("proj-%d", now.UnixNano()),
				Name:          name,
				RootPath:      rootPath,
				DefaultBranch: "main",
				CreatedAt:     now,
				UpdatedAt:     now,
			}
		}
		if created.ID == "" {
			st.PushToast(state.ToastError, "Failed to add project", "daemon returned an empty project ID")
			return
		}
		upsertProjectInState(st, created)
		cs.ProjectID = created.ID
		cs.Branch = created.DefaultBranch
		if cs.Branch == "" {
			cs.Branch = "main"
		}
		cs.RunOn = "worktree"
		cs.WorktreePath = ""
		cs.ShowCustomWorktreeInput = false
		cs.NewProjectName = ""
		cs.NewProjectPath = ""
		cs.SkipProjectSetup = false
		st.PushToast(state.ToastSuccess, "Project added", created.Name)
	})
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
	if !st.IsRemoteHost(hostID) {
		cs.HostID = ""
	} else {
		cs.HostID = strings.TrimSpace(hostID)
	}
	cs.WorktreePath = ""
	cs.ShowCustomWorktreeInput = false

	hostProjects := st.ProjectsForHost(cs.HostID)
	if len(hostProjects) > 0 {
		cs.ProjectID = hostProjects[0].ID
		cs.SkipProjectSetup = false
		if hostProjects[0].DefaultBranch != "" {
			cs.Branch = hostProjects[0].DefaultBranch
		}
		if cs.RunOn == "" || cs.RunOn == "scratch" {
			cs.RunOn = "worktree"
		}
	} else {
		cs.ProjectID = ""
		cs.RunOn = "scratch"
	}

	// Re-evaluate selected model against the newly selected host's providers.
	groups := groupedProvidersForHost(st, cs.HostID)
	if len(groups) > 0 && !modelExistsInGroups(groups, cs.ProviderID, cs.ModelID) {
		cs.UserPickedModel = false
		if pid, mid, ok := pickDefaultProviderModel(groups, cs.ProviderID); ok {
			cs.ProviderID = pid
			cs.ModelID = mid
		}
	}

	// Lazily load remote host providers once if not yet cached.
	if st != nil && st.Backend != nil && st.IsRemoteHost(cs.HostID) && len(st.ProvidersForHost(cs.HostID)) == 0 {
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

func renderHomeControlBar(c *ui.Context, st *state.AppState, cs *composerState) {
	p := theme.Current(c)
	tk := capyStyle(p)

	hostProjects := st.ProjectsForHost(cs.HostID)
	var activeProject *protocol.Project
	for i := range hostProjects {
		if hostProjects[i].ID == cs.ProjectID {
			activeProject = &hostProjects[i]
			break
		}
	}
	hasProject := activeProject != nil

	projLabel := "No project (Scratch)"
	if hasProject {
		projLabel = activeProject.Name
	}

	var fetchedBranches protocol.GitBranchesResult
	hasFetchedBranches := false
	branchLabel := cs.Branch
	if hasProject {
		root := composerWorkspaceRoot(st, cs, "")
		fetchedBranches, hasFetchedBranches = ensureBranchesLoaded(st, cs, root, "")
		if hasFetchedBranches && fetchedBranches.Current != "" {
			// If current branch wasn't explicitly chosen or doesn't exist in repo branches,
			// prefer the repository's live current branch.
			if branchLabel == "" || (len(fetchedBranches.Branches) > 0 && !slices.Contains(fetchedBranches.Branches, branchLabel) && branchLabel != fetchedBranches.Current) {
				branchLabel = fetchedBranches.Current
				cs.Branch = fetchedBranches.Current
			}
		}
		if branchLabel == "" {
			if activeProject.DefaultBranch != "" {
				branchLabel = activeProject.DefaultBranch
			} else {
				branchLabel = "main"
			}
		}
	}

	runOnLabel := runOnDisplayLabel(cs.RunOn)
	showHostSelector := len(st.Hosts) > 1 || st.HasConfiguredSandboxProvider() || st.IsRemoteHost(cs.HostID)

	ui.Row(c.Key("home-control-bar")).
		FillWidth().
		MinHeight(32).
		Padding(0, 10, 6, 10).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Wrap().
		Gap(10).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(10).Wrap().Children(func() {
				// 0. Host selector pill (shown when multiple hosts or configured sandbox providers exist)
				if showHostSelector {
					hostLabel := st.HostDisplayName(cs.HostID)
					hostIcon := "laptopcomputer"
					if h, ok := st.HostByID(cs.HostID); ok && h.Kind == protocol.HostKindSandbox {
						hostIcon = "cloud"
					}
					hostBtn := controlChipButton(c.Key("home-host-select"), hostIcon, hostLabel, "Host: "+hostLabel)
					hostBtn.PopoverMenuButton(func(m *ui.Menu) {
						localName := st.HostDisplayName("")
						if m.Item(localName).Subtitle("This computer").Radio(!st.IsRemoteHost(cs.HostID)).Chosen() {
							selectHomeHost(st, cs, "")
						}

						var machines []protocol.Host
						var sandboxes []protocol.Host
						for _, h := range st.Hosts {
							if h.IsLocal || h.Kind == protocol.HostKindLocal {
								continue
							}
							if h.Kind == protocol.HostKindSandbox {
								sandboxes = append(sandboxes, h)
							} else {
								machines = append(machines, h)
							}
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

						if len(sandboxes) > 0 {
							m.Separator()
							m.Item("Sandboxes").Disabled(true)
							for _, h := range sandboxes {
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
						if m.Item("+ New boat.dev sandbox…").Chosen() {
							st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices", SubPath: "new-sandbox-boat"})
						}
						if m.Item("Manage machines & sandboxes…").Chosen() {
							st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
						}
					}, ui.PopoverMenuButtonOptions{
						At:   ui.AnchorBottomStart,
						Self: ui.AnchorTopStart,
					})
				}

				// 1. ProjectSelect (bare Capy selector, scoped to selected HostID)
				projBtn := controlChipButton(c.Key("home-project-select"), "folder", projLabel, "Project: "+projLabel)
				projBtn.PopoverMenuButton(func(m *ui.Menu) {
					if m.Item("No project (Scratch)").Radio(cs.ProjectID == "").Chosen() {
						cs.ProjectID = ""
						cs.RunOn = "scratch"
						cs.WorktreePath = ""
						cs.ShowCustomWorktreeInput = false
						cs.SkipProjectSetup = true
					}
					if len(hostProjects) > 0 {
						m.Separator()
					}
					for _, pr := range hostProjects {
						proj := pr
						if m.Item(proj.Name).Subtitle(proj.RootPath).Radio(cs.ProjectID == proj.ID).Chosen() {
							cs.ProjectID = proj.ID
							cs.SkipProjectSetup = false
							cs.Branch = proj.DefaultBranch
							cs.WorktreePath = ""
							cs.ShowCustomWorktreeInput = false
							if cs.RunOn == "scratch" || cs.RunOn == "" {
								cs.RunOn = "worktree"
							}
						}
					}
					m.Separator()
					if m.Item("+ Add project folder…").Chosen() {
						if OnAddProjectFolder != nil && !st.IsRemoteHost(cs.HostID) {
							OnAddProjectFolder(func(picked string) {
								addProjectFromFolder(st, cs, picked)
							})
						} else if len(hostProjects) == 0 && !st.IsRemoteHost(cs.HostID) {
							cs.SkipProjectSetup = false
						} else {
							st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
						}
					}
					if m.Item("Manage machines & sandboxes…").Chosen() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
					}
				}, ui.PopoverMenuButtonOptions{
					At:   ui.AnchorBottomStart,
					Self: ui.AnchorTopStart,
				})

				if !hasProject {
					ui.Text(c, "Scratch workspace").
						FontSize(12).
						TextColor(tk.Muted2).
						SingleLine()
				} else {
					// 2. RunOnSelect (Local Worktree vs Current Checkout vs Existing Worktree)
					runOnBtn := controlChipButton(c.Key("home-runon-select"), "rectangle.split.2x1", runOnLabel, "Run on: "+runOnLabel)
					runOnBtn.PopoverMenuButton(func(m *ui.Menu) {
						modes := []struct {
							id   string
							name string
							sub  string
						}{
							{"worktree", "Local Worktree", "Isolated git worktree on a new branch"},
							{"checkout", "Current Checkout", "Edit directly in the project's active working tree"},
							{"existing_worktree", "Existing Worktree", "Attach to an existing Capy worktree on disk"},
						}
						for _, mode := range modes {
							md := mode
							if m.Item(md.name).Subtitle(md.sub).Radio(cs.RunOn == md.id).Chosen() {
								cs.RunOn = md.id
								if md.id != "existing_worktree" {
									cs.WorktreePath = ""
									cs.ShowCustomWorktreeInput = false
								} else if cs.WorktreePath == "" {
									if wts := st.WorktreesForProject(cs.ProjectID); len(wts) > 0 {
										cs.WorktreePath = wts[0].Path
										if wts[0].Branch != "" {
											cs.Branch = wts[0].Branch
										}
									}
								}
							}
						}
					}, ui.PopoverMenuButtonOptions{
						At:   ui.AnchorBottomStart,
						Self: ui.AnchorTopStart,
					})
				}
			})

			// 3. BranchSelect right-aligned (shown only when a real project is selected)
			if hasProject {
				branchBtn := controlChipButton(c.Key("home-branch-select"), "arrow.triangle.pull", branchLabel, "Base branch: "+branchLabel)
				branches := collectBranchCandidates(activeProject, branchLabel, fetchedBranches, hasFetchedBranches)
				branchBtn.PopoverMenuButton(func(m *ui.Menu) {
					for _, br := range branches {
						b := br
						if m.Item(b).Radio(branchLabel == b).Chosen() {
							cs.Branch = b
						}
					}
				}, ui.PopoverMenuButtonOptions{
					At:   ui.AnchorBottomEnd,
					Self: ui.AnchorTopEnd,
				})
			}
		})

	if hasProject && cs.RunOn == "existing_worktree" {
		renderExistingWorktreePicker(c, st, cs)
	}
}

func renderExistingWorktreePicker(c *ui.Context, st *state.AppState, cs *composerState) {
	p := theme.Current(c)
	tk := capyStyle(p)
	worktrees := st.WorktreesForProject(cs.ProjectID)

	var selectedWT *protocol.Worktree
	for i := range worktrees {
		if worktrees[i].Path == cs.WorktreePath {
			selectedWT = &worktrees[i]
			break
		}
	}

	ui.Column(c.Key("home-existing-wt-row")).
		FillWidth().
		Padding(6, 10).
		Margin(0, 0, 8, 0).
		Radius(capyRadiusCard).
		Background(tk.Card).
		Border(0.5, tk.Border2).
		Gap(6).
		Children(func() {
			if len(worktrees) == 0 {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
					ui.Row(c).Grow(1).AlignItems(ui.Center).Gap(6).Children(func() {
						theme.Icon(c, "folder", 12, tk.Muted2)
						ui.Text(c, "No worktrees for this project yet — choose Local Worktree to create one").
							FontSize(12).
							TextColor(tk.Muted1)
					})
					ui.Row(c).AlignItems(ui.Center).Gap(4).Shrink(0).Children(func() {
						if OnAddProjectFolder != nil {
							browseBtn := ui.Button(c.Key("home-wt-browse-empty"), "Browse…").
								Height(24).
								Padding(0, 8).
								Radius(capyRadiusControl).
								FontSize(11.5)
							browseBtn.OnClick(func() {
								OnAddProjectFolder(func(picked string) {
									if strings.TrimSpace(picked) != "" {
										cs.WorktreePath = strings.TrimSpace(picked)
										cs.ShowCustomWorktreeInput = true
									}
								})
							})
						}
						customBtn := ui.Button(c.Key("home-wt-custom-toggle"), "Custom path").
							Height(24).
							Padding(0, 8).
							Radius(capyRadiusControl).
							FontSize(11.5)
						customBtn.OnClick(func() {
							cs.ShowCustomWorktreeInput = !cs.ShowCustomWorktreeInput
						})
					})
				})
			} else {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						pickerLabel := "Select worktree…"
						if selectedWT != nil {
							pickerLabel = worktreeShortName(*selectedWT)
							if selectedWT.Branch != "" && selectedWT.Branch != pickerLabel {
								pickerLabel += " · " + selectedWT.Branch
							}
						} else if strings.TrimSpace(cs.WorktreePath) != "" {
							pickerLabel = filepath.Base(strings.TrimSpace(cs.WorktreePath))
						}
						wtBtn := controlChipButton(c.Key("home-existing-wt-select"), "arrow.triangle.branch", pickerLabel, "Existing worktree: "+pickerLabel)
						wtBtn.PopoverMenuButton(func(m *ui.Menu) {
							for _, wt := range worktrees {
								item := wt
								if m.Item(worktreeMenuLabel(item)).Subtitle(item.Path).Radio(cs.WorktreePath == item.Path).Chosen() {
									cs.WorktreePath = item.Path
									if item.Branch != "" {
										cs.Branch = item.Branch
									}
									cs.ShowCustomWorktreeInput = false
								}
							}
							m.Separator()
							if OnAddProjectFolder != nil {
								if m.Item("Browse worktree folder…").Chosen() {
									OnAddProjectFolder(func(picked string) {
										if strings.TrimSpace(picked) != "" {
											cs.WorktreePath = strings.TrimSpace(picked)
											cs.ShowCustomWorktreeInput = false
										}
									})
								}
							}
							if m.Item("Enter custom path…").Checked(cs.ShowCustomWorktreeInput).Chosen() {
								cs.ShowCustomWorktreeInput = !cs.ShowCustomWorktreeInput
							}
						}, ui.PopoverMenuButtonOptions{
							At:   ui.AnchorBottomStart,
							Self: ui.AnchorTopStart,
						})

						if selectedWT != nil && selectedWT.Dirty {
							theme.Badge(c, "dirty", p.Warning, p.WarningSoft)
						}
					})

					if selectedWT != nil {
						ui.Text(c, selectedWT.Path).
							Font("monospace").
							FontSize(11).
							TextColor(tk.Muted2).
							SingleLine()
					}
				})
			}

			if cs.ShowCustomWorktreeInput {
				ui.Row(c.Key("home-wt-custom-row")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "Path:").FontSize(11.5).TextColor(tk.Muted2).SingleLine()
					ui.TextInput(c.Key("home-wt-path-input"), &cs.WorktreePath).
						Grow(1).
						Height(26).
						Placeholder("/path/to/existing/worktree").
						FontSize(12)
				})
			}
		})
}

func controlChipButton(c *ui.Context, iconName, text, label string) ui.Element {
	p := theme.Current(c)
	tk := capyStyle(p)
	btn := ui.ButtonBase(c).
		Height(26).
		Padding(0, 6).
		Radius(capyRadiusControl).
		AlignItems(ui.Center).
		Gap(5).
		Label(label)
	fg := tk.Muted1
	if btn.Hovered() {
		btn.Background(p.SurfaceHover)
		fg = p.Text
	}
	btn.Children(func() {
		theme.Icon(c, iconName, 13, fg)
		ui.Text(c, text).FontSize(13).FontWeight(500).TextColor(fg).SingleLine()
		theme.Icon(c, "chevron.down", 10, tk.Muted3)
	})
	return btn
}

func runOnDisplayLabel(mode string) string {
	switch mode {
	case "checkout":
		return "Current Checkout"
	case "existing_worktree":
		return "Existing Worktree"
	case "scratch":
		return "Scratch Workspace"
	default:
		return "Local Worktree"
	}
}

func collectBranchCandidates(proj *protocol.Project, current string, fetched protocol.GitBranchesResult, hasFetched bool) []string {
	out := make([]string, 0, len(fetched.Branches)+2)
	add := func(b string) {
		b = strings.TrimSpace(b)
		if b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	if hasFetched && (len(fetched.Branches) > 0 || fetched.Current != "") {
		add(current)
		add(fetched.Current)
		for _, b := range fetched.Branches {
			add(b)
		}
		return out
	}
	// Offline / empty fallback only.
	add(current)
	if proj != nil {
		add(proj.DefaultBranch)
		for _, r := range proj.Repos {
			add(r.BaseBranch)
		}
	}
	if len(out) == 0 {
		add("main")
	}
	return out
}

func renderHomeStarterChips(c *ui.Context, cs *composerState, tk capyTokens) {
	p := theme.Current(c)
	prompts := []struct {
		label  string
		prompt string
	}{
		{"Review uncommitted diff", "Review my uncommitted changes for bugs, edge cases, and test gaps."},
		{"Fix failing tests", "Run the test suite, diagnose any failures, and implement a minimal fix."},
		{"Map architecture", "Summarize this repository's architecture, key packages, and data flow."},
	}
	ui.Row(c.Key("home-starter-chips")).
		FillWidth().
		Padding(16, 0, 0, 0).
		Justify(ui.Center).
		Wrap().
		Gap(8).
		Children(func() {
			for i, item := range prompts {
				pr := item
				chip := ui.ButtonBase(c.Key(fmt.Sprintf("starter-%d", i))).
					Height(28).
					Padding(0, 10).
					Radius(capyRadiusControl).
					Background(ui.Transparent).
					Border(0.5, tk.Border2).
					AlignItems(ui.Center).
					Gap(6).
					Label(pr.label)
				fg := tk.Muted1
				if chip.Hovered() {
					chip.Background(tk.Secondary).Border(0.5, tk.Border3)
					fg = p.Text
				}
				chip.OnClick(func() {
					cs.Draft = pr.prompt
					cs.InputHandle.Focus(c)
				})
				chip.Children(func() {
					theme.Icon(c, "sparkles", 11.5, fg)
					ui.Text(c, pr.label).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
				})
			}
		})
}

func launchNewThread(st *state.AppState, cs *composerState, prompt string) {
	if st == nil {
		return
	}
	wtMode := cs.RunOn
	wtPath := strings.TrimSpace(cs.WorktreePath)
	baseBranch := cs.Branch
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
	title := prompt
	if len(title) > 56 {
		title = title[:56] + "…"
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
		PermissionMode: cs.PermissionMode,
		WorktreeMode:   wtMode,
		WorktreePath:   wtPath,
		BaseBranch:     baseBranch,
		InitialPrompt:  prompt,
		AttachmentIDs:  attIDs,
	}

	var (
		created      protocol.Thread
		refreshedWTs []protocol.Worktree
		refreshed    bool
	)
	runBackend(st, func(ctx context.Context) error {
		th, err := st.Backend.CreateThread(ctx, params)
		if err != nil {
			return err
		}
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
			st.PushToast(state.ToastError, "Could not create thread", err.Error())
			return
		}
		if created.ID == "" {
			st.PushToast(state.ToastError, "Could not create thread", "daemon returned an empty thread ID")
			return
		}
		cs.Draft = ""
		cs.Attachments = nil
		now := time.Now()
		st.UpsertThread(created)
		if refreshed {
			st.Worktrees = refreshedWTs
		}
		if len(st.ActiveMessages[created.ID]) == 0 && prompt != "" {
			st.ActiveMessages[created.ID] = []protocol.Message{
				{
					ID:            fmt.Sprintf("msg-init-%d", now.UnixNano()),
					ThreadID:      created.ID,
					Role:          protocol.RoleUser,
					Status:        "complete",
					Text:          prompt,
					ActiveVersion: 1,
					VersionCount:  1,
					CreatedAt:     now,
					UpdatedAt:     now,
				},
			}
		}
		st.OpenOrFocusThread(created.ID)
	})
}
