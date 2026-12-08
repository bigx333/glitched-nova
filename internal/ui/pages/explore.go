package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type starterMCPTemplate struct {
	Name        string
	Description string
	Transport   protocol.MCPTransport
	Command     string
	Args        []string
	URL         string
}

var starterMCPTemplates = []starterMCPTemplate{
	{Name: "Filesystem", Description: "Safe sandboxed read/write access to local project directories.", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-filesystem", "."}},
	{Name: "GitHub", Description: "Issues, pull requests, and repository search via local token.", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github"}},
	{Name: "Playwright", Description: "Headless browser inspection, screenshots, and UI verification.", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@playwright/mcp@latest"}},
	{Name: "PostgreSQL", Description: "Read-only schema inspection and local SQL queries.", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-postgres"}},
}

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

	// Managed pstack bundle state (rendered inside Drive -> Skills -> pstack)
	PstackEnabled    *ui.Signal[bool]
	PstackAutoUpdate *ui.Signal[bool]
	PstackRepo       *ui.Signal[string]
	PstackSource     *ui.Signal[string]
	PstackModels     *ui.Signal[string]
	PstackScroll     *ui.ScrollState
	// Model sheet visual editor: mode 0=Visual 1=Raw, budget -1=unset
	// 0=Small 1=Medium 2=Large, session hook on unless models.md turns it off.
	PstackModelsMode  *ui.Signal[int]
	PstackBudget      *ui.Signal[int]
	PstackSessionHook *ui.Signal[bool]

	pstackAutoLoadedHub string
	pstackLastRepo      string
	pstackRepoSynced    bool
	pstackLastModels    string
	pstackModelsSynced  bool

	ListScroll     *ui.ScrollState
	DetailScroll   *ui.ScrollState
	RegistryScroll *ui.ScrollState
	SearchEl       ui.Element
	RegistryEl     ui.Element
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
		PstackEnabled:     ui.NewSignal(false),
		PstackAutoUpdate:  ui.NewSignal(false),
		PstackRepo:        ui.NewSignal(""),
		PstackSource:      ui.NewSignal(""),
		PstackModels:      ui.NewSignal(""),
		PstackScroll:      ui.NewScrollState(),
		PstackModelsMode:  ui.NewSignal(0),
		PstackBudget:      ui.NewSignal(-1),
		PstackSessionHook: ui.NewSignal(true),
		ListScroll:        ui.NewScrollState(),
		DetailScroll:      ui.NewScrollState(),
		RegistryScroll:    ui.NewScrollState(),
	}
}

// formatScopeLabel returns the capitalized display label for a skill scope.
func formatScopeLabel(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "global":
		return "Global"
	case "drive":
		return "Drive"
	case "catalog":
		return "Catalog"
	case "project", "":
		return "Project"
	default:
		s := strings.TrimSpace(scope)
		return strings.ToUpper(s[:1]) + s[1:]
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

func isPstackSkill(sk protocol.Skill) bool {
	return strings.EqualFold(strings.TrimSpace(sk.Scope), "pstack")
}

func countInstalledNonPstackSkills(skills []protocol.Skill) int {
	n := 0
	for _, sk := range skills {
		if !isPstackSkill(sk) {
			n++
		}
	}
	return n
}

func skillByID(st *state.AppState, id string) (protocol.Skill, bool) {
	for _, sk := range st.Skills {
		if sk.ID == id {
			return sk, true
		}
	}
	return protocol.Skill{}, false
}

func mcpServerByID(st *state.AppState, id string) (protocol.MCPServer, bool) {
	for _, srv := range st.MCPServers {
		if srv.ID == id {
			return srv, true
		}
	}
	return protocol.MCPServer{}, false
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

	type pstackHydrateKey struct {
		hubID     string
		subTab    int
		skillsSeq int64
		prefsSeq  int64
	}
	ui.Watch(func() pstackHydrateKey {
		st.Track(state.DomainData, state.DomainConnection)
		return pstackHydrateKey{
			hubID:     st.ActiveHub.ID,
			subTab:    es.SkillsSubTab.Get(),
			skillsSeq: st.DirtyTables[protocol.TableSkills],
			prefsSeq:  st.DirtyTables[protocol.TablePreferences],
		}
	}, func(cur, prev pstackHydrateKey) {
		hubChanged := es.pstackAutoLoadedHub != cur.hubID
		if hubChanged {
			es.pstackAutoLoadedHub = cur.hubID
			es.pstackRepoSynced = false
			es.pstackModelsSynced = false
			if es.PstackSource != nil {
				es.PstackSource.Set("")
			}
			if !st.Pstack.Loaded && !st.Pstack.Loading {
				fetchPstackStatus(st, false)
			}
			return
		}
		if cur.subTab == 2 && !st.Pstack.Loaded && !st.Pstack.Loading {
			fetchPstackStatus(st, false)
			return
		}
		if (cur.skillsSeq != prev.skillsSeq || cur.prefsSeq != prev.prefsSeq) &&
			(cur.skillsSeq > 0 || cur.prefsSeq > 0) &&
			st.Pstack.Loaded && !st.Pstack.Loading &&
			!st.Pstack.ActionBusy && !st.Pstack.CheckBusy && !st.Pstack.SaveModelsBusy {
			fetchPstackStatus(st, false)
		}
	})

	outdatedNames := ui.NewMemoFunc(func() []string {
		st.Track(state.DomainData)
		return outdatedSkillNames(st.SkillUpdates)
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
					return fmt.Sprintf("%d", countInstalledNonPstackSkills(st.Skills))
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
						searchSkillsRegistry(st, es.RegistryQuery.Peek())
					}
				},
			}, pal)
			pageTab(pageTabSpec{
				Key:   "exp-sk-sub-pstack",
				Group: "skills-sub",
				Label: "pstack",
				Count: func() string {
					st.Track(state.DomainData)
					return pstackTabBadge(st.Pstack.Status)
				},
				Active: func() bool { return es.SkillsSubTab.Get() == 2 },
				OnClick: func() {
					es.SkillsSubTab.Set(2)
					if !st.Pstack.Loaded && !st.Pstack.Loading {
						fetchPstackStatus(st, false)
					}
				},
			}, pal)
		})

		ui.Show(func() bool { return es.SkillsSubTab.Get() != 2 }, func() {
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
						checkSkillUpdates(st)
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
							updateInstalledSkills(st, outdatedNames.Peek(), "", "")
						}).Label("Update all")
						if st.SkillUpdateBusy["__all__"] {
							updAllBtn.Disabled(true)
						}
					})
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
		if sub == 2 {
			renderExplorePstackTab(st, es, pal)
			return
		}

		filtered := ui.NewMemoFunc(func() []protocol.Skill {
			st.Track(state.DomainData)
			q := es.Search.Get()
			out := make([]protocol.Skill, 0, len(st.Skills))
			for _, sk := range st.Skills {
				if isPstackSkill(sk) {
					continue
				}
				if matchesQuery(q, sk.Name, sk.Description, sk.Scope, formatScopeLabel(sk.Scope), sk.SourcePath) {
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
			if sk, ok := skillByID(st, sel); !ok || isPstackSkill(sk) {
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
							searchSkillsRegistry(st, es.RegistryQuery.Peek())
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
								if s, ok := skillByID(st, skID); ok {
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
											_, hasUpdate := findSkillUpdate(st.SkillUpdates, curSkill())
											return hasUpdate
										}, func() {
											theme.TonalChip(theme.ToneWarning, "Update available")
										})
										ui.Show(func() bool { return !curSkill().Enabled }, func() {
											theme.NeutralChip("Disabled")
										})
										theme.Small.Apply(ui.Text(func() string { return formatScopeLabel(curSkill().Scope) })).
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
					if sk, ok := skillByID(st, sel); ok && !isPstackSkill(sk) {
						return sel
					}
					return ""
				}, func(selID string) {
					active, ok := skillByID(st, selID)
					if !ok {
						theme.EmptyStateWith(theme.EmptyStateSpec{Icon: "sparkles", Title: "Select a skill", Body: "Inspect SKILL.md frontmatter, scope, and prompt instructions."})
						return
					}
					skID := active.ID
					curActive := func() protocol.Skill {
						st.Track(state.DomainData)
						if s, found := skillByID(st, skID); found {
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
									updInfo, hasUpd := findSkillUpdate(st.SkillUpdates, a)
									if !hasUpd {
										return ""
									}
									updName := nonEmpty(updInfo.Name, a.Name)
									return fmt.Sprintf("%s:%t", updName, st.SkillUpdateBusy[updName])
								}, func(sig string) {
									if sig == "" {
										return
									}
									a := curActive()
									updInfo, hasUpd := findSkillUpdate(st.SkillUpdates, a)
									if !hasUpd {
										return
									}
									activeScope := nonEmpty(a.Scope, "project")
									updName := nonEmpty(updInfo.Name, a.Name)
									updLbl := "Update"
									if st.SkillUpdateBusy[updName] {
										updLbl = "Updating…"
									}
									updBtn := subtleActionButton("exp-sk-update-one", "arrow.down.circle", updLbl, false, func() {
										updateInstalledSkills(st, []string{updName}, nonEmpty(updInfo.Scope, activeScope), a.ProjectID)
									}).Label("Update " + a.Name)
									if st.SkillUpdateBusy[updName] {
										updBtn.Disabled(true)
									}
								})

								renderFilterMenu("exp-sk-scope", "Scope", func() bool { return false }, func(m *ui.Menu) {
									a := curActive()
									activeScope := nonEmpty(a.Scope, "project")
									for _, sc := range []string{"project", "global", "drive"} {
										s := sc
										m.Item(formatScopeLabel(s)).Radio(strings.EqualFold(activeScope, s)).OnClick(func() {
											for idx := range st.Skills {
												if st.Skills[idx].ID == skID {
													st.Skills[idx].Scope = s
													break
												}
											}
											st.Touch(state.DomainData)
											cur := curActive()
											params := protocol.SkillSaveParams{
												ID:          cur.ID,
												Name:        cur.Name,
												Description: cur.Description,
												Scope:       s,
												ProjectID:   cur.ProjectID,
												Globs:       cur.Globs,
												AlwaysApply: cur.AlwaysApply,
												Content:     cur.Content,
											}
											var saved protocol.Skill
											runRPC(st, func(ctx context.Context) error {
												return st.Backend.Call(ctx, protocol.MethodSkillSave, params, &saved)
											}, func(err error) {
												if err != nil {
													st.PushToast(state.ToastError, "Update skill scope failed", err.Error())
													return
												}
												for idx := range st.Skills {
													if st.Skills[idx].ID == skID {
														if saved.ID != "" {
															st.Skills[idx] = saved
														} else {
															st.Skills[idx].Scope = s
														}
														break
													}
												}
												st.Touch(state.DomainData)
												st.PushToast(state.ToastSuccess, "Skill scope updated", formatScopeLabel(s))
											})
										})
									}
								}, func() string { return formatScopeLabel(nonEmpty(curActive().Scope, "project")) }, pal)

								ui.DynamicOn(func() bool { return curActive().Enabled }, func(enabled bool) {
									toggleLbl := "Disable"
									if !enabled {
										toggleLbl = "Enable"
									}
									primaryActionButton("exp-sk-toggle", "checkmark", toggleLbl, func() {
										var next bool
										for idx := range st.Skills {
											if st.Skills[idx].ID == skID {
												st.Skills[idx].Enabled = !st.Skills[idx].Enabled
												next = st.Skills[idx].Enabled
												break
											}
										}
										st.Touch(state.DomainData)
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodSkillToggle, protocol.SkillToggleParams{ID: skID, Enabled: next}, nil)
										}, nil)
									})
								})
							})
						})

						// Frontmatter metadata card
						detailSection("exp-sk-frontmatter", "Frontmatter", -1, nil, func() {
							ui.Column().Style(style.Width(style.Fill)).Children(func() {
								propRow("Scope", func() {
									theme.Body.Apply(ui.Text(func() string {
										return formatScopeLabel(nonEmpty(curActive().Scope, "project"))
									})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
								})
								propRow("Status", func() {
									ui.Show(func() bool { return curActive().Enabled }, func() {
										theme.Body.Apply(ui.Text("Enabled")).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
									}, func() {
										theme.NeutralChip("Disabled")
									})
									ui.Show(func() bool {
										_, hasUpd := findSkillUpdate(st.SkillUpdates, curActive())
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
			searchSkillsRegistry(st, es.RegistryQuery.Peek())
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
							m.Item(formatScopeLabel(s)).Radio(es.RegistryScope.Peek() == s).OnClick(func() {
								es.RegistryScope.Set(s)
							})
						}
					}, func() string { return formatScopeLabel(es.RegistryScope.Get()) }, pal)
				})

				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
					theme.Field(es.RegistryQuery, theme.FieldSpec{}).
						Placeholder("Search skills.sh or paste owner/repo or https://skills.sh/...").
						OnSubmit(func() {
							q := es.RegistryQuery.Peek()
							if looksLikeDirectSkillRef(q) {
								installDirectSkill(st, q, es.RegistryScope.Peek())
							} else {
								searchSkillsRegistry(st, q)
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
							searchSkillsRegistry(st, es.RegistryQuery.Peek())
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
							installDirectSkill(st, es.RegistryQuery.Peek(), es.RegistryScope.Peek())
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
											installed := it.Installed || isRegistrySkillInstalled(st.Skills, it)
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
											installed := it.Installed || isRegistrySkillInstalled(st.Skills, it)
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
														theme.NeutralChip(formatScopeLabel(scope))
													}
												})
											} else {
												instLbl := "Install"
												if busy {
													instLbl = "Installing…"
												}
												btn := theme.Button("exp-reg-install-"+itemKey, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "arrow.down.circle", Label: instLbl}).OnClick(func() {
													installRegistrySkill(st, it, es.RegistryScope.Peek(), busyKey)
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

func looksLikeDirectSkillRef(raw string) bool {
	q := strings.TrimSpace(raw)
	if q == "" || strings.ContainsAny(q, " \t\n\r") {
		return false
	}
	lower := strings.ToLower(q)
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "skills.sh/") {
		return true
	}
	parts := strings.Split(q, "/")
	return len(parts) >= 2 && parts[0] != "" && parts[1] != ""
}

func activeProjectIDForScope(st *state.AppState, scope string) string {
	if strings.EqualFold(strings.TrimSpace(scope), "project") && st != nil && len(st.Projects) > 0 {
		return st.Projects[0].ID
	}
	return ""
}

func searchSkillsRegistry(st *state.AppState, query string) {
	if st == nil || st.Backend == nil || st.SkillSearchLoading {
		return
	}
	q := strings.TrimSpace(query)
	st.SkillSearchLoading = true
	st.SkillRegistryQuery = q
	st.Touch(state.DomainData)
	var res *protocol.SkillSearchResult
	runRPC(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.SkillSearch(ctx, protocol.SkillSearchParams{
			Query: q,
			Limit: 24,
		})
		return err
	}, func(err error) {
		st.SkillSearchLoading = false
		if err != nil {
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "skills.sh search failed", err.Error())
			return
		}
		if res != nil {
			st.SkillRegistryResults = res.Skills
		} else {
			st.SkillRegistryResults = nil
		}
		st.Touch(state.DomainData)
	})
}

func installRegistrySkill(st *state.AppState, item protocol.SkillRegistryItem, scope, busyKey string) {
	if st == nil || st.Backend == nil {
		return
	}
	if st.SkillInstallBusy == nil {
		st.SkillInstallBusy = make(map[string]bool)
	}
	if st.SkillInstallBusy[busyKey] {
		return
	}
	sc := nonEmpty(scope, "global")
	st.SkillInstallBusy[busyKey] = true
	st.Touch(state.DomainData)
	params := protocol.SkillInstallParams{
		Source:    item.Source,
		SkillID:   nonEmpty(item.SkillID, item.Name),
		SourceURL: item.URL,
		Scope:     sc,
		ProjectID: activeProjectIDForScope(st, sc),
	}
	var instRes *protocol.SkillInstallResult
	var listRes protocol.SkillListResult
	var listOK bool
	runRPC(st, func(ctx context.Context) error {
		var err error
		instRes, err = st.Backend.SkillInstall(ctx, params)
		if err != nil {
			return err
		}
		if lr, lerr := st.Backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		delete(st.SkillInstallBusy, busyKey)
		if err != nil {
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Install skill failed", err.Error())
			return
		}
		if listOK && len(listRes.Skills) > 0 {
			st.Skills = listRes.Skills
		} else if instRes != nil && instRes.Skill.ID != "" {
			upsertInstalledSkill(st, instRes.Skill)
		}
		for i := range st.SkillRegistryResults {
			if st.SkillRegistryResults[i].ID == item.ID && st.SkillRegistryResults[i].SkillID == item.SkillID {
				st.SkillRegistryResults[i].Installed = true
				st.SkillRegistryResults[i].InstalledScope = sc
			}
		}
		st.Touch(state.DomainData)
		st.PushToast(state.ToastSuccess, "Skill installed", fmt.Sprintf("%s (%s)", nonEmpty(item.Name, item.SkillID), formatScopeLabel(sc)))
	})
}

func installDirectSkill(st *state.AppState, rawInput, scope string) {
	if st == nil || st.Backend == nil {
		return
	}
	raw := strings.TrimSpace(rawInput)
	if !looksLikeDirectSkillRef(raw) {
		st.PushToast(state.ToastWarning, "Enter a repo or URL", "Paste owner/repo or a https://skills.sh/... URL to install directly.")
		return
	}
	if st.SkillInstallBusy == nil {
		st.SkillInstallBusy = make(map[string]bool)
	}
	if st.SkillInstallBusy["__direct__"] {
		return
	}
	sc := nonEmpty(scope, "global")
	params := protocol.SkillInstallParams{
		Scope:     sc,
		ProjectID: activeProjectIDForScope(st, sc),
	}
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://"):
		params.SourceURL = raw
	case strings.HasPrefix(lower, "skills.sh/"):
		params.SourceURL = "https://" + raw
	default:
		params.Source = raw
	}
	st.SkillInstallBusy["__direct__"] = true
	st.Touch(state.DomainData)
	var instRes *protocol.SkillInstallResult
	var listRes protocol.SkillListResult
	var listOK bool
	runRPC(st, func(ctx context.Context) error {
		var err error
		instRes, err = st.Backend.SkillInstall(ctx, params)
		if err != nil {
			return err
		}
		if lr, lerr := st.Backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		delete(st.SkillInstallBusy, "__direct__")
		if err != nil {
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Install skill failed", err.Error())
			return
		}
		if listOK && len(listRes.Skills) > 0 {
			st.Skills = listRes.Skills
		} else if instRes != nil && instRes.Skill.ID != "" {
			upsertInstalledSkill(st, instRes.Skill)
		}
		st.Touch(state.DomainData)
		installedName := raw
		if instRes != nil && instRes.Skill.Name != "" {
			installedName = instRes.Skill.Name
		}
		st.PushToast(state.ToastSuccess, "Skill installed", fmt.Sprintf("%s (%s)", installedName, formatScopeLabel(sc)))
	})
}

func checkSkillUpdates(st *state.AppState) {
	if st == nil || st.Backend == nil || st.SkillUpdateCheckLoading {
		return
	}
	st.SkillUpdateCheckLoading = true
	st.Touch(state.DomainData)
	var res *protocol.SkillCheckUpdatesResult
	runRPC(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.SkillCheckUpdates(ctx, protocol.SkillCheckUpdatesParams{})
		return err
	}, func(err error) {
		st.SkillUpdateCheckLoading = false
		if err != nil {
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Check skill updates failed", err.Error())
			return
		}
		if res != nil {
			st.SkillUpdates = res.Updates
		} else {
			st.SkillUpdates = nil
		}
		st.Touch(state.DomainData)
		outdated := outdatedSkillNames(st.SkillUpdates)
		if len(outdated) == 0 {
			st.PushToast(state.ToastSuccess, "Skills up to date", "All installed skills are current.")
		} else {
			st.PushToast(state.ToastInfo, "Skill updates available", fmt.Sprintf("%d skill(s) can be updated", len(outdated)))
		}
	})
}

