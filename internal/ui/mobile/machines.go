package mobile

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/client"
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

func formatMobileBoatCode(code string) string {
	c := strings.TrimSpace(code)
	if len(c) == 6 {
		return c[:3] + " " + c[3:]
	}
	return c
}

func findBoatSandboxProvider(st *state.AppState) *protocol.SandboxProviderInfo {
	if st == nil {
		return nil
	}
	for i := range st.SandboxProviders {
		if st.SandboxProviders[i].ID == protocol.SandboxProviderBoat {
			return &st.SandboxProviders[i]
		}
	}
	return nil
}

type mobileBackendCallPinner interface {
	PinCall() func(context.Context, string, any, any) error
}

func pinMobileBackendCall(b state.Backend) func(context.Context, string, any, any) error {
	if p, ok := b.(mobileBackendCallPinner); ok {
		return p.PinCall()
	}
	return func(ctx context.Context, method string, params any, result any) error {
		if b == nil {
			return fmt.Errorf("backend unavailable")
		}
		return b.Call(ctx, method, params, result)
	}
}

func renderSandboxesSection(st *state.AppState, s *Shell) {
	c := ui.Current()
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData, state.DomainConnection)
	}, func(_, _ uint64) {
		if s.boatAuthEpochValid && s.boatAuthEpoch != st.HubEpoch() {
			s.boatAuthFlowID++
			s.boatAuthEpochValid = false
			s.boatAuthServerFlowID = 0
			s.boatAuthPinnedCall = nil
			s.BoatAuthUserCode = ""
			s.BoatAuthURL = ""
			s.BoatAuthError = ""
			s.BoatAuthBusy = false
			s.touch()
			return
		}
		if s.BoatAuthUserCode == "" {
			return
		}
		if bp := findBoatSandboxProvider(st); bp != nil && bp.Credentials.Configured {
			s.boatAuthEpochValid = false
			s.boatAuthServerFlowID = 0
			s.boatAuthPinnedCall = nil
			s.BoatAuthUserCode = ""
			s.BoatAuthURL = ""
			s.BoatAuthError = ""
			s.BoatAuthBusy = false
			s.BoatAuthOpen = false
			s.touch()
			ident := nonEmpty(bp.Credentials.MaskedHint, nonEmpty(bp.Credentials.AccountEmail, bp.Credentials.AccountLogin))
			st.PushToast(state.ToastSuccess, "Connected to boat.dev", ident)
			return
		} else if bp != nil && s.boatAuthServerFlowID != 0 && bp.Credentials.OAuthFlowID > s.boatAuthServerFlowID {
			s.boatAuthEpochValid = false
			s.boatAuthServerFlowID = 0
			s.boatAuthPinnedCall = nil
			s.BoatAuthUserCode = ""
			s.BoatAuthURL = ""
			s.BoatAuthError = "A newer Boat sign-in replaced this code. Tap Sign in with Boat if you still need to connect."
			s.BoatAuthBusy = false
			s.touch()
			return
		} else if bp != nil && !bp.Credentials.OAuthPending && bp.Credentials.OAuthError != "" &&
			(s.boatAuthServerFlowID == 0 || bp.Credentials.OAuthFlowID == s.boatAuthServerFlowID) {
			s.boatAuthEpochValid = false
			s.boatAuthServerFlowID = 0
			s.boatAuthPinnedCall = nil
			s.BoatAuthUserCode = ""
			s.BoatAuthURL = ""
			s.BoatAuthError = bp.Credentials.OAuthError
			s.BoatAuthBusy = false
			s.touch()
			return
		}
	})

	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainThreads)
		_ = s.track()
		p := theme.Current()
		boatProv := findBoatSandboxProvider(st)
		boatConnected := boatProv != nil && boatProv.Credentials.Configured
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

			if boatConnected {
				ident := nonEmpty(boatProv.Credentials.MaskedHint, nonEmpty(boatProv.Credentials.AccountEmail, boatProv.Credentials.AccountLogin))
				sub := "Connected on active hub"
				if ident != "" {
					sub = "Connected as " + ident
				}
				GroupRow("mach-boat-account", GroupRowSpec{
					Leading:  func() { statusDot(p.Success) },
					Title:    "boat.dev",
					Subtitle: sub,
					Static:   true,
					Trailing: func() {
						Button("mach-boat-disconnect", ButtonSpec{
							Variant:     ButtonGhost,
							Compact:     true,
							Tone:        theme.ToneDanger,
							Label:       "Disconnect",
							AccessLabel: "Disconnect boat.dev",
							Loading:     s.BoatAuthBusy,
							Disabled:    s.BoatAuthBusy,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							s.boatAuthFlowID++
							flowID := s.boatAuthFlowID
							startEpoch := st.HubEpoch()
							s.boatAuthEpoch = startEpoch
							s.boatAuthEpochValid = true
							pinnedCall := pinMobileBackendCall(st.Backend)
							s.boatAuthPinnedCall = pinnedCall
							s.BoatAuthBusy = true
							s.BoatAuthError = ""
							s.touch()
							runBackend(st, func(ctx context.Context) error {
								return pinnedCall(ctx, protocol.MethodSandboxOAuthDisconnect, protocol.SandboxOAuthDisconnectParams{
									ProviderID: protocol.SandboxProviderBoat,
								}, nil)
							}, func(err error) {
								if st.HubEpoch() != startEpoch || s.boatAuthFlowID != flowID {
									return
								}
								s.BoatAuthBusy = false
								s.boatAuthEpochValid = false
								s.boatAuthPinnedCall = nil
								if err != nil {
									s.BoatAuthError = err.Error()
									st.PushToast(state.ToastError, "Disconnect failed", err.Error())
									s.touch()
									return
								}
								s.BoatAuthUserCode = ""
								s.BoatAuthURL = ""
								s.BoatAuthOpen = false
								s.touch()
								st.PushToast(state.ToastInfo, "Boat disconnected", "Boat tokens revoked")
								fetchMobileMachines(st, s)
							})
						})
					},
				})
			} else {
				boatDot := p.TextFaint
				boatSub := "Sign in with email & 6-digit code (no client ID)"
				if s.BoatAuthUserCode != "" {
					boatDot = p.Warning
					boatSub = "Waiting for approval · code " + formatMobileBoatCode(s.BoatAuthUserCode)
				} else if boatProv != nil && boatProv.Credentials.Revoked {
					boatDot = p.Danger
					boatSub = "Session revoked — tap to sign in again"
				}
				GroupRow("mach-boat-account", GroupRowSpec{
					Leading:  func() { statusDot(boatDot) },
					Title:    "Connect boat.dev",
					Subtitle: boatSub,
					Chevron:  true,
				}).OnClick(func() {
					mygo.Haptics.Selection()
					s.BoatAuthOpen = !s.BoatAuthOpen
					if s.BoatAuthOpen && s.BoatAuthEmail == "" && boatProv != nil && boatProv.Credentials.AccountEmail != "" {
						s.BoatAuthEmail = boatProv.Credentials.AccountEmail
						if s.boatAuthEmailSig != nil {
							s.boatAuthEmailSig.Set(s.BoatAuthEmail)
						}
					}
					s.touch()
				})
			}

			GroupRow("mach-new-sandbox", GroupRowSpec{
				Leading:  func() { IconTile("plus", nil) },
				Title:    "New sandbox",
				Subtitle: "Launch on boat.dev or local Docker",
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

	// Keep the boat.dev email input mounted outside ui.Dynamic so typing never
	// remounts the field or drops keyboard focus on mobile.
	ui.Show(func() bool {
		_ = st.Track(state.DomainData)
		_ = s.track()
		bp := findBoatSandboxProvider(st)
		return s.BoatAuthOpen && (bp == nil || !bp.Credentials.Configured)
	}, func() {
		ui.Box().Style(style.Width(style.Fill), style.Margin(8, 0, 0, 0)).Children(func() {
			Group(func() {
				ui.Column().Key("mach-boat-auth-box").
					Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 14, ScreenMargin), style.Gap(10)).
					Children(func() {
						Field("mach-boat-email-in", s.boatAuthEmailSig, FieldSpec{Label: "Boat.dev email"}).
							Placeholder("you@example.com").
							Capitalize(ui.CapitalizeNone).
							Autocorrect(false).
							Keyboard(ui.KeyboardEmail).
							Label("Boat.dev email")
						ui.Dynamic(func() {
							_ = s.track()
							p := theme.Current()
							btnLabel := "Sign in with Boat"
							if s.BoatAuthUserCode != "" {
								btnLabel = "New code"
							}
							ui.Column().Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
								Button("mach-boat-start", ButtonSpec{
									Variant:     ButtonPrimary,
									Compact:     true,
									Label:       btnLabel,
									AccessLabel: "Sign in with Boat",
									Loading:     s.BoatAuthBusy,
									Disabled:    s.BoatAuthBusy,
								}).Style(style.Width(style.Fill)).OnClick(func() {
									mygo.Haptics.Selection()
									email := strings.TrimSpace(s.BoatAuthEmail)
									if email == "" {
										s.BoatAuthError = "Enter your boat.dev email address to sign in."
										s.touch()
										return
									}
									s.boatAuthFlowID++
									flowID := s.boatAuthFlowID
									startEpoch := st.HubEpoch()
									s.boatAuthEpoch = startEpoch
									s.boatAuthEpochValid = true
									s.boatAuthServerFlowID = 0
									pinnedCall := pinMobileBackendCall(st.Backend)
									s.boatAuthPinnedCall = pinnedCall
									s.BoatAuthBusy = true
									s.BoatAuthUserCode = ""
									s.BoatAuthURL = ""
									s.BoatAuthError = ""
									s.touch()
									var res protocol.SandboxOAuthStatusResult
									runBackend(st, func(ctx context.Context) error {
										return pinnedCall(ctx, protocol.MethodSandboxOAuthStart, protocol.SandboxOAuthStartParams{
											ProviderID: protocol.SandboxProviderBoat,
											Mode:       "claim",
											Email:      email,
										}, &res)
									}, func(err error) {
										if st.HubEpoch() != startEpoch || s.boatAuthFlowID != flowID {
											return
										}
										s.BoatAuthBusy = false
										if err != nil {
											s.boatAuthEpochValid = false
											s.boatAuthServerFlowID = 0
											s.boatAuthPinnedCall = nil
											s.BoatAuthError = err.Error()
											mygo.Haptics.Error()
											s.touch()
											return
										}
										// Match terminal provider updates to the server flow ID returned by oauthStart
										// so a stale OAuthError from an earlier attempt never suppresses this code.
										if bp := findBoatSandboxProvider(st); bp != nil {
											if bp.Credentials.Configured {
												s.boatAuthEpochValid = false
												s.boatAuthServerFlowID = 0
												s.boatAuthPinnedCall = nil
												s.BoatAuthOpen = false
												s.touch()
												return
											}
											if res.FlowID != 0 && bp.Credentials.OAuthFlowID > res.FlowID {
												s.boatAuthEpochValid = false
												s.boatAuthServerFlowID = 0
												s.boatAuthPinnedCall = nil
												s.BoatAuthError = "A newer Boat sign-in replaced this code. Tap Sign in with Boat if you still need to connect."
												s.touch()
												return
											}
											if !bp.Credentials.OAuthPending && bp.Credentials.OAuthError != "" &&
												(res.FlowID == 0 || bp.Credentials.OAuthFlowID == res.FlowID) {
												s.boatAuthEpochValid = false
												s.boatAuthServerFlowID = 0
												s.boatAuthPinnedCall = nil
												s.BoatAuthError = bp.Credentials.OAuthError
												s.touch()
												return
											}
										}
										s.boatAuthServerFlowID = res.FlowID
										authURL := nonEmpty(res.VerificationURI, res.AuthURL)
										s.BoatAuthUserCode = res.UserCode
										s.BoatAuthURL = authURL
										s.BoatAuthError = ""
										if authURL != "" {
											c.OpenURL(authURL)
										}
										mygo.Haptics.Success()
										s.touch()
									})
								})

								if s.BoatAuthUserCode != "" {
									code := s.BoatAuthUserCode
									formatted := formatMobileBoatCode(code)
									ui.Column().Key("mach-boat-code-card").
										Style(
											style.Width(style.Fill),
											style.Padding(12),
											style.Radius(theme.CardRadius),
											style.Background(p.Surface),
											style.BorderWidth(theme.HairlineWidth),
											style.BorderColor(p.Border),
											style.Gap(8),
										).
										Children(func() {
											Label(Body, "1. Sign in on boat.dev in your browser, then enter this agent code:", style.Color{})
											Label(SheetTitle, formatted, p.Tone(theme.ToneAccent).Ink).Style(style.Font("monospace"))
											ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
												if s.BoatAuthURL != "" {
													openURL := s.BoatAuthURL
													Button("mach-boat-open-url", ButtonSpec{
														Variant: ButtonTonal,
														Compact: true,
														Label:   "Open link",
													}).Style(style.Grow(1)).OnClick(func() {
														c.OpenURL(openURL)
													})
												}
												Button("mach-boat-copy-code", ButtonSpec{
													Variant: ButtonTonal,
													Compact: true,
													Label:   "Copy code",
												}).Style(style.Grow(1)).OnClick(func() {
													c.Clipboard().SetText(code)
													mygo.Haptics.Selection()
													st.PushToast(state.ToastInfo, "Agent code copied", formatted)
												})
											})
											ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
												ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
													theme.Activity(14, true)
													Label(Meta, "Waiting for approval…", p.TextMuted)
												})
												Button("mach-boat-cancel", ButtonSpec{
													Variant: ButtonGhost,
													Compact: true,
													Label:   "Cancel",
												}).OnClick(func() {
													cancelCall := s.boatAuthPinnedCall
													s.boatAuthFlowID++
													s.boatAuthEpochValid = false
													s.boatAuthServerFlowID = 0
													s.boatAuthPinnedCall = nil
													s.BoatAuthBusy = false
													s.BoatAuthUserCode = ""
													s.BoatAuthURL = ""
													s.BoatAuthError = ""
													s.touch()
													if cancelCall == nil {
														return
													}
													runBackend(st, func(ctx context.Context) error {
														return cancelCall(ctx, protocol.MethodSandboxOAuthDisconnect, protocol.SandboxOAuthDisconnectParams{
															ProviderID: protocol.SandboxProviderBoat,
														}, nil)
													}, nil)
												})
											})
										})
								}

								if s.BoatAuthError != "" {
									Notice(theme.ToneDanger, s.BoatAuthError)
								}
							})
						})
					})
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
			row := ui.Row().Key("pref-cli-check-now").
				Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).
				Role(ui.RoleButton).
				Label(checkTitle + ", " + checkSub).
				OnClick(checkNow)
			PressFill(row, theme.Palette{}).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
					Label(RowTitle, "CLI updates", style.Color{}).Style(style.SingleLine(true))
					Label(Meta, checkSub, style.Color{}).Style(style.MaxLines(3))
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
	ui.Watch(s.hubPairSheetSig.Get, func(open, prev bool) {
		if open && !prev && !s.HubDiscoverBusy {
			startMobileHubDiscovery(st, s)
		}
	})
	Sheet(s.hubPairSheetSig, SheetSpec{
		Detents: []float32{0.72, 0.92},
		Title:   "Add machine",
	}, func() {
		ui.ScrollView().Key("mobile-hub-sheet-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 24, ScreenMargin), style.Gap(GroupGap)).Children(func() {
				renderDiscoveredHubsSection(st, s, "sheet", true)
				renderHubConnectForm(st, s, "sheet", true)
			})
		})
	})
}

