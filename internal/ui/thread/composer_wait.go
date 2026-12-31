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

// uploadDone ends one of a draft's uploads.
func (cs *composerState) uploadDone(st *state.AppState, u *state.DraftUploads, attached bool) {
	u = st.UploadsNow(u)
	if u.Done(attached && (u.Chat == "" || u.Hub == st.ActiveHub.Key())) {
		st.PushToast(state.ToastError, "Message not sent", "A file could not be uploaded. The message is still in its chat.")
	}
}

// waitToSend sends the draft once its uploads have ended. Sent again as it is,
// it goes as the user chose first.
func (cs *composerState) waitToSend(text, delivery string) {
	u := cs.uploads.Peek()
	if u.Waits.Peek() && u.Text == text {
		return
	}
	u.SendBy(cs, cs.sendWaiting)
	u.Wait(text, delivery)
}

// watchSendWait has send send the draft that waits, also one that an earlier
// composer left waiting. Without the view a thread's draft still goes. A new
// thread's doesn't, as it would take the user along.
func (cs *composerState) watchSendWait(st *state.AppState, threadID string, send func(text, delivery string)) {
	cs.sendWaiting = func() {
		if cs.place != nil {
			cs.takeArrived(st)
		}
		if u := cs.uploads.Peek(); !waitBlocked(st, cs, threadID, cs.Attachments.Peek()) {
			send(u.Text, u.Delivery)
		}
	}
	if u := cs.uploads.Peek(); u.Waits.Peek() {
		u.SendBy(cs, cs.sendWaiting)
	}
	ui.Watch(cs.Draft.Get, func(text, _ string) {
		if u := cs.uploads.Peek(); u.Waits.Peek() && text != u.Text {
			u.Cancel()
		}
	})
	// The user sent it with what it had.
	type attached struct {
		files []composerAttachment
		links []protocol.LinkedThreadRef
	}
	ui.WatchFunc(func() attached {
		return attached{cs.Attachments.Get(), cs.LinkedThreads.Get()}
	}, func(now, was attached) {
		if slices.ContainsFunc(was.files, func(f composerAttachment) bool {
			return !slices.ContainsFunc(now.files, func(n composerAttachment) bool { return n.ID == f.ID })
		}) || slices.ContainsFunc(was.links, func(l protocol.LinkedThreadRef) bool { return !slices.Contains(now.links, l) }) {
			cs.uploads.Peek().Cancel()
		}
	}, nil)
	ui.OnCleanup(func() {
		u := cs.uploads.Peek()
		switch {
		case !u.SentBy(cs):
		case threadID == "" || cs.place == nil:
			u.Cancel()
		default:
			u.SendBy(cs, func() { cs.sendUnseen(st, threadID, u.Text, u.Delivery) })
		}
	})
}

// waitBlocked says to the user why a message that waited can't go with files, if
// so. Unlike a send that the user watches, it leaves no screenshot out.
func waitBlocked(st *state.AppState, settings *composerState, threadID string, files []composerAttachment) bool {
	if !slices.ContainsFunc(files, func(a composerAttachment) bool { return isImageMIME(a.MimeType) }) {
		return false
	}
	reason := composerImagesUnsupported(st, settings, threadID)
	if reason != "" {
		st.PushToast(state.ToastWarning, "Message not sent", reason+". The message is still in its chat.")
	}
	return reason != ""
}

// sendUnseen sends the draft of a thread whose composer doesn't show.
func (cs *composerState) sendUnseen(st *state.AppState, threadID, text, delivery string) {
	if st.ThreadDeleted(threadID) {
		return
	}
	settings, links, files := cs, cs.LinkedThreads.Peek(), cs.Attachments.Peek()
	if cs.gone {
		d := st.Draft(cs.place.chat)
		links, files = d.Links, composerFiles(d.Files)
		settings = newComposerStateFor(st, threadID) // as they are by now
	}
	text = strings.TrimSpace(text)
	if waitBlocked(st, settings, threadID, files) {
		return
	}
	if prompt, ok := CommandPrompt(text, SlashCommands(st, threadID)); ok {
		text = prompt
	}
	th, ok := st.FindThread(threadID)
	running := ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")
	if !sendThreadMessage(st, settings, threadID, protocol.ComposeMessageWithLinkedThreads(text, links), files, running, delivery) {
		return // It is still in its chat.
	}
	if cs.gone {
		st.SetDraft(cs.place.hub, cs.place.chat, state.ComposerDraft{})
		return
	}
	cs.loadDraft(state.ComposerDraft{})
}

// renderSendWait says that the message goes by itself, and takes that back.
func renderSendWait(cs *composerState, keyPrefix string) {
	ui.Show(func() bool { return cs.uploads.Get().Waits.Get() }, func() {
		p := ui.Untrack(theme.Current)
		ui.Row().Key(keyPrefix+"-send-wait").
			Style(style.Width(style.Fill), style.Padding(0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space8)).
			Children(func() {
				theme.Icon("clock", theme.IconControl, p.TextMuted)
				theme.Label(theme.Small, "Sends when the upload is done", p.TextSecondary).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0))
				theme.Button(keyPrefix+"-send-wait-cancel", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Don't send yet"}).
					OnClick(func() { cs.uploads.Peek().Cancel() })
			})
	})
}

// renderQueuedEdit says that the message box has a queued message, and takes it
// back to the thread's own draft.
func renderQueuedEdit(st *state.AppState, keyPrefix, threadID string) {
	if threadID == "" {
		return
	}
	ui.Show(func() bool {
		st.Track(state.DomainNav)
		return st.EditedQueued(threadID) != ""
	}, func() {
		ui.Row().Key(keyPrefix+"-queued-edit").
			Style(style.Width(style.Fill), style.Padding(0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space8)).
			Children(func() {
				theme.Icon("square.and.pencil", theme.IconControl, theme.Roles.TextMuted)
				theme.Small.Apply(ui.Text(func() string {
					st.TrackThreadMessages(threadID)
					return st.EditingTitle(threadID)
				})).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary }), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				theme.Button(keyPrefix+"-queued-edit-cancel", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Cancel edit"}).
					OnClick(func() { st.CancelQueuedEdit(threadID) })
			})
	})
}
