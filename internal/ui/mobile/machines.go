package mobile

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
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

func renderMachinesTab(st *state.AppState, s *Shell) {
	ui.Watch(func() uint64 {
		return st.Track(state.DomainConnection, state.DomainData) + s.track()
	}, func(_, _ uint64) {
		if !s.HubsFetched && st.Hubs != nil {
			s.HubsFetched = true
			st.RefreshHubs()
		}
		if !s.MachinesFetched && !s.MachinesLoading && len(st.Hosts) == 0 && len(st.Sandboxes) == 0 {
			s.MachinesLoading = true
			fetchMobileMachines(st, s)
		}
	})

	ui.ScrollView().Key("mobile-machines-scroll").
		TrackScroll(s.MachinesScroll).
		Style(style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Column().
				Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).
				Children(func() {
					renderMachinesSection(st, s)
					renderSandboxesSection(st, s)
					renderAppearanceSection(st)
					renderMobilePreferencesSection(st, s)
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

// statusDot is the leading status of a host row, centered in the leading slot.
func statusDot(col style.Color) {
	ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(col), style.NoShrink(true))
}

// renderMachinesSection lists every machine running novad once: the active
// Hub, other saved hubs it can switch to, and peers registered on the Hub.
func renderMachinesSection(st *state.AppState, s *Shell) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainConnection, state.DomainData)
		_ = s.track()
		p := theme.Current()
		groupSection("mach-sec-machines", "Machines", "", func() {
			for _, entry := range state.UnifiedMachines(st) {
				e := entry
				var meta []string
				if e.Address != "" {
					meta = append(meta, e.Address)
				}
				if plat := strings.Trim(e.Platform+"/"+e.Arch, "/"); plat != "" {
					meta = append(meta, plat)
				}
				if e.Version != "" {
					meta = append(meta, e.Version)
				}
				if e.LatencyMs > 0 {
					meta = append(meta, fmt.Sprintf("%dms", e.LatencyMs))
				}
				subtitle := strings.Join(meta, " · ")

				switch {
				case e.IsActiveHub:
					connDot, connInk, connText := mobileHubConnDisplay(st, p)
					GroupRow("mach-row-"+e.Key, GroupRowSpec{
						Leading:  func() { statusDot(connDot) },
						Title:    e.Name,
						Subtitle: subtitle,
						Trailing: func() { Label(Meta, "Hub · "+connText, connInk).Style(style.SingleLine(true), style.NoShrink(true)) },
						Static:   true,
					})
				case e.CanSetHub:
					useHub := func() {
						mygo.Haptics.Selection()
						if e.HubID != "" {
							switchHub(st, s, e.HubID)
							return
						}
						s.HubURL = e.Address
						s.HubName = e.Name
						s.HubPairingCode = ""
						s.HubToken = ""
						s.HubTokenHeader = ""
						if s.hubURLSig != nil {
							s.hubURLSig.Set(e.Address)
						}
						if s.hubNameSig != nil {
							s.hubNameSig.Set(e.Name)
						}
						if s.hubCodeSig != nil {
							s.hubCodeSig.Set("")
						}
						if s.hubTokenSig != nil {
							s.hubTokenSig.Set("")
						}
						s.HubStatusMsg = "Enter a pairing code or token to use this machine as your Hub."
						s.HubStatusIsErr = false
						s.HubPairSheetOpen = true
						s.hubPairSheetSig.Set(true)
						s.touch()
					}
					leading := func() { IconTile("externaldrive", nil) }
					if e.Host != nil {
						dotCol, _ := hostStatusColor(p, e.Status)
						leading = func() { statusDot(dotCol) }
					}
					GroupRow("mach-row-"+e.Key, GroupRowSpec{
						Leading:  leading,
						Title:    e.Name,
						Subtitle: subtitle,
						Trailing: func() {
							Button("mach-use-hub-"+e.Key, ButtonSpec{
								Variant:     ButtonTonal,
								Compact:     true,
								Label:       "Use as Hub",
								AccessLabel: "Use " + e.Name + " as Hub",
							}).OnClick(useHub)
						},
					}).OnClick(useHub)
				default:
					dotCol, ink := hostStatusColor(p, e.Status)
					GroupRow("mach-row-"+e.Key, GroupRowSpec{
						Leading:  func() { statusDot(dotCol) },
						Title:    e.Name,
						Subtitle: subtitle,
						Trailing: func() {
							Label(Meta, hostStatusLabel(e.Status), ink).Style(style.SingleLine(true), style.NoShrink(true))
						},
						Static: true,
					})
				}
			}

			GroupRow("mach-add-machine", GroupRowSpec{
				Leading:  func() { IconTile("plus", nil) },
				Title:    "Add machine",
				Subtitle: "Pair with NOVA-XXXX-XXXX code or URL + Token",
				Chevron:  true,
			}).OnClick(func() {
				mygo.Haptics.Selection()
				s.HubStatusMsg = ""
				s.HubStatusIsErr = false
				s.HubPairSheetOpen = true
				s.hubPairSheetSig.Set(true)
				s.touch()
			})
		})
	})
}

