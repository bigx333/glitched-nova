package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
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

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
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
func (p *Pages) RenderAutomations(st *state.AppState, route state.Route) ui.Element {
	c := ui.Current()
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

	root := pageShell("page-automations")
	root.Children(func() {
		// Top toolbar
		pageToolbar("auto-toolbar", func() {
			toolbarLead(func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.Segmented(c.Key("auto-status-flt"), &as.StatusFilter, "All", "Enabled", "Paused").Label("Automation status")
				pageSearch("auto-search", &as.Search, &as.SearchHandle, "Search automations...", 240)
				renderThreadFilterMenu("auto-proj-flt", "Project", as.ProjectFilter, func(m *ui.Menu) {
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

			pageAction("auto-new-btn", "plus", "New Automation", len(st.Automations) > 0, func() {
				startNewAutomationDraft(as, st, automationTemplate{CronExpr: "0 9 * * 1-5"})
			})
		})

		hairlineH()
		ui.Row().Key("auto-split-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
			// Left column: Automations list + Starter Templates
			ui.ScrollView().Key("auto-list-scroll").
				TrackScroll(&as.ListScroll).
				Style(style.Grow(1), style.Height(style.Fill), style.Padding(theme.Space8, theme.Space8, theme.Space24, theme.Space8), style.Gap(theme.Space24)).
				Children(func() {
					renderAutomationsListSection(st, as)
					renderStarterTemplatesSection(st, as)
				})

			// Right drawer: AutomationEditor + Run History
			if as.EditingID != "" {
				hairlineV()
				renderAutomationEditorPanel(st, as)
			}
		})
	})

	return root
}

func renderAutomationsListSection(st *state.AppState, as *automationsPageState) {
	pal := theme.Current()
	filtered := filterAutomations(st.Automations, as)

	if len(st.Automations) == 0 {
		theme.EmptyStateWith(theme.EmptyStateSpec{
			Icon:  "bolt",
			Title: "No automations yet",
			Body:  "An automation runs an agent prompt on a schedule. Start from a template below or write your own.",
			Action: func() {
				primaryActionButton("auto-empty-new", "plus", "New Automation", func() {
					startNewAutomationDraft(as, st, automationTemplate{CronExpr: "0 9 * * 1-5"})
				})
			},
			Hints: []theme.EmptyHint{
				{Keys: []string{"⌘", "N"}, Text: "Try the prompt in a thread before you schedule it"},
			},
		}).Grow(0)
		return
	}

	ui.Column().Key("auto-sec").Style(style.Width(style.Fill)).Children(func() {
		groupLabel("auto-sec-hdr", "Automations", len(filtered), style.Color{})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(filtered) == 0 {
			ui.Row().Key("auto-empty-card").Style(style.Width(style.Fill), style.Height(theme.RowHeightPage), style.Padding(0, theme.Space8), style.Align(style.Center)).Children(func() {
				theme.Small.Apply(ui.Text("No automations match the search and filters.")).TextColor(pal.TextMuted)
			})
			return
		}
		for _, auto := range filtered {
			renderAutomationRow(st, as, auto)
		}
	})
}

func filterAutomations(all []protocol.Automation, as *automationsPageState) []protocol.Automation {
	filtered := make([]protocol.Automation, 0, len(all))
	for _, a := range all {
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
	return filtered
}

// renderAutomationRow builds one automation: state dot, name, description,
// schedule, project and last run, with Run Now and Pause shown on hover.
func renderAutomationRow(st *state.AppState, as *automationsPageState, item protocol.Automation) {
	pal := theme.Current()
	isSel := as.EditingID == item.ID
	row := theme.StyleListRow(
		ui.Row().Key("auto-card-"+item.ID).Style(style.Width(style.Fill), style.Padding(0, theme.Space8), style.Gap(theme.Space8), style.Align(style.Center), style.NoShrink(true)),
		pal,
		theme.ListRowSpec{Height: theme.RowHeightPage, Selected: isSel, AccentBar: isSel},
	)
	showActions := row.Hovered()
	row.Children(func() {
		openBtn := ui.ButtonBase().Key("auto-sel-"+item.ID).Style(style.Grow(1), style.Height(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Cursor(style.CursorPointer)).Label(item.Name)
		openBtn.OnClick(func() {
			loadAutomationDraft(as, item)
			fetchAutomationRuns(st, as, item.ID, false)
		})
		openBtn.Children(func() {
			ui.Row().Size(theme.IconRow, theme.IconRow).Style(style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				if item.Enabled {
					theme.Dot(pal.Tone(theme.ToneSuccess).Solid)
				} else {
					hollowDot(pal.TextFaint)
				}
			})
			rowTitle(item.Name).Style(style.NoShrink(true), style.MaxWidth(320))
			if !item.Enabled {
				theme.NeutralChip("Paused")
			}
			if item.Description != "" {
				theme.Small.Apply(ui.Text(item.Description)).TextColor(pal.TextMuted).SingleLine().Shrink(1)
			}
			ui.Box().Style(style.Grow(1))
			cron := cell(theme.Mono, item.CronExpr, pal.TextMuted, colModel)
			if showActions {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				cron.Style(ui.LiveOpacity(0))
			}
			if as.EditingID == "" {
				proj := cell(theme.Small, projectName(st, item.ProjectID), pal.TextMuted, colAssignee)
				if showActions {
					// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
					proj.Style(ui.LiveOpacity(0))
				}
			}
			ui.Row().Style(style.Width(colPriority), style.Align(style.Center), style.Justify(style.End), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
				if item.LastRunStatus != "" {
					runStatusMark(protocol.AutomationRunStatus(item.LastRunStatus))
				}
			})
		})
		// Row actions take the schedule and project cells' place while the
		// row is hovered, and stay built at rest for keyboard and tests.
		actions := ui.Row().
			Style(style.Position(style.Absolute), style.Right(theme.Space8+colPriority+theme.Space8), style.Top(0), style.Bottom(0), style.Align(style.Center), style.Gap(theme.Space4))
		if !showActions {
			// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
			actions.Style(ui.LiveOpacity(0))
		}
		actions.Children(func() {
			theme.Button("auto-run-"+item.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "bolt", Label: "Run Now"}).OnClick(func() {
				triggerAutomationRun(st, item)
			})
			toggleLabel := "Pause"
			if !item.Enabled {
				toggleLabel = "Enable"
			}
			theme.Button("auto-tog-"+item.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: toggleLabel}).OnClick(func() {
				toggleAutomation(st, item.ID, !item.Enabled)
			})
		})
	})
}

