package pages

import (
	"context"
	"fmt"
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
	APIKey  string
	Org     string
	BaseURL string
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
		d = &sandboxCredDraft{BaseURL: curBaseURL}
		ss.SandboxDrafts[id] = d
	} else if d.BaseURL == "" && curBaseURL != "" {
		d.BaseURL = curBaseURL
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

func (p *Pages) renderSettingsMachinesAndSandboxes(st *state.AppState, q string) {
	ss := &p.Settings
	if ss.HostTestResults == nil {
		ss.HostTestResults = make(map[string]protocol.HostTestResult)
	}

	// Honor quick-navigation shortcut from Home ("+ New boat.dev sandbox…").
	if tab := st.ActiveTab(); tab != nil && tab.Route.Kind == state.RouteSettings && tab.Route.Section == "devices" && tab.Route.SubPath == "new-sandbox-boat" {
		ss.ShowNewSandbox = true
		ss.NewSandboxProviderIdx = 0
		tab.Route.SubPath = ""
	}

	if !ss.HubsFetched && st.Hubs != nil {
		ss.HubsFetched = true
		st.RefreshHubs()
	}

	if !ss.DevicesFetched && !ss.DevicesLoading && len(st.Hosts) == 0 && len(st.SandboxProviders) == 0 && len(st.Sandboxes) == 0 {
		fetchMachinesAndSandboxes(st, ss, false)
	}

	// 0. Active Hub (Control Server) card
	p.renderActiveHubCard(st, q)

	// 1. Local machine / Hub server card
	p.renderLocalMachineCard(st, q)

	// 2. Remote computers (Machines) card
	p.renderRemoteMachinesCard(st, q)

	// 3. Sandbox providers (BYOA/K) card
	p.renderSandboxProvidersCard(st, q)

	// 4. Managed sandboxes card
	p.renderManagedSandboxesCard(st, q)
}

func (p *Pages) renderActiveHubCard(st *state.AppState, q string) {
	pal := theme.Current()
	ss := &p.Settings

	toggleLbl := "Connect to VPS / Remote Hub"
	toggleIcon := "plus"
	if ss.ShowConnectHub {
		toggleLbl = "Close form"
		toggleIcon = "xmark"
	}
	setGroupTitle("Active Hub (Control Server)", func() {
		setAction("hub-connect-toggle", theme.ButtonSecondary, toggleIcon, toggleLbl, func() {
			ss.ShowConnectHub = !ss.ShowConnectHub
			if !ss.ShowConnectHub {
				ss.HubStatusMessage = ""
				ss.HubStatusIsError = false
			}
		})
	})

	setCard("set-hub-card", func() {
		// Current active hub summary row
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

		matched := q != "" && matchesQuery(q, activeName, activeHub.Address, activeHub.Hostname, kindLabel, "hub vps remote control server local daemon")
		summaryRow := ui.Row().Key("hub-active-row").
			Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12))
		if matched {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			summaryRow.Background(pal.Accent.Alpha(0.07))
		}
		summaryRow.Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
					theme.BodyStrong.Apply(ui.Text(activeName)).TextColor(pal.Text)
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
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if isRemote && strings.TrimSpace(activeHub.Address) != "" {
					theme.Mono.Apply(ui.Text(activeHub.Address)).TextColor(pal.TextMuted).SingleLine()
				}
			})
		})

		// Collapsible Connect to VPS / Remote Hub form
		if ss.ShowConnectHub {
			p.renderConnectHubForm(st)
		}

		// Saved hubs list (shown whenever multiple hubs or a remote hub exist)
		showSavedList := len(st.SavedHubs) > 1
		if !showSavedList && len(st.SavedHubs) == 1 && strings.EqualFold(st.SavedHubs[0].Kind, "remote") {
			showSavedList = true
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if showSavedList {
			for _, h := range st.SavedHubs {
				hub := h
				isCurrent := hub.Active || (hub.ID != "" && hub.ID == activeHub.ID)
				isLocalHub := hub.ID == "local" || strings.EqualFold(hub.Kind, "local")
				hubName := nonEmpty(hub.Name, nonEmpty(hub.Hostname, hub.ID))
				row := ui.Row().Key("hub-saved-"+hub.ID).
					Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8))
				row.Children(func() {
					ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
							theme.BodyStrong.Apply(ui.Text(hubName)).TextColor(pal.Text)
							if isLocalHub {
								theme.NeutralChip("Local")
							} else {
								theme.TonalChip(theme.ToneAccent, "VPS")
							}
							if isCurrent {
								theme.TonalChip(theme.ToneSuccess, "Active")
							}
							if hub.Platform != "" || hub.Arch != "" {
								plat := strings.Trim(hub.Platform+"/"+hub.Arch, "/")
								theme.NeutralChip(plat)
							}
						})
						if !isLocalHub && strings.TrimSpace(hub.Address) != "" {
							theme.Mono.Apply(ui.Text(hub.Address)).TextColor(pal.TextMuted).SingleLine()
						}
					})
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
						hid := hub.ID
						hname := hubName
						switchBtn := setButton("hub-switch-"+hid, "arrow.left.arrow.right", "Switch", false, func() {
							if isCurrent || st.HubSwitching || ss.HubActionBusy || st.Hubs == nil {
								return
							}
							st.HubSwitching = true
							ss.HubActionBusy = true
							ss.HubStatusMessage = ""
							ss.HubStatusIsError = false
							runHubOp(st, func(ctx context.Context) error {
								return st.Hubs.SwitchHub(ctx, hid)
							}, func(err error) {
								st.HubSwitching = false
								ss.HubActionBusy = false
								if err != nil {
									ss.HubStatusMessage = err.Error()
									ss.HubStatusIsError = true
									st.PushToast(state.ToastError, "Hub switch failed", err.Error())
									return
								}
								ss.DevicesFetched = false
								st.RefreshHubs()
								st.PushToast(state.ToastSuccess, "Switched hub", hname)
							})
						}).Label("Switch to " + hname)
						if isCurrent || st.HubSwitching || ss.HubActionBusy || st.Hubs == nil {
							// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
							switchBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
						}

						if !isLocalHub {
							remBtn := setButton("hub-rem-"+hid, "trash", "Remove", true, func() {
								if ss.HubActionBusy || st.HubSwitching || st.Hubs == nil {
									return
								}
								ss.HubActionBusy = true
								runHubOp(st, func(ctx context.Context) error {
									return st.Hubs.RemoveHub(ctx, hid)
								}, func(err error) {
									ss.HubActionBusy = false
									if err != nil {
										st.PushToast(state.ToastError, "Remove hub failed", err.Error())
										return
									}
									st.RefreshHubs()
									st.PushToast(state.ToastInfo, "Hub removed", hname)
								})
							}).Label("Remove hub " + hname)
							if ss.HubActionBusy || st.HubSwitching || st.Hubs == nil {
								// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
								remBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
							}
						}
					})
				})
			}
		}
	})
}

