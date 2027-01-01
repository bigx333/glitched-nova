package pages

import (
	"context"
	"errors"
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
	protocol.SandboxProviderInstaBox,
	protocol.SandboxProviderDocker,
}

// Keep the choices short enough for a phone. The provider's label gives the
// CPU and memory for the selected size.
func sandboxSizePicker(idx *ui.Signal[int], sizes []protocol.SandboxSizeSpec) ui.Element {
	ids := make([]string, len(sizes))
	for i, size := range sizes {
		ids[i] = size.ID
	}
	var picker ui.Element
	col := ui.Column().Style(style.Gap(theme.Space4))
	if phoneKit() != nil {
		col.Style(style.Width(style.Fill))
	}
	col.Children(func() {
		picker = setSegmented(idx, ids...)
		theme.Small.Apply(ui.Text(func() string {
			if i := idx.Get(); i >= 0 && i < len(sizes) {
				return sizes[i].Label
			}
			return ""
		})).Style(style.TextColor(style.Palette.TextMuted))
	})
	return picker
}

func sandboxSizeIndex(prefs protocol.AppPreferences, sp protocol.SandboxProviderInfo) int {
	id := prefs.PreferredSandboxSize(sp)
	return slices.IndexFunc(sp.Capabilities.Sizes, func(s protocol.SandboxSizeSpec) bool {
		return s.ID == id || id == "" && s.Default
	})
}

func sameSandboxSizes(a, b protocol.SandboxProviderInfo) bool {
	return a.ID == b.ID && slices.Equal(a.Capabilities.Sizes, b.Capabilities.Sizes)
}

