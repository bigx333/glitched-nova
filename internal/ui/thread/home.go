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

// HomeView renders Glitched Nova's centered hero New Thread (/new) screen with:
//   - Top ambient accent glow wash
//   - Quiet centered sentence-case greeting ("What should we build?")
//   - Spacious floating Radius(20) frosted hero composer (MinHeight 156)
//   - Subtle Project / Host / Worktree / Branch env-row directly below the card
//   - Compact inline Add project panel toggled from the Project picker
func HomeView(c *ui.Context, st *state.AppState) ui.Element {
	if st == nil {
		st = state.NewAppState(nil)
	}
	p := threadPalette(c, st)

	canvasBg := p.Canvas
	if st.HasCanvasBackground() {
		canvasBg = ui.Color{}
	}

	root := ui.Box(c.Key("nova-home-root")).
		Grow(1).
		Fill().
		Background(canvasBg).
		Clip()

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
		// Glitched ambient accent wash pinned to the top edge of the canvas.
		theme.AmbientGlow(c, p.Accent)

		_, winH := c.Size()
		heroMinH := max(winH-86, 0)

		ui.Scroll(c.Key("nova-home-scroll")).
			Fill().
			Children(func() {
				// Centered airy hero column lifted slightly above vertical center.
				centerCol := ui.Column(c.Key("nova-home-center")).
					FillWidth().
					AlignItems(ui.Center).
					Justify(ui.Center).
					Padding(32, 24, 96, 24)
				if heroMinH > 0 {
					centerCol.MinHeight(heroMinH)
				} else {
					centerCol.MinHeightPercent(100)
				}
				centerCol.Children(func() {
						ui.Column(c.Key("nova-home-hero")).
							FillWidth().
							MaxWidth(712).
							Gap(0).
							Children(func() {
								// Quiet, centered sentence-case greeting with zero decorative eyebrow or chips.
								ui.Column(c.Key("nova-home-greeting")).
									FillWidth().
									AlignItems(ui.Center).
									Padding(0, 0, 24, 0).
									Children(func() {
										ui.Text(c, "What should we build?").
											FontSize(24).
											FontWeight(500).
											LetterSpacing(-0.4).
											TextColor(p.Text).
											SingleLine()
									})

								// Spacious floating Radius(20) Glitched hero composer card.
								renderComposer(c, st, cs, composerOptions{
									KeyPrefix:         "home",
									IsHome:            true,
									KeepDraftOnSubmit: false,
									SubmitLabel:       "Start",
									Placeholder:       "Ask anything, / for commands, @ for context",
									OnSubmit: func(prompt string) {
										launchNewThread(st, cs, prompt)
									},
								})

								// Subtle env-row directly below the floating card: Project, Host, Worktree, Branch.
								renderHomeControlBar(c, st, cs, "home")

								// Unified inline Add project panel (local Mac or remote host).
								if cs.ShowAddProjectStrip {
									renderHomeAddProjectStrip(c, st, cs, "home")
								}
							})
					})
			})
	})

	return root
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
	createProjectOnHost(st, cs, "", name, rootPath)
}

