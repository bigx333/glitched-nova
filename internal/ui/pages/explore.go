package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
func (p *Pages) RenderExplore(c *ui.Context, st *state.AppState) ui.Element {
	sec := "skills"
	if p.Explore.ActiveTab == 1 {
		sec = "mcp"
	}
	return p.RenderDrive(c, st, state.Route{Kind: state.RouteDrive, Section: sec})
}

func (p *Pages) renderExploreSkillsTab(c *ui.Context, st *state.AppState, es *explorePageState) {
	pal := theme.Current(c)

	if es.RegistryScope == "" {
		es.RegistryScope = "global"
	}

	outdatedNames := outdatedSkillNames(st.SkillUpdates)

	// Skills sub-toolbar: Installed / skills.sh Directory + Auto-update + Check updates + Update all
	pageToolbar(c, "exp-skills-subbar", func() {
		ui.Row(c).Height(theme.PageBarHeight).AlignItems(ui.Stretch).Gap(theme.Space4).Margin(0, 0, 0, -theme.Space8).Shrink(0).Children(func() {
			pageTab(c, pageTabSpec{Key: "exp-sk-sub-installed", Group: "skills-sub", Label: "Installed", Count: fmt.Sprintf("%d", len(st.Skills)), Active: es.SkillsSubTab == 0, OnClick: func() {
				es.SkillsSubTab = 0
			}})
			dirCount := ""
			if len(st.SkillRegistryResults) > 0 {
				dirCount = fmt.Sprintf("%d", len(st.SkillRegistryResults))
			}
			pageTab(c, pageTabSpec{Key: "exp-sk-sub-directory", Group: "skills-sub", Label: "skills.sh Directory", Count: dirCount, Active: es.SkillsSubTab == 1, OnClick: func() {
				es.SkillsSubTab = 1
				if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
					es.RegistryAutoLoaded = true
					searchSkillsRegistry(st, es.RegistryQuery)
				}
			}})
		})

		toolbarGroup(c, func() {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Shrink(0).Padding(0, theme.Space4).Children(func() {
				theme.Small.Apply(ui.Text(c, "Auto-update skills")).TextColor(pal.TextSecondary).SingleLine()
				if ui.Switch(c.Key("exp-skills-autoupdate"), &st.Preferences.AutoUpdateSkills).Label("Toggle Auto-update skills").Changed() {
					persistPrefs(st)
				}
			})

			checkLbl := "Check updates"
			if st.SkillUpdateCheckLoading {
				checkLbl = "Checking…"
			}
			checkBtn := ghostActionButton(c, "exp-skills-check-updates", "arrow.clockwise", checkLbl, func() {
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
				updAllBtn := primaryActionButton(c, "exp-skills-update-all", "arrow.down.circle", updAllLbl, func() {
					updateInstalledSkills(st, outdatedNames, "", "")
				}).Label("Update all")
				if st.SkillUpdateBusy["__all__"] {
					updAllBtn.Disabled(true)
				}
			}
		})
	})
	hairlineH(c)

	if es.SkillsSubTab == 1 {
		renderExploreSkillsDirectory(c, st, es)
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
		theme.EmptyStateWith(c, theme.EmptyStateSpec{Icon: "sparkles", Title: "No local skills discovered", Body: "Add SKILL.md folders under .glitched-nova/skills, .agents/skills, .claude/skills, or browse skills.sh Directory.", Action: func() {
			primaryActionButton(c, "exp-sk-empty-browse", "compass", "Browse skills.sh", func() {
				es.SkillsSubTab = 1
				if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
					es.RegistryAutoLoaded = true
					searchSkillsRegistry(st, es.RegistryQuery)
				}
			})
		}})
		return
	}

	ui.Row(c.Key("exp-skills-body")).Grow(1).FillWidth().Clip().Children(func() {
		ui.Scroll(c.Key("exp-skills-list")).
			TrackScroll(&es.ListScroll).
			Width(320).
			FillHeight().
			Background(pal.Panel).
			Padding(theme.Space8).
			Shrink(0).
			Children(func() {
				for _, s := range filtered {
					sk := s
					isSel := es.SelectedSkillID == sk.ID
					_, hasUpdate := findSkillUpdate(st.SkillUpdates, sk)
					row := theme.ListRow(c, "exp-sk-"+sk.ID, theme.ListRowSpec{Height: 56, Selected: isSel, AccentBar: isSel}).
						Padding(0, theme.Space12).
						Label(sk.Name)
					row.OnClick(func() {
						es.SelectedSkillID = sk.ID
					})
					row.Children(func() {
						ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(theme.Space2).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
								rowTitle(c, sk.Name).Grow(1).MinWidth(0)
								if hasUpdate {
									theme.TonalChip(c, theme.ToneWarning, "Update available")
								}
								if !sk.Enabled {
									theme.NeutralChip(c, "Disabled")
								}
								theme.Small.Apply(ui.Text(c, formatScopeLabel(sk.Scope))).TextColor(pal.TextFaint).SingleLine()
							})
							desc := sk.Description
							if sk.AlwaysApply {
								desc = "Always apply · " + desc
							}
							theme.Small.Apply(ui.Text(c, desc)).TextColor(pal.TextMuted).SingleLine()
						})
					})
				}
			})

		hairlineV(c)

		// Right frontmatter & content viewer
		var active *protocol.Skill
		for i := range st.Skills {
			if st.Skills[i].ID == es.SelectedSkillID {
				active = &st.Skills[i]
				break
			}
		}
		if active == nil {
			theme.EmptyStateWith(c, theme.EmptyStateSpec{Icon: "sparkles", Title: "Select a skill", Body: "Inspect SKILL.md frontmatter, scope, and prompt instructions."})
			return
		}
		skID := active.ID
		activeScope := nonEmpty(active.Scope, "project")
		updInfo, hasUpd := findSkillUpdate(st.SkillUpdates, *active)

		ui.Scroll(c.Key("exp-skill-detail")).TrackScroll(&es.DetailScroll).Grow(1).Shrink(1).MinWidth(0).FillHeight().Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24).Gap(theme.Space20).Children(func() {
			ui.Row(c.Key("exp-sk-detail-hdr")).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space12).Wrap().Children(func() {
				ui.Column(c).Grow(1).Shrink(1).MinWidth(180).Gap(theme.Space4).Children(func() {
					theme.Heading.Apply(ui.Text(c, active.Name)).TextColor(pal.Text).SingleLine()
					if active.SourcePath != "" {
						theme.Mono.Apply(ui.Text(c, active.SourcePath)).TextColor(pal.TextMuted).SingleLine()
					}
				})
				ui.Row(c.Key("exp-sk-detail-actions")).AlignItems(ui.Center).Gap(theme.Space8).Shrink(0).Wrap().Children(func() {
					if hasUpd {
						updName := nonEmpty(updInfo.Name, active.Name)
						updLbl := "Update"
						if st.SkillUpdateBusy[updName] {
							updLbl = "Updating…"
						}
						updBtn := subtleActionButton(c, "exp-sk-update-one", "arrow.down.circle", updLbl, false, func() {
							updateInstalledSkills(st, []string{updName}, nonEmpty(updInfo.Scope, activeScope), active.ProjectID)
						}).Label("Update " + active.Name)
						if st.SkillUpdateBusy[updName] {
							updBtn.Disabled(true)
						}
					}

					renderThreadFilterMenu(c, "exp-sk-scope", "Scope", activeScope, func(m *ui.Menu) {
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
					primaryActionButton(c, "exp-sk-toggle", "checkmark", toggleLbl, func() {
						active.Enabled = !active.Enabled
						en := active.Enabled
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodSkillToggle, protocol.SkillToggleParams{ID: skID, Enabled: en}, nil)
						}, nil)
					})
				})
			})

			// Frontmatter metadata card
			detailSection(c, "exp-sk-frontmatter", "Frontmatter", -1, nil, func() {
				ui.Column(c).FillWidth().Children(func() {
					propRow(c, "Scope", func() {
						theme.Body.Apply(ui.Text(c, formatScopeLabel(activeScope))).TextColor(pal.TextSecondary)
					})
					propRow(c, "Status", func() {
						if active.Enabled {
							theme.Body.Apply(ui.Text(c, "Enabled")).TextColor(pal.TextSecondary)
						} else {
							theme.NeutralChip(c, "Disabled")
						}
						if hasUpd {
							theme.TonalChip(c, theme.ToneWarning, "Update available")
						}
					})
					propRow(c, "Always apply", func() {
						theme.Tabular(theme.Mono.Apply(ui.Text(c, fmt.Sprintf("%t", active.AlwaysApply)))).TextColor(pal.TextSecondary)
					})
					if len(active.Globs) > 0 {
						propRow(c, "Globs", func() {
							for _, g := range active.Globs {
								theme.Mono.Apply(ui.Text(c, g)).TextColor(pal.TextSecondary)
							}
						})
					}
					if active.Description != "" {
						propRow(c, "Description", func() {
							theme.Body.Apply(ui.Text(c, active.Description)).TextColor(pal.TextSecondary)
						})
					}
				})
			})

			// Body Markdown viewer
			detailSection(c, "exp-sk-body", "SKILL.md Instructions", -1, nil, func() {
				body := active.Content
				if strings.TrimSpace(body) == "" {
					body = "_No markdown body loaded for this skill._"
				}
				markdown.View(c.Key("exp-sk-md-"+skID), body, &p.MarkdownOpts).FillWidth()
			})
		})
	})
}

