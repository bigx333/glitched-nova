package pages

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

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
		hostRes   protocol.HostListResult
		provRes   protocol.SandboxProvidersResult
		sbRes     protocol.SandboxListResult
		healthRes protocol.HealthStatus
		hasHost   bool
		hasProv   bool
		hasSB     bool
		hasHealth bool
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
		if err := st.Backend.Call(ctx, protocol.MethodDaemonHealth, nil, &healthRes); err == nil {
			hasHealth = true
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
		if hasHealth {
			ss.PairingModeActive = healthRes.PairingMode
			ss.PairingExpiresAt = healthRes.PairingExpiresAt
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

func (p *Pages) renderSettingsMachinesAndSandboxes(c *ui.Context, st *state.AppState, q string) {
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
	p.renderActiveHubCard(c, st, q)

	// 1. Local machine / Hub server card
	p.renderLocalMachineCard(c, st, q)

	// 2. Remote computers (Machines) card
	p.renderRemoteMachinesCard(c, st, q)

	// 3. Sandbox providers (BYOA/K) card
	p.renderSandboxProvidersCard(c, st, q)

	// 4. Managed sandboxes card
	p.renderManagedSandboxesCard(c, st, q)
}

func (p *Pages) renderActiveHubCard(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ss := &p.Settings

	toggleLbl := "Connect to VPS / Remote Hub"
	toggleIcon := "plus"
	if ss.ShowConnectHub {
		toggleLbl = "Close form"
		toggleIcon = "xmark"
	}
	novaSectionHeading(c, "Active Hub (Control Server)", func() {
		primaryActionButton(c, "hub-connect-toggle", toggleIcon, toggleLbl, func() {
			ss.ShowConnectHub = !ss.ShowConnectHub
			if !ss.ShowConnectHub {
				ss.HubStatusMessage = ""
				ss.HubStatusIsError = false
			}
		})
	})

	dividedSettingsCard(c, "set-hub-card", func() {
		// Current active hub summary row
		activeHub := st.ActiveHub
		if activeHub.ID == "" {
			activeHub = state.DefaultLocalHubProfile()
		}
		isRemote := st.IsRemoteHub()
		activeName := nonEmpty(activeHub.Name, st.ActiveHubLabel())
		kindLabel := "Local daemon"
		kindFG, kindBG := tk.Muted1, tk.Secondary
		if isRemote {
			kindLabel = "Remote VPS"
			kindFG, kindBG = tk.PrimaryInk, pal.AccentSoft
		}

		connLabel := "Connected"
		connFG, connBG := tk.Success, pal.SuccessSoft
		switch {
		case st.HubSwitching:
			connLabel = "Switching…"
			connFG, connBG = tk.PrimaryInk, pal.AccentSoft
		case st.Connection == state.ConnReconnecting:
			connLabel = "Reconnecting"
			connFG, connBG = tk.WarningFg, pal.WarningSoft
		case st.Connection != state.ConnConnected:
			connLabel = "Offline"
			connFG, connBG = tk.Destructive, pal.DangerSoft
		}

		matched := q != "" && matchesQuery(q, activeName, activeHub.Address, activeHub.Hostname, kindLabel, "hub vps remote control server local daemon")
		summaryRow := ui.Row(c.Key("hub-active-row")).
			FillWidth().
			Padding(12, 16).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(12)
		if matched {
			summaryRow.Background(pal.AccentSoft)
		}
		summaryRow.Children(func() {
			ui.Column(c).Grow(1).Gap(3).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(7).Wrap().Children(func() {
					ui.Box(c).Size(8, 8).Radius(4).Background(connFG).Shrink(0)
					ui.Text(c, activeName).FontSize(13).FontWeight(500).TextColor(pal.Text)
					theme.Badge(c, kindLabel, kindFG, kindBG)
					theme.Badge(c, connLabel, connFG, connBG)
					if activeHub.Platform != "" || activeHub.Arch != "" {
						plat := strings.Trim(activeHub.Platform+"/"+activeHub.Arch, "/")
						theme.Badge(c, plat, tk.Muted1, tk.Secondary)
					}
					if activeHub.Version != "" {
						theme.Badge(c, activeHub.Version, tk.Muted2, tk.Secondary)
					}
				})
				if isRemote && strings.TrimSpace(activeHub.Address) != "" {
					ui.Text(c, activeHub.Address).Font("monospace").FontSize(11.5).TextColor(tk.Muted2).SingleLine()
				}
			})
		})

		// Collapsible Connect to VPS / Remote Hub form
		if ss.ShowConnectHub {
			p.renderConnectHubForm(c, st)
		}

		// Saved hubs list (shown whenever multiple hubs or a remote hub exist)
		showSavedList := len(st.SavedHubs) > 1
		if !showSavedList && len(st.SavedHubs) == 1 && strings.EqualFold(st.SavedHubs[0].Kind, "remote") {
			showSavedList = true
		}
		if showSavedList {
			for _, h := range st.SavedHubs {
				hub := h
				isCurrent := hub.Active || (hub.ID != "" && hub.ID == activeHub.ID)
				isLocalHub := hub.ID == "local" || strings.EqualFold(hub.Kind, "local")
				hubName := nonEmpty(hub.Name, nonEmpty(hub.Hostname, hub.ID))
				row := ui.Row(c.Key("hub-saved-"+hub.ID)).
					FillWidth().
					Padding(10, 16).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(10)
				row.Children(func() {
					ui.Column(c).Grow(1).Gap(2).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
							ui.Text(c, hubName).FontSize(12.5).FontWeight(500).TextColor(pal.Text)
							if isLocalHub {
								theme.Badge(c, "Local", tk.Muted1, tk.Secondary)
							} else {
								theme.Badge(c, "VPS", tk.PrimaryInk, pal.AccentSoft)
							}
							if isCurrent {
								theme.Badge(c, "Active", tk.Success, pal.SuccessSoft)
							}
							if hub.Platform != "" || hub.Arch != "" {
								plat := strings.Trim(hub.Platform+"/"+hub.Arch, "/")
								theme.Badge(c, plat, tk.Muted2, tk.Secondary)
							}
						})
						if !isLocalHub && strings.TrimSpace(hub.Address) != "" {
							ui.Text(c, hub.Address).Font("monospace").FontSize(11).TextColor(tk.Muted2).SingleLine()
						}
					})
					ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
						hid := hub.ID
						hname := hubName
						switchBtn := subtleActionButton(c, "hub-switch-"+hid, "arrow.left.arrow.right", "Switch", false, func() {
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
							switchBtn.Disabled(true).Opacity(0.45)
						}

						if !isLocalHub {
							remBtn := subtleActionButton(c, "hub-rem-"+hid, "trash", "Remove", true, func() {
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
								remBtn.Disabled(true).Opacity(0.45)
							}
						}
					})
				})
			}
		}
	})
}