func createCloudProject(st *state.AppState, cs *composerState, name, repoURL string) {
	trimmedURL := strings.TrimSpace(repoURL)
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		trimmedName = deriveRemoteRepoName(trimmedURL, "")
	}
	params := protocol.ProjectCreateParams{
		Name:    trimmedName,
		RepoURL: trimmedURL,
	}
	cs.RemoteProjectBusy = true
	cs.RemoteProjectError = ""
	var created protocol.Project
	runBackend(st, func(ctx context.Context) error {
		proj, err := st.Backend.CreateProject(ctx, params)
		if err != nil {
			return err
		}
		created = proj
		return nil
	}, func(err error) {
		cs.RemoteProjectBusy = false
		if err != nil {
			if !errors.Is(err, state.ErrBackendUnavailable) {
				cs.RemoteProjectError = err.Error()
				st.PushToast(state.ToastError, "Failed to add project", err.Error())
				return
			}
			now := time.Now()
			created = protocol.Project{
				ID:            fmt.Sprintf("proj-%d", now.UnixNano()),
				Name:          trimmedName,
				RepoIdentity:  trimmedURL,
				DefaultBranch: "main",
				CreatedAt:     now,
				UpdatedAt:     now,
			}
		}
		if created.ID == "" {
			cs.RemoteProjectError = "daemon returned an empty project ID"
			st.PushToast(state.ToastError, "Failed to add project", "daemon returned an empty project ID")
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = trimmedURL
		}
		upsertProjectInState(st, created)
		cs.ProjectID = created.ID
		cs.Branch = created.DefaultBranch
		if cs.Branch == "" {
			cs.Branch = "main"
		}
		cs.RunOn = "checkout"
		cs.WorktreePath = ""
		cs.ShowCustomWorktreeInput = false
		cs.CloudProjectURL = ""
		cs.CloudProjectName = ""
		cs.RemoteProjectError = ""
		cs.ShowAddProjectStrip = false
		cs.SkipProjectSetup = false
		st.PushToast(state.ToastSuccess, "Project added", created.Name)
	})
}

func createProjectOnHost(st *state.AppState, cs *composerState, hostID, name, rootPath string) {
	params := protocol.ProjectCreateParams{
		HostID:   strings.TrimSpace(hostID),
		Name:     name,
		RootPath: rootPath,
	}
	cs.RemoteProjectBusy = true
	cs.RemoteProjectError = ""
	var created protocol.Project
	runBackend(st, func(ctx context.Context) error {
		proj, err := st.Backend.CreateProject(ctx, params)
		if err != nil {
			return err
		}
		created = proj
		return nil
	}, func(err error) {
		cs.RemoteProjectBusy = false
		if err != nil {
			if !errors.Is(err, state.ErrBackendUnavailable) {
				cs.RemoteProjectError = err.Error()
				st.PushToast(state.ToastError, "Failed to add project", err.Error())
				return
			}
			now := time.Now()
			created = protocol.Project{
				ID:            fmt.Sprintf("proj-%d", now.UnixNano()),
				HostID:        params.HostID,
				Name:          name,
				RootPath:      rootPath,
				DefaultBranch: "main",
				CreatedAt:     now,
				UpdatedAt:     now,
			}
		}
		if created.ID == "" {
			cs.RemoteProjectError = "daemon returned an empty project ID"
			st.PushToast(state.ToastError, "Failed to add project", "daemon returned an empty project ID")
			return
		}
		if created.HostID == "" && params.HostID != "" {
			created.HostID = params.HostID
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
		cs.RemoteProjectName = ""
		cs.RemoteProjectPath = ""
		cs.RemoteCloneURL = ""
		cs.RemoteCloneTargetDir = ""
		cs.RemoteProjectError = ""
		cs.ShowAddProjectStrip = false
		cs.SkipProjectSetup = false
		st.PushToast(state.ToastSuccess, "Project added", created.Name)
	})
}

func deriveRemoteRepoName(repoURL, clonedPath string) string {
	trimmedPath := strings.TrimRight(strings.TrimSpace(clonedPath), "/")
	if trimmedPath != "" {
		if base := filepath.Base(trimmedPath); base != "" && base != "." && base != "/" {
			return base
		}
	}
	u := strings.TrimSpace(repoURL)
	u = strings.TrimSuffix(u, ".git")
	u = strings.TrimRight(u, "/")
	if idx := strings.LastIndexAny(u, "/:"); idx >= 0 && idx+1 < len(u) {
		return u[idx+1:]
	}
	if u != "" {
		return u
	}
	return "project"
}

func cloneAndCreateProjectOnHost(st *state.AppState, cs *composerState, hostID, repoURL, targetDir string) {
	targetHostID := strings.TrimSpace(hostID)
	cs.RemoteProjectBusy = true
	cs.RemoteProjectError = ""
	var (
		cloneRes protocol.ProjectCloneResult
		created  protocol.Project
	)
	runBackend(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    targetHostID,
			RemoteURL: repoURL,
			TargetDir: targetDir,
		}, &cloneRes); err != nil {
			return err
		}
		clonedPath := strings.TrimSpace(cloneRes.Path)
		if clonedPath == "" {
			return fmt.Errorf("daemon returned empty cloned repository path")
		}
		projName := deriveRemoteRepoName(repoURL, clonedPath)
		proj, err := st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:        targetHostID,
			Name:          projName,
			RootPath:      clonedPath,
			DefaultBranch: cloneRes.Checkout.Branch,
		})
		if err != nil {
			return err
		}
		created = proj
		return nil
	}, func(err error) {
		cs.RemoteProjectBusy = false
		if err != nil {
			cs.RemoteProjectError = err.Error()
			st.PushToast(state.ToastError, "Clone failed", err.Error())
			return
		}
		if created.ID == "" {
			cs.RemoteProjectError = "daemon returned an empty project ID"
			st.PushToast(state.ToastError, "Clone failed", "daemon returned an empty project ID")
			return
		}
		if created.HostID == "" && targetHostID != "" {
			created.HostID = targetHostID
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
		cs.RemoteCloneURL = ""
		cs.RemoteCloneTargetDir = ""
		cs.RemoteProjectError = ""
		cs.ShowAddProjectStrip = false
		cs.SkipProjectSetup = false
		st.PushToast(state.ToastSuccess, "Repository cloned", created.Name)
	})
}

