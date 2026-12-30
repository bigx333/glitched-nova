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
	now := func(chat string) string {
		of, id, ok := strings.Cut(chat, " ")
		if ok && cmp.Or(of, hub) == hub {
			// A chat that was launching goes on as its thread.
			return hub + " " + cmp.Or(st.LaunchedThread(id), id)
		}
		return chat
	}
	for chat, text := range s.Drafts {
		if to := now(chat); to != chat {
			delete(s.Drafts, chat)
			s.Drafts[to] = joinDrafts(s.Drafts[to], text)
		}
	}
	shows := now(s.DraftChat)
	if s.ActiveThreadID != "" || s.ComposingNew || s.ActiveTab == TabChat {
		shows = now(hub + " " + s.currentChatThreadID(st))
	}
	from := cmp.Or(now(s.DraftChat), shows) // The first chat takes what is there.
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
	s.DraftText = joinDrafts(s.DraftText, s.Drafts[shows])
	delete(s.Drafts, shows)
	s.DraftChat = shows
	s.files().Set(files)
}

// joinDrafts keeps both texts, as when a thread had a draft before Nova knew
// that it came from a launch that had one too.
func joinDrafts(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "\n\n" + b
}

// shownFiles are the files of the draft in the composer.
func (s *Shell) shownFiles() []DraftFile {
	return slices.DeleteFunc(slices.Clone(s.files().Get()), func(f DraftFile) bool { return f.Chat != s.DraftChat })
}
