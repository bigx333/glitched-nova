package mobile

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

var mobileSandboxProviders = []struct {
	ID   protocol.SandboxProviderID
	Name string
}{
	{protocol.SandboxProviderBoat, "boat.dev"},
	{protocol.SandboxProviderDocker, "Docker"},
	{protocol.SandboxProviderDaytona, "Daytona"},
	{protocol.SandboxProviderSprites, "Sprites"},
	{protocol.SandboxProviderE2B, "E2B"},
}

func renderMachinesTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	if !s.HubsFetched && st.Hubs != nil {
		s.HubsFetched = true
		st.RefreshHubs()
	}
	if !s.MachinesFetched && !s.MachinesLoading && len(st.Hosts) == 0 && len(st.Sandboxes) == 0 {
		s.MachinesLoading = true
		fetchMobileMachines(st, s)
	}

	ui.Scroll(c.Key("mobile-machines-scroll")).
		TrackScroll(&s.MachinesScroll).
		Fill().
		Children(func() {
			ui.Column(c).
				FillWidth().
				Padding(12, 0, 36, 0).
				Gap(20).
				Children(func() {
					renderActiveHubSection(c, st, s, p)
					renderRemoteMachinesSection(c, st, p)
					renderSandboxesSection(c, st, s, p)
					renderAppearanceSection(c, st, p)
					renderMobilePreferencesSection(c, st, p)
				})
		})
}

func fetchMobileMachines(st *state.AppState, s *Shell) {
	var (
		hostsRes  protocol.HostListResult
		sbProvRes protocol.SandboxProvidersResult
		sbListRes protocol.SandboxListResult
		gotHosts  bool
		gotProv   bool
		gotSB     bool
	)
	runBackend(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodHostList, protocol.HostListParams{IncludeDisabled: true}, &hostsRes); err == nil {
			gotHosts = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodSandboxProviders, nil, &sbProvRes); err == nil {
			gotProv = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodSandboxList, protocol.SandboxListParams{}, &sbListRes); err == nil {
			gotSB = true
		}
		return nil
	}, func(_ error) {
		s.MachinesLoading = false
		s.MachinesFetched = true
		if gotHosts && len(hostsRes.Hosts) > 0 {
			st.Hosts = hostsRes.Hosts
		}
		if gotProv && len(sbProvRes.Providers) > 0 {
			st.SandboxProviders = sbProvRes.Providers
		}
		if gotSB && len(sbListRes.Sandboxes) > 0 {
			st.Sandboxes = sbListRes.Sandboxes
		}
	})
}

func renderActiveHubSection(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	active := st.ActiveHub
	if active.ID == "" {
		active = state.DefaultLocalHubProfile()
	}
	hubTitle := nonEmpty(active.Name, st.ActiveHubLabel())
	var meta []string
	if active.Address != "" {
		meta = append(meta, active.Address)
	}
	if active.Platform != "" || active.Arch != "" {
		meta = append(meta, strings.Trim(active.Platform+"/"+active.Arch, "/"))
	}
	if active.Version != "" {
		meta = append(meta, active.Version)
	}

	connDot := p.Green
	connText := "Connected"
	switch {
	case st.HubSwitching:
		connDot = p.Accent
		connText = "Switching…"
	case st.Connection == state.ConnReconnecting:
		connDot = p.Amber
		connText = "Reconnecting"
	case st.Connection != state.ConnConnected:
		connDot = p.Red
		connText = "Offline"
	}

	umobile.Section(c.Key("mach-sec-hub"), "Active hub", func() {
		umobile.ListRow(c.Key("mach-active-hub"), umobile.RowOptions{
			Title:    hubTitle,
			Subtitle: strings.Join(meta, " · "),
			Leading: func() {
				ui.Box(c).Size(10, 10).Radius(5).Background(connDot).Shrink(0)
			},
			Trailing: func() {
				ui.Text(c, connText).FontSize(12).FontWeight(500).TextColor(connDot).SingleLine()
			},
		})

		for _, h := range st.SavedHubs {
			hub := h
			if hub.ID == active.ID {
				continue
			}
			sub := nonEmpty(hub.Address, hub.Hostname)
			if umobile.ListRow(c.Key("mach-saved-hub-"+hub.ID), umobile.RowOptions{
				Title:      nonEmpty(hub.Name, hub.ID),
				Subtitle:   sub,
				Disclosure: true,
				Trailing: func() {
					ui.Text(c, "Switch").FontSize(13).FontWeight(500).TextColor(p.Accent)
				},
			}).Clicked() {
				mygo.Haptics.Selection()
				switchHub(st, s, hub.ID)
			}
		}

		if umobile.ListRow(c.Key("mach-connect-new-hub"), umobile.RowOptions{
			Title:      "Connect new hub",
			Subtitle:   "Pair with NOVA-XXXX-XXXX code or URL + Token",
			Disclosure: true,
		}).Clicked() {
			mygo.Haptics.Selection()
			s.HubStatusMsg = ""
			s.HubStatusIsErr = false
			s.HubPairSheetOpen = true
		}
	})
}

