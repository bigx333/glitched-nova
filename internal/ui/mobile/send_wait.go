package mobile

import (
	"cmp"
	"context"
	"errors"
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
	threadID string
	text     string // the draft as it was sent
	delivery string // "steer", "queue", or "" for what the setting says then
	asks     bool   // the hub about its chat
	askedSeq uint64 // ThreadsSeq as it asked last, plus 1
}

// waits reports whether the draft that shows was sent already.
func (s *Shell) waits() bool {
	_ = s.track()
	return s.sendWaits[s.DraftChat] != nil
}

// waitToSend sends the draft that shows once its files are there. Sent again as
// it is, it goes as the user chose first.
func (s *Shell) waitToSend(w *sendWait) {
	if old := s.sendWaits[s.DraftChat]; old != nil && old.text == w.text {
		return
	}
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
		if st.ThreadDeleted(w.threadID) {
			s.cancelSendWait(chat)
			continue
		}
		files := s.filesOf(chat)
		failed := slices.ContainsFunc(files, func(f DraftFile) bool { return f.Err != "" })
		if !failed && slices.ContainsFunc(files, DraftFile.waiting) {
			continue
		}
		th, known := chatThread(st, w.threadID)
		if !failed && !known && w.threadID != "" {
			s.askForChat(st, chat, w)
			continue
		}
		s.cancelSendWait(chat)
		switch {
		case failed:
			st.PushToast(state.ToastError, "Message not sent", "A file could not be uploaded. The message is still in its chat.")
		case chat == s.DraftChat:
			picks := s
			if known {
				picks = new(Shell) // The chat may have changed since it was open.
			}
			provID, modelID, effort, speed, perm, hostID, projID := activeComposerConfig(st, picks, th)
			sendMobileMessage(st, s, w.threadID, provID, modelID, effort, speed, perm, hostID, projID, w.delivery)
		default:
			s.sendUnseen(st, chat, w, th, files)
		}
	}
}

// askForChat asks the hub for a chat that its lists leave out, or haven't
// brought yet. The watch of the state sends the message then. After an
// error it asks again once the hub sends its lists again, as it does when the
// connection is back.
func (s *Shell) askForChat(st *state.AppState, chat string, w *sendWait) {
	if w.asks || w.askedSeq == st.ThreadsSeq+1 || st.Connection != state.ConnConnected {
		return
	}
	w.asks, w.askedSeq = true, st.ThreadsSeq+1
	hub, at := st.PinHub(), st.HubEpoch()
	var th protocol.Thread
	st.RunBackend(0, func(ctx context.Context) (err error) {
		th, err = hub.GetThread(ctx, w.threadID)
		return err
	}, func(err error) {
		w.asks = false
		var no *protocol.RPCError
		switch {
		case at != st.HubEpoch() || s.sendWaits[chat] != w:
		case err == nil && th.ID == w.threadID:
			st.NoteArchived(th)
		case errors.As(err, &no) && no.Code == protocol.ErrCodeNotFound:
			s.cancelSendWait(chat)
			st.PushToast(state.ToastError, "Message not sent", "Its chat could not be loaded. The message is still there.")
		}
	})
}

// sendUnseen sends the draft of a chat that doesn't show.
func (s *Shell) sendUnseen(st *state.AppState, chat string, w *sendWait, th *protocol.Thread, files []DraftFile) {
	// s has the picks of the chat that shows.
	provID, modelID, effort, speed, perm, hostID, _ := activeComposerConfig(st, new(Shell), th)
	links, linked := linksOf(st, w.threadID, hostID, files)
	if !linked || filesBlocked(st, files, provID, hostID) {
		return
	}
	text := strings.TrimSpace(w.text)
	if prompt, ok := thread.CommandPrompt(text, thread.SlashCommands(st, w.threadID)); ok {
		text = prompt
	}
	atts := uploadedFiles(files)
	if st.PostMessage(protocol.MessageSendParams{
		ThreadID: w.threadID, Text: protocol.ComposeMessageWithLinkedThreads(text, links), AttachmentIDs: attachmentIDs(atts),
		Delivery:   cmp.Or(w.delivery, st.BusyDelivery(st.CanSteer(w.threadID, provID, hostID))),
		ProviderID: provID, ModelID: modelID, Effort: effort, Speed: speed, PermissionMode: perm,
	}, atts, th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "", true) {
		delete(s.Drafts, chat)
		s.keepDraftFiles(func(f DraftFile) bool { return f.Chat != chat })
	}
	s.touch()
}

// watchSendWait takes a message back once the user edits it.
func (s *Shell) watchSendWait() {
	// A new composition is already an edit, before it reaches the draft.
	ui.Watch(s.composerText.Composing, func(composing, _ bool) {
		if composing {
			s.cancelSendWait(s.DraftChat)
		}
	})
	ui.Watch(s.draftTextSig.Get, func(text, _ string) {
		if w := s.sendWaits[s.DraftChat]; w != nil && text != w.text {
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
