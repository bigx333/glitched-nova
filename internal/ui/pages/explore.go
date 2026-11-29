package pages

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

type themePreset struct {
	ID         string
	Name       string
	Appearance string // "light" | "dark"
	AccentHex  string
	SurfaceHex string
	BgHex      string
	Tagline    string
}

var builtInThemeGallery = []themePreset{
	{ID: "capy-light", Name: "Capy Daylight", Appearance: "light", AccentHex: "#3563EB", SurfaceHex: "#F7F8FA", BgHex: "#FFFFFF", Tagline: "Crisp cobalt accent on bright macOS surfaces"},
	{ID: "capy-dark", Name: "Capy Midnight", Appearance: "dark", AccentHex: "#5E86FF", SurfaceHex: "#1F222A", BgHex: "#181A20", Tagline: "Refined periwinkle-indigo dark workspace"},
	{ID: "emerald-pine", Name: "Forest Pine", Appearance: "dark", AccentHex: "#10B981", SurfaceHex: "#18221F", BgHex: "#111917", Tagline: "Calm emerald focus for long coding sessions"},
	{ID: "amber-studio", Name: "Ember Studio", Appearance: "dark", AccentHex: "#F59E0B", SurfaceHex: "#24201A", BgHex: "#1B1814", Tagline: "Warm amber contrast with muted graphite"},
	{ID: "rose-quartz", Name: "Rose Quartz", Appearance: "light", AccentHex: "#E11D48", SurfaceHex: "#FFF5F7", BgHex: "#FFFFFF", Tagline: "Vibrant crimson highlight on clean ivory"},
	{ID: "violet-dusk", Name: "Violet Dusk", Appearance: "dark", AccentHex: "#8B5CF6", SurfaceHex: "#211E2D", BgHex: "#171521", Tagline: "Deep amethyst palette inspired by Linear"},
}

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
	Search          string
	SelectedSkillID string

	ListScroll   ui.ScrollState
	DetailScroll ui.ScrollState
	SearchHandle ui.Handle
}

func newExplorePageState() explorePageState {
	return explorePageState{}
}

// RenderExplore renders Capy's local Explore hub with 3 tabs: Skills,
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
				Height(28)
		})

		switch es.ActiveTab {
		case 1:
			renderExploreMCPTab(c, st, es)
		case 2:
			renderExploreThemesTab(c, st, es)
		default:
			p.renderExploreSkillsTab(c, st, es)
		}
	})

	return root
}