// runStatusMark shows a run status: a tonal chip when it failed, a dot and
// Small text otherwise.
func runStatusMark(s protocol.AutomationRunStatus) {
	pal := theme.Current()
	tone := runStatusTone(s)
	if tone == theme.ToneDanger {
		theme.TonalChip(tone, string(s))
		return
	}
	ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
		theme.Dot(pal.Tone(tone).Solid)
		theme.Small.Apply(ui.Text(string(s))).TextColor(pal.TextSecondary).SingleLine()
	})
}

func renderStarterTemplatesSection(st *state.AppState, as *automationsPageState) {
	c := ui.Current()
	pal := theme.Current()
	ui.Column().Key("auto-templates").Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
		groupLabel("auto-templates-hdr", "Starter templates", -1, style.Color{})
		ui.Row().Key("auto-templates-row").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space12), style.Padding(0, theme.Space8), style.Align(style.Stretch)).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for i, tmpl := range starterAutomationTemplates {
				t := tmpl
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.Card(c.Key(fmt.Sprintf("auto-tmpl-%d", i))).
					Width(260).
					Padding(theme.Space12).
					Gap(theme.Space6).
					Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
							theme.Icon(t.Icon, theme.IconRow, pal.TextMuted)
							theme.BodyStrong.Apply(ui.Text(t.Name)).TextColor(pal.Text).SingleLine()
						})
						theme.Small.Apply(ui.Text(t.Description)).TextColor(pal.TextSecondary).LineHeight(1.4)
						ui.Box().Style(style.Grow(1))
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Margin(theme.Space4, 0, 0, 0)).Children(func() {
							theme.Mono.Apply(ui.Text(t.CronExpr)).TextColor(pal.TextMuted)
							theme.Button(fmt.Sprintf("auto-use-tmpl-%d", i), theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "plus", Label: "Use"}).OnClick(func() {
								startNewAutomationDraft(as, st, t)
							})
						})
					})
			}
		})
	})
}