func startMobileHubDiscovery(st *state.AppState, s *Shell) {
	if st == nil || st.Hubs == nil || s == nil || s.HubDiscoverBusy {
		return
	}
	disc, ok := st.Hubs.(state.HubDiscoverer)
	if !ok {
		return
	}
	s.HubDiscoverFetched = true
	s.HubDiscoverBusy = true
	s.HubDiscoverWarning = ""
	s.HubDiscoverHasTSKey = disc.HasTailscaleAPIKey()
	s.touch()

	var res state.HubDiscoverResult
	runHub(st, func(ctx context.Context) error {
		var err error
		res, err = disc.DiscoverHubs(ctx)
		return err
	}, func(err error) {
		s.HubDiscoverBusy = false
		if err != nil {
			s.HubDiscoverWarning = err.Error()
			s.touch()
			return
		}
		s.DiscoveredHubs = res.Hubs
		s.HubDiscoverTSActive = res.TailscaleActive
		s.HubDiscoverTailnet = res.TailnetName
		s.HubDiscoverHasTSKey = res.HasTailscaleKey
		s.HubDiscoverWarning = res.Warning

		// Auto-fill the Hub URL only from authenticated/trusted Tailscale
		// sources; unauthenticated LAN mDNS announcements always require an
		// explicit tap before targeting credentials at them.
		if strings.TrimSpace(s.HubURL) == "" && len(res.Hubs) > 0 {
			isTrustedAutoFill := func(src string) bool {
				return src == "tailscale-api" || src == "tailscale-hub" || src == "saved"
			}
			var pick *state.DiscoveredHubView
			var trustedCount int
			for i := range res.Hubs {
				if !isTrustedAutoFill(res.Hubs[i].Source) {
					continue
				}
				trustedCount++
				if res.Hubs[i].PairingMode && pick == nil {
					pick = &res.Hubs[i]
				}
			}
			if pick == nil && trustedCount == 1 {
				for i := range res.Hubs {
					if isTrustedAutoFill(res.Hubs[i].Source) {
						pick = &res.Hubs[i]
						break
					}
				}
			}
			if pick != nil {
				s.HubURL = pick.Address
				if s.hubURLSig != nil {
					s.hubURLSig.Set(pick.Address)
				}
				if strings.TrimSpace(s.HubName) == "" {
					s.HubName = nonEmpty(pick.Name, pick.Hostname)
					if s.hubNameSig != nil {
						s.hubNameSig.Set(s.HubName)
					}
				}
			}
		}
		s.touch()
	})
}

