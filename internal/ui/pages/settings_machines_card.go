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

// renderMachinesCard lists every computer running novad once (local, saved
// hubs, peers) and lets the user add one or pick which one is the active Hub.
func (p *Pages) renderMachinesCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings

	setGroupTitle("Machines", func() {
		ui.DynamicOn(ss.TailscaleScanning.Get, func(scanning bool) {
			discoverLbl := "Discover Tailscale"
			if scanning {
				discoverLbl = "Scanning…"
			}
			setButton("mach-discover-ts", "globe", discoverLbl, false, func() { p.discoverTailscale(st) })
		})
		ui.DynamicOn(ss.ShowAddMachine.Get, func(open bool) {
			addLbl := "Add machine"
			addIcon := "plus"
			if open {
				addLbl = "Close form"
				addIcon = "xmark"
			}
			setAction("mach-add-toggle", theme.ButtonSecondary, addIcon, addLbl, func() {
				next := !ss.ShowAddMachine.Peek()
				ss.ShowAddMachine.Set(next)
				if !next {
					ss.setMachineStatus("", false)
				}
			})
		})
	})

	setCard("set-machines-card", func() {
		ui.Show(ss.ShowAddMachine.Get, func() {
			p.renderAddMachineForm(st, pal)
		})
		ui.Show(ss.TailscaleScanned.Get, func() {
			p.renderTailscaleResults(st, pal)
		})
		ui.Dynamic(func() {
			st.Track(state.DomainData, state.DomainConnection)
			_ = ss.devicesRev.Get()
			hasRemote := false
			for _, e := range state.UnifiedMachines(st) {
				p.renderMachineRow(st, e, q, pal)
				hasRemote = hasRemote || !e.IsLocal
			}
			if !hasRemote {
				ui.Row().Key("mach-empty").Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16)).Children(func() {
					theme.Small.Apply(ui.Text("No remote machines yet. Add a computer running novad over Tailscale, direct URL, or SSH — any machine can serve as your Hub.")).
						Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
				})
			}
		})
	})
}