func updateInstalledSkills(st *state.AppState, names []string, scope, projectID string) {
	if st == nil || st.Backend == nil || len(names) == 0 {
		return
	}
	if st.SkillUpdateBusy == nil {
		st.SkillUpdateBusy = make(map[string]bool)
	}
	busyKey := "__all__"
	if len(names) == 1 {
		busyKey = names[0]
	}
	if st.SkillUpdateBusy[busyKey] {
		return
	}
	st.SkillUpdateBusy[busyKey] = true
	st.Touch(state.DomainData)
	var res *protocol.SkillUpdateResult
	var listRes protocol.SkillListResult
	var listOK bool
	runRPC(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.SkillUpdate(ctx, protocol.SkillUpdateParams{
			Names:     names,
			Scope:     scope,
			ProjectID: projectID,
		})
		if err != nil {
			return err
		}
		if lr, lerr := st.Backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		delete(st.SkillUpdateBusy, busyKey)
		if err != nil {
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Skill update failed", err.Error())
			return
		}
		if listOK && len(listRes.Skills) > 0 {
			st.Skills = listRes.Skills
		}
		updatedSet := make(map[string]bool, len(names))
		if res != nil && len(res.Updated) > 0 {
			for _, n := range res.Updated {
				updatedSet[strings.ToLower(strings.TrimSpace(n))] = true
			}
		} else {
			for _, n := range names {
				updatedSet[strings.ToLower(strings.TrimSpace(n))] = true
			}
		}
		for i := range st.SkillUpdates {
			if updatedSet[strings.ToLower(strings.TrimSpace(st.SkillUpdates[i].Name))] ||
				updatedSet[strings.ToLower(strings.TrimSpace(st.SkillUpdates[i].SkillID))] {
				st.SkillUpdates[i].UpdateAvailable = false
			}
		}
		st.Touch(state.DomainData)
		if res != nil && len(res.Errors) > 0 {
			st.PushToast(state.ToastWarning, "Skill update completed with errors", strings.Join(res.Errors, "; "))
			return
		}
		count := len(updatedSet)
		st.PushToast(state.ToastSuccess, "Skills updated", fmt.Sprintf("Updated %d skill(s)", count))
	})
}