func renderHomeAddProjectStrip(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix string) {
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "home"
	}
	if st.IsCloudProviderHost(cs.HostID) {
		renderHomeCloudProjectStrip(c, st, cs, keyPrefix)
		return
	}
	if st.IsLocalMacHost(cs.HostID) {
		renderHomeLocalAddProjectStrip(c, st, cs, keyPrefix)
		return
	}
	renderHomeRemoteProjectStrip(c, st, cs, keyPrefix)
}

func renderHomeCloudProjectStrip(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix string) {
	p := threadPalette(c, st)
	tk := novaStyle(p)

	card := applyCardChrome(
		ui.Column(c.Key(keyPrefix+"-cloud-project-strip")).
			FillWidth().
			Padding(12, 14).
			Margin(8, 0, 0, 0).
			Gap(8),
		tk,
	)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				theme.Icon(c, "cloud", 13, p.Accent)
				ui.Text(c, "Add project for Cloud").FontSize(12.5).FontWeight(500).TextColor(p.Text)
			})
			theme.IconButton(c.Key(keyPrefix+"-cloud-proj-close"), "xmark", "Close add project", false).
				OnClick(func() {
					cs.ShowAddProjectStrip = false
					cs.RemoteProjectError = ""
				})
		})

		ui.Row(c.Key(keyPrefix+"-cloud-proj-row")).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
			ui.TextInput(c.Key(keyPrefix+"-cloud-proj-url"), &cs.CloudProjectURL).
				Grow(1).
				MinWidth(180).
				Height(30).
				Padding(0, 10).
				Radius(novaRadiusControl).
				Placeholder("https://github.com/org/repo.git").
				Label("Git repository URL").
				FontSize(12)
			ui.TextInput(c.Key(keyPrefix+"-cloud-proj-name"), &cs.CloudProjectName).
				Width(150).
				Height(30).
				Padding(0, 10).
				Radius(novaRadiusControl).
				Placeholder("Name (optional)").
				Label("Project name").
				FontSize(12)
			addLbl := "Add project"
			if cs.RemoteProjectBusy {
				addLbl = "Adding…"
			}
			addBtn := ui.PrimaryButton(c.Key(keyPrefix+"-cloud-proj-submit"), addLbl).
				Height(28).
				Padding(0, 12).
				Radius(novaRadiusControl).
				FontSize(12).
				Label("Add project")
			if cs.RemoteProjectBusy {
				addBtn.Disabled(true)
			}
			addBtn.OnClick(func() {
				if cs.RemoteProjectBusy {
					return
				}
				repoURL := strings.TrimSpace(cs.CloudProjectURL)
				if repoURL == "" {
					cs.RemoteProjectError = "Enter a Git repository URL (e.g. https://github.com/org/repo.git)."
					return
				}
				name := strings.TrimSpace(cs.CloudProjectName)
				if name == "" {
					name = deriveRemoteRepoName(repoURL, "")
				}
				createCloudProject(st, cs, name, repoURL)
			})
		})

		if cs.RemoteProjectError != "" {
			ui.Text(c, cs.RemoteProjectError).FontSize(11.5).TextColor(p.Danger)
		}
	})
}

