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

// renderCLIUpdateIndicator renders a quiet, compact update icon button in the
// desktop top bar whenever undismissed CLI updates exist (or an update is
// currently running, or the user explicitly opened the popover). Hovering shows
// a crisp multi-line hover card with outdated CLIs, exact versions, and server
// names; clicking opens a frosted anchored popover with zero full-screen scrim.
func renderCLIUpdateIndicator(c *ui.Context, st *state.AppState) {
	if st == nil {
		return
	}
	undismissed := st.UndismissedCLIUpdates()
	outdated := st.OutdatedCLIUpdates()
	anyBusy := st.HasBusyCLIUpdate()

	if len(undismissed) == 0 && !anyBusy && !(st.ShowCLIUpdatePopup && len(outdated) > 0) {
		return
	}

	p := theme.Current(c)
	svc := c.Services()

	summaryItems := undismissed
	if len(summaryItems) == 0 {
		summaryItems = outdated
	}
	summaryLines := make([]string, 0, len(summaryItems))
	for _, u := range summaryItems {
		summaryLines = append(summaryLines, fmt.Sprintf(
			"%s · %s · %s",
			theme.LabName(u.Provider),
			formatCLIVersionDiff(u.Installed, u.Latest),
			cliUpdateHostLabel(st, u),
		))
	}
	footerHint := "Click to update"
	if anyBusy {
		footerHint = "Updating…"
	}
	descParts := append([]string{"CLI updates available"}, summaryLines...)
	descParts = append(descParts, footerHint)
	descText := strings.Join(descParts, "\n")

	btn := ui.ButtonBase(c.Key("cli-upd-indicator")).
		Size(26, 26).
		Center().
		Radius(theme.ControlRadius).
		Cursor(ui.CursorPointer).
		Label("CLI updates available").
		Description(descText).
		Shrink(0)

	switch {
	case st.ShowCLIUpdatePopup:
		btn.Background(p.AccentSoft)
	case btn.Pressed():
		btn.Background(p.SurfacePressed)
	case btn.Hovered():
		btn.Background(p.SurfaceHover).Transition(theme.HoverFade)
	default:
		btn.Background(ui.Transparent).Transition(theme.HoverFade)
	}

	btn.OnClick(func() {
		if len(st.OutdatedCLIUpdates()) == 0 {
			st.ShowCLIUpdatePopup = false
			return
		}
		st.ShowCLIUpdatePopup = !st.ShowCLIUpdatePopup
	})

	btn.Children(func() {
		if anyBusy {
			theme.Spinner(c, 13, p.Accent)
		} else {
			theme.Icon(c, "arrow.down.circle", 14, p.Accent)
			ui.Box(c.Key("cli-upd-dot")).
				Absolute().
				Top(3).
				Right(3).
				Size(6, 6).
				Radius(3).
				Background(p.Accent).
				Border(1, p.Chrome).
				Shadow(0, 0, 4, 0, p.Accent.Alpha(0.75)).
				PassThrough()
		}
	})

	// Multi-line hover card showing outdated CLIs, exact versions, and servers.
	ui.TooltipBase(c.Key("cli-upd-tooltip"), btn, func(tip ui.Element) {
		tip.
			AttachTo(btn, ui.AnchorBottomEnd, ui.AnchorTopEnd).
			Margin(6, 0, 0, 0).
			MinWidth(240).
			MaxWidth(380).
			Padding(8, 10).
			Radius(theme.CardRadius).
			Shadow(0, 8, 22, 0, ui.RGBA(0, 0, 0, 0.22)).
			Gap(4)
		theme.Frosted(c, tip, p)
		tip.Children(func() {
			ui.Text(c, "CLI updates available").
				FontSize(11.5).
				FontWeight(650).
				TextColor(p.Text).
				SingleLine()
			for i, line := range summaryLines {
				ui.Text(c.Key(fmt.Sprintf("cli-upd-tip-line-%d", i)), line).
					FontSize(11.5).
					Font("monospace").
					FontFeatures("tnum").
					TextColor(p.TextSecondary).
					SingleLine()
			}
			ui.Text(c, footerHint).
				FontSize(10.5).
				TextColor(p.TextMuted).
				SingleLine()
		})
	})

	// Compact frosted anchored popover opened on explicit click (zero scrim).
	if !st.ShowCLIUpdatePopup || len(outdated) == 0 {
		return
	}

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

	open := true
	ui.PopoverBase(c.Key("nova-cli-update-popover"), btn, &open, func(panel ui.Element) {
		panel.
			AttachTo(btn, ui.AnchorBottomEnd, ui.AnchorTopEnd).
			Margin(6, 0, 0, 0).
			Width(420).
			MaxHeight(460).
			Radius(theme.PanelRadius).
			Shadow(0, 12, 32, 0, ui.RGBA(0, 0, 0, 0.24)).
			Padding(14).
			Gap(10)
		theme.Frosted(c, panel, p)

		// Header
		ui.Column(c.Key("cli-upd-header")).
			FillWidth().
			Gap(2).
			Shrink(0).
			Children(func() {
				ui.Text(c, "CLI updates available").
					FontSize(14).
					FontWeight(650).
					TextColor(p.Text).
					SingleLine()
				ui.Text(c, subtitle).
					FontSize(11.5).
					TextColor(p.TextMuted).
					SingleLine()
			})

		theme.Divider(c)

		// Per-server CLI update rows
		ui.Scroll(c.Key("cli-upd-list")).
			FillWidth().
			Grow(1).
			MaxHeight(300).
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
				ui.Button(c.Key("cli-upd-dismiss"), "Dismiss").
					Height(28).
					Padding(0, 10).
					OnClick(func() {
						st.DismissCLIUpdatePopup()
					})

				if len(autoUpdatable) >= 2 {
					batch := autoUpdatable
					ui.PrimaryButton(c.Key("cli-upd-all"), "Update all").
						Height(28).
						Padding(0, 12).
						OnClick(func() {
							for _, item := range batch {
								k := st.CLIUpdateKey(item.HostID, item.Provider)
								runCLIUpdate(st, item, st.CLIUpdateNeedsIdle[k])
							}
						})
				}
			})
	})

	// Closing via outside click or Escape hides the popover without dismissing
	// the quiet top-bar icon; only clicking "Dismiss" suppresses the icon.
	if !open {
		st.ShowCLIUpdatePopup = false
	}
}

