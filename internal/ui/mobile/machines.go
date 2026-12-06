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
				Padding(12, ScreenMargin, 36, ScreenMargin).
				Gap(GroupGap).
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

// machineSection draws a titled Group of the Machines tab.
func machineSection(c *ui.Context, key, title string, rows func()) {
	ui.Column(c.Key(key)).FillWidth().Children(func() {
		SectionLabel(c, theme.SectionLabelSpec{Title: title})
		Group(c, rows)
	})
}

// statusDot is the leading status of a host row, centered in the leading slot.
func statusDot(c *ui.Context, col ui.Color) {
	ui.Box(c).Size(8, 8).Radius(4).Background(col).Shrink(0)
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

	connDot, connInk := p.Success, p.Tone(theme.ToneSuccess).Ink
	connText := "Connected"
	switch {
	case st.HubSwitching:
		connDot, connInk = p.Accent, p.TextMuted
		connText = "Switching…"
	case st.Connection == state.ConnReconnecting:
		connDot, connInk = p.Warning, p.Tone(theme.ToneWarning).Ink
		connText = "Reconnecting"
	case st.Connection != state.ConnConnected:
		connDot, connInk = p.TextFaint, p.TextFaint
		connText = "Offline"
	}

	machineSection(c, "mach-sec-hub", "Active hub", func() {
		GroupRow(c, "mach-active-hub", GroupRowSpec{
			Leading:  func() { statusDot(c, connDot) },
			Title:    hubTitle,
			Subtitle: strings.Join(meta, " · "),
			Trailing: func() { Label(c, Meta, connText, connInk).SingleLine().Shrink(0) },
			Static:   true,
		})

		for _, h := range st.SavedHubs {
			hub := h
			if hub.ID == active.ID {
				continue
			}
			switchTo := func() {
				mygo.Haptics.Selection()
				switchHub(st, s, hub.ID)
			}
			GroupRow(c, "mach-saved-hub-"+hub.ID, GroupRowSpec{
				Leading:  func() { IconTile(c, "externaldrive", nil) },
				Title:    nonEmpty(hub.Name, hub.ID),
				Subtitle: nonEmpty(hub.Address, hub.Hostname),
				Trailing: func() {
					Button(c, "mach-switch-hub-"+hub.ID, ButtonSpec{
						Variant:     ButtonTonal,
						Compact:     true,
						Label:       "Switch",
						AccessLabel: "Switch to " + nonEmpty(hub.Name, hub.ID),
					}).OnClick(switchTo)
				},
			}).OnClick(switchTo)
		}

		if GroupRow(c, "mach-connect-new-hub", GroupRowSpec{
			Leading:  func() { IconTile(c, "plus", nil) },
			Title:    "Connect new hub",
			Subtitle: "Pair with NOVA-XXXX-XXXX code or URL + Token",
			Chevron:  true,
		}).Clicked() {
			mygo.Haptics.Selection()
			s.HubStatusMsg = ""
			s.HubStatusIsErr = false
			s.HubPairSheetOpen = true
		}
	})
}