func (p *Pages) renderConnectHubForm(st *state.AppState) {
	c := ui.Current()
	pal := theme.Current()
	ss := &p.Settings

	buildParams := func(activate bool) state.HubConnectParams {
		params := state.HubConnectParams{
			Name:     strings.TrimSpace(ss.HubDraftName),
			Address:  strings.TrimSpace(ss.HubDraftAddress),
			Activate: activate,
		}
		if ss.ConnectHubMode == 0 {
			params.PairingCode = strings.TrimSpace(ss.HubDraftPairingCode)
		} else {
			params.Token = strings.TrimSpace(ss.HubDraftToken)
			params.TokenHeader = strings.TrimSpace(ss.HubDraftTokenHeader)
		}
		return params
	}

	// TODO(mygo 1.0): .Background(pal.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("hub-connect-form").Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(pal.Hover), style.Gap(theme.Space8)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
			theme.BodyStrong.Apply(ui.Text("Connect to VPS / Remote Hub")).TextColor(pal.Text)
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			theme.Segmented(c.Key("hub-connect-mode"), &ss.ConnectHubMode, "Pair with code", "URL + Token").Label("Hub auth mode")
		})

		ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
			setField(&ss.HubDraftAddress).Style(style.Grow(1)).Placeholder("https://vps.tailnet:3773").Label("Hub URL")
			// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
			setField(&ss.HubDraftName).Style(style.Width(170)).Placeholder("my-vps (optional)").Label("Hub display name")
		})

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ss.ConnectHubMode == 0 {
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.HubDraftPairingCode).Style(style.Grow(1)).Placeholder("NOVA-XXXX-XXXX").Label("Hub pairing code")
			})
		} else {
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.HubDraftToken).Style(style.Grow(1)).Password(true).Placeholder("Bearer token").Label("Hub bearer token")
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.HubDraftTokenHeader).Style(style.Width(190)).Placeholder("Token header (optional)").Label("Hub token header")
			})
		}

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
			ui.Box().Style(style.Grow(1)).Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if ss.HubStatusMessage != "" {
					msgColor := pal.Success
					if ss.HubStatusIsError {
						msgColor = pal.Danger
					}
					theme.Small.Apply(ui.Text(ss.HubStatusMessage)).TextColor(msgColor)
				}
			})

			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
				testBtn := setButton("hub-test-btn", "checkmark", "Test", false, func() {
					if ss.HubActionBusy || st.HubSwitching {
						return
					}
					if st.Hubs == nil {
						ss.HubStatusMessage = "Hub controller unavailable."
						ss.HubStatusIsError = true
						return
					}
					params := buildParams(false)
					if params.Address == "" {
						ss.HubStatusMessage = "Enter a hub URL first."
						ss.HubStatusIsError = true
						return
					}
					ss.HubActionBusy = true
					ss.HubStatusMessage = "Testing hub connection…"
					ss.HubStatusIsError = false
					var tested state.HubProfileView
					runHubOp(st, func(ctx context.Context) error {
						var err error
						tested, err = st.Hubs.TestHub(ctx, params)
						return err
					}, func(err error) {
						ss.HubActionBusy = false
						if err != nil {
							ss.HubStatusMessage = err.Error()
							ss.HubStatusIsError = true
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
						ss.HubStatusMessage = "Reachable: " + info
						ss.HubStatusIsError = false
						st.PushToast(state.ToastSuccess, "Hub reachable", info)
					})
				}).Label("Test hub")
				if ss.HubActionBusy || st.HubSwitching {
					// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
					testBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
				}

				connectLbl := "Connect & Switch"
				if st.HubSwitching {
					connectLbl = "Connecting…"
				}
				connBtn := setPrimaryButton("hub-connect-btn", "bolt", connectLbl, func() {
					if ss.HubActionBusy || st.HubSwitching {
						return
					}
					if st.Hubs == nil {
						ss.HubStatusMessage = "Hub controller unavailable."
						ss.HubStatusIsError = true
						return
					}
					params := buildParams(true)
					if params.Address == "" {
						ss.HubStatusMessage = "Enter a hub URL to connect."
						ss.HubStatusIsError = true
						return
					}
					if ss.ConnectHubMode == 0 && params.PairingCode == "" {
						ss.HubStatusMessage = "Enter a one-time pairing code (or switch to URL + Token)."
						ss.HubStatusIsError = true
						return
					}
					st.HubSwitching = true
					ss.HubActionBusy = true
					ss.HubStatusMessage = ""
					ss.HubStatusIsError = false
					var added state.HubProfileView
					runHubOp(st, func(ctx context.Context) error {
						var err error
						added, err = st.Hubs.AddAndConnectHub(ctx, params)
						return err
					}, func(err error) {
						st.HubSwitching = false
						ss.HubActionBusy = false
						if err != nil {
							ss.HubStatusMessage = err.Error()
							ss.HubStatusIsError = true
							st.PushToast(state.ToastError, "Hub connection failed", err.Error())
							return
						}
						if added.ID != "" {
							added.Active = true
							st.ActiveHub = added
						}
						ss.HubDraftAddress = ""
						ss.HubDraftPairingCode = ""
						ss.HubDraftToken = ""
						ss.HubDraftTokenHeader = ""
						ss.HubDraftName = ""
						ss.HubStatusMessage = ""
						ss.HubStatusIsError = false
						ss.ShowConnectHub = false
						ss.DevicesFetched = false
						st.RefreshHubs()
						st.PushToast(state.ToastSuccess, "Connected to VPS hub", nonEmpty(added.Name, nonEmpty(added.Hostname, params.Address)))
					})
				}).Label("Connect & Switch")
				if ss.HubActionBusy || st.HubSwitching {
					// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
					connBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
				}
			})
		})
	})
}

