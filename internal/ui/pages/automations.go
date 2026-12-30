package pages

import (
	"context"
	"fmt"
	"reflect"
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

type automationsPageState struct {
	StatusFilter  *ui.Signal[int] // 0=All, 1=Enabled, 2=Paused
	ProjectFilter *ui.Signal[string]
	Search        *ui.Signal[string]

	// Editor state
	loaded      protocol.Automation // What the editor began with. See modified.
	EditingID   *ui.Signal[string]  // "" = list view, "new" = creating, else automation ID
	DraftName   *ui.Signal[string]
	DraftDesc   *ui.Signal[string]
	DraftPrompt *ui.Signal[string]
	DraftCron   *ui.Signal[string]
	DraftProjID *ui.Signal[string]
	DraftProvID *ui.Signal[string]
	DraftModel  *ui.Signal[string]
	DraftPerm   *ui.Signal[protocol.PermissionMode]
	DraftEnable *ui.Signal[bool]

	ListScroll   *ui.ScrollState
	EditorScroll *ui.ScrollState
	SearchEl     ui.Element

	RunsFetched map[string]bool
	RunsLoading map[string]bool

	runsAgain string // changed while its runs were read
	sending   state.InFlight
}

func newAutomationsPageState() automationsPageState {
	return automationsPageState{
		StatusFilter:  ui.NewSignal(0),
		ProjectFilter: ui.NewSignal(""),
		Search:        ui.NewSignal(""),
		EditingID:     ui.NewSignal(""),
		DraftName:     ui.NewSignal(""),
		DraftDesc:     ui.NewSignal(""),
		DraftPrompt:   ui.NewSignal(""),
		DraftCron:     ui.NewSignal("0 9 * * 1-5"),
		DraftProjID:   ui.NewSignal(""),
		DraftProvID:   ui.NewSignal(""),
		DraftModel:    ui.NewSignal(""),
		DraftPerm:     ui.NewSignal(protocol.PermissionMode("")),
		DraftEnable:   ui.NewSignal(true),
		ListScroll:    ui.NewScrollState(),
		EditorScroll:  ui.NewScrollState(),
		RunsFetched:   make(map[string]bool),
		RunsLoading:   make(map[string]bool),
	}
}

func ensureAutomationMaps(as *automationsPageState) {
	if as.StatusFilter == nil {
		as.StatusFilter = ui.NewSignal(0)
	}
	if as.ProjectFilter == nil {
		as.ProjectFilter = ui.NewSignal("")
	}
	if as.Search == nil {
		as.Search = ui.NewSignal("")
	}
	if as.EditingID == nil {
		as.EditingID = ui.NewSignal("")
	}
	if as.DraftName == nil {
		as.DraftName = ui.NewSignal("")
	}
	if as.DraftDesc == nil {
		as.DraftDesc = ui.NewSignal("")
	}
	if as.DraftPrompt == nil {
		as.DraftPrompt = ui.NewSignal("")
	}
	if as.DraftCron == nil {
		as.DraftCron = ui.NewSignal("0 9 * * 1-5")
	}
	if as.DraftProjID == nil {
		as.DraftProjID = ui.NewSignal("")
	}
	if as.DraftProvID == nil {
		as.DraftProvID = ui.NewSignal("")
	}
	if as.DraftModel == nil {
		as.DraftModel = ui.NewSignal("")
	}
	if as.DraftPerm == nil {
		as.DraftPerm = ui.NewSignal(protocol.PermissionMode(""))
	}
	if as.DraftEnable == nil {
		as.DraftEnable = ui.NewSignal(true)
	}
	if as.ListScroll == nil {
		as.ListScroll = ui.NewScrollState()
	}
	if as.EditorScroll == nil {
		as.EditorScroll = ui.NewScrollState()
	}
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
	if as.RunsLoading[autoID] {
		if refresh {
			as.runsAgain = autoID
		}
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
		as.RunsFetched[autoID] = err == nil
		if as.runsAgain == autoID {
			as.runsAgain = ""
			defer fetchAutomationRuns(st, as, autoID, false)
		}
		if err != nil {
			return
		}
		if st.AutomationRuns == nil {
			st.AutomationRuns = make(map[string][]protocol.AutomationRun)
		}
		st.AutomationRuns[autoID] = res.Runs
		st.Touch(state.DomainData)
	})
}