func renderAutomationEditorPanel(st *state.AppState, as *automationsPageState) {
	c := ui.Current()
	pal := theme.Current()
	isNew := as.EditingID == "new"

	// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("auto-editor-panel").
		Style(style.Width(460), style.Height(style.Fill), style.Background(pal.Panel), style.NoShrink(true), style.Overflow(style.Clip)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(theme.PageBarHeight), style.Padding(0, theme.Space8, 0, theme.Space20), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true)).Children(func() {
				title := "Edit Automation"
				if isNew {
					title = "New Automation"
				}
				theme.Caption.Apply(ui.Text(title)).TextColor(pal.TextMuted)
				theme.Button("auto-ed-close", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "xmark", Tooltip: "Close editor"}).OnClick(func() {
					as.EditingID = ""
				})
			})

			ui.ScrollView().Key("auto-ed-scroll").
				TrackScroll(&as.EditorScroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space4, theme.Space20, theme.Space24, theme.Space20), style.Gap(theme.Space8)).
				Children(func() {
					theme.Heading.Apply(ui.Text(nonEmpty(as.DraftName, "Untitled automation"))).TextColor(pal.Text).SingleLine().Margin(0, 0, theme.Space8, 0)

					formLabel("Name")
					// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
					theme.Field(c.Key("auto-ed-name"), &as.DraftName, theme.FieldSpec{}).FillWidth().Placeholder("Daily PR Digest")

					formLabel("Description")
					theme.Field(c.Key("auto-ed-desc"), &as.DraftDesc, theme.FieldSpec{}).FillWidth().Placeholder("Short summary of what this automation does...")

					formLabel("Prompt")
					// TODO(mygo 1.0): ui.TextArea takes a signal in 1.0, not a pointer: keep as.DraftPrompt in a *ui.Signal and pass it
					ui.TextArea(&as.DraftPrompt).Placeholder("Instructions for the agent run...").Key("auto-ed-prompt").Style(style.Width(style.Fill), style.Height(110))

					formLabel("Cron Schedule")
					theme.Field(c.Key("auto-ed-cron"), &as.DraftCron, theme.FieldSpec{Mono: true}).FillWidth().Placeholder("0 9 * * 1-5")
					ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space4)).Children(func() {
						presets := []struct{ label, expr string }{
							{"Hourly", "0 * * * *"},
							{"Daily 9am", "0 9 * * *"},
							{"Weekdays 9am", "0 9 * * 1-5"},
							{"Weekly Mon", "0 10 * * 1"},
						}
						for _, pr := range presets {
							expr := pr.expr
							filterChip("cron-preset-"+pr.label, pr.label, -1, as.DraftCron == expr, func() {
								as.DraftCron = expr
							})
						}
					})

					// Target Project / Provider / Model
					ui.Column().Style(style.Width(style.Fill), style.Margin(theme.Space8, 0, 0, 0)).Children(func() {
						propRow("Project", func() {
							propMenu("auto-ed-proj", "Project", projectName(st, as.DraftProjID), func(m *ui.Menu) {
								if m.Item("Scratch (no project)").Radio(as.DraftProjID == "").Chosen() {
									as.DraftProjID = ""
								}
								for _, pr := range st.Projects {
									id := pr.ID
									if m.Item(pr.Name).Radio(as.DraftProjID == id).Chosen() {
										as.DraftProjID = id
									}
								}
							})
						})
						propRow("Provider", func() {
							propMenu("auto-ed-prov", "Provider", nonEmpty(providerDisplayName(st, as.DraftProvID), "Default"), func(m *ui.Menu) {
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
							})
						})
						propRow("Model", func() {
							propMenu("auto-ed-model", "Model", nonEmpty(modelLabelOrFallback(st, as.DraftProvID, as.DraftModel), "Default"), func(m *ui.Menu) {
								buildGroupedModelMenu(m, st, as.DraftProvID, as.DraftModel, "", func(provID, modelID string) {
									as.DraftProvID = provID
									as.DraftModel = modelID
								})
							})
						})
						propRow("Access", func() {
							propMenu("auto-ed-perm", "Access", automationPermissionLabel(as.DraftPerm), func(m *ui.Menu) {
								for _, opt := range automationPermissionOptions {
									mode := opt.mode
									if m.Item(opt.label).Radio(as.DraftPerm == mode).Chosen() {
										as.DraftPerm = mode
									}
								}
							})
						})
						propRow("Schedule Enabled", func() {
							// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep as.DraftEnable in a *ui.Signal and pass it
							// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
							ui.Switch(&as.DraftEnable).Key("auto-ed-enabled")
						})
					})

					// Save / Run / Delete bar
					ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Margin(theme.Space12, 0, 0, 0)).Children(func() {
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if !isNew {
							subtleActionButton("auto-ed-delete", "trash", "Delete", true, func() {
								delID := as.EditingID
								st.Automations = slices.DeleteFunc(st.Automations, func(a protocol.Automation) bool { return a.ID == delID })
								as.EditingID = ""
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodAutomationDelete, protocol.IDParams{ID: delID}, nil)
								}, nil)
							})
						} else {
							ui.Box()
						}
						ui.Row().Style(style.Gap(theme.Space8)).Children(func() {
							if !isNew {
								subtleActionButton("auto-ed-run-now", "bolt", "Run Now", false, func() {
									for _, a := range st.Automations {
										if a.ID == as.EditingID {
											triggerAutomationRun(st, a)
											break
										}
									}
								})
							}
							primaryActionButton("auto-ed-save", "checkmark", "Save Automation", func() {
								saveAutomationDraft(st, as)
							})
						})
					})

					// Run History Table
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if !isNew {
						ui.Box().Style(style.Height(theme.Space16))
						renderAutomationRunHistory(st, as, as.EditingID)
					}
				})
		})
}