func renderRemoteMachinesSection(c *ui.Context, st *state.AppState, p theme.Palette) {
	umobile.Section(c.Key("mach-sec-hosts"), "Remote machines", func() {
		if len(st.Hosts) == 0 {
			umobile.ListRow(c.Key("mach-hosts-empty"), umobile.RowOptions{
				Title:    st.ActiveHubLabel(),
				Subtitle: "Primary hub host",
				Leading: func() {
					ui.Box(c).Size(10, 10).Radius(5).Background(p.Green).Shrink(0)
				},
			})
			return
		}
		for _, host := range st.Hosts {
			h := host
			dotCol := hostStatusColor(p, h.Status)
			var parts []string
			if h.Platform != "" || h.Arch != "" {
				parts = append(parts, strings.Trim(h.Platform+"/"+h.Arch, "/"))
			}
			if h.ActiveRuns > 0 {
				parts = append(parts, fmt.Sprintf("%d active", h.ActiveRuns))
			}
			if h.LatencyMs > 0 {
				parts = append(parts, fmt.Sprintf("%dms", h.LatencyMs))
			}
			if len(parts) == 0 && h.Address != "" {
				parts = append(parts, h.Address)
			}
			umobile.ListRow(c.Key("mach-host-"+h.ID), umobile.RowOptions{
				Title:    nonEmpty(h.Name, nonEmpty(h.Hostname, h.ID)),
				Subtitle: strings.Join(parts, " · "),
				Leading: func() {
					ui.Box(c).Size(10, 10).Radius(5).Background(dotCol).Shrink(0)
				},
				Trailing: func() {
					ui.Text(c, string(h.Status)).FontSize(12).TextColor(p.TextMuted).SingleLine()
				},
			})
		}
	})
}

func mobileLinkedCaptainForSandbox(st *state.AppState, sb protocol.SandboxInstance) (protocol.Thread, bool) {
	hostID := strings.TrimSpace(sb.HostID)
	if st == nil || hostID == "" {
		return protocol.Thread{}, false
	}
	for _, th := range st.Captains {
		if !th.Archived && th.ID != "" && th.HostID == hostID {
			return th, true
		}
	}
	for _, th := range st.Threads {
		if !th.Archived && th.ID != "" && th.Kind == protocol.ThreadKindCaptain && th.HostID == hostID {
			return th, true
		}
	}
	return protocol.Thread{}, false
}

