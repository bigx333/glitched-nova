package mobile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func renderAgentsTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	activeRuns, captains, crew := collectAgentsView(st)

	ui.Scroll(c.Key("mobile-agents-scroll")).
		TrackScroll(&s.AgentsScroll).
		Fill().
		Children(func() {
			ui.Column(c).
				FillWidth().
				Padding(12, 0, 32, 0).
				Gap(18).
				Children(func() {
					// Primary New Captain launch action on Agents tab (zero Promote UI)
					ui.Row(c.Key("mobile-agents-actions")).
						FillWidth().
						Padding(0, 16).
						Children(func() {
							ui.Row(c.Key("mobile-new-captain-btn")).
								FillWidth().
								MinHeight(46).
								Padding(0, 16).
								Gap(8).
								Center().
								Radius(12).
								Background(p.Accent).
								Role(ui.RoleButton).
								Label("New Captain").
								OnClick(func() {
									mygo.Haptics.Selection()
									openMobileNewCaptainSheet(st, s)
								}).
								Children(func() {
									if svg := theme.GlitchedSVG("sparkles"); svg != nil {
										ui.Icon(c, svg).Size(15, 15).TextColor(p.AccentText)
									}
									ui.Text(c, "New Captain").
										FontSize(15).
										FontWeight(600).
										TextColor(p.AccentText).
										SingleLine()
								})
						})

					if len(activeRuns) == 0 && len(captains) == 0 && len(crew) == 0 {
						ui.Column(c.Key("mobile-agents-empty")).
							FillWidth().
							AlignItems(ui.Center).
							Padding(40, 24).
							Gap(8).
							Children(func() {
								ui.Text(c, "No active agents").FontSize(16).FontWeight(600).TextColor(p.Text)
								ui.Text(c, "Running threads, captains, and subagents across your hosts appear here.").
									FontSize(14).
									TextColor(p.TextMuted).
									TextAlign(ui.Center)
							})
						return
					}

					if len(activeRuns) > 0 {
						umobile.Section(c.Key("agents-sec-active"), "Active runs", func() {
							for _, th := range activeRuns {
								renderAgentRow(c, st, s, p, "run", th)
							}
						})
					}

					if len(captains) > 0 {
						umobile.Section(c.Key("agents-sec-captains"), "Captains", func() {
							for _, capThread := range captains {
								renderCaptainRow(c, st, s, p, capThread)
							}
						})
					}

					if len(crew) > 0 {
						umobile.Section(c.Key("agents-sec-crew"), "Crew & subagents", func() {
							for _, sub := range crew {
								renderAgentRow(c, st, s, p, "crew", sub)
							}
						})
					}
				})
		})
}

