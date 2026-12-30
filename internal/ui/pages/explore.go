package pages

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type explorePageState struct {
	ActiveTab       int // Legacy compat: 0=Skills, 1=MCP Servers (delegates to Drive)
	SkillsSubTab    *ui.Signal[int]
	Search          *ui.Signal[string]
	SelectedSkillID *ui.Signal[string]

	// skills.sh Directory state
	RegistryQuery      *ui.Signal[string]
	RegistryScope      *ui.Signal[string] // "global" | "project" | "drive"
	RegistryAutoLoaded bool

	// Custom MCP server editor state (rendered inside Drive -> MCP Servers)
	MCPDraftName      *ui.Signal[string]
	MCPDraftTransport *ui.Signal[int] // 0=stdio, 1=http, 2=sse
	MCPDraftCommand   *ui.Signal[string]
	MCPDraftArgs      *ui.Signal[string]
	MCPDraftURL       *ui.Signal[string]

	autoUpdateSkills *ui.Signal[bool]

	ListScroll     *ui.ScrollState
	DetailScroll   *ui.ScrollState
	RegistryScroll *ui.ScrollState
	SearchEl       ui.Element
	RegistryEl     ui.Element

	sending state.InFlight
}

func newExplorePageState() explorePageState {
	return explorePageState{
		SkillsSubTab:      ui.NewSignal(0),
		Search:            ui.NewSignal(""),
		SelectedSkillID:   ui.NewSignal(""),
		RegistryQuery:     ui.NewSignal(""),
		RegistryScope:     ui.NewSignal("global"),
		MCPDraftName:      ui.NewSignal(""),
		MCPDraftTransport: ui.NewSignal(0),
		MCPDraftCommand:   ui.NewSignal(""),
		MCPDraftArgs:      ui.NewSignal(""),
		MCPDraftURL:       ui.NewSignal(""),
		autoUpdateSkills:  ui.NewSignal(false),
		ListScroll:        ui.NewScrollState(),
		DetailScroll:      ui.NewScrollState(),
		RegistryScroll:    ui.NewScrollState(),
	}
}

// RenderExplore delegates legacy RouteExplore navigation to the unified Drive
// page (Skills tab, or MCP Servers when Explore.ActiveTab == 1 for backward
// compatibility). Themes live exclusively in Settings -> Appearance.
func (p *Pages) RenderExplore(st *state.AppState) ui.Element {
	sec := "skills"
	if p.Explore.ActiveTab == 1 {
		sec = "mcp"
	}
	return p.RenderDrive(st, state.Route{Kind: state.RouteDrive, Section: sec})
}