func renderExploreSkillsDirectory(c *ui.Context, st *state.AppState, es *explorePageState) {
	pal := theme.Current(c)

	if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
		es.RegistryAutoLoaded = true
		searchSkillsRegistry(st, es.RegistryQuery)
	}

	ui.Scroll(c.Key("exp-skills-dir-scroll")).
		TrackScroll(&es.RegistryScroll).
		Grow(1).
		FillWidth().
		Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24).
		Gap(theme.Space16).
		Children(func() {
			// Search + direct install + target scope bar
			ui.Column(c.Key("exp-reg-bar")).FillWidth().Gap(theme.Space12).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Wrap().Children(func() {
					ui.Column(c).Grow(1).Shrink(1).MinWidth(200).Gap(theme.Space4).Children(func() {
						theme.Title.Apply(ui.Text(c, "skills.sh Directory")).TextColor(pal.Text)
						theme.Body.Apply(ui.Text(c, "Search community skills or paste an owner/repo or https://skills.sh/... URL to install directly.")).TextColor(pal.TextSecondary)
					})
					renderThreadFilterMenu(c, "exp-reg-scope", "Scope", es.RegistryScope, func(m *ui.Menu) {
						for _, sc := range []string{"global", "project", "drive"} {
							s := sc
							if m.Item(formatScopeLabel(s)).Radio(es.RegistryScope == s).Chosen() {
								es.RegistryScope = s
							}
						}
					}, formatScopeLabel(es.RegistryScope))
				})

				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space8).Wrap().Children(func() {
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
					searchBtn := primaryActionButton(c, "exp-reg-search-btn", "magnifyingglass", searchLbl, func() {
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
					directBtn := subtleActionButton(c, "exp-reg-direct-btn", "arrow.down.circle", directLbl, false, func() {
						installDirectSkill(st, es.RegistryQuery, es.RegistryScope)
					}).Label("Direct install")
					if directBusy {
						directBtn.Disabled(true)
					}
				})
			})

			if st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
				ui.Row(c.Key("exp-reg-loading")).FillWidth().Padding(theme.Space12, 0).Gap(theme.Space8).AlignItems(ui.Center).Children(func() {
					theme.Spinner(c, theme.IconControl, pal.TextMuted)
					theme.Body.Apply(ui.Text(c, "Loading skills from skills.sh…")).TextColor(pal.TextSecondary)
				})
				return
			}

			if len(st.SkillRegistryResults) == 0 {
				theme.EmptyState(c, "compass", "No skills found", "Try another search query or paste owner/repo or a https://skills.sh/... link to install directly.", nil)
				return
			}

			ui.Row(c.Key("exp-reg-grid")).FillWidth().Wrap().Gap(theme.Space12).AlignItems(ui.Stretch).Children(func() {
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
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Children(func() {
								rowTitle(c, nonEmpty(it.Name, it.SkillID)).Grow(1).MinWidth(0)
								if it.Installs > 0 {
									theme.Tabular(theme.Small.Apply(ui.Text(c, formatCompactNumber(int64(it.Installs))+" installs"))).TextColor(pal.TextMuted).SingleLine()
								}
							})
							if it.Source != "" {
								theme.Mono.Apply(ui.Text(c, it.Source)).TextColor(pal.TextMuted).SingleLine()
							}
							if it.Description != "" {
								theme.Small.Apply(ui.Text(c, it.Description)).TextColor(pal.TextSecondary).LineHeight(1.4).MaxLines(2)
							}
							ui.Box(c).Grow(1)
							ui.Row(c).FillWidth().MinHeight(theme.SizeCompact.Height()).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Margin(theme.Space4, 0, 0, 0).Children(func() {
								if installed {
									ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
										theme.TonalChip(c, theme.ToneSuccess, "Installed")
										if it.InstalledScope != "" {
											theme.NeutralChip(c, formatScopeLabel(it.InstalledScope))
										}
									})
								} else {
									instLbl := "Install"
									if busy {
										instLbl = "Installing…"
									}
									btn := theme.Button(c, "exp-reg-install-"+itemKey, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "arrow.down.circle", Label: instLbl}).OnClick(func() {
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

func renderExploreMCPTab(c *ui.Context, st *state.AppState, es *explorePageState) {
	pal := theme.Current(c)
	ui.Scroll(c.Key("exp-mcp-scroll")).TrackScroll(&es.ListScroll).Grow(1).FillWidth().Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24).Gap(theme.Space24).Children(func() {
		// 1. Custom "Add Local MCP Server" card
		cardBox(c, "mcp-add-card").Children(func() {
			theme.Title.Apply(ui.Text(c, "Add Local MCP Server")).TextColor(pal.Text)
			ui.Row(c).FillWidth().Gap(theme.Space8).AlignItems(ui.Center).Wrap().Children(func() {
				theme.Field(c.Key("mcp-d-name"), &es.MCPDraftName, theme.FieldSpec{}).Width(220).Placeholder("Server name").Label("MCP Server name")
				theme.Segmented(c.Key("mcp-d-trans"), &es.MCPDraftTransport, "stdio", "HTTP", "SSE").Label("MCP Transport")
			})
			if es.MCPDraftTransport == 0 {
				ui.Row(c).FillWidth().Gap(theme.Space8).Children(func() {
					theme.Field(c.Key("mcp-d-cmd"), &es.MCPDraftCommand, theme.FieldSpec{Mono: true}).Width(160).Placeholder("npx").Label("MCP Command")
					theme.Field(c.Key("mcp-d-args"), &es.MCPDraftArgs, theme.FieldSpec{Mono: true}).Grow(1).Placeholder("-y @modelcontextprotocol/server-filesystem .").Label("MCP Arguments")
				})
			} else {
				theme.Field(c.Key("mcp-d-url"), &es.MCPDraftURL, theme.FieldSpec{Mono: true}).FillWidth().Placeholder("http://127.0.0.1:8080/mcp").Label("MCP Server URL")
			}
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				primaryActionButton(c, "mcp-add-btn", "plus", "Add MCP Server", func() {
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
		ui.Column(c.Key("exp-mcp-configured")).FillWidth().Gap(theme.Space4).Children(func() {
			theme.SectionLabel(c.Key("exp-mcp-configured-hdr"), theme.SectionLabelSpec{Title: "Configured local MCP servers", Count: fmt.Sprintf("%d", len(st.MCPServers))}).Padding(0)

			if len(st.MCPServers) == 0 {
				ui.Row(c.Key("exp-mcp-empty")).FillWidth().Padding(theme.Space8, 0).Children(func() {
					theme.Small.Apply(ui.Text(c, "No MCP servers configured yet. Add a custom server above or pick from the local starter templates below.")).TextColor(pal.TextMuted)
				})
			} else {
				theme.CardSurface(ui.Column(c), pal).FillWidth().Dividers(theme.HairlineWidth, pal.Hairline).Children(func() {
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
						ui.Column(c.Key("exp-mcp-row-"+sid)).
							FillWidth().
							Padding(theme.Space12, theme.Space12, theme.Space12, theme.Space16).
							Gap(theme.Space8).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space12).Children(func() {
								ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(theme.Space4).Children(func() {
									ui.Row(c).AlignItems(ui.Center).Wrap().Gap(theme.Space8).Children(func() {
										rowTitle(c, srv.Name)
										mcpStatusMark(c, nonEmpty(srv.Status, "disconnected"))
										theme.NeutralChip(c, string(srv.Transport))
										theme.Tabular(theme.Small.Apply(ui.Text(c, fmt.Sprintf("%d tools", len(srv.Tools))))).TextColor(pal.TextMuted)
									})
									cmdLine := srv.URL
									if srv.Command != "" {
										cmdLine = strings.TrimSpace(srv.Command + " " + strings.Join(srv.Args, " "))
									}
									if cmdLine != "" {
										theme.Mono.Apply(ui.Text(c, cmdLine)).TextColor(pal.TextMuted).SingleLine()
									}
								})

								ui.Row(c).AlignItems(ui.Center).Gap(theme.Space4).Shrink(0).Children(func() {
									ghostActionButton(c, "exp-mcp-probe-"+sid, "bolt", "Probe", func() {
										probeMCPServer(st, sid)
									})
									subtleActionButton(c, "exp-mcp-del-"+sid, "trash", "Delete", true, func() {
										st.MCPServers = slices.DeleteFunc(st.MCPServers, func(x protocol.MCPServer) bool { return x.ID == sid })
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodMCPDelete, protocol.IDParams{ID: sid}, nil)
										}, nil)
									})
								})
							})

							if srv.LastError != "" {
								theme.Small.Apply(ui.Text(c, srv.LastError)).TextColor(pal.DangerInk)
							}
							if len(srv.Tools) > 0 {
								ui.Row(c).FillWidth().Wrap().Gap(theme.Space4).Children(func() {
									for _, tool := range srv.Tools {
										theme.NeutralChip(c, tool.Name)
									}
								})
							}
						})
					}
					if matched == 0 {
						ui.Row(c.Key("exp-mcp-no-match")).FillWidth().Height(theme.RowHeightPage).Padding(0, theme.Space16).AlignItems(ui.Center).Children(func() {
							theme.Small.Apply(ui.Text(c, "No configured MCP servers match your search.")).TextColor(pal.TextMuted)
						})
					}
				})
			}
		})

		// 3. Starter local MCP templates
		ui.Column(c.Key("exp-mcp-templates-sec")).FillWidth().Gap(theme.Space4).Children(func() {
			theme.SectionLabel(c, theme.SectionLabelSpec{Title: "Starter local MCP templates"}).Padding(0)
			ui.Row(c.Key("exp-mcp-templates")).FillWidth().Wrap().Gap(theme.Space12).AlignItems(ui.Stretch).Children(func() {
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
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
								rowTitle(c, t.Name)
								theme.NeutralChip(c, string(t.Transport))
							})
							theme.Small.Apply(ui.Text(c, t.Description)).TextColor(pal.TextSecondary).LineHeight(1.4)
							theme.Mono.Apply(ui.Text(c, t.Command+" "+strings.Join(t.Args, " "))).TextColor(pal.TextMuted).SingleLine()
							ui.Box(c).Grow(1)
							theme.Button(c, fmt.Sprintf("exp-mcpt-add-%d", i), theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Icon: "plus", Label: "Add & Probe"}).AlignSelf(ui.Start).Margin(theme.Space4, 0, 0, 0).OnClick(func() {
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
func mcpStatusMark(c *ui.Context, status string) {
	pal := theme.Current(c)
	tone := theme.ToneNeutral
	switch status {
	case "ready":
		tone = theme.ToneSuccess
	case "error":
		theme.TonalChip(c, theme.ToneDanger, status)
		return
	case "connecting":
		tone = theme.ToneWarning
	}
	ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
		theme.Dot(c, pal.Tone(tone).Solid)
		theme.Small.Apply(ui.Text(c, status)).TextColor(pal.TextSecondary)
	})
}