// sameHubEndpoint compares two hub URLs including scheme, host, effective port,
// path, and query so http:// and https:// endpoints never alias.
func sameHubEndpoint(a, b string) bool {
	na, _, errA := client.NormalizeHubAddress(a)
	nb, _, errB := client.NormalizeHubAddress(b)
	if errA != nil || errB != nil {
		return false
	}
	ua, errA := url.Parse(na)
	ub, errB := url.Parse(nb)
	if errA != nil || errB != nil {
		return false
	}
	effectivePort := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(strings.TrimSuffix(ua.Hostname(), "."), strings.TrimSuffix(ub.Hostname(), ".")) &&
		effectivePort(ua) == effectivePort(ub) &&
		ua.Path == ub.Path &&
		ua.RawQuery == ub.RawQuery
}

func discoveredHubSourceLabel(src string) string {
	switch src {
	case "tailscale-api", "tailscale-dns", "tailscale-hub":
		return "Tailscale"
	case "mdns":
		return "Local network"
	case "saved":
		return "Saved"
	default:
		return ""
	}
}

func renderDiscoveredHubsSection(st *state.AppState, s *Shell, prefix string, inSheet bool) {
	if st == nil || st.Hubs == nil {
		return
	}
	disc, ok := st.Hubs.(state.HubDiscoverer)
	if !ok {
		return
	}
	ui.Dynamic(func() {
		_ = s.track()
		p := theme.Current()

		sectionTitle := "Found on Tailscale"
		if !s.HubDiscoverTSActive {
			sectionTitle = "Nearby hubs"
		}
		scanLabel := "Rescan"
		if s.HubDiscoverBusy {
			scanLabel = "Scanning…"
		}

		ui.Column().Key(prefix + "-disc-wrap").Style(style.Width(style.Fill)).Children(func() {
			SectionLabel(theme.SectionLabelSpec{
				Title: sectionTitle,
				Trailing: func() {
					Button(prefix+"-disc-rescan", ButtonSpec{
						Variant:     ButtonGhost,
						Compact:     true,
						Label:       scanLabel,
						AccessLabel: "Rescan Tailscale for hubs",
						Loading:     s.HubDiscoverBusy,
						Disabled:    s.HubDiscoverBusy,
					}).OnClick(func() {
						mygo.Haptics.Selection()
						startMobileHubDiscovery(st, s)
					})
				},
			})

			Group(func() {
				if s.HubDiscoverBusy && len(s.DiscoveredHubs) == 0 {
					sub := "Looking for novad on Tailscale and Wi-Fi"
					if s.HubDiscoverTailnet != "" {
						sub = "Tailnet: " + s.HubDiscoverTailnet
					}
					GroupRow(prefix+"-disc-loading", GroupRowSpec{
						Leading:  func() { theme.Activity(16, true) },
						Title:    "Scanning network…",
						Subtitle: sub,
						Static:   true,
					})
				} else if len(s.DiscoveredHubs) == 0 {
					title := "No novad hubs found yet"
					sub := "Turn on Tailscale or join the same Wi-Fi, then tap Rescan."
					if s.HubDiscoverTSActive {
						sub = "Open Glitched Nova on your Mac with Tailscale on, type its Tailscale name below, or scan all tailnet devices."
						if s.HubDiscoverTailnet != "" {
							sub = "Tailscale active (" + s.HubDiscoverTailnet + "). Open Glitched Nova on your Mac, type its name below, or scan all tailnet devices."
						}
					}
					GroupRow(prefix+"-disc-empty", GroupRowSpec{
						Leading:  func() { statusDot(p.TextFaint) },
						Title:    title,
						Subtitle: sub,
						Static:   true,
					})
				}

				for i, hub := range s.DiscoveredHubs {
					h := hub
					rowKey := fmt.Sprintf("%s-disc-hub-%d-%s", prefix, i, h.HostID)
					var meta []string
					if h.Address != "" {
						meta = append(meta, h.Address)
					}
					if plat := strings.Trim(h.Platform+"/"+h.Arch, "/"); plat != "" {
						meta = append(meta, plat)
					}
					if h.LatencyMs > 0 {
						meta = append(meta, fmt.Sprintf("%dms", h.LatencyMs))
					}
					if src := discoveredHubSourceLabel(h.Source); src != "" {
						meta = append(meta, src)
					}

					var savedMatch *state.HubProfileView
					if h.SavedHubID != "" {
						for j := range st.SavedHubs {
							if st.SavedHubs[j].ID == h.SavedHubID {
								savedMatch = &st.SavedHubs[j]
								break
							}
						}
					}
					sameSavedAddr := savedMatch != nil && sameHubEndpoint(savedMatch.Address, h.Address)

					dotCol := p.Success
					badgeText := "Online"
					badgeInk := p.Tone(theme.ToneSuccess).Ink
					if h.PairingMode {
						dotCol = p.Warning
						badgeText = "Pairing ready"
						badgeInk = p.Tone(theme.ToneWarning).Ink
					} else if sameSavedAddr {
						badgeText = "Saved"
					} else if savedMatch != nil {
						badgeText = "New address"
						badgeInk = p.Tone(theme.ToneInfo).Ink
					}

					selectHub := func() {
						mygo.Haptics.Selection()
						if sameSavedAddr && !h.PairingMode {
							if inSheet {
								s.HubPairSheetOpen = false
								s.hubPairSheetSig.Set(false)
							}
							switchHub(st, s, h.SavedHubID)
							return
						}
						s.HubURL = h.Address
						s.HubName = nonEmpty(h.Name, h.Hostname)
						s.HubConnectMode = 0
						if s.hubURLSig != nil {
							s.hubURLSig.Set(s.HubURL)
						}
						if s.hubNameSig != nil {
							s.hubNameSig.Set(s.HubName)
						}
						if savedMatch != nil && !sameSavedAddr {
							s.HubStatusMsg = "Found " + nonEmpty(h.Name, h.Address) + " at a new address — enter a pairing code or token to connect."
						} else {
							s.HubStatusMsg = "Selected " + nonEmpty(h.Name, h.Address) + " — enter its pairing code below."
						}
						s.HubStatusIsErr = false
						s.touch()
					}

					GroupRow(rowKey, GroupRowSpec{
						Leading:  func() { statusDot(dotCol) },
						Title:    nonEmpty(h.Name, nonEmpty(h.Hostname, h.Address)),
						Subtitle: strings.Join(meta, " · "),
						Trailing: func() {
							Label(MetaStrong, badgeText, badgeInk).Style(style.SingleLine(true), style.NoShrink(true))
						},
					}).OnClick(selectHub)
				}

				// Optional Tailscale API key row for scanning every machine on the
				// tailnet remotely (including cellular/5G without LAN mDNS).
				tsKeySub := "Scan all online tailnet machines over 5G with a Tailscale API key"
				if s.HubDiscoverHasTSKey {
					tsKeySub = "Tailscale API key saved in secure storage"
				}
				GroupRow(prefix+"-disc-tskey-toggle", GroupRowSpec{
					Leading:  func() { IconTile("globe", nil) },
					Title:    "Scan all Tailscale devices",
					Subtitle: tsKeySub,
					Chevron:  true,
				}).OnClick(func() {
					mygo.Haptics.Selection()
					s.HubTailscaleKeyOpen = !s.HubTailscaleKeyOpen
					s.touch()
				})
			})

			if s.HubDiscoverWarning != "" {
				ui.Box().Style(style.Margin(8, 0, 0, 0)).Children(func() {
					Notice(theme.ToneWarning, s.HubDiscoverWarning)
				})
			}
		})
	})

	// Keep the Tailscale API key input mounted outside ui.Dynamic so typing
	// never remounts the field or drops keyboard focus.
	ui.Show(func() bool {
		_ = s.track()
		return s.HubTailscaleKeyOpen
	}, func() {
		ui.Box().Style(style.Width(style.Fill), style.Margin(8, 0, 0, 0)).Children(func() {
			Group(func() {
				ui.Column().Key(prefix+"-disc-tskey-box").
					Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 14, ScreenMargin), style.Gap(10)).
					Children(func() {
						Field(prefix+"-disc-tskey-in", s.hubTSKeySig, FieldSpec{Label: "Tailscale API key"}).
							Placeholder("tskey-api-…").
							Capitalize(ui.CapitalizeNone).
							Autocorrect(false).
							Password(true).
							Label("Tailscale API key")
						ui.Dynamic(func() {
							_ = s.track()
							ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
								Button(prefix+"-disc-tskey-save", ButtonSpec{
									Variant:  ButtonTonal,
									Compact:  true,
									Label:    "Save & Scan",
									Disabled: s.HubDiscoverBusy,
								}).Style(style.Grow(1)).OnClick(func() {
									key := strings.TrimSpace(s.HubTailscaleAPIKey)
									if key == "" {
										s.HubDiscoverWarning = "Enter a Tailscale API key (tskey-api-…)."
										s.touch()
										return
									}
									if err := disc.SetTailscaleAPIKey(key); err != nil {
										s.HubDiscoverWarning = err.Error()
										s.touch()
										return
									}
									s.HubTailscaleAPIKey = ""
									if s.hubTSKeySig != nil {
										s.hubTSKeySig.Set("")
									}
									s.HubDiscoverHasTSKey = true
									s.HubTailscaleKeyOpen = false
									s.HubDiscoverWarning = ""
									mygo.Haptics.Success()
									startMobileHubDiscovery(st, s)
								})
								if s.HubDiscoverHasTSKey {
									Button(prefix+"-disc-tskey-clear", ButtonSpec{
										Variant:  ButtonGhost,
										Compact:  true,
										Tone:     theme.ToneDanger,
										Label:    "Remove key",
										Disabled: s.HubDiscoverBusy,
									}).OnClick(func() {
										if err := disc.SetTailscaleAPIKey(""); err != nil {
											s.HubDiscoverWarning = err.Error()
											mygo.Haptics.Error()
											s.touch()
											return
										}
										s.HubDiscoverHasTSKey = false
										s.HubTailscaleKeyOpen = false
										s.HubDiscoverWarning = ""
										mygo.Haptics.Selection()
										startMobileHubDiscovery(st, s)
									})
								}
							})
						})
					})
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
