package thread

import (
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// MachineStatusChip is how a chat shows the state of its machine, on the
// desktop and on the phone, each with the chip of its own size.
func MachineStatusChip(status state.MachineStatus) theme.ChipSpec {
	return theme.ChipSpec{
		Kind:  theme.ChipTonal,
		Tone:  status.Tone,
		Icon:  status.Icon(),
		Label: status.Label,
	}
}

func machineStatusChip(key string, status state.MachineStatus) ui.Element {
	return theme.Chip(MachineStatusChip(status)).Key(key).Tooltip(status.Detail)
}

// Keep the editor mounted while the remote daemon comes online. Opening a
// sleeping thread is passive, so Wake also lets the user load history first.
func renderMachineStatus(st *state.AppState, hostID string) {
	ui.DynamicOn(func() state.MachineStatus {
		st.Track(state.DomainData)
		return st.SandboxStatus(hostID)
	}, func(status state.MachineStatus) {
		if status.Label == "" {
			return
		}
		machineStatusChip("boat-status-"+hostID, status)
		label := status.WakeLabel()
		if label == "" {
			return
		}
		tip := "Wake to load history. Sending a message also wakes this machine."
		if status.CanConnect {
			tip = "Reconnect to Nova to load history."
		}
		theme.Button("boat-wake-"+hostID, theme.ButtonSpec{
			Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: label, Tooltip: tip,
		}).OnClick(func() {
			st.WakeMachine(hostID)
		})
	})
}

// renderMachineHeaderStatus shows the live sandbox VM state beside the thread title
// so sleeping, waking, and awake machines stay obvious even with messages loaded.
func renderMachineHeaderStatus(st *state.AppState, threadID string) {
	if st == nil {
		return
	}
	ui.DynamicOn(func() state.MachineStatus {
		st.Track(state.DomainThreads, state.DomainData)
		return st.ThreadSandboxStatus(threadID)
	}, func(status state.MachineStatus) {
		if status.Label == "" {
			return
		}
		machineStatusChip("chat-hdr-boat-"+threadID, status)
	})
}

// unsentIcon tells messages that only wait from those that need the user.
func unsentIcon(st *state.AppState, unsent []state.UnsentMessage) string {
	st.Track(state.DomainConnection)
	for _, m := range unsent {
		if !st.GoesOut(m) {
			return "exclamationmark.triangle"
		}
	}
	return "clock"
}

// historyAction is the button that may bring the messages n says are missing,
// or nil.
func historyAction(st *state.AppState, h *chat.History, key string, n chat.Notice, size theme.Size) func() {
	if n.Action == "" {
		return nil
	}
	label := n.Action
	if n.HostID == "" {
		label = "Try Again"
	}
	return func() {
		theme.Button(key, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: size, Label: label, Loading: n.Busy, Disabled: n.Busy}).OnClick(func() {
			if n.HostID != "" {
				st.WakeMachine(n.HostID)
			} else {
				h.TryAgain()
			}
		})
	}
}

// renderHistoryNotice shows a compact strip above the rows of a chat while
// messages may be missing, as when the thread's machine sleeps.
func renderHistoryNotice(st *state.AppState, h *chat.History, threadID string, hasEntries func() bool) {
	ui.DynamicOn(func() chat.Notice {
		st.Track(state.DomainThreads, state.DomainData, state.DomainMessages, state.DomainConnection)
		st.TrackThreadMessages(threadID)
		if !hasEntries() {
			return chat.Notice{}
		}
		return h.Notice()
	}, func(n chat.Notice) {
		if n.Title == "" {
			return
		}
		iconColor := style.Palette.TextMuted
		switch n.Tone {
		case theme.ToneWarning:
			iconColor = style.Palette.Warning
		case theme.ToneDanger:
			iconColor = style.Palette.Danger
		case theme.ToneSuccess:
			iconColor = style.Palette.Success
		}
		ui.Row().Key("chat-history-notice-"+threadID).
			Style(
				style.Width(style.Fill),
				style.Padding(theme.Space6, theme.Space16),
				style.Align(style.Center),
				style.Justify(style.SpaceBetween),
				style.Gap(theme.Space8),
				style.Background(func() style.Color { return theme.Current().Tone(n.Tone).Soft }),
				style.NoShrink(true),
			).
			Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					theme.Icon(n.Icon, 12, iconColor)
					theme.SmallStrong.Apply(ui.Text(n.Title)).Style(
						style.TextColor(func() style.Color { return theme.Current().Tone(n.Tone).Ink }),
						style.SingleLine(true),
						style.NoShrink(true),
					)
					if n.Detail != "" {
						theme.Small.Apply(ui.Text("· "+n.Detail)).Style(
							style.TextColor(func() style.Color { return theme.Current().TextSecondary }),
							style.Grow(1), // and whole: what to do can be its end
							style.Shrink(1),
							style.MinWidth(0),
						)
					}
				})
				if act := historyAction(st, h, "chat-history-notice-action-"+threadID, n, theme.SizeCompact); act != nil {
					act()
				}
			})
	})
}

