package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type automationTemplate struct {
	Name        string
	Description string
	CronExpr    string
	Prompt      string
	Icon        string
}

var starterAutomationTemplates = []automationTemplate{
	{
		Name:        "Daily PR Digest",
		Description: "Summarize open pull requests, CI failures, and review bottlenecks every weekday morning.",
		CronExpr:    "0 9 * * 1-5",
		Prompt:      "Review all open pull requests in this project, highlight failing CI checks and review comments awaiting response, and produce a concise morning digest.",
		Icon:        "arrow.triangle.pull",
	},
	{
		Name:        "Test Failure Triage",
		Description: "Run the test suite, bisect flaky or broken tests, and open an actionable issue report.",
		CronExpr:    "0 */6 * * *",
		Prompt:      "Run the repository's test suite, diagnose any failing or flaky tests with root-cause stack traces, and summarize concrete fixes.",
		Icon:        "exclamationmark.triangle",
	},
	{
		Name:        "Dependency Audit",
		Description: "Weekly check for outdated or vulnerable dependencies with upgrade notes.",
		CronExpr:    "0 10 * * 1",
		Prompt:      "Inspect go.mod / package manifests for outdated or vulnerable dependencies and draft safe upgrade recommendations.",
		Icon:        "shield",
	},
}

type automationsPageState struct {
	StatusFilter  int // 0=All, 1=Enabled, 2=Paused
	ProjectFilter string
	Search        string

	// Editor state
	EditingID   string // "" = list view, "new" = creating, else automation ID
	DraftName   string
	DraftDesc   string
	DraftPrompt string
	DraftCron   string
	DraftProjID string
	DraftProvID string
	DraftModel  string
	DraftPerm   protocol.PermissionMode
	DraftEnable bool

	ListScroll   ui.ScrollState
	EditorScroll ui.ScrollState
	SearchHandle ui.Handle

	RunsFetched map[string]bool
	RunsLoading map[string]bool
}

func newAutomationsPageState() automationsPageState {
	return automationsPageState{
		DraftCron:   "0 9 * * 1-5",
		DraftEnable: true,
		RunsFetched: make(map[string]bool),
		RunsLoading: make(map[string]bool),
	}
}

func ensureAutomationMaps(as *automationsPageState) {
	if as.RunsFetched == nil {
		as.RunsFetched = make(map[string]bool)
	}
	if as.RunsLoading == nil {
		as.RunsLoading = make(map[string]bool)
	}
}

func fetchAutomationRuns(st *state.AppState, as *automationsPageState, autoID string, refresh bool) {
	ensureAutomationMaps(as)
	if autoID == "" || autoID == "new" {
		return
	}
	if !refresh && (as.RunsFetched[autoID] || as.RunsLoading[autoID]) {
		return
	}
	as.RunsLoading[autoID] = true
	var res protocol.AutomationRunsResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodAutomationRuns, protocol.AutomationRunsParams{
			AutomationID: autoID,
			Limit:        50,
		}, &res)
	}, func(err error) {
		as.RunsLoading[autoID] = false
		as.RunsFetched[autoID] = true
		if err != nil {
			return
		}
		if st.AutomationRuns == nil {
			st.AutomationRuns = make(map[string][]protocol.AutomationRun)
		}
		st.AutomationRuns[autoID] = res.Runs
	})
}

