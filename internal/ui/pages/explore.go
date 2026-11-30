package pages

import (
	"context"
	"fmt"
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
	ActiveTab       int // 0=Skills, 1=MCP Servers, 2=Themes
	SkillsSubTab    int // 0=Installed, 1=skills.sh Directory
	Search          string
	SelectedSkillID string

	// skills.sh Directory state
	RegistryQuery      string
	RegistryScope      string // "global" | "project" | "drive"
	RegistryAutoLoaded bool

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

// RenderExplore renders Nova's local Explore hub with 3 tabs: Skills,
// MCP Servers, and Themes gallery with live palette previews & Apply buttons.
func (p *Pages) RenderExplore(c *ui.Context, st *state.AppState) ui.Element {
	es := &p.Explore

	root := pageShell(c, "page-explore")
	root.Children(func() {
		pageToolbar(c, "explore-toolbar", func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				tabButton(c, "exp-tab-skills", "sparkles", fmt.Sprintf("Skills (%d)", len(st.Skills)), es.ActiveTab == 0, func() {
					es.ActiveTab = 0
				})
				tabButton(c, "exp-tab-mcp", "bolt", fmt.Sprintf("MCP Servers (%d)", len(st.MCPServers)), es.ActiveTab == 1, func() {
					es.ActiveTab = 1
				})
				tabButton(c, "exp-tab-themes", "paintbrush", "Themes", es.ActiveTab == 2, func() {
					es.ActiveTab = 2
				})
			})

			ui.TextInput(c.Key("exp-search"), &es.Search).
				Bind(&es.SearchHandle).
				Placeholder("Search skills, MCP servers, themes...").
				Width(240).
				Height(30).
				Padding(0, 10)
		})

		switch es.ActiveTab {
		case 1:
			renderExploreMCPTab(c, st, es)
		case 2:
			p.renderExploreThemesTab(c, st, es)
		default:
			p.renderExploreSkillsTab(c, st, es)
		}
	})

	return root
}