// discoverTailscale has the hub look for machines on its Tailscale network.
func (p *Pages) discoverTailscale(st *state.AppState) {
	ss := p.Settings
	if ss.TailscaleScanning.Peek() {
		return
	}
	pairingOnly := !ss.TailscaleShowAll.Peek()
	ss.TailscaleScanning.Set(true)
	var res protocol.HostDiscoverTailscaleResult
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodHostDiscoverTailscale, protocol.HostDiscoverTailscaleParams{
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

func (ss *settingsPageState) setMachineStatus(msg string, isErr bool) {
	ss.HubStatusMessage.Set(msg)
	ss.HubStatusIsError.Set(isErr)
}

func (ss *settingsPageState) resetMachineDraft() {
	for _, sig := range []*ui.Signal[string]{
		ss.MachineDraftName, ss.MachineDraftAddress, ss.MachineDraftPairCode, ss.MachineDraftToken,
		ss.MachineDraftTokenHeader, ss.MachineDraftSSHTarget, ss.MachineDraftSSHPort, ss.MachineDraftRemotePort,
	} {
		sig.Set("")
	}
	ss.ShowAddMachine.Set(false)
	ss.setMachineStatus("", false)
	ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
}

// machineConnectParams reads the Direct / Tailscale draft for the auth mode in use.
func (ss *settingsPageState) machineConnectParams() state.HubConnectParams {
	params := state.HubConnectParams{
		Name:    strings.TrimSpace(ss.MachineDraftName.Peek()),
		Address: strings.TrimSpace(ss.MachineDraftAddress.Peek()),
	}
	if ss.MachineAuthMode.Peek() == 0 {
		params.PairingCode = strings.TrimSpace(ss.MachineDraftPairCode.Peek())
	} else {
		params.Token = strings.TrimSpace(ss.MachineDraftToken.Peek())
		params.TokenHeader = strings.TrimSpace(ss.MachineDraftTokenHeader.Peek())
	}
	return params
}

func activeHubConnDisplay(st *state.AppState) (string, theme.Tone) {
	switch {
	case st.HubSwitching:
		return "Switching…", theme.ToneAccent
	case st.Connection == state.ConnReconnecting:
		return "Reconnecting", theme.ToneWarning
	case st.Connection != state.ConnConnected:
		return "Offline", theme.ToneDanger
	default:
		return "Connected", theme.ToneSuccess
	}
}

func inferMachineTransport(addr string) protocol.HostTransport {
	if strings.Contains(strings.ToLower(addr), ".ts.net") || strings.HasPrefix(state.NormalizeMachineAddress(addr), "100.") {
		return protocol.HostTransportTailscale
	}
	return protocol.HostTransportDirect
}

func (p *Pages) renderMachineRow(st *state.AppState, e state.MachineEntry, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	bg := style.Color{}
	if query := q(); query != "" && matchesQuery(query, e.Name, e.Address, e.Platform, e.Arch, string(e.Transport), "machine hub remote local vps ssh tailscale") {
		bg = pal.Get().Accent.Alpha(0.07)
	}
	detail := ""
	if !e.IsLocal || e.Host != nil {
		detail = e.Address
		if e.Host != nil {
			detail = nonEmpty(hostEndpointSummary(*e.Host), detail)
		}
		latency := e.LatencyMs
		if res, ok := ss.HostTestResults[e.HostID]; ok && res.OK && res.LatencyMs > 0 {
			latency = res.LatencyMs
		}
		if detail != "" && latency > 0 {
			detail += fmt.Sprintf(" · %dms", latency)
		}
	}

	ui.Row().Key("mach-row-"+e.Key).
		Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(phoneKit() != nil), style.Background(bg)).
		Children(func() {
			ui.Column().Style(style.Grow(1), setBeside(220), style.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
					theme.BodyStrong.Apply(ui.Text(e.Name)).Style(style.TextColor(style.Palette.Text))
					switch {
					case e.IsActiveHub:
						connLabel, connTone := activeHubConnDisplay(st)
						theme.TonalChip(theme.ToneAccent, "Hub")
						theme.TonalChip(connTone, connLabel)
					case e.IsLocal:
						theme.NeutralChip("Local")
						if e.Host != nil {
							stLabel, stTone := hostStatusDisplay(e.Status)
							theme.TonalChip(stTone, stLabel)
						}
					case e.Host != nil:
						stLabel, stTone := hostStatusDisplay(e.Status)
						theme.TonalChip(stTone, stLabel)
					default:
						theme.NeutralChip("Saved")
					}
					if e.Transport != "" && !e.IsActiveHub {
						theme.NeutralChip(strings.ToUpper(string(e.Transport)))
					}
					if plat := strings.Trim(e.Platform+"/"+e.Arch, "/"); plat != "" {
						theme.NeutralChip(plat)
					}
					if e.Version != "" {
						theme.NeutralChip(e.Version)
					}
				})
				if detail != "" {
					theme.Mono.Apply(ui.Text(detail)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(phoneKit() == nil))
				}
				if e.LastError != "" {
					theme.Small.Apply(ui.Text(e.LastError)).Style(style.TextColor(func() style.Color { return pal.Get().Danger }))
				}
			})
			setActions().Children(func() {
				p.renderMachineActions(st, e)
			})
		})
}

func (p *Pages) renderMachineActions(st *state.AppState, e state.MachineEntry) {
	ss := p.Settings
	busy := func() bool {
		st.Track(state.DomainConnection)
		return ss.HubActionBusy.Get() || st.HubSwitching
	}
	dim := ui.LiveOpacity(func() float32 {
		if busy() {
			return 0.45
		}
		return 1
	})

	if e.IsLocal && !e.IsActiveHub && e.Host == nil && st.Hubs != nil {
		ui.DynamicOn(ss.PeerJoinBusy.Get, func(joining bool) {
			lbl := "Pair as peer"
			if joining {
				lbl = "Pairing…"
			}
			btn := setButton("mach-join-peer", "laptopcomputer", lbl, false, func() {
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
					st.PushToast(state.ToastSuccess, "MacBook paired as peer", nonEmpty(peerHost.Name, "This MacBook is now registered with your Hub."))
				})
			}).Label("Pair this MacBook as a peer")
			if joining {
				btn.Disabled(true).Style(ui.LiveOpacity(0.45))
			}
		})
	}

	if !e.IsActiveHub && e.CanSetHub && st.Hubs != nil {
		setButton("mach-use-hub-"+e.Key, "arrow.left.arrow.right", "Use as Hub", false, func() {
			p.useMachineAsHub(st, e)
		}).Label("Use " + e.Name + " as Hub").Disabled(busy).Style(dim)
	}

	if !e.IsActiveHub && e.HostID != "" {
		p.renderPeerHostActions(st, e)
	}

	if e.IsLocal && !e.IsActiveHub && e.HostID != "" {
		setButton("mach-unpair-local", "trash", "Unpair", true, func() {
			p.removeMachine(st, e)
		}).Label("Unpair " + e.Name).Disabled(busy).Style(dim)
	} else if !e.IsLocal {
		setButton("mach-rem-"+e.Key, "trash", "Remove", true, func() {
			p.removeMachine(st, e)
		}).Label("Remove " + e.Name).Disabled(busy).Style(dim)
	}
}