// RenderAutomations renders Nova's Automations page with status/project
// filters, built-in starter templates, AutomationEditor, and Run History table.
func (p *Pages) RenderAutomations(c *ui.Context, st *state.AppState, route state.Route) ui.Element {
	as := &p.Automations
	ensureAutomationMaps(as)
	// Clear a project filter whose project was removed.
	if as.ProjectFilter != "" && !slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == as.ProjectFilter }) {
		as.ProjectFilter = ""
	}
	if route.Kind == state.RouteAutomationDetail && route.ID != "" && as.EditingID != route.ID {
		for _, a := range st.Automations {
			if a.ID == route.ID {
				loadAutomationDraft(as, a)
				fetchAutomationRuns(st, as, a.ID, false)
				break
			}
		}
	}

	root := pageShell(c, "page-automations")
	root.Children(func() {
		// Top toolbar
		pageToolbar(c, "auto-toolbar", func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Segmented(c.Key("auto-status-flt"), &as.StatusFilter, "All", "Enabled", "Paused").Label("Automation status")
				ui.TextInput(c.Key("auto-search"), &as.Search).
					Bind(&as.SearchHandle).
					Placeholder("Search automations...").
					Width(210).
					Height(30).
					Padding(0, 10)
				renderThreadFilterMenu(c, "auto-proj-flt", "Project", as.ProjectFilter, func(m *ui.Menu) {
					if m.Item("All projects").Radio(as.ProjectFilter == "").Chosen() {
						as.ProjectFilter = ""
					}
					for _, pr := range st.Projects {
						id := pr.ID
						if m.Item(pr.Name).Radio(as.ProjectFilter == id).Chosen() {
							as.ProjectFilter = id
						}
					}
				}, projectNameOrAll(st, as.ProjectFilter))
			})

			primaryActionButton(c, "auto-new-btn", "plus", "New Automation", func() {
				startNewAutomationDraft(as, st, automationTemplate{CronExpr: "0 9 * * 1-5"})
			})
		})

		ui.Row(c.Key("auto-split-body")).Grow(1).FillWidth().Clip().Children(func() {
			tk := novaStyle(theme.Current(c))
			// Left column: Automations list + Starter Templates
			ui.Scroll(c.Key("auto-list-scroll")).
				TrackScroll(&as.ListScroll).
				Grow(1).
				FillHeight().
				Padding(16).
				Gap(14).
				Children(func() {
					renderAutomationsListSection(c, st, as)
					renderStarterTemplatesSection(c, st, as)
				})

			// Right drawer: AutomationEditor + Run History
			if as.EditingID != "" {
				hairlineV(c, tk)
				renderAutomationEditorPanel(c, st, as)
			}
		})
	})

	return root
}

func renderAutomationsListSection(c *ui.Context, st *state.AppState, as *automationsPageState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	filtered := make([]protocol.Automation, 0, len(st.Automations))
	for _, a := range st.Automations {
		if as.StatusFilter == 1 && !a.Enabled {
			continue
		}
		if as.StatusFilter == 2 && a.Enabled {
			continue
		}
		if as.ProjectFilter != "" && a.ProjectID != as.ProjectFilter {
			continue
		}
		if !matchesQuery(as.Search, a.Name, a.Description, a.Prompt, a.CronExpr) {
			continue
		}
		filtered = append(filtered, a)
	}

	sectionGroupBar(c, "auto-sec-hdr", "Automations", len(filtered), pal.Accent, nil)

	if len(filtered) == 0 {
		cardBox(c, "auto-empty-card").Children(func() {
			ui.Text(c, "No automations configured yet.").FontSize(13).FontWeight(500).TextColor(pal.Text)
			ui.Text(c, "Pick a starter template below or create a custom cron workflow.").FontSize(12).TextColor(tk.Muted1)
		})
		return
	}

	for _, auto := range filtered {
		item := auto
		isSel := as.EditingID == item.ID
		card := applyCardChrome(
			ui.Column(c.Key("auto-card-"+item.ID)).
				FillWidth().
				Padding(12, 14).
				Gap(8),
			tk,
		)
		if isSel {
			card.Border(1, pal.Accent.Alpha(0.55))
		}

		card.Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				openBtn := ui.ButtonBase(c.Key("auto-sel-"+item.ID)).Grow(1).AlignItems(ui.Center).Gap(8).Label(item.Name)
				openBtn.OnClick(func() {
					loadAutomationDraft(as, item)
					fetchAutomationRuns(st, as, item.ID, false)
				})
				openBtn.Children(func() {
					ic := tk.Muted2
					if item.Enabled {
						ic = tk.PrimaryInk
					}
					theme.Icon(c, "bolt", 14, ic)
					ui.Column(c).Grow(1).Gap(2).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Text(c, item.Name).FontSize(13.5).FontWeight(500).TextColor(pal.Text).SingleLine()
							if item.CronExpr != "" {
								theme.Badge(c, item.CronExpr, pal.TextSecondary, tk.Secondary)
							}
							if item.Enabled {
								theme.Badge(c, "Enabled", tk.Success, pal.SuccessSoft)
							} else {
								theme.Badge(c, "Paused", tk.Muted1, tk.Secondary)
							}
						})
						if item.Description != "" {
							ui.Text(c, item.Description).FontSize(12).TextColor(tk.Muted1).SingleLine()
						}
					})
				})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					subtleActionButton(c, "auto-run-"+item.ID, "bolt", "Run Now", false, func() {
						triggerAutomationRun(st, item)
					})
					toggleLabel := "Pause"
					if !item.Enabled {
						toggleLabel = "Enable"
					}
					subtleActionButton(c, "auto-tog-"+item.ID, "", toggleLabel, false, func() {
						toggleAutomation(st, item.ID, !item.Enabled)
					})
				})
			})

			// Footer metadata
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
				ui.Text(c, "Project: "+projectName(st, item.ProjectID)).FontSize(11.5).TextColor(tk.Muted1)
				if item.ModelID != "" {
					ui.Text(c, "Model: "+item.ModelID).FontSize(11.5).TextColor(tk.Muted1)
				}
				if item.LastRunStatus != "" {
					fg, bg := runStatusColors(pal, protocol.AutomationRunStatus(item.LastRunStatus))
					theme.Badge(c, "Last: "+item.LastRunStatus, fg, bg)
				}
			})
		})
	}
}