// RenderAutomations renders Nova's Automations page with status/project
// filters, built-in starter templates, AutomationEditor, and Run History table.
func (p *Pages) RenderAutomations(st *state.AppState, route state.Route) ui.Element {
	p.forHub(st)
	as := &p.Automations
	ensureAutomationMaps(as)
	pal := pagePalette(st)
	st.TrackUnsaved("automations", func() []string {
		if as.modified() {
			return []string{nonEmpty(as.DraftName.Peek(), "An automation")}
		}
		return nil
	})

	// Clear a project filter whose project was removed.
	ui.Watch(func() bool {
		st.Track(state.DomainData)
		pf := as.ProjectFilter.Get()
		return pf != "" && !slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == pf })
	}, func(stale, _ bool) {
		if stale {
			as.ProjectFilter.Set("")
		}
	})

	if route.Kind == state.RouteAutomationDetail && route.ID != "" {
		// Once for each visit, as soon as the automation is here. After that the
		// editor is the user's.
		shown := false
		ui.Watch(func() uint64 {
			return st.Track(state.DomainData)
		}, func(_, _ uint64) {
			if shown {
				return
			}
			for _, a := range st.Automations {
				if a.ID == route.ID {
					shown = true
					if as.EditingID.Peek() != a.ID {
						leaveAutomationDraft(st, as, func() { loadAutomationDraft(as, a) })
					}
					break
				}
			}
		})
	}

	// The runs are read as an automation is opened, and as they change.
	type openedAutomation struct {
		id  string
		rev state.TableRev
	}
	ui.Watch(func() openedAutomation {
		st.Track(state.DomainData)
		return openedAutomation{as.EditingID.Get(), st.TableRev(protocol.TableAutomationRuns)}
	}, func(cur, _ openedAutomation) {
		fetchAutomationRuns(st, as, cur.id, true)
	})
	if cur := as.EditingID.Peek(); cur != "" {
		ui.Current().Post(func() { fetchAutomationRuns(st, as, cur, false) })
	}

	root := pageShell("page-automations", pal)
	root.Children(func() {
		// Top toolbar
		pageToolbar("auto-toolbar", pal, func() {
			toolbarLead(func() {
				theme.Segmented(as.StatusFilter, "All", "Enabled", "Paused").
					Key("auto-status-flt").
					Label("Automation status")
				pageSearch("auto-search", as.Search, &as.SearchEl, "Search automations...", 240)
				renderThreadFilterMenu("auto-proj-flt", "Project", as.ProjectFilter, func(m *ui.Menu) {
					cur := as.ProjectFilter.Peek()
					m.Item("All projects").Radio(cur == "").OnClick(func() {
						as.ProjectFilter.Set("")
					})
					for _, pr := range st.Projects {
						id := pr.ID
						m.Item(pr.Name).Radio(cur == id).OnClick(func() {
							as.ProjectFilter.Set(id)
						})
					}
				}, func() string {
					st.Track(state.DomainData)
					return projectNameOrAll(st, as.ProjectFilter.Get())
				}, pal)
			})

			pageAction("auto-new-btn", "plus", "New Automation", func() bool {
				st.Track(state.DomainData)
				return len(st.Automations) > 0
			}, func() {
				leaveAutomationDraft(st, as, func() { startNewAutomationDraft(as, st, automationTemplate{CronExpr: "0 9 * * 1-5"}) })
			})
		})

		hairlineH()
		ui.Row().Key("auto-split-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
			// Left column: Automations list + Starter Templates
			ui.ScrollView().Key("auto-list-scroll").
				TrackScroll(as.ListScroll).
				Style(style.Grow(1), style.Height(style.Fill), style.Padding(theme.Space8, theme.Space8, theme.Space24, theme.Space8), style.Gap(theme.Space24)).
				Children(func() {
					renderAutomationsListSection(st, as, pal)
					renderStarterTemplatesSection(st, as, pal)
				})

			// Right drawer: AutomationEditor + Run History
			ui.Show(func() bool { return as.EditingID.Get() != "" }, func() {
				hairlineV()
				renderAutomationEditorPanel(st, as, pal)
			})
		})
	})

	return root
}