func (p *Pages) renderLocalMachineCard(st *state.AppState, q string) {
	c := ui.Current()
	pal := theme.Current()
	isRemoteHub := st.IsRemoteHub()

	sectionTitle := "Local machine"
	if isRemoteHub {
		hostName := nonEmpty(st.ActiveHub.Hostname, st.ActiveHubLabel())
		if h, ok := st.HostByID("local"); ok && strings.TrimSpace(h.Hostname) != "" {
			hostName = strings.TrimSpace(h.Hostname)
		}
		sectionTitle = fmt.Sprintf("Hub server (%s)", hostName)
	}

	setGroupTitle(sectionTitle, nil)
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if isRemoteHub {
		theme.Small.Apply(ui.Text("Threads created on this host run directly on your connected VPS hub.")).
			TextColor(pal.TextSecondary).
			Padding(0, 0, theme.Space4, 0)
	}
	setCard("set-dev-card", func() {
		awakeTitle := "Keep awake while running"
		awakeSub := "Prevent macOS idle sleep while local agent runs are active."
		clonePlaceholder := "~/Projects"
		wtTitle := "Local storage path for thread git worktrees."
		wtPlaceholder := "~/.glitched-nova/worktrees"
		savedToast := "Local machine settings updated"
		if isRemoteHub {
			awakeTitle = "Hub keep-awake"
			awakeSub = "Prevent the connected hub server from idling while agent runs are active."
			clonePlaceholder = "/srv/repos"
			wtTitle = "Storage path on the hub server for thread git worktrees."
			wtPlaceholder = "/var/lib/nova/worktrees"
			savedToast = "Hub server settings updated"
		}
		settingRowItem("dev-awake", awakeTitle, awakeSub, "keep awake sleep caffeinate hub", q, func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep st.Preferences.KeepAwake in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&st.Preferences.KeepAwake).Key("set-dev-awake").Changed() {
				persistPrefs(st)
			}
		})
		dockerSleepPresets := []int{0, 5, 15, 30, 60}
		effSleepMins := st.Preferences.EffectiveDockerAutoSleepMinutes()
		dockerSleepIdx := 2 // 15 min default
		for i, preset := range dockerSleepPresets {
			if preset == effSleepMins {
				dockerSleepIdx = i
				break
			}
		}
		settingRowItem(

			"dev-docker-auto-sleep",
			"Docker auto-sleep",
			"Sleep idle Docker sandboxes (including Captains) when no runs or terminals are active. They wake automatically when messaged.",
			"docker auto sleep idle sandbox container captain wake",
			q,
			func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				if theme.Segmented(c.Key("set-docker-auto-sleep"), &dockerSleepIdx, "Off", "5 min", "15 min", "30 min", "60 min").Label("Docker auto-sleep").Changed() {
					if dockerSleepIdx >= 0 && dockerSleepIdx < len(dockerSleepPresets) {
						mins := dockerSleepPresets[dockerSleepIdx]
						st.Preferences.DockerAutoSleepMinutes = &mins
						persistPrefs(st)
					}
				}
			},
		)
		settingRowItem("dev-clone", "Clone folder", "Default folder for cloned repositories.", "clone folder directory", q, func() {
			// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
			setField(&st.Preferences.CloneFolder).Style(style.Width(240)).Placeholder(clonePlaceholder)
		})
		settingRowItem("dev-wt", "Worktree folder", wtTitle, "worktree folder directory", q, func() {
			// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
			setField(&st.Preferences.WorktreeFolder).Style(style.Width(220)).Placeholder(wtPlaceholder)
			setAction("set-dev-save", theme.ButtonSecondary, "checkmark", "Save", func() {
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Saved", savedToast)
			})
		})
	})
}