func renderAutomationRunHistory(st *state.AppState, as *automationsPageState, autoID string) {
	pal := theme.Current()
	ensureAutomationMaps(as)
	if !as.RunsFetched[autoID] && !as.RunsLoading[autoID] {
		fetchAutomationRuns(st, as, autoID, false)
	}
	runs := st.AutomationRuns[autoID]
	ui.Column().Key("auto-runs-"+autoID).Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
		theme.SectionLabel(theme.SectionLabelSpec{Title: "Run History", Count: fmt.Sprintf("%d", len(runs)), Trailing: func() {
			theme.Button("auto-runs-refresh-"+autoID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Tooltip: "Refresh runs"}).OnClick(func() {
				fetchAutomationRuns(st, as, autoID, true)
			})
		}}).Padding(0)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(runs) == 0 {
			theme.Small.Apply(ui.Text("No runs recorded yet. Click Run Now to test.")).TextColor(pal.TextMuted)
			return
		}
		theme.CardSurface(ui.Column(), pal).FillWidth().Dividers(theme.HairlineWidth, pal.Hairline).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, r := range runs {
				run := r
				ui.Row().Key("auto-run-row-"+run.ID).
					Style(style.Width(style.Fill), style.MinHeight(theme.RowHeightPage), style.Padding(theme.Space4, theme.Space8, theme.Space4, theme.Space12), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
						runStatusMark(run.Status)
						theme.Small.Apply(ui.Text(run.Trigger)).TextColor(pal.TextMuted)
						theme.Tabular(theme.Small.Apply(ui.Text(formatRelTime(run.StartedAt)))).TextColor(pal.TextFaint)
					})
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
						if run.Status == protocol.AutomationRunRunning || run.Status == protocol.AutomationRunPending {
							runID := run.ID
							subtleActionButton("auto-run-cancel-"+runID, "xmark", "Cancel Run", true, func() {
								cancelAutomationRun(st, as, autoID, runID)
							})
						}
						if run.ThreadID != "" {
							tid := run.ThreadID
							subtleActionButton("auto-run-open-"+run.ID, "bubble.left.and.bubble.right", "Open Thread", false, func() {
								st.OpenOrFocusThread(tid)
							})
						}
					})
				})
			}
		})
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

func runStatusTone(s protocol.AutomationRunStatus) theme.Tone {
	switch s {
	case protocol.AutomationRunSucceeded:
		return theme.ToneSuccess
	case protocol.AutomationRunFailed:
		return theme.ToneDanger
	case protocol.AutomationRunRunning:
		return theme.ToneAccent
	default:
		return theme.ToneWarning
	}
}

// formLabel builds the caption over a form field.
func formLabel(text string) {
	theme.Caption.Apply(ui.Text(text)).TextColor(theme.Current().TextMuted).Margin(theme.Space8, 0, 0, 0)
}