func renderCaptainRow(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread) {
	tid := th.ID
	name := threadDisplayTitle(th)
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.Alias) != "" {
		name = strings.TrimSpace(th.CaptainMeta.Alias)
	}

	var parts []string
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.Description) != "" {
		parts = append(parts, strings.TrimSpace(th.CaptainMeta.Description))
	} else if th.ModelID != "" {
		parts = append(parts, agentModelLabel(st, th.HostID, th.ModelID))
	}
	if th.CaptainMeta != nil && len(th.CaptainMeta.CrewIDs) > 0 {
		parts = append(parts, fmt.Sprintf("%d crew", len(th.CaptainMeta.CrewIDs)))
	}
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	sub := strings.Join(parts, " · ")
	if pl := st.PendingLaunch(tid); pl != nil && !pl.Failed {
		if stepLbl := st.ActivePendingStepLabel(tid); stepLbl != "" {
			sub = stepLbl
		}
	}

	avatarBg := p.Accent
	if th.CaptainMeta != nil && th.CaptainMeta.Color != "" {
		if parsed, ok := theme.ParseHex(th.CaptainMeta.Color); ok {
			avatarBg = parsed
		}
	}
	glyph := initialGlyph(name)
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.AvatarEmoji) != "" {
		glyph = strings.TrimSpace(th.CaptainMeta.AvatarEmoji)
	}

	dotCol, active := threadStatusColor(st, p, th)
	renderLeading := func() {
		if th.ProviderID != "" {
			theme.ProviderTile(c, th.ProviderID, 28)
			return
		}
		ui.Row(c).
			Size(34, 34).
			Center().
			Radius(10).
			Background(avatarBg.Alpha(0.18)).
			Border(1, avatarBg.Alpha(0.35)).
			Shrink(0).
			Children(func() {
				ui.Text(c, glyph).FontSize(14).FontWeight(700).TextColor(avatarBg).SingleLine()
			})
	}

	if th.Status == protocol.ThreadStatusError {
		errSub := "Error"
		if errMsg := state.CompactErrorSummary(st.ThreadErrorMessage(th), 60); errMsg != "" {
			errSub = "Error · " + errMsg
		}
		minH := float32(44)
		if umobile.Current() == umobile.Material {
			minH = 56
		}
		row := ui.Row(c.Key("captain-"+tid)).
			FillWidth().
			MinHeight(minH).
			AlignItems(ui.Center).
			Padding(10, 16).
			Gap(12).
			Role(ui.RoleButton).
			Label(name + ", " + errSub).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.openThread(st, tid)
			})
		if row.Pressed() {
			row.Background(p.SurfaceHover)
		}
		row.Children(func() {
			renderLeading()
			ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
				ui.Text(c, name).TextColor(p.Text).MaxLines(1)
				ui.Text(c, errSub).FontSize(14).TextColor(p.Red).MaxLines(1)
			})
			ui.Box(c).Size(8, 8).Radius(4).Background(p.Red).Shrink(0)
			if umobile.Current() == umobile.Cupertino {
				ui.Text(c, "›").FontSize(20).TextColor(p.TextMuted)
			}
		})
		return
	}

	needsAttention := th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(tid)) > 0
	if needsAttention {
		askSub := st.AttentionLabel(th)
		minH := float32(44)
		if umobile.Current() == umobile.Material {
			minH = 56
		}
		row := ui.Row(c.Key("captain-"+tid)).
			FillWidth().
			MinHeight(minH).
			AlignItems(ui.Center).
			Padding(10, 16).
			Gap(12).
			Role(ui.RoleButton).
			Label(name + ", " + askSub).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.openThread(st, tid)
			})
		if row.Pressed() {
			row.Background(p.SurfaceHover)
		}
		row.Children(func() {
			renderLeading()
			ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
				ui.Text(c, name).TextColor(p.Text).MaxLines(1)
				ui.Text(c, askSub).FontSize(14).FontWeight(500).TextColor(p.AccentInk).MaxLines(1)
			})
			ui.Box(c).Size(8, 8).Radius(4).Background(p.Accent).Shrink(0)
			if umobile.Current() == umobile.Cupertino {
				ui.Text(c, "›").FontSize(20).TextColor(p.TextMuted)
			}
		})
		return
	}

	row := umobile.ListRow(c.Key("captain-"+tid), umobile.RowOptions{
		Title:      name,
		Subtitle:   sub,
		Disclosure: true,
		Leading:    renderLeading,
		Trailing: func() {
			if active {
				ui.Box(c).Size(8, 8).Radius(4).Background(dotCol).Shrink(0)
			}
		},
	})
	if row.Clicked() {
		mygo.Haptics.Selection()
		s.openThread(st, tid)
	}
}

func renderAgentRow(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, prefix string, th protocol.Thread) {
	tid := th.ID
	title := threadDisplayTitle(th)
	var parts []string
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	if th.ModelID != "" {
		parts = append(parts, agentModelLabel(st, th.HostID, th.ModelID))
	}
	if th.Kind == protocol.ThreadKindSubagent {
		parts = append(parts, "Subagent")
	}
	sub := strings.Join(parts, " · ")
	if pl := st.PendingLaunch(tid); pl != nil && !pl.Failed {
		if stepLbl := st.ActivePendingStepLabel(tid); stepLbl != "" {
			sub = stepLbl
		}
	}
	dotCol, _ := threadStatusColor(st, p, th)

	statusText := agentStatusLabel(st, th)
	row := umobile.ListRow(c.Key(prefix+"-"+tid), umobile.RowOptions{
		Title:      title,
		Subtitle:   sub,
		Disclosure: true,
		Leading: func() {
			if th.ProviderID != "" {
				theme.ProviderTile(c, th.ProviderID, 26)
			} else {
				ui.Box(c).Size(10, 10).Radius(5).Background(dotCol).Shrink(0)
			}
		},
		Trailing: func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Box(c).Size(7, 7).Radius(3.5).Background(dotCol).Shrink(0)
				ui.Text(c, statusText).FontSize(12).FontWeight(500).TextColor(p.TextMuted).SingleLine()
			})
		},
	})
	if row.Clicked() {
		mygo.Haptics.Selection()
		s.openThread(st, tid)
	}
}