func (p *Pages) useMachineAsHub(st *state.AppState, e state.MachineEntry) {
	ss := p.Settings
	if ss.HubActionBusy.Peek() || st.HubSwitching || st.Hubs == nil {
		return
	}
	if p.phone != nil {
		p.phone.UseHub(e)
		return
	}
	if e.HubID == "" {
		ss.AddMachineMode.Set(0)
		ss.MachineDraftName.Set(e.Name)
		ss.MachineDraftAddress.Set(e.Address)
		ss.MachineDraftPairCode.Set("")
		ss.MachineDraftToken.Set("")
		ss.MachineDraftTokenHeader.Set("")
		ss.ShowAddMachine.Set(true)
		ss.setMachineStatus("Enter a pairing code or token to use this machine as your Hub.", false)
		return
	}
	hubID := e.HubID
	ended := st.AskForHubSwitch()
	ss.HubActionBusy.Set(true)
	ss.setMachineStatus("", false)
	runHubOp(st, func(ctx context.Context) error {
		return st.Hubs.SwitchHub(ctx, hubID)
	}, func(err error) {
		ended()
		ss.HubActionBusy.Set(false)
		if err != nil {
			st.PushToast(state.ToastError, "Hub switch failed", err.Error())
			return
		}
		ss.DevicesFetched = false
		st.RefreshHubs()
		st.Touch(state.DomainData, state.DomainConnection)
		st.PushToast(state.ToastSuccess, "Switched hub", e.Name)
	})
}

// removeMachine drops the peer host record from the active hub and the saved
// hub profile, whichever of the two the machine has.
// It asks first where the machine's token goes with it: pairing it again
// takes a code from there.
func (p *Pages) removeMachine(st *state.AppState, e state.MachineEntry) {
	if ss := p.Settings; ss.HubActionBusy.Peek() || st.HubSwitching {
		return
	}
	if e.Transport == protocol.HostTransportSSH && e.HubID == "" {
		p.removeMachineNow(st, e)
		return
	}
	title, label := fmt.Sprintf("Remove %q?", e.Name), "Remove"
	if e.IsLocal {
		title, label = fmt.Sprintf("Unpair %q?", e.Name), "Unpair"
	}
	st.Confirm(title, "Nova forgets how to reach it. To use it again you need a new pairing code from that machine.", label, func() { p.removeMachineNow(st, e) })
}

func (p *Pages) removeMachineNow(st *state.AppState, e state.MachineEntry) {
	ss := p.Settings
	if ss.HubActionBusy.Peek() || st.HubSwitching {
		return
	}
	removeHub := func() {
		if e.IsLocal || e.HubID == "" || st.Hubs == nil {
			ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
			st.Touch(state.DomainData)
			if e.IsLocal {
				st.PushToast(state.ToastInfo, "Peer unpaired", e.Name)
			} else {
				st.PushToast(state.ToastInfo, "Machine removed", e.Name)
			}
			return
		}
		ss.HubActionBusy.Set(true)
		runHubOp(st, func(ctx context.Context) error {
			return st.Hubs.RemoveHub(ctx, e.HubID)
		}, func(err error) {
			ss.HubActionBusy.Set(false)
			if err != nil {
				st.PushToast(state.ToastError, "Remove machine failed", err.Error())
				return
			}
			st.RefreshHubs()
			ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
			st.Touch(state.DomainData, state.DomainConnection)
			st.PushToast(state.ToastInfo, "Machine removed", e.Name)
		})
	}
	if e.HostID == "" || e.IsActiveHub {
		removeHub()
		return
	}
	hostID := e.HostID
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodHostRemove, protocol.HostRemoveParams{ID: hostID}, nil)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Remove failed", err.Error())
			return
		}
		st.RemoveHost(hostID)
		removeHub()
	})
}