func (p *Pages) renderRemoteMachinesCard(st *state.AppState, q string) {
	pal := theme.Current()
	ss := &p.Settings

	var machines []protocol.Host
	for _, h := range st.Hosts {
		if h.IsLocal || h.Kind == protocol.HostKindLocal {
			continue
		}
		if h.Kind == protocol.HostKindMachine || h.Kind == "" {
			machines = append(machines, h)
		}
	}

	runTailscaleDiscovery := func() {
		if ss.TailscaleScanning {
			return
		}
		pairingOnly := !ss.TailscaleShowAll
		ss.TailscaleScanning = true
		var res protocol.HostDiscoverTailscaleResult
		runRPC(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodHostDiscoverTailscale, protocol.HostDiscoverTailscaleParams{
				ProbeNova:   true,
				PairingOnly: pairingOnly,
			}, &res)
		}, func(err error) {
			ss.TailscaleScanning = false
			ss.TailscaleScanned = true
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
		if st.IsRemoteHub() && st.Hubs != nil {
			peerLbl := "Pair this MacBook as a peer"
			if ss.PeerJoinBusy {
				peerLbl = "Pairing MacBook…"
			}
			peerBtn := setButton("mach-join-peer", "laptopcomputer", peerLbl, false, func() {
				if ss.PeerJoinBusy || st.Hubs == nil {
					return
				}
				ss.PeerJoinBusy = true
				var peerHost protocol.Host
				runHubOp(st, func(ctx context.Context) error {
					var err error
					peerHost, err = st.Hubs.JoinCurrentHubAsPeer(ctx, "")
					return err
				}, func(err error) {
					ss.PeerJoinBusy = false
					if err != nil {
						st.PushToast(state.ToastError, "MacBook peer pairing failed", err.Error())
						return
					}
					if peerHost.ID != "" {
						st.UpsertHost(peerHost)
					}
					st.PushToast(state.ToastSuccess, "MacBook paired as peer", nonEmpty(peerHost.Name, "This MacBook is now registered with your VPS hub."))
				})
			}).Label("Pair this MacBook as a peer")
			if ss.PeerJoinBusy {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				peerBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
			}
		}
		discoverLbl := "Discover Tailscale"
		if ss.TailscaleScanning {
			discoverLbl = "Scanning…"
		}
		setButton("mach-discover-ts", "globe", discoverLbl, false, func() {
			runTailscaleDiscovery()
		})
		addLbl := "Add machine"
		addIcon := "plus"
		if ss.ShowAddMachine {
			addLbl = "Close form"
			addIcon = "xmark"
		}
		setAction("mach-add-toggle", theme.ButtonSecondary, addIcon, addLbl, func() {
			ss.ShowAddMachine = !ss.ShowAddMachine
		})
	})

	setCard("set-machines-card", func() {
		// Inline Add Machine drawer/form
		if ss.ShowAddMachine {
			p.renderAddMachineForm(st)
		}

		// Discovered Tailscale peers section
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ss.TailscaleScanned {
			// TODO(mygo 1.0): .Background(pal.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Key("mach-ts-results").Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(pal.Hover), style.Gap(theme.Space8)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
					title := "Tailscale peers"
					if ss.TailscaleSelfDNS != "" {
						title += " · " + ss.TailscaleSelfDNS
					}
					theme.BodyStrong.Apply(ui.Text(title)).TextColor(pal.Text)
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
						toggleLbl := "Show all peers"
						if ss.TailscaleShowAll {
							toggleLbl = "Pairing mode only"
						}
						setButton("mach-ts-filter-toggle", "line.3.horizontal.decrease.circle", toggleLbl, false, func() {
							ss.TailscaleShowAll = !ss.TailscaleShowAll
							ss.TailscalePairTargetID = ""
							ss.TailscalePairCodeDraft = ""
							runTailscaleDiscovery()
						})
						setButton("mach-ts-dismiss", "xmark", "Hide", false, func() {
							ss.TailscaleScanned = false
							ss.TailscalePairTargetID = ""
							ss.TailscalePairCodeDraft = ""
						})
					})
				})
				if ss.TailscaleWarning != "" {
					theme.Small.Apply(ui.Text(ss.TailscaleWarning)).TextColor(pal.Warning)
				}
				if len(ss.TailscalePeers) == 0 {
					emptyMsg := "No online Tailscale peers detected."
					if !ss.TailscaleShowAll {
						if ss.TailscaleTotalOnline > 0 && ss.TailscaleNovaCount > 0 {
							emptyMsg = fmt.Sprintf("No Tailscale machines in pairing mode (checked %d online peer(s), %d running novad). Run novad pair on the remote machine to enable pairing mode.", ss.TailscaleTotalOnline, ss.TailscaleNovaCount)
						} else {
							emptyMsg = fmt.Sprintf("No Tailscale machines in pairing mode (checked %d online peer(s)). Run novad pair on the remote machine to enable pairing mode.", ss.TailscaleTotalOnline)
						}
					}
					theme.Small.Apply(ui.Text(emptyMsg)).TextColor(pal.TextSecondary)
				}
				for _, peer := range ss.TailscalePeers {
					pr := peer
					addr := pr.HTTPURL
					if addr == "" && pr.DNSName != "" {
						addr = pr.DNSName
					} else if addr == "" && len(pr.TailscaleIPs) > 0 {
						addr = pr.TailscaleIPs[0]
					}
					peerKey := nonEmpty(pr.ID, nonEmpty(pr.HostName, pr.DNSName))
					peerName := nonEmpty(pr.HostName, pr.DNSName)
					isPairingOpen := pr.PairingMode && ss.TailscalePairTargetID == peerKey
					// TODO(mygo 1.0): .Background(pal.Card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .Border(pal.Hairline) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Column().Key("ts-peer-"+peerKey).
						Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Radius(theme.ControlRadius), style.Background(pal.Card), style.BorderWidth(theme.HairlineWidth), style.BorderColor(pal.Hairline), style.Gap(theme.Space8)).
						Children(func() {
							ui.Row().
								Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).
								Children(func() {
									ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
										ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
											dotColor := pal.TextFaint
											if pr.Online {
												dotColor = pal.Success
											}
											theme.Dot(dotColor)
											theme.BodyStrong.Apply(ui.Text(peerName)).TextColor(pal.Text)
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
											theme.Mono.Apply(ui.Text(addr)).TextColor(pal.TextMuted).SingleLine()
										}
									})
									if pr.PairingMode {
										pairBtnLbl := "Pair"
										if isPairingOpen {
											pairBtnLbl = "Close"
										}
										setPrimaryButton("ts-pair-"+peerKey, "link", pairBtnLbl, func() {
											if ss.TailscalePairTargetID == peerKey {
												ss.TailscalePairTargetID = ""
												ss.TailscalePairCodeDraft = ""
											} else {
												ss.TailscalePairTargetID = peerKey
												ss.TailscalePairCodeDraft = ""
											}
										}).Label("Pair " + peerName)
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
												st.PushToast(state.ToastSuccess, "Machine added", added.Name)
											})
										}).Label("Add " + peerName)
									}
								})
							if isPairingOpen {
								ui.Row().Key("ts-pair-inline-"+peerKey).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
									// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
									setField(&ss.TailscalePairCodeDraft).
										Style(style.Grow(1)).
										Placeholder("NOVA-XXXX-XXXX").
										Label("Pairing code for " + peerName)
									connLbl := "Connect"
									busy := ss.TailscalePairingBusyID == peerKey
									if busy {
										connLbl = "Connecting…"
									}
									connBtn := setPrimaryButton("ts-pair-connect-"+peerKey, "bolt", connLbl, func() {
										if ss.TailscalePairingBusyID == peerKey {
											return
										}
										code := strings.TrimSpace(ss.TailscalePairCodeDraft)
										if code == "" {
											st.PushToast(state.ToastWarning, "Pairing code required", "Enter the one-time pairing code displayed on "+peerName+".")
											return
										}
										ss.TailscalePairingBusyID = peerKey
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
											ss.TailscalePairingBusyID = ""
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
											ss.TailscalePairTargetID = ""
											ss.TailscalePairCodeDraft = ""
											st.UpsertHost(added)
											st.PushToast(state.ToastSuccess, "Machine paired", added.Name)
										})
									}).Label("Connect " + peerName)
									if busy {
										// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
										connBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
									}
								})
							}
						})
				}
			})
		}

		// Paired remote machines list
		if len(machines) == 0 {
			ui.Row().Key("mach-empty").Style(style.Width(style.Fill), style.Padding(theme.Space16)).Children(func() {
				theme.Small.Apply(ui.Text("No remote computers configured yet. Add a machine over SSH, direct URL, or Tailscale.")).TextColor(pal.TextSecondary)
			})
			return
		}

		for _, h := range machines {
			host := h
			matched := q != "" && matchesQuery(q, host.Name, host.Address, host.Platform, host.Arch, string(host.Transport), "remote machine ssh tailscale")
			row := ui.Row().Key("mach-row-"+host.ID).
				Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12))
			if matched {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				row.Background(pal.Accent.Alpha(0.07))
			}
			row.Children(func() {
				ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
						stLabel, stTone := hostStatusDisplay(host.Status)
						theme.BodyStrong.Apply(ui.Text(nonEmpty(host.Name, host.ID))).TextColor(pal.Text)
						theme.TonalChip(stTone, stLabel)
						if host.Platform != "" || host.Arch != "" {
							plat := strings.Trim(host.Platform+"/"+host.Arch, "/")
							theme.NeutralChip(plat)
						}
						if host.Transport != "" {
							theme.NeutralChip(strings.ToUpper(string(host.Transport)))
						}
					})
					detail := hostEndpointSummary(host)
					if res, ok := ss.HostTestResults[host.ID]; ok && res.OK && res.LatencyMs > 0 {
						detail += fmt.Sprintf(" · %dms", res.LatencyMs)
					} else if host.LatencyMs > 0 {
						detail += fmt.Sprintf(" · %dms", host.LatencyMs)
					}
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if detail != "" {
						theme.Mono.Apply(ui.Text(detail)).TextColor(pal.TextMuted).SingleLine()
					}
					if host.LastError != "" {
						theme.Small.Apply(ui.Text(host.LastError)).TextColor(pal.Danger)
					}
				})

				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
					hid := host.ID
					hname := nonEmpty(host.Name, host.ID)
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
							if res.OK {
								st.PushToast(state.ToastSuccess, hname+" reachable", fmt.Sprintf("%s/%s (%dms)", res.Platform, res.Arch, res.LatencyMs))
							} else {
								st.PushToast(state.ToastError, hname+" test failed", res.Error)
							}
						})
					}).Label("Test " + hname)

					if host.Status == protocol.HostStatusOnline || host.Status == protocol.HostStatusConnecting {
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
								st.PushToast(state.ToastSuccess, "Connected", hname)
							})
						}).Label("Connect " + hname)
					}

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
							st.PushToast(state.ToastInfo, "Machine removed", hname)
						})
					}).Label("Remove " + hname)
					if len(linkedHostCaps) > 0 {
						capTitle := nonEmpty(strings.TrimSpace(linkedHostCaps[0].Title), linkedHostCaps[0].ID)
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						remBtn.Disabled(true).Style(ui.LiveOpacity(0.45)).Tooltip("Linked to Captain " + capTitle + " — delete the Captain to remove this sandbox")
					}
				})
			})
		}
	})
}