func upsertInstalledSkill(st *state.AppState, sk protocol.Skill) {
	for i := range st.Skills {
		if st.Skills[i].ID == sk.ID {
			st.Skills[i] = sk
			return
		}
	}
	st.Skills = append(st.Skills, sk)
}

func isRegistrySkillInstalled(skills []protocol.Skill, item protocol.SkillRegistryItem) bool {
	for _, sk := range skills {
		if (item.SkillID != "" && (strings.EqualFold(sk.ID, item.SkillID) || strings.EqualFold(sk.Name, item.SkillID))) ||
			(item.Name != "" && strings.EqualFold(sk.Name, item.Name)) {
			return true
		}
	}
	return false
}

func findSkillUpdate(updates []protocol.SkillUpdateInfo, sk protocol.Skill) (protocol.SkillUpdateInfo, bool) {
	for _, u := range updates {
		if !u.UpdateAvailable {
			continue
		}
		if (u.Name != "" && strings.EqualFold(u.Name, sk.Name)) ||
			(u.SkillID != "" && (strings.EqualFold(u.SkillID, sk.ID) || strings.EqualFold(u.SkillID, sk.Name))) {
			return u, true
		}
	}
	return protocol.SkillUpdateInfo{}, false
}

func outdatedSkillNames(updates []protocol.SkillUpdateInfo) []string {
	var out []string
	seen := make(map[string]bool)
	for _, u := range updates {
		if !u.UpdateAvailable {
			continue
		}
		name := nonEmpty(u.Name, u.SkillID)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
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

	filteredTemplates := ui.NewMemoFunc(func() []starterMCPTemplate {
		q := es.Search.Get()
		out := make([]starterMCPTemplate, 0, len(starterMCPTemplates))
		for _, tmpl := range starterMCPTemplates {
			if matchesQuery(q, tmpl.Name, tmpl.Description, tmpl.Command, strings.Join(tmpl.Args, " ")) {
				out = append(out, tmpl)
			}
		}
		return out
	}, func(a, b []starterMCPTemplate) bool {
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
					name := strings.TrimSpace(es.MCPDraftName.Peek())
					if name == "" {
						return
					}
					transports := []protocol.MCPTransport{protocol.MCPTransportStdio, protocol.MCPTransportHTTP, protocol.MCPTransportSSE}
					tIdx := es.MCPDraftTransport.Peek()
					if tIdx < 0 || tIdx >= len(transports) {
						tIdx = 0
					}
					req := protocol.MCPServer{
						Name:      name,
						Scope:     "global",
						Transport: transports[tIdx],
						Command:   strings.TrimSpace(es.MCPDraftCommand.Peek()),
						Args:      strings.Fields(es.MCPDraftArgs.Peek()),
						URL:       strings.TrimSpace(es.MCPDraftURL.Peek()),
						Enabled:   true,
						Status:    "disconnected",
					}
					var saved protocol.MCPServer
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodMCPUpsert, req, &saved)
					}, func(err error) {
						if err != nil {
							st.PushToast(state.ToastError, "Save MCP server failed", err.Error())
							return
						}
						if saved.ID == "" {
							st.PushToast(state.ToastError, "Save MCP server failed", "daemon returned empty MCP server ID")
							return
						}
						upsertMCPServerCache(st, saved)
						es.MCPDraftName.Set("")
						es.MCPDraftCommand.Set("")
						es.MCPDraftArgs.Set("")
						es.MCPDraftURL.Set("")
						st.Touch(state.DomainData)
						st.PushToast(state.ToastSuccess, "MCP server saved", saved.Name)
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
								if s, ok := mcpServerByID(st, sid); ok {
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
											probeMCPServer(st, sid)
										})
										subtleActionButton("exp-mcp-del-"+sid, "trash", "Delete", true, func() {
											st.MCPServers = slices.DeleteFunc(st.MCPServers, func(x protocol.MCPServer) bool { return x.ID == sid })
											st.Touch(state.DomainData)
											runRPC(st, func(ctx context.Context) error {
												return st.Backend.Call(ctx, protocol.MethodMCPDelete, protocol.IDParams{ID: sid}, nil)
											}, nil)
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
				ui.For(filteredTemplates.Get, func(t starterMCPTemplate) string { return t.Name }, func(t starterMCPTemplate) {
					idx := slices.IndexFunc(starterMCPTemplates, func(it starterMCPTemplate) bool { return it.Name == t.Name })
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
									req := protocol.MCPServer{
										Name:      t.Name,
										Scope:     "global",
										Transport: t.Transport,
										Command:   t.Command,
										Args:      t.Args,
										URL:       t.URL,
										Enabled:   true,
									}
									var saved protocol.MCPServer
									var probed protocol.MCPServer
									var probeErr error
									runRPC(st, func(ctx context.Context) error {
										if err := st.Backend.Call(ctx, protocol.MethodMCPUpsert, req, &saved); err != nil {
											return err
										}
										if saved.ID == "" {
											return fmt.Errorf("daemon returned empty MCP server ID")
										}
										probeErr = st.Backend.Call(ctx, protocol.MethodMCPProbe, protocol.IDParams{ID: saved.ID}, &probed)
										return nil
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, "Add MCP server failed", err.Error())
											return
										}
										result := saved
										if probeErr != nil {
											result.Status = "error"
											result.LastError = probeErr.Error()
										} else if probed.ID != "" || probed.Status != "" || probed.LastError != "" || len(probed.Tools) > 0 {
											if probed.ID == "" {
												probed.ID = saved.ID
											}
											if probed.Name == "" {
												probed.Name = saved.Name
											}
											result = probed
										}
										upsertMCPServerCache(st, result)
										st.Touch(state.DomainData)
										if result.Status == "error" || result.LastError != "" {
											st.PushToast(state.ToastError, "MCP probe failed", nonEmpty(result.LastError, result.Name))
										} else {
											st.PushToast(state.ToastSuccess, "MCP server ready", fmt.Sprintf("%s (%d tools)", result.Name, len(result.Tools)))
										}
									})
								})
						})
				})
			})
		})
	})
}

