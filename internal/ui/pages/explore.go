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

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
type explorePageState struct {
	ActiveTab       int // Legacy compat: 0=Skills, 1=MCP Servers (delegates to Drive)
	SkillsSubTab    int // 0=Installed, 1=skills.sh Directory
	Search          string
	SelectedSkillID string

	// skills.sh Directory state
	RegistryQuery      string
	RegistryScope      string // "global" | "project" | "drive"
	RegistryAutoLoaded bool

	// Custom MCP server editor state (rendered inside Drive -> MCP Servers)
	MCPDraftName      string
	MCPDraftTransport int // 0=stdio, 1=http, 2=sse
	MCPDraftCommand   string
	MCPDraftArgs      string
	MCPDraftURL       string

	ListScroll     ui.ScrollState
	DetailScroll   ui.ScrollState
	RegistryScroll ui.ScrollState
	SearchHandle   ui.Handle
	RegistryHandle ui.Handle
}

func newExplorePageState() explorePageState {
	return explorePageState{
		RegistryScope: "global",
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

func (p *Pages) renderExploreSkillsTab(st *state.AppState, es *explorePageState) {
	c := ui.Current()
	pal := theme.Current()

	if es.RegistryScope == "" {
		es.RegistryScope = "global"
	}

	outdatedNames := outdatedSkillNames(st.SkillUpdates)

	// Skills sub-toolbar: Installed / skills.sh Directory + Auto-update + Check updates + Update all
	pageToolbar("exp-skills-subbar", func() {
		ui.Row().Style(style.Height(theme.PageBarHeight), style.Align(style.Stretch), style.Gap(theme.Space4), style.Margin(0, 0, 0, -theme.Space8), style.NoShrink(true)).Children(func() {
			pageTab(pageTabSpec{Key: "exp-sk-sub-installed", Group: "skills-sub", Label: "Installed", Count: fmt.Sprintf("%d", len(st.Skills)), Active: es.SkillsSubTab == 0, OnClick: func() {
				es.SkillsSubTab = 0
			}})
			dirCount := ""
			if len(st.SkillRegistryResults) > 0 {
				dirCount = fmt.Sprintf("%d", len(st.SkillRegistryResults))
			}
			pageTab(pageTabSpec{Key: "exp-sk-sub-directory", Group: "skills-sub", Label: "skills.sh Directory", Count: dirCount, Active: es.SkillsSubTab == 1, OnClick: func() {
				es.SkillsSubTab = 1
				if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
					es.RegistryAutoLoaded = true
					searchSkillsRegistry(st, es.RegistryQuery)
				}
			}})
		})

		toolbarGroup(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true), style.Padding(0, theme.Space4)).Children(func() {
				theme.Small.Apply(ui.Text("Auto-update skills")).TextColor(pal.TextSecondary).SingleLine()
				// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep st.Preferences.AutoUpdateSkills in a *ui.Signal and pass it
				// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
				// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if ui.Switch(&st.Preferences.AutoUpdateSkills).Key("exp-skills-autoupdate").Label("Toggle Auto-update skills").Changed() {
					persistPrefs(st)
				}
			})

			checkLbl := "Check updates"
			if st.SkillUpdateCheckLoading {
				checkLbl = "Checking…"
			}
			checkBtn := ghostActionButton("exp-skills-check-updates", "arrow.clockwise", checkLbl, func() {
				checkSkillUpdates(st)
			})
			if st.SkillUpdateCheckLoading {
				checkBtn.Disabled(true)
			}

			if len(outdatedNames) > 0 {
				updAllLbl := fmt.Sprintf("Update all (%d)", len(outdatedNames))
				if st.SkillUpdateBusy["__all__"] {
					updAllLbl = "Updating…"
				}
				updAllBtn := primaryActionButton("exp-skills-update-all", "arrow.down.circle", updAllLbl, func() {
					updateInstalledSkills(st, outdatedNames, "", "")
				}).Label("Update all")
				if st.SkillUpdateBusy["__all__"] {
					updAllBtn.Disabled(true)
				}
			}
		})
	})
	hairlineH()

	if es.SkillsSubTab == 1 {
		renderExploreSkillsDirectory(st, es)
		return
	}

	filtered := make([]protocol.Skill, 0, len(st.Skills))
	for _, sk := range st.Skills {
		if matchesQuery(es.Search, sk.Name, sk.Description, sk.Scope, formatScopeLabel(sk.Scope), sk.SourcePath) {
			filtered = append(filtered, sk)
		}
	}
	if es.SelectedSkillID == "" && len(filtered) > 0 {
		es.SelectedSkillID = filtered[0].ID
	}

	if len(filtered) == 0 {
		theme.EmptyStateWith(theme.EmptyStateSpec{Icon: "sparkles", Title: "No local skills discovered", Body: "Add SKILL.md folders under .glitched-nova/skills, .agents/skills, .claude/skills, or browse skills.sh Directory.", Action: func() {
			primaryActionButton("exp-sk-empty-browse", "compass", "Browse skills.sh", func() {
				es.SkillsSubTab = 1
				if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
					es.RegistryAutoLoaded = true
					searchSkillsRegistry(st, es.RegistryQuery)
				}
			})
		}})
		return
	}

	ui.Row().Key("exp-skills-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
		// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.ScrollView().Key("exp-skills-list").
			TrackScroll(&es.ListScroll).
			Style(style.Width(320), style.Height(style.Fill), style.Background(pal.Panel), style.Padding(theme.Space8), style.NoShrink(true)).
			Children(func() {
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for _, s := range filtered {
					sk := s
					isSel := es.SelectedSkillID == sk.ID
					_, hasUpdate := findSkillUpdate(st.SkillUpdates, sk)
					row := theme.ListRow("exp-sk-"+sk.ID, theme.ListRowSpec{Height: 56, Selected: isSel, AccentBar: isSel}).
						Padding(0, theme.Space12).
						Label(sk.Name)
					row.OnClick(func() {
						es.SelectedSkillID = sk.ID
					})
					row.Children(func() {
						ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
								rowTitle(sk.Name).Style(style.Grow(1), style.MinWidth(0))
								if hasUpdate {
									theme.TonalChip(theme.ToneWarning, "Update available")
								}
								if !sk.Enabled {
									theme.NeutralChip("Disabled")
								}
								theme.Small.Apply(ui.Text(formatScopeLabel(sk.Scope))).TextColor(pal.TextFaint).SingleLine()
							})
							desc := sk.Description
							if sk.AlwaysApply {
								desc = "Always apply · " + desc
							}
							theme.Small.Apply(ui.Text(desc)).TextColor(pal.TextMuted).SingleLine()
						})
					})
				}
			})

		hairlineV()

		// Right frontmatter & content viewer
		var active *protocol.Skill
		for i := range st.Skills {
			if st.Skills[i].ID == es.SelectedSkillID {
				active = &st.Skills[i]
				break
			}
		}
		if active == nil {
			theme.EmptyStateWith(theme.EmptyStateSpec{Icon: "sparkles", Title: "Select a skill", Body: "Inspect SKILL.md frontmatter, scope, and prompt instructions."})
			return
		}
		skID := active.ID
		activeScope := nonEmpty(active.Scope, "project")
		updInfo, hasUpd := findSkillUpdate(st.SkillUpdates, *active)

		ui.ScrollView().Key("exp-skill-detail").TrackScroll(&es.DetailScroll).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Height(style.Fill), style.Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space20)).Children(func() {
			ui.Row().Key("exp-sk-detail-hdr").Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(180), style.Gap(theme.Space4)).Children(func() {
					theme.Heading.Apply(ui.Text(active.Name)).TextColor(pal.Text).SingleLine()
					if active.SourcePath != "" {
						theme.Mono.Apply(ui.Text(active.SourcePath)).TextColor(pal.TextMuted).SingleLine()
					}
				})
				ui.Row().Key("exp-sk-detail-actions").Style(style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true), style.Wrap(true)).Children(func() {
					if hasUpd {
						updName := nonEmpty(updInfo.Name, active.Name)
						updLbl := "Update"
						if st.SkillUpdateBusy[updName] {
							updLbl = "Updating…"
						}
						updBtn := subtleActionButton("exp-sk-update-one", "arrow.down.circle", updLbl, false, func() {
							updateInstalledSkills(st, []string{updName}, nonEmpty(updInfo.Scope, activeScope), active.ProjectID)
						}).Label("Update " + active.Name)
						if st.SkillUpdateBusy[updName] {
							updBtn.Disabled(true)
						}
					}

					renderThreadFilterMenu("exp-sk-scope", "Scope", activeScope, func(m *ui.Menu) {
						for _, sc := range []string{"project", "global", "drive"} {
							s := sc
							if m.Item(formatScopeLabel(s)).Radio(strings.EqualFold(activeScope, s)).Chosen() {
								active.Scope = s
								params := protocol.SkillSaveParams{
									ID:          active.ID,
									Name:        active.Name,
									Description: active.Description,
									Scope:       s,
									ProjectID:   active.ProjectID,
									Globs:       active.Globs,
									AlwaysApply: active.AlwaysApply,
									Content:     active.Content,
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
									st.PushToast(state.ToastSuccess, "Skill scope updated", formatScopeLabel(s))
								})
							}
						}
					}, formatScopeLabel(activeScope))

					toggleLbl := "Disable"
					if !active.Enabled {
						toggleLbl = "Enable"
					}
					primaryActionButton("exp-sk-toggle", "checkmark", toggleLbl, func() {
						active.Enabled = !active.Enabled
						en := active.Enabled
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodSkillToggle, protocol.SkillToggleParams{ID: skID, Enabled: en}, nil)
						}, nil)
					})
				})
			})

			// Frontmatter metadata card
			detailSection("exp-sk-frontmatter", "Frontmatter", -1, nil, func() {
				ui.Column().Style(style.Width(style.Fill)).Children(func() {
					propRow("Scope", func() {
						theme.Body.Apply(ui.Text(formatScopeLabel(activeScope))).TextColor(pal.TextSecondary)
					})
					propRow("Status", func() {
						if active.Enabled {
							theme.Body.Apply(ui.Text("Enabled")).TextColor(pal.TextSecondary)
						} else {
							theme.NeutralChip("Disabled")
						}
						if hasUpd {
							theme.TonalChip(theme.ToneWarning, "Update available")
						}
					})
					propRow("Always apply", func() {
						theme.Tabular(theme.Mono.Apply(ui.Textf("%t", active.AlwaysApply))).TextColor(pal.TextSecondary)
					})
					if len(active.Globs) > 0 {
						propRow("Globs", func() {
							for _, g := range active.Globs {
								theme.Mono.Apply(ui.Text(g)).TextColor(pal.TextSecondary)
							}
						})
					}
					if active.Description != "" {
						propRow("Description", func() {
							theme.Body.Apply(ui.Text(active.Description)).TextColor(pal.TextSecondary)
						})
					}
				})
			})

			// Body Markdown viewer
			detailSection("exp-sk-body", "SKILL.md Instructions", -1, nil, func() {
				body := active.Content
				if strings.TrimSpace(body) == "" {
					body = "_No markdown body loaded for this skill._"
				}
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				markdown.View(c.Key("exp-sk-md-"+skID), body, &p.MarkdownOpts).FillWidth()
			})
		})
	})
}