func mobileHubConnDisplay(st *state.AppState, p theme.Palette) (dot, ink style.Color, text string) {
	switch {
	case st.HubSwitching:
		return p.Accent, p.TextMuted, "Switching…"
	case st.Connection == state.ConnReconnecting:
		return p.Warning, p.Tone(theme.ToneWarning).Ink, "Reconnecting"
	case st.Connection != state.ConnConnected:
		return p.TextFaint, p.TextFaint, "Offline"
	default:
		return p.Success, p.Tone(theme.ToneSuccess).Ink, "Connected"
	}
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

func renderSandboxesSection(st *state.AppState, s *Shell) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainThreads)
		_ = s.track()
		p := theme.Current()
		groupSection("mach-sec-sandboxes", "Sandboxes (BYOA/K)", "", func() {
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
					GroupRow("mach-sb-"+sb.ID, GroupRowSpec{
						Leading:  func() { statusDot(dotCol) },
						Title:    name,
						Subtitle: strings.Join(parts, " · "),
						Trailing: func() {
							Button("mach-sb-open-"+sb.ID, ButtonSpec{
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
				GroupRow("mach-sb-"+sb.ID, GroupRowSpec{
					Leading:  func() { statusDot(dotCol) },
					Title:    name,
					Subtitle: strings.Join(parts, " · "),
					Static:   true,
					Trailing: func() {
						Button("sb-toggle-"+sb.ID, ButtonSpec{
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

			GroupRow("mach-new-sandbox", GroupRowSpec{
				Leading:  func() { IconTile("plus", nil) },
				Title:    "New sandbox",
				Subtitle: "Launch on boat.dev, Docker, Daytona, Sprites, or E2B",
				Chevron:  true,
			}).OnClick(func() {
				mygo.Haptics.Selection()
				s.NewSandboxError = ""
				s.NewSandboxSheetOpen = true
				s.newSandboxSheetSig.Set(true)
				s.touch()
			})
		})
	})
}

func toggleSandboxState(st *state.AppState, s *Shell, sb protocol.SandboxInstance, start bool) {
	if st == nil || st.Backend == nil || s.SandboxBusy[sb.ID] {
		return
	}
	s.SandboxBusy[sb.ID] = true
	s.touch()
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
		s.touch()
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
		st.Touch(state.DomainData)
	})
}

// settingRow is a custom row in a Group: a title over its control.
func settingRow(key, title string, control func()) {
	RowSeparator(ScreenMargin)
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Padding(14, 0, 12, 0), style.Gap(10)).Children(func() {
		Label(RowTitle, title, style.Color{}).Style(style.Padding(0, ScreenMargin))
		control()
	})
}

func renderAppearanceSection(st *state.AppState) {
	groupSection("mach-sec-appearance", "Appearance", "", func() {
		settingRow("mach-theme-row", "Theme", func() {
			ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin)).Children(func() {
				ui.DynamicOn(func() string {
					_ = st.Track(state.DomainTheme)
					return st.ThemeMode
				}, func(mode string) {
					modeIdx := 0
					switch mode {
					case "light":
						modeIdx = 1
					case "dark":
						modeIdx = 2
					}
					renderSegmentedControl("mobile-theme-mode", modeIdx, []string{"System", "Light", "Dark"}, func(idx int) {
						switch idx {
						case 0:
							st.SetThemeMode("system")
						case 1:
							st.SetThemeMode("light")
						case 2:
							st.SetThemeMode("dark")
						}
						persistPreferences(st)
						st.Touch(state.DomainTheme)
					})
				})
			})
		})

		// Coordinated Theme presets (Glitched is the implicit built-in default)
		settingRow("mach-themes-row", "Themes", func() {
			edgeScroll(ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)).Key("mobile-theme-presets"), ScreenMargin, 8, func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainTheme)
					p := theme.Current()
					activePresetID := st.ActiveThemePresetID()
					for _, tp := range theme.BuiltInPresets {
						preset := tp
						selected := strings.EqualFold(activePresetID, preset.ID)
						bgCol, _ := theme.ParseHex(preset.BgHex)
						if bgCol == (style.Color{}) {
							bgCol = p.Canvas
						}
						surfCol, _ := theme.ParseHex(preset.SurfaceHex)
						if surfCol == (style.Color{}) {
							surfCol = p.Surface
						}
						accCol, _ := theme.ParseHex(preset.AccentHex)
						if accCol == (style.Color{}) {
							accCol = p.Accent
						}
						renderMobileThemeChip(preset.ID, preset.Name, bgCol, surfCol, accCol, selected, func() {
							mygo.Haptics.Selection()
							st.ApplyThemePreset(preset)
							persistPreferences(st)
							st.Touch(state.DomainTheme)
						})
					}
				})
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
		settingRow("pref-bg-mode", "Background", func() {
			edgeScroll(ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)).Key("mobile-bg-modes"), ScreenMargin, 8, func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainTheme, state.DomainData)
					activeBg := st.ActiveBackgroundMode()
					for _, opt := range bgOptions {
						mode := opt
						ChoiceChip("bg-chip-"+mode.ID, ChoiceChipSpec{
							Label:       mode.Label,
							Selected:    activeBg == mode.ID,
							AccessLabel: "Background " + mode.Label,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							st.Preferences.BackgroundMode = mode.ID
							st.Preferences.WindBackground = (mode.ID == theme.BgEffectWind)
							persistPreferences(st)
							st.Touch(state.DomainTheme, state.DomainData)
						})
					}
				})
			})
		})
	})
}