func applyThemePreset(st *state.AppState, preset theme.Preset) {
	st.ApplyThemePreset(preset)
	prefs := st.Preferences
	runRPC(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateSettings(ctx, prefs)
		return err
	}, nil)
	st.PushToast(state.ToastSuccess, "Theme applied", preset.Name)
}

func upsertMCPServerCache(st *state.AppState, srv protocol.MCPServer) {
	for i := range st.MCPServers {
		if st.MCPServers[i].ID == srv.ID {
			st.MCPServers[i] = srv
			return
		}
	}
	st.MCPServers = append(st.MCPServers, srv)
}

func probeMCPServer(st *state.AppState, sid string) {
	srvName := sid
	for i := range st.MCPServers {
		if st.MCPServers[i].ID == sid {
			st.MCPServers[i].Status = "connecting"
			st.MCPServers[i].LastError = ""
			if st.MCPServers[i].Name != "" {
				srvName = st.MCPServers[i].Name
			}
			break
		}
	}
	st.Touch(state.DomainData)
	var probed protocol.MCPServer
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMCPProbe, protocol.IDParams{ID: sid}, &probed)
	}, func(err error) {
		if err != nil {
			for i := range st.MCPServers {
				if st.MCPServers[i].ID == sid {
					st.MCPServers[i].Status = "error"
					st.MCPServers[i].LastError = err.Error()
					break
				}
			}
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "MCP probe failed", srvName+": "+err.Error())
			return
		}
		for i := range st.MCPServers {
			if st.MCPServers[i].ID == sid {
				if probed.Status != "" {
					st.MCPServers[i].Status = probed.Status
				} else if probed.LastError != "" {
					st.MCPServers[i].Status = "error"
				} else {
					st.MCPServers[i].Status = "disconnected"
				}
				st.MCPServers[i].LastError = probed.LastError
				st.MCPServers[i].Tools = probed.Tools
				if probed.Instructions != "" {
					st.MCPServers[i].Instructions = probed.Instructions
				}
				srvName = nonEmpty(st.MCPServers[i].Name, srvName)
				break
			}
		}
		st.Touch(state.DomainData)
		if probed.Status == "error" || probed.LastError != "" {
			st.PushToast(state.ToastError, "MCP probe error", srvName+": "+nonEmpty(probed.LastError, "server error"))
			return
		}
		st.PushToast(state.ToastSuccess, "MCP probed", fmt.Sprintf("%s: %s (%d tools)", srvName, nonEmpty(probed.Status, "disconnected"), len(probed.Tools)))
	})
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
