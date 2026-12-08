package pages

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func ensurePstackSignals(es *explorePageState) {
	if es.PstackEnabled == nil {
		es.PstackEnabled = ui.NewSignal(false)
	}
	if es.PstackAutoUpdate == nil {
		es.PstackAutoUpdate = ui.NewSignal(false)
	}
	if es.PstackRepo == nil {
		es.PstackRepo = ui.NewSignal("")
	}
	if es.PstackSource == nil {
		es.PstackSource = ui.NewSignal("")
	}
	if es.PstackModels == nil {
		es.PstackModels = ui.NewSignal("")
	}
	if es.PstackScroll == nil {
		es.PstackScroll = ui.NewScrollState()
	}
}

func pstackTabBadge(status protocol.PstackStatus) string {
	if status.UpdateAvailable {
		return "Update"
	}
	if status.Installed {
		if status.SkillCount > 0 {
			return fmt.Sprintf("%d", status.SkillCount)
		}
		if status.InstalledVersion != "" {
			return status.InstalledVersion
		}
		return "Installed"
	}
	return ""
}

func pstackInstallButtonLabel(status protocol.PstackStatus, actionBusy bool) string {
	if actionBusy {
		if status.Installed && status.UpdateAvailable {
			return "Updating…"
		}
		return "Installing…"
	}
	if !status.Installed {
		return "Install pstack"
	}
	if status.UpdateAvailable && status.LatestVersion != "" {
		return fmt.Sprintf("Update to %s", status.LatestVersion)
	}
	return "Reinstall"
}

func applyPstackStatus(st *state.AppState, status protocol.PstackStatus) {
	st.Pstack.Status = status
	st.Pstack.Loaded = true
	st.Pstack.Error = status.LastError
	st.Preferences.PstackEnabled = status.Enabled
	st.Preferences.PstackAutoUpdate = status.AutoUpdate
	st.Preferences.PstackRepo = status.Repo
}

func fetchPstackStatus(st *state.AppState, reportUnavailable bool) {
	if st == nil || st.Backend == nil || st.Pstack.Loading {
		return
	}
	backend := st.Backend
	gen := st.Pstack.Gen
	st.Pstack.Loading = true
	st.Touch(state.DomainData)
	var status protocol.PstackStatus
	runRPC(st, func(ctx context.Context) error {
		return backend.Call(ctx, protocol.MethodPstackStatus, nil, &status)
	}, func(err error) {
		if st.Pstack.Gen != gen {
			return
		}
		st.Pstack.Loading = false
		if err != nil {
			if !reportUnavailable && errors.Is(err, state.ErrBackendUnavailable) {
				st.Touch(state.DomainData)
				return
			}
			st.Pstack.Error = err.Error()
			st.Touch(state.DomainData)
			return
		}
		applyPstackStatus(st, status)
		st.Touch(state.DomainData)
	})
}

func setPstackConfig(st *state.AppState, params protocol.PstackSetConfigParams, onSaved func(protocol.PstackStatus)) {
	if st == nil || st.Backend == nil || st.Pstack.ActionBusy {
		return
	}
	backend := st.Backend
	gen := st.Pstack.Gen
	st.Pstack.ActionBusy = true
	st.Pstack.Error = ""
	st.Touch(state.DomainData)
	var status protocol.PstackStatus
	var listRes protocol.SkillListResult
	var listOK bool
	runRPC(st, func(ctx context.Context) error {
		if err := backend.Call(ctx, protocol.MethodPstackSetConfig, params, &status); err != nil {
			return err
		}
		if lr, lerr := backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		if st.Pstack.Gen != gen {
			return
		}
		st.Pstack.ActionBusy = false
		if err != nil {
			st.Pstack.Error = err.Error()
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Update pstack config failed", err.Error())
			return
		}
		applyPstackStatus(st, status)
		if listOK {
			st.Skills = listRes.Skills
		}
		if onSaved != nil {
			onSaved(status)
		}
		st.Touch(state.DomainData)
		switch {
		case params.Enabled != nil:
			if *params.Enabled {
				st.PushToast(state.ToastSuccess, "pstack enabled", "Managed pstack skills are now active.")
			} else {
				st.PushToast(state.ToastInfo, "pstack disabled", "Managed pstack skills are paused without deleting files.")
			}
		case params.AutoUpdate != nil:
			if *params.AutoUpdate {
				st.PushToast(state.ToastSuccess, "pstack auto-update enabled", "Compatible releases will update automatically.")
			} else {
				st.PushToast(state.ToastInfo, "pstack auto-update disabled", "Updates will run only when triggered manually.")
			}
		case params.Repo != nil:
			st.PushToast(state.ToastSuccess, "pstack repository saved", nonEmpty(status.Repo, "Default repository"))
		}
	})
}