func (p *Pages) renderConnectHubForm(c *ui.Context, st *state.AppState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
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

	ui.Column(c.Key("hub-connect-form")).FillWidth().Padding(14, 16).Background(tk.Section).Gap(10).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Text(c, "Connect to VPS / Remote Hub").FontSize(13).FontWeight(500).TextColor(pal.Text)
			ui.Segmented(c.Key("hub-connect-mode"), &ss.ConnectHubMode, "Pair with code", "URL + Token").Label("Hub auth mode")
		})

		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("hub-addr"), &ss.HubDraftAddress).Grow(1).Height(30).Padding(0, 10).Placeholder("https://vps.tailnet:3773").Label("Hub URL")
			ui.TextInput(c.Key("hub-name"), &ss.HubDraftName).Width(170).Height(30).Padding(0, 10).Placeholder("my-vps (optional)").Label("Hub display name")
		})

		if ss.ConnectHubMode == 0 {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("hub-pair-code"), &ss.HubDraftPairingCode).Grow(1).Height(30).Padding(0, 10).Placeholder("NOVA-XXXX-XXXX").Label("Hub pairing code")
			})
		} else {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("hub-token"), &ss.HubDraftToken).Grow(1).Height(30).Padding(0, 10).Password().Placeholder("Bearer token").Label("Hub bearer token")
				ui.TextInput(c.Key("hub-token-header"), &ss.HubDraftTokenHeader).Width(190).Height(30).Padding(0, 10).Placeholder("Token header (optional)").Label("Hub token header")
			})
		}

		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Box(c).Grow(1).Children(func() {
				if ss.HubStatusMessage != "" {
					msgColor := tk.Success
					if ss.HubStatusIsError {
						msgColor = tk.Destructive
					}
					ui.Text(c, ss.HubStatusMessage).FontSize(12).TextColor(msgColor)
				}
			})

			ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
				testBtn := subtleActionButton(c, "hub-test-btn", "checkmark", "Test", false, func() {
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
					testBtn.Disabled(true).Opacity(0.45)
				}

				connectLbl := "Connect & Switch"
				if st.HubSwitching {
					connectLbl = "Connecting…"
				}
				connBtn := primaryActionButton(c, "hub-connect-btn", "bolt", connectLbl, func() {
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
					connBtn.Disabled(true).Opacity(0.45)
				}
			})
		})
	})
}

