package pages

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type sandboxCredDraft struct {
	APIKey  *ui.Signal[string]
	Org     *ui.Signal[string]
	BaseURL *ui.Signal[string]
}

var canonicalSandboxOrder = []protocol.SandboxProviderID{
	protocol.SandboxProviderBoat,
	protocol.SandboxProviderDocker,
	protocol.SandboxProviderDaytona,
	protocol.SandboxProviderSprites,
	protocol.SandboxProviderE2B,
}

var sandboxSizeOrder = []string{"small", "default", "large", "xlarge"}

func defaultSandboxProviderMeta(id protocol.SandboxProviderID) protocol.SandboxProviderInfo {
	switch id {
	case protocol.SandboxProviderBoat:
		return protocol.SandboxProviderInfo{
			ID:          protocol.SandboxProviderBoat,
			Name:        "boat.dev",
			Description: "Full-root Ubuntu cloud VMs with snapshots, fork, SSH, and pre-installed Claude Code & Codex.",
			DocsURL:     "https://docs.boat.dev",
			Available:   true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     true,
				SupportsBaseURL:    true,
				SupportsStopResume: true,
				SupportsSnapshots:  true,
				SupportsFork:       true,
				SupportsSSH:        true,
				SupportsPortProxy:  true,
				SupportsDesktopURL: true,
			},
		}
	case protocol.SandboxProviderDocker:
		return protocol.SandboxProviderInfo{
			ID:          protocol.SandboxProviderDocker,
			Name:        "Docker / OrbStack",
			Description: "Local Linux containers over Docker Desktop, OrbStack, or Colima Unix socket.",
			DocsURL:     "https://docs.docker.com/reference/api/engine/",
			Available:   true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     false,
				SupportsBaseURL:    true,
				SupportsStopResume: true,
			},
		}
	case protocol.SandboxProviderDaytona:
		return protocol.SandboxProviderInfo{
			ID:          protocol.SandboxProviderDaytona,
			Name:        "Daytona",
			Description: "Cloud development sandboxes with REST lifecycle, Toolbox exec, and preview URLs.",
			DocsURL:     "https://www.daytona.io/docs/",
			Available:   true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     true,
				SupportsBaseURL:    true,
				SupportsStopResume: true,
				SupportsSSH:        true,
				SupportsPortProxy:  true,
			},
		}
	case protocol.SandboxProviderSprites:
		return protocol.SandboxProviderInfo{
			ID:          protocol.SandboxProviderSprites,
			Name:        "Fly Sprites",
			Description: "Persistent stateful ext4 microVMs on Fly.io with checkpoints and *.sprites.app routing.",
			DocsURL:     "https://docs.sprites.dev/",
			Available:   true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     true,
				SupportsBaseURL:    true,
				SupportsStopResume: true,
				SupportsSnapshots:  true,
				SupportsPortProxy:  true,
			},
		}
	case protocol.SandboxProviderE2B:
		return protocol.SandboxProviderInfo{
			ID:          protocol.SandboxProviderE2B,
			Name:        "E2B",
			Description: "Firecracker microVM sandboxes with pause/resume snapshots and exposed HTTPS/WSS ports.",
			DocsURL:     "https://e2b.dev/docs",
			Available:   true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     true,
				SupportsBaseURL:    true,
				SupportsStopResume: true,
				SupportsPortProxy:  true,
			},
		}
	default:
		return protocol.SandboxProviderInfo{ID: id, Name: string(id), Available: true}
	}
}

func sandboxProviderDisplayName(id protocol.SandboxProviderID, fallback string) string {
	switch id {
	case protocol.SandboxProviderBoat:
		return "boat.dev"
	case protocol.SandboxProviderDocker:
		return "Docker / OrbStack"
	case protocol.SandboxProviderDaytona:
		return "Daytona"
	case protocol.SandboxProviderSprites:
		return "Fly Sprites"
	case protocol.SandboxProviderE2B:
		return "E2B"
	default:
		if strings.TrimSpace(fallback) != "" {
			return strings.TrimSpace(fallback)
		}
		return string(id)
	}
}

func mergedSandboxProviders(st *state.AppState) []protocol.SandboxProviderInfo {
	liveByID := make(map[protocol.SandboxProviderID]protocol.SandboxProviderInfo)
	if st != nil {
		for _, sp := range st.SandboxProviders {
			liveByID[sp.ID] = sp
		}
	}
	out := make([]protocol.SandboxProviderInfo, 0, len(canonicalSandboxOrder))
	for _, id := range canonicalSandboxOrder {
		def := defaultSandboxProviderMeta(id)
		if live, ok := liveByID[id]; ok {
			if live.Description == "" {
				live.Description = def.Description
			}
			if live.DocsURL == "" {
				live.DocsURL = def.DocsURL
			}
			live.Name = sandboxProviderDisplayName(id, live.Name)
			out = append(out, live)
		} else {
			out = append(out, def)
		}
	}
	return out
}

func (ss *settingsPageState) draftForSandboxProvider(id protocol.SandboxProviderID, curBaseURL string) *sandboxCredDraft {
	if ss.SandboxDrafts == nil {
		ss.SandboxDrafts = make(map[protocol.SandboxProviderID]*sandboxCredDraft)
	}
	d, ok := ss.SandboxDrafts[id]
	if !ok {
		d = &sandboxCredDraft{
			APIKey:  ui.NewSignal(""),
			Org:     ui.NewSignal(""),
			BaseURL: ui.NewSignal(curBaseURL),
		}
		ss.SandboxDrafts[id] = d
	}
	return d
}

func fetchMachinesAndSandboxes(st *state.AppState, ss *settingsPageState, force bool) {
	if st == nil || st.Backend == nil {
		return
	}
	if ss.DevicesLoading || (ss.DevicesFetched && !force) {
		return
	}
	ss.DevicesLoading = true
	var (
		hostRes protocol.HostListResult
		provRes protocol.SandboxProvidersResult
		sbRes   protocol.SandboxListResult
		hasHost bool
		hasProv bool
		hasSB   bool
	)
	runRPC(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodHostList, protocol.HostListParams{IncludeDisabled: true}, &hostRes); err == nil {
			hasHost = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodSandboxProviders, nil, &provRes); err == nil {
			hasProv = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodSandboxList, protocol.SandboxListParams{Refresh: force}, &sbRes); err == nil {
			hasSB = true
		}
		return nil
	}, func(_ error) {
		ss.DevicesLoading = false
		ss.DevicesFetched = true
		if hasHost && (len(hostRes.Hosts) > 0 || force) {
			st.Hosts = hostRes.Hosts
		}
		if hasProv && (len(provRes.Providers) > 0 || force) {
			st.SandboxProviders = provRes.Providers
		}
		if hasSB && (len(sbRes.Sandboxes) > 0 || force) {
			st.Sandboxes = sbRes.Sandboxes
		}
		ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
		st.Touch(state.DomainData)
	})
}

func runHubOp(st *state.AppState, call func(ctx context.Context) error, onDone func(err error)) {
	if st == nil || st.Hubs == nil || call == nil {
		return
	}
	if st.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			onDone(err)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			st.Dispatch(func() {
				onDone(err)
			})
		}
	}()
}

func (p *Pages) renderSettingsMachinesAndSandboxes(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings
	if ss.HostTestResults == nil {
		ss.HostTestResults = make(map[string]protocol.HostTestResult)
	}

	// Honor quick-navigation shortcut from Home ("+ New boat.dev sandbox…") and initial fetches outside view body.
	ui.Watch(func() uint64 {
		return st.Track(state.DomainNav, state.DomainData, state.DomainConnection)
	}, func(_, _ uint64) {
		if tab := st.ActiveTab(); tab != nil && tab.Route.Kind == state.RouteSettings && tab.Route.Section == "devices" && tab.Route.SubPath == "new-sandbox-boat" {
			ss.ShowNewSandbox.Set(true)
			ss.NewSandboxProviderIdx.Set(0)
			tab.Route.SubPath = ""
		}
		if !ss.HubsFetched && st.Hubs != nil {
			ss.HubsFetched = true
			st.RefreshHubs()
		}
		if !ss.DevicesFetched && !ss.DevicesLoading && len(st.Hosts) == 0 && len(st.SandboxProviders) == 0 && len(st.Sandboxes) == 0 {
			fetchMachinesAndSandboxes(st, ss, false)
		}
	})

	// 0. Active Hub (Control Server) card
	p.renderActiveHubCard(st, q, pal)

	// 1. Local machine / Hub server card
	p.renderLocalMachineCard(st, q, pal)

	// 2. Remote computers (Machines) card
	p.renderRemoteMachinesCard(st, q, pal)

	// 3. Sandbox providers (BYOA/K) card
	p.renderSandboxProvidersCard(st, q, pal)

	// 4. Managed sandboxes card
	p.renderManagedSandboxesCard(st, q, pal)
}