func (p *Pages) renderPeerHostActions(st *state.AppState, e state.MachineEntry) {
	ss := p.Settings
	hid, hname := e.HostID, e.Name
	setButton("mach-test-"+hid, "checkmark", "Test", false, func() {
		var res protocol.HostTestResult
		hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, protocol.MethodHostTest, protocol.HostTestParams{ID: hid}, &res)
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

	online := e.Status == protocol.HostStatusOnline || e.Status == protocol.HostStatusConnecting
	method, key, icon, lbl, nextStatus := protocol.MethodHostConnect, "mach-conn-", "bolt", "Connect", protocol.HostStatusOnline
	if online {
		method, key, icon, lbl, nextStatus = protocol.MethodHostDisconnect, "mach-disc-", "xmark", "Disconnect", protocol.HostStatusOffline
	}
	setButton(key+hid, icon, lbl, false, func() {
		var updated protocol.Host
		hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, method, protocol.IDParams{ID: hid}, &updated)
		}, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, lbl+" failed", err.Error())
				return
			}
			if updated.ID != "" {
				st.UpsertHost(updated)
			} else if cur, ok := st.HostByID(hid); ok {
				cur.Status = nextStatus
			}
			ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
			st.Touch(state.DomainData)
			if online {
				st.PushToast(state.ToastInfo, "Disconnected", hname)
			} else {
				st.PushToast(state.ToastSuccess, "Connected", hname)
			}
		})
	}).Label(lbl + " " + hname)
}

func (p *Pages) renderAddMachineForm(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	row := func(children func()) { setLine(theme.Space8).Children(children) }

	ui.Column().Key("mach-add-form").
		Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
		Children(func() {
			setLine(theme.Space8).Style(style.Justify(style.SpaceBetween)).Children(func() {
				theme.BodyStrong.Apply(ui.Text("Add machine")).Style(style.TextColor(style.Palette.Text))
				setSegmented(ss.AddMachineMode, "Direct / Tailscale", "SSH").Key("mach-add-mode").Label("Connection mode")
			})

			ui.Show(func() bool { return ss.AddMachineMode.Get() == 0 }, func() {
				row(func() {
					setField(ss.MachineDraftAddress).Placeholder("https://my-machine.tailnet:28480").Key("mach-dir-addr").Label("Machine address").Style(style.Grow(1))
					setField(ss.MachineDraftName).Placeholder("my-machine (optional)").Key("mach-dir-name").Label("Machine name").Style(style.Width(170))
				})
				row(func() {
					setSegmented(ss.MachineAuthMode, "Pair with code", "Bearer token").Key("mach-auth-mode").Label("Auth mode")
				})
				ui.Show(func() bool { return ss.MachineAuthMode.Get() == 0 }, func() {
					setForget(ss.MachineDraftPairCode)
					row(func() {
						setField(ss.MachineDraftPairCode).Placeholder("NOVA-XXXX-XXXX").Key("mach-dir-pair").Label("Pairing code").Style(style.Grow(1))
					})
				}, func() {
					setForget(ss.MachineDraftToken)
					row(func() {
						setField(ss.MachineDraftToken).Password(true).Placeholder("Bearer token").Key("mach-dir-tok").Label("Bearer token").Style(style.Grow(1))
						setField(ss.MachineDraftTokenHeader).Placeholder("Token header (optional)").Key("mach-dir-tok-hdr").Label("Token header").Style(style.Width(190))
					})
				})
				setLine(theme.Space8).Style(style.Justify(style.SpaceBetween)).Children(func() {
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
					setActions().Children(func() {
						p.renderAddMachineButtons(st)
					})
				})
			}, func() {
				row(func() {
					setField(ss.MachineDraftName).Placeholder("Name (e.g. linux-box)").Key("mach-ssh-name").Label("Machine name").Style(style.Width(180))
					setField(ss.MachineDraftSSHTarget).Placeholder("user@host").Key("mach-ssh-target").Label("SSH target").Style(style.Grow(1))
				})
				row(func() {
					setField(ss.MachineDraftSSHPort).Placeholder(phoneText("22", "SSH port (22)")).Key("mach-ssh-port").Label("SSH port").Style(style.Width(120))
					setField(ss.MachineDraftRemotePort).Placeholder(phoneText("28480", "Remote port (28480)")).Key("mach-remote-port").Label("Remote port").Style(style.Width(160))
					ui.Spacer()
					setPrimaryButton("mach-save-ssh", "plus", "Add machine", func() {
						p.addSSHMachine(st)
					}).Label("Add SSH machine").Disabled(ss.HubActionBusy.Get)
				})
			})
		})
}