func renderSandboxesSection(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	umobile.Section(c.Key("mach-sec-sandboxes"), "Sandboxes (BYOA/K)", func() {
		for _, sandbox := range st.Sandboxes {
			sb := sandbox
			running := sb.State == "running" || sb.State == "starting"
			busy := s.SandboxBusy[sb.ID]
			dotCol := p.TextMuted
			if sb.State == "running" {
				dotCol = p.Green
			} else if sb.State == "starting" || sb.State == "stopping" {
				dotCol = p.Amber
			} else if sb.State == "error" {
				dotCol = p.Red
			}

			var parts []string
			parts = append(parts, state.SandboxProviderShortName(sb.ProviderID))
			if sb.Size != "" {
				parts = append(parts, sb.Size)
			}
			if sb.State != "" {
				parts = append(parts, sb.State)
			}

			linkedCap, isLinked := mobileLinkedCaptainForSandbox(st, sb)
			if isLinked {
				capTitle := nonEmpty(strings.TrimSpace(linkedCap.Title), linkedCap.ID)
				parts = append(parts, "Linked to Captain "+capTitle)
				capID := linkedCap.ID
				if umobile.ListRow(c.Key("mach-sb-"+sb.ID), umobile.RowOptions{
					Title:      nonEmpty(sb.Name, sb.ID),
					Subtitle:   strings.Join(parts, " · "),
					Disclosure: true,
					Leading: func() {
						ui.Box(c).Size(10, 10).Radius(5).Background(dotCol).Shrink(0)
					},
					Trailing: func() {
						ui.Text(c, "Open Captain").FontSize(13).FontWeight(500).TextColor(p.Accent).SingleLine()
					},
				}).Clicked() {
					mygo.Haptics.Selection()
					s.openThread(st, capID)
				}
				continue
			}

			actionLabel := "Start"
			actionBG := p.AccentSoft
			actionFG := p.AccentInk
			if running {
				actionLabel = "Stop"
				actionBG = p.DangerSoft
				actionFG = p.Red
			}
			if busy {
				actionLabel = "…"
			}

			umobile.ListRow(c.Key("mach-sb-"+sb.ID), umobile.RowOptions{
				Title:    nonEmpty(sb.Name, sb.ID),
				Subtitle: strings.Join(parts, " · "),
				Leading: func() {
					ui.Box(c).Size(10, 10).Radius(5).Background(dotCol).Shrink(0)
				},
				Trailing: func() {
					btn := ui.Row(c.Key("sb-toggle-"+sb.ID)).
						MinHeight(36).
						MinWidth(68).
						Padding(6, 12).
						Center().
						Radius(10).
						Background(actionBG).
						Role(ui.RoleButton).
						Label(actionLabel + " " + nonEmpty(sb.Name, sb.ID)).
						Disabled(busy).
						OnClick(func() {
							mygo.Haptics.Light()
							toggleSandboxState(st, s, sb, !running)
						})
					btn.Children(func() {
						ui.Text(c, actionLabel).FontSize(13).FontWeight(600).TextColor(actionFG).SingleLine()
					})
				},
			})
		}

		if umobile.ListRow(c.Key("mach-new-sandbox"), umobile.RowOptions{
			Title:      "New sandbox",
			Subtitle:   "Launch on boat.dev, Docker, Daytona, Sprites, or E2B",
			Disclosure: true,
		}).Clicked() {
			mygo.Haptics.Selection()
			s.NewSandboxError = ""
			s.NewSandboxSheetOpen = true
		}
	})
}

func toggleSandboxState(st *state.AppState, s *Shell, sb protocol.SandboxInstance, start bool) {
	if st == nil || st.Backend == nil || s.SandboxBusy[sb.ID] {
		return
	}
	s.SandboxBusy[sb.ID] = true
	method := protocol.MethodSandboxStop
	targetState := "stopped"
	timeout := 15 * time.Second
	if start {
		method = protocol.MethodSandboxStart
		targetState = "running"
		timeout = state.SandboxProvisionTimeout
	}
	var updated protocol.SandboxInstance
	runBackendWithTimeout(st, timeout, func(ctx context.Context) error {
		return st.Backend.Call(ctx, method, protocol.SandboxActionParams{
			ProviderID: sb.ProviderID,
			SandboxID:  sb.ID,
			HostID:     sb.HostID,
		}, &updated)
	}, func(err error) {
		s.SandboxBusy[sb.ID] = false
		if err != nil {
			st.PushToast(state.ToastError, "Sandbox action failed", err.Error())
			return
		}
		if updated.ID != "" {
			st.UpsertSandbox(updated)
		} else {
			sb.State = targetState
			st.UpsertSandbox(sb)
		}
	})
}