func renderStarterTemplatesSection(c *ui.Context, st *state.AppState, as *automationsPageState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	novaSectionHeading(c, "Starter templates", nil)

	ui.Row(c.Key("auto-templates-row")).FillWidth().Wrap().Gap(10).Children(func() {
		for i, tmpl := range starterAutomationTemplates {
			t := tmpl
			applyCardChrome(
				ui.Column(c.Key(fmt.Sprintf("auto-tmpl-%d", i))).
					Width(250).
					Padding(12).
					Gap(8),
				tk,
			).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
					theme.Icon(c, t.Icon, 14, tk.PrimaryInk)
					ui.Text(c, t.Name).FontSize(13).FontWeight(500).TextColor(pal.Text)
				})
				ui.Text(c, t.Description).FontSize(11.5).TextColor(tk.Muted1)
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					theme.Badge(c, t.CronExpr, pal.TextSecondary, tk.Secondary)
					subtleActionButton(c, fmt.Sprintf("auto-use-tmpl-%d", i), "plus", "Use", false, func() {
						startNewAutomationDraft(as, st, t)
					})
				})
			})
		}
	})
}

func renderAutomationEditorPanel(c *ui.Context, st *state.AppState, as *automationsPageState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	isNew := as.EditingID == "new"

	ui.Column(c.Key("auto-editor-panel")).
		Width(460).
		FillHeight().
		Background(pal.Panel).
		Shrink(0).
		Clip().
		Children(func() {
			ui.Row(c).FillWidth().Height(44).Padding(0, 14).AlignItems(ui.Center).Justify(ui.SpaceBetween).Shrink(0).Children(func() {
				title := "Edit Automation"
				if isNew {
					title = "New Automation"
				}
				ui.Text(c, title).FontSize(13.5).FontWeight(500).TextColor(pal.Text)
				theme.IconButton(c.Key("auto-ed-close"), "xmark", "Close editor", false).OnClick(func() {
					as.EditingID = ""
				})
			})
			hairlineH(c, tk)

			ui.Scroll(c.Key("auto-ed-scroll")).
				TrackScroll(&as.EditorScroll).
				Grow(1).
				FillWidth().
				Padding(16).
				Gap(12).
				Children(func() {
					ui.Text(c, "Name").FontSize(11.5).Bold().TextColor(pal.TextMuted)
					ui.TextInput(c.Key("auto-ed-name"), &as.DraftName).FillWidth().Placeholder("Daily PR Digest")

					ui.Text(c, "Description").FontSize(11.5).Bold().TextColor(pal.TextMuted)
					ui.TextInput(c.Key("auto-ed-desc"), &as.DraftDesc).FillWidth().Placeholder("Short summary of what this automation does...")

					ui.Text(c, "Prompt").FontSize(11.5).Bold().TextColor(pal.TextMuted)
					ui.TextArea(c.Key("auto-ed-prompt"), &as.DraftPrompt).FillWidth().Height(110).Placeholder("Instructions for the agent run...")

					ui.Text(c, "Cron Schedule").FontSize(11.5).Bold().TextColor(pal.TextMuted)
					ui.TextInput(c.Key("auto-ed-cron"), &as.DraftCron).FillWidth().Placeholder("0 9 * * 1-5")
					ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
						presets := []struct{ label, expr string }{
							{"Hourly", "0 * * * *"},
							{"Daily 9am", "0 9 * * *"},
							{"Weekdays 9am", "0 9 * * 1-5"},
							{"Weekly Mon", "0 10 * * 1"},
						}
						for _, pr := range presets {
							expr := pr.expr
							filterChip(c, "cron-preset-"+pr.label, pr.label, -1, as.DraftCron == expr, func() {
								as.DraftCron = expr
							})
						}
					})

					// Target Project / Provider / Model
					ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
						renderThreadFilterMenu(c, "auto-ed-proj", "Project", as.DraftProjID, func(m *ui.Menu) {
							if m.Item("Scratch (no project)").Radio(as.DraftProjID == "").Chosen() {
								as.DraftProjID = ""
							}
							for _, pr := range st.Projects {
								id := pr.ID
								if m.Item(pr.Name).Radio(as.DraftProjID == id).Chosen() {
									as.DraftProjID = id
								}
							}
						}, projectName(st, as.DraftProjID))

						renderThreadFilterMenu(c, "auto-ed-prov", "Provider", as.DraftProvID, func(m *ui.Menu) {
							groups := groupedPageProviders(st)
							if len(groups) == 0 {
								m.Item("No CLI providers discovered yet").Disabled(true)
								return
							}
							for _, grp := range groups {
								g := grp
								if m.Item(g.ProviderName).Radio(as.DraftProvID == g.ProviderID).Chosen() {
									as.DraftProvID = g.ProviderID
									_, nextModel := resolvePageDefaultModel(st, g.ProviderID)
									as.DraftModel = nextModel
								}
							}
						}, providerDisplayName(st, as.DraftProvID))

						renderThreadFilterMenu(c, "auto-ed-model", "Model", as.DraftModel, func(m *ui.Menu) {
							buildGroupedModelMenu(m, st, as.DraftProvID, as.DraftModel, "", func(provID, modelID string) {
								as.DraftProvID = provID
								as.DraftModel = modelID
							})
						}, modelLabelOrFallback(st, as.DraftProvID, as.DraftModel))

						renderThreadFilterMenu(c, "auto-ed-perm", "Access", string(as.DraftPerm), func(m *ui.Menu) {
							for _, opt := range automationPermissionOptions {
								mode := opt.mode
								if m.Item(opt.label).Radio(as.DraftPerm == mode).Chosen() {
									as.DraftPerm = mode
								}
							}
						}, automationPermissionLabel(as.DraftPerm))
					})

					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Padding(4, 0).Children(func() {
						ui.Text(c, "Schedule Enabled").FontSize(12.5).TextColor(pal.Text)
						ui.Switch(c.Key("auto-ed-enabled"), &as.DraftEnable)
					})

					// Save / Run / Delete bar
					ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Gap(8).Children(func() {
						if !isNew {
							subtleActionButton(c, "auto-ed-delete", "trash", "Delete", true, func() {
								delID := as.EditingID
								st.Automations = slices.DeleteFunc(st.Automations, func(a protocol.Automation) bool { return a.ID == delID })
								as.EditingID = ""
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodAutomationDelete, protocol.IDParams{ID: delID}, nil)
								}, nil)
							})
						} else {
							ui.Box(c)
						}
						ui.Row(c).Gap(8).Children(func() {
							if !isNew {
								subtleActionButton(c, "auto-ed-run-now", "bolt", "Run Now", false, func() {
									for _, a := range st.Automations {
										if a.ID == as.EditingID {
											triggerAutomationRun(st, a)
											break
										}
									}
								})
							}
							primaryActionButton(c, "auto-ed-save", "checkmark", "Save Automation", func() {
								saveAutomationDraft(st, as)
							})
						})
					})

					// Run History Table
					if !isNew {
						hairlineH(c, tk)
						renderAutomationRunHistory(c, st, as, as.EditingID)
					}
				})
		})
}