func (p *Pages) renderAddMachineButtons(st *state.AppState) {
	ss := p.Settings
	isBusy := func() bool {
		st.Track(state.DomainConnection)
		return ss.HubActionBusy.Get() || st.HubSwitching
	}
	opacity := ui.LiveOpacity(func() float32 {
		if isBusy() {
			return 0.45
		}
		return 1
	})

	setButton("mach-test-draft-btn", "checkmark", "Test", false, func() {
		p.testMachineDraft(st)
	}).Label("Test machine").Disabled(isBusy).Style(opacity)

	setButton("mach-save-direct", "plus", "Add", false, func() {
		p.addDirectMachine(st, false)
	}).Label("Add").Disabled(isBusy).Style(opacity)

	if st.Hubs != nil && p.phone == nil { // the phone has its own form for that
		setPrimaryButton("mach-connect-hub-btn", "bolt", "Add & use as Hub", func() {
			p.addDirectMachine(st, true)
		}).Label("Add & use as Hub").Disabled(isBusy).Style(opacity)
	}
}

func (p *Pages) testMachineDraft(st *state.AppState) {
	ss := p.Settings
	if ss.HubActionBusy.Peek() || st.HubSwitching {
		return
	}
	params := ss.machineConnectParams()
	if params.Address == "" {
		ss.setMachineStatus("Enter a machine address first.", true)
		return
	}
	ss.HubActionBusy.Set(true)
	ss.setMachineStatus("Testing connection…", false)
	finish := func(err error, info string) {
		ss.HubActionBusy.Set(false)
		if err != nil {
			ss.setMachineStatus(err.Error(), true)
			st.PushToast(state.ToastError, "Machine test failed", err.Error())
			return
		}
		ss.setMachineStatus("Reachable: "+info, false)
		st.PushToast(state.ToastSuccess, "Machine reachable", info)
	}
	describe := func(name, platform, arch, version string) string {
		info := nonEmpty(name, params.Address)
		if plat := strings.Trim(platform+"/"+arch, "/"); plat != "" {
			info += " (" + plat + ")"
		}
		if version != "" {
			info += " " + version
		}
		return info
	}

	if st.Hubs != nil && p.phone == nil { // the phone may not reach what its hub does
		var tested state.HubProfileView
		runHubOp(st, func(ctx context.Context) error {
			var err error
			tested, err = st.Hubs.TestHub(ctx, params)
			return err
		}, func(err error) {
			finish(err, describe(nonEmpty(tested.Hostname, tested.Name), tested.Platform, tested.Arch, tested.Version))
		})
		return
	}
	var res protocol.HostTestResult
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodHostTest, protocol.HostTestParams{
			Transport:   inferMachineTransport(params.Address),
			Address:     params.Address,
			Token:       params.Token,
			TokenHeader: params.TokenHeader,
		}, &res)
	}, func(err error) {
		// A machine that answers lets nobody in before its code is redeemed.
		waitsForCode := params.Token == "" && res.ProtocolVersion > 0
		if err == nil && !res.OK && !waitsForCode {
			err = fmt.Errorf("%s", nonEmpty(res.Error, "machine unreachable"))
		}
		finish(err, describe(res.Name, res.Platform, res.Arch, res.Version))
	})
}