// themeCardWidth leaves a clear part of the third preset showing at 390
// points, so the row reads as one that scrolls.
const themeCardWidth float32 = 132

func renderMobileThemeChip(
	id, name string,
	bgCol, surfCol, accCol style.Color,
	selected bool,
	onClick func(),
) {
	attrs := []style.Attr{
		style.Width(themeCardWidth),
		style.Padding(8),
		style.Gap(8),
		style.Radius(RadiusControl),
		style.Background(func() style.Color {
			cur := theme.Current()
			if selected {
				return cur.Accent.Alpha(tonalAlpha)
			}
			return cur.Hover
		}),
		style.NoShrink(true),
	}
	if selected {
		attrs = append(attrs,
			style.BorderWidth(1.5),
			style.BorderColor(func() style.Color { return theme.Current().Accent }),
		)
	}
	card := ui.Column().Key("theme-chip-"+id).
		Style(attrs...).
		Role(ui.RoleButton).
		Label("Theme " + name).
		Checked(selected).
		OnClick(onClick)
	PressFill(card, theme.Palette{}).Children(func() {
		// The miniature: the preset's screen with its card and accent.
		ui.Row().
			Style(
				style.Width(style.Fill),
				style.Height(40),
				style.Padding(6),
				style.Gap(4),
				style.Radius(RadiusChip-2),
				style.Background(bgCol),
				style.BorderWidth(theme.HairlineWidth),
				style.BorderColor(func() style.Color { return theme.Current().Hairline }),
				style.Align(style.End),
			).
			Children(func() {
				ui.Box().Style(style.Width(28), style.Height(12), style.Radius(3), style.Background(accCol))
				ui.Box().Style(style.Grow(1), style.Height(18), style.Radius(4), style.Background(surfCol))
			})
		Label(MetaStrong, name, style.Color{}).Style(
			style.TextColor(func() style.Color {
				cur := theme.Current()
				if selected {
					return cur.Text
				}
				return cur.TextSecondary
			}),
			style.SingleLine(true),
			style.Padding(0, 2),
		)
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
func prefRow(key, title, desc string, control func()) {
	RowSeparator(ScreenMargin)
	ui.Row().Key(key).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(12, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).
		Children(func() {
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
				Label(RowTitle, title, style.Color{})
				Label(Meta, desc, style.Color{}).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
			})
			ui.Row().Style(style.NoShrink(true)).Children(control)
		})
}

func renderMobilePreferencesSection(st *state.AppState, s *Shell) {
	groupSection("mach-sec-prefs", "Preferences", "", func() {
		prefRow("pref-notifs", "Notifications", "Alert when an agent finishes or needs approval", func() {
			umobile.Switch(s.sysNotifsSig, "Notifications").Key("sw-notifs")
		})
		prefRow("pref-awake", "Keep hub awake", "Prevent host idle sleep while runs are active", func() {
			umobile.Switch(s.keepAwakeSig, "Keep hub awake").Key("sw-awake")
		})
		prefRow("pref-compact-expire", "Compact before cache expires", "Auto-compact idle threads over 200k tokens before their 1-hour cache expires (Claude Code, and Gemini on Antigravity).", func() {
			umobile.Switch(s.compactExpireSig, "Toggle Compact before cache expires").Key("sw-compact-expire")
		})
		prefRow("pref-cli-updates", "Check for CLI updates", "Check connected servers periodically for newer CLI versions", func() {
			umobile.Switch(s.cliUpdatesSig, "Toggle Check for CLI updates").Key("sw-cli-updates")
		})
		RowSeparator(ScreenMargin)
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData)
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
					st.Touch(state.DomainData, state.DomainToasts)
				}
			}
			// Render row without duplicate separator since RowSeparator is above.
			p := theme.Current()
			row := ui.Row().Key("pref-cli-check-now").
				Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).
				Role(ui.RoleButton).
				Label(checkTitle + ", " + checkSub).
				OnClick(checkNow)
			PressFill(row, p).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
					Label(RowTitle, "CLI updates", p.Text).Style(style.SingleLine(true))
					Label(Meta, checkSub, p.TextMuted).Style(style.MaxLines(3))
				})
				Button("pref-cli-check-now-btn", ButtonSpec{
					Variant:     ButtonTonal,
					Compact:     true,
					Label:       checkTitle,
					AccessLabel: "Check for CLI updates now",
					Loading:     st.CLIUpdatesLoading,
					Disabled:    st.CLIUpdatesLoading,
				}).OnClick(checkNow)
			})
		})
	})
}

