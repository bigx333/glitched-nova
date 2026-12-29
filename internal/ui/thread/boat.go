package thread

import (
	"context"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func boatStatusChip(key string, status state.BoatStatus) ui.Element {
	return theme.Chip(theme.ChipSpec{
		Kind:  theme.ChipTonal,
		Tone:  status.Tone,
		Icon:  status.Icon(),
		Label: status.Label,
	}).Key(key).Tooltip(status.Detail)
}

func wakeBoatHost(st *state.AppState, hostID string) {
	if st == nil || st.Backend == nil || hostID == "" || st.IsBoatWaking(hostID) {
		return
	}
	st.SetBoatWaking(hostID, true)
	epoch := st.HubEpoch()
	call := state.PinCall(st.Backend)
	var connected protocol.Host
	runBackendWithTimeout(st, state.BoatWakeTimeout, func(ctx context.Context) error {
		return call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: hostID}, &connected)
	}, func(err error) {
		if st.HubEpoch() != epoch {
			return
		}
		st.SetBoatWaking(hostID, false)
		if err != nil {
			st.PushToast(state.ToastError, "Could not connect to Boat machine", err.Error())
			return
		}
		st.UpsertHost(connected)
	})
}

// Keep the editor mounted while the remote daemon comes online. Opening a
// sleeping thread is passive, so Wake also lets the user load history first.
func renderBoatStatus(st *state.AppState, hostID string) {
	ui.DynamicOn(func() state.BoatStatus {
		st.Track(state.DomainData)
		return st.BoatHostStatus(hostID)
	}, func(status state.BoatStatus) {
		if status.Label == "" {
			return
		}
		boatStatusChip("boat-status-"+hostID, status)
		if !status.CanWake && !status.CanConnect {
			return
		}
		label, tip := "Wake", "Wake to load history. Sending a message also wakes this machine."
		if status.CanConnect {
			label, tip = "Connect", "Reconnect to Nova to load history."
		}
		theme.Button("boat-wake-"+hostID, theme.ButtonSpec{
			Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: label, Tooltip: tip,
		}).OnClick(func() {
			wakeBoatHost(st, hostID)
		})
	})
}

// renderBoatHeaderStatus shows the live sandbox VM state beside the thread title
// so sleeping, waking, and awake machines stay obvious even with messages loaded.
func renderBoatHeaderStatus(st *state.AppState, threadID string) {
	if st == nil {
		return
	}
	ui.DynamicOn(func() state.BoatStatus {
		st.Track(state.DomainThreads, state.DomainData)
		return st.ThreadSandboxStatus(threadID)
	}, func(status state.BoatStatus) {
		if status.Label == "" {
			return
		}
		boatStatusChip("chat-hdr-boat-"+threadID, status)
	})
}

// renderBoatSleepBanner shows a compact status strip above loaded messages when
// the thread's Boat VM is asleep, archiving, waking, or disconnected.
func renderBoatSleepBanner(st *state.AppState, threadID string, hasEntries func() bool) {
	if st == nil {
		return
	}
	type bannerKey struct {
		hostID string
		status state.BoatStatus
		show   bool
	}
	ui.DynamicOn(func() bannerKey {
		st.Track(state.DomainThreads, state.DomainData)
		th, ok := st.FindThread(threadID)
		if !ok || th == nil || th.HostID == "" {
			return bannerKey{}
		}
		status := st.BoatHostStatus(th.HostID)
		return bannerKey{
			hostID: th.HostID,
			status: status,
			show:   status.DeferReads && hasEntries(),
		}
	}, func(bk bannerKey) {
		if !bk.show || bk.status.Label == "" {
			return
		}
		status := bk.status
		hostID := bk.hostID
		iconColor := style.Palette.TextMuted
		switch status.Tone {
		case theme.ToneWarning:
			iconColor = style.Palette.Warning
		case theme.ToneDanger:
			iconColor = style.Palette.Danger
		case theme.ToneSuccess:
			iconColor = style.Palette.Success
		}
		ui.Row().Key("chat-boat-banner-"+threadID).
			Style(
				style.Width(style.Fill),
				style.Padding(theme.Space6, theme.Space16),
				style.Align(style.Center),
				style.Justify(style.SpaceBetween),
				style.Gap(theme.Space8),
				style.Background(func() style.Color { return theme.Current().Tone(status.Tone).Soft }),
				style.NoShrink(true),
			).
			Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					theme.Icon(status.Icon(), 12, iconColor)
					theme.SmallStrong.Apply(ui.Text(status.Label)).Style(
						style.TextColor(func() style.Color { return theme.Current().Tone(status.Tone).Ink }),
						style.SingleLine(true),
						style.NoShrink(true),
					)
					if status.Detail != "" {
						theme.Small.Apply(ui.Text("· "+status.Detail)).Style(
							style.TextColor(func() style.Color { return theme.Current().TextSecondary }),
							style.SingleLine(true),
							style.Grow(1),
							style.Shrink(1),
						)
					}
				})
				if status.CanWake || status.CanConnect {
					btnLabel := "Wake machine"
					if status.CanConnect {
						btnLabel = "Reconnect"
					}
					theme.Button("chat-boat-banner-wake-"+threadID, theme.ButtonSpec{
						Variant: theme.ButtonSecondary,
						Size:    theme.SizeCompact,
						Label:   btnLabel,
					}).OnClick(func() {
						wakeBoatHost(st, hostID)
					})
				}
			})
	})
}

func restoreUnsentMessages(st *state.AppState, cs *composerState, threadID string) {
	epoch := st.HubEpoch()
	restored := false
	ui.OnCleanup(func() {
		if !restored || epoch != st.HubEpoch() {
			return
		}
		text := protocol.ComposeMessageWithLinkedThreads(cs.Draft.Peek(), cs.LinkedThreads.Peek())
		if text != "" || len(cs.Attachments.Peek()) > 0 {
			_, atts := messageAttachments(threadID, cs.Attachments.Peek())
			st.SaveUnsentMessage(threadID, text, atts)
		}
	})
	ui.Watch(func() bool {
		st.TrackThreadMessages(threadID)
		return (restored || len(st.UnsentMessages[threadID]) > 0) && cs.Draft.Get() == "" &&
			len(cs.Attachments.Get()) == 0 && len(cs.LinkedThreads.Get()) == 0
	}, func(restore, _ bool) {
		if !restore {
			return
		}
		pending := st.UnsentMessages[threadID]
		restored = len(pending) > 0
		if !restored {
			return
		}
		msg := pending[0]
		st.UnsentMessages[threadID] = pending[1:]
		links, body := protocol.SplitMessageLinkedThreads(msg.Text)
		cs.resetDraft(body)
		cs.LinkedThreads.Set(links)
		var attachments []composerAttachment
		for _, a := range msg.Attachments {
			att := composerAttachment{ID: a.ID, Filename: a.Filename, Path: a.LocalPath, MimeType: a.MimeType, Size: a.Size, SHA256: a.SHA256}
			if isAnnotationAttachment(a) {
				att.Card, _ = sentAnnotationCard(ui.Current(), st, a)
			} else if isImageMIME(a.MimeType) {
				att.Thumb = sentAttachmentThumb(st, a)
			}
			attachments = append(attachments, att)
		}
		cs.Attachments.Set(attachments)
	})
}