// addDirectMachine saves a Direct / Tailscale machine. With a hub controller it
// redeems the pairing code once and saves the machine as a switchable hub that
// is also registered as a peer; activate makes it the active Hub instead.
func (p *Pages) addDirectMachine(st *state.AppState, activate bool) {
	ss := p.Settings
	if ss.HubActionBusy.Peek() || st.HubSwitching {
		return
	}
	params := ss.machineConnectParams()
	if st.Hubs == nil && params.Address == "" && params.PairingCode != "" {
		p.addDirectMachineViaHost(st, params)
		return
	}
	if params.Address == "" {
		ss.setMachineStatus("Enter a machine address first.", true)
		return
	}
	if st.Hubs == nil {
		p.addDirectMachineViaHost(st, params)
		return
	}
	if params.PairingCode == "" && params.Token == "" {
		ss.setMachineStatus("Enter a pairing code or bearer token.", true)
		return
	}
	if p.phone != nil { // whose own hubs are another list
		p.addDirectMachineViaHost(st, params)
		return
	}
	params.Activate = activate
	params.RegisterPeer = !activate

	ss.HubActionBusy.Set(true)
	ss.setMachineStatus("", false)
	ended := func() bool { return true }
	if activate {
		ended = st.AskForHubSwitch()
	}
	var added state.HubProfileView
	runHubOp(st, func(ctx context.Context) error {
		var err error
		added, err = st.Hubs.AddAndConnectHub(ctx, params)
		return err
	}, func(err error) {
		ss.HubActionBusy.Set(false)
		ended()
		if err != nil {
			ss.setMachineStatus(err.Error(), true)
			st.PushToast(state.ToastError, "Add machine failed", err.Error())
			return
		}
		name := nonEmpty(added.Name, nonEmpty(added.Hostname, params.Address))
		if activate && added.ID != "" {
			ss.DevicesFetched = false
		}
		ss.resetMachineDraft()
		st.RefreshHubs()
		st.Touch(state.DomainData, state.DomainConnection)
		if activate {
			st.PushToast(state.ToastSuccess, "Connected to Hub", name)
		} else {
			st.PushToast(state.ToastSuccess, "Machine added", name)
		}
	})
}

// addDirectMachineViaHost is the hub-controller-free path: register the
// machine on the connected daemon through host.add or host.pairRedeem.
func (p *Pages) addDirectMachineViaHost(st *state.AppState, params state.HubConnectParams) {
	ss := p.Settings
	name := nonEmpty(params.Name, nonEmpty(params.Address, "Remote machine"))
	transport := inferMachineTransport(params.Address)
	var added protocol.Host
	var redeemed protocol.HostPairRedeemResult
	pairOnly := params.PairingCode != "" && params.Token == "" && params.Address == ""
	ss.HubActionBusy.Set(true)
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		if pairOnly {
			return hub.Call(ctx, protocol.MethodHostPairRedeem, protocol.HostPairRedeemParams{Code: params.PairingCode, Label: name}, &redeemed)
		}
		return hub.Call(ctx, protocol.MethodHostAdd, protocol.HostAddParams{
			Name:        name,
			Kind:        protocol.HostKindMachine,
			Transport:   transport,
			Address:     params.Address,
			Token:       params.Token,
			TokenHeader: params.TokenHeader,
			PairCode:    params.PairingCode,
		}, &added)
	}, func(err error) {
		ss.HubActionBusy.Set(false)
		if err != nil {
			ss.setMachineStatus(err.Error(), true)
			st.PushToast(state.ToastError, "Failed to add machine", err.Error())
			return
		}
		if pairOnly {
			added = protocol.Host{
				ID: nonEmpty(redeemed.HostID, nextLocalID("host")), Name: nonEmpty(redeemed.Name, name),
				Kind: protocol.HostKindMachine, Transport: protocol.HostTransportDirect, Status: protocol.HostStatusOnline,
				HTTPURL: redeemed.HTTPURL, WSURL: redeemed.WSURL, Platform: redeemed.Platform, Arch: redeemed.Arch,
				Version: redeemed.Version, HasToken: true, Enabled: true,
			}
		} else if added.ID == "" {
			added = protocol.Host{
				ID: nextLocalID("host"), Name: name, Kind: protocol.HostKindMachine, Transport: transport,
				Address: params.Address, Status: protocol.HostStatusOnline, Enabled: true,
			}
		}
		st.UpsertHost(added)
		ss.resetMachineDraft()
		st.Touch(state.DomainData)
		st.PushToast(state.ToastSuccess, "Machine added", added.Name)
	})
}