func (p *Pages) renderActiveHubCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

	setGroupTitle("Active Hub (Control Server)", func() {
		ui.DynamicOn(ss.ShowConnectHub.Get, func(open bool) {
			toggleLbl := "Connect to VPS / Remote Hub"
			toggleIcon := "plus"
			if open {
				toggleLbl = "Close form"
				toggleIcon = "xmark"
			}
			setAction("hub-connect-toggle", theme.ButtonSecondary, toggleIcon, toggleLbl, func() {
				next := !ss.ShowConnectHub.Peek()
				ss.ShowConnectHub.Set(next)
				if !next {
					ss.HubStatusMessage.Set("")
					ss.HubStatusIsError.Set(false)
				}
			})
		})
	})

	setCard("set-hub-card", func() {
		// Current active hub summary row
		ui.Dynamic(func() {
			st.Track(state.DomainConnection, state.DomainData)
			_ = ss.devicesRev.Get()
			activeHub := st.ActiveHub
			if activeHub.ID == "" {
				activeHub = state.DefaultLocalHubProfile()
			}
			isRemote := st.IsRemoteHub()
			activeName := nonEmpty(activeHub.Name, st.ActiveHubLabel())
			kindLabel := "Local daemon"
			if isRemote {
				kindLabel = "Remote VPS"
			}

			connLabel := "Connected"
			connTone := theme.ToneSuccess
			switch {
			case st.HubSwitching:
				connLabel = "Switching…"
				connTone = theme.ToneAccent
			case st.Connection == state.ConnReconnecting:
				connLabel = "Reconnecting"
				connTone = theme.ToneWarning
			case st.Connection != state.ConnConnected:
				connLabel = "Offline"
				connTone = theme.ToneDanger
			}

			query := q()
			matched := query != "" && matchesQuery(query, activeName, activeHub.Address, activeHub.Hostname, kindLabel, "hub vps remote control server local daemon")
			bg := style.Color{}
			if matched {
				bg = pal.Get().Accent.Alpha(0.07)
			}
			ui.Row().Key("hub-active-row").
				Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Background(bg)).
				Children(func() {
					ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
							theme.BodyStrong.Apply(ui.Text(activeName)).Style(style.TextColor(style.Palette.Text))
							theme.NeutralChip(kindLabel)
							theme.TonalChip(connTone, connLabel)
							if activeHub.Platform != "" || activeHub.Arch != "" {
								plat := strings.Trim(activeHub.Platform+"/"+activeHub.Arch, "/")
								theme.NeutralChip(plat)
							}
							if activeHub.Version != "" {
								theme.NeutralChip(activeHub.Version)
							}
						})
						if isRemote && strings.TrimSpace(activeHub.Address) != "" {
							theme.Mono.Apply(ui.Text(activeHub.Address)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
						}
					})
				})
		})

		// Collapsible Connect to VPS / Remote Hub form
		ui.Show(ss.ShowConnectHub.Get, func() {
			p.renderConnectHubForm(st, pal)
		})

		// Saved hubs list (shown whenever multiple hubs or a remote hub exist)
		savedHubs := ui.NewMemoFunc(func() []state.HubProfileView {
			st.Track(state.DomainConnection, state.DomainData)
			show := len(st.SavedHubs) > 1 || (len(st.SavedHubs) == 1 && strings.EqualFold(st.SavedHubs[0].Kind, "remote"))
			if !show {
				return nil
			}
			return slices.Clone(st.SavedHubs)
		}, func(a, b []state.HubProfileView) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if a[i] != b[i] {
					return false
				}
			}
			return true
		})

		ui.Show(func() bool { return len(savedHubs.Get()) > 0 }, func() {
			ui.For(savedHubs.Get, func(h state.HubProfileView) string { return h.ID }, func(hub state.HubProfileView) {
				hid := hub.ID
				isLocalHub := hid == "local" || strings.EqualFold(hub.Kind, "local")
				hubName := nonEmpty(hub.Name, nonEmpty(hub.Hostname, hid))
				isCurrent := func() bool {
					st.Track(state.DomainConnection, state.DomainData)
					activeID := st.ActiveHub.ID
					if activeID == "" {
						activeID = state.DefaultLocalHubProfile().ID
					}
					return hub.Active || (hid != "" && hid == activeID)
				}

				ui.Row().Key("hub-saved-"+hid).
					Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).
					Children(func() {
						ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
								theme.BodyStrong.Apply(ui.Text(hubName)).Style(style.TextColor(style.Palette.Text))
								if isLocalHub {
									theme.NeutralChip("Local")
								} else {
									theme.TonalChip(theme.ToneAccent, "VPS")
								}
								ui.Show(isCurrent, func() {
									theme.TonalChip(theme.ToneSuccess, "Active")
								})
								if hub.Platform != "" || hub.Arch != "" {
									plat := strings.Trim(hub.Platform+"/"+hub.Arch, "/")
									theme.NeutralChip(plat)
								}
							})
							if !isLocalHub && strings.TrimSpace(hub.Address) != "" {
								theme.Mono.Apply(ui.Text(hub.Address)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
							}
						})
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
							switchDisabled := func() bool {
								st.Track(state.DomainConnection)
								return isCurrent() || st.HubSwitching || ss.HubActionBusy.Get() || st.Hubs == nil
							}
							setButton("hub-switch-"+hid, "arrow.left.arrow.right", "Switch", false, func() {
								if isCurrent() || st.HubSwitching || ss.HubActionBusy.Peek() || st.Hubs == nil {
									return
								}
								st.HubSwitching = true
								ss.HubActionBusy.Set(true)
								ss.HubStatusMessage.Set("")
								ss.HubStatusIsError.Set(false)
								st.Touch(state.DomainConnection)
								runHubOp(st, func(ctx context.Context) error {
									return st.Hubs.SwitchHub(ctx, hid)
								}, func(err error) {
									st.HubSwitching = false
									ss.HubActionBusy.Set(false)
									st.Touch(state.DomainConnection)
									if err != nil {
										ss.HubStatusMessage.Set(err.Error())
										ss.HubStatusIsError.Set(true)
										st.PushToast(state.ToastError, "Hub switch failed", err.Error())
										return
									}
									ss.DevicesFetched = false
									st.RefreshHubs()
									st.Touch(state.DomainData, state.DomainConnection)
									st.PushToast(state.ToastSuccess, "Switched hub", hubName)
								})
							}).Label("Switch to "+hubName).Disabled(switchDisabled).Style(ui.LiveOpacity(func() float32 {
								if switchDisabled() {
									return 0.45
								}
								return 1
							}))

							if !isLocalHub {
								remDisabled := func() bool {
									st.Track(state.DomainConnection)
									return ss.HubActionBusy.Get() || st.HubSwitching || st.Hubs == nil
								}
								setButton("hub-rem-"+hid, "trash", "Remove", true, func() {
									if ss.HubActionBusy.Peek() || st.HubSwitching || st.Hubs == nil {
										return
									}
									ss.HubActionBusy.Set(true)
									runHubOp(st, func(ctx context.Context) error {
										return st.Hubs.RemoveHub(ctx, hid)
									}, func(err error) {
										ss.HubActionBusy.Set(false)
										if err != nil {
											st.PushToast(state.ToastError, "Remove hub failed", err.Error())
											return
										}
										st.RefreshHubs()
										st.Touch(state.DomainData, state.DomainConnection)
										st.PushToast(state.ToastInfo, "Hub removed", hubName)
									})
								}).Label("Remove hub "+hubName).Disabled(remDisabled).Style(ui.LiveOpacity(func() float32 {
									if remDisabled() {
										return 0.45
									}
									return 1
								}))
							}
						})
					})
			})
		})
	})
}

func (p *Pages) renderConnectHubForm(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

	buildParams := func(activate bool) state.HubConnectParams {
		params := state.HubConnectParams{
			Name:     strings.TrimSpace(ss.HubDraftName.Peek()),
			Address:  strings.TrimSpace(ss.HubDraftAddress.Peek()),
			Activate: activate,
		}
		if ss.ConnectHubMode.Peek() == 0 {
			params.PairingCode = strings.TrimSpace(ss.HubDraftPairingCode.Peek())
		} else {
			params.Token = strings.TrimSpace(ss.HubDraftToken.Peek())
			params.TokenHeader = strings.TrimSpace(ss.HubDraftTokenHeader.Peek())
		}
		return params
	}

	ui.Column().Key("hub-connect-form").
		Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
				theme.BodyStrong.Apply(ui.Text("Connect to VPS / Remote Hub")).Style(style.TextColor(style.Palette.Text))
				theme.Segmented(ss.ConnectHubMode, "Pair with code", "URL + Token").Key("hub-connect-mode").Label("Hub auth mode")
			})

			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				setField(ss.HubDraftAddress).Placeholder("https://vps.tailnet:3773").Key("hub-draft-addr").Label("Hub URL").Style(style.Grow(1))
				setField(ss.HubDraftName).Placeholder("my-vps (optional)").Key("hub-draft-name").Label("Hub display name").Style(style.Width(170))
			})

			ui.Show(func() bool { return ss.ConnectHubMode.Get() == 0 }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					setField(ss.HubDraftPairingCode).Placeholder("NOVA-XXXX-XXXX").Key("hub-draft-pair-code").Label("Hub pairing code").Style(style.Grow(1))
				})
			}, func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					setField(ss.HubDraftToken).Password(true).Placeholder("Bearer token").Key("hub-draft-token").Label("Hub bearer token").Style(style.Grow(1))
					setField(ss.HubDraftTokenHeader).Placeholder("Token header (optional)").Key("hub-draft-token-hdr").Label("Hub token header").Style(style.Width(190))
				})
			})

			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
				ui.Box().Style(style.Grow(1)).Children(func() {
					ui.Show(func() bool { return ss.HubStatusMessage.Get() != "" }, func() {
						theme.Small.Apply(ui.Text(ss.HubStatusMessage.Get)).Style(style.TextColor(func() style.Color {
							if ss.HubStatusIsError.Get() {
								return pal.Get().Danger
							}
							return pal.Get().Success
						}))
					})
				})

				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
					isBusy := func() bool {
						st.Track(state.DomainConnection)
						return ss.HubActionBusy.Get() || st.HubSwitching
					}
					setButton("hub-test-btn", "checkmark", "Test", false, func() {
						if ss.HubActionBusy.Peek() || st.HubSwitching {
							return
						}
						if st.Hubs == nil {
							ss.HubStatusMessage.Set("Hub controller unavailable.")
							ss.HubStatusIsError.Set(true)
							return
						}
						params := buildParams(false)
						if params.Address == "" {
							ss.HubStatusMessage.Set("Enter a hub URL first.")
							ss.HubStatusIsError.Set(true)
							return
						}
						ss.HubActionBusy.Set(true)
						ss.HubStatusMessage.Set("Testing hub connection…")
						ss.HubStatusIsError.Set(false)
						var tested state.HubProfileView
						runHubOp(st, func(ctx context.Context) error {
							var err error
							tested, err = st.Hubs.TestHub(ctx, params)
							return err
						}, func(err error) {
							ss.HubActionBusy.Set(false)
							if err != nil {
								ss.HubStatusMessage.Set(err.Error())
								ss.HubStatusIsError.Set(true)
								st.PushToast(state.ToastError, "Hub test failed", err.Error())
								return
							}
							info := nonEmpty(tested.Hostname, nonEmpty(tested.Name, params.Address))
							if tested.Platform != "" || tested.Arch != "" {
								info += " (" + strings.Trim(tested.Platform+"/"+tested.Arch, "/") + ")"
							}
							if tested.Version != "" {
								info += " " + tested.Version
							}
							ss.HubStatusMessage.Set("Reachable: " + info)
							ss.HubStatusIsError.Set(false)
							st.PushToast(state.ToastSuccess, "Hub reachable", info)
						})
					}).Label("Test hub").Disabled(isBusy).Style(ui.LiveOpacity(func() float32 {
						if isBusy() {
							return 0.45
						}
						return 1
					}))

					ui.DynamicOn(func() bool {
						st.Track(state.DomainConnection)
						return st.HubSwitching
					}, func(switching bool) {
						connectLbl := "Connect & Switch"
						if switching {
							connectLbl = "Connecting…"
						}
						setPrimaryButton("hub-connect-btn", "bolt", connectLbl, func() {
							if ss.HubActionBusy.Peek() || st.HubSwitching {
								return
							}
							if st.Hubs == nil {
								ss.HubStatusMessage.Set("Hub controller unavailable.")
								ss.HubStatusIsError.Set(true)
								return
							}
							params := buildParams(true)
							if params.Address == "" {
								ss.HubStatusMessage.Set("Enter a hub URL to connect.")
								ss.HubStatusIsError.Set(true)
								return
							}
							if ss.ConnectHubMode.Peek() == 0 && params.PairingCode == "" {
								ss.HubStatusMessage.Set("Enter a one-time pairing code (or switch to URL + Token).")
								ss.HubStatusIsError.Set(true)
								return
							}
							st.HubSwitching = true
							ss.HubActionBusy.Set(true)
							ss.HubStatusMessage.Set("")
							ss.HubStatusIsError.Set(false)
							st.Touch(state.DomainConnection)
							var added state.HubProfileView
							runHubOp(st, func(ctx context.Context) error {
								var err error
								added, err = st.Hubs.AddAndConnectHub(ctx, params)
								return err
							}, func(err error) {
								st.HubSwitching = false
								ss.HubActionBusy.Set(false)
								st.Touch(state.DomainConnection)
								if err != nil {
									ss.HubStatusMessage.Set(err.Error())
									ss.HubStatusIsError.Set(true)
									st.PushToast(state.ToastError, "Hub connection failed", err.Error())
									return
								}
								if added.ID != "" {
									added.Active = true
									st.ActiveHub = added
								}
								ss.HubDraftAddress.Set("")
								ss.HubDraftPairingCode.Set("")
								ss.HubDraftToken.Set("")
								ss.HubDraftTokenHeader.Set("")
								ss.HubDraftName.Set("")
								ss.HubStatusMessage.Set("")
								ss.HubStatusIsError.Set(false)
								ss.ShowConnectHub.Set(false)
								ss.DevicesFetched = false
								st.RefreshHubs()
								st.Touch(state.DomainData, state.DomainConnection)
								st.PushToast(state.ToastSuccess, "Connected to VPS hub", nonEmpty(added.Name, nonEmpty(added.Hostname, params.Address)))
							})
						}).Label("Connect & Switch").Disabled(isBusy).Style(ui.LiveOpacity(func() float32 {
							if isBusy() {
								return 0.45
							}
							return 1
						}))
					})
				})
			})
		})
}

