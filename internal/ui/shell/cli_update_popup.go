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
	c := ui.Current()
	if st == nil {
		return
	}
	undismissed := st.UndismissedCLIUpdates()
	outdated := st.OutdatedCLIUpdates()
	anyBusy := st.HasBusyCLIUpdate()

	if len(undismissed) == 0 && !anyBusy && !(st.ShowCLIUpdatePopup && len(outdated) > 0) {
		return
	}

	p := theme.Current()
	// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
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

	btn := theme.ButtonFrame("cli-upd-indicator", theme.ButtonGhost, theme.SizeCompact, st.ShowCLIUpdatePopup).
		Size(theme.SizeCompact.Height(), theme.SizeCompact.Height()).
		Padding(0).
		Label("CLI updates available").
		Description(descText)

	btn.OnClick(func() {
		if len(st.OutdatedCLIUpdates()) == 0 {
			st.ShowCLIUpdatePopup = false
			return
		}
		st.ShowCLIUpdatePopup = !st.ShowCLIUpdatePopup
	})

	btn.Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if anyBusy {
			theme.Spinner(13, p.AccentInk)
		} else {
			theme.Icon("arrow.down.circle", theme.IconControl, p.AccentInk)
			// TODO(mygo 1.0): .Background(p.Accent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .Border(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Key("cli-upd-dot").
				Style(s.Position(s.Absolute), s.Top(3), s.Right(3), s.Radius(3), s.Background(p.Accent), s.BorderWidth(theme.HairlineWidth), s.BorderColor(p.Chrome)).Size(6, 6).
				PassThrough(true)
		}
	})

	// Multi-line hover card showing outdated CLIs, exact versions, and servers.
	// TODO(mygo 1.0): ui.TooltipBase takes the tip's text in 1.0, which also names the anchor for assistive technology: ui.TooltipBase(anchor, text, fn)
	ui.TooltipBase(btn, func(tip ui.Element) {
		tip.
			AttachTo(btn, s.AnchorBottomEnd, s.AnchorTopEnd).
			Margin(6, 0, 0, 0).
			MinWidth(240).
			MaxWidth(380).
			Padding(theme.Space8, 10).
			Gap(theme.Space4)
		theme.PopoverSurface(tip, p)
		tip.Children(func() {
			theme.Label(theme.BodyStrong, "CLI updates available", p.Text).SingleLine()
			for i, line := range summaryLines {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.Tabular(theme.Label(c.Key(fmt.Sprintf("cli-upd-tip-line-%d", i)), theme.Mono, line, p.TextSecondary)).SingleLine()
			}
			theme.Label(theme.Small, footerHint, p.TextMuted).SingleLine()
		})
	}).Key("cli-upd-tooltip")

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
	// TODO(mygo 1.0): ui.PopoverBase takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	ui.PopoverBase(btn, &open, func(panel ui.Element) {
		panel.
			AttachTo(btn, s.AnchorBottomEnd, s.AnchorTopEnd).
			Margin(6, 0, 0, 0).
			Width(420).
			MaxHeight(460).
			Padding(theme.Space16).
			Gap(theme.Space12).
			Transition(theme.Enter(theme.EnterPop))
		theme.PopoverSurface(panel, p)

		// Header
		ui.Column().Key("cli-upd-header").
			Style(s.Width(s.Fill), s.Gap(2), s.NoShrink(true)).
			Children(func() {
				theme.Label(theme.Title, "CLI updates available", p.Text).SingleLine()
				theme.Label(theme.Small, subtitle, p.TextSecondary).SingleLine()
			})

		theme.Divider()

		// Per-server CLI update rows
		ui.ScrollView().Key("cli-upd-list").
			Style(s.Width(s.Fill), s.Grow(1), s.MaxHeight(300), s.Gap(8)).
			Children(func() {
				for _, u := range outdated {
					renderCLIUpdateRow(st, svc, u)
				}
			})

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
	}).Key("nova-cli-update-popover")

	// Closing via outside click or Escape hides the popover while keeping
	// the quiet top-bar icon visible.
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

// TODO(mygo 1.0): ui.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
func renderCLIUpdateRow(st *state.AppState, svc ui.Services, u protocol.CLIUpdateStatus) {
	c := ui.Current()
	p := theme.Current()
	key := st.CLIUpdateKey(u.HostID, u.Provider)
	busy := st.CLIUpdateBusy[key]
	needsIdle := st.CLIUpdateNeedsIdle[key]
	errMsg := strings.TrimSpace(st.CLIUpdateError[key])

	hostLabel := cliUpdateHostLabel(st, u)
	labName := theme.LabName(u.Provider)
	versionDiff := formatCLIVersionDiff(u.Installed, u.Latest)

	// TODO(mygo 1.0): .Background(p.Card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Border(p.Border) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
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
								theme.Label(theme.BodyStrong, labName, p.Text).SingleLine()
								theme.NeutralChip(hostLabel)
							})
							theme.Tabular(theme.Label(theme.Mono, versionDiff, p.TextMuted)).SingleLine()
						})
					})

					// Right: action control
					item := u
					// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					switch {
					case item.Manual != "":
						cmdText := manualCLICommand(item)
						theme.Button("cli-upd-copy-"+key, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Copy command"}).
							OnClick(func() {
								svc.WriteClipboard(cmdText)
								st.PushToast(state.ToastSuccess, "Command copied", cmdText)
							})

					case busy:
						// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Row().Key("cli-upd-busy-"+key).
							Style(s.Height(theme.SizeCompact.Height()), s.Padding(0, theme.Space8), s.Radius(theme.ControlRadius), s.Background(p.Hover), s.Align(s.Center), s.Gap(theme.Space6), s.NoShrink(true)).
							Children(func() {
								theme.Spinner(12, p.TextMuted)
								theme.Label(theme.SmallStrong, "Updating…", p.TextMuted).SingleLine()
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
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if needsIdle {
				ui.Row().Key("cli-upd-idle-note-"+key).
					Style(s.Padding(0, 0, 0, 30), s.Align(s.Center), s.Gap(6)).
					Children(func() {
						theme.TonalChip(theme.ToneWarning, "Turn running")
						if errMsg != "" {
							theme.Label(theme.Small, errMsg, p.TextMuted).SingleLine()
						}
					})
			} else if errMsg != "" {
				// Inline error notice
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.Label(c.Key("cli-upd-err-"+key), theme.Small, errMsg, p.DangerInk).
					Padding(0, 0, 0, 30)
			}

			// Manual update instructions + selectable monospace command (never duplicated)
			if u.Manual != "" {
				manualText := strings.TrimSpace(u.Manual)
				cmdText := manualCLICommand(u)
				ui.Column().Key("cli-upd-manual-"+key).
					Style(s.Width(s.Fill), s.Gap(4), s.Padding(2, 0, 0, 30)).
					Children(func() {
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if cmdText != "" && cmdText != manualText {
							theme.Label(theme.Small, manualText, p.TextMuted)
							// TODO(mygo 1.0): .Background(p.CodeBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().
								Style(s.Width(s.Fill), s.Padding(theme.Space4, theme.Space8), s.Radius(theme.ControlRadius), s.Background(p.CodeBg)).
								Children(func() {
									theme.Label(theme.Mono, cmdText, p.Text).Selectable()
								})
						} else if cmdText != "" {
							// TODO(mygo 1.0): .Background(p.CodeBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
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
