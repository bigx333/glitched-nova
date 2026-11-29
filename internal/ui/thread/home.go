package thread

import (
	"context"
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

	root := ui.Scroll(c.Key("capy-home-scroll")).
		Grow(1).
		Fill().
		Background(p.Panel)

	cs := ui.Local(root, composerStateKey{}, func() composerState {
		return composerState{}
	})
	resolveComposerDefaults(cs, st, "")

	// Consume RouteNew.Query / CommandPalette.ComposeDraft when navigated here
	// from Cmd+K quick-compose or Issues "Start thread".
	if hydrated := consumeHomeComposeDraft(st); hydrated != "" {
		cs.Draft = hydrated
		cs.InputHandle.Focus(c)
	}

	// Keep selected project synced if projects arrive later.
	if cs.ProjectID == "" && len(st.Projects) > 0 && !cs.SkipProjectSetup {
		cs.ProjectID = st.Projects[0].ID
		if st.Projects[0].DefaultBranch != "" {
			cs.Branch = st.Projects[0].DefaultBranch
		}
	}

	root.Children(func() {
		// Centered hero column with Capy's 712px max width and subtle bottom breathing room.
		ui.Column(c.Key("capy-home-center")).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.Center).
			Padding(44, 24, 72, 24).
			Children(func() {
				ui.Column(c.Key("capy-home-hero")).
					FillWidth().
					MaxWidth(712).
					Gap(16).
					Children(func() {
						// Hero greeting header
						ui.Column(c.Key("home-hero-hdr")).
							FillWidth().
							AlignItems(ui.Center).
							Gap(8).
							Padding(0, 0, 6, 0).
							Children(func() {
								ui.Row(c).
									Size(40, 40).
									Center().
									Radius(12).
									Background(p.AccentSoft).
									Border(1, p.Accent.Alpha(0.24)).
									Children(func() {
										theme.IconFilled(c, "sparkles", 18, p.Accent)
									})
								ui.Text(c, "Start a new thread").
									FontSize(22).
									Bold().
									TextColor(p.Text)
								ui.Text(c, "Run local Claude Code or Codex agents in isolated git worktrees or your current checkout.").
									FontSize(13).
									TextColor(p.TextMuted)
							})

						// Empty-state welcome project picker when no projects are configured yet
						if len(st.Projects) == 0 && !cs.SkipProjectSetup {
							renderHomeWelcomeCard(c, st, cs)
						}

						// Above-composer control bar: ProjectSelect, RunOnSelect, BranchSelect
						renderHomeControlBar(c, st, cs)

						// Full rich hero composer
						renderComposer(c, st, cs, composerOptions{
							KeyPrefix:   "home",
							IsHome:      true,
							SubmitLabel: "Start",
							Placeholder: "Describe what to build, debug, or review... (@ mention, / commands)",
							OnSubmit: func(prompt string) {
								launchNewThread(st, cs, prompt)
							},
						})

						// Subtle starter prompt suggestions
						renderHomeStarterChips(c, cs)
					})
			})
	})

	return root
}