func defaultSandboxProviderMeta(id protocol.SandboxProviderID) protocol.SandboxProviderInfo {
	switch id {
	case protocol.SandboxProviderBoat:
		return protocol.SandboxProviderInfo{
			ID:          protocol.SandboxProviderBoat,
			Name:        "boat.dev",
			Description: "Run Ubuntu sandboxes in the cloud with your boat.dev account.",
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
	case protocol.SandboxProviderInstaBox:
		return protocol.SandboxProviderInfo{
			ID:          protocol.SandboxProviderInstaBox,
			Name:        "InstaBox",
			Description: "Run Linux machines in the cloud with an API key of your InstaBox workspace.",
			DocsURL:     "https://instabox.sh/docs",
			Available:   true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     true,
				SupportsStopResume: true,
				SupportsFork:       true,
				SupportsPortProxy:  true,
				SupportsDesktopURL: true,
				SupportsBrowserURL: true,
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
	case protocol.SandboxProviderInstaBox:
		return "InstaBox"
	case protocol.SandboxProviderDocker:
		return "Docker / OrbStack"
	default:
		if strings.TrimSpace(fallback) != "" {
			return strings.TrimSpace(fallback)
		}
		return string(id)
	}
}

// sandboxCapabilities says what a provider can do, as the hub told.
func sandboxCapabilities(st *state.AppState, id protocol.SandboxProviderID) protocol.SandboxCapabilities {
	for _, sp := range mergedSandboxProviders(st) {
		if sp.ID == id {
			return sp.Capabilities
		}
	}
	return protocol.SandboxCapabilities{}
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
		provRes protocol.SandboxProvidersResult
		hasProv bool
	)
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		if err := hub.Call(ctx, protocol.MethodSandboxProviders, nil, &provRes); err == nil {
			hasProv = true
		}
		return nil
	}, func(_ error) {
		if hasProv && (len(provRes.Providers) > 0 || force) {
			st.SandboxProviders = provRes.Providers
		}
		st.LoadMachines(force, func() {
			ss.DevicesLoading = false
			ss.DevicesFetched = true
			ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
		})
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
	ss := p.Settings
	if ss.HostTestResults == nil {
		ss.HostTestResults = make(map[string]protocol.HostTestResult)
	}

	// A hub change can unmount Settings before the data watcher runs.
	ui.OnCleanup(func() {
		if ss.boatOAuthEpoch != st.HubEpoch() {
			ss.syncBoatSignIn(st)
		}
	})

	// Honor quick-navigation shortcut from Home ("+ New boat.dev sandbox…"), hub-switch cleanup, and initial fetches outside view body.
	ui.Watch(func() uint64 {
		return st.Track(state.DomainNav, state.DomainData, state.DomainConnection)
	}, func(_, _ uint64) {
		ss.syncBoatSignIn(st)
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
	p.renderDeletedMachinesCard(st, q, pal)
}

// renderHubSettingsCard edits machine settings of whichever novad is the active Hub.
func (p *Pages) renderHubSettingsCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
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
		theme.Small.Apply(ui.Text("The machine that the hub runs on. Threads can run on it directly.")).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.Padding(0, theme.Space4, theme.Space4, theme.Space4))
	})

	const sleepAuto = -1 // no time is chosen
	sandboxSleepPresets := []int{sleepAuto, 0, 5, 15, 30, 60}
	sandboxSleepSig := prefIntSignal(st, func() int {
		if !st.Preferences.SandboxAutoSleepChosen() {
			return 0
		}
		return slices.Index(sandboxSleepPresets, st.Preferences.EffectiveSandboxAutoSleepMinutes())
	})
	crewVMPresets := []int{5, 10, 20, 40}
	crewVMSig := prefIntSignal(st, func() int {
		return slices.Index(crewVMPresets, st.Preferences.EffectiveCrewVMLimit())
	})
	crewProviders := append([]protocol.SandboxProviderID{""}, canonicalSandboxOrder...)
	crewProviderLabels := []string{"Automatic"}
	for _, id := range canonicalSandboxOrder {
		crewProviderLabels = append(crewProviderLabels, protocol.SandboxProviderShortName(id))
	}
	var automatic []string
	for _, id := range protocol.AutomaticCrewProviders {
		automatic = append(automatic, protocol.SandboxProviderShortName(id))
	}
	crewProviderSig := prefIntSignal(st, func() int {
		return slices.Index(crewProviders, st.Preferences.CrewSandboxProvider)
	})
	clone := newPrefDraft(st, func() string { return st.Preferences.CloneFolder })
	worktree := newPrefDraft(st, func() string { return st.Preferences.WorktreeFolder })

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
			"dev-sandbox-auto-sleep",
			"Sandbox auto-sleep",
			fmt.Sprintf("Sleep idle Docker, Boat and InstaBox sandboxes (including Captains) when no runs or terminals are active. They wake automatically when messaged. Auto: %d min, on boat.dev %d min, or %d while few starts are left.",
				protocol.DefaultSandboxAutoSleepMinutes, protocol.CountedStartsAutoSleepMinutes, protocol.FewStartsAutoSleepMinutes),
			"sandbox docker boat instabox auto sleep idle vm container captain wake",
			q,
			pal,
			func() {
				setSegmented(sandboxSleepSig, "Auto", "Off", "5 min", "15 min", "30 min", "60 min").
					Key("set-sandbox-auto-sleep").
					Label("Sandbox auto-sleep").
					OnChange(func() {
						idx := sandboxSleepSig.Peek()
						if idx >= 0 && idx < len(sandboxSleepPresets) {
							var chosen *int
							if mins := sandboxSleepPresets[idx]; mins != sleepAuto {
								chosen = &mins
							}
							st.Preferences.SandboxAutoSleepMinutes, st.Preferences.DockerAutoSleepMinutes = chosen, nil
							st.Touch(state.DomainData)
							// An ordinary save leaves out what is nil, and so would keep the old time.
							st.SavePreferencesPatch(map[string]any{"sandboxAutoSleepMinutes": chosen, "dockerAutoSleepMinutes": nil}, nil)
						}
					})
			},
		)
		ui.Show(func() bool {
			st.Track(state.DomainData)
			mins := st.Preferences.EffectiveSandboxAutoSleepMinutes()
			return ss.sandboxAccounts.Get()[boatID].FewStarts() && st.Preferences.SandboxAutoSleepChosen() && mins > 0 && mins < protocol.FewStartsAutoSleepMinutes
		}, func() {
			theme.Small.Apply(ui.Text(func() string {
				a := ss.sandboxAccounts.Get()[boatID]
				return fmt.Sprintf("Only %d of %d boat.dev starts are left today. A longer time, or Auto, would save some.", a.StartsLeft, a.StartsPerDay)
			})).Key("set-sandbox-few-starts").
				Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.TextColor(func() style.Color { return pal.Get().Tone(theme.ToneWarning).Ink }))
		})
		settingRowItem(
			"dev-crew-vm-limit",
			"Crew VM limit",
			"How many crew VMs the hub may keep running at once. Crew threads that share a VM count once.",
			"crew captain vm sandbox limit maximum boat instabox docker",
			q,
			pal,
			func() {
				setSegmented(crewVMSig, "5", "10", "20", "40").
					Key("set-crew-vm-limit").
					Label("Crew VM limit").
					OnChange(func() {
						if i := crewVMSig.Peek(); i >= 0 && i < len(crewVMPresets) {
							st.Preferences.CrewVMLimit = crewVMPresets[i]
							persistPrefs(st)
						}
					})
			},
		)
		ui.Show(func() bool {
			st.Track(state.DomainConnection, state.DomainData)
			return st.DaemonInfo != nil && slices.Contains(st.DaemonInfo.Capabilities, protocol.CapabilityCrewSandboxProvider)
		}, func() {
			settingRowItem(
				"dev-crew-provider",
				"New crew machines",
				"Which provider makes the VM of a new crew thread. If the one you choose refuses, Nova says so and doesn't use another. Automatic takes the first of these that is set up and has room for a new machine: "+strings.Join(automatic, ", ")+".",
				"crew vm sandbox provider automatic boat instabox docker",
				q,
				pal,
				func() {
					setSegmented(crewProviderSig, crewProviderLabels...).
						Key("set-crew-provider").
						Label("New crew machines").
						OnChange(func() {
							if i := crewProviderSig.Peek(); i >= 0 && i < len(crewProviders) {
								st.SaveCrewSandboxProvider(crewProviders[i], func(err error) {
									if err != nil {
										crewProviderSig.Set(slices.Index(crewProviders, st.Preferences.CrewSandboxProvider))
									}
								})
							}
						})
				},
			)
		})
		settingRowItem(
			"dev-sandbox-git-creds",
			"Forward GitHub credentials to sandboxes",
			"Let git and gh in managed sandboxes use this hub's gh login and git identity while connected. Never written to disk there. Turning it off counts at once.",
			"github git credentials token gh sandbox clone push identity",
			q,
			pal,
			func() {
				prefSwitch(st, "set-dev-sandbox-git-creds", "Forward GitHub credentials to sandboxes", func() bool { return st.Preferences.SandboxGitCredentialsEnabled() }, func(v bool) {
					st.Preferences.SandboxGitCredentials = &v
				})
			},
		)
		renderSandboxGitHubRow(st, pal)
		settingRowItem("dev-clone", "Clone folder", "Default folder for cloned repositories.", "clone folder directory", q, pal, func() {
			setField(clone.Signal).
				Placeholder(clonePlaceholder).
				Key("set-dev-clone").
				Style(style.Width(240))
		})
		settingRowItem("dev-wt", "Worktree folder", wtTitle, "worktree folder directory", q, pal, func() {
			setField(worktree.Signal).
				Placeholder(wtPlaceholder).
				Key("set-dev-wt").
				Style(style.Width(220))
			setAction("set-dev-save", theme.ButtonSecondary, "checkmark", "Save", func() {
				saveHubFolders(st, clone, worktree, savedToast)
			})
		})
	})
}