func (p *Pages) renderLocalMachineCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	isRemote := func() bool {
		st.Track(state.DomainConnection, state.DomainData)
		return st.IsRemoteHub()
	}

	sectionTitle := func() string {
		if isRemote() {
			hostName := nonEmpty(st.ActiveHub.Hostname, st.ActiveHubLabel())
			if h, ok := st.HostByID("local"); ok && strings.TrimSpace(h.Hostname) != "" {
				hostName = strings.TrimSpace(h.Hostname)
			}
			return fmt.Sprintf("Hub server (%s)", hostName)
		}
		return "Local machine"
	}

	ui.DynamicOn(sectionTitle, func(title string) {
		setGroupTitle(title, nil)
	})

	ui.Show(isRemote, func() {
		theme.Small.Apply(ui.Text("Threads created on this host run directly on your connected VPS hub.")).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.Padding(0, 0, theme.Space4, 0))
	})

	dockerSleepPresets := []int{0, 5, 15, 30, 60}
	dockerSleepSig := prefIntSignal(st, func() int {
		eff := st.Preferences.EffectiveDockerAutoSleepMinutes()
		for i, preset := range dockerSleepPresets {
			if preset == eff {
				return i
			}
		}
		return 2
	})
	cloneSig := prefStringSignal(st, func() string { return st.Preferences.CloneFolder })
	wtSig := prefStringSignal(st, func() string { return st.Preferences.WorktreeFolder })

	setCard("set-dev-card", func() {
		awakeTitle := "Keep awake while running"
		awakeSub := "Prevent macOS sleep while local agent runs or automations are active."
		clonePlaceholder := "~/Projects"
		wtTitle := "Local storage path for thread git worktrees."
		wtPlaceholder := "~/.glitched-nova/worktrees"
		savedToast := "Local machine settings updated"
		if st.IsRemoteHub() {
			awakeTitle = "Hub keep-awake"
			awakeSub = "Prevent the connected hub server from idling while agent runs are active."
			clonePlaceholder = "/srv/repos"
			wtTitle = "Storage path on the hub server for thread git worktrees."
			wtPlaceholder = "/var/lib/nova/worktrees"
			savedToast = "Hub server settings updated"
		}
		settingRowItem("dev-awake", awakeTitle, awakeSub, "keep awake sleep caffeinate hub", q, pal, func() {
			prefSwitch(st, "set-dev-awake", awakeTitle, func() bool { return st.Preferences.KeepAwake }, func(v bool) {
				st.Preferences.KeepAwake = v
			})
		})
		settingRowItem(
			"dev-docker-auto-sleep",
			"Docker auto-sleep",
			"Sleep idle Docker sandboxes (including Captains) when no runs or terminals are active. They wake automatically when messaged.",
			"docker auto sleep idle sandbox container captain wake",
			q,
			pal,
			func() {
				theme.Segmented(dockerSleepSig, "Off", "5 min", "15 min", "30 min", "60 min").
					Key("set-docker-auto-sleep").
					Label("Docker auto-sleep").
					OnChange(func() {
						idx := dockerSleepSig.Peek()
						if idx >= 0 && idx < len(dockerSleepPresets) {
							mins := dockerSleepPresets[idx]
							st.Preferences.DockerAutoSleepMinutes = &mins
							persistPrefs(st)
						}
					})
			},
		)
		settingRowItem("dev-clone", "Clone folder", "Default folder for cloned repositories.", "clone folder directory", q, pal, func() {
			setField(cloneSig).
				Placeholder(clonePlaceholder).
				OnChange(func() { st.Preferences.CloneFolder = cloneSig.Peek() }).
				Key("set-dev-clone").
				Style(style.Width(240))
		})
		settingRowItem("dev-wt", "Worktree folder", wtTitle, "worktree folder directory", q, pal, func() {
			setField(wtSig).
				Placeholder(wtPlaceholder).
				OnChange(func() { st.Preferences.WorktreeFolder = wtSig.Peek() }).
				Key("set-dev-wt").
				Style(style.Width(220))
			setAction("set-dev-save", theme.ButtonSecondary, "checkmark", "Save", func() {
				st.Preferences.CloneFolder = cloneSig.Peek()
				st.Preferences.WorktreeFolder = wtSig.Peek()
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Saved", savedToast)
			})
		})
	})
}

