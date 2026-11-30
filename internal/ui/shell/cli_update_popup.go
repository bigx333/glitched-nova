package shell

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// CLIUpdatePopup renders Glitched's floating modal overlay listing all outdated
// provider CLIs across every connected server (local novad + remote hosts)
// whenever st.ShowCLIUpdatePopup is true and at least one CLI update is available.
func CLIUpdatePopup(c *ui.Context, st *state.AppState) ui.Element {
	if st == nil || !st.ShowCLIUpdatePopup {
		return ui.Element{}
	}
	outdated := st.OutdatedCLIUpdates()
	if len(outdated) == 0 {
		return ui.Element{}
	}

	p := theme.Current(c)
	svc := c.Services()
	open := true

	autoUpdatable := make([]protocol.CLIUpdateStatus, 0, len(outdated))
	for _, u := range outdated {
		key := st.CLIUpdateKey(u.HostID, u.Provider)
		if u.Manual == "" && !st.CLIUpdateBusy[key] {
			autoUpdatable = append(autoUpdatable, u)
		}
	}

	subtitle := fmt.Sprintf("%d outdated CLIs across your connected servers", len(outdated))
	if len(outdated) == 1 {
		subtitle = "1 outdated CLI across your connected servers"
	}

	el := ui.DialogBase(c.Key("nova-cli-update-popup"), &open, func(backdrop, panel ui.Element) {
		scrim := ui.RGBA(0, 0, 0, 0.34)
		if p.Dark {
			scrim = ui.RGBA(0, 0, 0, 0.52)
		}
		backdrop.Background(scrim).Center().Padding(24)

		panel.
			Width(560).
			MaxHeight(540).
			Radius(theme.PanelRadius).
			Shadow(0, 14, 36, 0, ui.RGBA(0, 0, 0, 0.24)).
			Padding(20).
			Gap(14)
		theme.Frosted(c, panel, p)

		// Header
		ui.Row(c.Key("cli-upd-header")).
			FillWidth().
			AlignItems(ui.Start).
			Justify(ui.SpaceBetween).
			Gap(12).
			Shrink(0).
			Children(func() {
				ui.Column(c).Grow(1).Gap(3).Children(func() {
					ui.Text(c, "CLI updates available").
						FontSize(15.5).
						FontWeight(650).
						TextColor(p.Text).
						SingleLine()
					ui.Text(c, subtitle).
						FontSize(12.5).
						TextColor(p.TextMuted)
				})
				theme.IconButton(c.Key("cli-upd-close"), "xmark", "Close", false).
					OnClick(func() {
						st.DismissCLIUpdatePopup()
					})
			})

		theme.Divider(c)

		// Rows
		ui.Scroll(c.Key("cli-upd-list")).
			FillWidth().
			Grow(1).
			Gap(8).
			Children(func() {
				for _, u := range outdated {
					renderCLIUpdateRow(c, st, svc, u)
				}
			})

		theme.Divider(c)

		// Footer
		ui.Row(c.Key("cli-upd-footer")).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.End).
			Gap(8).
			Shrink(0).
			Children(func() {
				ui.Button(c.Key("cli-upd-later"), "Later").
					Height(30).
					Padding(0, 12).
					OnClick(func() {
						st.DismissCLIUpdatePopup()
					})

				if len(autoUpdatable) >= 2 {
					batch := autoUpdatable
					ui.PrimaryButton(c.Key("cli-upd-all"), "Update all").
						Height(30).
						Padding(0, 14).
						OnClick(func() {
							for _, item := range batch {
								k := st.CLIUpdateKey(item.HostID, item.Provider)
								runCLIUpdate(st, item, st.CLIUpdateNeedsIdle[k])
							}
						})
				}
			})
	})

	if !open {
		st.DismissCLIUpdatePopup()
	}
	return el
}