func renderHomeLocalAddProjectStrip(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix string) {
	p := threadPalette(c, st)
	tk := novaStyle(p)

	card := applyCardChrome(
		ui.Column(c.Key(keyPrefix+"-local-project-strip")).
			FillWidth().
			Padding(12, 14).
			Margin(8, 0, 0, 0).
			Gap(8),
		tk,
	)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				theme.Icon(c, "folder", 13, p.Accent)
				ui.Text(c, "Add local project").FontSize(12.5).FontWeight(500).TextColor(p.Text)
			})
			theme.IconButton(c.Key(keyPrefix+"-local-proj-close"), "xmark", "Close add project", false).
				OnClick(func() {
					cs.ShowAddProjectStrip = false
					cs.RemoteProjectError = ""
				})
		})

		ui.Row(c.Key(keyPrefix+"-local-proj-row")).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
			ui.TextInput(c.Key(keyPrefix+"-local-proj-name"), &cs.NewProjectName).
				Width(150).
				Height(30).
				Padding(0, 10).
				Radius(novaRadiusControl).
				Placeholder("Project name (optional)").
				Label("Project name").
				FontSize(12)
			ui.TextInput(c.Key(keyPrefix+"-local-proj-path"), &cs.NewProjectPath).
				Grow(1).
				MinWidth(140).
				Height(30).
				Padding(0, 10).
				Radius(novaRadiusControl).
				Placeholder("/Users/dev/my-repo").
				Label("Repository path").
				FontSize(12)
			if OnAddProjectFolder != nil {
				browseBtn := ui.Button(c.Key(keyPrefix+"-local-proj-browse"), "Browse…").
					Height(28).
					Padding(0, 10).
					Radius(novaRadiusControl).
					FontSize(12)
				if cs.RemoteProjectBusy {
					browseBtn.Disabled(true)
				}
				browseBtn.OnClick(func() {
					if cs.RemoteProjectBusy {
						return
					}
					OnAddProjectFolder(func(picked string) {
						picked = strings.TrimSpace(picked)
						if picked == "" {
							return
						}
						name := strings.TrimSpace(cs.NewProjectName)
						if name == "" {
							addProjectFromFolder(st, cs, picked)
							return
						}
						createLocalProject(st, cs, name, picked)
					})
				})
			}
			addLbl := "Add project"
			if cs.RemoteProjectBusy {
				addLbl = "Adding…"
			}
			addBtn := ui.PrimaryButton(c.Key(keyPrefix+"-local-proj-submit"), addLbl).
				Height(28).
				Padding(0, 12).
				Radius(novaRadiusControl).
				FontSize(12).
				Label("Add project")
			if cs.RemoteProjectBusy {
				addBtn.Disabled(true)
			}
			addBtn.OnClick(func() {
				if cs.RemoteProjectBusy {
					return
				}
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
					cs.RemoteProjectError = "Enter a local repository path (e.g. /Users/dev/my-repo)."
					return
				}
				if name == "" {
					name = filepath.Base(rootPath)
					if name == "" || name == "." || name == "/" {
						name = rootPath
					}
				}
				createLocalProject(st, cs, name, rootPath)
			})
		})

		if cs.RemoteProjectError != "" {
			ui.Text(c, cs.RemoteProjectError).FontSize(11.5).TextColor(p.Danger)
		}
	})
}