func (p *Pages) renderExploreSkillsTab(st *state.AppState, es *explorePageState, pal *ui.Memo[theme.Palette]) {
	ui.Watch(func() bool {
		st.Track(state.DomainData)
		return st.Preferences.AutoUpdateSkills
	}, func(v, _ bool) {
		if es.autoUpdateSkills.Peek() != v {
			es.autoUpdateSkills.Set(v)
		}
	})

	outdatedNames := ui.NewMemoFunc(func() []string {
		st.Track(state.DomainData)
		return state.OutdatedSkills(st.SkillUpdates)
	}, slices.Equal)

	// Skills sub-toolbar: Installed / skills.sh Directory + Auto-update + Check updates + Update all
	pageToolbar("exp-skills-subbar", pal, func() {
		ui.Row().Style(style.Height(theme.PageBarHeight), style.Align(style.Stretch), style.Gap(theme.Space4), style.Margin(0, 0, 0, -theme.Space8), style.NoShrink(true)).Children(func() {
			pageTab(pageTabSpec{
				Key:   "exp-sk-sub-installed",
				Group: "skills-sub",
				Label: "Installed",
				Count: func() string {
					st.Track(state.DomainData)
					return fmt.Sprintf("%d", len(st.Skills))
				},
				Active:  func() bool { return es.SkillsSubTab.Get() == 0 },
				OnClick: func() { es.SkillsSubTab.Set(0) },
			}, pal)
			pageTab(pageTabSpec{
				Key:   "exp-sk-sub-directory",
				Group: "skills-sub",
				Label: "skills.sh Directory",
				Count: func() string {
					st.Track(state.DomainData)
					if len(st.SkillRegistryResults) > 0 {
						return fmt.Sprintf("%d", len(st.SkillRegistryResults))
					}
					return ""
				},
				Active: func() bool { return es.SkillsSubTab.Get() == 1 },
				OnClick: func() {
					es.SkillsSubTab.Set(1)
					if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
						es.RegistryAutoLoaded = true
						st.SearchSkills(es.RegistryQuery.Peek())
					}
				},
			}, pal)
		})

		toolbarGroup(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true), style.Padding(0, theme.Space4)).Children(func() {
					theme.Small.Apply(ui.Text("Auto-update skills")).
						Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.SingleLine(true))
					ui.Switch(es.autoUpdateSkills, "").
						Key("exp-skills-autoupdate").
						Label("Toggle Auto-update skills").
						OnChange(func() {
							st.Preferences.AutoUpdateSkills = es.autoUpdateSkills.Peek()
							st.Touch(state.DomainData)
							persistPrefs(st)
						})
				})

				ui.DynamicOn(func() bool {
					st.Track(state.DomainData)
					return st.SkillUpdateCheckLoading
				}, func(loading bool) {
					checkLbl := "Check updates"
					if loading {
						checkLbl = "Checking…"
					}
					checkBtn := ghostActionButton("exp-skills-check-updates", "arrow.clockwise", checkLbl, func() {
						st.CheckSkillUpdates()
					})
					if loading {
						checkBtn.Disabled(true)
					}
				})

				ui.Show(func() bool { return len(outdatedNames.Get()) > 0 }, func() {
					ui.DynamicOn(func() string {
						st.Track(state.DomainData)
						names := outdatedNames.Get()
						busy := st.SkillUpdateBusy["__all__"]
						return fmt.Sprintf("%d:%t", len(names), busy)
					}, func(_ string) {
						names := outdatedNames.Peek()
						updAllLbl := fmt.Sprintf("Update all (%d)", len(names))
						if st.SkillUpdateBusy["__all__"] {
							updAllLbl = "Updating…"
						}
						updAllBtn := primaryActionButton("exp-skills-update-all", "arrow.down.circle", updAllLbl, func() {
							st.UpdateSkills(outdatedNames.Peek(), "", "", "__all__")
						}).Label("Update all")
						if st.SkillUpdateBusy["__all__"] {
							updAllBtn.Disabled(true)
						}
					})
				})
		})
	})
	hairlineH()

	ui.DynamicOn(es.SkillsSubTab.Get, func(sub int) {
		if sub == 1 {
			renderExploreSkillsDirectory(st, es, pal)
			return
		}

		filtered := ui.NewMemoFunc(func() []protocol.Skill {
			st.Track(state.DomainData)
			q := es.Search.Get()
			out := make([]protocol.Skill, 0, len(st.Skills))
			for _, sk := range st.Skills {
				if matchesQuery(q, sk.Name, sk.Description, sk.Scope, state.SkillScopeLabel(sk.Scope), sk.SourcePath) {
					out = append(out, sk)
				}
			}
			return out
		}, func(a, b []protocol.Skill) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if a[i].ID != b[i].ID {
					return false
				}
			}
			return true
		})

		ui.Watch(func() string {
			list := filtered.Get()
			sel := es.SelectedSkillID.Get()
			if len(list) == 0 {
				return ""
			}
			if sel == "" {
				return list[0].ID
			}
			if _, ok := st.SkillByID(sel); !ok {
				return list[0].ID
			}
			return ""
		}, func(pick, _ string) {
			if pick != "" && es.SelectedSkillID.Peek() != pick {
				es.SelectedSkillID.Set(pick)
			}
		})

		ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
			theme.EmptyStateWith(theme.EmptyStateSpec{
				Icon:  "sparkles",
				Title: "No local skills discovered",
				Body:  "Add SKILL.md folders under .glitched-nova/skills, .agents/skills, .claude/skills, or browse skills.sh Directory.",
				Action: func() {
					primaryActionButton("exp-sk-empty-browse", "compass", "Browse skills.sh", func() {
						es.SkillsSubTab.Set(1)
						if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
							es.RegistryAutoLoaded = true
							st.SearchSkills(es.RegistryQuery.Peek())
						}
					})
				},
			})
		}, func() {
			isSelected := ui.NewSelector(es.SelectedSkillID)

			ui.Row().Key("exp-skills-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
				ui.ScrollView().Key("exp-skills-list").
					TrackScroll(es.ListScroll).
					Style(style.Width(320), style.Height(style.Fill), style.Background(func() style.Color { return pal.Get().Panel }), style.Padding(theme.Space8), style.NoShrink(true)).
					Children(func() {
						ui.For(filtered.Get, func(sk protocol.Skill) string { return sk.ID }, func(sk protocol.Skill) {
							skID := sk.ID
							curSkill := func() protocol.Skill {
								st.Track(state.DomainData)
								if s, ok := st.SkillByID(skID); ok {
									return s
								}
								return sk
							}
							row := ui.ButtonBase().Key("exp-sk-"+skID).
								Label(sk.Name).
								Style(
									style.Width(style.Fill),
									style.Height(56),
									style.Padding(0, theme.Space12),
									style.Gap(theme.Space8),
									style.Align(style.Center),
									style.Justify(style.Start),
									style.Radius(theme.RowRadius),
									style.Cursor(style.CursorPointer),
									style.NoShrink(true),
									theme.HoverFade,
									style.Dynamic(func() style.Attr {
										cp := pal.Get()
										if isSelected.Is(skID) {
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
									if ui.Untrack(func() bool { return isSelected.Is(skID) }) {
										barH := max(r.H-16, min(r.H, 12))
										pt.Fill(ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: 2, H: barH}, style.Palette.Accent, 1)
									}
								})
							row.OnClick(func() {
								es.SelectedSkillID.Set(skID)
							})
							row.Children(func() {
								ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
									ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
										theme.BodyStrong.Apply(ui.Text(func() string { return curSkill().Name })).
											Style(style.TextColor(style.Palette.Text), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
										ui.Show(func() bool {
											_, hasUpdate := state.FindSkillUpdate(st.SkillUpdates, curSkill())
											return hasUpdate
										}, func() {
											theme.TonalChip(theme.ToneWarning, "Update available")
										})
										ui.Show(func() bool { return !curSkill().Enabled }, func() {
											theme.NeutralChip("Disabled")
										})
										theme.Small.Apply(ui.Text(func() string { return state.SkillScopeLabel(curSkill().Scope) })).
											Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.SingleLine(true))
									})
									theme.Small.Apply(ui.Text(func() string {
										s := curSkill()
										if s.AlwaysApply {
											return "Always apply · " + s.Description
										}
										return s.Description
									})).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
								})
							})
						})
					})

				hairlineV()

				// Right frontmatter & content viewer
				ui.DynamicOn(func() string {
					st.Track(state.DomainData)
					sel := es.SelectedSkillID.Get()
					if _, ok := st.SkillByID(sel); ok {
						return sel
					}
					return ""
				}, func(selID string) {
					active, ok := st.SkillByID(selID)
					if !ok {
						theme.EmptyStateWith(theme.EmptyStateSpec{Icon: "sparkles", Title: "Select a skill", Body: "Inspect SKILL.md frontmatter, scope, and prompt instructions."})
						return
					}
					skID := active.ID
					curActive := func() protocol.Skill {
						st.Track(state.DomainData)
						if s, found := st.SkillByID(skID); found {
							return s
						}
						return active
					}

					ui.ScrollView().Key("exp-skill-detail").TrackScroll(es.DetailScroll).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Height(style.Fill), style.Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space20)).Children(func() {
						ui.Row().Key("exp-sk-detail-hdr").Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(180), style.Gap(theme.Space4)).Children(func() {
								theme.Heading.Apply(ui.Text(func() string { return curActive().Name })).
									Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
								ui.Show(func() bool { return curActive().SourcePath != "" }, func() {
									theme.Mono.Apply(ui.Text(func() string { return curActive().SourcePath })).
										Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
								})
							})
							ui.Row().Key("exp-sk-detail-actions").Style(style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true), style.Wrap(true)).Children(func() {
								ui.DynamicOn(func() string {
									a := curActive()
									updInfo, hasUpd := state.FindSkillUpdate(st.SkillUpdates, a)
									if !hasUpd {
										return ""
									}
									updName := nonEmpty(updInfo.Name, a.Name)
									return fmt.Sprintf("%s:%t", updName, st.SkillUpdateBusy[state.SkillUpdateKey(updInfo, a)])
								}, func(sig string) {
									if sig == "" {
										return
									}
									a := curActive()
									updInfo, hasUpd := state.FindSkillUpdate(st.SkillUpdates, a)
									if !hasUpd {
										return
									}
									activeScope := nonEmpty(a.Scope, "project")
									updName := nonEmpty(updInfo.Name, a.Name)
									updLbl := "Update"
									busyKey := state.SkillUpdateKey(updInfo, a)
									if st.SkillUpdateBusy[busyKey] {
										updLbl = "Updating…"
									}
									updBtn := subtleActionButton("exp-sk-update-one", "arrow.down.circle", updLbl, false, func() {
										st.UpdateSkills([]string{updName}, nonEmpty(updInfo.Scope, activeScope), a.ProjectID, busyKey)
									}).Label("Update " + a.Name)
									if st.SkillUpdateBusy[busyKey] {
										updBtn.Disabled(true)
									}
								})

								renderFilterMenu("exp-sk-scope", "Scope", func() bool { return false }, func(m *ui.Menu) {
									a := curActive()
									activeScope := nonEmpty(a.Scope, "project")
									for _, sc := range []string{"project", "global", "drive"} {
										s := sc
										m.Item(state.SkillScopeLabel(s)).Radio(strings.EqualFold(activeScope, s)).OnClick(func() {
											st.SetSkillScope(skID, s)
										})
									}
								}, func() string { return state.SkillScopeLabel(nonEmpty(curActive().Scope, "project")) }, pal)

								ui.DynamicOn(func() bool { return curActive().Enabled }, func(enabled bool) {
									toggleLbl := "Disable"
									if !enabled {
										toggleLbl = "Enable"
									}
									primaryActionButton("exp-sk-toggle", "checkmark", toggleLbl, func() {
										st.ToggleSkill(skID)
									})
								})
							})
						})

						// Frontmatter metadata card
						detailSection("exp-sk-frontmatter", "Frontmatter", -1, nil, func() {
							ui.Column().Style(style.Width(style.Fill)).Children(func() {
								propRow("Scope", func() {
									theme.Body.Apply(ui.Text(func() string {
										return state.SkillScopeLabel(nonEmpty(curActive().Scope, "project"))
									})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
								})
								propRow("Status", func() {
									ui.Show(func() bool { return curActive().Enabled }, func() {
										theme.Body.Apply(ui.Text("Enabled")).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
									}, func() {
										theme.NeutralChip("Disabled")
									})
									ui.Show(func() bool {
										_, hasUpd := state.FindSkillUpdate(st.SkillUpdates, curActive())
										return hasUpd
									}, func() {
										theme.TonalChip(theme.ToneWarning, "Update available")
									})
								})
								propRow("Always apply", func() {
									theme.Tabular(theme.Mono.Apply(ui.Text(func() string {
										return fmt.Sprintf("%t", curActive().AlwaysApply)
									}))).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
								})
								ui.Show(func() bool { return len(curActive().Globs) > 0 }, func() {
									propRow("Globs", func() {
										ui.Dynamic(func() {
											for _, g := range curActive().Globs {
												theme.Mono.Apply(ui.Text(g)).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
											}
										})
									})
								})
								ui.Show(func() bool { return curActive().Description != "" }, func() {
									propRow("Description", func() {
										theme.Body.Apply(ui.Text(func() string { return curActive().Description })).
											Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
									})
								})
							})
						})

						// Body Markdown viewer
						detailSection("exp-sk-body", "SKILL.md Instructions", -1, nil, func() {
							markdown.View(func() string {
								body := curActive().Content
								if strings.TrimSpace(body) == "" {
									return "_No markdown body loaded for this skill._"
								}
								return body
							}, &p.MarkdownOpts).Key("exp-sk-md-" + skID).Style(style.Width(style.Fill))
						})
					})
				})
			})
		})
	})
}