func renderRemoteMachinesSection(c *ui.Context, st *state.AppState, p theme.Palette) {
	machineSection(c, "mach-sec-hosts", "Remote machines", func() {
		if len(st.Hosts) == 0 {
			GroupRow(c, "mach-hosts-empty", GroupRowSpec{
				Leading:  func() { statusDot(c, p.Success) },
				Title:    st.ActiveHubLabel(),
				Subtitle: "Primary hub host",
				Static:   true,
			})
			return
		}
		for _, host := range st.Hosts {
			h := host
			dotCol, ink := hostStatusColor(p, h.Status)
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
			GroupRow(c, "mach-host-"+h.ID, GroupRowSpec{
				Leading:  func() { statusDot(c, dotCol) },
				Title:    nonEmpty(h.Name, nonEmpty(h.Hostname, h.ID)),
				Subtitle: strings.Join(parts, " · "),
				Trailing: func() { Label(c, Meta, hostStatusLabel(h.Status), ink).SingleLine().Shrink(0) },
				Static:   true,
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
	machineSection(c, "mach-sec-sandboxes", "Sandboxes (BYOA/K)", func() {
		for _, sandbox := range st.Sandboxes {
			sb := sandbox
			running := sb.State == "running" || sb.State == "starting"
			busy := s.SandboxBusy[sb.ID]
			dotCol := p.TextFaint
			switch sb.State {
			case "running":
				dotCol = p.Success
			case "starting", "stopping":
				dotCol = p.Warning
			case "error":
				dotCol = p.Danger
			}

			var parts []string
			parts = append(parts, state.SandboxProviderShortName(sb.ProviderID))
			if sb.Size != "" {
				parts = append(parts, sb.Size)
			}
			if sb.State != "" {
				parts = append(parts, sb.State)
			}
			name := nonEmpty(sb.Name, sb.ID)

			linkedCap, isLinked := mobileLinkedCaptainForSandbox(st, sb)
			if isLinked {
				capTitle := nonEmpty(strings.TrimSpace(linkedCap.Title), linkedCap.ID)
				parts = append(parts, "Linked to Captain "+capTitle)
				capID := linkedCap.ID
				openCaptain := func() {
					mygo.Haptics.Selection()
					s.openThread(st, capID)
				}
				GroupRow(c, "mach-sb-"+sb.ID, GroupRowSpec{
					Leading:  func() { statusDot(c, dotCol) },
					Title:    name,
					Subtitle: strings.Join(parts, " · "),
					Trailing: func() {
						Button(c, "mach-sb-open-"+sb.ID, ButtonSpec{
							Variant:     ButtonGhost,
							Compact:     true,
							Label:       "Open Captain",
							AccessLabel: "Open Captain " + capTitle,
						}).OnClick(openCaptain)
					},
				}).OnClick(openCaptain)
				continue
			}

			actionLabel, tone := "Start", theme.ToneAccent
			if running {
				actionLabel, tone = "Stop", theme.ToneDanger
			}
			GroupRow(c, "mach-sb-"+sb.ID, GroupRowSpec{
				Leading:  func() { statusDot(c, dotCol) },
				Title:    name,
				Subtitle: strings.Join(parts, " · "),
				Static:   true,
				Trailing: func() {
					Button(c, "sb-toggle-"+sb.ID, ButtonSpec{
						Variant:     ButtonTonal,
						Compact:     true,
						Tone:        tone,
						Label:       actionLabel,
						AccessLabel: actionLabel + " " + name,
						Loading:     busy,
						Disabled:    busy,
					}).OnClick(func() {
						mygo.Haptics.Light()
						toggleSandboxState(st, s, sb, !running)
					})
				},
			})
		}

		if GroupRow(c, "mach-new-sandbox", GroupRowSpec{
			Leading:  func() { IconTile(c, "plus", nil) },
			Title:    "New sandbox",
			Subtitle: "Launch on boat.dev, Docker, Daytona, Sprites, or E2B",
			Chevron:  true,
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

// settingRow is a custom row in a Group: a title over its control.
func settingRow(c *ui.Context, key, title string, control func()) {
	RowSeparator(c, ScreenMargin)
	ui.Column(c.Key(key)).FillWidth().Padding(14, 0, 12, 0).Gap(10).Children(func() {
		Label(c, RowTitle, title, theme.Current(c).Text).Padding(0, ScreenMargin)
		control()
	})
}

// edgeScroll lays items in one row that scrolls sideways from edge to edge
// of its group or sheet. The trailing edge fades, so an item that does not
// fit reads as more to scroll to, not as a cut label.
func edgeScroll(c *ui.Context, key string, items func()) {
	black := ui.RGB(0, 0, 0)
	ui.ScrollHorizontal(c.Key(key)).
		FillWidth().
		MaskLinearGradient(ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{{Color: black, At: 0}, {Color: black, At: 0.86}, {Color: ui.Transparent, At: 1}}}).
		Children(func() {
			ui.Row(c).Padding(0, ScreenMargin).Gap(8).Children(items)
		})
}

func renderAppearanceSection(c *ui.Context, st *state.AppState, p theme.Palette) {
	machineSection(c, "mach-sec-appearance", "Appearance", func() {
		settingRow(c, "mach-theme-row", "Theme", func() {
			modeIdx := 0
			switch st.ThemeMode {
			case "light":
				modeIdx = 1
			case "dark":
				modeIdx = 2
			}
			ui.Row(c).FillWidth().Padding(0, ScreenMargin).Children(func() {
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
		})

		// Coordinated Theme presets (Glitched is the implicit built-in default)
		activePresetID := st.ActiveThemePresetID()
		settingRow(c, "mach-themes-row", "Themes", func() {
			edgeScroll(c, "mobile-theme-presets", func() {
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
		settingRow(c, "pref-bg-mode", "Background", func() {
			edgeScroll(c, "mobile-bg-modes", func() {
				for _, opt := range bgOptions {
					mode := opt
					ChoiceChip(c, "bg-chip-"+mode.ID, ChoiceChipSpec{
						Label:       mode.Label,
						Selected:    activeBg == mode.ID,
						AccessLabel: "Background " + mode.Label,
					}).OnClick(func() {
						mygo.Haptics.Selection()
						st.Preferences.BackgroundMode = mode.ID
						st.Preferences.WindBackground = (mode.ID == theme.BgEffectWind)
						persistPreferences(st)
					})
				}
			})
		})
	})
}

// themeCardWidth leaves a clear part of the third preset showing at 390
// points, so the row reads as one that scrolls.
const themeCardWidth float32 = 132

func renderMobileThemeChip(
	c *ui.Context,
	id, name string,
	bgCol, surfCol, accCol ui.Color,
	selected bool,
	p theme.Palette,
	onClick func(),
) {
	card := ui.Column(c.Key("theme-chip-" + id)).
		Width(themeCardWidth).
		Padding(8).
		Gap(8).
		Radius(RadiusControl).
		Background(p.Hover).
		Role(ui.RoleButton).
		Label("Theme " + name).
		Checked(selected).
		Shrink(0).
		OnClick(onClick)
	PressFill(card, p)
	if selected {
		card.Background(p.Accent.Alpha(tonalAlpha)).Border(1.5, p.Accent)
	}
	card.Children(func() {
		// The miniature: the preset's screen with its card and accent.
		ui.Row(c).
			FillWidth().
			Height(40).
			Padding(6).
			Gap(4).
			Radius(RadiusChip-2).
			Background(bgCol).
			Border(theme.HairlineWidth, p.Hairline).
			AlignItems(ui.End).
			Children(func() {
				ui.Box(c).Size(28, 12).Radius(3).Background(accCol)
				ui.Box(c).Grow(1).Height(18).Radius(4).Background(surfCol)
			})
		ink := p.TextSecondary
		if selected {
			ink = p.Text
		}
		Label(c, MetaStrong, name, ink).SingleLine().Padding(0, 2)
	})
}

func ensureMobileBoolPref(ptr **bool, defaultVal bool) *bool {
	if *ptr == nil {
		v := defaultVal
		*ptr = &v
	}
	return *ptr
}

// prefRow is a preference in a Group: the title over a description that
// wraps, and the switch trailing.
func prefRow(c *ui.Context, key, title, desc string, control func()) {
	p := theme.Current(c)
	RowSeparator(c, ScreenMargin)
	ui.Row(c.Key(key)).
		FillWidth().
		MinHeight(RowHeightTwoLine).
		Padding(12, ScreenMargin).
		Gap(rowGap).
		AlignItems(ui.Center).
		Children(func() {
			ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(2).Children(func() {
				Label(c, RowTitle, title, p.Text)
				Label(c, Meta, desc, p.TextSecondary)
			})
			ui.Row(c).Shrink(0).Children(control)
		})
}

func renderMobilePreferencesSection(c *ui.Context, st *state.AppState, p theme.Palette) {
	machineSection(c, "mach-sec-prefs", "Preferences", func() {
		prefRow(c, "pref-notifs", "Notifications", "Alert when an agent finishes or needs approval", func() {
			if umobile.Switch(c.Key("sw-notifs"), &st.Preferences.SystemNotifications).Changed() {
				persistPreferences(st)
			}
		})
		prefRow(c, "pref-awake", "Keep hub awake", "Prevent host idle sleep while runs are active", func() {
			if umobile.Switch(c.Key("sw-awake"), &st.Preferences.KeepAwake).Changed() {
				persistPreferences(st)
			}
		})
		prefRow(c, "pref-compact-expire", "Compact before cache expires", "Auto-compact idle threads over 200k tokens before their 1-hour cache expires (Claude Code, and Gemini on Antigravity).", func() {
			compactPtr := ensureMobileBoolPref(&st.Preferences.CompactBeforeExpire, true)
			if umobile.Switch(c.Key("sw-compact-expire"), compactPtr).Label("Toggle Compact before cache expires").Changed() {
				persistPreferences(st)
			}
		})
		prefRow(c, "pref-cli-updates", "Check for CLI updates", "Check connected servers periodically for newer CLI versions", func() {
			cliPtr := ensureMobileBoolPref(&st.Preferences.CheckCLIUpdates, true)
			if umobile.Switch(c.Key("sw-cli-updates"), cliPtr).Label("Toggle Check for CLI updates").Changed() {
				persistPreferences(st)
			}
		})
		checkTitle := "Check now"
		checkSub := "Check connected machines for CLI updates"
		if st.CLIUpdatesLoading {
			checkTitle = "Checking…"
			checkSub = "Checking connected provider CLIs"
		} else if n := len(st.OutdatedCLIUpdates()); n > 0 {
			checkSub = fmt.Sprintf("%d update(s) available", n)
		}
		checkNow := func() {
			if !st.CLIUpdatesLoading {
				mygo.Haptics.Selection()
				checkMobileCLIUpdatesNow(st)
			}
		}
		GroupRow(c, "pref-cli-check-now", GroupRowSpec{
			Title:       "CLI updates",
			Subtitle:    checkSub,
			AccessLabel: checkTitle + ", " + checkSub,
			Trailing: func() {
				Button(c, "pref-cli-check-now-btn", ButtonSpec{
					Variant:     ButtonTonal,
					Compact:     true,
					Label:       checkTitle,
					AccessLabel: "Check for CLI updates now",
					Loading:     st.CLIUpdatesLoading,
					Disabled:    st.CLIUpdatesLoading,
				}).OnClick(checkNow)
			},
		}).OnClick(checkNow)
	})
}

// --- Connect New Hub Sheet ---

func renderHubPairSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	Sheet(c, &s.HubPairSheetOpen, SheetSpec{
		Detents: []float32{0.72, 0.92},
		Title:   "Connect new hub",
	}, func() {
		ui.Scroll(c.Key("mobile-hub-sheet-scroll")).Fill().Children(func() {
			ui.Column(c).FillWidth().Padding(0, ScreenMargin, 24, ScreenMargin).Children(func() {
				renderHubConnectForm(c, st, s, p, "sheet", true)
			})
		})
	})
}

// --- New Sandbox Sheet ---

func renderNewSandboxSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	Sheet(c, &s.NewSandboxSheetOpen, SheetSpec{
		Detents: []float32{0.72, 0.92},
		Title:   "New sandbox",
	}, func() {
		ui.Scroll(c.Key("mobile-sandbox-sheet-scroll")).Fill().Children(func() {
			ui.Column(c).FillWidth().Padding(4, 0, 24, 0).Gap(GroupGap).Children(func() {
				ui.Column(c).FillWidth().Children(func() {
					sheetSectionLabel(c, "Provider")
					edgeScroll(c, "sb-prov-scroll", func() {
						ui.Row(c.Key("sb-prov-pills")).Gap(8).Children(func() {
							for _, sp := range mobileSandboxProviders {
								prov := sp
								ChoiceChip(c, "sb-prov-"+string(prov.ID), ChoiceChipSpec{
									Label:    prov.Name,
									Selected: s.NewSandboxProvider == prov.ID,
								}).OnClick(func() {
									mygo.Haptics.Selection()
									s.NewSandboxProvider = prov.ID
								})
							}
						})
					})
				})

				ui.Column(c).FillWidth().Padding(0, ScreenMargin).Gap(GroupGap).Children(func() {
					sizes := []string{"small", "default", "large"}
					sizeIdx := 1
					for i, sz := range sizes {
						if sz == s.NewSandboxSize {
							sizeIdx = i
						}
					}
					ui.Column(c).FillWidth().Children(func() {
						SectionLabel(c, theme.SectionLabelSpec{Title: "Size"})
						renderSegmentedControl(c, "sb-size-seg", p, sizeIdx, []string{"Small", "Default", "Large"}, func(idx int) {
							s.NewSandboxSize = sizes[idx]
						})
					})

					Field(c, "sb-name-in", &s.NewSandboxName, FieldSpec{Label: "Name (optional)"}).
						Placeholder("agent-worker-1").
						Label("Sandbox name")

					Field(c, "sb-repo-in", &s.NewSandboxRepoURL, FieldSpec{Label: "Repository URL (optional)"}).
						Placeholder("https://github.com/org/repo.git").
						Keyboard(ui.KeyboardURL).
						Capitalize(ui.CapitalizeNone).
						Autocorrect(false).
						Label("Sandbox repository URL")

					if s.NewSandboxError != "" {
						Notice(c, theme.ToneDanger, s.NewSandboxError)
					}

					btnLbl := "Create sandbox"
					if s.NewSandboxBusy {
						btnLbl = "Creating…"
					}
					ui.Row(c).FillWidth().Children(func() {
						Button(c, "sb-create-btn", ButtonSpec{
							Variant:  ButtonPrimary,
							Label:    btnLbl,
							Loading:  s.NewSandboxBusy,
							Disabled: s.NewSandboxBusy,
						}).Grow(1).OnClick(func() {
							createMobileSandbox(st, s)
						})
					})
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

// hostStatusColor is the dot and the state ink of a host row: success for
// online, amber while it connects, danger on error, faint when offline.
func hostStatusColor(p theme.Palette, status protocol.HostStatus) (dot, ink ui.Color) {
	switch status {
	case protocol.HostStatusOnline:
		return p.Success, p.Tone(theme.ToneSuccess).Ink
	case protocol.HostStatusConnecting, protocol.HostStatusProvisioning:
		return p.Warning, p.Tone(theme.ToneWarning).Ink
	case protocol.HostStatusError:
		return p.Danger, p.Tone(theme.ToneDanger).Ink
	default:
		return p.TextFaint, p.TextFaint
	}
}

// hostStatusLabel is the trailing state word of a host row.
func hostStatusLabel(status protocol.HostStatus) string {
	s := string(status)
	if s == "" {
		return "Offline"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