// portOf reads a port, 0 for an empty field. What is no port is refused, with
// the field's name.
func portOf(st *state.AppState, field, text string) (int, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, true
	}
	port, err := strconv.Atoi(text)
	if err != nil || port < 1 || port > 65535 {
		st.PushToast(state.ToastWarning, fmt.Sprintf("%q is not a port", text), "The "+field+" is a number from 1 to 65535, or empty for the usual one.")
		return 0, false
	}
	return port, true
}

func (p *Pages) addSSHMachine(st *state.AppState) {
	ss := p.Settings
	if ss.HubActionBusy.Peek() {
		return
	}
	target := strings.TrimSpace(ss.MachineDraftSSHTarget.Peek())
	if target == "" {
		st.PushToast(state.ToastWarning, "SSH target required", "Enter user@host to connect via SSH.")
		return
	}
	name := nonEmpty(strings.TrimSpace(ss.MachineDraftName.Peek()), target)
	sshPort, ok := portOf(st, "SSH port", ss.MachineDraftSSHPort.Peek())
	if !ok {
		return
	}
	remPort, ok := portOf(st, "remote port", ss.MachineDraftRemotePort.Peek())
	if !ok {
		return
	}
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
	var away error
	ss.HubActionBusy.Set(true)
	hubRPC(st, 2*time.Minute, func(ctx context.Context, hub state.Backend) error { // for both calls
		if err := hub.Call(ctx, protocol.MethodHostAdd, params, &added); err != nil || added.ID == "" {
			return err
		}
		connected := added
		if away = hub.Call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: added.ID}, &connected); away == nil {
			added = connected
		} else { // It stays, and Connect tries again.
			added.Status, added.LastError = protocol.HostStatusError, away.Error()
		}
		return nil
	}, func(err error) {
		ss.HubActionBusy.Set(false)
		if err != nil {
			st.PushToast(state.ToastError, "Failed to add SSH machine", err.Error())
			return
		}
		if added.ID == "" {
			added = protocol.Host{
				ID: nextLocalID("host"), Name: name, Kind: protocol.HostKindMachine, Transport: protocol.HostTransportSSH,
				Status: protocol.HostStatusOffline, SSH: params.SSH, Enabled: true,
			}
		}
		st.UpsertHost(added)
		ss.resetMachineDraft()
		st.Touch(state.DomainData)
		if away != nil {
			st.PushToast(state.ToastWarning, added.Name+" was added, but isn't connected", away.Error())
			return
		}
		st.PushToast(state.ToastSuccess, "Machine added", added.Name)
	})
}