func renderAutomationsListSection(st *state.AppState, as *automationsPageState, pal *ui.Memo[theme.Palette]) {
	filtered := ui.NewMemoFunc(func() []protocol.Automation {
		st.Track(state.DomainData)
		return filterAutomations(st.Automations, as)
	}, nil)

	ui.Show(func() bool {
		st.Track(state.DomainData)
		return len(st.Automations) == 0
	}, func() {
		theme.EmptyStateWith(theme.EmptyStateSpec{
			Icon:  "bolt",
			Title: "No automations yet",
			Body:  "An automation runs an agent prompt on a schedule. Start from a template below or write your own.",
			Action: func() {
				primaryActionButton("auto-empty-new", "plus", "New Automation", func() {
					leaveAutomationDraft(st, as, func() { startNewAutomationDraft(as, st, automationTemplate{CronExpr: "0 9 * * 1-5"}) })
				})
			},
			Hints: []theme.EmptyHint{
				{Keys: []string{"⌘", "N"}, Text: "Try the prompt in a thread before you schedule it"},
			},
		}).Style(style.Grow(0))
	}, func() {
		ui.Column().Key("auto-sec").Style(style.Width(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				list := filtered.Get()
				groupLabel("auto-sec-hdr", "Automations", len(list), style.Color{})
				if len(list) == 0 {
					ui.Row().Key("auto-empty-card").Style(style.Width(style.Fill), style.Height(theme.RowHeightPage), style.Padding(0, theme.Space8), style.Align(style.Center)).Children(func() {
						theme.Small.Apply(ui.Text("No automations match the search and filters.")).Style(style.TextColor(style.Palette.TextMuted))
					})
					return
				}
				for _, auto := range list {
					renderAutomationRow(st, as, auto, pal)
				}
			})
		})
	})
}

func filterAutomations(all []protocol.Automation, as *automationsPageState) []protocol.Automation {
	statusFilter := as.StatusFilter.Get()
	projectFilter := as.ProjectFilter.Get()
	search := as.Search.Get()
	filtered := make([]protocol.Automation, 0, len(all))
	for _, a := range all {
		if statusFilter == 1 && !a.Enabled {
			continue
		}
		if statusFilter == 2 && a.Enabled {
			continue
		}
		if projectFilter != "" && a.ProjectID != projectFilter {
			continue
		}
		if !matchesQuery(search, a.Name, a.Description, a.Prompt, a.CronExpr) {
			continue
		}
		filtered = append(filtered, a)
	}
	return filtered
}