func renderAutomationRunHistory(c *ui.Context, st *state.AppState, as *automationsPageState, autoID string) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ensureAutomationMaps(as)
	if !as.RunsFetched[autoID] && !as.RunsLoading[autoID] {
		fetchAutomationRuns(st, as, autoID, false)
	}
	runs := st.AutomationRuns[autoID]
	ui.Column(c.Key("auto-runs-"+autoID)).FillWidth().Gap(8).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "Run History").FontSize(12.5).FontWeight(500).TextColor(pal.Text)
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				theme.Badge(c, fmt.Sprintf("%d runs", len(runs)), tk.Muted1, tk.Secondary)
				theme.IconButton(c.Key("auto-runs-refresh-"+autoID), "arrow.clockwise", "Refresh runs", false).OnClick(func() {
					fetchAutomationRuns(st, as, autoID, true)
				})
			})
		})
		if len(runs) == 0 {
			ui.Text(c, "No runs recorded yet. Click Run Now to test.").FontSize(12).TextColor(tk.Muted2)
			return
		}
		for _, r := range runs {
			run := r
			fg, bg := runStatusColors(pal, run.Status)
			applyCardChrome(
				ui.Row(c.Key("auto-run-row-"+run.ID)).
					FillWidth().
					Padding(8, 10).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(8),
				tk,
			).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					theme.Badge(c, string(run.Status), fg, bg)
					ui.Text(c, run.Trigger).FontSize(11.5).TextColor(tk.Muted1)
					ui.Text(c, formatRelTime(run.StartedAt)).FontSize(11.5).TextColor(tk.Muted2)
				})
				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					if run.Status == protocol.AutomationRunRunning || run.Status == protocol.AutomationRunPending {
						runID := run.ID
						subtleActionButton(c, "auto-run-cancel-"+runID, "xmark", "Cancel Run", true, func() {
							cancelAutomationRun(st, as, autoID, runID)
						})
					}
					if run.ThreadID != "" {
						tid := run.ThreadID
						subtleActionButton(c, "auto-run-open-"+run.ID, "bubble.left.and.bubble.right", "Open Thread", false, func() {
							st.OpenOrFocusThread(tid)
						})
					}
				})
			})
		}
	})
}