// --- New Captain Bottom Sheet ---

func openMobileNewCaptainSheet(st *state.AppState, s *Shell) {
	s.NewCaptainTitle = ""
	s.NewCaptainHostID = ""
	s.NewCaptainProjectID = ""
	s.NewCaptainProviderID = ""
	s.NewCaptainModelID = ""
	s.NewCaptainEffort = protocol.EffortMedium
	s.NewCaptainSpeed = protocol.ModelSpeedStandard
	s.NewCaptainPermission = protocol.PermissionFullAccess
	s.NewCaptainBusy = false
	s.NewCaptainError = ""
	s.NewCaptainInitialized = false
	ensureMobileNewCaptainDefaults(st, s)
	s.NewCaptainSheetOpen = true
}

func ensureMobileNewCaptainDefaults(st *state.AppState, s *Shell) {
	if s.NewCaptainHostProvs == nil {
		s.NewCaptainHostProvs = make(map[string]bool)
	}
	if s.NewCaptainHostID != "" {
		s.NewCaptainHostID = st.NormalizeLaunchHostID(s.NewCaptainHostID)
	}
	if !s.NewCaptainInitialized {
		if st != nil {
			projs := st.ProjectsForHost(s.NewCaptainHostID)
			if s.NewCaptainProjectID == "" && len(projs) > 0 {
				s.NewCaptainProjectID = projs[0].ID
			}
			if s.NewCaptainProviderID == "" {
				s.NewCaptainProviderID = strings.TrimSpace(st.Preferences.DefaultProviderID)
			}
			if s.NewCaptainModelID == "" {
				s.NewCaptainModelID = strings.TrimSpace(st.Preferences.DefaultModelID)
			}
			if st.Preferences.DefaultEffort != "" {
				s.NewCaptainEffort = st.Preferences.DefaultEffort
			}
		}
		if s.NewCaptainPermission == "" || s.NewCaptainPermission == protocol.PermissionPlan {
			s.NewCaptainPermission = protocol.PermissionFullAccess
		}
		s.NewCaptainInitialized = true
	}

	projs := st.ProjectsForHost(s.NewCaptainHostID)
	if s.NewCaptainProjectID != "" && !slices.ContainsFunc(projs, func(pr protocol.Project) bool { return pr.ID == s.NewCaptainProjectID }) {
		s.NewCaptainProjectID = ""
	}
	if s.NewCaptainProjectID == "" && len(projs) > 0 {
		s.NewCaptainProjectID = projs[0].ID
	}

	models := availableModels(st, s.NewCaptainHostID, "")
	if len(models) > 0 {
		found := false
		for _, m := range models {
			if m.ID == s.NewCaptainModelID && (s.NewCaptainProviderID == "" || m.ProviderID == s.NewCaptainProviderID) {
				if s.NewCaptainProviderID == "" {
					s.NewCaptainProviderID = m.ProviderID
				}
				found = true
				break
			}
		}
		if !found {
			s.NewCaptainProviderID = models[0].ProviderID
			s.NewCaptainModelID = models[0].ID
		}
	}

	if s.NewCaptainEffort == "" {
		s.NewCaptainEffort = protocol.EffortMedium
	}
	s.NewCaptainPermission = protocol.PermissionFullAccess
	if s.NewCaptainSpeed != protocol.ModelSpeedStandard {
		if mod, ok := findMobileModelInfo(st, s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID); !ok || !modelSupportsSpeed(mod, s.NewCaptainSpeed) {
			s.NewCaptainSpeed = protocol.ModelSpeedStandard
		}
	}
}