// renderAutomationRow builds one automation: state dot, name, description,
// schedule, project and last run, with Run Now and Pause shown on hover.
func renderAutomationRow(st *state.AppState, as *automationsPageState, item protocol.Automation, pal *ui.Memo[theme.Palette]) {
	p := pal.Get()
	isSel := func() bool { return as.EditingID.Get() == item.ID }
	hovered := ui.NewSignal(false)
	row := ui.Row().Key("auto-card-"+item.ID).
		Style(
			style.Width(style.Fill), style.Padding(0, theme.Space8), style.Gap(theme.Space8), style.Align(style.Center), style.NoShrink(true),
			style.Height(theme.RowHeightPage), style.Radius(theme.RowRadius), theme.RowFade,
			style.Dynamic(func() style.Attr {
				cp := pal.Get()
				if isSel() {
					return style.Background(cp.Active)
				}
				return style.Of(
					style.Background(style.Transparent),
					style.Hover(style.Background(cp.Hover)),
					style.Pressed(style.Background(cp.Active)),
				)
			}),
		).
		Draw(func(pt *ui.Painter, r ui.Rect) {
			if ui.Untrack(isSel) {
				barH := max(r.H-16, min(r.H, 12))
				pt.Fill(ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: 2, H: barH}, style.Palette.Accent, 1)
			}
		}).
		OnHover(func(in bool) { hovered.Set(in) })

	row.Children(func() {
		openBtn := ui.ButtonBase().Key("auto-sel-"+item.ID).Style(style.Grow(1), style.Height(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Cursor(style.CursorPointer)).Label(item.Name)
		openBtn.OnClick(func() {
			if as.EditingID.Peek() != item.ID {
				leaveAutomationDraft(st, as, func() { loadAutomationDraft(as, item) })
			}
			fetchAutomationRuns(st, as, item.ID, false)
		})
		openBtn.Children(func() {
			ui.Row().Style(style.Width(theme.IconRow), style.Height(theme.IconRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				if item.Enabled {
					theme.Dot(p.Tone(theme.ToneSuccess).Solid)
				} else {
					hollowDot(p.TextFaint)
				}
			})
			rowTitle(item.Name).Style(style.NoShrink(true), style.MaxWidth(320))
			if !item.Enabled {
				theme.NeutralChip("Paused")
			}
			if item.Description != "" {
				theme.Small.Apply(ui.Text(item.Description)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
			}
			ui.Box().Style(style.Grow(1))
			cron := cell(theme.Mono, item.CronExpr, p.TextMuted, colModel)
			cron.Style(style.Opacity(func() float32 {
				if hovered.Get() {
					return 0
				}
				return 1
			}))
			ui.Show(func() bool { return as.EditingID.Get() == "" }, func() {
				proj := cell(theme.Small, projectName(st, item.ProjectID), p.TextMuted, colAssignee)
				proj.Style(style.Opacity(func() float32 {
					if hovered.Get() {
						return 0
					}
					return 1
				}))
			})
			ui.Row().Style(style.Width(colPriority), style.Align(style.Center), style.Justify(style.End), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
				if item.LastRunStatus != "" {
					runStatusMark(protocol.AutomationRunStatus(item.LastRunStatus))
				}
			})
		})
		// Row actions take the schedule and project cells' place while the
		// row is hovered, and stay built at rest for keyboard and tests.
		actions := ui.Row().
			Style(
				style.Position(style.Absolute), style.Right(theme.Space8+colPriority+theme.Space8), style.Top(0), style.Bottom(0), style.Align(style.Center), style.Gap(theme.Space4),
				style.Opacity(func() float32 {
					if hovered.Get() {
						return 1
					}
					return 0
				}),
			)
		actions.Children(func() {
			theme.Button("auto-run-"+item.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "bolt", Label: "Run Now"}).OnClick(func() {
				triggerAutomationRun(st, as, item)
			}).Disabled(as.sending.Has("run-" + item.ID))
			toggleLabel := "Pause"
			if !item.Enabled {
				toggleLabel = "Enable"
			}
			theme.Button("auto-tog-"+item.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: toggleLabel}).OnClick(func() {
				toggleAutomation(st, as, item.ID, !item.Enabled)
			})
		})
	})
}

// runStatusMark shows a run status: a tonal chip when it failed, a dot and
// Small text otherwise.
func runStatusMark(s protocol.AutomationRunStatus) {
	tone := runStatusTone(s)
	if tone == theme.ToneDanger {
		theme.TonalChip(tone, string(s))
		return
	}
	ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
		ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(func() style.Color { return theme.Current().Tone(tone).Solid }), style.NoShrink(true))
		theme.Small.Apply(ui.Text(string(s))).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary }), style.SingleLine(true))
	})
}

func renderStarterTemplatesSection(st *state.AppState, as *automationsPageState, pal *ui.Memo[theme.Palette]) {
	ui.Column().Key("auto-templates").Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
		groupLabel("auto-templates-hdr", "Starter templates", -1, style.Color{})
		ui.Row().Key("auto-templates-row").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space12), style.Padding(0, theme.Space8), style.Align(style.Stretch)).Children(func() {
			for i, tmpl := range starterAutomationTemplates {
				t := tmpl
				theme.Card().
					Key(fmt.Sprintf("auto-tmpl-%d", i)).
					Style(style.Width(260), style.Padding(theme.Space12), style.Gap(theme.Space6)).
					Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
							theme.Icon(t.Icon, theme.IconRow, style.Palette.TextMuted)
							theme.BodyStrong.Apply(ui.Text(t.Name)).Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
						})
						theme.Small.Apply(ui.Text(t.Description)).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.LineHeight(1.4))
						ui.Box().Style(style.Grow(1))
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Margin(theme.Space4, 0, 0, 0)).Children(func() {
							theme.Mono.Apply(ui.Text(t.CronExpr)).Style(style.TextColor(style.Palette.TextMuted))
							theme.Button(fmt.Sprintf("auto-use-tmpl-%d", i), theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "plus", Label: "Use"}).OnClick(func() {
								leaveAutomationDraft(st, as, func() { startNewAutomationDraft(as, st, t) })
							})
						})
					})
			}
		})
	})
}