func startNewAutomationDraft(as *automationsPageState, st *state.AppState, t automationTemplate) {
	as.EditingID = "new"
	as.DraftName = t.Name
	as.DraftDesc = t.Description
	as.DraftPrompt = t.Prompt
	as.DraftCron = nonEmpty(t.CronExpr, "0 9 * * 1-5")
	as.DraftEnable = true
	as.DraftPerm = ""
	as.DraftProvID = st.Preferences.DefaultProviderID
	as.DraftModel = st.Preferences.DefaultModelID
	if as.DraftProvID == "" || as.DraftModel == "" {
		rp, rm := resolvePageDefaultModel(st, as.DraftProvID)
		if as.DraftProvID == "" {
			as.DraftProvID = rp
		}
		if as.DraftModel == "" {
			as.DraftModel = rm
		}
	}
	if len(st.Projects) > 0 {
		as.DraftProjID = st.Projects[0].ID
	}
}

func loadAutomationDraft(as *automationsPageState, a protocol.Automation) {
	as.EditingID = a.ID
	as.DraftName = a.Name
	as.DraftDesc = a.Description
	as.DraftPrompt = a.Prompt
	as.DraftCron = a.CronExpr
	as.DraftProjID = a.ProjectID
	as.DraftProvID = a.ProviderID
	as.DraftModel = a.ModelID
	as.DraftPerm = a.PermissionMode
	as.DraftEnable = a.Enabled
}

var automationPermissionOptions = []struct {
	mode  protocol.PermissionMode
	label string
}{
	{"", "Default (inherit)"},
	{protocol.PermissionSupervised, "Ask for approval"},
	{protocol.PermissionAutoEdit, "Approve for me"},
	{protocol.PermissionFullAccess, "Full access"},
	{protocol.PermissionPlan, "Plan"},
}

func automationPermissionLabel(mode protocol.PermissionMode) string {
	for _, opt := range automationPermissionOptions {
		if opt.mode == mode {
			return opt.label
		}
	}
	return string(mode)
}