func renderExploreSkillsDirectory(st *state.AppState, es *explorePageState) {
	c := ui.Current()
	pal := theme.Current()

	if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
		es.RegistryAutoLoaded = true
		searchSkillsRegistry(st, es.RegistryQuery)
	}

	ui.ScrollView().Key("exp-skills-dir-scroll").
		TrackScroll(&es.RegistryScroll).
		Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space16)).
		Children(func() {
			// Search + direct install + target scope bar
			ui.Column().Key("exp-reg-bar").Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(200), style.Gap(theme.Space4)).Children(func() {
						theme.Title.Apply(ui.Text("skills.sh Directory")).TextColor(pal.Text)
						theme.Body.Apply(ui.Text("Search community skills or paste an owner/repo or https://skills.sh/... URL to install directly.")).TextColor(pal.TextSecondary)
					})
					renderThreadFilterMenu("exp-reg-scope", "Scope", es.RegistryScope, func(m *ui.Menu) {
						for _, sc := range []string{"global", "project", "drive"} {
							s := sc
							if m.Item(formatScopeLabel(s)).Radio(es.RegistryScope == s).Chosen() {
								es.RegistryScope = s
							}
						}
					}, formatScopeLabel(es.RegistryScope))
				})

				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
					// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
					in := theme.Field(c.Key("exp-reg-query"), &es.RegistryQuery, theme.FieldSpec{}).
						Bind(&es.RegistryHandle).
						Grow(1).
						MinWidth(240).
						Placeholder("Search skills.sh or paste owner/repo or https://skills.sh/...").
						Label("Search skills.sh")
					if in.Submitted() {
						if looksLikeDirectSkillRef(es.RegistryQuery) {
							installDirectSkill(st, es.RegistryQuery, es.RegistryScope)
						} else {
							searchSkillsRegistry(st, es.RegistryQuery)
						}
					}

					searchLbl := "Search"
					if st.SkillSearchLoading {
						searchLbl = "Searching…"
					}
					searchBtn := primaryActionButton("exp-reg-search-btn", "magnifyingglass", searchLbl, func() {
						searchSkillsRegistry(st, es.RegistryQuery)
					}).Label("Search")
					if st.SkillSearchLoading {
						searchBtn.Disabled(true)
					}

					directBusy := st.SkillInstallBusy["__direct__"]
					directLbl := "Direct install"
					if directBusy {
						directLbl = "Installing…"
					}
					directBtn := subtleActionButton("exp-reg-direct-btn", "arrow.down.circle", directLbl, false, func() {
						installDirectSkill(st, es.RegistryQuery, es.RegistryScope)
					}).Label("Direct install")
					if directBusy {
						directBtn.Disabled(true)
					}
				})
			})

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
				ui.Row().Key("exp-reg-loading").Style(style.Width(style.Fill), style.Padding(theme.Space12, 0), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					theme.Spinner(theme.IconControl, pal.TextMuted)
					theme.Body.Apply(ui.Text("Loading skills from skills.sh…")).TextColor(pal.TextSecondary)
				})
				return
			}

			if len(st.SkillRegistryResults) == 0 {
				theme.EmptyState("compass", "No skills found", "Try another search query or paste owner/repo or a https://skills.sh/... link to install directly.", nil)
				return
			}

			ui.Row().Key("exp-reg-grid").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space12), style.Align(style.Stretch)).Children(func() {
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for i, item := range st.SkillRegistryResults {
					it := item
					itemKey := nonEmpty(it.ID, nonEmpty(it.SkillID, fmt.Sprintf("reg-%d", i)))
					busyKey := nonEmpty(it.Source+"/"+nonEmpty(it.SkillID, it.Name), itemKey)
					installed := it.Installed || isRegistrySkillInstalled(st.Skills, it)
					busy := st.SkillInstallBusy[busyKey]

					theme.Card(c.Key("exp-reg-card-"+itemKey)).
						Width(300).
						Padding(theme.Space12, theme.Space16).
						Gap(theme.Space6).
						Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
								rowTitle(nonEmpty(it.Name, it.SkillID)).Style(style.Grow(1), style.MinWidth(0))
								if it.Installs > 0 {
									theme.Tabular(theme.Small.Apply(ui.Text(formatCompactNumber(int64(it.Installs)) + " installs"))).TextColor(pal.TextMuted).SingleLine()
								}
							})
							if it.Source != "" {
								theme.Mono.Apply(ui.Text(it.Source)).TextColor(pal.TextMuted).SingleLine()
							}
							if it.Description != "" {
								theme.Small.Apply(ui.Text(it.Description)).TextColor(pal.TextSecondary).LineHeight(1.4).MaxLines(2)
							}
							ui.Box().Style(style.Grow(1))
							// TODO(mygo 1.0): .MinHeight(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.MinHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Row().Style(style.Width(style.Fill), style.MinHeight(theme.SizeCompact.Height()), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Margin(theme.Space4, 0, 0, 0)).Children(func() {
								if installed {
									ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
										theme.TonalChip(theme.ToneSuccess, "Installed")
										if it.InstalledScope != "" {
											theme.NeutralChip(formatScopeLabel(it.InstalledScope))
										}
									})
								} else {
									instLbl := "Install"
									if busy {
										instLbl = "Installing…"
									}
									btn := theme.Button("exp-reg-install-"+itemKey, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "arrow.down.circle", Label: instLbl}).OnClick(func() {
										installRegistrySkill(st, it, es.RegistryScope, busyKey)
									}).Label("Install " + nonEmpty(it.Name, it.SkillID))
									if busy {
										btn.Disabled(true)
									}
								}
							})
						})
				}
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
			st.PushToast(state.ToastError, "skills.sh search failed", err.Error())
			return
		}
		if res != nil {
			st.SkillRegistryResults = res.Skills
		} else {
			st.SkillRegistryResults = nil
		}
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
			st.PushToast(state.ToastError, "Install skill failed", err.Error())
			return
		}
		if listOK && len(listRes.Skills) > 0 {
			st.Skills = listRes.Skills
		} else if instRes != nil && instRes.Skill.ID != "" {
			upsertInstalledSkill(st, instRes.Skill)
		}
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
	var res *protocol.SkillCheckUpdatesResult
	runRPC(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.SkillCheckUpdates(ctx, protocol.SkillCheckUpdatesParams{})
		return err
	}, func(err error) {
		st.SkillUpdateCheckLoading = false
		if err != nil {
			st.PushToast(state.ToastError, "Check skill updates failed", err.Error())
			return
		}
		if res != nil {
			st.SkillUpdates = res.Updates
		} else {
			st.SkillUpdates = nil
		}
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

func renderExploreMCPTab(st *state.AppState, es *explorePageState) {
	c := ui.Current()
	pal := theme.Current()
	ui.ScrollView().Key("exp-mcp-scroll").TrackScroll(&es.ListScroll).Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space24)).Children(func() {
		// 1. Custom "Add Local MCP Server" card
		cardBox("mcp-add-card").Children(func() {
			theme.Title.Apply(ui.Text("Add Local MCP Server")).TextColor(pal.Text)
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.Field(c.Key("mcp-d-name"), &es.MCPDraftName, theme.FieldSpec{}).Width(220).Placeholder("Server name").Label("MCP Server name")
				theme.Segmented(c.Key("mcp-d-trans"), &es.MCPDraftTransport, "stdio", "HTTP", "SSE").Label("MCP Transport")
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if es.MCPDraftTransport == 0 {
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8)).Children(func() {
					theme.Field(c.Key("mcp-d-cmd"), &es.MCPDraftCommand, theme.FieldSpec{Mono: true}).Width(160).Placeholder("npx").Label("MCP Command")
					theme.Field(c.Key("mcp-d-args"), &es.MCPDraftArgs, theme.FieldSpec{Mono: true}).Grow(1).Placeholder("-y @modelcontextprotocol/server-filesystem .").Label("MCP Arguments")
				})
			} else {
				theme.Field(c.Key("mcp-d-url"), &es.MCPDraftURL, theme.FieldSpec{Mono: true}).FillWidth().Placeholder("http://127.0.0.1:8080/mcp").Label("MCP Server URL")
			}
			ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
				primaryActionButton("mcp-add-btn", "plus", "Add MCP Server", func() {
					name := strings.TrimSpace(es.MCPDraftName)
					if name == "" {
						return
					}
					transports := []protocol.MCPTransport{protocol.MCPTransportStdio, protocol.MCPTransportHTTP, protocol.MCPTransportSSE}
					tIdx := es.MCPDraftTransport
					if tIdx < 0 || tIdx >= len(transports) {
						tIdx = 0
					}
					req := protocol.MCPServer{
						Name:      name,
						Scope:     "global",
						Transport: transports[tIdx],
						Command:   strings.TrimSpace(es.MCPDraftCommand),
						Args:      strings.Fields(es.MCPDraftArgs),
						URL:       strings.TrimSpace(es.MCPDraftURL),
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
						es.MCPDraftName = ""
						es.MCPDraftCommand = ""
						es.MCPDraftArgs = ""
						es.MCPDraftURL = ""
						st.PushToast(state.ToastSuccess, "MCP server saved", saved.Name)
					})
				})
			})
		})

		// 2. Configured local MCP servers list
		ui.Column().Key("exp-mcp-configured").Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
			theme.SectionLabel(c.Key("exp-mcp-configured-hdr"), theme.SectionLabelSpec{Title: "Configured local MCP servers", Count: fmt.Sprintf("%d", len(st.MCPServers))}).Padding(0)

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if len(st.MCPServers) == 0 {
				ui.Row().Key("exp-mcp-empty").Style(style.Width(style.Fill), style.Padding(theme.Space8, 0)).Children(func() {
					theme.Small.Apply(ui.Text("No MCP servers configured yet. Add a custom server above or pick from the local starter templates below.")).TextColor(pal.TextMuted)
				})
			} else {
				theme.CardSurface(ui.Column(), pal).FillWidth().Dividers(theme.HairlineWidth, pal.Hairline).Children(func() {
					matched := 0
					for i := range st.MCPServers {
						srv := &st.MCPServers[i]
						toolNames := make([]string, 0, len(srv.Tools))
						for _, t := range srv.Tools {
							toolNames = append(toolNames, t.Name)
						}
						if !matchesQuery(es.Search, srv.Name, srv.Command, strings.Join(srv.Args, " "), srv.URL, string(srv.Transport), strings.Join(toolNames, " ")) {
							continue
						}
						matched++
						sid := srv.ID
						ui.Column().Key("exp-mcp-row-"+sid).
							Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space12, theme.Space12, theme.Space16), style.Gap(theme.Space8)).Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12)).Children(func() {
								ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space4)).Children(func() {
									ui.Row().Style(style.Align(style.Center), style.Wrap(true), style.Gap(theme.Space8)).Children(func() {
										rowTitle(srv.Name)
										mcpStatusMark(nonEmpty(srv.Status, "disconnected"))
										theme.NeutralChip(string(srv.Transport))
										theme.Tabular(theme.Small.Apply(ui.Textf("%d tools", len(srv.Tools)))).TextColor(pal.TextMuted)
									})
									cmdLine := srv.URL
									if srv.Command != "" {
										cmdLine = strings.TrimSpace(srv.Command + " " + strings.Join(srv.Args, " "))
									}
									if cmdLine != "" {
										theme.Mono.Apply(ui.Text(cmdLine)).TextColor(pal.TextMuted).SingleLine()
									}
								})

								ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
									ghostActionButton("exp-mcp-probe-"+sid, "bolt", "Probe", func() {
										probeMCPServer(st, sid)
									})
									subtleActionButton("exp-mcp-del-"+sid, "trash", "Delete", true, func() {
										st.MCPServers = slices.DeleteFunc(st.MCPServers, func(x protocol.MCPServer) bool { return x.ID == sid })
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodMCPDelete, protocol.IDParams{ID: sid}, nil)
										}, nil)
									})
								})
							})

							if srv.LastError != "" {
								theme.Small.Apply(ui.Text(srv.LastError)).TextColor(pal.DangerInk)
							}
							if len(srv.Tools) > 0 {
								ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space4)).Children(func() {
									for _, tool := range srv.Tools {
										theme.NeutralChip(tool.Name)
									}
								})
							}
						})
					}
					if matched == 0 {
						ui.Row().Key("exp-mcp-no-match").Style(style.Width(style.Fill), style.Height(theme.RowHeightPage), style.Padding(0, theme.Space16), style.Align(style.Center)).Children(func() {
							theme.Small.Apply(ui.Text("No configured MCP servers match your search.")).TextColor(pal.TextMuted)
						})
					}
				})
			}
		})

		// 3. Starter local MCP templates
		ui.Column().Key("exp-mcp-templates-sec").Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Starter local MCP templates"}).Padding(0)
			ui.Row().Key("exp-mcp-templates").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(theme.Space12), style.Align(style.Stretch)).Children(func() {
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for i, tmpl := range starterMCPTemplates {
					if !matchesQuery(es.Search, tmpl.Name, tmpl.Description, tmpl.Command, strings.Join(tmpl.Args, " ")) {
						continue
					}
					t := tmpl
					theme.Card(c.Key(fmt.Sprintf("exp-mcpt-%d", i))).
						Width(260).
						Padding(theme.Space12).
						Gap(theme.Space6).
						Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
								rowTitle(t.Name)
								theme.NeutralChip(string(t.Transport))
							})
							theme.Small.Apply(ui.Text(t.Description)).TextColor(pal.TextSecondary).LineHeight(1.4)
							theme.Mono.Apply(ui.Text(t.Command + " " + strings.Join(t.Args, " "))).TextColor(pal.TextMuted).SingleLine()
							ui.Box().Style(style.Grow(1))
							theme.Button(fmt.Sprintf("exp-mcpt-add-%d", i), theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "plus", Label: "Add & Probe"}).AlignSelf(style.Start).Margin(theme.Space4, 0, 0, 0).OnClick(func() {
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
									if result.Status == "error" || result.LastError != "" {
										st.PushToast(state.ToastError, "MCP probe failed", nonEmpty(result.LastError, result.Name))
									} else {
										st.PushToast(state.ToastSuccess, "MCP server ready", fmt.Sprintf("%s (%d tools)", result.Name, len(result.Tools)))
									}
								})
							})
						})
				}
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
		if probed.Status == "error" || probed.LastError != "" {
			st.PushToast(state.ToastError, "MCP probe error", srvName+": "+nonEmpty(probed.LastError, "server error"))
			return
		}
		st.PushToast(state.ToastSuccess, "MCP probed", fmt.Sprintf("%s: %s (%d tools)", srvName, nonEmpty(probed.Status, "disconnected"), len(probed.Tools)))
	})
}

// mcpStatusMark shows an MCP server status: a tonal chip on error, a dot and
// Small text otherwise.
func mcpStatusMark(status string) {
	pal := theme.Current()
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
		theme.Dot(pal.Tone(tone).Solid)
		theme.Small.Apply(ui.Text(status)).TextColor(pal.TextSecondary)
	})
}