func renderAutomationEditorPanel(st *state.AppState, as *automationsPageState, pal *ui.Memo[theme.Palette]) {
	isNew := func() bool { return as.EditingID.Get() == "new" }

	ui.Column().Key("auto-editor-panel").
		Style(style.Width(460), style.Height(style.Fill), style.Background(func() style.Color { return pal.Get().Panel }), style.NoShrink(true), style.Overflow(style.Clip)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(theme.PageBarHeight), style.Padding(0, theme.Space8, 0, theme.Space20), style.Align(style.Center), style.Justify(style.SpaceBetween), style.NoShrink(true)).Children(func() {
				theme.Caption.Apply(ui.Text(func() string {
					if isNew() {
						return "New Automation"
					}
					return "Edit Automation"
				})).Style(style.TextColor(style.Palette.TextMuted))
				theme.Button("auto-ed-close", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "xmark", Tooltip: "Close editor"}).OnClick(func() {
					leaveAutomationDraft(st, as, func() { closeAutomation(st, as) })
				})
			})

			ui.ScrollView().Key("auto-ed-scroll").
				TrackScroll(as.EditorScroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space4, theme.Space20, theme.Space24, theme.Space20), style.Gap(theme.Space8)).
				Children(func() {
					theme.Heading.Apply(ui.Text(func() string {
						return nonEmpty(as.DraftName.Get(), "Untitled automation")
					})).Style(style.TextColor(style.Palette.Text), style.SingleLine(true), style.Margin(0, 0, theme.Space8, 0))

					formLabel("Name")
					theme.Field(as.DraftName, theme.FieldSpec{}).
						Placeholder("Daily PR Digest").
						Key("auto-ed-name").
						Style(style.Width(style.Fill))

					formLabel("Description")
					theme.Field(as.DraftDesc, theme.FieldSpec{}).
						Placeholder("Short summary of what this automation does...").
						Key("auto-ed-desc").
						Style(style.Width(style.Fill))

					formLabel("Prompt")
					ui.TextArea(as.DraftPrompt).
						Placeholder("Instructions for the agent run...").
						Key("auto-ed-prompt").
						Style(style.Width(style.Fill), style.Height(110))

					formLabel("Cron Schedule")
					theme.Field(as.DraftCron, theme.FieldSpec{Mono: true}).
						Placeholder("0 9 * * 1-5").
						Key("auto-ed-cron").
						Style(style.Width(style.Fill))
					ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space4)).Children(func() {
						presets := []struct{ label, expr string }{
							{"Hourly", "0 * * * *"},
							{"Daily 9am", "0 9 * * *"},
							{"Weekdays 9am", "0 9 * * 1-5"},
							{"Weekly Mon", "0 10 * * 1"},
						}
						for _, pr := range presets {
							expr := pr.expr
							filterChip("cron-preset-"+pr.label, pr.label, nil, func() bool {
								return as.DraftCron.Get() == expr
							}, func() {
								as.DraftCron.Set(expr)
							}, pal)
						}
					})

					// Target Project / Model
					ui.Column().Style(style.Width(style.Fill), style.Margin(theme.Space8, 0, 0, 0)).Children(func() {
						propRow("Project", func() {
							propMenu("auto-ed-proj", "Project", func() string {
								st.Track(state.DomainData)
								return projectName(st, as.DraftProjID.Get())
							}, func(m *ui.Menu) {
								cur := as.DraftProjID.Peek()
								m.Item("Scratch (no project)").Radio(cur == "").OnClick(func() {
									as.DraftProjID.Set("")
								})
								for _, pr := range st.Projects {
									id := pr.ID
									m.Item(pr.Name).Radio(cur == id).OnClick(func() {
										as.DraftProjID.Set(id)
									})
								}
							}, pal)
						})
						propRow("Model", func() {
							propMenu("auto-ed-model", "Model", func() string {
								st.Track(state.DomainData)
								ep, em := resolvePageModelSelection(st, as.DraftProvID.Get(), as.DraftModel.Get())
								return nonEmpty(pageModelControlLabel(st, ep, em), "Default")
							}, func(m *ui.Menu) {
								ep, em := resolvePageModelSelection(st, as.DraftProvID.Peek(), as.DraftModel.Peek())
								buildGroupedModelMenu(m, st, ep, em, "", func(provID, modelID string) {
									as.DraftProvID.Set(provID)
									as.DraftModel.Set(modelID)
								})
							}, pal)
						})
						propRow("Access", func() {
							propMenu("auto-ed-perm", "Access", func() string {
								return automationPermissionLabel(as.DraftPerm.Get())
							}, func(m *ui.Menu) {
								cur := as.DraftPerm.Peek()
								for _, opt := range automationPermissionOptions {
									mode := opt.mode
									m.Item(opt.label).Radio(cur == mode).OnClick(func() {
										as.DraftPerm.Set(mode)
									})
								}
							}, pal)
						})
						propRow("Schedule Enabled", func() {
							ui.Switch(as.DraftEnable, "").Key("auto-ed-enabled").Label("Schedule Enabled")
						})
					})

					// Save / Run / Delete bar
					ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Margin(theme.Space12, 0, 0, 0)).Children(func() {
						ui.Show(func() bool { return !isNew() }, func() {
							subtleActionButton("auto-ed-delete", "trash", "Delete", true, func() {
								delID := as.EditingID.Peek()
								deleteAutomation(st, as, delID)
							})
						}, func() {
							ui.Box()
						})
						ui.Row().Style(style.Gap(theme.Space8)).Children(func() {
							ui.Show(func() bool { return !isNew() }, func() {
								subtleActionButton("auto-ed-run-now", "bolt", "Run Now", false, func() {
									edID := as.EditingID.Peek()
									for _, a := range st.Automations {
										if a.ID == edID {
											triggerAutomationRun(st, as, a)
											break
										}
									}
								}).Disabled(func() bool { return as.sending.Has("run-" + as.EditingID.Get())() })
							})
							primaryActionButton("auto-ed-save", "checkmark", "Save Automation", func() {
								saveAutomationDraft(st, as)
							}).Disabled(as.sending.Has("create"))
						})
					})

					// Run History Table
					ui.Show(func() bool { return !isNew() }, func() {
						ui.Box().Style(style.Height(theme.Space16))
						renderAutomationRunHistory(st, as, pal)
					})
				})
		})
}