func (p *Pages) renderRemoteMachinesCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

	machines := ui.NewMemoFunc(func() []protocol.Host {
		st.Track(state.DomainData)
		_ = ss.devicesRev.Get()
		var out []protocol.Host
		for _, h := range st.Hosts {
			if h.IsLocal || h.Kind == protocol.HostKindLocal {
				continue
			}
			if h.Kind == protocol.HostKindMachine || h.Kind == "" {
				out = append(out, h)
			}
		}
		return out
	}, func(a, b []protocol.Host) bool {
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

	runTailscaleDiscovery := func() {
		if ss.TailscaleScanning.Peek() {
			return
		}
		pairingOnly := !ss.TailscaleShowAll.Peek()
		ss.TailscaleScanning.Set(true)
		var res protocol.HostDiscoverTailscaleResult
		runRPC(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodHostDiscoverTailscale, protocol.HostDiscoverTailscaleParams{
				ProbeNova:   true,
				PairingOnly: pairingOnly,
			}, &res)
		}, func(err error) {
			ss.TailscaleScanning.Set(false)
			ss.TailscaleScanned.Set(true)
			if err != nil {
				st.PushToast(state.ToastError, "Tailscale discovery failed", err.Error())
				return
			}
			ss.TailscalePeers = res.Peers
			ss.TailscaleSelfDNS = res.SelfDNSName
			ss.TailscaleWarning = res.Warning
			ss.TailscaleTotalOnline = res.TotalOnlinePeers
			ss.TailscaleNovaCount = res.NovaPeersCount
			ss.TailscalePairingCount = res.PairingPeersCount
			ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
			if len(res.Peers) > 0 {
				if pairingOnly {
					st.PushToast(state.ToastInfo, "Tailscale discovery", fmt.Sprintf("Found %d peer(s) in pairing mode", len(res.Peers)))
				} else {
					st.PushToast(state.ToastInfo, "Tailscale discovery", fmt.Sprintf("Found %d peer(s)", len(res.Peers)))
				}
			} else if res.Warning != "" {
				st.PushToast(state.ToastWarning, "Tailscale", res.Warning)
			}
		})
	}

	setGroupTitle("Remote computers", func() {
		ui.Show(func() bool {
			st.Track(state.DomainConnection)
			return st.IsRemoteHub() && st.Hubs != nil
		}, func() {
			ui.DynamicOn(ss.PeerJoinBusy.Get, func(busy bool) {
				peerLbl := "Pair this MacBook as a peer"
				if busy {
					peerLbl = "Pairing MacBook…"
				}
				peerBtn := setButton("mach-join-peer", "laptopcomputer", peerLbl, false, func() {
					if ss.PeerJoinBusy.Peek() || st.Hubs == nil {
						return
					}
					ss.PeerJoinBusy.Set(true)
					var peerHost protocol.Host
					runHubOp(st, func(ctx context.Context) error {
						var err error
						peerHost, err = st.Hubs.JoinCurrentHubAsPeer(ctx, "")
						return err
					}, func(err error) {
						ss.PeerJoinBusy.Set(false)
						if err != nil {
							st.PushToast(state.ToastError, "MacBook peer pairing failed", err.Error())
							return
						}
						if peerHost.ID != "" {
							st.UpsertHost(peerHost)
						}
						ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
						st.Touch(state.DomainData)
						st.PushToast(state.ToastSuccess, "MacBook paired as peer", nonEmpty(peerHost.Name, "This MacBook is now registered with your VPS hub."))
					})
				}).Label("Pair this MacBook as a peer")
				if busy {
					peerBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
				}
			})
		})
		ui.DynamicOn(ss.TailscaleScanning.Get, func(scanning bool) {
			discoverLbl := "Discover Tailscale"
			if scanning {
				discoverLbl = "Scanning…"
			}
			setButton("mach-discover-ts", "globe", discoverLbl, false, func() {
				runTailscaleDiscovery()
			})
		})
		ui.DynamicOn(ss.ShowAddMachine.Get, func(open bool) {
			addLbl := "Add machine"
			addIcon := "plus"
			if open {
				addLbl = "Close form"
				addIcon = "xmark"
			}
			setAction("mach-add-toggle", theme.ButtonSecondary, addIcon, addLbl, func() {
				ss.ShowAddMachine.Set(!ss.ShowAddMachine.Peek())
			})
		})
	})

	setCard("set-machines-card", func() {
		// Inline Add Machine drawer/form
		ui.Show(ss.ShowAddMachine.Get, func() {
			p.renderAddMachineForm(st, pal)
		})

		// Discovered Tailscale peers section
		ui.Show(ss.TailscaleScanned.Get, func() {
			ui.Column().Key("mach-ts-results").
				Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
				Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
						theme.BodyStrong.Apply(ui.Text(func() string {
							_ = ss.devicesRev.Get()
							if ss.TailscaleSelfDNS != "" {
								return "Tailscale peers · " + ss.TailscaleSelfDNS
							}
							return "Tailscale peers"
						})).Style(style.TextColor(style.Palette.Text))
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
							ui.DynamicOn(ss.TailscaleShowAll.Get, func(showAll bool) {
								toggleLbl := "Show all peers"
								if showAll {
									toggleLbl = "Pairing mode only"
								}
								setButton("mach-ts-filter-toggle", "line.3.horizontal.decrease.circle", toggleLbl, false, func() {
									ss.TailscaleShowAll.Set(!ss.TailscaleShowAll.Peek())
									ss.TailscalePairTargetID.Set("")
									ss.TailscalePairCodeDraft.Set("")
									runTailscaleDiscovery()
								})
							})
							setButton("mach-ts-dismiss", "xmark", "Hide", false, func() {
								ss.TailscaleScanned.Set(false)
								ss.TailscalePairTargetID.Set("")
								ss.TailscalePairCodeDraft.Set("")
							})
						})
					})
					ui.Show(func() bool {
						_ = ss.devicesRev.Get()
						return ss.TailscaleWarning != ""
					}, func() {
						theme.Small.Apply(ui.Text(func() string {
							_ = ss.devicesRev.Get()
							return ss.TailscaleWarning
						})).Style(style.TextColor(func() style.Color { return pal.Get().Warning }))
					})
					ui.Show(func() bool {
						_ = ss.devicesRev.Get()
						return len(ss.TailscalePeers) == 0
					}, func() {
						theme.Small.Apply(ui.Text(func() string {
							_ = ss.devicesRev.Get()
							if !ss.TailscaleShowAll.Get() {
								if ss.TailscaleTotalOnline > 0 && ss.TailscaleNovaCount > 0 {
									return fmt.Sprintf("No Tailscale machines in pairing mode (checked %d online peer(s), %d running novad). Run novad pair on the remote machine to enable pairing mode.", ss.TailscaleTotalOnline, ss.TailscaleNovaCount)
								}
								return fmt.Sprintf("No Tailscale machines in pairing mode (checked %d online peer(s)). Run novad pair on the remote machine to enable pairing mode.", ss.TailscaleTotalOnline)
							}
							return "No online Tailscale peers detected."
						})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
					})
					ui.For(func() []protocol.TailscalePeer {
						_ = ss.devicesRev.Get()
						return slices.Clone(ss.TailscalePeers)
					}, func(pr protocol.TailscalePeer) string {
						return nonEmpty(pr.ID, nonEmpty(pr.HostName, pr.DNSName))
					}, func(pr protocol.TailscalePeer) {
						addr := pr.HTTPURL
						if addr == "" && pr.DNSName != "" {
							addr = pr.DNSName
						} else if addr == "" && len(pr.TailscaleIPs) > 0 {
							addr = pr.TailscaleIPs[0]
						}
						peerKey := nonEmpty(pr.ID, nonEmpty(pr.HostName, pr.DNSName))
						peerName := nonEmpty(pr.HostName, pr.DNSName)
						isPairingOpen := func() bool {
							return pr.PairingMode && ss.TailscalePairTargetID.Get() == peerKey
						}
						ui.Column().Key("ts-peer-"+peerKey).
							Style(
								style.Width(style.Fill),
								style.Padding(theme.Space8, theme.Space8),
								style.Radius(theme.ControlRadius),
								style.Background(func() style.Color { return pal.Get().Card }),
								style.BorderWidth(theme.HairlineWidth),
								style.BorderColor(func() style.Color { return pal.Get().Hairline }),
								style.Gap(theme.Space8),
							).
							Children(func() {
								ui.Row().
									Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).
									Children(func() {
										ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
											ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
												online := pr.Online
												ui.DynamicOn(func() style.Color {
													if online {
														return pal.Get().Success
													}
													return pal.Get().TextFaint
												}, func(c style.Color) {
													theme.Dot(c)
												})
												theme.BodyStrong.Apply(ui.Text(peerName)).Style(style.TextColor(style.Palette.Text))
												if pr.PairingMode {
													theme.TonalChip(theme.ToneSuccess, "Pairing mode")
												}
												if pr.NovaDetected {
													theme.TonalChip(theme.ToneAccent, "novad")
												}
												if pr.OS != "" {
													theme.NeutralChip(pr.OS)
												}
												if pr.Version != "" {
													theme.NeutralChip(pr.Version)
												}
											})
											if addr != "" {
												theme.Mono.Apply(ui.Text(addr)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
											}
										})
										if pr.PairingMode {
											ui.DynamicOn(isPairingOpen, func(open bool) {
												pairBtnLbl := "Pair"
												if open {
													pairBtnLbl = "Close"
												}
												setPrimaryButton("ts-pair-"+peerKey, "link", pairBtnLbl, func() {
													if ss.TailscalePairTargetID.Peek() == peerKey {
														ss.TailscalePairTargetID.Set("")
														ss.TailscalePairCodeDraft.Set("")
													} else {
														ss.TailscalePairTargetID.Set(peerKey)
														ss.TailscalePairCodeDraft.Set("")
													}
												}).Label("Pair " + peerName)
											})
										} else {
											setButton("ts-add-"+peerKey, "plus", "Add", false, func() {
												var added protocol.Host
												runRPC(st, func(ctx context.Context) error {
													return st.Backend.Call(ctx, protocol.MethodHostAdd, protocol.HostAddParams{
														Name:      peerName,
														Kind:      protocol.HostKindMachine,
														Transport: protocol.HostTransportTailscale,
														Address:   addr,
														HTTPURL:   pr.HTTPURL,
														WSURL:     pr.WSURL,
													}, &added)
												}, func(err error) {
													if err != nil {
														st.PushToast(state.ToastError, "Failed to add peer", err.Error())
														return
													}
													if added.ID == "" {
														added.ID = "host-" + nonEmpty(pr.ID, peerName)
														added.Name = peerName
														added.Kind = protocol.HostKindMachine
														added.Transport = protocol.HostTransportTailscale
														added.Status = protocol.HostStatusOnline
													}
													st.UpsertHost(added)
													ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
													st.Touch(state.DomainData)
													st.PushToast(state.ToastSuccess, "Machine added", added.Name)
												})
											}).Label("Add " + peerName)
										}
									})
								ui.Show(isPairingOpen, func() {
									ui.Row().Key("ts-pair-inline-"+peerKey).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
										setField(ss.TailscalePairCodeDraft).
											Placeholder("NOVA-XXXX-XXXX").
											Key("ts-pair-code-"+peerKey).
											Label("Pairing code for "+peerName).
											Style(style.Grow(1))
										isBusy := func() bool { return ss.TailscalePairingBusyID.Get() == peerKey }
										ui.DynamicOn(isBusy, func(busy bool) {
											connLbl := "Connect"
											if busy {
												connLbl = "Connecting…"
											}
											connBtn := setPrimaryButton("ts-pair-connect-"+peerKey, "bolt", connLbl, func() {
												if ss.TailscalePairingBusyID.Peek() == peerKey {
													return
												}
												code := strings.TrimSpace(ss.TailscalePairCodeDraft.Peek())
												if code == "" {
													st.PushToast(state.ToastWarning, "Pairing code required", "Enter the one-time pairing code displayed on "+peerName+".")
													return
												}
												ss.TailscalePairingBusyID.Set(peerKey)
												var added protocol.Host
												runRPC(st, func(ctx context.Context) error {
													return st.Backend.Call(ctx, protocol.MethodHostAdd, protocol.HostAddParams{
														Name:      peerName,
														Kind:      protocol.HostKindMachine,
														Transport: protocol.HostTransportTailscale,
														Address:   nonEmpty(pr.HTTPURL, addr),
														HTTPURL:   pr.HTTPURL,
														WSURL:     pr.WSURL,
														PairCode:  code,
													}, &added)
												}, func(err error) {
													ss.TailscalePairingBusyID.Set("")
													if err != nil {
														st.PushToast(state.ToastError, "Pairing failed", err.Error())
														return
													}
													if added.ID == "" {
														added.ID = "host-" + nonEmpty(pr.ID, peerName)
														added.Name = peerName
														added.Kind = protocol.HostKindMachine
														added.Transport = protocol.HostTransportTailscale
														added.Status = protocol.HostStatusOnline
														added.HasToken = true
													}
													ss.TailscalePairTargetID.Set("")
													ss.TailscalePairCodeDraft.Set("")
													st.UpsertHost(added)
													ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
													st.Touch(state.DomainData)
													st.PushToast(state.ToastSuccess, "Machine paired", added.Name)
												})
											}).Label("Connect " + peerName)
											if busy {
												connBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
											}
										})
									})
								})
							})
					})
				})
		})

		// Paired remote machines list
		ui.Show(func() bool { return len(machines.Get()) == 0 }, func() {
			ui.Row().Key("mach-empty").Style(style.Width(style.Fill), style.Padding(theme.Space16)).Children(func() {
				theme.Small.Apply(ui.Text("No remote computers configured yet. Add a machine over SSH, direct URL, or Tailscale.")).
					Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			})
		}, func() {
			ui.For(machines.Get, func(h protocol.Host) string { return h.ID }, func(h protocol.Host) {
				hid := h.ID
				curHost := func() protocol.Host {
					st.Track(state.DomainData)
					_ = ss.devicesRev.Get()
					if cur, ok := st.HostByID(hid); ok {
						return *cur
					}
					return h
				}
				matched := func() bool {
					query := q()
					if query == "" {
						return false
					}
					host := curHost()
					return matchesQuery(query, host.Name, host.Address, host.Platform, host.Arch, string(host.Transport), "remote machine ssh tailscale")
				}

				ui.Row().Key("mach-row-"+hid).
					Style(
						style.Width(style.Fill),
						style.Padding(theme.Space12, theme.Space16),
						style.Align(style.Center),
						style.Justify(style.SpaceBetween),
						style.Gap(theme.Space12),
						style.Background(func() style.Color {
							if matched() {
								return pal.Get().Accent.Alpha(0.07)
							}
							return style.Color{}
						}),
					).
					Children(func() {
						ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
							ui.Dynamic(func() {
								host := curHost()
								ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
									stLabel, stTone := hostStatusDisplay(host.Status)
									theme.BodyStrong.Apply(ui.Text(nonEmpty(host.Name, host.ID))).Style(style.TextColor(style.Palette.Text))
									theme.TonalChip(stTone, stLabel)
									if host.Platform != "" || host.Arch != "" {
										plat := strings.Trim(host.Platform+"/"+host.Arch, "/")
										theme.NeutralChip(plat)
									}
									if host.Transport != "" {
										theme.NeutralChip(strings.ToUpper(string(host.Transport)))
									}
								})
							})
							hostDetail := func() string {
								host := curHost()
								detail := hostEndpointSummary(host)
								if res, ok := ss.HostTestResults[host.ID]; ok && res.OK && res.LatencyMs > 0 {
									detail += fmt.Sprintf(" · %dms", res.LatencyMs)
								} else if host.LatencyMs > 0 {
									detail += fmt.Sprintf(" · %dms", host.LatencyMs)
								}
								return detail
							}
							ui.Show(func() bool { return hostDetail() != "" }, func() {
								theme.Mono.Apply(ui.Text(hostDetail)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
							})
							ui.Show(func() bool { return curHost().LastError != "" }, func() {
								theme.Small.Apply(ui.Text(func() string { return curHost().LastError })).
									Style(style.TextColor(func() style.Color { return pal.Get().Danger }))
							})
						})

						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
							hname := nonEmpty(h.Name, hid)
							setButton("mach-test-"+hid, "checkmark", "Test", false, func() {
								var res protocol.HostTestResult
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodHostTest, protocol.HostTestParams{ID: hid}, &res)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Host test failed", err.Error())
										return
									}
									ss.HostTestResults[hid] = res
									if cur, ok := st.HostByID(hid); ok {
										if res.Platform != "" {
											cur.Platform = res.Platform
										}
										if res.Arch != "" {
											cur.Arch = res.Arch
										}
										if res.LatencyMs > 0 {
											cur.LatencyMs = res.LatencyMs
										}
										if res.OK {
											cur.LastError = ""
										} else if res.Error != "" {
											cur.LastError = res.Error
										}
									}
									ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
									st.Touch(state.DomainData)
									if res.OK {
										st.PushToast(state.ToastSuccess, hname+" reachable", fmt.Sprintf("%s/%s (%dms)", res.Platform, res.Arch, res.LatencyMs))
									} else {
										st.PushToast(state.ToastError, hname+" test failed", res.Error)
									}
								})
							}).Label("Test " + hname)

							ui.DynamicOn(func() bool {
								host := curHost()
								return host.Status == protocol.HostStatusOnline || host.Status == protocol.HostStatusConnecting
							}, func(online bool) {
								if online {
									setButton("mach-disc-"+hid, "xmark", "Disconnect", false, func() {
										var updated protocol.Host
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodHostDisconnect, protocol.IDParams{ID: hid}, &updated)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Disconnect failed", err.Error())
												return
											}
											if updated.ID != "" {
												st.UpsertHost(updated)
											} else if cur, ok := st.HostByID(hid); ok {
												cur.Status = protocol.HostStatusOffline
											}
											ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
											st.Touch(state.DomainData)
											st.PushToast(state.ToastInfo, "Disconnected", hname)
										})
									}).Label("Disconnect " + hname)
								} else {
									setButton("mach-conn-"+hid, "bolt", "Connect", false, func() {
										var updated protocol.Host
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: hid}, &updated)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Connect failed", err.Error())
												return
											}
											if updated.ID != "" {
												st.UpsertHost(updated)
											} else if cur, ok := st.HostByID(hid); ok {
												cur.Status = protocol.HostStatusOnline
											}
											ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
											st.Touch(state.DomainData)
											st.PushToast(state.ToastSuccess, "Connected", hname)
										})
									}).Label("Connect " + hname)
								}
							})

							ui.Dynamic(func() {
								host := curHost()
								var linkedHostCaps []protocol.Thread
								if host.Kind == protocol.HostKindSandbox || host.Sandbox != nil {
									linkedHostCaps = linkedCaptainsForHost(st, hid)
								}
								remBtn := setButton("mach-rem-"+hid, "trash", "Remove", true, func() {
									if len(linkedHostCaps) > 0 {
										return
									}
									runRPC(st, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodHostRemove, protocol.HostRemoveParams{ID: hid}, nil)
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, "Remove failed", err.Error())
											return
										}
										st.RemoveHost(hid)
										ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
										st.Touch(state.DomainData)
										st.PushToast(state.ToastInfo, "Machine removed", hname)
									})
								}).Label("Remove " + hname)
								if len(linkedHostCaps) > 0 {
									capTitle := nonEmpty(strings.TrimSpace(linkedHostCaps[0].Title), linkedHostCaps[0].ID)
									remBtn.Disabled(true).Style(ui.LiveOpacity(0.45)).Tooltip("Linked to Captain " + capTitle + " — delete the Captain to remove this sandbox")
								}
							})
						})
					})
			})
		})
	})
}