func (p *Pages) renderExploreSkillsTab(c *ui.Context, st *state.AppState, es *explorePageState) {
	pal := theme.Current(c)

	filtered := make([]protocol.Skill, 0, len(st.Skills))
	for _, sk := range st.Skills {
		if matchesQuery(es.Search, sk.Name, sk.Description, sk.Scope, sk.SourcePath) {
			filtered = append(filtered, sk)
		}
	}
	if es.SelectedSkillID == "" && len(filtered) > 0 {
		es.SelectedSkillID = filtered[0].ID
	}

	if len(filtered) == 0 {
		theme.EmptyState(c, "sparkles", "No local skills discovered", "Add SKILL.md folders under .agents/skills, .claude/skills, or your user Drive.", nil)
		return
	}

	ui.Row(c.Key("exp-skills-body")).Grow(1).FillWidth().Clip().Children(func() {
		ui.Scroll(c.Key("exp-skills-list")).
			TrackScroll(&es.ListScroll).
			Width(340).
			FillHeight().
			Padding(12).
			Gap(8).
			Shrink(0).
			Children(func() {
				for _, s := range filtered {
					sk := s
					isSel := es.SelectedSkillID == sk.ID
					row := ui.ButtonBase(c.Key("exp-sk-"+sk.ID)).
						FillWidth().
						Padding(10, 12).
						Radius(8).
						Border(1, pal.BorderSubtle).
						Label(sk.Name)
					if isSel {
						row.Background(pal.SurfaceActive).Border(1, pal.Accent.Alpha(0.45))
					} else if row.Hovered() {
						row.Background(pal.SurfaceHover)
					} else {
						row.Background(pal.Surface)
					}
					row.OnClick(func() {
						es.SelectedSkillID = sk.ID
					})
					row.Children(func() {
						ui.Column(c).FillWidth().Gap(4).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(6).Children(func() {
								ui.Text(c, sk.Name).FontSize(13).Bold().TextColor(pal.Text).SingleLine().Grow(1)
								theme.Badge(c, nonEmpty(sk.Scope, "project"), pal.Info, pal.InfoSoft)
							})
							if sk.Description != "" {
								ui.Text(c, sk.Description).FontSize(11.5).TextColor(pal.TextMuted).SingleLine()
							}
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								if sk.Enabled {
									theme.Badge(c, "Enabled", pal.Success, pal.SuccessSoft)
								} else {
									theme.Badge(c, "Disabled", pal.TextMuted, pal.Panel)
								}
								if sk.AlwaysApply {
									theme.Badge(c, "Always apply", pal.Accent, pal.AccentSoft)
								}
							})
						})
					})
				}
			})

		theme.VerticalDivider(c)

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
		ui.Scroll(c.Key("exp-skill-detail")).TrackScroll(&es.DetailScroll).Grow(1).FillHeight().Padding(16).Gap(12).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Column(c).Gap(3).Children(func() {
					ui.Text(c, active.Name).FontSize(16).Bold().TextColor(pal.Text)
					if active.SourcePath != "" {
						ui.Text(c, active.SourcePath).FontSize(11.5).Font("monospace").TextColor(pal.TextMuted)
					}
				})
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					renderThreadFilterMenu(c, "exp-sk-scope", "Scope", active.Scope, func(m *ui.Menu) {
						for _, sc := range []string{"project", "global", "drive"} {
							s := sc
							if m.Item(s).Radio(active.Scope == s).Chosen() {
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
									st.PushToast(state.ToastSuccess, "Skill scope updated", s)
								})
							}
						}
					}, nonEmpty(active.Scope, "project"))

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
					theme.Badge(c, "scope: "+nonEmpty(active.Scope, "project"), pal.TextSecondary, pal.Panel)
					if active.AlwaysApply {
						theme.Badge(c, "alwaysApply: true", pal.Accent, pal.AccentSoft)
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

func renderExploreMCPTab(c *ui.Context, st *state.AppState, es *explorePageState) {
	pal := theme.Current(c)
	ui.Scroll(c.Key("exp-mcp-scroll")).TrackScroll(&es.ListScroll).Grow(1).FillWidth().Padding(16).Gap(16).Children(func() {
		theme.SectionHeader(c, fmt.Sprintf("CONFIGURED LOCAL MCP SERVERS (%d)", len(st.MCPServers)), func() {
			subtleActionButton(c, "exp-mcp-settings", "gearshape", "Manage in Settings", false, func() {
				st.Navigate(state.Route{Kind: state.RouteSettings, Section: "mcp"})
			})
		})

		if len(st.MCPServers) == 0 {
			cardBox(c, "exp-mcp-empty").Children(func() {
				ui.Text(c, "No MCP servers configured yet. Add one from the local starter templates below.").FontSize(12.5).TextColor(pal.TextMuted)
			})
		} else {
			for i := range st.MCPServers {
				srv := &st.MCPServers[i]
				if !matchesQuery(es.Search, srv.Name, srv.Command, srv.URL, string(srv.Transport)) {
					continue
				}
				sid := srv.ID
				ui.Row(c.Key("exp-mcp-row-"+sid)).
					FillWidth().
					Padding(12, 14).
					Radius(9).
					Background(pal.Surface).
					Border(1, pal.BorderSubtle).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(10).
					Children(func() {
						ui.Column(c).Grow(1).Gap(3).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								ui.Text(c, srv.Name).FontSize(13.5).Bold().TextColor(pal.Text)
								theme.Badge(c, string(srv.Transport), pal.Info, pal.InfoSoft)
								stFg, stBg := mcpStatusColors(pal, srv.Status)
								theme.Badge(c, nonEmpty(srv.Status, "disconnected"), stFg, stBg)
								theme.Badge(c, fmt.Sprintf("%d tools", len(srv.Tools)), pal.TextMuted, pal.Panel)
							})
							cmdLine := srv.URL
							if srv.Command != "" {
								cmdLine = srv.Command + " " + strings.Join(srv.Args, " ")
							}
							ui.Text(c, cmdLine).FontSize(11.5).Font("monospace").TextColor(pal.TextMuted).SingleLine()
							if srv.LastError != "" {
								ui.Text(c, srv.LastError).FontSize(11).TextColor(pal.Danger).SingleLine()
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

		theme.SectionHeader(c, "STARTER LOCAL MCP TEMPLATES", nil)
		ui.Row(c.Key("exp-mcp-templates")).FillWidth().Wrap().Gap(10).Children(func() {
			for i, tmpl := range starterMCPTemplates {
				if !matchesQuery(es.Search, tmpl.Name, tmpl.Description, tmpl.Command) {
					continue
				}
				t := tmpl
				ui.Column(c.Key(fmt.Sprintf("exp-mcpt-%d", i))).
					Width(260).
					Padding(14).
					Radius(10).
					Background(pal.Surface).
					Border(1, pal.BorderSubtle).
					Gap(8).
					Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Text(c, t.Name).FontSize(13.5).Bold().TextColor(pal.Text)
							theme.Badge(c, string(t.Transport), pal.TextMuted, pal.Panel)
						})
						ui.Text(c, t.Description).FontSize(12).TextColor(pal.TextMuted)
						ui.Text(c, t.Command+" "+strings.Join(t.Args, " ")).FontSize(11).Font("monospace").TextColor(pal.TextFaint).SingleLine()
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

func renderExploreThemesTab(c *ui.Context, st *state.AppState, es *explorePageState) {
	pal := theme.Current(c)
	ui.Scroll(c.Key("exp-themes-scroll")).TrackScroll(&es.ListScroll).Grow(1).FillWidth().Padding(16).Gap(14).Children(func() {
		theme.SectionHeader(c, "COLOR THEME GALLERY", nil)
		ui.Row(c.Key("exp-themes-grid")).FillWidth().Wrap().Gap(12).Children(func() {
			for _, tp := range builtInThemeGallery {
				if !matchesQuery(es.Search, tp.Name, tp.Appearance, tp.Tagline) {
					continue
				}
				preset := tp
				isActive := st.Preferences.ActiveThemeID == preset.ID
				accentCol := parseColorOr(preset.AccentHex, pal.Accent)
				surfCol := parseColorOr(preset.SurfaceHex, pal.Surface)
				bgCol := parseColorOr(preset.BgHex, pal.Panel)

				card := ui.Column(c.Key("exp-theme-"+preset.ID)).
					Width(260).
					Padding(14).
					Radius(10).
					Background(pal.Surface).
					Border(1, pal.BorderSubtle).
					Gap(10)
				if isActive {
					card.Border(1.5, pal.Accent)
				}
				card.Children(func() {
					// Live miniature swatch preview
					ui.Row(c).FillWidth().Height(54).Padding(8).Radius(8).Background(bgCol).Border(1, pal.Border).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Box(c).Size(24, 24).Radius(6).Background(accentCol)
							ui.Box(c).Size(24, 24).Radius(6).Background(surfCol).Border(1, pal.Border)
							ui.Box(c).Size(24, 24).Radius(6).Background(bgCol).Border(1, pal.Border)
						})
						theme.Badge(c, preset.Appearance, accentCol, accentCol.Alpha(0.16))
					})

					ui.Column(c).Gap(2).Children(func() {
						ui.Text(c, preset.Name).FontSize(13.5).Bold().TextColor(pal.Text)
						ui.Text(c, preset.Tagline).FontSize(11.5).TextColor(pal.TextMuted)
					})

					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, preset.AccentHex).FontSize(11).Font("monospace").TextColor(pal.TextFaint)
						if isActive {
							theme.Badge(c, "Active", pal.Success, pal.SuccessSoft)
						} else {
							primaryActionButton(c, "exp-theme-apply-"+preset.ID, "checkmark", "Apply", func() {
								applyThemePreset(st, preset)
							})
						}
					})
				})
			}
		})
	})
}

func applyThemePreset(st *state.AppState, preset themePreset) {
	st.ThemeMode = preset.Appearance
	st.DarkMode = preset.Appearance == "dark"
	if col, ok := theme.ParseHex(preset.AccentHex); ok {
		st.AccentColor = col
	}
	st.Preferences.ThemeMode = preset.Appearance
	st.Preferences.ActiveThemeID = preset.ID
	runRPC(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateSettings(ctx, st.Preferences)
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