func renderAutomationRunHistory(st *state.AppState, as *automationsPageState, pal *ui.Memo[theme.Palette]) {
	ensureAutomationMaps(as)
	ui.Watch(as.EditingID.Get, func(autoID, _ string) {
		if autoID != "" && autoID != "new" && !as.RunsFetched[autoID] && !as.RunsLoading[autoID] {
			fetchAutomationRuns(st, as, autoID, false)
		}
	})
	ui.Dynamic(func() {
		autoID := as.EditingID.Get()
		if autoID == "" || autoID == "new" {
			return
		}
		st.Track(state.DomainData)
		p := pal.Get()
		runs := st.AutomationRuns[autoID]
		ui.Column().Key("auto-runs-"+autoID).Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Run History", Count: fmt.Sprintf("%d", len(runs)), Trailing: func() {
				theme.Button("auto-runs-refresh-"+autoID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Tooltip: "Refresh runs"}).OnClick(func() {
					fetchAutomationRuns(st, as, autoID, true)
				})
			}}).Style(style.Padding(0))
			if len(runs) == 0 {
				theme.Small.Apply(ui.Text("No runs recorded yet. Click Run Now to test.")).Style(style.TextColor(style.Palette.TextMuted))
				return
			}
			el := theme.CardSurface(ui.Column(), p).Style(style.Width(style.Fill)).Children(func() {
				for _, r := range runs {
					run := r
					ui.Row().Key("auto-run-row-"+run.ID).
						Style(style.Width(style.Fill), style.MinHeight(theme.RowHeightPage), style.Padding(theme.Space4, theme.Space8, theme.Space4, theme.Space12), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
							runStatusMark(run.Status)
							theme.Small.Apply(ui.Text(run.Trigger)).Style(style.TextColor(style.Palette.TextMuted))
							theme.Tabular(theme.Small.Apply(ui.Text(formatRelTime(run.StartedAt)))).Style(style.TextColor(p.TextFaint))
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
			el.Dividers(style.Rule{Width: theme.HairlineWidth, Color: p.Hairline})
		})
	})
}