func renderAppearanceSection(c *ui.Context, st *state.AppState, p theme.Palette) {
	umobile.Section(c.Key("mach-sec-appearance"), "Appearance", func() {
		// Theme mode segmented selector (System / Light / Dark)
		ui.Column(c.Key("mach-theme-row")).
			FillWidth().
			Padding(12, 16).
			Gap(10).
			Children(func() {
				ui.Text(c, "Theme").FontSize(14).FontWeight(500).TextColor(p.Text)
				modeIdx := 0
				switch st.ThemeMode {
				case "light":
					modeIdx = 1
				case "dark":
					modeIdx = 2
				}
				renderSegmentedControl(c, "mobile-theme-mode", p, modeIdx, []string{"System", "Light", "Dark"}, func(idx int) {
					switch idx {
					case 0:
						st.SetThemeMode("system")
					case 1:
						st.SetThemeMode("light")
					case 2:
						st.SetThemeMode("dark")
					}
					persistPreferences(st)
				})
			})

		// Coordinated Theme presets (Glitched is the implicit built-in default)
		activePresetID := st.ActiveThemePresetID()
		ui.Column(c.Key("mach-themes-row")).
			FillWidth().
			Padding(12, 16).
			Gap(10).
			Children(func() {
				ui.Text(c, "Themes").FontSize(14).FontWeight(500).TextColor(p.Text)
				ui.ScrollHorizontal(c.Key("mobile-theme-presets")).
					FillWidth().
					Gap(8).
					Children(func() {
						for _, tp := range theme.BuiltInPresets {
							preset := tp
							selected := strings.EqualFold(activePresetID, preset.ID)
							bgCol, _ := theme.ParseHex(preset.BgHex)
							if bgCol == (ui.Color{}) {
								bgCol = p.Canvas
							}
							surfCol, _ := theme.ParseHex(preset.SurfaceHex)
							if surfCol == (ui.Color{}) {
								surfCol = p.Surface
							}
							accCol, _ := theme.ParseHex(preset.AccentHex)
							if accCol == (ui.Color{}) {
								accCol = p.Accent
							}
							renderMobileThemeChip(c, preset.ID, preset.Name, bgCol, surfCol, accCol, selected, p, func() {
								mygo.Haptics.Selection()
								st.ApplyThemePreset(preset)
								persistPreferences(st)
							})
						}
					})
			})

		// Unified Background mode selector
		bgOptions := []struct {
			ID    string
			Label string
		}{
			{theme.BgEffectWind, "Wind"},
			{theme.BgEffectColor, "Color"},
			{theme.BgEffectAurora, "Aurora"},
			{theme.BgEffectDots, "Dot Grid"},
			{theme.BgEffectStars, "Starfield"},
			{theme.BgEffectImage, "Image"},
		}
		activeBg := st.ActiveBackgroundMode()
		ui.Column(c.Key("pref-bg-mode")).
			FillWidth().
			Padding(12, 16).
			Gap(10).
			Children(func() {
				ui.Text(c, "Background").FontSize(14).FontWeight(500).TextColor(p.Text)
				ui.ScrollHorizontal(c.Key("mobile-bg-modes")).
					FillWidth().
					Gap(8).
					Children(func() {
						for _, opt := range bgOptions {
							mode := opt
							selected := activeBg == mode.ID
							pill := ui.Row(c.Key("bg-chip-"+mode.ID)).
								MinHeight(36).
								Padding(6, 12).
								AlignItems(ui.Center).
								Radius(10).
								Role(ui.RoleButton).
								Label("Background " + mode.Label).
								Checked(selected).
								Shrink(0).
								OnClick(func() {
									mygo.Haptics.Selection()
									st.Preferences.BackgroundMode = mode.ID
									st.Preferences.WindBackground = (mode.ID == theme.BgEffectWind)
									persistPreferences(st)
								})
							if selected {
								pill.Background(p.AccentSoft).Border(1.5, p.Accent)
							} else {
								pill.Background(p.Canvas).Border(1, p.Border)
							}
							pill.Children(func() {
								col := p.TextMuted
								if selected {
									col = p.AccentInk
								}
								ui.Text(c, mode.Label).FontSize(12.5).FontWeight(500).TextColor(col).SingleLine()
							})
						}
					})
			})
	})
}

func renderMobileThemeChip(
	c *ui.Context,
	id, name string,
	bgCol, surfCol, accCol ui.Color,
	selected bool,
	p theme.Palette,
	onClick func(),
) {
	card := ui.Column(c.Key("theme-chip-"+id)).
		Width(116).
		Padding(8).
		Gap(6).
		Radius(12).
		Background(p.Canvas).
		Role(ui.RoleButton).
		Label("Theme " + name).
		Checked(selected).
		Shrink(0).
		OnClick(onClick)
	if selected {
		card.Border(2, p.Accent)
	} else {
		card.Border(1, p.Border)
	}
	card.Children(func() {
		ui.Row(c).
			FillWidth().
			Height(32).
			Padding(5).
			Gap(4).
			Radius(7).
			Background(bgCol).
			Border(0.5, p.Border).
			AlignItems(ui.Center).
			Children(func() {
				ui.Box(c).Size(14, 14).Radius(4).Background(accCol)
				ui.Box(c).Size(14, 14).Radius(4).Background(surfCol).Border(0.5, p.Border)
				ui.Box(c).Size(14, 14).Radius(4).Background(bgCol).Border(0.5, p.Border)
			})
		lblCol := p.TextMuted
		if selected {
			lblCol = p.Text
		}
		ui.Text(c, name).FontSize(11.5).FontWeight(500).TextColor(lblCol).SingleLine()
	})
}

func ensureMobileBoolPref(ptr **bool, defaultVal bool) *bool {
	if *ptr == nil {
		v := defaultVal
		*ptr = &v
	}
	return *ptr
}

