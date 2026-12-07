package shell

import (
	"context"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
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
func renderCLIUpdateIndicator(st *state.AppState) {
	if st == nil {
		return
	}
	showIndicator := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainData, state.DomainConnection)
		undismissed := st.UndismissedCLIUpdates()
		outdated := st.OutdatedCLIUpdates()
		anyBusy := st.HasBusyCLIUpdate()
		return len(undismissed) > 0 || anyBusy || (st.ShowCLIUpdatePopup && len(outdated) > 0)
	})

	ui.Show(showIndicator, func() {
		openSig := ui.NewSignal(st.ShowCLIUpdatePopup && len(st.OutdatedCLIUpdates()) > 0)
		ui.Watch(func() bool {
			_ = st.Track(state.DomainData)
			return st.ShowCLIUpdatePopup && len(st.OutdatedCLIUpdates()) > 0
		}, func(v, _ bool) {
			openSig.Set(v)
		})
		ui.Watch(openSig.Get, func(isOpen, wasOpen bool) {
			if !isOpen && wasOpen && st.ShowCLIUpdatePopup {
				st.ShowCLIUpdatePopup = false
				st.Touch(state.DomainData)
			}
		})

		summaryLinesFn := func() ([]string, string) {
			undismissed := st.UndismissedCLIUpdates()
			summaryItems := undismissed
			if len(summaryItems) == 0 {
				summaryItems = st.OutdatedCLIUpdates()
			}
			lines := make([]string, 0, len(summaryItems))
			for _, u := range summaryItems {
				lines = append(lines, fmt.Sprintf(
					"%s · %s · %s",
					theme.LabName(u.Provider),
					formatCLIVersionDiff(u.Installed, u.Latest),
					cliUpdateHostLabel(st, u),
				))
			}
			hint := "Click to update"
			if st.HasBusyCLIUpdate() {
				hint = "Updating…"
			}
			return lines, hint
		}

		descFn := func() string {
			_ = st.Track(state.DomainData)
			lines, hint := summaryLinesFn()
			descParts := append([]string{"CLI updates available"}, lines...)
			descParts = append(descParts, hint)
			return strings.Join(descParts, "\n")
		}

		anyBusy := ui.NewMemo(func() bool {
			_ = st.Track(state.DomainData)
			return st.HasBusyCLIUpdate()
		})

		btn := theme.ButtonFrame("cli-upd-indicator", theme.ButtonGhost, theme.SizeCompact, false).
			Style(
				s.Width(theme.SizeCompact.Height()),
				s.Height(theme.SizeCompact.Height()),
				s.Padding(0),
				s.Dynamic(func() s.Attr {
					if openSig.Get() {
						return s.Background(theme.Current().Active)
					}
					return s.Attr{}
				}),
			).
			Label("CLI updates available").
			Description(descFn)

		btn.OnClick(func() {
			if len(st.OutdatedCLIUpdates()) == 0 {
				st.ShowCLIUpdatePopup = false
			} else {
				st.ShowCLIUpdatePopup = !st.ShowCLIUpdatePopup
			}
			st.Touch(state.DomainData)
		})

		btn.Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainTheme)
				p := theme.Current()
				if anyBusy.Get() {
					theme.Spinner(13, p.AccentInk)
				} else {
					theme.Icon("arrow.down.circle", theme.IconControl, p.AccentInk)
					ui.Box().Key("cli-upd-dot").
						Style(
							s.Position(s.Absolute),
							s.Top(3),
							s.Right(3),
							s.Width(6),
							s.Height(6),
							s.Radius(3),
							s.Background(p.Accent),
							s.BorderWidth(theme.HairlineWidth),
							s.BorderColor(p.Chrome),
						).
						PassThrough(true)
				}
			})
		})

		// Multi-line hover card showing outdated CLIs, exact versions, and servers.
		ui.TooltipBase(btn, "CLI updates available", func(tip ui.Element) {
			p := theme.Current()
			lines, hint := summaryLinesFn()
			tip.Style(
				s.Attach(s.AnchorBottomEnd, s.AnchorTopEnd),
				s.Margin(6, 0, 0, 0),
				s.MinWidth(240),
				s.MaxWidth(380),
				s.Padding(theme.Space8, 10),
				s.Gap(theme.Space4),
			)
			theme.PopoverSurface(tip, p)
			theme.Label(theme.BodyStrong, "CLI updates available", p.Text).Style(s.SingleLine(true))
			for i, line := range lines {
				theme.Tabular(theme.Label(theme.Mono, line, p.TextSecondary)).
					Key(fmt.Sprintf("cli-upd-tip-line-%d", i)).
					Style(s.SingleLine(true))
			}
			theme.Label(theme.Small, hint, p.TextMuted).Style(s.SingleLine(true))
		})

		// Compact frosted anchored popover opened on explicit click (zero scrim).
		ui.PopoverBase(btn, openSig, func(panel ui.Element) {
			panel.Style(
				s.Width(420),
				s.MaxHeight(460),
				s.Padding(theme.Space16),
				s.Gap(theme.Space12),
				theme.Enter(theme.EnterPop),
			)
			theme.PopoverSurface(panel, theme.Palette{})

			ui.Dynamic(func() {
				_ = st.Track(state.DomainData, state.DomainTheme)
				p := theme.Current()
				outdated := st.OutdatedCLIUpdates()
				if len(outdated) == 0 {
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

				// Header
				ui.Column().Key("cli-upd-header").
					Style(s.Width(s.Fill), s.Gap(2), s.NoShrink(true)).
					Children(func() {
						theme.Label(theme.Title, "CLI updates available", p.Text).Style(s.SingleLine(true))
						theme.Label(theme.Small, subtitle, p.TextSecondary).Style(s.SingleLine(true))
					})

				theme.Divider()

				// Per-server CLI update rows
				ui.ScrollView().Key("cli-upd-list").
					Style(s.Width(s.Fill), s.Grow(1), s.MaxHeight(300), s.Gap(8)).
					Children(func() {
						for _, u := range outdated {
							renderCLIUpdateRow(st, u)
						}
					})

				if len(autoUpdatable) >= 2 {
					theme.Divider()

					batch := autoUpdatable
					ui.Row().Key("cli-upd-footer").
						Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.End), s.Gap(8), s.NoShrink(true)).
						Children(func() {
							theme.Button("cli-upd-all", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Update all"}).
								OnClick(func() {
									for _, item := range batch {
										k := st.CLIUpdateKey(item.HostID, item.Provider)
										runCLIUpdate(st, item, st.CLIUpdateNeedsIdle[k])
									}
								})
						})
				}
			})
		}, ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: 6})
	})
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