func (p *Pages) renderAddMachineForm(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

	ui.Column().Key("mach-add-form").
		Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
				theme.BodyStrong.Apply(ui.Text("Add remote computer")).Style(style.TextColor(style.Palette.Text))
				theme.Segmented(ss.AddMachineMode, "SSH", "Direct / Tailscale").Key("mach-add-mode").Label("Connection mode")
			})

			ui.Show(func() bool { return ss.AddMachineMode.Get() == 0 }, func() {
				// SSH transport form
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					setField(ss.MachineDraftName).Placeholder("Name (e.g. linux-box)").Key("mach-ssh-name").Label("Machine name").Style(style.Width(180))
					setField(ss.MachineDraftSSHTarget).Placeholder("user@host").Key("mach-ssh-target").Label("SSH target").Style(style.Grow(1))
				})
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					setField(ss.MachineDraftSSHPort).Placeholder("SSH port (22)").Key("mach-ssh-port").Label("SSH port").Style(style.Width(120))
					setField(ss.MachineDraftRemotePort).Placeholder("Remote port (47831)").Key("mach-remote-port").Label("Remote port").Style(style.Width(160))
					ui.Spacer()
					setPrimaryButton("mach-save-ssh", "plus", "Save machine", func() {
						target := strings.TrimSpace(ss.MachineDraftSSHTarget.Peek())
						name := strings.TrimSpace(ss.MachineDraftName.Peek())
						if target == "" {
							st.PushToast(state.ToastWarning, "SSH target required", "Enter user@host to connect via SSH.")
							return
						}
						if name == "" {
							name = target
						}
						sshPort, _ := strconv.Atoi(strings.TrimSpace(ss.MachineDraftSSHPort.Peek()))
						remPort, _ := strconv.Atoi(strings.TrimSpace(ss.MachineDraftRemotePort.Peek()))
						params := protocol.HostAddParams{
							Name:      name,
							Kind:      protocol.HostKindMachine,
							Transport: protocol.HostTransportSSH,
							SSH: &protocol.HostSSHConfig{
								Target:          target,
								Port:            sshPort,
								RemotePort:      remPort,
								KeepRemoteAlive: true,
							},
						}
						var added protocol.Host
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodHostAdd, params, &added)
						}, func(err error) {
							if err != nil {
								st.PushToast(state.ToastError, "Failed to add SSH machine", err.Error())
								return
							}
							if added.ID == "" {
								added = protocol.Host{
									ID:        nextLocalID("host"),
									Name:      name,
									Kind:      protocol.HostKindMachine,
									Transport: protocol.HostTransportSSH,
									Status:    protocol.HostStatusOffline,
									SSH:       params.SSH,
									Enabled:   true,
								}
							}
							st.UpsertHost(added)
							ss.MachineDraftName.Set("")
							ss.MachineDraftSSHTarget.Set("")
							ss.MachineDraftSSHPort.Set("")
							ss.MachineDraftRemotePort.Set("")
							ss.ShowAddMachine.Set(false)
							ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
							st.Touch(state.DomainData)
							st.PushToast(state.ToastSuccess, "Machine added", added.Name)
						})
					})
				})
			}, func() {
				// Direct / Tailscale transport form (supports token or pairing code)
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					setField(ss.MachineDraftName).Placeholder("Name (e.g. mac-studio)").Key("mach-dir-name").Label("Machine name").Style(style.Width(180))
					setField(ss.MachineDraftAddress).Placeholder("https://mac-studio.ts.net:47831").Key("mach-dir-addr").Label("Machine address").Style(style.Grow(1))
				})
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					setField(ss.MachineDraftToken).Password(true).Placeholder("Remote token (optional with pair code)").Key("mach-dir-tok").Label("Remote token").Style(style.Grow(1))
					setField(ss.MachineDraftPairCode).Placeholder("Pair code (NOVA-XXXX-XXXX)").Key("mach-dir-pair").Label("Pairing code").Style(style.Width(190))
					setPrimaryButton("mach-save-direct", "plus", "Save machine", func() {
						name := strings.TrimSpace(ss.MachineDraftName.Peek())
						addr := strings.TrimSpace(ss.MachineDraftAddress.Peek())
						tok := strings.TrimSpace(ss.MachineDraftToken.Peek())
						pairCode := strings.TrimSpace(ss.MachineDraftPairCode.Peek())
						if addr == "" && pairCode == "" {
							st.PushToast(state.ToastWarning, "Address or pairing code required", "Provide a remote address or pairing code.")
							return
						}
						if name == "" {
							name = nonEmpty(addr, "Remote machine")
						}
						if pairCode != "" && addr == "" {
							var redeemed protocol.HostPairRedeemResult
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodHostPairRedeem, protocol.HostPairRedeemParams{
									Code:  pairCode,
									Label: name,
								}, &redeemed)
							}, func(err error) {
								if err != nil {
									st.PushToast(state.ToastError, "Pairing failed", err.Error())
									return
								}
								host := protocol.Host{
									ID:        nonEmpty(redeemed.HostID, nextLocalID("host")),
									Name:      nonEmpty(redeemed.Name, name),
									Kind:      protocol.HostKindMachine,
									Transport: protocol.HostTransportDirect,
									Status:    protocol.HostStatusOnline,
									HTTPURL:   redeemed.HTTPURL,
									WSURL:     redeemed.WSURL,
									Platform:  redeemed.Platform,
									Arch:      redeemed.Arch,
									Version:   redeemed.Version,
									HasToken:  true,
									Enabled:   true,
								}
								st.UpsertHost(host)
								ss.MachineDraftName.Set("")
								ss.MachineDraftAddress.Set("")
								ss.MachineDraftToken.Set("")
								ss.MachineDraftPairCode.Set("")
								ss.ShowAddMachine.Set(false)
								ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
								st.Touch(state.DomainData)
								st.PushToast(state.ToastSuccess, "Machine paired", host.Name)
							})
							return
						}
						transport := protocol.HostTransportDirect
						if strings.Contains(strings.ToLower(addr), ".ts.net") || strings.HasPrefix(addr, "100.") {
							transport = protocol.HostTransportTailscale
						}
						params := protocol.HostAddParams{
							Name:      name,
							Kind:      protocol.HostKindMachine,
							Transport: transport,
							Address:   addr,
							Token:     tok,
							PairCode:  pairCode,
						}
						var added protocol.Host
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodHostAdd, params, &added)
						}, func(err error) {
							if err != nil {
								st.PushToast(state.ToastError, "Failed to add machine", err.Error())
								return
							}
							if added.ID == "" {
								added = protocol.Host{
									ID:        nextLocalID("host"),
									Name:      name,
									Kind:      protocol.HostKindMachine,
									Transport: transport,
									Address:   addr,
									Status:    protocol.HostStatusOnline,
									Enabled:   true,
								}
							}
							st.UpsertHost(added)
							ss.MachineDraftName.Set("")
							ss.MachineDraftAddress.Set("")
							ss.MachineDraftToken.Set("")
							ss.MachineDraftPairCode.Set("")
							ss.ShowAddMachine.Set(false)
							ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
							st.Touch(state.DomainData)
							st.PushToast(state.ToastSuccess, "Machine added", added.Name)
						})
					})
				})
			})
		})
}