func renderHomeWelcomeCard(c *ui.Context, st *state.AppState, cs *composerState) {
	p := theme.Current(c)

	ui.Column(c.Key("home-welcome-card")).
		FillWidth().
		Padding(16).
		Gap(10).
		Radius(theme.PanelRadius + 2).
		Background(p.Surface).
		Border(1, p.Border).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					theme.Icon(c, "folder", 15, p.Accent)
					ui.Text(c, "Link your first local repository").
						FontSize(14).
						Bold().
						TextColor(p.Text)
				})
				theme.Badge(c, "Local-first", p.Accent, p.AccentSoft)
			})
			ui.Text(c, "Add a local Git repository so Capy can spin up clean worktrees, track turn-by-turn diffs, and run setup hooks.").
				FontSize(12.5).
				TextColor(p.TextMuted)

			ui.Row(c.Key("welcome-inputs")).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("welcome-proj-name"), &cs.NewProjectName).
					Width(180).
					Placeholder("Project name (e.g. capy)").
					FontSize(12.5)
				ui.TextInput(c.Key("welcome-proj-path"), &cs.NewProjectPath).
					Grow(1).
					Placeholder("Repository path (e.g. /Users/dev/capy)").
					FontSize(12.5)
			})

			ui.Row(c.Key("welcome-actions")).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				scratchBtn := ui.Button(c.Key("welcome-skip"), "Use scratch workspace").
					Height(28).
					FontSize(12)
				scratchBtn.OnClick(func() {
					cs.SkipProjectSetup = true
					cs.ProjectID = ""
					cs.RunOn = "scratch"
				})

				addBtn := ui.PrimaryButton(c.Key("welcome-add-proj"), "Add Project").
					Height(28).
					Padding(0, 14).
					FontSize(12.5)
				addBtn.OnClick(func() {
					rootPath := strings.TrimSpace(cs.NewProjectPath)
					name := strings.TrimSpace(cs.NewProjectName)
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

func createLocalProject(st *state.AppState, cs *composerState, name, rootPath string) {
	params := protocol.ProjectCreateParams{
		Name:          name,
		RootPath:      rootPath,
		DefaultBranch: "main",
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
		if err != nil || created.ID == "" {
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
		if !slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == created.ID }) {
			st.Projects = append(st.Projects, created)
		}
		cs.ProjectID = created.ID
		cs.Branch = created.DefaultBranch
		if cs.Branch == "" {
			cs.Branch = "main"
		}
		cs.RunOn = "worktree"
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

func renderHomeControlBar(c *ui.Context, st *state.AppState, cs *composerState) {
	p := theme.Current(c)

	var activeProject *protocol.Project
	for i := range st.Projects {
		if st.Projects[i].ID == cs.ProjectID {
			activeProject = &st.Projects[i]
			break
		}
	}

	projLabel := "No project (Scratch)"
	if activeProject != nil {
		projLabel = activeProject.Name
	}

	root := composerWorkspaceRoot(st, cs, "")
	fetchedBranches, hasFetchedBranches := ensureBranchesLoaded(st, cs, root, "")

	runOnLabel := runOnDisplayLabel(cs.RunOn)
	branchLabel := cs.Branch
	if hasFetchedBranches && fetchedBranches.Current != "" {
		// If current branch wasn't explicitly chosen or doesn't exist in repo branches,
		// prefer the repository's live current branch.
		if branchLabel == "" || (len(fetchedBranches.Branches) > 0 && !slices.Contains(fetchedBranches.Branches, branchLabel) && branchLabel != fetchedBranches.Current) {
			branchLabel = fetchedBranches.Current
			cs.Branch = fetchedBranches.Current
		}
	}
	if branchLabel == "" {
		if activeProject != nil && activeProject.DefaultBranch != "" {
			branchLabel = activeProject.DefaultBranch
		} else {
			branchLabel = "main"
		}
	}

	ui.Row(c.Key("home-control-bar")).
		FillWidth().
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Wrap().
		Gap(8).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
				// 1. ProjectSelect
				projBtn := controlChipButton(c.Key("home-project-select"), "folder", projLabel, "Project: "+projLabel)
				projBtn.PopoverMenuButton(func(m *ui.Menu) {
					if m.Item("No project (Scratch)").Radio(cs.ProjectID == "").Chosen() {
						cs.ProjectID = ""
						cs.RunOn = "scratch"
					}
					if len(st.Projects) > 0 {
						m.Separator()
					}
					for _, pr := range st.Projects {
						proj := pr
						if m.Item(proj.Name).Subtitle(proj.RootPath).Radio(cs.ProjectID == proj.ID).Chosen() {
							cs.ProjectID = proj.ID
							cs.Branch = proj.DefaultBranch
							if cs.RunOn == "scratch" || cs.RunOn == "" {
								cs.RunOn = "worktree"
							}
						}
					}
				}, ui.PopoverMenuButtonOptions{
					At:   ui.AnchorBottomStart,
					Self: ui.AnchorTopStart,
				})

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
						}
					}
				}, ui.PopoverMenuButtonOptions{
					At:   ui.AnchorBottomStart,
					Self: ui.AnchorTopStart,
				})

				// 3. BranchSelect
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
					At:   ui.AnchorBottomStart,
					Self: ui.AnchorTopStart,
				})
			})

			// Right hint badge showing selected path or existing worktree input
			if activeProject != nil {
				ui.Text(c, filepath.Base(activeProject.RootPath)).
					Font("monospace").
					FontSize(11).
					TextColor(p.TextFaint).
					SingleLine()
			}
		})

	if cs.RunOn == "existing_worktree" {
		ui.Row(c.Key("home-existing-wt-row")).
			FillWidth().
			Padding(6, 10).
			Radius(theme.ControlRadius).
			Background(p.Surface).
			Border(1, p.BorderSubtle).
			AlignItems(ui.Center).
			Gap(8).
			Children(func() {
				theme.Icon(c, "folder", 12, p.TextMuted)
				ui.Text(c, "Worktree path:").FontSize(12).TextColor(p.TextMuted).SingleLine()
				ui.TextInput(c.Key("home-wt-path-input"), &cs.WorktreePath).
					Grow(1).
					Placeholder("/path/to/existing/worktree").
					FontSize(12)
			})
	}
}