func renderHomeRemoteProjectStrip(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix string) {
	p := threadPalette(c, st)
	tk := novaStyle(p)
	hostLabel := st.HostDisplayName(cs.HostID)

	card := applyCardChrome(
		ui.Column(c.Key(keyPrefix+"-remote-project-strip")).
			FillWidth().
			Padding(12, 14).
			Margin(8, 0, 0, 0).
			Gap(8),
		tk,
	)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Wrap().Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				theme.Icon(c, "folder", 13, p.Accent)
				ui.Text(c, "Add project on "+hostLabel).FontSize(12.5).FontWeight(500).TextColor(p.Text)
			})
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Segmented(c.Key(keyPrefix+"-remote-proj-mode"), &cs.RemoteProjectMode, "Existing path", "Clone Git repo").Label("Remote project mode")
				theme.IconButton(c.Key(keyPrefix+"-remote-proj-close"), "xmark", "Close add remote project", false).
					OnClick(func() {
						cs.ShowAddProjectStrip = false
						cs.RemoteProjectError = ""
					})
			})
		})

		if cs.RemoteProjectMode == 0 {
			ui.Row(c.Key(keyPrefix+"-remote-path-row")).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
				ui.TextInput(c.Key(keyPrefix+"-remote-proj-name"), &cs.RemoteProjectName).
					Width(145).
					Height(30).
					Padding(0, 10).
					Radius(novaRadiusControl).
					Placeholder("Name (optional)").
					Label("Remote project name").
					FontSize(12)
				ui.TextInput(c.Key(keyPrefix+"-remote-proj-path"), &cs.RemoteProjectPath).
					Grow(1).
					MinWidth(140).
					Height(30).
					Padding(0, 10).
					Radius(novaRadiusControl).
					Placeholder("/srv/repos/myapp").
					Label("Remote project path").
					FontSize(12)
				addLbl := "Add Project"
				if cs.RemoteProjectBusy {
					addLbl = "Adding…"
				}
				addBtn := ui.PrimaryButton(c.Key(keyPrefix+"-remote-proj-submit"), addLbl).
					Height(28).
					Padding(0, 10).
					Radius(novaRadiusControl).
					FontSize(12).
					Label("Add remote project")
				if cs.RemoteProjectBusy {
					addBtn.Disabled(true)
				}
				addBtn.OnClick(func() {
					if cs.RemoteProjectBusy {
						return
					}
					rootPath := strings.TrimSpace(cs.RemoteProjectPath)
					if rootPath == "" {
						cs.RemoteProjectError = "Enter an existing path on " + hostLabel + " (e.g. /srv/repos/myapp)."
						return
					}
					name := strings.TrimSpace(cs.RemoteProjectName)
					if name == "" {
						name = deriveRemoteRepoName("", rootPath)
					}
					createProjectOnHost(st, cs, cs.HostID, name, rootPath)
				})
			})
		} else {
			ui.Row(c.Key(keyPrefix+"-remote-clone-row")).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
				ui.TextInput(c.Key(keyPrefix+"-remote-clone-url"), &cs.RemoteCloneURL).
					Grow(1).
					MinWidth(160).
					Height(30).
					Padding(0, 10).
					Radius(novaRadiusControl).
					Placeholder("https://github.com/org/repo.git").
					Label("Git repository URL").
					FontSize(12)
				ui.TextInput(c.Key(keyPrefix+"-remote-clone-target"), &cs.RemoteCloneTargetDir).
					Width(175).
					Height(30).
					Padding(0, 10).
					Radius(novaRadiusControl).
					Placeholder("Target dir (optional)").
					Label("Clone target directory").
					FontSize(12)
				cloneLbl := "Clone & Add"
				if cs.RemoteProjectBusy {
					cloneLbl = "Cloning…"
				}
				cloneBtn := ui.PrimaryButton(c.Key(keyPrefix+"-remote-clone-submit"), cloneLbl).
					Height(28).
					Padding(0, 10).
					Radius(novaRadiusControl).
					FontSize(12).
					Label("Clone remote project")
				if cs.RemoteProjectBusy {
					cloneBtn.Disabled(true)
				}
				cloneBtn.OnClick(func() {
					if cs.RemoteProjectBusy {
						return
					}
					repoURL := strings.TrimSpace(cs.RemoteCloneURL)
					if repoURL == "" {
						cs.RemoteProjectError = "Enter a Git repository URL to clone onto " + hostLabel + "."
						return
					}
					cloneAndCreateProjectOnHost(st, cs, cs.HostID, repoURL, strings.TrimSpace(cs.RemoteCloneTargetDir))
				})
			})
		}

		if cs.RemoteProjectError != "" {
			ui.Text(c, cs.RemoteProjectError).FontSize(11.5).TextColor(p.Danger)
		}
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
	cs.HostID = st.NormalizeLaunchHostID(hostID)
	cs.WorktreePath = ""
	cs.ShowCustomWorktreeInput = false
	cs.RemoteProjectError = ""
	if st != nil && st.IsCloudProviderHost(cs.HostID) {
		cs.ShowAddProjectStrip = false
	}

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