func saveAutomationDraft(st *state.AppState, as *automationsPageState) {
	name := strings.TrimSpace(as.DraftName)
	if name == "" {
		st.PushToast(state.ToastWarning, "Name required", "Enter a name for this automation.")
		return
	}
	now := time.Now()
	if as.EditingID == "new" {
		params := protocol.AutomationCreateParams{
			Name:           name,
			Description:    as.DraftDesc,
			ProjectID:      as.DraftProjID,
			Prompt:         as.DraftPrompt,
			CronExpr:       as.DraftCron,
			Enabled:        as.DraftEnable,
			ProviderID:     as.DraftProvID,
			ModelID:        as.DraftModel,
			PermissionMode: as.DraftPerm,
		}
		var created protocol.Automation
		runRPC(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodAutomationCreate, params, &created)
		}, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, "Create automation failed", err.Error())
				return
			}
			if created.ID == "" {
				st.PushToast(state.ToastError, "Create automation failed", "daemon returned empty automation ID")
				return
			}
			st.Automations = append([]protocol.Automation{created}, st.Automations...)
			as.EditingID = created.ID
			st.PushToast(state.ToastSuccess, "Automation created", created.Name)
		})
		return
	}

	for i := range st.Automations {
		if st.Automations[i].ID == as.EditingID {
			st.Automations[i].Name = name
			st.Automations[i].Description = as.DraftDesc
			st.Automations[i].ProjectID = as.DraftProjID
			st.Automations[i].Prompt = as.DraftPrompt
			st.Automations[i].CronExpr = as.DraftCron
			st.Automations[i].Enabled = as.DraftEnable
			st.Automations[i].ProviderID = as.DraftProvID
			st.Automations[i].ModelID = as.DraftModel
			st.Automations[i].PermissionMode = as.DraftPerm
			st.Automations[i].UpdatedAt = now
			a := st.Automations[i]
			runRPC(st, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodAutomationUpdate, protocol.AutomationUpdateParams{
					ID:             a.ID,
					Name:           &a.Name,
					Description:    &a.Description,
					ProjectID:      &a.ProjectID,
					Prompt:         &a.Prompt,
					CronExpr:       &a.CronExpr,
					Enabled:        &a.Enabled,
					ProviderID:     &a.ProviderID,
					ModelID:        &a.ModelID,
					PermissionMode: &a.PermissionMode,
				}, nil)
			}, nil)
			st.PushToast(state.ToastSuccess, "Automation saved", a.Name)
			return
		}
	}
}

func toggleAutomation(st *state.AppState, id string, enabled bool) {
	for i := range st.Automations {
		if st.Automations[i].ID == id {
			st.Automations[i].Enabled = enabled
			runRPC(st, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodAutomationToggle, protocol.AutomationToggleParams{ID: id, Enabled: enabled}, nil)
			}, nil)
			return
		}
	}
}

func triggerAutomationRun(st *state.AppState, a protocol.Automation) {
	var run protocol.AutomationRun
	var spawnedThread protocol.Thread
	var hasThread bool
	runRPC(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodAutomationTrigger, protocol.IDParams{ID: a.ID}, &run); err != nil {
			return err
		}
		if run.ThreadID != "" {
			if th, err := st.Backend.GetThread(ctx, run.ThreadID); err == nil && th.ID != "" {
				spawnedThread = th
				hasThread = true
			}
		}
		return nil
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Trigger failed", err.Error())
			return
		}
		if run.ID == "" {
			st.PushToast(state.ToastError, "Trigger failed", "daemon returned empty automation run")
			return
		}
		if run.AutomationID == "" {
			run.AutomationID = a.ID
		}
		if hasThread {
			st.UpsertThread(spawnedThread)
		}
		if st.AutomationRuns == nil {
			st.AutomationRuns = make(map[string][]protocol.AutomationRun)
		}
		runs := st.AutomationRuns[a.ID]
		if idx := slices.IndexFunc(runs, func(r protocol.AutomationRun) bool { return r.ID == run.ID }); idx >= 0 {
			runs[idx] = run
		} else {
			runs = append([]protocol.AutomationRun{run}, runs...)
		}
		st.AutomationRuns[a.ID] = runs
		for i := range st.Automations {
			if st.Automations[i].ID == a.ID {
				t := run.StartedAt
				if t.IsZero() {
					t = time.Now()
				}
				st.Automations[i].LastRunAt = &t
				st.Automations[i].LastRunStatus = string(run.Status)
			}
		}
		st.PushToast(state.ToastInfo, "Automation triggered", a.Name)
	})
}

func cancelAutomationRun(st *state.AppState, as *automationsPageState, autoID, runID string) {
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodAutomationCancelRun, protocol.IDParams{ID: runID}, nil)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Cancel failed", err.Error())
			return
		}
		runs := st.AutomationRuns[autoID]
		for i := range runs {
			if runs[i].ID == runID {
				runs[i].Status = protocol.AutomationRunCanceled
				now := time.Now()
				runs[i].FinishedAt = &now
				break
			}
		}
		st.AutomationRuns[autoID] = runs
		st.PushToast(state.ToastInfo, "Automation run canceled", runID)
		fetchAutomationRuns(st, as, autoID, true)
	})
}

func runStatusColors(pal theme.Palette, s protocol.AutomationRunStatus) (ui.Color, ui.Color) {
	switch s {
	case protocol.AutomationRunSucceeded:
		return pal.Success, pal.SuccessSoft
	case protocol.AutomationRunFailed:
		return pal.Danger, pal.DangerSoft
	case protocol.AutomationRunRunning:
		return pal.Accent, pal.AccentSoft
	default:
		return pal.Warning, pal.WarningSoft
	}
}