// automationDraft is what the editor holds, to tell whether it was changed.
func (as *automationsPageState) draft() protocol.Automation {
	return protocol.Automation{
		ID: as.EditingID.Peek(), Name: as.DraftName.Peek(), Description: as.DraftDesc.Peek(), Prompt: as.DraftPrompt.Peek(), CronExpr: as.DraftCron.Peek(),
		ProjectID: as.DraftProjID.Peek(), ProviderID: as.DraftProvID.Peek(), ModelID: as.DraftModel.Peek(), PermissionMode: as.DraftPerm.Peek(), Enabled: as.DraftEnable.Peek(),
	}
}

func (as *automationsPageState) modified() bool {
	return as.EditingID.Peek() != "" && !reflect.DeepEqual(as.draft(), as.loaded)
}

// leaveAutomationDraft puts something else in the editor, after a question if
// what is in it was changed.
func leaveAutomationDraft(st *state.AppState, as *automationsPageState, next func()) {
	if !as.modified() {
		next()
		return
	}
	st.Confirm(fmt.Sprintf("Discard the changes to %q?", nonEmpty(as.DraftName.Peek(), "this automation")), "They aren't saved yet.", "Discard", next)
}

// closeAutomation closes the editor. A tab that a link took to an automation
// goes back to the list, so the link leads there again.
func closeAutomation(st *state.AppState, as *automationsPageState) {
	as.EditingID.Set("")
	if st.ActiveRoute().Kind == state.RouteAutomationDetail {
		st.Navigate(state.Route{Kind: state.RouteAutomations})
	}
}

func startNewAutomationDraft(as *automationsPageState, st *state.AppState, t automationTemplate) {
	as.EditingID.Set("new")
	as.DraftName.Set(t.Name)
	as.DraftDesc.Set(t.Description)
	as.DraftPrompt.Set(t.Prompt)
	as.DraftCron.Set(nonEmpty(t.CronExpr, "0 9 * * 1-5"))
	as.DraftEnable.Set(true)
	as.DraftPerm.Set("")
	provID, modelID := resolvePageModelSelection(st, st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID)
	as.DraftProvID.Set(provID)
	as.DraftModel.Set(modelID)
	if len(st.Projects) > 0 {
		as.DraftProjID.Set(st.Projects[0].ID)
	}
	as.loaded = as.draft()
}

func loadAutomationDraft(as *automationsPageState, a protocol.Automation) {
	as.EditingID.Set(a.ID)
	as.DraftName.Set(a.Name)
	as.DraftDesc.Set(a.Description)
	as.DraftPrompt.Set(a.Prompt)
	as.DraftCron.Set(a.CronExpr)
	as.DraftProjID.Set(a.ProjectID)
	as.DraftProvID.Set(a.ProviderID)
	as.DraftModel.Set(a.ModelID)
	as.DraftPerm.Set(a.PermissionMode)
	as.DraftEnable.Set(a.Enabled)
	as.loaded = as.draft()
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
	name := strings.TrimSpace(as.DraftName.Peek())
	if name == "" {
		st.PushToast(state.ToastWarning, "Name required", "Enter a name for this automation.")
		return
	}
	now := time.Now()
	edID := as.EditingID.Peek()
	// Another provider's model is replaced by the one the editor shows.
	if prov, model := as.DraftProvID.Peek(), as.DraftModel.Peek(); ownPageModel(st, prov, model) != model {
		_, model = resolvePageModelSelection(st, prov, model)
		as.DraftModel.Set(model)
	}
	sent := as.draft()
	if edID == "new" {
		params := protocol.AutomationCreateParams{
			Name:           name,
			Description:    as.DraftDesc.Peek(),
			ProjectID:      as.DraftProjID.Peek(),
			Prompt:         as.DraftPrompt.Peek(),
			CronExpr:       as.DraftCron.Peek(),
			Enabled:        as.DraftEnable.Peek(),
			ProviderID:     as.DraftProvID.Peek(),
			ModelID:        as.DraftModel.Peek(),
			PermissionMode: as.DraftPerm.Peek(),
		}
		var created protocol.Automation
		as.sending.Run(st, "create", func(ctx context.Context) error {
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
			st.Automations = withNewest(st.Automations, created, func(a protocol.Automation) string { return a.ID })
			// Something else may be in the editor by now, or more was typed.
			if as.EditingID.Peek() == "new" && reflect.DeepEqual(as.draft(), sent) {
				loadAutomationDraft(as, created)
			}
			st.Touch(state.DomainData)
			st.PushToast(state.ToastSuccess, "Automation created", created.Name)
		})
		return
	}

	for i := range st.Automations {
		if st.Automations[i].ID == edID {
			st.Automations[i].Name = name
			st.Automations[i].Description = as.DraftDesc.Peek()
			st.Automations[i].ProjectID = as.DraftProjID.Peek()
			st.Automations[i].Prompt = as.DraftPrompt.Peek()
			st.Automations[i].CronExpr = as.DraftCron.Peek()
			st.Automations[i].Enabled = as.DraftEnable.Peek()
			st.Automations[i].ProviderID = as.DraftProvID.Peek()
			st.Automations[i].ModelID = as.DraftModel.Peek()
			st.Automations[i].PermissionMode = as.DraftPerm.Peek()
			st.Automations[i].UpdatedAt = now
			a := st.Automations[i]
			as.loaded = sent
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
			}, func(err error) {
				if err != nil {
					if as.EditingID.Peek() == a.ID {
						as.loaded = protocol.Automation{} // Still to be saved.
					}
					st.PushToast(state.ToastError, "Automation not saved", err.Error())
					return
				}
				st.PushToast(state.ToastSuccess, "Automation saved", a.Name)
			})
			st.Touch(state.DomainData)
			return
		}
	}
	// It was deleted meanwhile. What is written can still be saved as a new one.
	as.EditingID.Set("new")
	st.PushToast(state.ToastWarning, "This automation is gone", "Save again to make a new one of what is written.")
}