// renderUnsentMessages lists the messages the hub didn't take, each to send
// again, to edit or to take back.
func renderUnsentMessages(st *state.AppState, threadID string, sendAgain func(commandID string)) {
	c := ui.Current()
	pFn := func() theme.Palette {
		st.Track(state.DomainTheme)
		return threadPaletteCtx(c, st)
	}
	unsent := func() []state.UnsentMessage {
		st.TrackThreadMessages(threadID)
		return st.Unsent(threadID)
	}
	ui.Show(func() bool { return len(unsent()) > 0 }, func() {
		theme.CardSurface(ui.Column().Key("msg-unsent-"+threadID), theme.Palette{}).
			Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space4), style.NoShrink(true)).
			Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space4)).Children(func() {
					ui.DynamicOn(func() string { return unsentIcon(st, unsent()) }, func(icon string) { theme.Icon(icon, 12, style.Palette.TextMuted) })
					theme.SmallStrong.Apply(ui.Text(func() string {
						st.Track(state.DomainConnection)
						return fmt.Sprintf("%s (%d)", st.UnsentTitle(threadID), len(unsent()))
					})).Style(style.TextColor(func() style.Color { return pFn().Text }), style.SingleLine(true))
				})
				reason := func() string {
					_, _ = unsent(), st.Track(state.DomainConnection)
					return st.UnsentReason(threadID)
				}
				ui.Show(func() bool { return reason() != "" }, func() {
					theme.Small.Apply(ui.Text(reason)).Style(style.TextColor(func() style.Color { return pFn().TextSecondary }), style.MaxLines(3), style.Padding(0, theme.Space4))
				})
				ui.For(unsent, func(m state.UnsentMessage) string { return m.CommandID }, func(m state.UnsentMessage) {
					qm := protocol.QueuedMessage{ID: m.CommandID, ThreadID: threadID, Text: m.Text, Attachments: m.Attachments}
					ui.Row().Key("urow-"+m.CommandID).
						Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space4), style.Radius(theme.RowRadius), style.Align(style.Center), style.Gap(theme.Space8)).
						Children(func() {
							theme.Body.Apply(ui.Text(queuedPreview(qm))).
								Style(style.TextColor(func() style.Color { return pFn().Text }), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
							renderQueuedImages(c, st, threadID, qm, func() novaTokens { return novaStyle(pFn()) })
							ui.DynamicOn(func() state.UnsentActions { return st.UnsentActions(threadID, m.CommandID) }, func(a state.UnsentActions) {
								if a.MayHaveArrived {
									theme.Label(theme.Small, state.PerhapsArrived, style.Palette.TextMuted).Style(style.SingleLine(true), style.NoShrink(true))
								}
								if a.Again {
									theme.Button("uagain-"+m.CommandID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Send again"}).
										OnClick(func() { sendAgain(m.CommandID) })
								}
								if a.Edit {
									theme.Button("uedit-"+m.CommandID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Edit"}).OnClick(func() {
										if d, ok := st.EditUnsent(threadID, m.CommandID); ok {
											st.AddToDraft("", threadID, d)
										}
									})
								}
								theme.Button("udiscard-"+m.CommandID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: a.Drop}).
									OnClick(func() { st.TakeUnsentMessage(threadID, m.CommandID) })
							})
						})
				})
			})
	})
}
