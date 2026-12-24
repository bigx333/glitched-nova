package thread

import (
	"context"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Keep the editor mounted while the remote daemon comes online. Opening a
// sleeping thread is passive, so Wake also lets the user load history first.
func renderBoatStatus(st *state.AppState, hostID string) {
	waking := ui.NewSignal(false)
	ui.DynamicOn(func() state.BoatStatus {
		st.Track(state.DomainData)
		status := st.BoatHostStatus(hostID)
		if waking.Get() {
			if status.CanWake {
				return state.BoatStatus{Label: "Waking", Tone: theme.ToneWarning}
			}
			if status.CanConnect {
				return state.BoatStatus{Label: "Connecting", Tone: theme.ToneWarning}
			}
		}
		return status
	}, func(status state.BoatStatus) {
		if status.Label == "" {
			return
		}
		theme.TonalChip(status.Tone, status.Label).Key("boat-status-" + hostID).Tooltip(status.Detail)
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
			if waking.Peek() {
				return
			}
			waking.Set(true)
			epoch := st.HubEpoch()
			var connected protocol.Host
			runBackendWithTimeout(st, state.BoatWakeTimeout, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: hostID}, &connected)
			}, func(err error) {
				waking.Set(false)
				if st.HubEpoch() != epoch {
					return
				}
				if err != nil {
					st.PushToast(state.ToastError, "Could not connect to Boat machine", err.Error())
					return
				}
				st.UpsertHost(connected)
			})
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
		st.Track(state.DomainMessages)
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
			att := composerAttachment{ID: a.ID, Filename: a.Filename, Path: a.LocalPath, MimeType: a.MimeType, Size: a.Size}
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