func toggleAutomation(st *state.AppState, as *automationsPageState, id string, enabled bool) {
	set := func(on bool) {
		if i := slices.IndexFunc(st.Automations, func(a protocol.Automation) bool { return a.ID == id }); i >= 0 {
			st.Automations[i].Enabled = on
			st.Touch(state.DomainData)
		}
		if as.EditingID.Peek() == id {
			// The next Save must not undo it.
			as.DraftEnable.Set(on)
			as.loaded.Enabled = on
		}
	}
	i := slices.IndexFunc(st.Automations, func(a protocol.Automation) bool { return a.ID == id })
	if i < 0 {
		return
	}
	was := st.Automations[i].Enabled
	set(enabled)
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodAutomationToggle, protocol.AutomationToggleParams{ID: id, Enabled: enabled}, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if i := slices.IndexFunc(st.Automations, func(a protocol.Automation) bool { return a.ID == id }); i >= 0 && st.Automations[i].Enabled == enabled {
			set(was)
		}
		st.PushToast(state.ToastError, "Automation not changed", err.Error())
	})
}

// deleteAutomation removes an automation, and brings it back if the hub
// refuses.
func deleteAutomation(st *state.AppState, as *automationsPageState, id string) {
	isIt := func(a protocol.Automation) bool { return a.ID == id }
	at := slices.IndexFunc(st.Automations, isIt)
	if at < 0 {
		return
	}
	removed := st.Automations[at]
	st.Automations = slices.DeleteFunc(slices.Clone(st.Automations), isIt)
	closeAutomation(st, as)
	st.Touch(state.DomainData)
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodAutomationDelete, protocol.IDParams{ID: id}, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if !slices.ContainsFunc(st.Automations, isIt) {
			st.Automations = slices.Insert(slices.Clone(st.Automations), min(at, len(st.Automations)), removed)
			st.Touch(state.DomainData)
		}
		st.PushToast(state.ToastError, "Delete failed", err.Error())
	})
}

func triggerAutomationRun(st *state.AppState, as *automationsPageState, a protocol.Automation) {
	var run protocol.AutomationRun
	var spawnedThread protocol.Thread
	var hasThread bool
	as.sending.Run(st, "run-"+a.ID, func(ctx context.Context) error {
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
		st.Touch(state.DomainData)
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
		st.Touch(state.DomainData)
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
	theme.Caption.Apply(ui.Text(text)).Style(style.TextColor(style.Palette.TextMuted), style.Margin(theme.Space8, 0, 0, 0))
}
