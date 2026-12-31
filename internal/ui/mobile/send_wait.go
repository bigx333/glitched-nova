package mobile

import (
	"slices"
	"strings"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// sendWait is a message that the user sent while its files uploaded. It stays
// the draft of its chat until they are there.
type sendWait struct {
	params protocol.MessageSendParams // without the files, and with the text as it was typed
	hostID string
	send   func() // sends the draft that shows
}

// waits reports whether the draft that shows was sent already.
func (s *Shell) waits() bool {
	_ = s.track()
	return s.sendWaits[s.DraftChat] != nil
}

func (s *Shell) waitToSend(w *sendWait) {
	if s.sendWaits == nil {
		s.sendWaits = make(map[string]*sendWait)
	}
	s.sendWaits[s.DraftChat] = w
	s.touch()
}

func (s *Shell) cancelSendWait(chat string) {
	if s.sendWaits[chat] != nil {
		delete(s.sendWaits, chat)
		s.touch()
	}
}

func (s *Shell) filesOf(chat string) []DraftFile {
	return slices.DeleteFunc(slices.Clone(s.files().Peek()), func(f DraftFile) bool { return f.Chat != chat })
}

// sendWaited sends each message whose files are there by now, once.
func (s *Shell) sendWaited(st *state.AppState) {
	for chat, w := range s.sendWaits {
		if hub, _, _ := strings.Cut(chat, " "); st.HubSwitching || hub != "" && hub != st.ActiveHub.ID {
			continue // until the user is back on its hub
		}
		files := s.filesOf(chat)
		failed := slices.ContainsFunc(files, func(f DraftFile) bool { return f.Err != "" })
		if !failed && slices.ContainsFunc(files, DraftFile.waiting) {
			continue
		}
		s.cancelSendWait(chat)
		switch {
		case failed:
			st.PushToast(state.ToastError, "Message not sent", "A file could not be uploaded. The message is still in its chat.")
		case chat == s.DraftChat:
			w.send()
		default:
			s.sendUnseen(st, chat, w, files)
		}
	}
}

// sendUnseen sends the draft of a chat that doesn't show.
func (s *Shell) sendUnseen(st *state.AppState, chat string, w *sendWait, files []DraftFile) {
	params := w.params
	if st.ThreadDeleted(params.ThreadID) {
		return
	}
	links, ok := linksOf(st, params.ThreadID, w.hostID, files)
	if !ok || filesBlocked(st, files, params.ProviderID, w.hostID) {
		return
	}
	if prompt, ok := thread.CommandPrompt(params.Text, thread.SlashCommands(st, params.ThreadID)); ok {
		params.Text = prompt
	}
	params.Text = protocol.ComposeMessageWithLinkedThreads(params.Text, links)
	atts := uploadedFiles(files)
	params.AttachmentIDs = attachmentIDs(atts)
	if params.Delivery == "" {
		params.Delivery = st.BusyDelivery(st.CanSteer(params.ThreadID, params.ProviderID, w.hostID))
	}
	delete(s.Drafts, chat)
	s.keepDraftFiles(func(f DraftFile) bool { return f.Chat != chat })
	th, ok := chatThread(st, params.ThreadID)
	st.PostMessage(params, atts, ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != ""), true)
	s.touch()
}

// watchSendWait takes a message back once the user edits it.
func (s *Shell) watchSendWait() {
	ui.Watch(s.draftTextSig.Get, func(text, _ string) {
		if w := s.sendWaits[s.DraftChat]; w != nil && strings.TrimSpace(text) != w.params.Text {
			s.cancelSendWait(s.DraftChat)
		}
	})
}

// renderSendWait says that the message goes by itself, and takes that back.
func renderSendWait(s *Shell) {
	ui.Show(s.waits, func() {
		ui.Row().Key("mobile-send-wait").
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 0, 0, 6), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).
			Children(func() {
				LabelBind(Meta, func() string { return "Sends when the upload is done" }, mygostyle.Color{}).Style(
					mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }),
					mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0),
				)
				Button("mobile-send-wait-cancel", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Don't send yet"}).
					OnClick(func() { s.cancelSendWait(s.DraftChat) })
			})
	})
}