func renderMobilePreferencesSection(c *ui.Context, st *state.AppState, p theme.Palette) {
	umobile.Section(c.Key("mach-sec-prefs"), "Preferences", func() {
		umobile.ListRow(c.Key("pref-notifs"), umobile.RowOptions{
			Title:    "Notifications",
			Subtitle: "Alert when an agent finishes or needs approval",
			Trailing: func() {
				if umobile.Switch(c.Key("sw-notifs"), &st.Preferences.SystemNotifications).Changed() {
					persistPreferences(st)
				}
			},
		})
		umobile.ListRow(c.Key("pref-awake"), umobile.RowOptions{
			Title:    "Keep hub awake",
			Subtitle: "Prevent host idle sleep while runs are active",
			Trailing: func() {
				if umobile.Switch(c.Key("sw-awake"), &st.Preferences.KeepAwake).Changed() {
					persistPreferences(st)
				}
			},
		})
		umobile.ListRow(c.Key("pref-compact-expire"), umobile.RowOptions{
			Title:    "Compact before cache expires",
			Subtitle: "Auto-compact idle threads over 200k tokens before their 1-hour cache expires (Claude Code, and Gemini on Antigravity).",
			Trailing: func() {
				compactPtr := ensureMobileBoolPref(&st.Preferences.CompactBeforeExpire, true)
				if umobile.Switch(c.Key("sw-compact-expire"), compactPtr).Label("Toggle Compact before cache expires").Changed() {
					persistPreferences(st)
				}
			},
		})
		umobile.ListRow(c.Key("pref-cli-updates"), umobile.RowOptions{
			Title:    "Check for CLI updates",
			Subtitle: "Check connected servers periodically for newer CLI versions",
			Trailing: func() {
				cliPtr := ensureMobileBoolPref(&st.Preferences.CheckCLIUpdates, true)
				if umobile.Switch(c.Key("sw-cli-updates"), cliPtr).Label("Toggle Check for CLI updates").Changed() {
					persistPreferences(st)
				}
			},
		})
		checkTitle := "Check now"
		checkSub := "Check connected machines for CLI updates"
		if st.CLIUpdatesLoading {
			checkTitle = "Checking…"
			checkSub = "Checking connected provider CLIs"
		} else if n := len(st.OutdatedCLIUpdates()); n > 0 {
			checkSub = fmt.Sprintf("%d update(s) available", n)
		}
		if umobile.ListRow(c.Key("pref-cli-check-now"), umobile.RowOptions{
			Title:      checkTitle,
			Subtitle:   checkSub,
			Disclosure: true,
			Trailing: func() {
				ui.Text(c, "Check now").FontSize(13).FontWeight(500).TextColor(p.Accent).SingleLine()
			},
		}).Clicked() {
			if !st.CLIUpdatesLoading {
				mygo.Haptics.Selection()
				checkMobileCLIUpdatesNow(st)
			}
		}
	})
}

// --- Connect New Hub Sheet ---

func renderHubPairSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	bg := p.Surface
	umobile.Sheet(c, &s.HubPairSheetOpen, umobile.SheetOptions{
		Detents:    []float32{0.72, 0.92},
		Background: &bg,
		Label:      "Connect new hub",
	}, func() {
		ui.Scroll(c.Key("mobile-hub-sheet-scroll")).Fill().Children(func() {
			ui.Column(c).FillWidth().Padding(8, 16, 24, 16).Gap(14).Children(func() {
				ui.Text(c, "Connect new hub").FontSize(18).FontWeight(600).TextColor(p.Text)
				renderHubConnectForm(c, st, s, p, "sheet", true)
			})
		})
	})
}

// --- New Sandbox Sheet ---

func renderNewSandboxSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	bg := p.Surface
	umobile.Sheet(c, &s.NewSandboxSheetOpen, umobile.SheetOptions{
		Detents:    []float32{0.72, 0.92},
		Background: &bg,
		Label:      "New sandbox",
	}, func() {
		ui.Scroll(c.Key("mobile-sandbox-sheet-scroll")).Fill().Children(func() {
			ui.Column(c).FillWidth().Padding(8, 16, 24, 16).Gap(14).Children(func() {
				ui.Text(c, "New sandbox").FontSize(18).FontWeight(600).TextColor(p.Text)

				// Provider selector pills
				ui.Column(c).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Provider").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
					ui.Row(c.Key("sb-prov-pills")).FillWidth().Wrap().Gap(8).Children(func() {
						for _, sp := range mobileSandboxProviders {
							prov := sp
							active := s.NewSandboxProvider == prov.ID
							pill := ui.Row(c.Key("sb-prov-"+string(prov.ID))).
								MinHeight(40).
								Padding(8, 14).
								AlignItems(ui.Center).
								Radius(12).
								Role(ui.RoleButton).
								Label(prov.Name).
								Checked(active).
								OnClick(func() {
									mygo.Haptics.Selection()
									s.NewSandboxProvider = prov.ID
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
								ui.Text(c, prov.Name).FontSize(13).FontWeight(500).TextColor(col).SingleLine()
							})
						}
					})
				})

				// Size selector
				sizes := []string{"small", "default", "large"}
				sizeIdx := 1
				for i, sz := range sizes {
					if sz == s.NewSandboxSize {
						sizeIdx = i
					}
				}
				ui.Column(c).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Size").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
					renderSegmentedControl(c, "sb-size-seg", p, sizeIdx, []string{"Small", "Default", "Large"}, func(idx int) {
						s.NewSandboxSize = sizes[idx]
					})
				})

				ui.Column(c).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Name (optional)").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
					ui.TextInput(c.Key("sb-name-in"), &s.NewSandboxName).
						FillWidth().
						MinHeight(48).
						Padding(12, 14).
						Radius(12).
						Background(p.Canvas).
						Border(1, p.Border).
						FontSize(15).
						Placeholder("agent-worker-1").
						Label("Sandbox name")
				})

				ui.Column(c).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Repository URL (optional)").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
					ui.TextInput(c.Key("sb-repo-in"), &s.NewSandboxRepoURL).
						FillWidth().
						MinHeight(48).
						Padding(12, 14).
						Radius(12).
						Background(p.Canvas).
						Border(1, p.Border).
						FontSize(15).
						Placeholder("https://github.com/org/repo.git").
						Keyboard(ui.KeyboardURL).
						Capitalize(ui.CapitalizeNone).
						Autocorrect(false).
						Label("Sandbox repository URL")
				})

				if s.NewSandboxError != "" {
					ui.Text(c, s.NewSandboxError).FontSize(13).TextColor(p.Red)
				}

				btnLbl := "Create sandbox"
				if s.NewSandboxBusy {
					btnLbl = "Creating…"
				}
				btn := ui.Row(c.Key("sb-create-btn")).
					FillWidth().
					MinHeight(48).
					Center().
					Radius(12).
					Background(p.Accent).
					Role(ui.RoleButton).
					Label(btnLbl).
					Disabled(s.NewSandboxBusy).
					OnClick(func() {
						createMobileSandbox(st, s)
					})
				if s.NewSandboxBusy {
					btn.Opacity(0.55)
				}
				btn.Children(func() {
					ui.Text(c, btnLbl).FontSize(15).FontWeight(600).TextColor(p.AccentText)
				})
			})
		})
	})
}

func createMobileSandbox(st *state.AppState, s *Shell) {
	if st == nil || st.Backend == nil || s.NewSandboxBusy {
		return
	}
	s.NewSandboxBusy = true
	s.NewSandboxError = ""
	params := protocol.SandboxCreateParams{
		ProviderID: s.NewSandboxProvider,
		Name:       strings.TrimSpace(s.NewSandboxName),
		Size:       s.NewSandboxSize,
		RepoURL:    strings.TrimSpace(s.NewSandboxRepoURL),
	}
	var res protocol.SandboxCreateResult
	runBackendWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodSandboxCreate, params, &res)
	}, func(err error) {
		s.NewSandboxBusy = false
		if err != nil {
			s.NewSandboxError = err.Error()
			mygo.Haptics.Error()
			return
		}
		mygo.Haptics.Success()
		if res.Sandbox.ID != "" {
			st.UpsertSandbox(res.Sandbox)
		}
		if res.Host != nil && res.Host.ID != "" {
			st.UpsertHost(*res.Host)
		}
		s.NewSandboxName = ""
		s.NewSandboxRepoURL = ""
		s.NewSandboxSheetOpen = false
	})
}

func hostStatusColor(p theme.Palette, status protocol.HostStatus) ui.Color {
	switch status {
	case protocol.HostStatusOnline:
		return p.Green
	case protocol.HostStatusConnecting, protocol.HostStatusProvisioning:
		return p.Amber
	case protocol.HostStatusError:
		return p.Red
	default:
		return p.TextMuted
	}
}
