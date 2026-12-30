package pages

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type automationsPageState struct {
	state.Automations

	ListScroll   *ui.ScrollState
	EditorScroll *ui.ScrollState
	SearchEl     ui.Element
}

func newAutomationsPageState() automationsPageState {
	return automationsPageState{Automations: state.NewAutomations(), ListScroll: ui.NewScrollState(), EditorScroll: ui.NewScrollState()}
}

// RenderAutomations renders Nova's Automations page with status/project
// filters, built-in starter templates, AutomationEditor, and Run History table.
func (p *Pages) RenderAutomations(st *state.AppState, route state.Route) ui.Element {
	p.forHub(st)
	as := &p.Automations
	pal := pagePalette(st)
	st.TrackUnsaved("automations", func() []string {
		if as.Modified() {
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
						as.Leave(st, func() { as.Load(a) })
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
		as.FetchRuns(st, cur.id, true)
	})
	if cur := as.EditingID.Peek(); cur != "" {
		ui.Current().Post(func() { as.FetchRuns(st, cur, false) })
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
				as.Leave(st, func() { as.StartNew(st, state.AutomationTemplate{CronExpr: "0 9 * * 1-5"}) })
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
		return as.Filter(st.Automations)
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
					as.Leave(st, func() { as.StartNew(st, state.AutomationTemplate{CronExpr: "0 9 * * 1-5"}) })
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
				as.Leave(st, func() { as.Load(item) })
			}
			as.FetchRuns(st, item.ID, false)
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
				as.RunNow(st, item)
			}).Disabled(as.Sending.Has("run-" + item.ID))
			toggleLabel := "Pause"
			if !item.Enabled {
				toggleLabel = "Enable"
			}
			theme.Button("auto-tog-"+item.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: toggleLabel}).OnClick(func() {
				as.Toggle(st, item.ID, !item.Enabled)
			})
		})
	})
}

// runStatusMark shows a run status: a tonal chip when it failed, a dot and
// Small text otherwise.
func runStatusMark(s protocol.AutomationRunStatus) {
	tone := state.AutomationRunTone(s)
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
			for i, tmpl := range state.AutomationTemplates {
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
								as.Leave(st, func() { as.StartNew(st, t) })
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
					as.Leave(st, func() { closeAutomation(st, as) })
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
								ep, em := st.ModelSelection(as.DraftProvID.Get(), as.DraftModel.Get())
								return nonEmpty(st.ModelControlLabel(ep, em), "Default")
							}, func(m *ui.Menu) {
								ep, em := st.ModelSelection(as.DraftProvID.Peek(), as.DraftModel.Peek())
								buildGroupedModelMenu(m, st, ep, em, "", func(provID, modelID string) {
									as.DraftProvID.Set(provID)
									as.DraftModel.Set(modelID)
								})
							}, pal)
						})
						propRow("Access", func() {
							propMenu("auto-ed-perm", "Access", func() string {
								return state.AutomationPermissionLabel(as.DraftPerm.Get())
							}, func(m *ui.Menu) {
								cur := as.DraftPerm.Peek()
								for _, opt := range state.AutomationPermissions {
									mode := opt.Mode
									m.Item(opt.Label).Radio(cur == mode).OnClick(func() {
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
								as.Delete(st, delID)
								if as.EditingID.Peek() == "" {
									closeAutomation(st, as)
								}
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
											as.RunNow(st, a)
											break
										}
									}
								}).Disabled(func() bool { return as.Sending.Has("run-" + as.EditingID.Get())() })
							})
							primaryActionButton("auto-ed-save", "checkmark", "Save Automation", func() {
								as.Save(st)
							}).Disabled(as.Sending.Has("create"))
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
	ui.Watch(as.EditingID.Get, func(autoID, _ string) {
		if autoID != "" && autoID != "new" && !as.RunsFetched[autoID] && !as.RunsLoading[autoID] {
			as.FetchRuns(st, autoID, false)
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
					as.FetchRuns(st, autoID, true)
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
									as.CancelRun(st, autoID, runID)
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

// closeAutomation closes the editor. A tab that a link took to an automation
// goes back to the list, so the link leads there again.
func closeAutomation(st *state.AppState, as *automationsPageState) {
	as.EditingID.Set("")
	if st.ActiveRoute().Kind == state.RouteAutomationDetail {
		st.Navigate(state.Route{Kind: state.RouteAutomations})
	}
}

// formLabel builds the caption over a form field.
func formLabel(text string) {
	theme.Caption.Apply(ui.Text(text)).Style(style.TextColor(style.Palette.TextMuted), style.Margin(theme.Space8, 0, 0, 0))
}