func (p *Pages) renderAddMachineForm(st *state.AppState) {
	c := ui.Current()
	pal := theme.Current()
	ss := &p.Settings

	// TODO(mygo 1.0): .Background(pal.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("mach-add-form").Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(pal.Hover), style.Gap(theme.Space8)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
			theme.BodyStrong.Apply(ui.Text("Add remote computer")).TextColor(pal.Text)
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			theme.Segmented(c.Key("mach-add-mode"), &ss.AddMachineMode, "SSH", "Direct / Tailscale").Label("Connection mode")
		})

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ss.AddMachineMode == 0 {
			// SSH transport form
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.MachineDraftName).Style(style.Width(180)).Placeholder("Name (e.g. linux-box)").Label("Machine name")
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.MachineDraftSSHTarget).Style(style.Grow(1)).Placeholder("user@host").Label("SSH target")
			})
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.MachineDraftSSHPort).Style(style.Width(120)).Placeholder("SSH port (22)").Label("SSH port")
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.MachineDraftRemotePort).Style(style.Width(160)).Placeholder("Remote port (47831)").Label("Remote port")
				ui.Spacer()
				setPrimaryButton("mach-save-ssh", "plus", "Save machine", func() {
					target := strings.TrimSpace(ss.MachineDraftSSHTarget)
					name := strings.TrimSpace(ss.MachineDraftName)
					if target == "" {
						st.PushToast(state.ToastWarning, "SSH target required", "Enter user@host to connect via SSH.")
						return
					}
					if name == "" {
						name = target
					}
					sshPort, _ := strconv.Atoi(strings.TrimSpace(ss.MachineDraftSSHPort))
					remPort, _ := strconv.Atoi(strings.TrimSpace(ss.MachineDraftRemotePort))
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
						ss.MachineDraftName = ""
						ss.MachineDraftSSHTarget = ""
						ss.MachineDraftSSHPort = ""
						ss.MachineDraftRemotePort = ""
						ss.ShowAddMachine = false
						st.PushToast(state.ToastSuccess, "Machine added", added.Name)
					})
				})
			})
		} else {
			// Direct / Tailscale transport form (supports token or pairing code)
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.MachineDraftName).Style(style.Width(180)).Placeholder("Name (e.g. mac-studio)").Label("Machine name")
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.MachineDraftAddress).Style(style.Grow(1)).Placeholder("https://mac-studio.ts.net:47831").Label("Machine address")
			})
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.MachineDraftToken).Style(style.Grow(1)).Password(true).Placeholder("Remote token (optional with pair code)").Label("Remote token")
				// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
				setField(&ss.MachineDraftPairCode).Style(style.Width(190)).Placeholder("Pair code (NOVA-XXXX-XXXX)").Label("Pairing code")
				setPrimaryButton("mach-save-direct", "plus", "Save machine", func() {
					name := strings.TrimSpace(ss.MachineDraftName)
					addr := strings.TrimSpace(ss.MachineDraftAddress)
					tok := strings.TrimSpace(ss.MachineDraftToken)
					pairCode := strings.TrimSpace(ss.MachineDraftPairCode)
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
							ss.MachineDraftName = ""
							ss.MachineDraftAddress = ""
							ss.MachineDraftToken = ""
							ss.MachineDraftPairCode = ""
							ss.ShowAddMachine = false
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
						ss.MachineDraftName = ""
						ss.MachineDraftAddress = ""
						ss.MachineDraftToken = ""
						ss.MachineDraftPairCode = ""
						ss.ShowAddMachine = false
						st.PushToast(state.ToastSuccess, "Machine added", added.Name)
					})
				})
			})
		}
	})
}