func controlChipButton(c *ui.Context, iconName, text, label string) ui.Element {
	p := theme.Current(c)
	btn := ui.ButtonBase(c).
		Height(28).
		Padding(0, 9).
		Radius(theme.ControlRadius).
		Background(p.Surface).
		Border(1, p.Border).
		AlignItems(ui.Center).
		Gap(5).
		Label(label)
	if btn.Hovered() {
		btn.Background(p.SurfaceHover)
	}
	btn.Children(func() {
		theme.Icon(c, iconName, 12, p.TextMuted)
		ui.Text(c, text).FontSize(12).TextColor(p.Text).SingleLine()
		theme.Icon(c, "chevron.down", 9.5, p.TextMuted)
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

func renderHomeStarterChips(c *ui.Context, cs *composerState) {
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
		Justify(ui.Center).
		Wrap().
		Gap(6).
		Children(func() {
			for i, item := range prompts {
				pr := item
				chip := ui.ButtonBase(c.Key(fmt.Sprintf("starter-%d", i))).
					Height(26).
					Padding(0, 10).
					Radius(theme.PillRadius).
					Background(p.Surface).
					Border(1, p.BorderSubtle).
					AlignItems(ui.Center).
					Gap(5).
					Label(pr.label)
				if chip.Hovered() {
					chip.Background(p.SurfaceHover).Border(1, p.Border)
				}
				chip.OnClick(func() {
					cs.Draft = pr.prompt
					cs.InputHandle.Focus(c)
				})
				chip.Children(func() {
					theme.Icon(c, "sparkles", 10.5, p.TextMuted)
					ui.Text(c, pr.label).FontSize(11.5).TextColor(p.TextSecondary).SingleLine()
				})
			}
		})
}

func launchNewThread(st *state.AppState, cs *composerState, prompt string) {
	if st == nil {
		return
	}
	wtMode := cs.RunOn
	if wtMode == "existing_worktree" {
		wtMode = "worktree"
	}
	if wtMode == "" {
		if cs.ProjectID == "" {
			wtMode = "scratch"
		} else {
			wtMode = "worktree"
		}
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
		WorktreePath:   strings.TrimSpace(cs.WorktreePath),
		BaseBranch:     cs.Branch,
		InitialPrompt:  prompt,
		AttachmentIDs:  attIDs,
	}

	var created protocol.Thread
	runBackend(st, func(ctx context.Context) error {
		th, err := st.Backend.CreateThread(ctx, params)
		if err != nil {
			return err
		}
		created = th
		return nil
	}, func(err error) {
		now := time.Now()
		if err != nil || created.ID == "" {
			created = protocol.Thread{
				ID:             fmt.Sprintf("thread-%d", now.UnixNano()),
				Kind:           protocol.ThreadKindThread,
				ProjectID:      params.ProjectID,
				FolderID:       params.FolderID,
				Tags:           params.Tags,
				Title:          params.Title,
				Status:         protocol.ThreadStatusWorking,
				ProviderID:     params.ProviderID,
				ModelID:        params.ModelID,
				Effort:         params.Effort,
				PermissionMode: params.PermissionMode,
				WorktreeMode:   params.WorktreeMode,
				WorktreePath:   params.WorktreePath,
				Branch:         params.BaseBranch,
				CreatedAt:      now,
				UpdatedAt:      now,
			}
		}
		st.UpsertThread(created)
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