func selectMobileCaptainHost(st *state.AppState, s *Shell, hostID string) {
	s.NewCaptainHostID = st.NormalizeLaunchHostID(hostID)
	projs := st.ProjectsForHost(s.NewCaptainHostID)
	if len(projs) > 0 {
		s.NewCaptainProjectID = projs[0].ID
	} else {
		s.NewCaptainProjectID = ""
	}
	models := availableModels(st, s.NewCaptainHostID, "")
	if len(models) > 0 {
		found := false
		for _, m := range models {
			if m.ID == s.NewCaptainModelID && (s.NewCaptainProviderID == "" || m.ProviderID == s.NewCaptainProviderID) {
				found = true
				break
			}
		}
		if !found {
			s.NewCaptainProviderID = models[0].ProviderID
			s.NewCaptainModelID = models[0].ID
		}
	}
	if s.NewCaptainSpeed != protocol.ModelSpeedStandard {
		if mod, ok := findMobileModelInfo(st, s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID); !ok || !modelSupportsSpeed(mod, s.NewCaptainSpeed) {
			s.NewCaptainSpeed = protocol.ModelSpeedStandard
		}
	}

	// Lazily load remote host providers once if not cached.
	if st != nil && st.Backend != nil && st.IsRemoteHost(s.NewCaptainHostID) && !st.IsCloudProviderHost(s.NewCaptainHostID) && len(st.ProvidersForHost(s.NewCaptainHostID)) == 0 {
		hid := s.NewCaptainHostID
		if !s.NewCaptainHostProvs[hid] {
			s.NewCaptainHostProvs[hid] = true
			var res protocol.ProviderListResult
			runBackend(st, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hid}, &res)
			}, func(err error) {
				if err == nil && len(res.Providers) > 0 {
					st.SetHostProviders(hid, res.Providers)
				}
			})
		}
	}
}

func renderNewCaptainSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	bg := p.Surface
	umobile.Sheet(c, &s.NewCaptainSheetOpen, umobile.SheetOptions{
		Detents:    []float32{0.92},
		Background: &bg,
		Label:      "New Captain",
	}, func() {
		ensureMobileNewCaptainDefaults(st, s)

		ui.Column(c).Fill().Padding(6, 16, 16, 16).Gap(12).Children(func() {
			ui.Column(c).FillWidth().Gap(3).Children(func() {
				ui.Text(c, "New Captain").FontSize(18).FontWeight(600).TextColor(p.Text)
				ui.Text(c, "Uses built-in Captain orchestration prompts automatically.").FontSize(12.5).TextColor(p.TextMuted)
			})

			ui.Scroll(c.Key("mobile-new-cap-scroll")).Grow(1).Basis(0).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Gap(14).Padding(0, 0, 8, 0).Children(func() {
					// 1. Where it runs (Host)
					ui.Column(c.Key("mobile-cap-host-sec")).FillWidth().Gap(6).Children(func() {
						ui.Text(c, "Where it runs").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
						ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
							localLabel := st.ActiveHubLabel()
							renderMobileCaptainPill(c, p, "cap-host-local", "Host "+localLabel, localLabel, !st.IsRemoteHost(s.NewCaptainHostID), func() {
								selectMobileCaptainHost(st, s, "")
							})
							for _, sp := range st.ConfiguredSandboxProviders() {
								prov := sp
								cloudID := state.CloudProviderHostID(prov.ID)
								lbl := st.HostDisplayName(cloudID)
								renderMobileCaptainPill(c, p, "cap-host-cloud-"+string(prov.ID), "Host "+lbl, lbl, s.NewCaptainHostID == cloudID, func() {
									selectMobileCaptainHost(st, s, cloudID)
								})
							}
							for _, h := range st.Hosts {
								if h.IsLocal || h.Kind == protocol.HostKindLocal || h.Kind == protocol.HostKindSandbox {
									continue
								}
								host := h
								lbl := nonEmpty(host.Name, host.ID)
								renderMobileCaptainPill(c, p, "cap-host-"+host.ID, "Host "+lbl, lbl, s.NewCaptainHostID == host.ID, func() {
									selectMobileCaptainHost(st, s, host.ID)
								})
							}
						})
					})

					// 2. Project (scoped to selected Host; required for Captains)
					ui.Column(c.Key("mobile-cap-proj-sec")).FillWidth().Gap(6).Children(func() {
						ui.Text(c, "Project").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
						projects := st.ProjectsForHost(s.NewCaptainHostID)
						if len(projects) == 0 {
							ui.Text(c, "Add a project first to launch a Captain.").
								FontSize(13).
								TextColor(p.TextSecondary)
						} else {
							ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
								for _, pr := range projects {
									proj := pr
									lbl := nonEmpty(proj.Name, proj.RootPath)
									renderMobileCaptainPill(c, p, "cap-proj-"+proj.ID, "Project "+lbl, lbl, s.NewCaptainProjectID == proj.ID, func() {
										s.NewCaptainProjectID = proj.ID
										s.NewCaptainError = ""
									})
								}
							})
						}
					})

					// 3. Model (with real SVG ProviderTile + LabName)
					ui.Column(c.Key("mobile-cap-model-sec")).FillWidth().Gap(6).Children(func() {
						ui.Text(c, "Model").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
						models := availableModels(st, s.NewCaptainHostID, "")
						ui.Column(c).FillWidth().Dividers(0.5, p.Border).Children(func() {
							for _, m := range models {
								mod := m
								selected := mod.ID == s.NewCaptainModelID && (s.NewCaptainProviderID == "" || mod.ProviderID == s.NewCaptainProviderID)
								row := umobile.ListRow(c.Key("cap-mod-"+mod.ProviderID+"-"+mod.ID), umobile.RowOptions{
									Title:    nonEmpty(mod.Name, mod.ID),
									Subtitle: mobileModelRowSubtitle(st, s.NewCaptainHostID, mod),
									Leading: func() {
										theme.ProviderTile(c, mod.ProviderID, 22)
									},
									Trailing: func() {
										if selected {
											ui.Text(c, "✓").FontSize(15).FontWeight(700).TextColor(p.Accent)
										}
									},
								})
								if row.Clicked() {
									mygo.Haptics.Selection()
									s.NewCaptainProviderID = mod.ProviderID
									s.NewCaptainModelID = mod.ID
									if s.NewCaptainSpeed != protocol.ModelSpeedStandard && !modelSupportsSpeed(mod, s.NewCaptainSpeed) {
										s.NewCaptainSpeed = protocol.ModelSpeedStandard
									}
								}
							}
						})
					})

					// 4. Local sandbox recommendation note (Captains always run with Full access)
					if isLocalMobileCaptainHost(st, s.NewCaptainHostID) {
						ui.Row(c.Key("mobile-cap-local-sandbox-note")).
							FillWidth().
							Padding(8, 10).
							Radius(8).
							Background(p.Amber.Alpha(0.10)).
							Border(0.5, p.Amber.Alpha(0.32)).
							AlignItems(ui.Center).
							Gap(8).
							Children(func() {
								theme.Icon(c, "shield", 14, p.Amber).Shrink(0)
								ui.Text(c, "Captains run with full autonomous access. We recommend a sandbox.").
									FontSize(12.5).
									TextColor(p.TextSecondary).
									Grow(1)
							})
					}

					// 5. Optional Name
					ui.Column(c.Key("mobile-cap-name-sec")).FillWidth().Gap(6).Children(func() {
						ui.Text(c, "Name (optional)").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
						ui.TextInput(c.Key("mobile-cap-name-in"), &s.NewCaptainTitle).
							FillWidth().
							MinHeight(46).
							Padding(10, 14).
							Radius(12).
							Background(p.Canvas).
							Border(1, p.Border).
							FontSize(15).
							Placeholder("Optional name (defaults to project name)").
							Label("Captain name")
					})

					if s.NewCaptainError != "" {
						ui.Text(c, s.NewCaptainError).FontSize(13).TextColor(p.Red)
					}
				})
			})

			missingProject := strings.TrimSpace(s.NewCaptainProjectID) == ""
			launchDisabled := s.NewCaptainBusy || missingProject
			launchLbl := "Launch Captain"
			if s.NewCaptainBusy {
				launchLbl = "Launching…"
			}
			launchBtn := ui.Row(c.Key("mobile-cap-launch-btn")).
				FillWidth().
				MinHeight(48).
				Shrink(0).
				Center().
				Radius(12).
				Background(p.Accent).
				Role(ui.RoleButton).
				Label("Launch Captain").
				Disabled(launchDisabled).
				OnClick(func() {
					if !launchDisabled {
						mygo.Haptics.Light()
						launchMobileCaptain(st, s)
					}
				})
			if launchDisabled {
				launchBtn.Opacity(0.55)
			}
			launchBtn.Children(func() {
				ui.Text(c, launchLbl).FontSize(15).FontWeight(600).TextColor(p.AccentText).SingleLine()
			})
		})
	})
}

func renderMobileCaptainPill(c *ui.Context, p theme.Palette, key, a11yLabel, text string, active bool, onClick func()) {
	pill := ui.Row(c.Key(key)).
		MinHeight(38).
		Padding(6, 12).
		AlignItems(ui.Center).
		Radius(18).
		Role(ui.RoleButton).
		Label(a11yLabel).
		Checked(active).
		OnClick(func() {
			mygo.Haptics.Selection()
			if onClick != nil {
				onClick()
			}
		})
	if active {
		pill.Background(p.AccentSoft).Border(1, p.Accent)
	} else {
		pill.Background(p.Canvas).Border(1, p.Border)
	}
	pill.Children(func() {
		col := p.TextMuted
		if active {
			col = p.AccentInk
		}
		ui.Text(c, text).FontSize(13).FontWeight(500).TextColor(col).SingleLine()
	})
}