func (p *Pages) renderSandboxProvidersCard(st *state.AppState, q string) {
	pal := theme.Current()
	ss := &p.Settings

	providers := mergedSandboxProviders(st)

	setGroupTitle("Sandbox providers (BYOA/K)", nil)
	setCard("set-sb-providers-card", func() {
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, sp := range providers {
			prov := sp
			dispName := sandboxProviderDisplayName(prov.ID, prov.Name)
			expanded := ss.ExpandedSandboxProvider == prov.ID
			matched := q != "" && matchesQuery(q, dispName, string(prov.ID), prov.Description, "sandbox byok api key provider")

			rowWrap := ui.Column().Key("sb-prov-wrap-" + string(prov.ID)).Style(style.Width(style.Fill))
			if matched {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				rowWrap.Background(pal.Accent.Alpha(0.07))
			}
			rowWrap.Children(func() {
				ui.Row().Key("sb-prov-row-"+string(prov.ID)).
					Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space16)).
					Children(func() {
						ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
								theme.BodyStrong.Apply(ui.Text(dispName)).TextColor(pal.Text)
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
									theme.Mono.Apply(ui.Text(prov.Credentials.MaskedHint)).TextColor(pal.TextMuted).SingleLine()
								}
							})
							if prov.Description != "" {
								theme.Small.Apply(ui.Text(prov.Description)).TextColor(pal.TextSecondary)
							}
							if prov.Credentials.Error != "" {
								theme.Small.Apply(ui.Text(prov.Credentials.Error)).TextColor(pal.Danger)
							}
						})

						toggleLbl := "Configure"
						if expanded {
							toggleLbl = "Hide"
						}
						setButton("sb-prov-cfg-"+string(prov.ID), "key", toggleLbl, false, func() {
							if ss.ExpandedSandboxProvider == prov.ID {
								ss.ExpandedSandboxProvider = ""
							} else {
								ss.ExpandedSandboxProvider = prov.ID
							}
						}).Label("Configure " + dispName)
					})

				if expanded {
					draft := ss.draftForSandboxProvider(prov.ID, prov.Credentials.BaseURL)
					// TODO(mygo 1.0): .Background(pal.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Column().Key("sb-prov-form-"+string(prov.ID)).
						Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16, theme.Space16, theme.Space16), style.Background(pal.Hover), style.Gap(theme.Space8)).
						Children(func() {
							if prov.Capabilities.RequiresAPIKey {
								keyPlaceholder := "API key (stored in 0600 secrets file)"
								if prov.ID == protocol.SandboxProviderBoat {
									keyPlaceholder = "boat.dev API key (BOAT_API_KEY)"
								}
								// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
								setField(&draft.APIKey).
									Style(style.Width(style.Fill)).
									Password(true).
									Placeholder(keyPlaceholder).
									Label(dispName + " API key")
							}
							ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
								if prov.ID == protocol.SandboxProviderBoat {
									// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
									setField(&draft.Org).
										Style(style.Width(200)).
										Placeholder("Organization (optional)").
										Label(dispName + " organization")
								}
								if prov.Capabilities.SupportsBaseURL {
									urlPH := "Custom base URL (optional)"
									if prov.ID == protocol.SandboxProviderDocker {
										urlPH = "Docker socket path (auto-detected if blank)"
									}
									// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
									setField(&draft.BaseURL).
										Style(style.Grow(1)).
										Placeholder(urlPH).
										Label(dispName + " base URL")
								}
							})

							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.End), style.Gap(theme.Space6)).Children(func() {
								pid := prov.ID
								buildExtra := func() map[string]string {
									if strings.TrimSpace(draft.Org) != "" {
										return map[string]string{"org": strings.TrimSpace(draft.Org)}
									}
									return nil
								}

								if prov.Credentials.Configured {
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
											draft.APIKey = ""
											draft.Org = ""
											draft.BaseURL = ""
											updateSandboxProviderCredStatus(st, pid, protocol.SandboxCredentialStatus{Configured: false, Source: "none"})
											st.PushToast(state.ToastInfo, "Credentials removed", dispName)
										})
									}).Label("Remove Key " + dispName)
								}

								setButton("sb-test-key-"+string(pid), "checkmark", "Test", false, func() {
									var status protocol.SandboxCredentialStatus
									runRPC(st, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodSandboxTestCredentials, protocol.SandboxTestCredentialsParams{
											ProviderID: pid,
											APIKey:     strings.TrimSpace(draft.APIKey),
											BaseURL:    strings.TrimSpace(draft.BaseURL),
											Extra:      buildExtra(),
										}, &status)
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, dispName+" test failed", err.Error())
											return
										}
										updateSandboxProviderCredStatus(st, pid, status)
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
											APIKey:     strings.TrimSpace(draft.APIKey),
											BaseURL:    strings.TrimSpace(draft.BaseURL),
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
										draft.APIKey = ""
										st.PushToast(state.ToastSuccess, "Credentials saved", dispName)
									})
								}).Label("Save Key " + dispName)
							})
						})
				}
			})
		}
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

