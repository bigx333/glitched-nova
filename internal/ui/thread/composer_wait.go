package thread

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// uploadDone ends one of the draft's uploads.
func (cs *composerState) uploadDone(st *state.AppState, attached bool) {
	if cs.uploads.Done(attached) {
		st.PushToast(state.ToastError, "Message not sent", "A file could not be uploaded. The message is still in its chat.")
	}
}

// watchSendWait has send send the draft once its uploads have ended, also those
// that an earlier composer began. Without the view a thread's draft still goes.
// A new thread's doesn't, as it would take the user along.
func (cs *composerState) watchSendWait(st *state.AppState, threadID string, send func(text, delivery string)) {
	u := cs.uploads
	u.SendBy(cs, func() {
		if cs.place != nil {
			cs.takeArrived(st)
		}
		send(u.Text, u.Delivery)
	})
	ui.Watch(cs.Draft.Get, func(text, _ string) {
		if u.Waits.Peek() && strings.TrimSpace(text) != u.Text {
			u.Cancel()
		}
	})
	ui.OnCleanup(func() {
		if !u.SentBy(cs) {
			return
		}
		if threadID == "" || cs.place == nil {
			u.Cancel()
			u.SendBy(nil, nil)
			return
		}
		u.SendBy(cs, func() { cs.sendUnseen(st, threadID, u.Text, u.Delivery) })
	})
}

// sendUnseen sends the draft of a thread whose composer doesn't show.
func (cs *composerState) sendUnseen(st *state.AppState, threadID, text, delivery string) {
	if st.ThreadDeleted(threadID) {
		return
	}
	links, files := cs.LinkedThreads.Peek(), cs.Attachments.Peek()
	if cs.gone {
		d := st.Draft(cs.place.chat)
		links, files = d.Links, composerFiles(d.Files)
	}
	if slices.ContainsFunc(files, func(a composerAttachment) bool { return isImageMIME(a.MimeType) }) {
		if reason := composerImagesUnsupported(st, cs, threadID); reason != "" {
			st.PushToast(state.ToastWarning, "Message not sent", reason+". The message is still in its chat.")
			return
		}
	}
	if prompt, ok := CommandPrompt(text, SlashCommands(st, threadID)); ok {
		text = prompt
	}
	th, ok := st.FindThread(threadID)
	running := ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")
	sendThreadMessage(st, cs, threadID, protocol.ComposeMessageWithLinkedThreads(text, links), files, running, delivery)
	if cs.gone {
		st.SetDraft(cs.place.hub, cs.place.chat, state.ComposerDraft{})
		return
	}
	cs.loadDraft(state.ComposerDraft{})
}

// renderSendWait says that the message goes by itself, and takes that back.
func renderSendWait(cs *composerState, keyPrefix string) {
	ui.Show(cs.uploads.Waits.Get, func() {
		p := ui.Untrack(theme.Current)
		ui.Row().Key(keyPrefix+"-send-wait").
			Style(style.Width(style.Fill), style.Padding(0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space8)).
			Children(func() {
				theme.Icon("clock", theme.IconControl, p.TextMuted)
				theme.Label(theme.Small, "Sends when the upload is done", p.TextSecondary).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0))
				theme.Button(keyPrefix+"-send-wait-cancel", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Don't send yet"}).
					OnClick(cs.uploads.Cancel)
			})
	})
}