func checkPstackUpdate(st *state.AppState, repo string) {
	if st == nil || st.Backend == nil || st.Pstack.CheckBusy || st.Pstack.ActionBusy {
		return
	}
	backend := st.Backend
	gen := st.Pstack.Gen
	st.Pstack.CheckBusy = true
	st.Pstack.Error = ""
	st.Touch(state.DomainData)
	var status protocol.PstackStatus
	params := protocol.PstackCheckUpdateParams{
		Force: true,
		Repo:  strings.TrimSpace(repo),
	}
	runRPCWithTimeout(st, 30*time.Second, func(ctx context.Context) error {
		return backend.Call(ctx, protocol.MethodPstackCheckUpdate, params, &status)
	}, func(err error) {
		if st.Pstack.Gen != gen {
			return
		}
		st.Pstack.CheckBusy = false
		if err != nil {
			st.Pstack.Error = err.Error()
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Check pstack updates failed", err.Error())
			return
		}
		applyPstackStatus(st, status)
		st.Touch(state.DomainData)
		if status.UpdateAvailable && status.LatestVersion != "" {
			st.PushToast(state.ToastInfo, "pstack update available", fmt.Sprintf("Version %s is available.", status.LatestVersion))
			return
		}
		st.PushToast(state.ToastSuccess, "pstack up to date", nonEmpty(status.InstalledVersion, nonEmpty(status.LatestVersion, "Checked manifest.")))
	})
}

func installPstack(st *state.AppState, source, repo string) {
	if st == nil || st.Backend == nil || st.Pstack.ActionBusy || st.Pstack.CheckBusy {
		return
	}
	backend := st.Backend
	gen := st.Pstack.Gen
	st.Pstack.ActionBusy = true
	st.Pstack.InstallBusy = true
	st.Pstack.Error = ""
	st.Touch(state.DomainData)
	var status protocol.PstackStatus
	var listRes protocol.SkillListResult
	var listOK bool
	params := protocol.PstackInstallParams{
		Source: strings.TrimSpace(source),
		Repo:   strings.TrimSpace(repo),
	}
	runRPCWithTimeout(st, 60*time.Second, func(ctx context.Context) error {
		if err := backend.Call(ctx, protocol.MethodPstackInstall, params, &status); err != nil {
			return err
		}
		if lr, lerr := backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		if st.Pstack.Gen != gen {
			return
		}
		st.Pstack.ActionBusy = false
		st.Pstack.InstallBusy = false
		if err != nil {
			st.Pstack.Error = err.Error()
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Install pstack failed", err.Error())
			return
		}
		applyPstackStatus(st, status)
		if listOK {
			st.Skills = listRes.Skills
		}
		st.Touch(state.DomainData)
		st.PushToast(state.ToastSuccess, "pstack installed", fmt.Sprintf("%s (%d skills)", nonEmpty(status.InstalledVersion, "ready"), status.SkillCount))
	})
}

func uninstallPstack(st *state.AppState, removeModels bool) {
	if st == nil || st.Backend == nil || st.Pstack.ActionBusy || st.Pstack.CheckBusy {
		return
	}
	backend := st.Backend
	gen := st.Pstack.Gen
	st.Pstack.ActionBusy = true
	st.Pstack.Error = ""
	st.Touch(state.DomainData)
	var status protocol.PstackStatus
	var listRes protocol.SkillListResult
	var listOK bool
	runRPC(st, func(ctx context.Context) error {
		if err := backend.Call(ctx, protocol.MethodPstackUninstall, protocol.PstackUninstallParams{RemoveModels: removeModels}, &status); err != nil {
			return err
		}
		if lr, lerr := backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
			listRes = lr
			listOK = true
		}
		return nil
	}, func(err error) {
		if st.Pstack.Gen != gen {
			return
		}
		st.Pstack.ActionBusy = false
		if err != nil {
			st.Pstack.Error = err.Error()
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Uninstall pstack failed", err.Error())
			return
		}
		applyPstackStatus(st, status)
		if listOK {
			st.Skills = listRes.Skills
		}
		st.Touch(state.DomainData)
		st.PushToast(state.ToastSuccess, "pstack uninstalled", "Managed pstack files removed.")
	})
}