func (p *Pages) renderTailscaleResults(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	ui.Column().Key("mach-ts-results").
		Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
		Children(func() {
			setLine(theme.Space8).Style(style.Justify(style.SpaceBetween)).Children(func() {
				theme.BodyStrong.Apply(ui.Text(func() string {
					_ = ss.devicesRev.Get()
					if ss.TailscaleSelfDNS != "" {
						return "Tailscale peers · " + ss.TailscaleSelfDNS
					}
					return "Tailscale peers"
				})).Style(style.TextColor(style.Palette.Text))
				setActions().Children(func() {
					ui.DynamicOn(ss.TailscaleShowAll.Get, func(showAll bool) {
						toggleLbl := "Show all peers"
						if showAll {
							toggleLbl = "Pairing mode only"
						}
						setButton("mach-ts-filter-toggle", "line.3.horizontal.decrease.circle", toggleLbl, false, func() {
							ss.TailscaleShowAll.Set(!ss.TailscaleShowAll.Peek())
							ss.TailscalePairTargetID.Set("")
							ss.TailscalePairCodeDraft.Set("")
							p.discoverTailscale(st)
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
				p.renderTailscalePeer(st, pal, pr)
			})
		})
}

func (p *Pages) renderTailscalePeer(st *state.AppState, pal *ui.Memo[theme.Palette], pr protocol.TailscalePeer) {
	ss := p.Settings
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
	shown := true
	ui.OnCleanup(func() { shown = false })
	addPeerHost := func(params protocol.HostAddParams, onDone func(err error, added protocol.Host)) {
		var added protocol.Host
		hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, protocol.MethodHostAdd, params, &added)
		}, func(err error) {
			if err == nil {
				if added.ID == "" {
					added = protocol.Host{
						ID: "host-" + nonEmpty(pr.ID, peerName), Name: peerName, Kind: protocol.HostKindMachine,
						Transport: protocol.HostTransportTailscale, Status: protocol.HostStatusOnline, HasToken: params.PairCode != "",
					}
				}
				st.UpsertHost(added)
				if p.phone != nil && shown {
					ss.ShowAddMachine.Set(false) // its screen is done
				}
				ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
				st.Touch(state.DomainData)
			}
			onDone(err, added)
		})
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
				Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(phoneKit() != nil)).
				Children(func() {
					ui.Column().Style(style.Grow(1), setBeside(200), style.Gap(theme.Space2)).Children(func() {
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
							theme.Mono.Apply(ui.Text(addr)).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(phoneKit() == nil))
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
								} else {
									ss.TailscalePairTargetID.Set(peerKey)
								}
								ss.TailscalePairCodeDraft.Set("")
							}).Label("Pair " + peerName)
						})
						return
					}
					setButton("ts-add-"+peerKey, "plus", "Add", false, func() {
						addPeerHost(protocol.HostAddParams{
							Name:      peerName,
							Kind:      protocol.HostKindMachine,
							Transport: protocol.HostTransportTailscale,
							Address:   addr,
							HTTPURL:   pr.HTTPURL,
							WSURL:     pr.WSURL,
						}, func(err error, added protocol.Host) {
							if err != nil {
								st.PushToast(state.ToastError, "Failed to add peer", err.Error())
								return
							}
							st.PushToast(state.ToastSuccess, "Machine added", added.Name)
						})
					}).Label("Add " + peerName)
				})
			ui.Show(isPairingOpen, func() {
				setForget(ss.TailscalePairCodeDraft)
				setLine(theme.Space8).Key("ts-pair-inline-" + peerKey).Children(func() {
					setField(ss.TailscalePairCodeDraft).
						Placeholder("NOVA-XXXX-XXXX").
						Key("ts-pair-code-" + peerKey).
						Label("Pairing code for " + peerName).
						Style(style.Grow(1))
					ui.DynamicOn(func() bool { return ss.TailscalePairingBusyID.Get() == peerKey }, func(busy bool) {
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
							done := func(err error, name string) {
								// By now the form may be open for another peer.
								if ss.TailscalePairingBusyID.Peek() == peerKey {
									ss.TailscalePairingBusyID.Set("")
								}
								if err != nil {
									st.PushToast(state.ToastError, "Pairing failed", err.Error())
									return
								}
								if ss.TailscalePairTargetID.Peek() == peerKey {
									ss.TailscalePairTargetID.Set("")
									ss.TailscalePairCodeDraft.Set("")
								}
								st.PushToast(state.ToastSuccess, "Machine paired", name)
							}
							if st.Hubs == nil || st.IsRemoteHub() {
								addPeerHost(protocol.HostAddParams{
									Name:      peerName,
									Kind:      protocol.HostKindMachine,
									Transport: protocol.HostTransportTailscale,
									Address:   nonEmpty(pr.HTTPURL, addr),
									HTTPURL:   pr.HTTPURL,
									WSURL:     pr.WSURL,
									PairCode:  code,
								}, func(err error, added protocol.Host) { done(err, added.Name) })
								return
							}
							params := state.HubConnectParams{
								Name:         peerName,
								Address:      nonEmpty(pr.HTTPURL, addr),
								PairingCode:  code,
								Transport:    protocol.HostTransportTailscale,
								RegisterPeer: true,
							}
							var added state.HubProfileView
							runHubOp(st, func(ctx context.Context) error {
								var err error
								added, err = st.Hubs.AddAndConnectHub(ctx, params)
								return err
							}, func(err error) {
								if err == nil {
									st.RefreshHubs()
									ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
									st.Touch(state.DomainData, state.DomainConnection)
								}
								done(err, nonEmpty(added.Name, peerName))
							})
						}).Label("Connect " + peerName)
						if busy {
							connBtn.Disabled(true).Style(ui.LiveOpacity(0.45))
						}
					})
				})
			})
		})
}