func renderCLIUpdateRow(st *state.AppState, u protocol.CLIUpdateStatus) {
	c := ui.Current()
	p := theme.Current()
	key := st.CLIUpdateKey(u.HostID, u.Provider)
	busy := st.CLIUpdateBusy[key]
	needsIdle := st.CLIUpdateNeedsIdle[key]
	errMsg := strings.TrimSpace(st.CLIUpdateError[key])

	hostLabel := cliUpdateHostLabel(st, u)
	labName := theme.LabName(u.Provider)
	versionDiff := formatCLIVersionDiff(u.Installed, u.Latest)

	ui.Column().Key("cli-upd-row-"+key).
		Style(s.Width(s.Fill), s.Padding(10, theme.Space12), s.Radius(theme.CardRadius), s.Background(p.Card), s.BorderWidth(theme.HairlineWidth), s.BorderColor(p.Border), s.Gap(theme.Space6), s.NoShrink(true)).
		Children(func() {
			ui.Row().
				Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).
				Children(func() {
					// Left: provider logo + lab name + host pill + version diff
					ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() {
						theme.ProviderTile(u.Provider, 22)
						ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
								theme.Label(theme.BodyStrong, labName, p.Text).Style(s.SingleLine(true))
								theme.NeutralChip(hostLabel)
							})
							theme.Tabular(theme.Label(theme.Mono, versionDiff, p.TextMuted)).Style(s.SingleLine(true))
						})
					})

					// Right: action control
					item := u
					switch {
					case item.Manual != "":
						cmdText := manualCLICommand(item)
						theme.Button("cli-upd-copy-"+key, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Copy command"}).
							OnClick(func() {
								c.Clipboard().SetText(cmdText)
								st.PushToast(state.ToastSuccess, "Command copied", cmdText)
							})

					case busy:
						ui.Row().Key("cli-upd-busy-"+key).
							Style(s.Height(theme.SizeCompact.Height()), s.Padding(0, theme.Space8), s.Radius(theme.ControlRadius), s.Background(p.Hover), s.Align(s.Center), s.Gap(theme.Space6), s.NoShrink(true)).
							Children(func() {
								theme.Spinner(12, p.TextMuted)
								theme.Label(theme.SmallStrong, "Updating…", p.TextMuted).Style(s.SingleLine(true))
							})

					case needsIdle:
						theme.Button("cli-upd-when-idle-"+key, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Update when idle"}).
							OnClick(func() {
								runCLIUpdate(st, item, true)
							})

					default:
						theme.Button("cli-upd-btn-"+key, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Update"}).
							OnClick(func() {
								runCLIUpdate(st, item, false)
							})
					}
				})

			// Active-turn notice when server replied Busy
			if needsIdle {
				ui.Row().Key("cli-upd-idle-note-"+key).
					Style(s.Padding(0, 0, 0, 30), s.Align(s.Center), s.Gap(6)).
					Children(func() {
						theme.TonalChip(theme.ToneWarning, "Turn running")
						if errMsg != "" {
							theme.Label(theme.Small, errMsg, p.TextMuted).Style(s.SingleLine(true))
						}
					})
			} else if errMsg != "" {
				// Inline error notice
				theme.Label(theme.Small, errMsg, p.DangerInk).
					Key("cli-upd-err-"+key).
					Style(s.Padding(0, 0, 0, 30))
			}

			// Manual update instructions + selectable monospace command (never duplicated)
			if u.Manual != "" {
				manualText := strings.TrimSpace(u.Manual)
				cmdText := manualCLICommand(u)
				ui.Column().Key("cli-upd-manual-"+key).
					Style(s.Width(s.Fill), s.Gap(4), s.Padding(2, 0, 0, 30)).
					Children(func() {
						if cmdText != "" && cmdText != manualText {
							theme.Label(theme.Small, manualText, p.TextMuted)
							ui.Box().
								Style(s.Width(s.Fill), s.Padding(theme.Space4, theme.Space8), s.Radius(theme.ControlRadius), s.Background(p.CodeBg)).
								Children(func() {
									theme.Label(theme.Mono, cmdText, p.Text).Selectable()
								})
						} else if cmdText != "" {
							ui.Box().
								Style(s.Width(s.Fill), s.Padding(theme.Space4, theme.Space8), s.Radius(theme.ControlRadius), s.Background(p.CodeBg)).
								Children(func() {
									theme.Label(theme.Mono, cmdText, p.Text).Selectable()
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
	st.Touch(state.DomainData)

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
		defer st.Touch(state.DomainData)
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