func (p *Pages) renderLocalMachineCard(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ss := &p.Settings
	services := c.Services()
	isRemoteHub := st.IsRemoteHub()

	sectionTitle := "Local machine"
	if isRemoteHub {
		hostName := nonEmpty(st.ActiveHub.Hostname, st.ActiveHubLabel())
		if h, ok := st.HostByID("local"); ok && strings.TrimSpace(h.Hostname) != "" {
			hostName = strings.TrimSpace(h.Hostname)
		}
		sectionTitle = fmt.Sprintf("Hub server (%s)", hostName)
	}

	novaSectionHeading(c, sectionTitle, nil)
	if isRemoteHub {
		ui.Text(c, "Threads created on this host run directly on your connected VPS hub.").
			FontSize(12).
			TextColor(tk.Muted1).
			Padding(0, 0, 4, 0)
	}
	dividedSettingsCard(c, "set-dev-card", func() {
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
		settingRowItem(c, "dev-awake", awakeTitle, awakeSub, "keep awake sleep caffeinate hub", q, func() {
			if ui.Switch(c.Key("set-dev-awake"), &st.Preferences.KeepAwake).Changed() {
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
			c,
			"dev-docker-auto-sleep",
			"Docker auto-sleep",
			"Sleep idle Docker sandboxes (including Captains) when no runs or terminals are active. They wake automatically when messaged.",
			"docker auto sleep idle sandbox container captain wake",
			q,
			func() {
				if ui.Segmented(c.Key("set-docker-auto-sleep"), &dockerSleepIdx, "Off", "5 min", "15 min", "30 min", "60 min").Label("Docker auto-sleep").Changed() {
					if dockerSleepIdx >= 0 && dockerSleepIdx < len(dockerSleepPresets) {
						mins := dockerSleepPresets[dockerSleepIdx]
						st.Preferences.DockerAutoSleepMinutes = &mins
						persistPrefs(st)
					}
				}
			},
		)
		settingRowItem(c, "dev-clone", "Clone folder", "Default folder for cloned repositories.", "clone folder directory", q, func() {
			ui.TextInput(c.Key("set-clone-dir"), &st.Preferences.CloneFolder).Width(240).Height(30).Padding(0, 10).Placeholder(clonePlaceholder)
		})
		settingRowItem(c, "dev-wt", "Worktree folder", wtTitle, "worktree folder directory", q, func() {
			ui.TextInput(c.Key("set-dev-wt"), &st.Preferences.WorktreeFolder).Width(220).Height(30).Padding(0, 10).Placeholder(wtPlaceholder)
			primaryActionButton(c, "set-dev-save", "checkmark", "Save", func() {
				persistPrefs(st)
				st.PushToast(state.ToastSuccess, "Saved", savedToast)
			})
		})
		pairingActive := isPairingModeActive(ss)
		settingRowItem(c, "dev-share", "Pairing mode", "Enable pairing mode to make this novad discoverable on Tailscale and generate a one-time pairing code.", "share pair pairing mode code tailscale remote host", q, func() {
			if pairingActive {
				theme.Badge(c, "Pairing mode active", tk.Success, pal.SuccessSoft)
			}
			label := "Enable pairing mode"
			if pairingActive {
				label = "New pairing code"
			}
			if ss.PairCodeCreating {
				label = "Generating…"
			}
			subtleActionButton(c, "dev-pair-create", "link", label, false, func() {
				if ss.PairCodeCreating || ss.PairCodeRevoking {
					return
				}
				ss.PairCodeCreating = true
				var pair protocol.HostPairCode
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodHostPairCreate, protocol.HostPairCreateParams{
						Label: "Glitched Nova Desktop",
					}, &pair)
				}, func(err error) {
					ss.PairCodeCreating = false
					if err != nil {
						st.PushToast(state.ToastError, "Pairing failed", err.Error())
						return
					}
					pairCopy := pair
					ss.PairCode = &pairCopy
					ss.PairCodeCopied = false
					ss.PairingModeActive = true
					if !pairCopy.ExpiresAt.IsZero() {
						exp := pairCopy.ExpiresAt
						ss.PairingExpiresAt = &exp
					}
					st.PushToast(state.ToastSuccess, "Pairing code ready", pair.Code)
				})
			})
			if pairingActive {
				stopLbl := "Stop pairing"
				if ss.PairCodeRevoking {
					stopLbl = "Stopping…"
				}
				subtleActionButton(c, "dev-pair-revoke", "xmark", stopLbl, true, func() {
					if ss.PairCodeRevoking || ss.PairCodeCreating {
						return
					}
					ss.PairCodeRevoking = true
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodHostPairRevoke, nil, nil)
					}, func(err error) {
						ss.PairCodeRevoking = false
						if err != nil {
							st.PushToast(state.ToastError, "Stop pairing failed", err.Error())
							return
						}
						ss.PairCode = nil
						ss.PairCodeCopied = false
						ss.PairingModeActive = false
						ss.PairingExpiresAt = nil
						st.PushToast(state.ToastInfo, "Pairing mode stopped", "Active pairing codes revoked")
					})
				})
			}
		})
		if pairingActive && ss.PairCode != nil && ss.PairCode.Code != "" {
			pc := *ss.PairCode
			ui.Row(c.Key("dev-pair-code-banner")).
				FillWidth().
				Padding(12, 16).
				Background(tk.Section).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(12).
				Children(func() {
					ui.Column(c).Grow(1).Gap(2).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, pc.Code).
								Font("monospace").
								FontSize(14).
								FontWeight(600).
								TextColor(pal.Text)
							theme.Badge(c, "One-time", tk.PrimaryInk, pal.AccentSoft)
						})
						expText := "Expires soon"
						if !pc.ExpiresAt.IsZero() {
							expText = "Expires " + formatRelTime(pc.ExpiresAt)
						}
						if pc.HTTPURL != "" {
							expText += " · " + pc.HTTPURL
						}
						ui.Text(c, expText).FontSize(11.5).TextColor(tk.Muted1)
					})
					copyLabel := "Copy code"
					if ss.PairCodeCopied {
						copyLabel = "Copied"
					}
					subtleActionButton(c, "dev-pair-copy", "doc.on.doc", copyLabel, false, func() {
						services.WriteClipboard(pc.Code)
						ss.PairCodeCopied = true
						st.PushToast(state.ToastSuccess, "Copied", "Pairing code copied to clipboard")
					})
				})
		}
	})
}

func isPairingModeActive(ss *settingsPageState) bool {
	if ss == nil {
		return false
	}
	now := time.Now()
	if ss.PairCode != nil && ss.PairCode.Code != "" {
		if ss.PairCode.ExpiresAt.IsZero() || now.Before(ss.PairCode.ExpiresAt) {
			return true
		}
	}
	if ss.PairingModeActive {
		if ss.PairingExpiresAt == nil || now.Before(*ss.PairingExpiresAt) {
			return true
		}
	}
	return false
}

