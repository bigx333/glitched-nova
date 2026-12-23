package pages

import (
	"context"
	"fmt"
	"slices"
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
}

var sandboxSizeOrder = []string{"small", "default", "large", "xlarge"}

func defaultSandboxProviderMeta(id protocol.SandboxProviderID) protocol.SandboxProviderInfo {
	switch id {
	case protocol.SandboxProviderBoat:
		return protocol.SandboxProviderInfo{
			ID:          protocol.SandboxProviderBoat,
			Name:        "boat.dev",
			Description: "Full-root Ubuntu cloud VMs with Boat OAuth sign-in, persistent snapshots, fork, desktop & browser streams, and warm stop/resume.",
			DocsURL:     "https://docs.boat.dev",
			Available:   true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     false,
				SupportsBaseURL:    true,
				SupportsStopResume: true,
				SupportsSnapshots:  true,
				SupportsFork:       true,
				SupportsSSH:        true,
				SupportsPortProxy:  true,
				SupportsDesktopURL: true,
				SupportsBrowserURL: true,
				SupportsOAuth:      true,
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

	// Honor quick-navigation shortcut from Home ("+ New boat.dev sandbox…"), hub-switch cleanup, and initial fetches outside view body.
	ui.Watch(func() uint64 {
		return st.Track(state.DomainNav, state.DomainData, state.DomainConnection)
	}, func(_, _ uint64) {
		if ss.boatOAuthEpochValid && ss.boatOAuthEpoch != st.HubEpoch() {
			ss.boatOAuthFlowID++
			if ss.boatOAuthLocalListener != nil {
				ss.boatOAuthLocalListener.stop()
				ss.boatOAuthLocalListener = nil
			}
			ss.boatOAuthEpochValid = false
			ss.boatOAuthServerFlowID = 0
			ss.boatOAuthPinnedCall = nil
			ss.BoatOAuthAuthURL.Set("")
			ss.BoatOAuthUserCode.Set("")
			ss.BoatOAuthStatusErr.Set("")
			ss.BoatOAuthBusy.Set(false)
		} else if ss.boatOAuthLocalListener != nil && ss.boatOAuthLocalListener.epoch != st.HubEpoch() {
			ss.boatOAuthFlowID++
			ss.boatOAuthLocalListener.stop()
			ss.boatOAuthLocalListener = nil
			ss.boatOAuthServerFlowID = 0
			ss.boatOAuthPinnedCall = nil
			ss.BoatOAuthAuthURL.Set("")
			ss.BoatOAuthUserCode.Set("")
			ss.BoatOAuthStatusErr.Set("")
			ss.BoatOAuthBusy.Set(false)
		}
		if ss.BoatOAuthUserCode.Peek() != "" {
			var boatProv *protocol.SandboxProviderInfo
			for i := range st.SandboxProviders {
				if st.SandboxProviders[i].ID == protocol.SandboxProviderBoat {
					boatProv = &st.SandboxProviders[i]
					break
				}
			}
			if boatProv != nil && boatProv.Credentials.Configured {
				ss.boatOAuthEpochValid = false
				ss.boatOAuthServerFlowID = 0
				ss.boatOAuthPinnedCall = nil
				ss.BoatOAuthUserCode.Set("")
				ss.BoatOAuthAuthURL.Set("")
				ss.BoatOAuthStatusErr.Set("")
				ss.BoatOAuthBusy.Set(false)
				ident := nonEmpty(boatProv.Credentials.MaskedHint, nonEmpty(boatProv.Credentials.AccountEmail, boatProv.Credentials.AccountLogin))
				st.PushToast(state.ToastSuccess, "Connected to boat.dev", ident)
			} else if boatProv != nil && ss.boatOAuthServerFlowID != 0 && boatProv.Credentials.OAuthFlowID > ss.boatOAuthServerFlowID {
				ss.boatOAuthEpochValid = false
				ss.boatOAuthServerFlowID = 0
				ss.boatOAuthPinnedCall = nil
				ss.BoatOAuthUserCode.Set("")
				ss.BoatOAuthAuthURL.Set("")
				ss.BoatOAuthStatusErr.Set("A newer Boat sign-in replaced this code. Click Sign in with Boat if you still need to connect.")
				ss.BoatOAuthBusy.Set(false)
			} else if boatProv != nil && !boatProv.Credentials.OAuthPending && boatProv.Credentials.OAuthError != "" &&
				(ss.boatOAuthServerFlowID == 0 || boatProv.Credentials.OAuthFlowID == ss.boatOAuthServerFlowID) {
				ss.boatOAuthEpochValid = false
				ss.boatOAuthServerFlowID = 0
				ss.boatOAuthPinnedCall = nil
				ss.BoatOAuthUserCode.Set("")
				ss.BoatOAuthAuthURL.Set("")
				ss.BoatOAuthStatusErr.Set(boatProv.Credentials.OAuthError)
				ss.BoatOAuthBusy.Set(false)
			}
		}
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

	p.renderMachinesCard(st, q, pal)
	p.renderHubSettingsCard(st, q, pal)
	p.renderSandboxProvidersCard(st, q, pal)
	p.renderManagedSandboxesCard(st, q, pal)
}

// renderHubSettingsCard edits machine settings of whichever novad is the active Hub.
func (p *Pages) renderHubSettingsCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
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
		return "Active hub settings"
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
		settingRowItem(
			"dev-sandbox-git-creds",
			"Forward GitHub credentials to sandboxes",
			"Pass your hub gh login and git identity into managed sandboxes for clone, push, fetch, commit, and gh CLI (env only, never written to disk).",
			"github git credentials token gh sandbox clone push identity",
			q,
			pal,
			func() {
				prefSwitch(st, "set-dev-sandbox-git-creds", "Forward GitHub credentials to sandboxes", func() bool { return st.Preferences.SandboxGitCredentialsEnabled() }, func(v bool) {
					st.Preferences.SandboxGitCredentials = &v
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
										} else if prov.Credentials.Revoked {
											theme.TonalChip(theme.ToneDanger, "Revoked")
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
						c := ui.Current()
						draft := ss.draftForSandboxProvider(pid, curProv().Credentials.BaseURL)
						ui.Column().Key("sb-prov-form-"+string(pid)).
							Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16, theme.Space16, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
							Children(func() {
								if pid == protocol.SandboxProviderBoat {
									isBoatConnected := func() bool {
										prov := curProv()
										return prov.Credentials.Configured && prov.Credentials.AuthMethod == "oauth"
									}
									ui.Column().Key("sb-boat-oauth-box").
										Style(style.Width(style.Fill), style.Gap(theme.Space8)).
										Children(func() {
											ui.Dynamic(func() {
												prov := curProv()
												oauthConnected := prov.Credentials.Configured && prov.Credentials.AuthMethod == "oauth"
												oauthBusy := ss.BoatOAuthBusy.Get()
												pendingCode := ss.BoatOAuthUserCode.Get()

												ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
													ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(theme.Space4)).Children(func() {
														theme.BodyStrong.Apply(ui.Text("Boat.dev account")).Style(style.TextColor(style.Palette.Text))
														subText := "Enter your boat.dev email, sign in via your browser, and enter the 6-digit agent code. Works on local and remote hubs with no OAuth app setup."
														if oauthConnected {
															ident := nonEmpty(prov.Credentials.AccountEmail, nonEmpty(prov.Credentials.AccountLogin, prov.Credentials.MaskedHint))
															if ident != "" {
																subText = "Connected as " + ident + " on active hub. Boat bills your account directly."
															} else {
																subText = "Connected via Boat on active hub. Boat bills your account directly."
															}
														} else if prov.Credentials.Revoked {
															subText = "Boat disconnected Nova from your account. Sign in again to resume sandboxes."
														}
														theme.Small.Apply(ui.Text(subText)).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
													})

													if oauthConnected {
														ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
															setButton("sb-test-key-"+string(pid), "checkmark", "Test", false, func() {
																var status protocol.SandboxCredentialStatus
																extra := map[string]string{}
																if org := strings.TrimSpace(draft.Org.Peek()); org != "" {
																	extra["org"] = org
																}
																runRPC(st, func(ctx context.Context) error {
																	return st.Backend.Call(ctx, protocol.MethodSandboxTestCredentials, protocol.SandboxTestCredentialsParams{
																		ProviderID: pid,
																		BaseURL:    strings.TrimSpace(draft.BaseURL.Peek()),
																		Extra:      extra,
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
																		st.PushToast(state.ToastError, dispName+" session invalid", nonEmpty(status.Error, "Validation failed"))
																	} else {
																		st.PushToast(state.ToastSuccess, dispName+" connected", nonEmpty(status.MaskedHint, "Boat session verified"))
																	}
																})
															}).Label("Test " + dispName)

															setButton("sb-boat-oauth-disconnect", "xmark", "Disconnect Boat", true, func() {
																if ss.BoatOAuthBusy.Peek() {
																	return
																}
																if ss.boatOAuthLocalListener != nil {
																	ss.boatOAuthLocalListener.stop()
																	ss.boatOAuthLocalListener = nil
																}
																ss.boatOAuthFlowID++
																flowID := ss.boatOAuthFlowID
																startEpoch := st.HubEpoch()
																ss.boatOAuthEpoch = startEpoch
																ss.boatOAuthEpochValid = true
																pinnedCall := pinBackendCall(st.Backend)
																ss.boatOAuthPinnedCall = pinnedCall
																ss.BoatOAuthBusy.Set(true)
																runRPC(st, func(ctx context.Context) error {
																	return pinnedCall(ctx, protocol.MethodSandboxOAuthDisconnect, protocol.SandboxOAuthDisconnectParams{
																		ProviderID: protocol.SandboxProviderBoat,
																	}, nil)
																}, func(err error) {
																	if st.HubEpoch() != startEpoch || ss.boatOAuthFlowID != flowID {
																		return
																	}
																	ss.BoatOAuthBusy.Set(false)
																	ss.boatOAuthEpochValid = false
																	ss.boatOAuthPinnedCall = nil
																	if err != nil {
																		ss.BoatOAuthStatusErr.Set(err.Error())
																		st.PushToast(state.ToastError, "Disconnect failed", err.Error())
																		return
																	}
																	ss.BoatOAuthAuthURL.Set("")
																	ss.BoatOAuthUserCode.Set("")
																	ss.BoatOAuthStatusErr.Set("")
																	updateSandboxProviderCredStatus(st, protocol.SandboxProviderBoat, protocol.SandboxCredentialStatus{Configured: false, Source: "none"})
																	ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
																	st.Touch(state.DomainData)
																	st.PushToast(state.ToastInfo, "Boat disconnected", "Boat tokens revoked")
																})
															}).Label("Disconnect Boat")
														})
													} else {
														signLbl := "Sign in with Boat"
														if oauthBusy {
															signLbl = "Starting…"
														} else if prov.Credentials.Revoked {
															signLbl = "Connect again"
														} else if pendingCode != "" {
															signLbl = "New code"
														}
														setPrimaryButton("sb-boat-oauth-start", "person.badge.key", signLbl, func() {
															if ss.BoatOAuthBusy.Peek() {
																return
															}
															explicitClientID := strings.TrimSpace(ss.BoatOAuthClientID.Peek())
															email := strings.TrimSpace(ss.BoatOAuthEmail.Peek())
															accountEmail := strings.TrimSpace(prov.Credentials.AccountEmail)
															baseURL := strings.TrimSpace(draft.BaseURL.Peek())
															org := strings.TrimSpace(draft.Org.Peek())
															bindLocal := st.Window() != nil

															ss.boatOAuthFlowID++
															flowID := ss.boatOAuthFlowID
															startEpoch := st.HubEpoch()
															ss.boatOAuthEpoch = startEpoch
															ss.boatOAuthEpochValid = true
															ss.boatOAuthServerFlowID = 0
															pinnedCall := pinBackendCall(st.Backend)
															ss.boatOAuthPinnedCall = pinnedCall
															ss.BoatOAuthBusy.Set(true)
															ss.BoatOAuthUserCode.Set("")
															ss.BoatOAuthAuthURL.Set("")
															ss.BoatOAuthStatusErr.Set("")
															if ss.boatOAuthLocalListener != nil {
																ss.boatOAuthLocalListener.stop()
																ss.boatOAuthLocalListener = nil
															}

															var (
																res           protocol.SandboxOAuthStatusResult
																resolvedEmail string
																startedLn     *boatLocalOAuthListener
															)
															runRPC(st, func(ctx context.Context) error {
																var mode, redirectURI string
																var perr error
																mode, resolvedEmail, redirectURI, startedLn, perr = prepareBoatDesktopOAuthStart(
																	ctx, st, ss, startEpoch, flowID, pinnedCall,
																	explicitClientID, email, accountEmail, bindLocal,
																)
																if perr != nil {
																	return perr
																}
																err := pinnedCall(ctx, protocol.MethodSandboxOAuthStart, protocol.SandboxOAuthStartParams{
																	ProviderID:  protocol.SandboxProviderBoat,
																	Mode:        mode,
																	Email:       resolvedEmail,
																	ClientID:    explicitClientID,
																	BaseURL:     baseURL,
																	Org:         org,
																	RedirectURI: redirectURI,
																}, &res)
																if err != nil && startedLn != nil {
																	startedLn.stop()
																	startedLn = nil
																}
																return err
															}, func(err error) {
																if st.HubEpoch() != startEpoch || ss.boatOAuthFlowID != flowID {
																	if startedLn != nil {
																		startedLn.stop()
																	}
																	if ss.boatOAuthLocalListener != nil && ss.boatOAuthLocalListener.flowID == flowID {
																		ss.boatOAuthLocalListener.stop()
																		ss.boatOAuthLocalListener = nil
																	}
																	if ss.boatOAuthFlowID == flowID {
																		ss.BoatOAuthBusy.Set(false)
																		ss.boatOAuthEpochValid = false
																		ss.boatOAuthPinnedCall = nil
																		ss.BoatOAuthAuthURL.Set("")
																		ss.BoatOAuthUserCode.Set("")
																	}
																	return
																}
																ss.BoatOAuthBusy.Set(false)
																if err != nil {
																	if startedLn != nil {
																		startedLn.stop()
																	}
																	if ss.boatOAuthLocalListener != nil && ss.boatOAuthLocalListener.flowID == flowID {
																		ss.boatOAuthLocalListener.stop()
																		ss.boatOAuthLocalListener = nil
																	}
																	ss.boatOAuthEpochValid = false
																	ss.boatOAuthPinnedCall = nil
																	ss.BoatOAuthStatusErr.Set(err.Error())
																	st.PushToast(state.ToastError, "Boat sign-in unavailable", err.Error())
																	return
																}
																if startedLn != nil {
																	ss.boatOAuthLocalListener = startedLn
																}
																if resolvedEmail != "" && strings.TrimSpace(ss.BoatOAuthEmail.Peek()) == "" {
																	ss.BoatOAuthEmail.Set(resolvedEmail)
																}
																// Match terminal provider updates to the server flow ID returned by oauthStart
																// so a stale OAuthError from an earlier attempt never suppresses this code.
																for i := range st.SandboxProviders {
																	if st.SandboxProviders[i].ID == protocol.SandboxProviderBoat {
																		cred := st.SandboxProviders[i].Credentials
																		if cred.Configured {
																			ss.boatOAuthEpochValid = false
																			ss.boatOAuthServerFlowID = 0
																			ss.boatOAuthPinnedCall = nil
																			return
																		}
																		if res.FlowID != 0 && cred.OAuthFlowID > res.FlowID {
																			ss.boatOAuthEpochValid = false
																			ss.boatOAuthServerFlowID = 0
																			ss.boatOAuthPinnedCall = nil
																			ss.BoatOAuthStatusErr.Set("A newer Boat sign-in replaced this code. Click Sign in with Boat if you still need to connect.")
																			return
																		}
																		if !cred.OAuthPending && cred.OAuthError != "" &&
																			(res.FlowID == 0 || cred.OAuthFlowID == res.FlowID) {
																			ss.boatOAuthEpochValid = false
																			ss.boatOAuthServerFlowID = 0
																			ss.boatOAuthPinnedCall = nil
																			ss.BoatOAuthStatusErr.Set(cred.OAuthError)
																			return
																		}
																		break
																	}
																}
																ss.boatOAuthServerFlowID = res.FlowID
																authURL := nonEmpty(res.VerificationURI, res.AuthURL)
																if res.UserCode != "" {
																	ss.BoatOAuthUserCode.Set(res.UserCode)
																	ss.BoatOAuthAuthURL.Set(authURL)
																	if authURL != "" {
																		c.OpenURL(authURL)
																	}
																	st.PushToast(state.ToastInfo, "Continue in browser", "Sign in to boat.dev, then enter agent code "+formatBoatUserCode(res.UserCode))
																	return
																}
																if authURL != "" {
																	ss.BoatOAuthAuthURL.Set(authURL)
																	c.OpenURL(authURL)
																	st.PushToast(state.ToastInfo, "Continue in browser", "Finish signing in to boat.dev in your browser")
																}
															})
														}).Label("Sign in with Boat")
													}
												})
											})

											// Keep the email input mounted outside volatile ui.Dynamic blocks so
											// typing never loses focus when background daemon events arrive.
											ui.Show(func() bool { return !isBoatConnected() }, func() {
												ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
													setField(ss.BoatOAuthEmail).
														Placeholder("Boat.dev email (you@example.com)").
														Key("sb-boat-oauth-email").
														Label("Boat.dev email").
														Style(style.Grow(1))
												})
											})

											ui.Dynamic(func() {
												if isBoatConnected() {
													return
												}
												pendingURL := ss.BoatOAuthAuthURL.Get()
												pendingCode := ss.BoatOAuthUserCode.Get()
												statusErr := ss.BoatOAuthStatusErr.Get()

												if pendingCode != "" {
													formattedCode := formatBoatUserCode(pendingCode)
													ui.Column().Key("sb-boat-claim-pending").
														Style(
															style.Width(style.Fill),
															style.Padding(theme.Space12),
															style.Radius(theme.CardRadius),
															style.Background(func() style.Color { return pal.Get().Surface }),
															style.BorderWidth(theme.HairlineWidth),
															style.BorderColor(func() style.Color { return pal.Get().Border }),
															style.Gap(theme.Space8),
														).
														Children(func() {
															ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
																theme.Body.Apply(ui.Text("1. Sign in to boat.dev in your browser (GitHub, Google, or email).")).
																	Style(style.TextColor(style.Palette.Text))
																if pendingURL != "" {
																	setButton("sb-boat-oauth-reopen", "arrow.up.right.square", "Open sign-in page", false, func() {
																		c.OpenURL(pendingURL)
																	})
																}
															})
															ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
																ui.Column().Style(style.Gap(theme.Space2)).Children(func() {
																	theme.Small.Apply(ui.Text("2. Once signed in, enter this agent code on the Boat claim page:")).
																		Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
																	theme.Heading.Apply(ui.Text(formattedCode)).
																		Style(style.TextColor(func() style.Color { return pal.Get().Tone(theme.ToneAccent).Ink }), style.Font("monospace"))
																})
																setButton("sb-boat-copy-code", "doc.on.doc", "Copy code", false, func() {
																	c.Clipboard().SetText(pendingCode)
																	st.PushToast(state.ToastInfo, "Agent code copied", formattedCode)
																}).Label("Copy Boat code")
															})
															ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
																ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
																	theme.Activity(14, true)
																	theme.Small.Apply(ui.Text("Waiting for approval on boat.dev…")).
																		Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
																})
																setButton("sb-boat-cancel-claim", "xmark", "Cancel", false, func() {
																	cancelCall := ss.boatOAuthPinnedCall
																	ss.boatOAuthFlowID++
																	ss.boatOAuthEpochValid = false
																	ss.boatOAuthServerFlowID = 0
																	ss.boatOAuthPinnedCall = nil
																	ss.BoatOAuthBusy.Set(false)
																	ss.BoatOAuthUserCode.Set("")
																	ss.BoatOAuthAuthURL.Set("")
																	ss.BoatOAuthStatusErr.Set("")
																	if cancelCall == nil {
																		return
																	}
																	runRPC(st, func(ctx context.Context) error {
																		return cancelCall(ctx, protocol.MethodSandboxOAuthDisconnect, protocol.SandboxOAuthDisconnectParams{
																			ProviderID: protocol.SandboxProviderBoat,
																		}, nil)
																	}, nil)
																}).Label("Cancel Boat sign-in")
															})
														})
												} else if pendingURL != "" {
													ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).Children(func() {
														theme.Small.Apply(ui.Text("Waiting for browser sign-in to complete…")).
															Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
														setButton("sb-boat-oauth-reopen", "arrow.up.right.square", "Open sign-in link", false, func() {
															c.OpenURL(pendingURL)
														})
													})
												}

												if statusErr != "" {
													theme.Small.Apply(ui.Text(statusErr)).
														Style(style.TextColor(func() style.Color { return pal.Get().Danger }))
												}
											})

											ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center), style.Wrap(true)).Children(func() {
												setField(draft.Org).
													Placeholder("Organization wallet (optional)").
													Key("sb-org-"+string(pid)).
													Label(dispName+" organization").
													Style(style.Width(180))
												setField(draft.BaseURL).
													Placeholder("Custom base URL (optional)").
													Key("sb-url-"+string(pid)).
													Label(dispName+" base URL").
													Style(style.Grow(1), style.MinWidth(180))
												ui.Show(func() bool { return !isBoatConnected() }, func() {
													setField(ss.BoatOAuthClientID).
														Placeholder("OAuth Client ID (optional)").
														Key("sb-boat-oauth-client-id").
														Label("Boat OAuth Client ID").
														Style(style.Width(200))
												})
												setButton("sb-save-opts-"+string(pid), "checkmark", "Save", false, func() {
													var status protocol.SandboxCredentialStatus
													extra := map[string]string{}
													if org := strings.TrimSpace(draft.Org.Peek()); org != "" {
														extra["org"] = org
													}
													if cid := strings.TrimSpace(ss.BoatOAuthClientID.Peek()); cid != "" {
														extra["oauth_client_id"] = cid
													}
													runRPC(st, func(ctx context.Context) error {
														return st.Backend.Call(ctx, protocol.MethodSandboxSetCredentials, protocol.SandboxSetCredentialsParams{
															ProviderID: pid,
															BaseURL:    strings.TrimSpace(draft.BaseURL.Peek()),
															Extra:      extra,
														}, &status)
													}, func(err error) {
														if err != nil {
															st.PushToast(state.ToastError, "Save failed", err.Error())
															return
														}
														updateSandboxProviderCredStatus(st, pid, status)
														ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
														st.Touch(state.DomainData)
														st.PushToast(state.ToastSuccess, "Boat settings saved", dispName)
													})
												}).Label("Save " + dispName + " settings")
											})
										})
									return
								}
								if sp.Capabilities.RequiresAPIKey {
									setField(draft.APIKey).
										Password(true).
										Placeholder("API key (stored in 0600 secrets file)").
										Key("sb-key-"+string(pid)).
										Label(dispName+" API key").
										Style(style.Width(style.Fill))
								}
								ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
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

					ui.Column().Key("sb-row-"+sbID).
						Style(
							style.Width(style.Fill),
							style.Padding(theme.Space12, theme.Space16),
							style.Gap(theme.Space8),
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

								ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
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
								c := ui.Current()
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
								streamBusyKey := ss.SandboxStreamBusy.Get()
								actionParams := protocol.SandboxActionParams{
									ProviderID: sbProv,
									SandboxID:  sbID,
									HostID:     sbHostID,
								}
								openBoatStream := func(surface, label string) {
									busyKey := sbID + ":" + surface
									if ss.SandboxStreamBusy.Peek() == busyKey {
										return
									}
									ss.SandboxStreamBusy.Set(busyKey)
									var res protocol.SandboxStreamURLResult
									runRPCWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodSandboxStreamURL, protocol.SandboxStreamURLParams{
											ProviderID: sbProv,
											SandboxID:  sbID,
											HostID:     sbHostID,
											Surface:    surface,
										}, &res)
									}, func(err error) {
										if ss.SandboxStreamBusy.Peek() == busyKey {
											ss.SandboxStreamBusy.Set("")
										}
										if err != nil {
											st.PushToast(state.ToastError, label+" preview failed", err.Error())
											return
										}
										if strings.TrimSpace(res.URL) != "" {
											c.OpenURL(res.URL)
											st.PushToast(state.ToastInfo, label+" opened", sbName)
										}
									})
								}

								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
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

									if sbProv == protocol.SandboxProviderBoat {
										deskLbl := "Desktop"
										if streamBusyKey == sbID+":desktop" {
											deskLbl = "Opening…"
										}
										setButton("sb-desktop-"+sbID, "macwindow", deskLbl, false, func() {
											openBoatStream("desktop", "Desktop")
										}).Label("Desktop " + sbName)

										browserLbl := "Browser"
										if streamBusyKey == sbID+":browser" {
											browserLbl = "Opening…"
										}
										setButton("sb-browser-"+sbID, "globe", browserLbl, false, func() {
											openBoatStream("browser", "Browser")
										}).Label("Browser " + sbName)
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
							if provID == protocol.SandboxProviderBoat {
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

func formatBoatUserCode(code string) string {
	c := strings.TrimSpace(code)
	if len(c) == 6 {
		return c[:3] + " " + c[3:]
	}
	return c
}