func savePstackModels(st *state.AppState, content string, onSaved func(protocol.PstackStatus)) {
	if st == nil || st.Backend == nil || st.Pstack.SaveModelsBusy {
		return
	}
	backend := st.Backend
	gen := st.Pstack.Gen
	st.Pstack.SaveModelsBusy = true
	st.Pstack.Error = ""
	st.Touch(state.DomainData)
	var status protocol.PstackStatus
	runRPC(st, func(ctx context.Context) error {
		return backend.Call(ctx, protocol.MethodPstackSaveModels, protocol.PstackSaveModelsParams{Content: content}, &status)
	}, func(err error) {
		if st.Pstack.Gen != gen {
			return
		}
		st.Pstack.SaveModelsBusy = false
		if err != nil {
			st.Pstack.Error = err.Error()
			st.Touch(state.DomainData)
			st.PushToast(state.ToastError, "Save models.md failed", err.Error())
			return
		}
		applyPstackStatus(st, status)
		if onSaved != nil {
			onSaved(status)
		}
		st.Touch(state.DomainData)
		st.PushToast(state.ToastSuccess, "models.md saved", nonEmpty(status.ModelsPath, "Updated pstack model sheet."))
	})
}

func renderExplorePstackTab(st *state.AppState, es *explorePageState, pal *ui.Memo[theme.Palette]) {
	ensurePstackSignals(es)

	// Sync switches from authoritative status whenever no config mutation is in flight.
	type pstackSwitchSync struct {
		enabled    bool
		autoUpdate bool
		actionBusy bool
		err        string
	}
	ui.Watch(func() pstackSwitchSync {
		st.Track(state.DomainData)
		return pstackSwitchSync{
			enabled:    st.Pstack.Status.Enabled,
			autoUpdate: st.Pstack.Status.AutoUpdate,
			actionBusy: st.Pstack.ActionBusy,
			err:        st.Pstack.Error,
		}
	}, func(cur, _ pstackSwitchSync) {
		if cur.actionBusy {
			return
		}
		if es.PstackEnabled.Peek() != cur.enabled {
			es.PstackEnabled.Set(cur.enabled)
		}
		if es.PstackAutoUpdate.Peek() != cur.autoUpdate {
			es.PstackAutoUpdate.Set(cur.autoUpdate)
		}
	})

	// Sync editable repo input from status without clobbering uncommitted edits.
	ui.Watch(func() string {
		st.Track(state.DomainData)
		return st.Pstack.Status.Repo
	}, func(repo, _ string) {
		if !es.pstackRepoSynced || es.PstackRepo.Peek() == es.pstackLastRepo {
			if es.PstackRepo.Peek() != repo {
				es.PstackRepo.Set(repo)
			}
		}
		es.pstackLastRepo = repo
		es.pstackRepoSynced = true
	})

	// Sync editable models.md editor from status without clobbering uncommitted edits.
	ui.Watch(func() string {
		st.Track(state.DomainData)
		return st.Pstack.Status.ModelsSheet
	}, func(sheet, _ string) {
		if !es.pstackModelsSynced || es.PstackModels.Peek() == es.pstackLastModels {
			if es.PstackModels.Peek() != sheet {
				es.PstackModels.Set(sheet)
			}
		}
		es.pstackLastModels = sheet
		es.pstackModelsSynced = true
	})

	activeErr := func() string {
		st.Track(state.DomainData)
		return nonEmpty(st.Pstack.Error, st.Pstack.Status.LastError)
	}

	ui.ScrollView().Key("exp-pstack-scroll").
		TrackScroll(es.PstackScroll).
		Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space16, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space16)).
		Children(func() {
			ui.Column().Key("pstack-content").Style(style.Width(style.Fill), style.MaxWidth(860), style.Gap(theme.Space16)).Children(func() {
				cardBox("pstack-status-card").Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
						ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(200), style.Gap(theme.Space4)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
								theme.Title.Apply(ui.Text("pstack Managed Bundle")).Style(style.TextColor(style.Palette.Text))

								type pstackBadgeKey struct {
									installed       bool
									enabled         bool
									updateAvailable bool
									compatible      bool
									latestVersion   string
									minNovaVersion  string
								}
								ui.DynamicOn(func() pstackBadgeKey {
									st.Track(state.DomainData)
									s := st.Pstack.Status
									return pstackBadgeKey{
										installed:       s.Installed,
										enabled:         s.Enabled,
										updateAvailable: s.UpdateAvailable,
										compatible:      s.Compatible,
										latestVersion:   s.LatestVersion,
										minNovaVersion:  s.MinNovaVersion,
									}
								}, func(k pstackBadgeKey) {
									if !k.installed {
										theme.NeutralChip("Not installed")
									} else if k.enabled {
										theme.TonalChip(theme.ToneSuccess, "Enabled")
									} else {
										theme.NeutralChip("Disabled")
									}
									if k.updateAvailable {
										theme.TonalChip(theme.ToneWarning, "Update available")
									}
									if k.latestVersion != "" || k.minNovaVersion != "" || k.installed {
										if !k.compatible && (k.latestVersion != "" || k.minNovaVersion != "") {
											lbl := "Incompatible"
											if k.minNovaVersion != "" {
												lbl = "Requires Nova " + k.minNovaVersion
											}
											theme.TonalChip(theme.ToneDanger, lbl)
										} else if k.compatible {
											theme.TonalChip(theme.ToneSuccess, "Compatible")
										}
									}
								})
							})
							theme.Body.Apply(ui.Text("Manage Nova's native pstack skills, playbooks, and model routing sheet without cluttering personal skills.")).
								Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
						})

						// Action buttons
						ui.Row().Key("pstack-actions").Style(style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true), style.Wrap(true)).Children(func() {
							type checkKey struct {
								checkBusy bool
								busy      bool
							}
							ui.DynamicOn(func() checkKey {
								st.Track(state.DomainData)
								return checkKey{
									checkBusy: st.Pstack.CheckBusy,
									busy:      st.Pstack.CheckBusy || st.Pstack.ActionBusy,
								}
							}, func(k checkKey) {
								lbl := "Check updates"
								if k.checkBusy {
									lbl = "Checking…"
								}
								btn := subtleActionButton("pstack-check-btn", "arrow.clockwise", lbl, false, func() {
									checkPstackUpdate(st, es.PstackRepo.Peek())
								}).Label("Check updates")
								if k.busy {
									btn.Disabled(true)
								}
							})

							type installKey struct {
								installed       bool
								updateAvailable bool
								latestVersion   string
								installBusy     bool
								busy            bool
							}
							ui.DynamicOn(func() installKey {
								st.Track(state.DomainData)
								s := st.Pstack.Status
								return installKey{
									installed:       s.Installed,
									updateAvailable: s.UpdateAvailable,
									latestVersion:   s.LatestVersion,
									installBusy:     st.Pstack.InstallBusy,
									busy:            st.Pstack.ActionBusy || st.Pstack.CheckBusy,
								}
							}, func(k installKey) {
								lbl := pstackInstallButtonLabel(protocol.PstackStatus{
									Installed:       k.installed,
									UpdateAvailable: k.updateAvailable,
									LatestVersion:   k.latestVersion,
								}, k.installBusy)
								icon := "arrow.down.circle"
								if k.installed && !k.updateAvailable {
									icon = "arrow.clockwise"
								}
								btn := primaryActionButton("pstack-install-btn", icon, lbl, func() {
									installPstack(st, es.PstackSource.Peek(), es.PstackRepo.Peek())
								})
								if k.busy {
									btn.Disabled(true)
								}
							})

							type uninstallKey struct {
								installed bool
								busy      bool
							}
							ui.DynamicOn(func() uninstallKey {
								st.Track(state.DomainData)
								return uninstallKey{
									installed: st.Pstack.Status.Installed,
									busy:      st.Pstack.ActionBusy || st.Pstack.CheckBusy,
								}
							}, func(k uninstallKey) {
								if !k.installed {
									return
								}
								btn := subtleActionButton("pstack-uninstall-btn", "trash", "Uninstall", true, func() {
									uninstallPstack(st, false)
								})
								if k.busy {
									btn.Disabled(true)
								}
							})
						})
					})

					// Error banner when LastError or an action error is present
					ui.Show(func() bool { return activeErr() != "" }, func() {
						ui.Row().Key("pstack-error-banner").
							Style(
								style.Width(style.Fill),
								style.Align(style.Center),
								style.Gap(theme.Space8),
								style.Padding(theme.Space8, theme.Space12),
								style.Radius(theme.ControlRadius),
								style.Background(func() style.Color { return pal.Get().Tone(theme.ToneDanger).Soft }),
							).
							Children(func() {
								theme.Icon("exclamationmark.triangle", theme.IconControl, style.Palette.Danger)
								theme.Small.Apply(ui.Text(activeErr)).
									Style(style.TextColor(func() style.Color { return pal.Get().Tone(theme.ToneDanger).Ink }), style.Grow(1), style.MinWidth(0))
							})
					})

					theme.Divider()

					// Status properties
					ui.Column().Style(style.Width(style.Fill)).Children(func() {
						propRow("Installed", func() {
							theme.BodyStrong.Apply(ui.Text(func() string {
								st.Track(state.DomainData)
								s := st.Pstack.Status
								if !s.Installed {
									return "Not installed"
								}
								ver := nonEmpty(s.InstalledVersion, "Installed")
								if s.UpstreamSHA != "" {
									sha := s.UpstreamSHA
									if len(sha) > 7 {
										sha = sha[:7]
									}
									return fmt.Sprintf("%s (%s)", ver, sha)
								}
								return ver
							})).Style(style.TextColor(style.Palette.Text))
						})
						propRow("Skills", func() {
							theme.Tabular(theme.Body.Apply(ui.Text(func() string {
								st.Track(state.DomainData)
								return fmt.Sprintf("%d", st.Pstack.Status.SkillCount)
							}))).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
						})
						propRow("Latest", func() {
							theme.Body.Apply(ui.Text(func() string {
								st.Track(state.DomainData)
								s := st.Pstack.Status
								if s.LatestVersion == "" {
									return "Not checked"
								}
								if s.MinNovaVersion != "" {
									return fmt.Sprintf("%s (min Nova %s)", s.LatestVersion, s.MinNovaVersion)
								}
								return s.LatestVersion
							})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
						})
						propRow("Pack path", func() {
							theme.Mono.Apply(ui.Text(func() string {
								st.Track(state.DomainData)
								return nonEmpty(st.Pstack.Status.PackDir, "—")
							})).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
						})
						ui.Show(func() bool {
							st.Track(state.DomainData)
							return st.Pstack.Status.LastCheckedAt != nil && !st.Pstack.Status.LastCheckedAt.IsZero()
						}, func() {
							propRow("Last checked", func() {
								theme.Small.Apply(ui.Text(func() string {
									st.Track(state.DomainData)
									if st.Pstack.Status.LastCheckedAt == nil {
										return "—"
									}
									return formatRelTime(*st.Pstack.Status.LastCheckedAt)
								})).Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }))
							})
						})
					})

					theme.Divider()

					// Toggles: Enable loading & Auto-update
					ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12)).Children(func() {
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
								theme.BodyStrong.Apply(ui.Text("Enable pstack loading")).Style(style.TextColor(style.Palette.Text))
								theme.Small.Apply(ui.Text("Load managed pstack skills and slash commands in threads without deleting installed files when turned off.")).
									Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
							})
							ui.Switch(es.PstackEnabled, "").
								Key("pstack-enable-switch").
								Label("Toggle Enable pstack loading").
								Disabled(func() bool { st.Track(state.DomainData); return st.Pstack.ActionBusy }).
								OnChange(func() {
									next := es.PstackEnabled.Peek()
									if next == st.Pstack.Status.Enabled {
										return
									}
									setPstackConfig(st, protocol.PstackSetConfigParams{Enabled: &next}, nil)
								})
						})

						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12)).Children(func() {
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
								theme.BodyStrong.Apply(ui.Text("Auto-update pstack")).Style(style.TextColor(style.Palette.Text))
								theme.Small.Apply(ui.Text("Automatically install compatible pstack releases when checks discover an update.")).
									Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
							})
							ui.Switch(es.PstackAutoUpdate, "").
								Key("pstack-autoupdate-switch").
								Label("Toggle Auto-update pstack").
								Disabled(func() bool { st.Track(state.DomainData); return st.Pstack.ActionBusy }).
								OnChange(func() {
									next := es.PstackAutoUpdate.Peek()
									if next == st.Pstack.Status.AutoUpdate {
										return
									}
									setPstackConfig(st, protocol.PstackSetConfigParams{AutoUpdate: &next}, nil)
								})
						})
					})
				})

				cardBox("pstack-source-card").Children(func() {
					theme.Title.Apply(ui.Text("Source & Repository")).Style(style.TextColor(style.Palette.Text))

					ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
						theme.SmallStrong.Apply(ui.Text("Repository or manifest URL")).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
							saveRepo := func() {
								repo := strings.TrimSpace(es.PstackRepo.Peek())
								setPstackConfig(st, protocol.PstackSetConfigParams{Repo: &repo}, func(saved protocol.PstackStatus) {
									es.pstackLastRepo = saved.Repo
									es.pstackRepoSynced = true
									es.PstackRepo.Set(saved.Repo)
								})
							}
							theme.Field(es.PstackRepo, theme.FieldSpec{Mono: true}).
								Placeholder("owner/repo or https://.../manifest.json").
								OnSubmit(saveRepo).
								Key("pstack-repo-input").
								Label("pstack repository URL").
								Style(style.Grow(1), style.MinWidth(240))

							ui.DynamicOn(func() bool {
								st.Track(state.DomainData)
								return st.Pstack.ActionBusy
							}, func(busy bool) {
								btn := subtleActionButton("pstack-repo-save", "checkmark", "Save", false, saveRepo).Label("Save repository")
								if busy {
									btn.Disabled(true)
								}
							})
						})
					})

					ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
						theme.SmallStrong.Apply(ui.Text("Custom source override (optional)")).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
						theme.Field(es.PstackSource, theme.FieldSpec{Mono: true}).
							Placeholder("/path/to/pstack.tar.gz, local folder, or tarball URL").
							Key("pstack-source-input").
							Label("Custom pstack source").
							Style(style.Width(style.Fill))
						theme.Small.Apply(ui.Text("Leave empty to install from the configured repository. Set a local .tar.gz archive, folder, or URL to override the next install.")).
							Style(style.TextColor(style.Palette.TextMuted))
					})
				})

				cardBox("pstack-models-card").Children(func() {
					saveModels := func() {
						savePstackModels(st, es.PstackModels.Peek(), func(saved protocol.PstackStatus) {
							es.pstackLastModels = saved.ModelsSheet
							es.pstackModelsSynced = true
							es.PstackModels.Set(saved.ModelsSheet)
						})
					}
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
						ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(180), style.Gap(theme.Space2)).Children(func() {
							theme.Title.Apply(ui.Text("Model Sheet (models.md)")).Style(style.TextColor(style.Palette.Text))
							theme.Mono.Apply(ui.Text(func() string {
								st.Track(state.DomainData)
								return nonEmpty(st.Pstack.Status.ModelsPath, "models.md")
							})).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
						})

						ui.DynamicOn(func() bool {
							st.Track(state.DomainData)
							return st.Pstack.SaveModelsBusy
						}, func(busy bool) {
							lbl := "Save models.md"
							if busy {
								lbl = "Saving…"
							}
							btn := subtleActionButton("pstack-models-save", "checkmark", lbl, false, saveModels).Label("Save models.md")
							if busy {
								btn.Disabled(true)
							}
						})
					})

					ui.TextArea(es.PstackModels).
						Placeholder("# defaults: 3\n# budget: medium\nfeature, refactoring: claude/claude-opus-4-6 effort=high").
						OnSubmit(saveModels).
						Key("pstack-models-input").
						Label("pstack models.md").
						Style(style.Width(style.Fill), style.Height(180), theme.Mono.StyleAttr())
				})
			})
		})
}