func renderExploreSkillsDirectory(st *state.AppState, es *explorePageState, pal *ui.Memo[theme.Palette]) {
	ui.Watch(func() int {
		return es.SkillsSubTab.Get()
	}, func(sub, _ int) {
		if sub == 1 && !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
			es.RegistryAutoLoaded = true
			st.SearchSkills(es.RegistryQuery.Peek())
		}
	})

	ui.ScrollView().Key("exp-skills-dir-scroll").
		TrackScroll(es.RegistryScroll).
		Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space16)).
		Children(func() {
			// Search + direct install + target scope bar
			ui.Column().Key("exp-reg-bar").Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(200), style.Gap(theme.Space4)).Children(func() {
						theme.Title.Apply(ui.Text("skills.sh Directory")).Style(style.TextColor(style.Palette.Text))
						theme.Body.Apply(ui.Text("Search community skills or paste an owner/repo or https://skills.sh/... URL to install directly.")).
							Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
					})
					renderThreadFilterMenu("exp-reg-scope", "Scope", es.RegistryScope, func(m *ui.Menu) {
						for _, sc := range []string{"global", "project", "drive"} {
							s := sc
							m.Item(state.SkillScopeLabel(s)).Radio(es.RegistryScope.Peek() == s).OnClick(func() {
								es.RegistryScope.Set(s)
							})
						}
					}, func() string { return state.SkillScopeLabel(es.RegistryScope.Get()) }, pal)
				})

				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
					theme.Field(es.RegistryQuery, theme.FieldSpec{}).
						Placeholder("Search skills.sh or paste owner/repo or https://skills.sh/...").
						OnSubmit(func() {
							q := es.RegistryQuery.Peek()
							if state.IsSkillRef(q) {
								st.InstallSkillFrom(q, es.RegistryScope.Peek())
							} else {
								st.SearchSkills(q)
							}
						}).
						Ref(&es.RegistryEl).
						Key("exp-reg-query").
						Label("Search skills.sh").
						Style(style.Grow(1), style.MinWidth(240))

					ui.DynamicOn(func() bool {
						st.Track(state.DomainData)
						return st.SkillSearchLoading
					}, func(loading bool) {
						searchLbl := "Search"
						if loading {
							searchLbl = "Searching…"
						}
						searchBtn := primaryActionButton("exp-reg-search-btn", "magnifyingglass", searchLbl, func() {
							st.SearchSkills(es.RegistryQuery.Peek())
						}).Label("Search")
						if loading {
							searchBtn.Disabled(true)
						}
					})

					ui.DynamicOn(func() bool {
						st.Track(state.DomainData)
						return st.SkillInstallBusy["__direct__"]
					}, func(directBusy bool) {
						directLbl := "Direct install"
						if directBusy {
							directLbl = "Installing…"
						}
						directBtn := subtleActionButton("exp-reg-direct-btn", "arrow.down.circle", directLbl, false, func() {
							st.InstallSkillFrom(es.RegistryQuery.Peek(), es.RegistryScope.Peek())
						}).Label("Direct install")
						if directBusy {
							directBtn.Disabled(true)
						}
					})
				})
			})

			ui.Show(func() bool {
				st.Track(state.DomainData)
				return st.SkillSearchLoading && len(st.SkillRegistryResults) == 0
			}, func() {
				ui.Row().Key("exp-reg-loading").Style(style.Width(style.Fill), style.Padding(theme.Space12, 0), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					theme.Spinner(theme.IconControl, style.Palette.TextMuted)
					theme.Body.Apply(ui.Text("Loading skills from skills.sh…")).
						Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
				})
			}, func() {
				ui.Show(func() bool {
					st.Track(state.DomainData)
					return len(st.SkillRegistryResults) == 0
				}, func() {
					theme.EmptyState("compass", "No skills found", "Try another search query or paste owner/repo or a https://skills.sh/... link to install directly.", nil)
				}, func() {
					ui.Row().Key("exp-reg-grid").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space12), style.Align(style.Stretch)).Children(func() {
						ui.For(func() []protocol.SkillRegistryItem {
							st.Track(state.DomainData)
							return slices.Clone(st.SkillRegistryResults)
						}, func(it protocol.SkillRegistryItem) string {
							return nonEmpty(it.ID, nonEmpty(it.SkillID, it.Source+"/"+it.Name))
						}, func(it protocol.SkillRegistryItem) {
							itemKey := nonEmpty(it.ID, nonEmpty(it.SkillID, it.Source+"-"+it.Name))
							busyKey := nonEmpty(it.Source+"/"+nonEmpty(it.SkillID, it.Name), itemKey)

							theme.Card().
								Key("exp-reg-card-"+itemKey).
								Style(style.Width(300), style.Padding(theme.Space12, theme.Space16), style.Gap(theme.Space6)).
								Children(func() {
									ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
										rowTitle(nonEmpty(it.Name, it.SkillID)).Style(style.Grow(1), style.MinWidth(0))
										if it.Installs > 0 {
											theme.Tabular(theme.Small.Apply(ui.Text(formatCompactNumber(int64(it.Installs))+" installs"))).
												Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
										}
									})
									if it.Source != "" {
										theme.Mono.Apply(ui.Text(it.Source)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
									}
									if it.Description != "" {
										theme.Small.Apply(ui.Text(it.Description)).
											Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.LineHeight(1.4), style.MaxLines(2))
									}
									ui.Box().Style(style.Grow(1))
									ui.Row().Style(style.Width(style.Fill), style.MinHeight(theme.SizeCompact.Height()), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Margin(theme.Space4, 0, 0, 0)).Children(func() {
										ui.DynamicOn(func() string {
											st.Track(state.DomainData)
											installed := it.Installed || state.SkillInstalled(st.Skills, it)
											busy := st.SkillInstallBusy[busyKey]
											scope := it.InstalledScope
											for _, res := range st.SkillRegistryResults {
												if res.ID == it.ID && res.SkillID == it.SkillID {
													installed = installed || res.Installed
													if res.InstalledScope != "" {
														scope = res.InstalledScope
													}
													break
												}
											}
											return fmt.Sprintf("%t:%t:%s", installed, busy, scope)
										}, func(_ string) {
											installed := it.Installed || state.SkillInstalled(st.Skills, it)
											scope := it.InstalledScope
											for _, res := range st.SkillRegistryResults {
												if res.ID == it.ID && res.SkillID == it.SkillID {
													installed = installed || res.Installed
													if res.InstalledScope != "" {
														scope = res.InstalledScope
													}
													break
												}
											}
											busy := st.SkillInstallBusy[busyKey]
											if installed {
												ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
													theme.TonalChip(theme.ToneSuccess, "Installed")
													if scope != "" {
														theme.NeutralChip(state.SkillScopeLabel(scope))
													}
												})
											} else {
												instLbl := "Install"
												if busy {
													instLbl = "Installing…"
												}
												btn := theme.Button("exp-reg-install-"+itemKey, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "arrow.down.circle", Label: instLbl}).OnClick(func() {
													st.InstallSkill(it, es.RegistryScope.Peek(), busyKey)
												}).Label("Install " + nonEmpty(it.Name, it.SkillID))
												if busy {
													btn.Disabled(true)
												}
											}
										})
									})
								})
						})
					})
				})
			})
		})
}