func (p *Pages) renderManagedSandboxesCard(st *state.AppState, q string) {
	pal := theme.Current()
	ss := &p.Settings

	runningSandboxes := make([]protocol.SandboxInstance, 0, len(st.Sandboxes))
	for _, sb := range st.Sandboxes {
		if isSandboxRunning(st, sb) {
			runningSandboxes = append(runningSandboxes, sb)
		}
	}
	stoppedCount := len(st.Sandboxes) - len(runningSandboxes)
	if stoppedCount == 0 {
		ss.ShowStoppedSandboxes = false
	}

	visibleSandboxes := runningSandboxes
	if ss.ShowStoppedSandboxes {
		visibleSandboxes = st.Sandboxes
	}

	setGroupTitle("Managed sandboxes", func() {
		if stoppedCount > 0 {
			toggleStoppedLbl := fmt.Sprintf("Show stopped (%d)", stoppedCount)
			if ss.ShowStoppedSandboxes {
				toggleStoppedLbl = fmt.Sprintf("Hide stopped (%d)", stoppedCount)
			}
			setButton("sb-toggle-stopped", "eye", toggleStoppedLbl, false, func() {
				ss.ShowStoppedSandboxes = !ss.ShowStoppedSandboxes
			})
		}
		setButton("sb-refresh", "arrow.clockwise", "Refresh", false, func() {
			fetchMachinesAndSandboxes(st, ss, true)
		})
		newLbl := "New sandbox"
		newIcon := "plus"
		if ss.ShowNewSandbox {
			newLbl = "Close"
			newIcon = "xmark"
		}
		setAction("sb-new-toggle", theme.ButtonSecondary, newIcon, newLbl, func() {
			ss.ShowNewSandbox = !ss.ShowNewSandbox
		})
	})

	setCard("set-sandboxes-card", func() {
		if ss.ShowNewSandbox {
			p.renderNewSandboxForm(st)
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(st.Sandboxes) == 0 {
			ui.Row().Key("sb-empty").Style(style.Width(style.Fill), style.Padding(theme.Space16)).Children(func() {
				theme.Small.Apply(ui.Text("No managed sandboxes yet. Configure a sandbox provider above and click New sandbox.")).TextColor(pal.TextSecondary)
			})
			return
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(visibleSandboxes) == 0 {
			ui.Row().Key("sb-no-running").Style(style.Width(style.Fill), style.Padding(theme.Space16)).Children(func() {
				theme.Small.Apply(ui.Text("No running sandboxes right now.")).TextColor(pal.TextSecondary)
			})
			return
		}

		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, item := range visibleSandboxes {
			sb := item
			sbName := nonEmpty(sb.Name, sb.ID)
			provLabel := state.SandboxProviderShortName(sb.ProviderID)
			linkedCaps := linkedCaptainsForSandbox(st, sb)
			linkedCapTitle := ""
			linkedCapID := ""
			if len(linkedCaps) > 0 {
				linkedCapID = linkedCaps[0].ID
				linkedCapTitle = nonEmpty(strings.TrimSpace(linkedCaps[0].Title), linkedCaps[0].ID)
			}
			matched := q != "" && matchesQuery(q, sbName, sb.ID, provLabel, sb.State, sb.Size, sb.Image, linkedCapTitle, "sandbox")

			row := ui.Row().Key("sb-row-"+sb.ID).
				Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12))
			if matched {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				row.Background(pal.Accent.Alpha(0.07))
			}
			row.Children(func() {
				isSleepingDocker := sb.ProviderID == protocol.SandboxProviderDocker && strings.EqualFold(strings.TrimSpace(sb.State), "stopped")
				ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
						theme.BodyStrong.Apply(ui.Text(sbName)).TextColor(pal.Text)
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
						theme.Label(theme.Small, strings.Join(metaParts, " · "), pal.TextMuted).Font("monospace").SingleLine()
					}
					if sb.LastError != "" {
						theme.Small.Apply(ui.Text(sb.LastError)).TextColor(pal.Danger)
					}
				})

				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.Wrap(true), style.NoShrink(true)).Children(func() {
					sbID := sb.ID
					sbProv := sb.ProviderID
					sbHostID := sb.HostID
					actionParams := protocol.SandboxActionParams{
						ProviderID: sbProv,
						SandboxID:  sbID,
						HostID:     sbHostID,
					}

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
							st.PushToast(state.ToastInfo, "Sandbox deleted", sbName)
						})
					}).Label("Delete " + sbName)
					if len(linkedCaps) > 0 {
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						delBtn.Disabled(true).Style(ui.LiveOpacity(0.45)).Tooltip("Linked to Captain " + linkedCapTitle + " — delete the Captain to remove this sandbox")
					}
				})
			})
		}
	})
}