func (p *Pages) renderSandboxProvidersCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

	providers := ui.NewMemoFunc(func() []protocol.SandboxProviderInfo {
		st.Track(state.DomainData)
		_ = ss.devicesRev.Get()
		return mergedSandboxProviders(st)
	}, func(a, b []protocol.SandboxProviderInfo) bool {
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

	setGroupTitle("Sandbox providers (BYOA/K)", nil)
	setCard("set-sb-providers-card", func() {
		ui.For(providers.Get, func(sp protocol.SandboxProviderInfo) protocol.SandboxProviderID { return sp.ID }, func(sp protocol.SandboxProviderInfo) {
			pid := sp.ID
			curProv := func() protocol.SandboxProviderInfo {
				st.Track(state.DomainData)
				_ = ss.devicesRev.Get()
				for _, item := range mergedSandboxProviders(st) {
					if item.ID == pid {
						return item
					}
				}
				return sp
			}
			dispName := sandboxProviderDisplayName(pid, sp.Name)
			expanded := func() bool { return ss.ExpandedSandboxProvider.Get() == pid }
			matched := func() bool {
				query := q()
				if query == "" {
					return false
				}
				prov := curProv()
				return matchesQuery(query, dispName, string(pid), prov.Description, "sandbox byok api key provider")
			}

			ui.Column().Key("sb-prov-wrap-" + string(pid)).
				Style(
					style.Width(style.Fill),
					style.Background(func() style.Color {
						if matched() {
							return pal.Get().Accent.Alpha(0.07)
						}
						return style.Color{}
					}),
				).
				Children(func() {
					ui.Row().Key("sb-prov-row-"+string(pid)).
						Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space16)).
						Children(func() {
							ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
								ui.Dynamic(func() {
									prov := curProv()
									ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
										theme.BodyStrong.Apply(ui.Text(dispName)).Style(style.TextColor(style.Palette.Text))
										if prov.ID == protocol.SandboxProviderBoat {
											theme.TonalChip(theme.ToneAccent, "Featured")
										}
										if prov.Credentials.Configured {
											theme.TonalChip(theme.ToneSuccess, "Configured")
										} else {
											theme.NeutralChip("Not configured")
										}
										if prov.Credentials.Source != "" && prov.Credentials.Source != "none" {
											theme.NeutralChip(prov.Credentials.Source)
										}
										if prov.Credentials.MaskedHint != "" {
											theme.Mono.Apply(ui.Text(prov.Credentials.MaskedHint)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
										}
									})
								})
								if sp.Description != "" {
									theme.Small.Apply(ui.Text(sp.Description)).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
								}
								ui.Show(func() bool { return curProv().Credentials.Error != "" }, func() {
									theme.Small.Apply(ui.Text(func() string { return curProv().Credentials.Error })).
										Style(style.TextColor(func() style.Color { return pal.Get().Danger }))
								})
							})

							ui.DynamicOn(expanded, func(isOpen bool) {
								toggleLbl := "Configure"
								if isOpen {
									toggleLbl = "Hide"
								}
								setButton("sb-prov-cfg-"+string(pid), "key", toggleLbl, false, func() {
									if ss.ExpandedSandboxProvider.Peek() == pid {
										ss.ExpandedSandboxProvider.Set("")
									} else {
										cur := curProv().Credentials.BaseURL
										d := ss.draftForSandboxProvider(pid, cur)
										if d.BaseURL.Peek() == "" && cur != "" {
											d.BaseURL.Set(cur)
										}
										ss.ExpandedSandboxProvider.Set(pid)
									}
								}).Label("Configure " + dispName)
							})
						})

					ui.Show(expanded, func() {
						draft := ss.draftForSandboxProvider(pid, curProv().Credentials.BaseURL)
						ui.Column().Key("sb-prov-form-"+string(pid)).
							Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16, theme.Space16, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
							Children(func() {
								if sp.Capabilities.RequiresAPIKey {
									keyPlaceholder := "API key (stored in 0600 secrets file)"
									if pid == protocol.SandboxProviderBoat {
										keyPlaceholder = "boat.dev API key (BOAT_API_KEY)"
									}
									setField(draft.APIKey).
										Password(true).
										Placeholder(keyPlaceholder).
										Key("sb-key-"+string(pid)).
										Label(dispName+" API key").
										Style(style.Width(style.Fill))
								}
								ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
									if pid == protocol.SandboxProviderBoat {
										setField(draft.Org).
											Placeholder("Organization (optional)").
											Key("sb-org-"+string(pid)).
											Label(dispName+" organization").
											Style(style.Width(200))
									}
									if sp.Capabilities.SupportsBaseURL {
										urlPH := "Custom base URL (optional)"
										if pid == protocol.SandboxProviderDocker {
											urlPH = "Docker socket path (auto-detected if blank)"
										}
										setField(draft.BaseURL).
											Placeholder(urlPH).
											Key("sb-url-"+string(pid)).
											Label(dispName+" base URL").
											Style(style.Grow(1))
									}
								})

								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.End), style.Gap(theme.Space6)).Children(func() {
									buildExtra := func() map[string]string {
										if org := strings.TrimSpace(draft.Org.Peek()); org != "" {
											return map[string]string{"org": org}
										}
										return nil
									}

									ui.Show(func() bool { return curProv().Credentials.Configured }, func() {
										setButton("sb-del-key-"+string(pid), "trash", "Remove Key", true, func() {
											runRPC(st, func(ctx context.Context) error {
												return st.Backend.Call(ctx, protocol.MethodSandboxDeleteCredentials, protocol.SandboxDeleteCredentialsParams{
													ProviderID: pid,
												}, nil)
											}, func(err error) {
												if err != nil {
													st.PushToast(state.ToastError, "Remove key failed", err.Error())
													return
												}
												draft.APIKey.Set("")
												draft.Org.Set("")
												draft.BaseURL.Set("")
												updateSandboxProviderCredStatus(st, pid, protocol.SandboxCredentialStatus{Configured: false, Source: "none"})
												ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
												st.Touch(state.DomainData)
												st.PushToast(state.ToastInfo, "Credentials removed", dispName)
											})
										}).Label("Remove Key " + dispName)
									})

									setButton("sb-test-key-"+string(pid), "checkmark", "Test", false, func() {
										var status protocol.SandboxCredentialStatus
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodSandboxTestCredentials, protocol.SandboxTestCredentialsParams{
												ProviderID: pid,
												APIKey:     strings.TrimSpace(draft.APIKey.Peek()),
												BaseURL:    strings.TrimSpace(draft.BaseURL.Peek()),
												Extra:      buildExtra(),
											}, &status)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, dispName+" test failed", err.Error())
												return
											}
											updateSandboxProviderCredStatus(st, pid, status)
											ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
											st.Touch(state.DomainData)
											if status.Valid != nil && !*status.Valid {
												st.PushToast(state.ToastError, dispName+" credentials invalid", nonEmpty(status.Error, "Validation failed"))
											} else {
												st.PushToast(state.ToastSuccess, dispName+" connected", nonEmpty(status.MaskedHint, "Credentials verified"))
											}
										})
									}).Label("Test " + dispName)

									setPrimaryButton("sb-save-key-"+string(pid), "checkmark", "Save Key", func() {
										var status protocol.SandboxCredentialStatus
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodSandboxSetCredentials, protocol.SandboxSetCredentialsParams{
												ProviderID: pid,
												APIKey:     strings.TrimSpace(draft.APIKey.Peek()),
												BaseURL:    strings.TrimSpace(draft.BaseURL.Peek()),
												Extra:      buildExtra(),
											}, &status)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Save key failed", err.Error())
												return
											}
											if !status.Configured {
												status.Configured = true
											}
											if status.Source == "" {
												status.Source = "file"
											}
											updateSandboxProviderCredStatus(st, pid, status)
											draft.APIKey.Set("")
											ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
											st.Touch(state.DomainData)
											st.PushToast(state.ToastSuccess, "Credentials saved", dispName)
										})
									}).Label("Save Key " + dispName)
								})
							})
					})
				})
		})
	})
}

func updateSandboxProviderCredStatus(st *state.AppState, id protocol.SandboxProviderID, status protocol.SandboxCredentialStatus) {
	if st == nil {
		return
	}
	for i := range st.SandboxProviders {
		if st.SandboxProviders[i].ID == id {
			st.SandboxProviders[i].Credentials = status
			return
		}
	}
	def := defaultSandboxProviderMeta(id)
	def.Credentials = status
	st.SandboxProviders = append(st.SandboxProviders, def)
}

func linkedCaptainsForHost(st *state.AppState, hostID string) []protocol.Thread {
	hostID = strings.TrimSpace(hostID)
	if st == nil || hostID == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var out []protocol.Thread
	collect := func(list []protocol.Thread, requireCaptainKind bool) {
		for _, th := range list {
			if th.ID == "" || th.Archived || th.HostID != hostID {
				continue
			}
			if requireCaptainKind && th.Kind != protocol.ThreadKindCaptain {
				continue
			}
			if _, ok := seen[th.ID]; ok {
				continue
			}
			seen[th.ID] = struct{}{}
			out = append(out, th)
		}
	}
	collect(st.Captains, false)
	collect(st.Threads, true)
	return out
}

func linkedCaptainsForSandbox(st *state.AppState, sb protocol.SandboxInstance) []protocol.Thread {
	return linkedCaptainsForHost(st, sb.HostID)
}