func isLocalMobileCaptainHost(st *state.AppState, hostID string) bool {
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return true
	}
	if st != nil && st.IsCloudProviderHost(trimmed) {
		return false
	}
	if st != nil {
		if h, ok := st.HostByID(trimmed); ok && h != nil {
			return h.IsLocal || h.Kind == protocol.HostKindLocal
		}
	}
	return false
}

type mobileCaptainLaunchSnapshot struct {
	Params          protocol.CaptainCreateParams
	Title           string
	DisplayTitle    string
	ProjectName     string
	IsCloud         bool
	CloudProviderID protocol.SandboxProviderID
	SelectedProj    protocol.Project
	HasSelectedProj bool
	CloudRepoURL    string
}

func launchMobileCaptain(st *state.AppState, s *Shell) {
	if st == nil || st.Backend == nil || s.NewCaptainBusy {
		return
	}
	title := strings.TrimSpace(s.NewCaptainTitle)
	hostID := strings.TrimSpace(s.NewCaptainHostID)
	projID := strings.TrimSpace(s.NewCaptainProjectID)
	if projID == "" {
		s.NewCaptainError = "Add a project first to launch a Captain."
		return
	}
	wtMode := "worktree"
	branch := ""
	for _, pr := range st.ProjectsForHost(hostID) {
		if pr.ID == projID {
			branch = pr.DefaultBranch
			break
		}
	}

	params := protocol.CaptainCreateParams{
		Title:          title,
		HostID:         hostID,
		ProjectID:      projID,
		WorktreeMode:   wtMode,
		Branch:         branch,
		ProviderID:     strings.TrimSpace(s.NewCaptainProviderID),
		ModelID:        strings.TrimSpace(s.NewCaptainModelID),
		Effort:         s.NewCaptainEffort,
		Speed:          s.NewCaptainSpeed,
		PermissionMode: protocol.PermissionFullAccess,
		AutoStart:      true,
	}

	cloudProviderID, isCloud := state.ParseCloudProviderHostID(params.HostID)
	var (
		selectedProj    protocol.Project
		hasSelectedProj bool
		cloudRepoURL    string
		projName        string
	)
	for _, pr := range st.Projects {
		if pr.ID == projID {
			selectedProj = pr
			hasSelectedProj = true
			projName = strings.TrimSpace(pr.Name)
			if isCloud {
				cloudRepoURL = state.ProjectCloneURL(pr)
			}
			break
		}
	}
	if isCloud && strings.TrimSpace(cloudRepoURL) == "" {
		s.NewCaptainError = "Selected project has no Git remote URL to clone into the sandbox."
		return
	}

	displayTitle := title
	if displayTitle == "" {
		if projName != "" {
			displayTitle = projName + " Captain"
		} else {
			displayTitle = "Captain"
		}
	}

	snap := mobileCaptainLaunchSnapshot{
		Params:          params,
		Title:           title,
		DisplayTitle:    displayTitle,
		ProjectName:     projName,
		IsCloud:         isCloud,
		CloudProviderID: cloudProviderID,
		SelectedProj:    selectedProj,
		HasSelectedProj: hasSelectedProj,
		CloudRepoURL:    cloudRepoURL,
	}

	// Close the New Captain sheet immediately and open the live pending Captain chat.
	s.NewCaptainBusy = false
	s.NewCaptainError = ""
	s.NewCaptainSheetOpen = false
	s.NewCaptainInitialized = false

	pendingID := st.NextPendingLaunchID()
	runMobileCaptainLaunch(st, s, pendingID, snap)
}