func renderCLIUpdateRow(c *ui.Context, st *state.AppState, svc ui.Services, u protocol.CLIUpdateStatus) {
	p := theme.Current(c)
	key := st.CLIUpdateKey(u.HostID, u.Provider)
	busy := st.CLIUpdateBusy[key]
	needsIdle := st.CLIUpdateNeedsIdle[key]
	errMsg := strings.TrimSpace(st.CLIUpdateError[key])

	hostLabel := strings.TrimSpace(u.HostName)
	if hostLabel == "" {
		if u.HostID != "" && st.IsRemoteHost(u.HostID) {
			hostLabel = st.HostDisplayName(u.HostID)
		} else {
			hostLabel = "This machine"
		}
	}

	labName := theme.LabName(u.Provider)
	labSub := theme.LabSubtitle(u.Provider)
	versionDiff := formatCLIVersionDiff(u.Installed, u.Latest)

	ui.Column(c.Key("cli-upd-row-"+key)).
		FillWidth().
		Padding(10, 12).
		Radius(theme.CardRadius).
		Background(p.Card).
		Border(theme.HairlineWidth, p.BorderSubtle).
		Gap(8).
		Shrink(0).
		Children(func() {
			ui.Row(c).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(10).
				Children(func() {
					// Left: provider logo + lab name + host pill + version diff
					ui.Row(c).AlignItems(ui.Center).Gap(10).Grow(1).Shrink(1).Children(func() {
						theme.ProviderTile(c, u.Provider, 24)
						ui.Column(c).Grow(1).Shrink(1).Gap(2).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								ui.Text(c, labName).
									FontSize(13).
									FontWeight(600).
									TextColor(p.Text).
									SingleLine()
								if labSub != "" && !strings.EqualFold(labSub, labName) {
									ui.Text(c, labSub).
										FontSize(11.5).
										TextColor(p.TextMuted).
										SingleLine()
								}
								ui.Row(c).
									Padding(1, 6).
									Radius(theme.PillRadius).
									Background(p.SurfaceHover).
									Border(theme.HairlineWidth, p.BorderSubtle).
									AlignItems(ui.Center).
									Shrink(0).
									Children(func() {
										ui.Text(c, hostLabel).
											FontSize(10.5).
											FontWeight(500).
											TextColor(p.TextMuted).
											SingleLine()
									})
							})
							ui.Text(c, versionDiff).
								FontSize(11.5).
								Font("monospace").
								FontFeatures("tnum").
								TextColor(p.TextMuted).
								SingleLine()
						})
					})

					// Right: action control
					item := u
					switch {
					case item.Manual != "":
						cmdText := manualCLICommand(item)
						ui.Button(c.Key("cli-upd-copy-"+key), "Copy command").
							Height(26).
							Padding(0, 10).
							FontSize(11.5).
							Shrink(0).
							OnClick(func() {
								svc.WriteClipboard(cmdText)
								st.PushToast(state.ToastSuccess, "Command copied", cmdText)
							})

					case busy:
						ui.Row(c.Key("cli-upd-busy-"+key)).
							Height(26).
							Padding(0, 10).
							Radius(theme.ControlRadius).
							Background(p.SurfaceHover).
							Border(theme.HairlineWidth, p.BorderSubtle).
							AlignItems(ui.Center).
							Gap(6).
							Shrink(0).
							Children(func() {
								theme.Spinner(c, 12, p.TextMuted)
								ui.Text(c, "Updating…").
									FontSize(11.5).
									FontWeight(500).
									TextColor(p.TextMuted).
									SingleLine()
							})

					case needsIdle:
						ui.Row(c.Key("cli-upd-idle-wrap-"+key)).
							AlignItems(ui.Center).
							Gap(6).
							Shrink(0).
							Children(func() {
								ui.Row(c).
									Padding(2, 7).
									Radius(theme.PillRadius).
									Background(p.WarningSoft).
									AlignItems(ui.Center).
									Shrink(0).
									Children(func() {
										ui.Text(c, "Turn running").
											FontSize(11).
											FontWeight(560).
											TextColor(p.Warning).
											SingleLine()
									})
								ui.Button(c.Key("cli-upd-when-idle-"+key), "Update when idle").
									Height(26).
									Padding(0, 10).
									FontSize(11.5).
									Shrink(0).
									OnClick(func() {
										runCLIUpdate(st, item, true)
									})
							})

					default:
						ui.PrimaryButton(c.Key("cli-upd-btn-"+key), "Update").
							Height(26).
							Padding(0, 12).
							FontSize(11.5).
							Shrink(0).
							OnClick(func() {
								runCLIUpdate(st, item, false)
							})
					}
				})

			// Manual update instructions + selectable monospace command
			if u.Manual != "" {
				cmdText := manualCLICommand(u)
				ui.Column(c.Key("cli-upd-manual-"+key)).
					FillWidth().
					Gap(4).
					Padding(4, 0, 0, 34).
					Children(func() {
						ui.Text(c, u.Manual).
							FontSize(11.5).
							TextColor(p.TextMuted)
						if cmdText != "" && cmdText != strings.TrimSpace(u.Manual) {
							ui.Box(c).
								FillWidth().
								Padding(5, 8).
								Radius(theme.ControlRadius).
								Background(p.Surface).
								Border(theme.HairlineWidth, p.BorderSubtle).
								Children(func() {
									ui.Text(c, cmdText).
										FontSize(11.5).
										Font("monospace").
										TextColor(p.Text).
										Selectable()
								})
						}
					})
			}

			// Inline error notice
			if errMsg != "" {
				ui.Text(c.Key("cli-upd-err-"+key), errMsg).
					FontSize(11.5).
					TextColor(p.Danger).
					Padding(0, 0, 0, 34)
			}
		})
}