func isSandboxRunning(st *state.AppState, sb protocol.SandboxInstance) bool {
	switch strings.ToLower(strings.TrimSpace(sb.State)) {
	case "running", "starting", "connecting", "provisioning", "online":
		return true
	case "stopped", "stopping", "offline", "error", "deleted":
		return false
	}
	if sb.HostID != "" {
		if h, ok := st.HostByID(sb.HostID); ok {
			return h.Status == protocol.HostStatusOnline ||
				h.Status == protocol.HostStatusConnecting ||
				h.Status == protocol.HostStatusProvisioning
		}
	}
	return false
}

func sandboxByID(st *state.AppState, id string) (protocol.SandboxInstance, bool) {
	for _, sb := range st.Sandboxes {
		if sb.ID == id {
			return sb, true
		}
	}
	return protocol.SandboxInstance{}, false
}

func (p *Pages) renderManagedSandboxesCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

	stoppedCount := ui.NewMemo(func() int {
		st.Track(state.DomainData)
		_ = ss.devicesRev.Get()
		running := 0
		for _, sb := range st.Sandboxes {
			if isSandboxRunning(st, sb) {
				running++
			}
		}
		return len(st.Sandboxes) - running
	})

	ui.Watch(stoppedCount.Get, func(cnt, _ int) {
		if cnt == 0 && ss.ShowStoppedSandboxes.Peek() {
			ss.ShowStoppedSandboxes.Set(false)
		}
	})

	visibleSandboxes := ui.NewMemoFunc(func() []protocol.SandboxInstance {
		st.Track(state.DomainData)
		_ = ss.devicesRev.Get()
		if ss.ShowStoppedSandboxes.Get() {
			return slices.Clone(st.Sandboxes)
		}
		out := make([]protocol.SandboxInstance, 0, len(st.Sandboxes))
		for _, sb := range st.Sandboxes {
			if isSandboxRunning(st, sb) {
				out = append(out, sb)
			}
		}
		return out
	}, func(a, b []protocol.SandboxInstance) bool {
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

	setGroupTitle("Managed sandboxes", func() {
		ui.Show(func() bool { return stoppedCount.Get() > 0 }, func() {
			ui.DynamicOn(func() string {
				return fmt.Sprintf("%d:%t", stoppedCount.Get(), ss.ShowStoppedSandboxes.Get())
			}, func(_ string) {
				cnt := stoppedCount.Peek()
				toggleStoppedLbl := fmt.Sprintf("Show stopped (%d)", cnt)
				if ss.ShowStoppedSandboxes.Peek() {
					toggleStoppedLbl = fmt.Sprintf("Hide stopped (%d)", cnt)
				}
				setButton("sb-toggle-stopped", "eye", toggleStoppedLbl, false, func() {
					ss.ShowStoppedSandboxes.Set(!ss.ShowStoppedSandboxes.Peek())
				})
			})
		})
		setButton("sb-refresh", "arrow.clockwise", "Refresh", false, func() {
			fetchMachinesAndSandboxes(st, ss, true)
		})
		ui.DynamicOn(ss.ShowNewSandbox.Get, func(open bool) {
			newLbl := "New sandbox"
			newIcon := "plus"
			if open {
				newLbl = "Close"
				newIcon = "xmark"
			}
			setAction("sb-new-toggle", theme.ButtonSecondary, newIcon, newLbl, func() {
				ss.ShowNewSandbox.Set(!ss.ShowNewSandbox.Peek())
			})
		})
	})

	setCard("set-sandboxes-card", func() {
		ui.Show(ss.ShowNewSandbox.Get, func() {
			p.renderNewSandboxForm(st, pal)
		})

		ui.Show(func() bool {
			st.Track(state.DomainData)
			_ = ss.devicesRev.Get()
			return len(st.Sandboxes) == 0
		}, func() {
			ui.Row().Key("sb-empty").Style(style.Width(style.Fill), style.Padding(theme.Space16)).Children(func() {
				theme.Small.Apply(ui.Text("No managed sandboxes yet. Configure a sandbox provider above and click New sandbox.")).
					Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			})
		}, func() {
			ui.Show(func() bool { return len(visibleSandboxes.Get()) == 0 }, func() {
				ui.Row().Key("sb-no-running").Style(style.Width(style.Fill), style.Padding(theme.Space16)).Children(func() {
					theme.Small.Apply(ui.Text("No running sandboxes right now.")).
						Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
				})
			}, func() {
				ui.For(visibleSandboxes.Get, func(sb protocol.SandboxInstance) string { return sb.ID }, func(item protocol.SandboxInstance) {
					sbID := item.ID
					curSB := func() protocol.SandboxInstance {
						st.Track(state.DomainData)
						_ = ss.devicesRev.Get()
						if cur, ok := sandboxByID(st, sbID); ok {
							return cur
						}
						return item
					}
					matched := func() bool {
						query := q()
						if query == "" {
							return false
						}
						sb := curSB()
						sbName := nonEmpty(sb.Name, sb.ID)
						provLabel := state.SandboxProviderShortName(sb.ProviderID)
						linkedCaps := linkedCaptainsForSandbox(st, sb)
						linkedCapTitle := ""
						if len(linkedCaps) > 0 {
							linkedCapTitle = nonEmpty(strings.TrimSpace(linkedCaps[0].Title), linkedCaps[0].ID)
						}
						return matchesQuery(query, sbName, sb.ID, provLabel, sb.State, sb.Size, sb.Image, linkedCapTitle, "sandbox")
					}

					ui.Row().Key("sb-row-"+sbID).
						Style(
							style.Width(style.Fill),
							style.Padding(theme.Space12, theme.Space16),
							style.Align(style.Center),
							style.Justify(style.SpaceBetween),
							style.Gap(theme.Space12),
							style.Background(func() style.Color {
								if matched() {
									return pal.Get().Accent.Alpha(0.07)
								}
								return style.Color{}
							}),
						).
						Children(func() {
							ui.Dynamic(func() {
								sb := curSB()
								sbName := nonEmpty(sb.Name, sb.ID)
								provLabel := state.SandboxProviderShortName(sb.ProviderID)
								linkedCaps := linkedCaptainsForSandbox(st, sb)
								linkedCapTitle := ""
								linkedCapID := ""
								if len(linkedCaps) > 0 {
									linkedCapID = linkedCaps[0].ID
									linkedCapTitle = nonEmpty(strings.TrimSpace(linkedCaps[0].Title), linkedCaps[0].ID)
								}
								isSleepingDocker := sb.ProviderID == protocol.SandboxProviderDocker && strings.EqualFold(strings.TrimSpace(sb.State), "stopped")

								ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
									ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
										theme.BodyStrong.Apply(ui.Text(sbName)).Style(style.TextColor(style.Palette.Text))
										theme.TonalChip(theme.ToneAccent, provLabel)
										stateLabel := nonEmpty(sb.State, "unknown")
										if isSleepingDocker {
											stateLabel = "Sleeping"
										}
										stateBadge := theme.TonalChip(sandboxStateTone(sb.State), stateLabel)
										if isSleepingDocker {
											stateBadge.Tooltip("Wakes automatically on message")
										}
										if sb.Size != "" {
											theme.NeutralChip(sb.Size)
										}
										if len(linkedCaps) > 0 {
											pillText := "✦ Captain: " + linkedCapTitle
											if len(linkedCaps) > 1 {
												pillText = fmt.Sprintf("✦ Captain: %s (+%d)", linkedCapTitle, len(linkedCaps)-1)
											}
											capID := linkedCapID
											capPill := ui.ButtonBase().Key("sb-cap-pill-"+sb.ID).
												Style(style.Radius(theme.PillRadius), style.Cursor(style.CursorPointer)).
												Tooltip("Open Captain " + linkedCapTitle).
												Label(pillText)
											capPill.OnClick(func() {
												st.OpenOrFocusThread(capID)
											})
											capPill.Children(func() {
												theme.TonalChip(theme.ToneAccent, pillText)
											})
										}
									})
									metaParts := make([]string, 0, 4)
									if isSleepingDocker {
										metaParts = append(metaParts, "Sleeping · auto-wakes on use")
									}
									if sb.Image != "" {
										metaParts = append(metaParts, sb.Image)
									}
									if sb.SnapshotID != "" {
										metaParts = append(metaParts, "snap:"+sb.SnapshotID)
									}
									if sb.Platform != "" || sb.Arch != "" {
										metaParts = append(metaParts, strings.Trim(sb.Platform+"/"+sb.Arch, "/"))
									}
									if len(metaParts) > 0 {
										theme.Small.Apply(ui.Text(strings.Join(metaParts, " · "))).
											Style(style.TextColor(style.Palette.TextMuted), style.Font("monospace"), style.SingleLine(true))
									}
									if sb.LastError != "" {
										theme.Small.Apply(ui.Text(sb.LastError)).Style(style.TextColor(func() style.Color { return pal.Get().Danger }))
									}
								})
							})

							ui.Dynamic(func() {
								sb := curSB()
								sbName := nonEmpty(sb.Name, sb.ID)
								sbProv := sb.ProviderID
								sbHostID := sb.HostID
								linkedCaps := linkedCaptainsForSandbox(st, sb)
								linkedCapTitle := ""
								linkedCapID := ""
								if len(linkedCaps) > 0 {
									linkedCapID = linkedCaps[0].ID
									linkedCapTitle = nonEmpty(strings.TrimSpace(linkedCaps[0].Title), linkedCaps[0].ID)
								}
								isSleepingDocker := sb.ProviderID == protocol.SandboxProviderDocker && strings.EqualFold(strings.TrimSpace(sb.State), "stopped")
								actionParams := protocol.SandboxActionParams{
									ProviderID: sbProv,
									SandboxID:  sbID,
									HostID:     sbHostID,
								}

								ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.Wrap(true), style.NoShrink(true)).Children(func() {
									if sb.State == "stopped" || sb.State == "error" {
										startBtnLbl := "Start / Resume"
										if isSleepingDocker {
											startBtnLbl = "Wake"
										}
										setButton("sb-start-"+sbID, "play.fill", startBtnLbl, false, func() {
											var updated protocol.SandboxInstance
											runRPCWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
												return st.Backend.Call(ctx, protocol.MethodSandboxStart, actionParams, &updated)
											}, func(err error) {
												if err != nil {
													st.PushToast(state.ToastError, "Start sandbox failed", err.Error())
													return
												}
												if updated.ID == "" {
													updated = sb
													updated.State = "running"
												}
												st.UpsertSandbox(updated)
												if h, ok := st.HostByID(sbHostID); ok {
													h.Status = protocol.HostStatusOnline
												}
												ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
												st.Touch(state.DomainData)
												st.PushToast(state.ToastSuccess, "Sandbox running", sbName)
											})
										}).Label("Start " + sbName)
									} else {
										setButton("sb-stop-"+sbID, "stop.fill", "Stop", false, func() {
											runRPC(st, func(ctx context.Context) error {
												return st.Backend.Call(ctx, protocol.MethodSandboxStop, actionParams, nil)
											}, func(err error) {
												if err != nil {
													st.PushToast(state.ToastError, "Stop sandbox failed", err.Error())
													return
												}
												next := sb
												next.State = "stopped"
												st.UpsertSandbox(next)
												if h, ok := st.HostByID(sbHostID); ok {
													h.Status = protocol.HostStatusStopped
												}
												ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
												st.Touch(state.DomainData)
												st.PushToast(state.ToastInfo, "Sandbox stopped", sbName)
											})
										}).Label("Stop " + sbName)
									}

									setButton("sb-fork-"+sbID, "arrow.triangle.branch", "Fork", false, func() {
										var res protocol.SandboxCreateResult
										runRPCWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodSandboxFork, protocol.SandboxForkParams{
												ProviderID: sbProv,
												SandboxID:  sbID,
												HostID:     sbHostID,
												Name:       sbName + "-fork",
											}, &res)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Fork failed", err.Error())
												return
											}
											if res.Sandbox.ID != "" {
												st.UpsertSandbox(res.Sandbox)
											}
											if res.Host != nil && res.Host.ID != "" {
												st.UpsertHost(*res.Host)
											}
											ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
											st.Touch(state.DomainData)
											st.PushToast(state.ToastSuccess, "Sandbox forked", nonEmpty(res.Sandbox.Name, sbName+"-fork"))
										})
									}).Label("Fork " + sbName)

									setButton("sb-snap-"+sbID, "camera", "Snapshot", false, func() {
										snapName := sanitizeSnapshotName(sbName) + "-" + time.Now().Format("0102-1504")
										var snap protocol.SandboxSnapshot
										runRPCWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodSandboxSnapshotCreate, protocol.SandboxSnapshotCreateParams{
												ProviderID: sbProv,
												SandboxID:  sbID,
												HostID:     sbHostID,
												Name:       snapName,
											}, &snap)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Snapshot failed", err.Error())
												return
											}
											st.PushToast(state.ToastSuccess, "Snapshot created", nonEmpty(snap.Name, snapName))
										})
									}).Label("Snapshot " + sbName)

									if len(linkedCaps) > 0 {
										capID := linkedCapID
										setButton("sb-open-cap-"+sbID, "sparkles", "Open Captain", false, func() {
											st.OpenOrFocusThread(capID)
										}).Label("Open Captain " + linkedCapTitle)
									} else {
										setButton("sb-thread-"+sbID, "square.and.pencil", "Open Thread", false, func() {
											targetHost := nonEmpty(sbHostID, sbID)
											st.Navigate(state.Route{Kind: state.RouteNew, ID: targetHost})
										}).Label("Open Thread " + sbName)
									}

									delBtn := setButton("sb-del-"+sbID, "trash", "Delete", true, func() {
										if len(linkedCaps) > 0 {
											return
										}
										runRPC(st, func(ctx context.Context) error {
											return st.Backend.Call(ctx, protocol.MethodSandboxDelete, actionParams, nil)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, "Delete sandbox failed", err.Error())
												return
											}
											st.RemoveSandbox(sbID)
											if sbHostID != "" {
												st.RemoveHost(sbHostID)
											}
											ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
											st.Touch(state.DomainData)
											st.PushToast(state.ToastInfo, "Sandbox deleted", sbName)
										})
									}).Label("Delete " + sbName)
									if len(linkedCaps) > 0 {
										delBtn.Disabled(true).Style(ui.LiveOpacity(0.45)).Tooltip("Linked to Captain " + linkedCapTitle + " — delete the Captain to remove this sandbox")
									}
								})
							})
						})
				})
			})
		})
	})
}