func runMobileCaptainLaunch(st *state.AppState, s *Shell, pendingID string, snap mobileCaptainLaunchSnapshot) {
	if st == nil || st.Backend == nil || s == nil {
		return
	}
	now := time.Now()
	params := snap.Params
	params.LaunchID = pendingID

	var steps []state.LaunchStep
	switch {
	case snap.IsCloud:
		steps = append(steps, state.LaunchStep{
			Key:       "sandbox",
			Label:     "Setting up " + state.SandboxProviderShortName(snap.CloudProviderID) + " sandbox",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
		if snap.HasSelectedProj && snap.CloudRepoURL != "" {
			cloneLabel := "Cloning repository"
			if snap.ProjectName != "" {
				cloneLabel = "Cloning " + snap.ProjectName
			}
			steps = append(steps, state.LaunchStep{
				Key:    "clone_repo",
				Label:  cloneLabel,
				Status: state.LaunchStepPending,
			})
		}
		steps = append(steps, state.LaunchStep{
			Key:    "create_thread",
			Label:  "Starting Captain",
			Status: state.LaunchStepPending,
		})
	case params.WorktreeMode == "worktree":
		steps = append(steps,
			state.LaunchStep{
				Key:       "create_worktree",
				Label:     "Creating git worktree",
				Detail:    params.Branch,
				Status:    state.LaunchStepRunning,
				StartedAt: now,
			},
			state.LaunchStep{
				Key:    "create_thread",
				Label:  "Starting Captain",
				Status: state.LaunchStepPending,
			},
		)
	default:
		steps = append(steps, state.LaunchStep{
			Key:       "create_thread",
			Label:     "Starting Captain",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
	}

	pl := &state.PendingLaunch{
		ID:           pendingID,
		Kind:         protocol.ThreadKindCaptain,
		Title:        snap.DisplayTitle,
		HostID:       params.HostID,
		HostLabel:    st.HostDisplayName(params.HostID),
		ProjectID:    params.ProjectID,
		ProjectName:  snap.ProjectName,
		WorktreeMode: params.WorktreeMode,
		Branch:       params.Branch,
		ProviderID:   params.ProviderID,
		ModelID:      params.ModelID,
		StartedAt:    now,
		Steps:        steps,
		RetryFn: func() {
			runMobileCaptainLaunch(st, s, pendingID, snap)
		},
	}
	st.StartPendingLaunch(pl)
	s.openThread(st, pendingID)

	timeout := 15 * time.Second
	if snap.IsCloud {
		timeout = state.SandboxProvisionTimeout
	}

	reportStep := func(stepKey, label, detail, phase, errMsg string) {
		st.Dispatch(func() {
			st.ApplySetupProgress(pendingID, stepKey, label, detail, phase, errMsg)
		})
	}

	var (
		created       protocol.Thread
		createdSB     protocol.SandboxCreateResult
		createdHostID string
		hasCreatedSB  bool
		remoteProj    protocol.Project
		hasRemoteProj bool
	)
	runBackendWithTimeout(st, timeout, func(ctx context.Context) error {
		if snap.IsCloud {
			reportStep("sandbox", "", "Provisioning sandbox environment", "running", "")
			sbRes, targetHostID, err := state.EnsureCloudSandboxWithLaunchID(ctx, st.Backend, snap.CloudProviderID, snap.Title, snap.CloudRepoURL, pendingID)
			if err != nil {
				return err
			}
			createdSB = sbRes
			createdHostID = targetHostID
			hasCreatedSB = true
			params.HostID = targetHostID
			reportStep("sandbox", "", "Sandbox ready", "done", "")
			if !snap.HasSelectedProj || strings.TrimSpace(snap.CloudRepoURL) == "" {
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				return errors.New("selected project has no Git remote URL to clone into the sandbox")
			}
			reportStep("clone_repo", "", snap.CloudRepoURL, "running", "")
			if rp, ok := state.PrepareCloudSandboxProjectWithLaunchID(ctx, st.Backend, targetHostID, snap.SelectedProj, snap.CloudRepoURL, params.Branch, pendingID); ok {
				remoteProj = rp
				hasRemoteProj = true
				params.ProjectID = rp.ID
				params.WorktreeMode = "checkout"
				if rp.DefaultBranch != "" && params.Branch == "" {
					params.Branch = rp.DefaultBranch
				}
				reportStep("clone_repo", "", rp.RootPath, "done", "")
			} else {
				errMsg := "failed to clone project repository into sandbox"
				reportStep("clone_repo", "", "", "error", errMsg)
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				return errors.New(errMsg)
			}
			reportStep("create_thread", "", "", "running", "")
		} else if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", params.Branch, "running", "")
		} else {
			reportStep("create_thread", "", "", "running", "")
		}
		err := st.Backend.Call(ctx, protocol.MethodCaptainCreate, params, &created)
		if err != nil || strings.TrimSpace(created.ID) == "" {
			if hasCreatedSB {
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				hasRemoteProj = false
			}
			if err != nil {
				return err
			}
			return errors.New("daemon returned empty Captain ID")
		}
		if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", created.Branch, "done", "")
		}
		reportStep("create_thread", "", "", "done", "")
		return nil
	}, func(err error) {
		if err != nil {
			st.FailPendingLaunch(pendingID, err.Error())
			st.PushToast(state.ToastError, "Could not launch Captain", err.Error())
			return
		}
		if created.ID == "" {
			msg := "daemon returned empty Captain ID"
			st.FailPendingLaunch(pendingID, msg)
			st.PushToast(state.ToastError, "Could not launch Captain", msg)
			return
		}
		if hasCreatedSB {
			st.ApplyCreatedSandbox(createdSB)
		}
		if hasRemoteProj {
			st.UpsertProject(remoteProj)
		}
		created.Kind = protocol.ThreadKindCaptain
		if created.Title == "" {
			if snap.Title != "" {
				created.Title = snap.Title
			} else if pName := projectNameByID(st, params.ProjectID); pName != "" {
				created.Title = pName + " Captain"
			} else {
				created.Title = "Captain"
			}
		}
		if created.HostID == "" && params.HostID != "" {
			created.HostID = params.HostID
		}
		if created.ProjectID == "" {
			created.ProjectID = params.ProjectID
		}
		if created.ProviderID == "" {
			created.ProviderID = params.ProviderID
		}
		if created.ModelID == "" {
			created.ModelID = params.ModelID
		}
		if created.Effort == "" {
			created.Effort = params.Effort
		}
		if created.Speed == "" {
			created.Speed = params.Speed
		}
		if created.PermissionMode == "" {
			created.PermissionMode = params.PermissionMode
		}
		st.CompletePendingLaunch(pendingID, created)
		if s.ActiveThreadID == pendingID {
			s.ActiveThreadID = created.ID
		}
		if s.LastThreadID == pendingID {
			s.LastThreadID = created.ID
		}
	})
}

func collectAgentsView(st *state.AppState) (activeRuns, captains, crew []protocol.Thread) {
	if st == nil {
		return nil, nil, nil
	}
	seenCaptains := make(map[string]bool)
	for _, capThread := range st.Captains {
		if capThread.Archived || capThread.ArchivedAt != nil {
			continue
		}
		seenCaptains[capThread.ID] = true
		captains = append(captains, capThread)
	}

	for _, th := range st.Threads {
		if th.Archived || th.ArchivedAt != nil {
			continue
		}
		if th.Status == protocol.ThreadStatusWorking || th.Status == protocol.ThreadStatusWaiting || th.ActiveRunID != "" || len(st.PendingRequestsFor(th.ID)) > 0 {
			activeRuns = append(activeRuns, th)
		}
		if th.Kind == protocol.ThreadKindCaptain && !seenCaptains[th.ID] {
			seenCaptains[th.ID] = true
			captains = append(captains, th)
		}
		if th.Kind == protocol.ThreadKindSubagent || th.ParentThreadID != "" || (th.CaptainID != "" && th.Kind != protocol.ThreadKindCaptain) {
			crew = append(crew, th)
		}
	}
	sortThreadsDesc(activeRuns)
	sortThreadsDesc(captains)
	sortThreadsDesc(crew)
	return activeRuns, captains, crew
}

func agentStatusLabel(st *state.AppState, th protocol.Thread) string {
	if pl := st.PendingLaunch(th.ID); pl != nil {
		if pl.Failed {
			return "Failed"
		}
		return "Setting up"
	}
	if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
		return "Waiting"
	}
	if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" {
		return "Running"
	}
	if th.Status == protocol.ThreadStatusError {
		return "Error"
	}
	return "Idle"
}

// agentModelLabel names a thread's model. A remote host that has not reported
// its models yet falls back to the hub's names before the raw model ID.
func agentModelLabel(st *state.AppState, hostID, modelID string) string {
	if _, ok := findMobileModelInfo(st, hostID, "", modelID); !ok {
		hostID = ""
	}
	return shortModelLabel(st, hostID, modelID)
}

func initialGlyph(s string) string {
	s = strings.TrimSpace(s)
	if r, _ := utf8.DecodeRuneInString(s); r != utf8.RuneError && r != 0 {
		return string(unicode.ToUpper(r))
	}
	return "A"
}