// --- Connect New Hub Sheet ---

func renderHubPairSheet(st *state.AppState, s *Shell) {
	Sheet(s.hubPairSheetSig, SheetSpec{
		Detents: []float32{0.72, 0.92},
		Title:   "Add machine",
	}, func() {
		ui.ScrollView().Key("mobile-hub-sheet-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 24, ScreenMargin)).Children(func() {
				renderHubConnectForm(st, s, "sheet", true)
			})
		})
	})
}

// --- New Sandbox Sheet ---

func renderNewSandboxSheet(st *state.AppState, s *Shell) {
	Sheet(s.newSandboxSheetSig, SheetSpec{
		Detents: []float32{0.72, 0.92},
		Title:   "New sandbox",
	}, func() {
		ui.ScrollView().Key("mobile-sandbox-sheet-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(4, 0, 24, 0), style.Gap(GroupGap)).Children(func() {
				ui.Column().Style(style.Width(style.Fill)).Children(func() {
					sheetInset().Children(func() { SectionLabel(theme.SectionLabelSpec{Title: "Provider"}) })
					edgeScroll(ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)).Key("sb-prov-scroll"), ScreenMargin, 8, func() {
						ui.Row().Key("sb-prov-pills").Style(style.Gap(8)).Children(func() {
							ui.Dynamic(func() {
								_ = s.track()
								for _, sp := range mobileSandboxProviders {
									prov := sp
									ChoiceChip("sb-prov-"+string(prov.ID), ChoiceChipSpec{
										Label:    prov.Name,
										Selected: s.NewSandboxProvider == prov.ID,
									}).OnClick(func() {
										mygo.Haptics.Selection()
										s.NewSandboxProvider = prov.ID
										s.touch()
									})
								}
							})
						})
					})
				})

				ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin), style.Gap(GroupGap)).Children(func() {
					sizes := []string{"small", "default", "large"}
					ui.Column().Style(style.Width(style.Fill)).Children(func() {
						SectionLabel(theme.SectionLabelSpec{Title: "Size"})
						ui.Dynamic(func() {
							_ = s.track()
							sizeIdx := 1
							for i, sz := range sizes {
								if sz == s.NewSandboxSize {
									sizeIdx = i
								}
							}
							renderSegmentedControl("sb-size-seg", sizeIdx, []string{"Small", "Default", "Large"}, func(idx int) {
								s.NewSandboxSize = sizes[idx]
								s.touch()
							})
						})
					})

					Field("sb-name-in", s.newSandboxNameSig, FieldSpec{Label: "Name (optional)"}).
						Placeholder("agent-worker-1").
						Label("Sandbox name")

					Field("sb-repo-in", s.newSandboxRepoURLSig, FieldSpec{Label: "Repository URL (optional)"}).
						Placeholder("https://github.com/org/repo.git").
						Keyboard(ui.KeyboardURL).
						Capitalize(ui.CapitalizeNone).
						Autocorrect(false).
						Label("Sandbox repository URL")

					ui.Dynamic(func() {
						_ = s.track()
						if s.NewSandboxError != "" {
							Notice(theme.ToneDanger, s.NewSandboxError)
						}
					})

					ui.Dynamic(func() {
						_ = s.track()
						btnLbl := "Create sandbox"
						if s.NewSandboxBusy {
							btnLbl = "Creating…"
						}
						ui.Row().Style(style.Width(style.Fill)).Children(func() {
							Button("sb-create-btn", ButtonSpec{
								Variant:  ButtonPrimary,
								Label:    btnLbl,
								Loading:  s.NewSandboxBusy,
								Disabled: s.NewSandboxBusy,
							}).Style(style.Grow(1)).OnClick(func() {
								createMobileSandbox(st, s)
							})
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
	s.touch()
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
			s.touch()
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
		s.newSandboxNameSig.Set("")
		s.NewSandboxRepoURL = ""
		s.newSandboxRepoURLSig.Set("")
		s.NewSandboxSheetOpen = false
		s.newSandboxSheetSig.Set(false)
		s.touch()
		st.Touch(state.DomainData)
	})
}

// hostStatusColor is the dot and the state ink of a host row: success for
// online, amber while it connects, danger on error, faint when offline.
func hostStatusColor(p theme.Palette, status protocol.HostStatus) (dot, ink style.Color) {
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