func (p *Pages) renderExploreSkillsTab(c *ui.Context, st *state.AppState, es *explorePageState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)

	if es.RegistryScope == "" {
		es.RegistryScope = "global"
	}

	outdatedNames := outdatedSkillNames(st.SkillUpdates)

	// Skills sub-toolbar: Installed / skills.sh Directory + Auto-update + Check updates + Update all
	ui.Row(c.Key("exp-skills-subbar")).
		FillWidth().
		Padding(8, 16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10).
		Wrap().
		Background(pal.Panel).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
				filterChip(c, "exp-sk-sub-installed", "Installed", len(st.Skills), es.SkillsSubTab == 0, func() {
					es.SkillsSubTab = 0
				})
				dirCount := -1
				if len(st.SkillRegistryResults) > 0 {
					dirCount = len(st.SkillRegistryResults)
				}
				filterChip(c, "exp-sk-sub-directory", "skills.sh Directory", dirCount, es.SkillsSubTab == 1, func() {
					es.SkillsSubTab = 1
					if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
						es.RegistryAutoLoaded = true
						searchSkillsRegistry(st, es.RegistryQuery)
					}
				})
			})

			ui.Row(c).AlignItems(ui.Center).Gap(10).Shrink(0).Wrap().Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					ui.Text(c, "Auto-update skills").FontSize(12).TextColor(tk.Muted1).SingleLine()
					if ui.Switch(c.Key("exp-skills-autoupdate"), &st.Preferences.AutoUpdateSkills).Label("Toggle Auto-update skills").Changed() {
						persistPrefs(st)
					}
				})

				checkLbl := "Check updates"
				if st.SkillUpdateCheckLoading {
					checkLbl = "Checking…"
				}
				checkBtn := subtleActionButton(c, "exp-skills-check-updates", "arrow.clockwise", checkLbl, false, func() {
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
	hairlineH(c, tk)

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
		theme.EmptyState(c, "sparkles", "No local skills discovered", "Add SKILL.md folders under .agents/skills, .claude/skills, or browse skills.sh Directory.", func() {
			primaryActionButton(c, "exp-sk-empty-browse", "compass", "Browse skills.sh", func() {
				es.SkillsSubTab = 1
				if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
					es.RegistryAutoLoaded = true
					searchSkillsRegistry(st, es.RegistryQuery)
				}
			})
		})
		return
	}

	ui.Row(c.Key("exp-skills-body")).Grow(1).FillWidth().Clip().Children(func() {
		ui.Scroll(c.Key("exp-skills-list")).
			TrackScroll(&es.ListScroll).
			Width(340).
			FillHeight().
			Background(tk.Section).
			Padding(12).
			Gap(8).
			Shrink(0).
			Children(func() {
				for _, s := range filtered {
					sk := s
					isSel := es.SelectedSkillID == sk.ID
					_, hasUpdate := findSkillUpdate(st.SkillUpdates, sk)
					row := applyCardChrome(
						ui.ButtonBase(c.Key("exp-sk-"+sk.ID)).
							FillWidth().
							Padding(10, 12).
							Label(sk.Name),
						tk,
					)
					if isSel {
						row.Border(1, pal.Accent.Alpha(0.55))
					} else if row.Hovered() {
						row.Background(tk.CardHover)
					}
					row.OnClick(func() {
						es.SelectedSkillID = sk.ID
					})
					row.Children(func() {
						ui.Column(c).FillWidth().Gap(4).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(6).Children(func() {
								ui.Text(c, sk.Name).FontSize(13).FontWeight(500).TextColor(pal.Text).SingleLine().Grow(1).Shrink(1).MinWidth(0)
								theme.Badge(c, formatScopeLabel(sk.Scope), tk.Info, pal.InfoSoft)
							})
							if sk.Description != "" {
								ui.Text(c, sk.Description).FontSize(11.5).TextColor(tk.Muted1).SingleLine()
							}
							ui.Row(c).AlignItems(ui.Center).Wrap().Gap(6).Children(func() {
								if sk.Enabled {
									theme.Badge(c, "Enabled", tk.Success, pal.SuccessSoft)
								} else {
									theme.Badge(c, "Disabled", tk.Muted1, tk.Secondary)
								}
								if sk.AlwaysApply {
									theme.Badge(c, "Always apply", tk.PrimaryInk, pal.AccentSoft)
								}
								if hasUpdate {
									theme.Badge(c, "Update available", pal.Warning, pal.WarningSoft)
								}
							})
						})
					})
				}
			})

		hairlineV(c, tk)

		// Right frontmatter & content viewer
		var active *protocol.Skill
		for i := range st.Skills {
			if st.Skills[i].ID == es.SelectedSkillID {
				active = &st.Skills[i]
				break
			}
		}
		if active == nil {
			theme.EmptyState(c, "sparkles", "Select a skill", "Inspect SKILL.md frontmatter, scope, and prompt instructions.", nil)
			return
		}
		skID := active.ID
		activeScope := nonEmpty(active.Scope, "project")
		updInfo, hasUpd := findSkillUpdate(st.SkillUpdates, *active)

		ui.Scroll(c.Key("exp-skill-detail")).TrackScroll(&es.DetailScroll).Grow(1).Shrink(1).MinWidth(0).FillHeight().Padding(16, 20, 16, 16).Gap(12).Children(func() {
			ui.Row(c.Key("exp-sk-detail-hdr")).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(12).Wrap().Children(func() {
				ui.Column(c).Grow(1).Shrink(1).MinWidth(180).Gap(3).Children(func() {
					ui.Text(c, active.Name).FontSize(16).Bold().TextColor(pal.Text).SingleLine()
					if active.SourcePath != "" {
						ui.Text(c, active.SourcePath).FontSize(11.5).Font("monospace").TextColor(pal.TextMuted).SingleLine()
					}
				})
				ui.Row(c.Key("exp-sk-detail-actions")).AlignItems(ui.Center).Gap(8).Shrink(0).Wrap().Children(func() {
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
			cardBox(c, "exp-sk-frontmatter").Children(func() {
				ui.Text(c, "Frontmatter").FontSize(12).Bold().TextColor(pal.TextMuted)
				ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
					theme.Badge(c, "Scope: "+formatScopeLabel(activeScope), pal.TextSecondary, pal.Panel)
					if active.AlwaysApply {
						theme.Badge(c, "alwaysApply: true", pal.Accent, pal.AccentSoft)
					}
					if hasUpd {
						theme.Badge(c, "Update available", pal.Warning, pal.WarningSoft)
					}
					for _, g := range active.Globs {
						theme.Badge(c, "glob: "+g, pal.Info, pal.InfoSoft)
					}
				})
				if active.Description != "" {
					ui.Text(c, active.Description).FontSize(12.5).TextColor(pal.TextSecondary)
				}
			})

			// Body Markdown viewer
			cardBox(c, "exp-sk-body").Children(func() {
				ui.Text(c, "SKILL.md Instructions").FontSize(12).Bold().TextColor(pal.TextMuted)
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
	tk := novaStyle(pal)

	if !es.RegistryAutoLoaded && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
		es.RegistryAutoLoaded = true
		searchSkillsRegistry(st, es.RegistryQuery)
	}

	ui.Scroll(c.Key("exp-skills-dir-scroll")).
		TrackScroll(&es.RegistryScroll).
		Grow(1).
		FillWidth().
		Padding(16).
		Gap(14).
		Children(func() {
			// Search + direct install + target scope bar
			cardBox(c, "exp-reg-bar").Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Wrap().Children(func() {
					ui.Column(c).Grow(1).Shrink(1).MinWidth(200).Gap(2).Children(func() {
						ui.Text(c, "skills.sh Directory").FontSize(14).FontWeight(600).TextColor(pal.Text)
						ui.Text(c, "Search community skills or paste an owner/repo or https://skills.sh/... URL to install directly.").FontSize(12).TextColor(tk.Muted1)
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

				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
					in := ui.TextInput(c.Key("exp-reg-query"), &es.RegistryQuery).
						Bind(&es.RegistryHandle).
						Grow(1).
						MinWidth(240).
						Height(30).
						Padding(0, 10).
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
				cardBox(c, "exp-reg-loading").Children(func() {
					ui.Text(c, "Loading skills from skills.sh…").FontSize(12.5).TextColor(tk.Muted1)
				})
				return
			}

			if len(st.SkillRegistryResults) == 0 {
				theme.EmptyState(c, "compass", "No skills found", "Try another search query or paste owner/repo or a https://skills.sh/... link to install directly.", nil)
				return
			}

			ui.Row(c.Key("exp-reg-grid")).FillWidth().Wrap().Gap(12).Children(func() {
				for i, item := range st.SkillRegistryResults {
					it := item
					itemKey := nonEmpty(it.ID, nonEmpty(it.SkillID, fmt.Sprintf("reg-%d", i)))
					busyKey := nonEmpty(it.Source+"/"+nonEmpty(it.SkillID, it.Name), itemKey)
					installed := it.Installed || isRegistrySkillInstalled(st.Skills, it)
					busy := st.SkillInstallBusy[busyKey]

					applyCardChrome(
						ui.Column(c.Key("exp-reg-card-"+itemKey)).
							Width(300).
							Padding(14).
							Gap(8),
						tk,
					).Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
							ui.Text(c, nonEmpty(it.Name, it.SkillID)).FontSize(13.5).FontWeight(600).TextColor(pal.Text).SingleLine().Grow(1).Shrink(1).MinWidth(0)
							if it.Installs > 0 {
								theme.Badge(c, formatCompactNumber(int64(it.Installs))+" installs", tk.Muted1, tk.Secondary)
							}
						})
						if it.Source != "" {
							ui.Text(c, it.Source).FontSize(11.5).Font("monospace").TextColor(tk.Muted2).SingleLine()
						}
						if it.Description != "" {
							ui.Text(c, it.Description).FontSize(12).TextColor(tk.Muted1).MaxLines(2)
						}
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
							if installed {
								ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
									theme.Badge(c, "Installed", tk.Success, pal.SuccessSoft)
									if it.InstalledScope != "" {
										theme.Badge(c, formatScopeLabel(it.InstalledScope), tk.Info, pal.InfoSoft)
									}
								})
							} else {
								instLbl := "Install"
								if busy {
									instLbl = "Installing…"
								}
								btn := primaryActionButton(c, "exp-reg-install-"+itemKey, "arrow.down.circle", instLbl, func() {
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
	tk := novaStyle(pal)
	ui.Scroll(c.Key("exp-mcp-scroll")).TrackScroll(&es.ListScroll).Grow(1).FillWidth().Padding(16).Gap(16).Children(func() {
		sectionGroupBar(c, "exp-mcp-configured-hdr", "Configured local MCP servers", len(st.MCPServers), pal.Accent, func() {
			subtleActionButton(c, "exp-mcp-settings", "gearshape", "Manage in Settings", false, func() {
				st.Navigate(state.Route{Kind: state.RouteSettings, Section: "mcp"})
			})
		})

		if len(st.MCPServers) == 0 {
			cardBox(c, "exp-mcp-empty").Children(func() {
				ui.Text(c, "No MCP servers configured yet. Add one from the local starter templates below.").FontSize(12.5).TextColor(tk.Muted1)
			})
		} else {
			for i := range st.MCPServers {
				srv := &st.MCPServers[i]
				if !matchesQuery(es.Search, srv.Name, srv.Command, srv.URL, string(srv.Transport)) {
					continue
				}
				sid := srv.ID
				applyCardChrome(
					ui.Row(c.Key("exp-mcp-row-"+sid)).
						FillWidth().
						Padding(12, 14).
						AlignItems(ui.Center).
						Justify(ui.SpaceBetween).
						Gap(10),
					tk,
				).Children(func() {
					ui.Column(c).Grow(1).Gap(3).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Text(c, srv.Name).FontSize(13.5).FontWeight(500).TextColor(pal.Text)
							theme.Badge(c, string(srv.Transport), tk.Info, pal.InfoSoft)
							stFg, stBg := mcpStatusColors(pal, srv.Status)
							theme.Badge(c, nonEmpty(srv.Status, "disconnected"), stFg, stBg)
							theme.Badge(c, fmt.Sprintf("%d tools", len(srv.Tools)), tk.Muted1, tk.Secondary)
						})
						cmdLine := srv.URL
						if srv.Command != "" {
							cmdLine = srv.Command + " " + strings.Join(srv.Args, " ")
						}
						ui.Text(c, cmdLine).FontSize(11.5).Font("monospace").TextColor(tk.Muted1).SingleLine()
						if srv.LastError != "" {
							ui.Text(c, srv.LastError).FontSize(11).TextColor(tk.Destructive).SingleLine()
						}
					})

					ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
						subtleActionButton(c, "exp-mcp-probe-"+sid, "bolt", "Probe", false, func() {
							probeMCPServer(st, sid)
						})
					})
				})
			}
		}

		novaSectionHeading(c, "Starter local MCP templates", nil)
		ui.Row(c.Key("exp-mcp-templates")).FillWidth().Wrap().Gap(10).Children(func() {
			for i, tmpl := range starterMCPTemplates {
				if !matchesQuery(es.Search, tmpl.Name, tmpl.Description, tmpl.Command) {
					continue
				}
				t := tmpl
				applyCardChrome(
					ui.Column(c.Key(fmt.Sprintf("exp-mcpt-%d", i))).
						Width(260).
						Padding(14).
						Gap(8),
					tk,
				).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, t.Name).FontSize(13.5).FontWeight(500).TextColor(pal.Text)
						theme.Badge(c, string(t.Transport), tk.Muted1, tk.Secondary)
					})
					ui.Text(c, t.Description).FontSize(12).TextColor(tk.Muted1)
					ui.Text(c, t.Command+" "+strings.Join(t.Args, " ")).FontSize(11).Font("monospace").TextColor(tk.Muted2).SingleLine()
					primaryActionButton(c, fmt.Sprintf("exp-mcpt-add-%d", i), "plus", "Add & Probe", func() {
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
}

func (p *Pages) renderExploreThemesTab(c *ui.Context, st *state.AppState, es *explorePageState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	activePresetID := st.ActiveThemePresetID()
	ui.Scroll(c.Key("exp-themes-scroll")).TrackScroll(&es.ListScroll).Grow(1).FillWidth().Padding(16).Gap(14).Children(func() {
		novaSectionHeading(c, "Color theme gallery", nil)
		ui.Row(c.Key("exp-themes-grid")).FillWidth().Wrap().Gap(12).Children(func() {
			for _, tp := range theme.BuiltInPresets {
				if !matchesQuery(es.Search, tp.Name, tp.Appearance, tp.Tagline) {
					continue
				}
				preset := tp
				isActive := strings.EqualFold(activePresetID, preset.ID)
				accentCol := parseColorOr(preset.AccentHex, pal.Accent)
				surfCol := parseColorOr(preset.SurfaceHex, pal.Surface)
				bgCol := parseColorOr(preset.BgHex, pal.Panel)

				card := applyCardChrome(
					ui.Column(c.Key("exp-theme-"+preset.ID)).
						Width(260).
						Padding(14).
						Gap(10),
					tk,
				)
				if isActive {
					card.Border(1.5, pal.Accent)
				}
				card.Children(func() {
					// Live miniature swatch preview
					ui.Row(c).FillWidth().Height(54).Padding(8).Radius(novaRadiusCard).Background(bgCol).Border(0.5, tk.Border2).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Box(c).Size(24, 24).Radius(novaRadiusControl).Background(accentCol)
							ui.Box(c).Size(24, 24).Radius(novaRadiusControl).Background(surfCol).Border(0.5, tk.Border2)
							ui.Box(c).Size(24, 24).Radius(novaRadiusControl).Background(bgCol).Border(0.5, tk.Border2)
						})
						theme.Badge(c, preset.Appearance, accentCol, accentCol.Alpha(0.16))
					})

					ui.Column(c).Gap(2).Children(func() {
						ui.Text(c, preset.Name).FontSize(13.5).FontWeight(500).TextColor(pal.Text)
						ui.Text(c, preset.Tagline).FontSize(11.5).TextColor(tk.Muted1)
					})

					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, preset.BgHex+" · "+preset.AccentHex).FontSize(11).Font("monospace").TextColor(tk.Muted2)
						if isActive {
							theme.Badge(c, "Active", tk.Success, pal.SuccessSoft)
						} else {
							primaryActionButton(c, "exp-theme-apply-"+preset.ID, "checkmark", "Apply", func() {
								applyThemePreset(st, preset)
							}).Label("Apply " + preset.Name)
						}
					})
				})
			}

			// Folded Custom theme option card inside Explore -> Themes
			if matchesQuery(es.Search, "Custom", "custom theme colors picker") {
				isCustomActive := strings.HasPrefix(strings.ToLower(activePresetID), "custom-")
				accentCol := parseColorOr(p.Settings.CustomThemeAccent, pal.Accent)
				surfCol := parseColorOr(p.Settings.CustomThemeSurface, pal.Surface)
				bgCol := parseColorOr(p.Settings.CustomThemeBackground, pal.Panel)
				card := applyCardChrome(
					ui.Column(c.Key("exp-theme-custom")).
						Width(260).
						Padding(14).
						Gap(10),
					tk,
				)
				if isCustomActive {
					card.Border(1.5, pal.Accent)
				}
				card.Children(func() {
					ui.Row(c).FillWidth().Height(54).Padding(8).Radius(novaRadiusCard).Background(bgCol).Border(0.5, tk.Border2).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Box(c).Size(24, 24).Radius(novaRadiusControl).Background(accentCol)
							ui.Box(c).Size(24, 24).Radius(novaRadiusControl).Background(surfCol).Border(0.5, tk.Border2)
							ui.Box(c).Size(24, 24).Radius(novaRadiusControl).Background(bgCol).Border(0.5, tk.Border2)
						})
						theme.Badge(c, "custom", accentCol, accentCol.Alpha(0.16))
					})
					ui.Column(c).Gap(2).Children(func() {
						ui.Text(c, "Custom").FontSize(13.5).FontWeight(500).TextColor(pal.Text)
						ui.Text(c, "Pick your own accent, background, and surface colors in Settings.").FontSize(11.5).TextColor(tk.Muted1)
					})
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, "Color pickers").FontSize(11).Font("monospace").TextColor(tk.Muted2)
						subtleActionButton(c, "exp-theme-customize", "paintbrush", "Customize", false, func() {
							p.Settings.CustomThemeOpen = true
							st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
						})
					})
				})
			}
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

func mcpStatusColors(pal theme.Palette, status string) (ui.Color, ui.Color) {
	switch status {
	case "ready":
		return pal.Success, pal.SuccessSoft
	case "error":
		return pal.Danger, pal.DangerSoft
	case "connecting":
		return pal.Warning, pal.WarningSoft
	default:
		return pal.TextMuted, pal.Panel
	}
}