func (p *Pages) renderNewSandboxForm(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	ss := &p.Settings

	configuredProviders := ui.NewMemoFunc(func() []protocol.SandboxProviderInfo {
		st.Track(state.DomainData)
		_ = ss.devicesRev.Get()
		out := make([]protocol.SandboxProviderInfo, 0, len(canonicalSandboxOrder))
		for _, sp := range mergedSandboxProviders(st) {
			if sp.Credentials.Configured {
				out = append(out, sp)
			}
		}
		return out
	}, func(a, b []protocol.SandboxProviderInfo) bool {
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

	ui.WatchFunc(configuredProviders.Get, func(provs, _ []protocol.SandboxProviderInfo) {
		if idx := ss.NewSandboxProviderIdx.Peek(); idx < 0 || idx >= len(provs) {
			ss.NewSandboxProviderIdx.Set(0)
		}
		if sidx := ss.NewSandboxSizeIdx.Peek(); sidx < 0 || sidx >= len(sandboxSizeOrder) {
			ss.NewSandboxSizeIdx.Set(1)
		}
	}, func(a, b []protocol.SandboxProviderInfo) bool {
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

	ui.Show(func() bool { return len(configuredProviders.Get()) == 0 }, func() {
		ui.Column().Key("sb-new-form").
			Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
			Children(func() {
				theme.BodyStrong.Apply(ui.Text("Create new sandbox")).Style(style.TextColor(style.Palette.Text))
				theme.Small.Apply(ui.Text("Configure a sandbox provider above first.")).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			})
	}, func() {
		ui.Column().Key("sb-new-form").
			Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
			Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
					theme.BodyStrong.Apply(ui.Text("Create new sandbox")).Style(style.TextColor(style.Palette.Text))
					ui.DynamicOn(func() string {
						provs := configuredProviders.Get()
						labels := make([]string, len(provs))
						for i, sp := range provs {
							labels[i] = state.SandboxProviderShortName(sp.ID)
						}
						return strings.Join(labels, "|")
					}, func(_ string) {
						provs := configuredProviders.Peek()
						provLabels := make([]string, len(provs))
						for i, sp := range provs {
							provLabels[i] = state.SandboxProviderShortName(sp.ID)
						}
						theme.Segmented(ss.NewSandboxProviderIdx, provLabels...).
							Key("sb-new-prov").
							Label("Sandbox provider")
					})
				})
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					setField(ss.NewSandboxName).
						Placeholder("Sandbox name (e.g. api-dev)").
						Key("sb-new-name").
						Label("Sandbox name").
						Style(style.Grow(1), style.MinWidth(180))
					theme.Segmented(ss.NewSandboxSizeIdx, "small", "default", "large", "xlarge").
						Key("sb-new-size").
						Label("Sandbox size")
				})
				ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
					setField(ss.NewSandboxImage).
						Placeholder("Snapshot or image (optional)").
						Key("sb-new-image").
						Label("Snapshot or image").
						Style(style.Width(220))
					setField(ss.NewSandboxRepoURL).
						Placeholder("Git repo URL to clone (optional)").
						Key("sb-new-repo").
						Label("Sandbox repo URL").
						Style(style.Grow(1))
				})
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
					ui.DynamicOn(ss.SandboxCreating.Get, func(creating bool) {
						btnLbl := "Create sandbox"
						if creating {
							btnLbl = "Creating…"
						}
						setPrimaryButton("sb-create-submit", "plus", btnLbl, func() {
							if ss.SandboxCreating.Peek() {
								return
							}
							provs := configuredProviders.Peek()
							if len(provs) == 0 {
								return
							}
							pIdx := ss.NewSandboxProviderIdx.Peek()
							if pIdx < 0 || pIdx >= len(provs) {
								pIdx = 0
							}
							sIdx := ss.NewSandboxSizeIdx.Peek()
							if sIdx < 0 || sIdx >= len(sandboxSizeOrder) {
								sIdx = 1
							}
							provID := provs[pIdx].ID
							sizeID := sandboxSizeOrder[sIdx]
							imgOrSnap := strings.TrimSpace(ss.NewSandboxImage.Peek())
							params := protocol.SandboxCreateParams{
								ProviderID: provID,
								Name:       strings.TrimSpace(ss.NewSandboxName.Peek()),
								Size:       sizeID,
								RepoURL:    strings.TrimSpace(ss.NewSandboxRepoURL.Peek()),
							}
							if provID == protocol.SandboxProviderBoat || provID == protocol.SandboxProviderSprites {
								params.SnapshotID = imgOrSnap
							} else {
								params.Image = imgOrSnap
							}

							ss.SandboxCreating.Set(true)
							var res protocol.SandboxCreateResult
							runRPCWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodSandboxCreate, params, &res)
							}, func(err error) {
								ss.SandboxCreating.Set(false)
								if err != nil {
									st.PushToast(state.ToastError, "Create sandbox failed", err.Error())
									return
								}
								if res.Sandbox.ID != "" {
									st.UpsertSandbox(res.Sandbox)
								}
								if res.Host != nil && res.Host.ID != "" {
									st.UpsertHost(*res.Host)
								}
								ss.NewSandboxName.Set("")
								ss.NewSandboxImage.Set("")
								ss.NewSandboxRepoURL.Set("")
								ss.ShowNewSandbox.Set(false)
								ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
								st.Touch(state.DomainData)
								st.PushToast(state.ToastSuccess, "Sandbox created", nonEmpty(res.Sandbox.Name, res.Sandbox.ID))
							})
						})
					})
				})
			})
	})
}

func hostStatusDisplay(status protocol.HostStatus) (string, theme.Tone) {
	switch status {
	case protocol.HostStatusOnline:
		return "Online", theme.ToneSuccess
	case protocol.HostStatusConnecting, protocol.HostStatusProvisioning:
		return "Connecting", theme.ToneWarning
	case protocol.HostStatusError:
		return "Error", theme.ToneDanger
	case protocol.HostStatusStopped:
		return "Stopped", theme.ToneNeutral
	default:
		return "Offline", theme.ToneNeutral
	}
}

func sandboxStateTone(stateStr string) theme.Tone {
	switch strings.ToLower(strings.TrimSpace(stateStr)) {
	case "running":
		return theme.ToneSuccess
	case "starting", "stopping":
		return theme.ToneWarning
	case "error":
		return theme.ToneDanger
	default:
		return theme.ToneNeutral
	}
}

func hostEndpointSummary(h protocol.Host) string {
	if h.SSH != nil && h.SSH.Target != "" {
		s := "ssh://" + h.SSH.Target
		if h.SSH.Port > 0 && h.SSH.Port != 22 {
			s += fmt.Sprintf(":%d", h.SSH.Port)
		}
		if h.SSH.RemotePort > 0 {
			s += fmt.Sprintf(" -> :%d", h.SSH.RemotePort)
		}
		return s
	}
	if h.HTTPURL != "" {
		return h.HTTPURL
	}
	return h.Address
}

func sanitizeSnapshotName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else if r == '_' || r == ' ' || r == '.' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "sandbox"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}