// saveHubFolders saves both folders, and says so once the hub took them.
func saveHubFolders(st *state.AppState, clone, worktree *prefDraft, savedToast string) {
	st.Preferences.CloneFolder = clone.Peek()
	st.Touch(state.DomainData)
	said := func(err error) {
		if err == nil {
			st.PushToast(state.ToastSuccess, "Saved", savedToast)
		}
	}
	if !worktree.edited() {
		// Sending it could undo a change made in another app.
		if worktree.onWay > 0 {
			said = nil // the hub may still refuse it; its answer says how it went
		}
		st.SavePreferencesThen(st.Preferences, said)
		return
	}
	var others error // told first: they are sent first
	st.SavePreferencesThen(st.Preferences, func(err error) { others = err })
	worktree.send(st.SaveWorktreeFolder, func(err error) { said(errors.Join(others, err)) })
}

func (p *Pages) renderSandboxProvidersCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings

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

	setGroupTitle("Sandbox providers", nil)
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

			ui.Column().Key("sb-prov-wrap-"+string(pid)).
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
					if pid == protocol.SandboxProviderBoat {
						ss.renderBoatProvider(st, func() protocol.SandboxCredentialStatus { return curProv().Credentials }, pal)
						renderSandboxDefaultSize(st, curProv, q, pal)
						return
					}
					account := func() protocol.SandboxAccount { return protocol.SandboxAccount{} }
					if pid.IsCloudVM() {
						account = ss.followSandboxAccount(st, pid, func() protocol.SandboxCredentialStatus { return curProv().Credentials })
					}
					ui.Row().Key("sb-prov-row-"+string(pid)).
						Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space16), style.Wrap(phoneKit() != nil)).
						Children(func() {
							ui.Column().Style(style.Grow(1), setBeside(180), style.Gap(theme.Space2)).Children(func() {
								ui.Dynamic(func() {
									prov := curProv()
									ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
										theme.BodyStrong.Apply(ui.Text(dispName)).Style(style.TextColor(style.Palette.Text))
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
								sandboxUsageLine("sb-usage-"+string(pid), func() string { return sandboxAccountLine(account()) }, pal)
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

					renderSandboxDefaultSize(st, curProv, q, pal)
					ui.Show(expanded, func() {
						draft := ss.draftForSandboxProvider(pid, curProv().Credentials.BaseURL)
						setForget(draft.APIKey)
						ui.Column().Key("sb-prov-form-"+string(pid)).
							Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16, theme.Space16, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
							Children(func() {
								if sp.Capabilities.RequiresAPIKey {
									setField(draft.APIKey).
										Password(true).
										Placeholder("API key (stored in 0600 secrets file)").
										Key("sb-key-" + string(pid)).
										Label(dispName + " API key").
										Style(style.Width(style.Fill))
								}
								ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
									if sp.Capabilities.SupportsBaseURL {
										urlPH := "Custom base URL (optional)"
										if pid == protocol.SandboxProviderDocker {
											urlPH = phoneText("Docker socket path (auto-detected if blank)", "Docker socket path (optional)")
										}
										setField(draft.BaseURL).
											Placeholder(urlPH).
											Key("sb-url-" + string(pid)).
											Label(dispName + " base URL").
											Style(style.Grow(1))
									}
								})

								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.End), style.Gap(theme.Space6), style.Wrap(phoneKit() != nil)).Children(func() {
									buildExtra := func() map[string]string {
										if org := strings.TrimSpace(draft.Org.Peek()); org != "" {
											return map[string]string{"org": org}
										}
										return nil
									}

									ui.Show(func() bool { return curProv().Credentials.Configured }, func() {
										setButton("sb-del-key-"+string(pid), "trash", "Remove Key", true, func() {
											hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
												return hub.Call(ctx, protocol.MethodSandboxDeleteCredentials, protocol.SandboxDeleteCredentialsParams{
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
										key, address := strings.TrimSpace(draft.APIKey.Peek()), strings.TrimSpace(draft.BaseURL.Peek())
										hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
											return hub.Call(ctx, protocol.MethodSandboxTestCredentials, protocol.SandboxTestCredentialsParams{
												ProviderID: pid,
												APIKey:     key,
												BaseURL:    address,
												Extra:      buildExtra(),
											}, &status)
										}, func(err error) {
											if err != nil {
												st.PushToast(state.ToastError, dispName+" test failed", err.Error())
												return
											}
											// What was only tried isn't the provider's state.
											saved := key == "" && address == strings.TrimSpace(ui.Untrack(curProv).Credentials.BaseURL)
											if saved {
												updateSandboxProviderCredStatus(st, pid, status)
												ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
												st.Touch(state.DomainData)
											}
											if status.Valid != nil && !*status.Valid {
												st.PushToast(state.ToastError, dispName+" credentials invalid", nonEmpty(status.Error, "Validation failed"))
											} else {
												hint := nonEmpty(status.MaskedHint, "Credentials verified")
												if !saved {
													hint += ". Not saved yet."
												}
												st.PushToast(state.ToastSuccess, dispName+" connected", hint)
											}
										})
									}).Label("Test " + dispName)

									setPrimaryButton("sb-save-key-"+string(pid), "checkmark", "Save Key", func() {
										var status protocol.SandboxCredentialStatus
										typed := draft.APIKey.Peek()
										hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
											return hub.Call(ctx, protocol.MethodSandboxSetCredentials, protocol.SandboxSetCredentialsParams{
												ProviderID: pid,
												APIKey:     strings.TrimSpace(typed),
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
											if draft.APIKey.Peek() == typed { // not one typed during the check
												draft.APIKey.Set("")
											}
											ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
											st.Touch(state.DomainData)
											if status.Error != "" {
												st.PushToast(state.ToastWarning, dispName+" saved, but not checked", status.Error)
												return
											}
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

func renderSandboxDefaultSize(st *state.AppState, provider func() protocol.SandboxProviderInfo, q func() string, pal *ui.Memo[theme.Palette]) {
	ui.DynamicOnFunc(func() protocol.SandboxProviderInfo {
		st.Track(state.DomainData)
		// Older hubs also list sizes for one-off choices in the form.
		if st.DaemonInfo == nil || !slices.Contains(st.DaemonInfo.Capabilities, protocol.CapabilitySandboxDefaultSizes) {
			return protocol.SandboxProviderInfo{}
		}
		return provider()
	}, func(sp protocol.SandboxProviderInfo) {
		sizes := sp.Capabilities.Sizes
		if len(sizes) == 0 {
			return
		}
		idx := prefIntSignal(st, func() int { return sandboxSizeIndex(st.Preferences, sp) })
		key := "sb-default-size-" + string(sp.ID)
		settingRowItem(key, "Default size", "", sp.Name+" sandbox", q, pal, func() {
			sandboxSizePicker(idx, sizes).Key(key).Label(sp.Name + " default size").
				OnChange(func() {
					var id string
					if size := sizes[idx.Peek()]; !size.Default {
						id = size.ID
					}
					st.SaveSandboxDefaultSize(sp.ID, id, func(err error) {
						if err != nil {
							idx.Set(sandboxSizeIndex(st.Preferences, sp))
						}
					})
				})
		})
	}, sameSandboxSizes)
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

// Keep sleeping Boat machines visible so their state and Wake action remain
// discoverable even when the stopped-container filter is collapsed.
func showSandboxByDefault(st *state.AppState, sb protocol.SandboxInstance) bool {
	if sb.ProviderID.IsCloudVM() && sb.State != "deleted" {
		return true
	}
	if st != nil && st.SandboxInstanceStatus(sb).Label == "Waking" {
		return true
	}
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
	ss := p.Settings

	stoppedCount := ui.NewMemo(func() int {
		st.Track(state.DomainData)
		_ = ss.devicesRev.Get()
		running := 0
		for _, sb := range st.Sandboxes {
			if showSandboxByDefault(st, sb) {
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
			if showSandboxByDefault(st, sb) {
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
				ui.For(visibleSandboxes.Get, func(sb protocol.SandboxInstance) string { return sb.ID }, func(item protocol.SandboxInstance) { p.renderSandboxRow(st, item, q, pal) })
			})
		})
	})
}

// renderSandboxRow builds a managed sandbox with all that can be done with it.
func (p *Pages) renderSandboxRow(st *state.AppState, item protocol.SandboxInstance, q func() string, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings
	sbID := item.ID
	stopping := ss.sandboxStops.Has(sbID)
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
				sbStatus := st.SandboxInstanceStatus(sb)
				isSleepingDocker := sb.ProviderID == protocol.SandboxProviderDocker && sbStatus.Label == "Sleeping"

				ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Wrap(true)).Children(func() {
						theme.BodyStrong.Apply(ui.Text(sbName)).Style(style.TextColor(style.Palette.Text))
						theme.TonalChip(theme.ToneAccent, provLabel)
						stateLabel := nonEmpty(sb.State, "unknown")
						stateIcon := ""
						tone := sandboxStateTone(sb.State)
						if sbStatus.Label != "" {
							stateLabel, tone, stateIcon = sbStatus.Label, sbStatus.Tone, sbStatus.Icon()
						}
						if stopping() {
							stateLabel, tone, stateIcon = "Stopping…", theme.ToneWarning, "stop.fill"
						}
						stateBadge := theme.Chip(theme.ChipSpec{
							Kind:  theme.ChipTonal,
							Tone:  tone,
							Icon:  stateIcon,
							Label: stateLabel,
						})
						if sbStatus.Detail != "" {
							stateBadge.Tooltip(sbStatus.Detail)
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
								p.openThread(st, capID)
							})
							capPill.Children(func() {
								theme.TonalChip(theme.ToneAccent, pillText)
							})
						}
					})
					metaParts := make([]string, 0, 4)
					if st.BoatSandboxStatus(sb).CanWake {
						metaParts = append(metaParts, "Wakes on send")
					} else if isSleepingDocker {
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
							Style(style.TextColor(style.Palette.TextMuted), style.Font("monospace"), style.SingleLine(phoneKit() == nil))
					}
					if problem := st.SandboxProblem(sb); problem != "" {
						theme.Small.Apply(ui.Text(problem)).Style(style.TextColor(func() style.Color { return pal.Get().Danger }))
					}
				})
			})

			ui.Dynamic(func() {
				if stopping() {
					return
				}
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
				sbStatus := st.SandboxInstanceStatus(sb)
				isSleepingDocker := sb.ProviderID == protocol.SandboxProviderDocker && sbStatus.Label == "Sleeping"
				streamBusyKey := ss.SandboxStreamBusy.Get()
				openBoatStream := func(surface, label string) {
					busyKey := sbID + ":" + surface
					if ss.SandboxStreamBusy.Peek() == busyKey {
						return
					}
					ss.SandboxStreamBusy.Set(busyKey)
					var res protocol.SandboxStreamURLResult
					hubRPC(st, state.SandboxProvisionTimeout, func(ctx context.Context, hub state.Backend) error {
						return hub.Call(ctx, protocol.MethodSandboxStreamURL, protocol.SandboxStreamURLParams{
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
					wakeKey := nonEmpty(sbHostID, sbID)
					tracksWake := sbProv.IsCloudVM() || sbProv == protocol.SandboxProviderDocker
					transitioning := (tracksWake && st.IsBoatWaking(wakeKey)) ||
						sbStatus.Label == "Waking" || sbStatus.Label == "Connecting" || sbStatus.Label == "Going to sleep"
					start := sbStatus.CanWake || sb.State == "stopped" || sb.State == "error"
					if !transitioning && (!sbProv.IsCloudVM() || sbStatus.CanWake || sb.State == "error" || sb.State == "running") {
						key, icon, label, access := "sb-stop-", "stop.fill", "Stop", "Stop"
						if start {
							key, icon, label, access = "sb-start-", "play.fill", "Start / Resume", "Start"
							if isSleepingDocker || sbStatus.CanWake {
								label = "Wake"
							}
							if sbProv.IsCloudVM() && sbStatus.CanWake {
								access = label
							}
						}
						setButton(key+sbID, icon, label, false, func() {
							if st.Backend == nil {
								return
							}
							var finishStop func()
							if !start && sbProv == protocol.SandboxProviderDocker {
								finishStop = ss.sandboxStops.Begin(sbID)
								if finishStop == nil {
									return
								}
							}
							activeWakeKey := ""
							if tracksWake && start {
								activeWakeKey = wakeKey
								if st.IsBoatWaking(activeWakeKey) {
									return
								}
								st.SetBoatWaking(activeWakeKey, true)
								ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
							}
							epoch := st.HubEpoch()
							call := state.PinCall(st.Backend)
							action := state.SandboxAction{Sandbox: sb, Start: start}
							runRPCWithTimeout(st, action.Timeout(), func(ctx context.Context) error {
								return action.RunCall(ctx, call)
							}, func(err error) {
								if finishStop != nil {
									finishStop()
								}
								if epoch != st.HubEpoch() {
									return
								}
								if activeWakeKey != "" {
									defer st.FinishMachineWake(activeWakeKey, err)
								}
								if err != nil {
									ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
									st.PushToast(state.ToastError, access+" sandbox failed", err.Error())
									return
								}
								action.Apply(st)
								ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
								if action.Sandbox.State == "stopping" {
									st.PushToast(state.ToastInfo, "Going to sleep", sbName)
								} else if start {
									st.PushToast(state.ToastSuccess, "Sandbox running", sbName)
								} else {
									st.PushToast(state.ToastInfo, "Sandbox stopped", sbName)
								}
							})
						}).Label(access + " " + sbName)
					}

					caps := sandboxCapabilities(st, sbProv)
					if caps.SupportsDesktopURL {
						deskLbl := "Desktop"
						if streamBusyKey == sbID+":desktop" {
							deskLbl = "Opening…"
						}
						setButton("sb-desktop-"+sbID, "macwindow", deskLbl, false, func() {
							openBoatStream("desktop", "Desktop")
						}).Label("Desktop " + sbName)
					}
					if caps.SupportsBrowserURL {
						browserLbl := "Browser"
						if streamBusyKey == sbID+":browser" {
							browserLbl = "Opening…"
						}
						setButton("sb-browser-"+sbID, "globe", browserLbl, false, func() {
							openBoatStream("browser", "Browser")
						}).Label("Browser " + sbName)
					}

					if caps.SupportsFork {
						setButton("sb-fork-"+sbID, "arrow.triangle.branch", "Fork", false, func() {
							var res protocol.SandboxCreateResult
							hubRPC(st, state.ProvisionTimeoutFor(sbProv), func(ctx context.Context, hub state.Backend) error {
								return hub.Call(ctx, protocol.MethodSandboxFork, protocol.SandboxForkParams{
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
					}

					if caps.SupportsSnapshots {
						setButton("sb-snap-"+sbID, "camera", "Snapshot", false, func() {
							snapName := sanitizeSnapshotName(sbName) + "-" + time.Now().Format("0102-1504")
							var snap protocol.SandboxSnapshot
							hubRPC(st, state.SandboxProvisionTimeout, func(ctx context.Context, hub state.Backend) error {
								return hub.Call(ctx, protocol.MethodSandboxSnapshotCreate, protocol.SandboxSnapshotCreateParams{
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
					}

					if len(linkedCaps) > 0 {
						capID := linkedCapID
						setButton("sb-open-cap-"+sbID, "sparkles", "Open Captain", false, func() {
							p.openThread(st, capID)
						}).Label("Open Captain " + linkedCapTitle)
					} else {
						setButton("sb-thread-"+sbID, "square.and.pencil", "Open Thread", false, func() {
							targetHost := nonEmpty(sbHostID, sbID)
							p.newThreadOn(st, targetHost)
						}).Label("Open Thread " + sbName)
					}

					// The hub says whether a Boat machine that is out of reach can go.
					host, _ := st.HostByID(sbHostID)
					captainStays := len(linkedCaps) > 0 && (!sbProv.IsCloudVM() || host != nil && host.Status == protocol.HostStatusOnline)
					delBtn := setButton("sb-del-"+sbID, "trash", "Delete", true, func() {
						if captainStays {
							return
						}
						st.PushToast(state.ToastInfo, "Copying the chats from the sandbox", sbName)
						st.DeleteSandbox(runCall(st), sb, sbName, func(err error) {
							if err != nil {
								st.PushToast(state.ToastError, "Delete sandbox failed", err.Error())
								return
							}
							st.MachineDeleted(sbHostID, sbName)
							st.RemoveSandbox(sbID)
							ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
							st.Touch(state.DomainData)
						})
					}).Label("Delete " + sbName)
					if captainStays {
						delBtn.Disabled(true).Style(ui.LiveOpacity(0.45)).Tooltip("Linked to Captain " + linkedCapTitle + " — delete the Captain to remove this sandbox")
					}
				})
			})
		})
}

func (p *Pages) renderNewSandboxForm(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	ss := p.Settings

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
		return slices.EqualFunc(a, b, sameSandboxSizes)
	})

	ui.Watch(func() int { return len(configuredProviders.Get()) }, func(n, _ int) {
		if idx := ss.NewSandboxProviderIdx.Peek(); idx < 0 || idx >= n {
			ss.NewSandboxProviderIdx.Set(0)
		}
	})
	provider := ui.NewMemoFunc(func() protocol.SandboxProviderInfo {
		provs := configuredProviders.Get()
		if i := ss.NewSandboxProviderIdx.Get(); i >= 0 && i < len(provs) {
			return provs[i]
		}
		return protocol.SandboxProviderInfo{}
	}, sameSandboxSizes)
	var pickedSize string

	ui.Show(func() bool { return len(configuredProviders.Get()) == 0 }, func() {
		ui.Column().Key("sb-new-form").
			Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Background(func() style.Color { return pal.Get().Hover }), style.Gap(theme.Space8)).
			Children(func() {
				theme.BodyStrong.Apply(ui.Text("Create new sandbox")).Style(style.TextColor(style.Palette.Text))
				theme.Small.Apply(ui.Text(phoneText("Configure a sandbox provider above first.", "Connect boat.dev or configure a sandbox provider first."))).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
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
						setSegmented(ss.NewSandboxProviderIdx, provLabels...).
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
					ui.DynamicOnFunc(provider.Get, func(sp protocol.SandboxProviderInfo) {
						// Follow the hub until this form has a choice of its own.
						pickedSize = ""
						sizeIdx := ui.NewSignal(-1)
						ui.Watch(func() int {
							st.Track(state.DomainData)
							return sandboxSizeIndex(st.Preferences, sp)
						}, func(i, _ int) {
							if pickedSize == "" {
								sizeIdx.Set(i)
							}
						})
						if sizes := sp.Capabilities.Sizes; len(sizes) > 0 {
							sandboxSizePicker(sizeIdx, sizes).Key("sb-new-size").Label("Sandbox size").
								OnChange(func() { pickedSize = sizes[sizeIdx.Peek()].ID })
						}
					}, sameSandboxSizes)
				})
				setLine(theme.Space8).Children(func() {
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
							sp := provider.Peek()
							if sp.ID == "" {
								return
							}
							imgOrSnap := strings.TrimSpace(ss.NewSandboxImage.Peek())
							params := protocol.SandboxCreateParams{
								ProviderID: sp.ID,
								Name:       strings.TrimSpace(ss.NewSandboxName.Peek()),
								Size:       pickedSize,
								RepoURL:    strings.TrimSpace(ss.NewSandboxRepoURL.Peek()),
							}
							if sp.ID == protocol.SandboxProviderBoat {
								params.SnapshotID = imgOrSnap
							} else {
								params.Image = imgOrSnap
							}

							ss.SandboxCreating.Set(true)
							var res protocol.SandboxCreateResult
							hubRPC(st, state.ProvisionTimeoutFor(params.ProviderID), func(ctx context.Context, hub state.Backend) error {
								return hub.Call(ctx, protocol.MethodSandboxCreate, params, &res)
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