func renderHomeControlBar(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix string) {
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "home"
	}
	p := threadPalette(c, st)
	tk := novaStyle(p)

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
		if strings.TrimSpace(activeProject.RootPath) != "" {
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
	showHostSelector := len(st.Hosts) > 1 || st.HasConfiguredSandboxProvider() || st.IsRemoteHost(cs.HostID) || st.IsRemoteHub()

	bar := ui.Row(c.Key(keyPrefix+"-control-bar")).
		FillWidth().
		MinHeight(28).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Wrap().
		Gap(8)
	if keyPrefix == "home" {
		bar.Padding(8, 6, 0, 6)
	}
	bar.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
				// 0. Host selector pill (shown when multiple hosts, remote hub, or configured sandbox providers exist)
				if showHostSelector {
					hostLabel := st.HostDisplayName(cs.HostID)
					hostIcon := "laptopcomputer"
					if st.IsCloudProviderHost(cs.HostID) {
						hostIcon = "cloud"
					} else if h, ok := st.HostByID(cs.HostID); ok && h.Kind == protocol.HostKindSandbox {
						hostIcon = "cloud"
					} else if st.IsRemoteHub() && !st.IsRemoteHost(cs.HostID) {
						hostIcon = "server.rack"
					}
					hostBtn := controlChipButton(c.Key(keyPrefix+"-host-select"), hostIcon, hostLabel, "Host: "+hostLabel)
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
						if len(configured) == 1 {
							sp := configured[0]
							cloudID := state.CloudProviderHostID(sp.ID)
							if m.Item("Cloud").Subtitle("New " + state.SandboxProviderShortName(sp.ID) + " sandbox").Radio(cs.HostID == cloudID).Chosen() {
								selectHomeHost(st, cs, cloudID)
							}
						} else if len(configured) > 1 {
							m.Separator()
							m.Item("Cloud").Disabled(true)
							for _, sp := range configured {
								cloudID := state.CloudProviderHostID(sp.ID)
								if m.Item(state.SandboxProviderShortName(sp.ID)).Subtitle("New cloud sandbox").Radio(cs.HostID == cloudID).Chosen() {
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
						At:   ui.AnchorBottomStart,
						Self: ui.AnchorTopStart,
					})
				}

				// 1. ProjectSelect (bare Nova selector, scoped to selected HostID)
				projBtn := controlChipButton(c.Key(keyPrefix+"-project-select"), "folder", projLabel, "Project: "+projLabel)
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
						projSub := strings.TrimSpace(proj.RootPath)
						if projSub == "" {
							projSub = strings.TrimSpace(proj.RepoIdentity)
						}
						if m.Item(proj.Name).Subtitle(projSub).Radio(cs.ProjectID == proj.ID).Chosen() {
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
					addProjLabel := "+ Add project…"
					if !st.IsLocalMacHost(cs.HostID) && !st.IsCloudProviderHost(cs.HostID) {
						addProjLabel = "+ Add project on " + st.HostDisplayName(cs.HostID) + "…"
					}
					if m.Item(addProjLabel).Chosen() {
						cs.ShowAddProjectStrip = !cs.ShowAddProjectStrip
						cs.RemoteProjectError = ""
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
				} else if st.IsCloudProviderHost(cs.HostID) {
					ui.Text(c, "Cloud sandbox").
						FontSize(12).
						TextColor(tk.Muted2).
						SingleLine()
				} else {
					// 2. RunOnSelect (Local Worktree vs Current Checkout vs Existing Worktree)
					runOnBtn := controlChipButton(c.Key(keyPrefix+"-runon-select"), "rectangle.split.2x1", runOnLabel, "Run on: "+runOnLabel)
					runOnBtn.PopoverMenuButton(func(m *ui.Menu) {
						modes := []struct {
							id   string
							name string
							sub  string
						}{
							{"worktree", "Local Worktree", "Isolated git worktree on a new branch"},
							{"checkout", "Current Checkout", "Edit directly in the project's active working tree"},
							{"existing_worktree", "Existing Worktree", "Attach to an existing Nova worktree on disk"},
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
				branchBtn := controlChipButton(c.Key(keyPrefix+"-branch-select"), "arrow.triangle.pull", branchLabel, "Base branch: "+branchLabel)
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

	if hasProject && !st.IsCloudProviderHost(cs.HostID) && cs.RunOn == "existing_worktree" {
		renderExistingWorktreePicker(c, st, cs, keyPrefix)
	}
}

func renderExistingWorktreePicker(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix string) {
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "home"
	}
	p := theme.Current(c)
	tk := novaStyle(p)
	worktrees := st.WorktreesForProject(cs.ProjectID)

	var selectedWT *protocol.Worktree
	for i := range worktrees {
		if worktrees[i].Path == cs.WorktreePath {
			selectedWT = &worktrees[i]
			break
		}
	}

	ui.Column(c.Key(keyPrefix+"-existing-wt-row")).
		FillWidth().
		Padding(6, 10).
		Margin(8, 0, 0, 0).
		Radius(novaRadiusCard).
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
						if OnAddProjectFolder != nil && st.IsLocalMacHost(cs.HostID) {
							browseBtn := ui.Button(c.Key(keyPrefix+"-wt-browse-empty"), "Browse…").
								Height(24).
								Padding(0, 8).
								Radius(novaRadiusControl).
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
						customBtn := ui.Button(c.Key(keyPrefix+"-wt-custom-toggle"), "Custom path").
							Height(24).
							Padding(0, 8).
							Radius(novaRadiusControl).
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
						wtBtn := controlChipButton(c.Key(keyPrefix+"-existing-wt-select"), "arrow.triangle.branch", pickerLabel, "Existing worktree: "+pickerLabel)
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
							if OnAddProjectFolder != nil && st.IsLocalMacHost(cs.HostID) {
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
				ui.Row(c.Key(keyPrefix+"-wt-custom-row")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "Path:").FontSize(11.5).TextColor(tk.Muted2).SingleLine()
					ui.TextInput(c.Key(keyPrefix+"-wt-path-input"), &cs.WorktreePath).
						Grow(1).
						Height(28).
						Padding(0, 10).
						Placeholder("/path/to/existing/worktree").
						FontSize(12)
				})
			}
		})
}

func controlChipButton(c *ui.Context, iconName, text, label string) ui.Element {
	p := theme.Current(c)
	btn := ui.ButtonBase(c).
		Height(26).
		Padding(0, 7).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Gap(5).
		Cursor(ui.CursorPointer).
		Transition(theme.HoverFade).
		Label(label)
	fg := p.TextMuted
	if btn.Hovered() {
		btn.Background(p.SurfaceHover)
		fg = p.Text
	} else {
		btn.Background(ui.Transparent)
	}
	btn.Children(func() {
		theme.Icon(c, iconName, 12.5, fg)
		ui.Text(c, text).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
		theme.Icon(c, "chevron.down", 9.5, p.TextFaint)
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
	// TODO(land): pass LaunchID: pendingID on params (protocol.ThreadCreateParams)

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