func cliUpdateHostLabel(st *state.AppState, u protocol.CLIUpdateStatus) string {
	hostLabel := strings.TrimSpace(u.HostName)
	if hostLabel != "" {
		return hostLabel
	}
	if u.HostID != "" && st != nil && st.IsRemoteHost(u.HostID) {
		return st.HostDisplayName(u.HostID)
	}
	return "This machine"
}

func renderCLIUpdateRow(c *ui.Context, st *state.AppState, svc ui.Services, u protocol.CLIUpdateStatus) {
	p := theme.Current(c)
	key := st.CLIUpdateKey(u.HostID, u.Provider)
	busy := st.CLIUpdateBusy[key]
	needsIdle := st.CLIUpdateNeedsIdle[key]
	errMsg := strings.TrimSpace(st.CLIUpdateError[key])

	hostLabel := cliUpdateHostLabel(st, u)
	labName := theme.LabName(u.Provider)
	versionDiff := formatCLIVersionDiff(u.Installed, u.Latest)

	ui.Column(c.Key("cli-upd-row-"+key)).
		FillWidth().
		Padding(8, 10).
		Radius(theme.CardRadius).
		Background(p.Card).
		Border(theme.HairlineWidth, p.BorderSubtle).
		Gap(6).
		Shrink(0).
		Children(func() {
			ui.Row(c).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Children(func() {
					// Left: provider logo + lab name + host pill + version diff
					ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Shrink(1).MinWidth(0).Children(func() {
						theme.ProviderTile(c, u.Provider, 22)
						ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								ui.Text(c, labName).
									FontSize(12.5).
									FontWeight(600).
									TextColor(p.Text).
									SingleLine()
								ui.Row(c).
									Padding(1, 6).
									Radius(theme.PillRadius).
									Background(p.SurfaceHover).
									Border(theme.HairlineWidth, p.BorderSubtle).
									AlignItems(ui.Center).
									Shrink(0).
									Children(func() {
										ui.Text(c, hostLabel).
											FontSize(10).
											FontWeight(500).
											TextColor(p.TextMuted).
											SingleLine()
									})
							})
							ui.Text(c, versionDiff).
								FontSize(11).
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
							Padding(0, 9).
							FontSize(11.5).
							Shrink(0).
							OnClick(func() {
								svc.WriteClipboard(cmdText)
								st.PushToast(state.ToastSuccess, "Command copied", cmdText)
							})

					case busy:
						ui.Row(c.Key("cli-upd-busy-"+key)).
							Height(26).
							Padding(0, 9).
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
						ui.Button(c.Key("cli-upd-when-idle-"+key), "Update when idle").
							Height(26).
							Padding(0, 9).
							FontSize(11.5).
							Shrink(0).
							OnClick(func() {
								runCLIUpdate(st, item, true)
							})

					default:
						ui.PrimaryButton(c.Key("cli-upd-btn-"+key), "Update").
							Height(26).
							Padding(0, 11).
							FontSize(11.5).
							Shrink(0).
							OnClick(func() {
								runCLIUpdate(st, item, false)
							})
					}
				})

			// Active-turn notice when server replied Busy
			if needsIdle {
				ui.Row(c.Key("cli-upd-idle-note-"+key)).
					Padding(0, 0, 0, 30).
					AlignItems(ui.Center).
					Gap(6).
					Children(func() {
						ui.Row(c).
							Padding(1, 6).
							Radius(theme.PillRadius).
							Background(p.WarningSoft).
							AlignItems(ui.Center).
							Shrink(0).
							Children(func() {
								ui.Text(c, "Turn running").
									FontSize(10.5).
									FontWeight(560).
									TextColor(p.Warning).
									SingleLine()
							})
						if errMsg != "" {
							ui.Text(c, errMsg).
								FontSize(11).
								TextColor(p.TextMuted).
								SingleLine()
						}
					})
			} else if errMsg != "" {
				// Inline error notice
				ui.Text(c.Key("cli-upd-err-"+key), errMsg).
					FontSize(11).
					TextColor(p.Danger).
					Padding(0, 0, 0, 30)
			}

			// Manual update instructions + selectable monospace command (never duplicated)
			if u.Manual != "" {
				manualText := strings.TrimSpace(u.Manual)
				cmdText := manualCLICommand(u)
				ui.Column(c.Key("cli-upd-manual-"+key)).
					FillWidth().
					Gap(4).
					Padding(2, 0, 0, 30).
					Children(func() {
						if cmdText != "" && cmdText != manualText {
							ui.Text(c, manualText).
								FontSize(11).
								TextColor(p.TextMuted)
							ui.Box(c).
								FillWidth().
								Padding(4, 8).
								Radius(theme.ControlRadius).
								Background(p.Surface).
								Border(theme.HairlineWidth, p.BorderSubtle).
								Children(func() {
									ui.Text(c, cmdText).
										FontSize(11).
										Font("monospace").
										TextColor(p.Text).
										Selectable()
								})
						} else if cmdText != "" {
							ui.Box(c).
								FillWidth().
								Padding(4, 8).
								Radius(theme.ControlRadius).
								Background(p.Surface).
								Border(theme.HairlineWidth, p.BorderSubtle).
								Children(func() {
									ui.Text(c, cmdText).
										FontSize(11).
										Font("monospace").
										TextColor(p.Text).
										Selectable()
								})
						}
					})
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