func manualCLICommand(u protocol.CLIUpdateStatus) string {
	if len(u.Command) > 0 {
		return strings.Join(u.Command, " ")
	}
	return strings.TrimSpace(u.Manual)
}

func formatCLIVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		return "v?"
	}
	return "v" + v
}

func formatCLIVersionDiff(installed, latest string) string {
	return formatCLIVersion(installed) + " → " + formatCLIVersion(latest)
}

func runCLIUpdate(st *state.AppState, u protocol.CLIUpdateStatus, whenIdle bool) {
	if st == nil || st.Backend == nil {
		return
	}
	key := st.CLIUpdateKey(u.HostID, u.Provider)
	if st.CLIUpdateBusy == nil {
		st.CLIUpdateBusy = make(map[string]bool)
	}
	if st.CLIUpdateNeedsIdle == nil {
		st.CLIUpdateNeedsIdle = make(map[string]bool)
	}
	if st.CLIUpdateError == nil {
		st.CLIUpdateError = make(map[string]string)
	}
	if st.CLIUpdateOutput == nil {
		st.CLIUpdateOutput = make(map[string]string)
	}
	if st.CLIUpdateBusy[key] {
		return
	}

	st.CLIUpdateBusy[key] = true
	delete(st.CLIUpdateError, key)

	params := protocol.ProviderUpdateCLIParams{
		HostID:   u.HostID,
		Provider: u.Provider,
		WhenIdle: whenIdle,
	}

	var res *protocol.ProviderUpdateCLIResult
	runShellBackendResult(st, func(ctx context.Context) error {
		r, err := st.Backend.UpdateProviderCLI(ctx, params)
		if err != nil {
			return err
		}
		res = r
		return nil
	}, func(err error) {
		st.CLIUpdateBusy[key] = false
		if err != nil {
			st.CLIUpdateError[key] = err.Error()
			return
		}
		if res == nil {
			st.CLIUpdateError[key] = "Empty update response"
			return
		}
		if res.Output != "" {
			st.CLIUpdateOutput[key] = res.Output
		}
		if res.Busy {
			st.CLIUpdateNeedsIdle[key] = true
			if strings.TrimSpace(res.Error) != "" {
				st.CLIUpdateError[key] = strings.TrimSpace(res.Error)
			}
			return
		}
		if strings.TrimSpace(res.Error) != "" {
			st.CLIUpdateError[key] = strings.TrimSpace(res.Error)
			return
		}

		delete(st.CLIUpdateNeedsIdle, key)
		delete(st.CLIUpdateError, key)

		// Merge returned status into st.CLIUpdates.
		updatedStatus := res.Status
		if updatedStatus.Provider == "" {
			updatedStatus.Provider = u.Provider
		}
		if updatedStatus.HostID == "" {
			updatedStatus.HostID = u.HostID
		}
		if updatedStatus.HostName == "" {
			updatedStatus.HostName = u.HostName
		}
		replaced := false
		for i := range st.CLIUpdates {
			if st.CLIUpdateKey(st.CLIUpdates[i].HostID, st.CLIUpdates[i].Provider) == key {
				st.CLIUpdates[i] = updatedStatus
				replaced = true
				break
			}
		}
		if !replaced {
			st.CLIUpdates = append(st.CLIUpdates, updatedStatus)
		}

		lab := theme.LabName(u.Provider)
		if whenIdle && updatedStatus.Available {
			st.PushToast(state.ToastInfo, "Update scheduled", lab+" will update when idle")
		} else {
			ver := updatedStatus.Installed
			if ver == "" {
				ver = updatedStatus.Latest
			}
			if ver == "" {
				ver = u.Latest
			}
			st.PushToast(state.ToastSuccess, "CLI updated", fmt.Sprintf("%s updated to %s", lab, formatCLIVersion(ver)))
		}

		if len(st.OutdatedCLIUpdates()) == 0 {
			st.ShowCLIUpdatePopup = false
		}
	})
}