func (p *Pages) renderNewSandboxForm(st *state.AppState) {
	c := ui.Current()
	pal := theme.Current()
	ss := &p.Settings

	configuredProviders := make([]protocol.SandboxProviderInfo, 0, len(canonicalSandboxOrder))
	for _, sp := range mergedSandboxProviders(st) {
		if sp.Credentials.Configured {
			configuredProviders = append(configuredProviders, sp)
		}
	}

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(configuredProviders) == 0 {
		// TODO(mygo 1.0): .Background(pal.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Key("sb-new-form").Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(pal.Hover), style.Gap(theme.Space8)).Children(func() {
			theme.BodyStrong.Apply(ui.Text("Create new sandbox")).TextColor(pal.Text)
			theme.Small.Apply(ui.Text("Configure a sandbox provider above first.")).TextColor(pal.TextSecondary)
		})
		return
	}

	if ss.NewSandboxProviderIdx < 0 || ss.NewSandboxProviderIdx >= len(configuredProviders) {
		ss.NewSandboxProviderIdx = 0
	}
	if ss.NewSandboxSizeIdx < 0 || ss.NewSandboxSizeIdx >= len(sandboxSizeOrder) {
		ss.NewSandboxSizeIdx = 1
	}

	provLabels := make([]string, len(configuredProviders))
	for i, sp := range configuredProviders {
		provLabels[i] = state.SandboxProviderShortName(sp.ID)
	}

	// TODO(mygo 1.0): .Background(pal.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("sb-new-form").Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(pal.Hover), style.Gap(theme.Space8)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
			theme.BodyStrong.Apply(ui.Text("Create new sandbox")).TextColor(pal.Text)
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			theme.Segmented(c.Key("sb-new-prov"), &ss.NewSandboxProviderIdx, provLabels...).
				Label("Sandbox provider")
		})
		ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
			setField(&ss.NewSandboxName).
				Style(style.Grow(1), style.MinWidth(180)).
				Placeholder("Sandbox name (e.g. api-dev)").
				Label("Sandbox name")
			theme.Segmented(c.Key("sb-new-size"), &ss.NewSandboxSizeIdx, "small", "default", "large", "xlarge").
				Label("Sandbox size")
		})
		ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
			setField(&ss.NewSandboxImage).
				Style(style.Width(220)).
				Placeholder("Snapshot or image (optional)").
				Label("Snapshot or image")
			// TODO(mygo 1.0): setField no longer takes a context: give the key to the element it makes with .Key
			setField(&ss.NewSandboxRepoURL).
				Style(style.Grow(1)).
				Placeholder("Git repo URL to clone (optional)").
				Label("Sandbox repo URL")
		})
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
			btnLbl := "Create sandbox"
			if ss.SandboxCreating {
				btnLbl = "Creating…"
			}
			setPrimaryButton("sb-create-submit", "plus", btnLbl, func() {
				if ss.SandboxCreating {
					return
				}
				provID := configuredProviders[ss.NewSandboxProviderIdx].ID
				sizeID := sandboxSizeOrder[ss.NewSandboxSizeIdx]
				imgOrSnap := strings.TrimSpace(ss.NewSandboxImage)
				params := protocol.SandboxCreateParams{
					ProviderID: provID,
					Name:       strings.TrimSpace(ss.NewSandboxName),
					Size:       sizeID,
					RepoURL:    strings.TrimSpace(ss.NewSandboxRepoURL),
				}
				if provID == protocol.SandboxProviderBoat || provID == protocol.SandboxProviderSprites {
					params.SnapshotID = imgOrSnap
				} else {
					params.Image = imgOrSnap
				}

				ss.SandboxCreating = true
				var res protocol.SandboxCreateResult
				runRPCWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodSandboxCreate, params, &res)
				}, func(err error) {
					ss.SandboxCreating = false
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
					ss.NewSandboxName = ""
					ss.NewSandboxImage = ""
					ss.NewSandboxRepoURL = ""
					ss.ShowNewSandbox = false
					st.PushToast(state.ToastSuccess, "Sandbox created", nonEmpty(res.Sandbox.Name, res.Sandbox.ID))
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
