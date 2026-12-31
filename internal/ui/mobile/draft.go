package mobile

import (
	"cmp"
	"slices"
	"strings"

	"glitched-nova/internal/ui/state"
)

// Each chat of each hub has its own draft. DraftText is that of DraftChat, the
// chat that shows or did last, and Drafts holds the others. The files of all
// drafts are in one list, so that uploads go on in chats that don't show.

// syncDraft puts the draft of the chat that shows into the composer.
func (s *Shell) syncDraft(st *state.AppState) {
	hub, _, _ := strings.Cut(s.DraftChat, " ")
	hub = cmp.Or(st.ActiveHub.ID, hub) // It is empty until the hubs are loaded.
	now := func(chat string) string { return st.DraftKeyNow(chat, hub) }
	state.MoveDrafts(st, s.Drafts, hub, state.JoinDrafts)
	state.MoveDrafts(st, s.sendWaits, hub, func(_, w *sendWait) *sendWait { return w })
	shows := now(s.DraftChat)
	open := s.ActiveThreadID != "" || s.ComposingNew || s.ActiveTab == TabChat
	if open {
		shows = now(state.DraftKey(hub, s.currentChatThreadID(st)))
	}
	from := cmp.Or(now(s.DraftChat), shows) // The first chat takes what is there.
	if w := s.sendWaits[from]; w != nil && w.threadID == "" && (!open || shows != from) {
		s.cancelSendWait(from) // It would take the user to its new chat.
	}
	files, same := slices.Clone(s.files().Peek()), shows == s.DraftChat && s.Drafts[shows] == ""
	for i, f := range files {
		files[i].Chat = cmp.Or(now(f.Chat), from)
		same = same && files[i].Chat == f.Chat
	}
	if same {
		return
	}
	if shows != from {
		if s.Drafts == nil {
			s.Drafts = make(map[string]string)
		}
		if s.DraftText != "" {
			s.Drafts[from] = s.DraftText
		}
		s.DraftText = ""
	}
	s.DraftText = state.JoinDrafts(s.DraftText, s.Drafts[shows])
	delete(s.Drafts, shows)
	s.DraftChat = shows
	s.files().Set(files)
}

// shownFiles are the files of the draft in the composer.
func (s *Shell) shownFiles() []DraftFile {
	return slices.DeleteFunc(slices.Clone(s.files().Get()), func(f DraftFile) bool { return f.Chat != s.DraftChat })
}