func (p *Pages) renderRemoteMachinesCard(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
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

	novaSectionHeading(c, "Remote computers", func() {
		if st.IsRemoteHub() && st.Hubs != nil {
			peerLbl := "Pair this MacBook as a peer"
			if ss.PeerJoinBusy {
				peerLbl = "Pairing MacBook…"
			}
			peerBtn := subtleActionButton(c, "mach-join-peer", "laptopcomputer", peerLbl, false, func() {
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
				peerBtn.Disabled(true).Opacity(0.45)
			}
		}
		discoverLbl := "Discover Tailscale"
		if ss.TailscaleScanning {
			discoverLbl = "Scanning…"
		}
		subtleActionButton(c, "mach-discover-ts", "globe", discoverLbl, false, func() {
			runTailscaleDiscovery()
		})
		addLbl := "Add machine"
		addIcon := "plus"
		if ss.ShowAddMachine {
			addLbl = "Close form"
			addIcon = "xmark"
		}
		primaryActionButton(c, "mach-add-toggle", addIcon, addLbl, func() {
			ss.ShowAddMachine = !ss.ShowAddMachine
		})
	})

	dividedSettingsCard(c, "set-machines-card", func() {
		// Inline Add Machine drawer/form
		if ss.ShowAddMachine {
			p.renderAddMachineForm(c, st)
		}

		// Discovered Tailscale peers section
		if ss.TailscaleScanned {
			ui.Column(c.Key("mach-ts-results")).FillWidth().Padding(14, 16).Background(tk.Section).Gap(8).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
					title := "Tailscale peers"
					if ss.TailscaleSelfDNS != "" {
						title += " · " + ss.TailscaleSelfDNS
					}
					ui.Text(c, title).FontSize(12.5).FontWeight(500).TextColor(pal.Text)
					ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
						toggleLbl := "Show all peers"
						if ss.TailscaleShowAll {
							toggleLbl = "Pairing mode only"
						}
						subtleActionButton(c, "mach-ts-filter-toggle", "line.3.horizontal.decrease.circle", toggleLbl, false, func() {
							ss.TailscaleShowAll = !ss.TailscaleShowAll
							ss.TailscalePairTargetID = ""
							ss.TailscalePairCodeDraft = ""
							runTailscaleDiscovery()
						})
						subtleActionButton(c, "mach-ts-dismiss", "xmark", "Hide", false, func() {
							ss.TailscaleScanned = false
							ss.TailscalePairTargetID = ""
							ss.TailscalePairCodeDraft = ""
						})
					})
				})
				if ss.TailscaleWarning != "" {
					ui.Text(c, ss.TailscaleWarning).FontSize(12).TextColor(tk.WarningFg)
				}
				if len(ss.TailscalePeers) == 0 {
					emptyMsg := "No online Tailscale peers detected."
					if !ss.TailscaleShowAll {
						if ss.TailscaleTotalOnline > 0 && ss.TailscaleNovaCount > 0 {
							emptyMsg = fmt.Sprintf("No Tailscale machines in pairing mode (checked %d online peer(s), %d running novad). Enable pairing mode on the remote machine in Settings → Machines & sandboxes.", ss.TailscaleTotalOnline, ss.TailscaleNovaCount)
						} else {
							emptyMsg = fmt.Sprintf("No Tailscale machines in pairing mode (checked %d online peer(s)). Enable pairing mode on the remote machine in Settings → Machines & sandboxes.", ss.TailscaleTotalOnline)
						}
					}
					ui.Text(c, emptyMsg).FontSize(12).TextColor(tk.Muted1)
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
					ui.Column(c.Key("ts-peer-"+peerKey)).
						FillWidth().
						Padding(8, 10).
						Radius(novaRadiusControl).
						Background(tk.Card).
						Border(0.5, tk.Border1).
						Gap(8).
						Children(func() {
							ui.Row(c).
								FillWidth().
								AlignItems(ui.Center).
								Justify(ui.SpaceBetween).
								Gap(8).
								Children(func() {
									ui.Column(c).Grow(1).Gap(2).Children(func() {
										ui.Row(c).AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
											dotColor := tk.Muted3
											if pr.Online {
												dotColor = tk.Success
											}
											ui.Box(c).Size(7, 7).Radius(3.5).Background(dotColor).Shrink(0)
											ui.Text(c, peerName).FontSize(12.5).FontWeight(500).TextColor(pal.Text)
											if pr.PairingMode {
												theme.Badge(c, "Pairing mode", tk.Success, pal.SuccessSoft)
											}
											if pr.NovaDetected {
												theme.Badge(c, "novad", tk.PrimaryInk, pal.AccentSoft)
											}
											if pr.OS != "" {
												theme.Badge(c, pr.OS, tk.Muted1, tk.Secondary)
											}
											if pr.Version != "" {
												theme.Badge(c, pr.Version, tk.Muted2, tk.Secondary)
											}
										})
										if addr != "" {
											ui.Text(c, addr).Font("monospace").FontSize(11).TextColor(tk.Muted2).SingleLine()
										}
									})
									if pr.PairingMode {
										pairBtnLbl := "Pair"
										if isPairingOpen {
											pairBtnLbl = "Close"
										}
										primaryActionButton(c, "ts-pair-"+peerKey, "link", pairBtnLbl, func() {
											if ss.TailscalePairTargetID == peerKey {
												ss.TailscalePairTargetID = ""
												ss.TailscalePairCodeDraft = ""
											} else {
												ss.TailscalePairTargetID = peerKey
												ss.TailscalePairCodeDraft = ""
											}
										}).Label("Pair " + peerName)
									} else {
										subtleActionButton(c, "ts-add-"+peerKey, "plus", "Add", false, func() {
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
								ui.Row(c.Key("ts-pair-inline-"+peerKey)).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
									ui.TextInput(c.Key("ts-pair-code-"+peerKey), &ss.TailscalePairCodeDraft).
										Grow(1).
										Height(28).
										Padding(0, 8).
										Placeholder("NOVA-XXXX-XXXX").
										Label("Pairing code for " + peerName)
									connLbl := "Connect"
									busy := ss.TailscalePairingBusyID == peerKey
									if busy {
										connLbl = "Connecting…"
									}
									connBtn := primaryActionButton(c, "ts-pair-connect-"+peerKey, "bolt", connLbl, func() {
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
										connBtn.Disabled(true).Opacity(0.45)
									}
								})
							}
						})
				}
			})
		}

		// Paired remote machines list
		if len(machines) == 0 {
			ui.Row(c.Key("mach-empty")).FillWidth().Padding(16).Children(func() {
				ui.Text(c, "No remote computers configured yet. Add a machine over SSH, direct URL, or Tailscale.").
					FontSize(12.5).TextColor(tk.Muted1)
			})
			return
		}

		for _, h := range machines {
			host := h
			matched := q != "" && matchesQuery(q, host.Name, host.Address, host.Platform, host.Arch, string(host.Transport), "remote machine ssh tailscale")
			row := ui.Row(c.Key("mach-row-"+host.ID)).
				FillWidth().
				Padding(14, 16).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(12)
			if matched {
				row.Background(pal.AccentSoft)
			}
			row.Children(func() {
				ui.Column(c).Grow(1).Gap(3).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(7).Wrap().Children(func() {
						stLabel, stFG, stBG := hostStatusDisplay(pal, tk, host.Status)
						ui.Box(c).Size(8, 8).Radius(4).Background(stFG).Shrink(0)
						ui.Text(c, nonEmpty(host.Name, host.ID)).FontSize(13).FontWeight(500).TextColor(pal.Text)
						theme.Badge(c, stLabel, stFG, stBG)
						if host.Platform != "" || host.Arch != "" {
							plat := strings.Trim(host.Platform+"/"+host.Arch, "/")
							theme.Badge(c, plat, tk.Muted1, tk.Secondary)
						}
						if host.Transport != "" {
							theme.Badge(c, strings.ToUpper(string(host.Transport)), tk.Muted2, tk.Secondary)
						}
					})
					detail := hostEndpointSummary(host)
					if res, ok := ss.HostTestResults[host.ID]; ok && res.OK && res.LatencyMs > 0 {
						detail += fmt.Sprintf(" · %dms", res.LatencyMs)
					} else if host.LatencyMs > 0 {
						detail += fmt.Sprintf(" · %dms", host.LatencyMs)
					}
					if detail != "" {
						ui.Text(c, detail).Font("monospace").FontSize(11.5).TextColor(tk.Muted2).SingleLine()
					}
					if host.LastError != "" {
						ui.Text(c, host.LastError).FontSize(11.5).TextColor(tk.Destructive)
					}
				})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					hid := host.ID
					hname := nonEmpty(host.Name, host.ID)
					subtleActionButton(c, "mach-test-"+hid, "checkmark", "Test", false, func() {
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
						subtleActionButton(c, "mach-disc-"+hid, "xmark", "Disconnect", false, func() {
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
						subtleActionButton(c, "mach-conn-"+hid, "bolt", "Connect", false, func() {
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
					remBtn := subtleActionButton(c, "mach-rem-"+hid, "trash", "Remove", true, func() {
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
						remBtn.Disabled(true).Opacity(0.45).Tooltip("Linked to Captain " + capTitle + " — delete the Captain to remove this sandbox")
					}
				})
			})
		}
	})
}