func renderExploreMCPTab(st *state.AppState, es *explorePageState, pal *ui.Memo[theme.Palette]) {
	filteredMCP := ui.NewMemoFunc(func() []protocol.MCPServer {
		st.Track(state.DomainData)
		q := es.Search.Get()
		out := make([]protocol.MCPServer, 0, len(st.MCPServers))
		for _, srv := range st.MCPServers {
			toolNames := make([]string, 0, len(srv.Tools))
			for _, t := range srv.Tools {
				toolNames = append(toolNames, t.Name)
			}
			if matchesQuery(q, srv.Name, srv.Command, strings.Join(srv.Args, " "), srv.URL, string(srv.Transport), strings.Join(toolNames, " ")) {
				out = append(out, srv)
			}
		}
		return out
	}, func(a, b []protocol.MCPServer) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i].ID != b[i].ID {
				return false
			}
		}
		return true
	})

	filteredTemplates := ui.NewMemoFunc(func() []state.MCPTemplate {
		q := es.Search.Get()
		out := make([]state.MCPTemplate, 0, len(state.MCPTemplates))
		for _, tmpl := range state.MCPTemplates {
			if matchesQuery(q, tmpl.Name, tmpl.Description, tmpl.Command, strings.Join(tmpl.Args, " ")) {
				out = append(out, tmpl)
			}
		}
		return out
	}, func(a, b []state.MCPTemplate) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i].Name != b[i].Name {
				return false
			}
		}
		return true
	})

	ui.ScrollView().Key("exp-mcp-scroll").TrackScroll(es.ListScroll).Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space24)).Children(func() {
		// 1. Custom "Add Local MCP Server" card
		cardBox("mcp-add-card").Children(func() {
			theme.Title.Apply(ui.Text("Add Local MCP Server")).Style(style.TextColor(style.Palette.Text))
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				theme.Field(es.MCPDraftName, theme.FieldSpec{}).
					Placeholder("Server name").
					Key("mcp-d-name").
					Label("MCP Server name").
					Style(style.Width(220))
				theme.Segmented(es.MCPDraftTransport, "stdio", "HTTP", "SSE").
					Key("mcp-d-trans").
					Label("MCP Transport")
			})
			ui.Show(func() bool { return es.MCPDraftTransport.Get() == 0 }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8)).Children(func() {
					theme.Field(es.MCPDraftCommand, theme.FieldSpec{Mono: true}).
						Placeholder("npx").
						Key("mcp-d-cmd").
						Label("MCP Command").
						Style(style.Width(160))
					theme.Field(es.MCPDraftArgs, theme.FieldSpec{Mono: true}).
						Placeholder("-y @modelcontextprotocol/server-filesystem .").
						Key("mcp-d-args").
						Label("MCP Arguments").
						Style(style.Grow(1))
				})
			}, func() {
				theme.Field(es.MCPDraftURL, theme.FieldSpec{Mono: true}).
					Placeholder("http://127.0.0.1:8080/mcp").
					Key("mcp-d-url").
					Label("MCP Server URL").
					Style(style.Width(style.Fill))
			})
			ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
				primaryActionButton("mcp-add-btn", "plus", "Add MCP Server", func() {
					st.AddMCPServer(state.MCPDraft{
						Name: es.MCPDraftName.Peek(), Transport: es.MCPDraftTransport.Peek(),
						Command: es.MCPDraftCommand.Peek(), Args: es.MCPDraftArgs.Peek(), URL: es.MCPDraftURL.Peek(),
					}, func() {
						es.MCPDraftName.Set("")
						es.MCPDraftCommand.Set("")
						es.MCPDraftArgs.Set("")
						es.MCPDraftURL.Set("")
					})
				})
			})
		})

		// 2. Configured local MCP servers list
		ui.Column().Key("exp-mcp-configured").Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
			ui.DynamicOn(func() int {
				st.Track(state.DomainData)
				return len(st.MCPServers)
			}, func(n int) {
				theme.SectionLabel(theme.SectionLabelSpec{Title: "Configured local MCP servers", Count: fmt.Sprintf("%d", n)}).
					Key("exp-mcp-configured-hdr").
					Style(style.Padding(0))
			})

			ui.Show(func() bool {
				st.Track(state.DomainData)
				return len(st.MCPServers) == 0
			}, func() {
				ui.Row().Key("exp-mcp-empty").Style(style.Width(style.Fill), style.Padding(theme.Space8, 0)).Children(func() {
					theme.Small.Apply(ui.Text("No MCP servers configured yet. Add a custom server above or pick from the local starter templates below.")).
						Style(style.TextColor(style.Palette.TextMuted))
				})
			}, func() {
				el := theme.CardSurface(ui.Column(), theme.Palette{}).Style(style.Width(style.Fill))
				el.Children(func() {
					ui.Show(func() bool { return len(filteredMCP.Get()) == 0 }, func() {
						ui.Row().Key("exp-mcp-no-match").Style(style.Width(style.Fill), style.Height(theme.RowHeightPage), style.Padding(0, theme.Space16), style.Align(style.Center)).Children(func() {
							theme.Small.Apply(ui.Text("No configured MCP servers match your search.")).Style(style.TextColor(style.Palette.TextMuted))
						})
					}, func() {
						ui.For(filteredMCP.Get, func(srv protocol.MCPServer) string { return srv.ID }, func(srv protocol.MCPServer) {
							sid := srv.ID
							curSrv := func() protocol.MCPServer {
								st.Track(state.DomainData)
								if s, ok := st.MCPServerByID(sid); ok {
									return s
								}
								return srv
							}
							ui.Column().Key("exp-mcp-row-"+sid).
								Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space12, theme.Space12, theme.Space16), style.Gap(theme.Space8)).Children(func() {
								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12)).Children(func() {
									ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space4)).Children(func() {
										ui.Row().Style(style.Align(style.Center), style.Wrap(true), style.Gap(theme.Space8)).Children(func() {
											theme.BodyStrong.Apply(ui.Text(func() string { return curSrv().Name })).
												Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
											ui.DynamicOn(func() string { return nonEmpty(curSrv().Status, "disconnected") }, func(status string) {
												mcpStatusMark(status, pal)
											})
											ui.DynamicOn(func() string { return string(curSrv().Transport) }, func(tr string) {
												theme.NeutralChip(tr)
											})
											theme.Tabular(theme.Small.Apply(ui.Text(func() string {
												return fmt.Sprintf("%d tools", len(curSrv().Tools))
											}))).Style(style.TextColor(style.Palette.TextMuted))
										})
										ui.Show(func() bool {
											s := curSrv()
											return s.URL != "" || s.Command != ""
										}, func() {
											theme.Mono.Apply(ui.Text(func() string {
												s := curSrv()
												if s.Command != "" {
													return strings.TrimSpace(s.Command + " " + strings.Join(s.Args, " "))
												}
												return s.URL
											})).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
										})
									})

									ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
										ghostActionButton("exp-mcp-probe-"+sid, "bolt", "Probe", func() {
											st.ProbeMCPServer(sid)
										})
										subtleActionButton("exp-mcp-del-"+sid, "trash", "Delete", true, func() {
											st.Confirm(fmt.Sprintf("Delete MCP server %q?", curSrv().Name), "Its command or address, headers and variables, keys included, are deleted too.", "Delete", func() {
												st.DeleteMCPServer(sid)
											})
										})
									})
								})

								ui.Show(func() bool { return curSrv().LastError != "" }, func() {
									theme.Small.Apply(ui.Text(func() string { return curSrv().LastError })).
										Style(style.TextColor(func() style.Color { return pal.Get().DangerInk }))
								})
								ui.Show(func() bool { return len(curSrv().Tools) > 0 }, func() {
									ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space4)).Children(func() {
										ui.For(func() []protocol.MCPTool {
											return curSrv().Tools
										}, func(t protocol.MCPTool) string {
											return t.Name
										}, func(tool protocol.MCPTool) {
											theme.NeutralChip(tool.Name)
										})
									})
								})
							})
						})
					})
				})
				ui.Effect(func() {
					el.Dividers(style.Rule{Width: theme.HairlineWidth, Color: pal.Get().Hairline})
				})
			})
		})

		// 3. Starter local MCP templates
		ui.Column().Key("exp-mcp-templates-sec").Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Starter local MCP templates"}).Style(style.Padding(0))
			ui.Row().Key("exp-mcp-templates").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space12), style.Align(style.Stretch)).Children(func() {
				ui.For(filteredTemplates.Get, func(t state.MCPTemplate) string { return t.Name }, func(t state.MCPTemplate) {
					idx := slices.IndexFunc(state.MCPTemplates, func(it state.MCPTemplate) bool { return it.Name == t.Name })
					theme.Card().
						Key(fmt.Sprintf("exp-mcpt-%d", idx)).
						Style(style.Width(260), style.Padding(theme.Space12), style.Gap(theme.Space6)).
						Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
								rowTitle(t.Name)
								theme.NeutralChip(string(t.Transport))
							})
							theme.Small.Apply(ui.Text(t.Description)).
								Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.LineHeight(1.4))
							theme.Mono.Apply(ui.Text(t.Command+" "+strings.Join(t.Args, " "))).
								Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
							ui.Box().Style(style.Grow(1))
							theme.Button(fmt.Sprintf("exp-mcpt-add-%d", idx), theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "plus", Label: "Add & Probe"}).
								Style(style.AlignSelf(style.Start), style.Margin(theme.Space4, 0, 0, 0)).
								OnClick(func() {
									st.AddMCPTemplate(&es.sending, t)
								}).Disabled(es.sending.Has("template-" + t.Name))
						})
				})
			})
		})
	})
}

func applyThemePreset(st *state.AppState, preset theme.Preset) {
	st.ApplyThemePreset(preset)
	st.SavePreferences(st.Preferences)
	st.PushToast(state.ToastSuccess, "Theme applied", preset.Name)
}

// mcpStatusMark shows an MCP server status: a tonal chip on error, a dot and
// Small text otherwise.
func mcpStatusMark(status string, pal *ui.Memo[theme.Palette]) {
	tone := theme.ToneNeutral
	switch status {
	case "ready":
		tone = theme.ToneSuccess
	case "error":
		theme.TonalChip(theme.ToneDanger, status)
		return
	case "connecting":
		tone = theme.ToneWarning
	}
	ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
		ui.DynamicOn(func() style.Color { return pal.Get().Tone(tone).Solid }, func(c style.Color) {
			theme.Dot(c)
		})
		theme.Small.Apply(ui.Text(status)).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
	})
}