func (p *Pages) renderAddMachineForm(c *ui.Context, st *state.AppState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ss := &p.Settings

	ui.Column(c.Key("mach-add-form")).FillWidth().Padding(14, 16).Background(tk.Section).Gap(10).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Text(c, "Add remote computer").FontSize(13).FontWeight(500).TextColor(pal.Text)
			ui.Segmented(c.Key("mach-add-mode"), &ss.AddMachineMode, "SSH", "Direct / Tailscale").Label("Connection mode")
		})

		if ss.AddMachineMode == 0 {
			// SSH transport form
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("mach-ssh-name"), &ss.MachineDraftName).Width(180).Height(30).Padding(0, 10).Placeholder("Name (e.g. linux-box)").Label("Machine name")
				ui.TextInput(c.Key("mach-ssh-target"), &ss.MachineDraftSSHTarget).Grow(1).Height(30).Padding(0, 10).Placeholder("user@host").Label("SSH target")
			})
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("mach-ssh-port"), &ss.MachineDraftSSHPort).Width(120).Height(30).Padding(0, 10).Placeholder("SSH port (22)").Label("SSH port")
				ui.TextInput(c.Key("mach-ssh-rport"), &ss.MachineDraftRemotePort).Width(160).Height(30).Padding(0, 10).Placeholder("Remote port (47831)").Label("Remote port")
				ui.Spacer(c)
				primaryActionButton(c, "mach-save-ssh", "plus", "Save machine", func() {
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
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("mach-dir-name"), &ss.MachineDraftName).Width(180).Height(30).Padding(0, 10).Placeholder("Name (e.g. mac-studio)").Label("Machine name")
				ui.TextInput(c.Key("mach-dir-addr"), &ss.MachineDraftAddress).Grow(1).Height(30).Padding(0, 10).Placeholder("https://mac-studio.ts.net:47831").Label("Machine address")
			})
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("mach-dir-token"), &ss.MachineDraftToken).Grow(1).Height(30).Padding(0, 10).Password().Placeholder("Remote token (optional with pair code)").Label("Remote token")
				ui.TextInput(c.Key("mach-dir-pair"), &ss.MachineDraftPairCode).Width(190).Height(30).Padding(0, 10).Placeholder("Pair code (NOVA-XXXX-XXXX)").Label("Pairing code")
				primaryActionButton(c, "mach-save-direct", "plus", "Save machine", func() {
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

func (p *Pages) renderSandboxProvidersCard(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ss := &p.Settings

	providers := mergedSandboxProviders(st)

	novaSectionHeading(c, "Sandbox providers (BYOA/K)", nil)
	dividedSettingsCard(c, "set-sb-providers-card", func() {
		for _, sp := range providers {
			prov := sp
			dispName := sandboxProviderDisplayName(prov.ID, prov.Name)
			expanded := ss.ExpandedSandboxProvider == prov.ID
			matched := q != "" && matchesQuery(q, dispName, string(prov.ID), prov.Description, "sandbox byok api key provider")

			rowWrap := ui.Column(c.Key("sb-prov-wrap-" + string(prov.ID))).FillWidth()
			if matched {
				rowWrap.Background(pal.AccentSoft)
			}
			rowWrap.Children(func() {
				ui.Row(c.Key("sb-prov-row-"+string(prov.ID))).
					FillWidth().
					Padding(14, 16).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(16).
					Children(func() {
						ui.Column(c).Grow(1).Gap(3).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(7).Wrap().Children(func() {
								ui.Text(c, dispName).FontSize(13).FontWeight(500).TextColor(pal.Text)
								if prov.ID == protocol.SandboxProviderBoat {
									theme.Badge(c, "Featured", tk.PrimaryInk, pal.AccentSoft)
								}
								if prov.Credentials.Configured {
									theme.Badge(c, "Configured", tk.Success, pal.SuccessSoft)
								} else {
									theme.Badge(c, "Not configured", tk.Muted2, tk.Secondary)
								}
								if prov.Credentials.Source != "" && prov.Credentials.Source != "none" {
									theme.Badge(c, prov.Credentials.Source, tk.Muted1, tk.Secondary)
								}
								if prov.Credentials.MaskedHint != "" {
									ui.Text(c, prov.Credentials.MaskedHint).Font("monospace").FontSize(11).TextColor(tk.Muted2).SingleLine()
								}
							})
							if prov.Description != "" {
								ui.Text(c, prov.Description).FontSize(12).TextColor(tk.Muted1)
							}
							if prov.Credentials.Error != "" {
								ui.Text(c, prov.Credentials.Error).FontSize(11.5).TextColor(tk.Destructive)
							}
						})

						toggleLbl := "Configure"
						if expanded {
							toggleLbl = "Hide"
						}
						subtleActionButton(c, "sb-prov-cfg-"+string(prov.ID), "key", toggleLbl, false, func() {
							if ss.ExpandedSandboxProvider == prov.ID {
								ss.ExpandedSandboxProvider = ""
							} else {
								ss.ExpandedSandboxProvider = prov.ID
							}
						}).Label("Configure " + dispName)
					})

				if expanded {
					draft := ss.draftForSandboxProvider(prov.ID, prov.Credentials.BaseURL)
					ui.Column(c.Key("sb-prov-form-"+string(prov.ID))).
						FillWidth().
						Padding(12, 16, 16, 16).
						Background(tk.Section).
						Gap(8).
						Children(func() {
							if prov.Capabilities.RequiresAPIKey {
								keyPlaceholder := "API key (stored in 0600 secrets file)"
								if prov.ID == protocol.SandboxProviderBoat {
									keyPlaceholder = "boat.dev API key (BOAT_API_KEY)"
								}
								ui.TextInput(c.Key("sb-key-"+string(prov.ID)), &draft.APIKey).
									FillWidth().
									Height(30).
									Padding(0, 10).
									Password().
									Placeholder(keyPlaceholder).
									Label(dispName + " API key")
							}
							ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
								if prov.ID == protocol.SandboxProviderBoat {
									ui.TextInput(c.Key("sb-org-"+string(prov.ID)), &draft.Org).
										Width(200).
										Height(30).
										Padding(0, 10).
										Placeholder("Organization (optional)").
										Label(dispName + " organization")
								}
								if prov.Capabilities.SupportsBaseURL {
									urlPH := "Custom base URL (optional)"
									if prov.ID == protocol.SandboxProviderDocker {
										urlPH = "Docker socket path (auto-detected if blank)"
									}
									ui.TextInput(c.Key("sb-url-"+string(prov.ID)), &draft.BaseURL).
										Grow(1).
										Height(30).
										Padding(0, 10).
										Placeholder(urlPH).
										Label(dispName + " base URL")
								}
							})

							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.End).Gap(6).Children(func() {
								pid := prov.ID
								buildExtra := func() map[string]string {
									if strings.TrimSpace(draft.Org) != "" {
										return map[string]string{"org": strings.TrimSpace(draft.Org)}
									}
									return nil
								}

								if prov.Credentials.Configured {
									subtleActionButton(c, "sb-del-key-"+string(pid), "trash", "Remove Key", true, func() {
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

								subtleActionButton(c, "sb-test-key-"+string(pid), "checkmark", "Test", false, func() {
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

								primaryActionButton(c, "sb-save-key-"+string(pid), "checkmark", "Save Key", func() {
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

func (p *Pages) renderManagedSandboxesCard(c *ui.Context, st *state.AppState, q string) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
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

	novaSectionHeading(c, "Managed sandboxes", func() {
		if stoppedCount > 0 {
			toggleStoppedLbl := fmt.Sprintf("Show stopped (%d)", stoppedCount)
			if ss.ShowStoppedSandboxes {
				toggleStoppedLbl = fmt.Sprintf("Hide stopped (%d)", stoppedCount)
			}
			subtleActionButton(c, "sb-toggle-stopped", "eye", toggleStoppedLbl, false, func() {
				ss.ShowStoppedSandboxes = !ss.ShowStoppedSandboxes
			})
		}
		subtleActionButton(c, "sb-refresh", "arrow.clockwise", "Refresh", false, func() {
			fetchMachinesAndSandboxes(st, ss, true)
		})
		newLbl := "New sandbox"
		newIcon := "plus"
		if ss.ShowNewSandbox {
			newLbl = "Close"
			newIcon = "xmark"
		}
		primaryActionButton(c, "sb-new-toggle", newIcon, newLbl, func() {
			ss.ShowNewSandbox = !ss.ShowNewSandbox
		})
	})

	dividedSettingsCard(c, "set-sandboxes-card", func() {
		if ss.ShowNewSandbox {
			p.renderNewSandboxForm(c, st)
		}

		if len(st.Sandboxes) == 0 {
			ui.Row(c.Key("sb-empty")).FillWidth().Padding(16).Children(func() {
				ui.Text(c, "No managed sandboxes yet. Configure a sandbox provider above and click New sandbox.").
					FontSize(12.5).TextColor(tk.Muted1)
			})
			return
		}

		if len(visibleSandboxes) == 0 {
			ui.Row(c.Key("sb-no-running")).FillWidth().Padding(16).Children(func() {
				ui.Text(c, "No running sandboxes right now.").
					FontSize(12.5).TextColor(tk.Muted1)
			})
			return
		}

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

			row := ui.Row(c.Key("sb-row-"+sb.ID)).
				FillWidth().
				Padding(14, 16).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(12)
			if matched {
				row.Background(pal.AccentSoft)
			}
			row.Children(func() {
				isSleepingDocker := sb.ProviderID == protocol.SandboxProviderDocker && strings.EqualFold(strings.TrimSpace(sb.State), "stopped")
				ui.Column(c).Grow(1).Gap(3).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(7).Wrap().Children(func() {
						stFG, stBG := sandboxStateColors(pal, tk, sb.State)
						ui.Box(c).Size(8, 8).Radius(4).Background(stFG).Shrink(0)
						ui.Text(c, sbName).FontSize(13).FontWeight(500).TextColor(pal.Text)
						theme.Badge(c, provLabel, tk.PrimaryInk, pal.AccentSoft)
						stateLabel := nonEmpty(sb.State, "unknown")
						if isSleepingDocker {
							stateLabel = "Sleeping"
						}
						stateBadge := theme.Badge(c, stateLabel, stFG, stBG)
						if isSleepingDocker {
							stateBadge.Tooltip("Wakes automatically on message")
						}
						if sb.Size != "" {
							theme.Badge(c, sb.Size, tk.Muted1, tk.Secondary)
						}
						if len(linkedCaps) > 0 {
							pillText := "✦ Captain: " + linkedCapTitle
							if len(linkedCaps) > 1 {
								pillText = fmt.Sprintf("✦ Captain: %s (+%d)", linkedCapTitle, len(linkedCaps)-1)
							}
							capID := linkedCapID
							capPill := ui.ButtonBase(c.Key("sb-cap-pill-"+sb.ID)).
								Padding(2, 8).
								Radius(theme.PillRadius).
								Background(pal.AccentSoft).
								Border(theme.HairlineWidth, pal.Accent.Alpha(0.35)).
								AlignItems(ui.Center).
								Cursor(ui.CursorPointer).
								Tooltip("Open Captain " + linkedCapTitle).
								Label(pillText)
							if capPill.Hovered() {
								capPill.Background(pal.Accent.Alpha(0.22))
							}
							capPill.OnClick(func() {
								st.OpenOrFocusThread(capID)
							})
							capPill.Children(func() {
								ui.Text(c, pillText).FontSize(11).FontWeight(550).TextColor(tk.PrimaryInk).SingleLine()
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
						ui.Text(c, strings.Join(metaParts, " · ")).Font("monospace").FontSize(11).TextColor(tk.Muted2).SingleLine()
					}
					if sb.LastError != "" {
						ui.Text(c, sb.LastError).FontSize(11.5).TextColor(tk.Destructive)
					}
				})

				ui.Row(c).AlignItems(ui.Center).Gap(5).Wrap().Shrink(0).Children(func() {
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
						subtleActionButton(c, "sb-start-"+sbID, "play.fill", startBtnLbl, false, func() {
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
						subtleActionButton(c, "sb-stop-"+sbID, "stop.fill", "Stop", false, func() {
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

					subtleActionButton(c, "sb-fork-"+sbID, "arrow.triangle.branch", "Fork", false, func() {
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

					subtleActionButton(c, "sb-snap-"+sbID, "camera", "Snapshot", false, func() {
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
						subtleActionButton(c, "sb-open-cap-"+sbID, "sparkles", "Open Captain", false, func() {
							st.OpenOrFocusThread(capID)
						}).Label("Open Captain " + linkedCapTitle)
					} else {
						subtleActionButton(c, "sb-thread-"+sbID, "square.and.pencil", "Open Thread", false, func() {
							targetHost := nonEmpty(sbHostID, sbID)
							st.Navigate(state.Route{Kind: state.RouteNew, ID: targetHost})
						}).Label("Open Thread " + sbName)
					}

					delBtn := subtleActionButton(c, "sb-del-"+sbID, "trash", "Delete", true, func() {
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
						delBtn.Disabled(true).Opacity(0.45).Tooltip("Linked to Captain " + linkedCapTitle + " — delete the Captain to remove this sandbox")
					}
				})
			})
		}
	})
}

func (p *Pages) renderNewSandboxForm(c *ui.Context, st *state.AppState) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ss := &p.Settings

	configuredProviders := make([]protocol.SandboxProviderInfo, 0, len(canonicalSandboxOrder))
	for _, sp := range mergedSandboxProviders(st) {
		if sp.Credentials.Configured {
			configuredProviders = append(configuredProviders, sp)
		}
	}

	if len(configuredProviders) == 0 {
		ui.Column(c.Key("sb-new-form")).FillWidth().Padding(14, 16).Background(tk.Section).Gap(8).Children(func() {
			ui.Text(c, "Create new sandbox").FontSize(13).FontWeight(500).TextColor(pal.Text)
			ui.Text(c, "Configure a sandbox provider above first.").FontSize(12.5).TextColor(tk.Muted1)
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

	ui.Column(c.Key("sb-new-form")).FillWidth().Padding(14, 16).Background(tk.Section).Gap(10).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Wrap().Children(func() {
			ui.Text(c, "Create new sandbox").FontSize(13).FontWeight(500).TextColor(pal.Text)
			ui.Segmented(c.Key("sb-new-prov"), &ss.NewSandboxProviderIdx, provLabels...).
				Label("Sandbox provider")
		})
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			ui.TextInput(c.Key("sb-new-name"), &ss.NewSandboxName).
				Grow(1).
				MinWidth(180).
				Height(30).
				Padding(0, 10).
				Placeholder("Sandbox name (e.g. api-dev)").
				Label("Sandbox name")
			ui.Segmented(c.Key("sb-new-size"), &ss.NewSandboxSizeIdx, "small", "default", "large", "xlarge").
				Label("Sandbox size")
		})
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("sb-new-image"), &ss.NewSandboxImage).
				Width(220).
				Height(30).
				Padding(0, 10).
				Placeholder("Snapshot or image (optional)").
				Label("Snapshot or image")
			ui.TextInput(c.Key("sb-new-repo"), &ss.NewSandboxRepoURL).
				Grow(1).
				Height(30).
				Padding(0, 10).
				Placeholder("Git repo URL to clone (optional)").
				Label("Sandbox repo URL")
		})
		ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
			btnLbl := "Create sandbox"
			if ss.SandboxCreating {
				btnLbl = "Creating…"
			}
			primaryActionButton(c, "sb-create-submit", "plus", btnLbl, func() {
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

func hostStatusDisplay(pal theme.Palette, tk novaTokens, status protocol.HostStatus) (string, ui.Color, ui.Color) {
	switch status {
	case protocol.HostStatusOnline:
		return "Online", tk.Success, pal.SuccessSoft
	case protocol.HostStatusConnecting, protocol.HostStatusProvisioning:
		return "Connecting", tk.WarningFg, pal.WarningSoft
	case protocol.HostStatusError:
		return "Error", tk.Destructive, pal.DangerSoft
	case protocol.HostStatusStopped:
		return "Stopped", tk.Muted2, tk.Secondary
	default:
		return "Offline", tk.Muted2, tk.Secondary
	}
}

func sandboxStateColors(pal theme.Palette, tk novaTokens, stateStr string) (ui.Color, ui.Color) {
	switch strings.ToLower(strings.TrimSpace(stateStr)) {
	case "running":
		return tk.Success, pal.SuccessSoft
	case "starting", "stopping":
		return tk.WarningFg, pal.WarningSoft
	case "error":
		return tk.Destructive, pal.DangerSoft
	default:
		return tk.Muted2, tk.Secondary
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
