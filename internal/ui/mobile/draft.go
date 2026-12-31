package mobile

import (
	"cmp"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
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
		shows = now(state.DraftKey(hub, st.DraftChat(s.currentChatThreadID(st))))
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
		if s.DraftText != "" || st.IsOpenEdit(from) {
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

// ChatPlace is where a new chat is to run.
type ChatPlace struct{ HostID, ProjectID string }

// hasNewDraft reports whether something unsent waits in the new chat.
func (s *Shell) hasNewDraft() bool {
	hub, _, _ := strings.Cut(s.DraftChat, " ")
	chat := state.DraftKey(hub, "")
	return s.Drafts[chat] != "" || slices.ContainsFunc(s.files().Peek(), func(f DraftFile) bool { return f.Chat == chat })
}

func (s *Shell) addDraftFiles(st *state.AppState, to string, d state.ComposerDraft) {
	files := slices.Clone(s.files().Peek())
	add := func(f DraftFile) {
		s.draftFileKey++
		f.Chat, f.key = to, s.draftFileKey
		files = append(files, f)
	}
	for _, f := range d.Files {
		add(DraftFile{Attachment: f, HubID: st.ActiveHub.ID})
	}
	for _, th := range d.Links {
		add(DraftFile{Thread: th})
	}
	s.files().Set(files)
}

// addDraftText puts text above what the draft has.
func (s *Shell) addDraftText(to, text string) {
	if s.DraftChat == to {
		s.DraftText = state.JoinDrafts(text, s.DraftText)
	} else if text != "" {
		if s.Drafts == nil {
			s.Drafts = make(map[string]string)
		}
		s.Drafts[to] = state.JoinDrafts(text, s.Drafts[to])
	}
}

// addToDraft adds d to the draft of a thread of the active hub, or without one of
// the new chat.
func (s *Shell) addToDraft(st *state.AppState, threadID string, d state.ComposerDraft) {
	s.syncDraft(st)
	hub, _, _ := strings.Cut(s.DraftChat, " ")
	to := state.DraftKey(cmp.Or(st.ActiveHub.ID, hub), threadID)
	s.addDraftFiles(st, to, d)
	s.addDraftText(to, d.Text)
	if s.DraftChat == to && s.draftTextSig != nil {
		s.draftTextSig.Set(s.DraftText)
	}
	s.touch()
}

// editDrafts keeps the text of queued messages that are being edited.
func (s *Shell) editDrafts(st *state.AppState) state.EditDrafts {
	key := func(hubID, chat string) string {
		if hubID == st.ActiveHub.Key() {
			hubID = st.ActiveHub.ID
		}
		return state.DraftKey(hubID, chat)
	}
	add := func(hubID, chat string, d state.ComposerDraft) {
		s.syncDraft(st)
		to := key(hubID, chat)
		s.addDraftFiles(st, to, d)
		s.addDraftText(to, d.Text)
		syncSig(s.draftTextSig, s.DraftText)
		s.touch()
	}
	put := func(hubID, chat string, d state.ComposerDraft) {
		add(hubID, chat, d)
		if to := key(hubID, chat); s.DraftChat != to && s.Drafts[to] == "" {
			if s.Drafts == nil {
				s.Drafts = make(map[string]string)
			}
			s.Drafts[to] = "" // Without text it is an edit too.
		}
	}
	return state.EditDrafts{Put: put, AddToThread: add, Take: func(hubID, chat string) (d state.ComposerDraft) {
		from := key(hubID, chat)
		if d.Text = s.Drafts[from]; s.DraftChat == from {
			d.Text, s.DraftText = s.DraftText, ""
		}
		delete(s.Drafts, from)
		s.keepDraftFiles(func(f DraftFile) bool {
			if f.Chat != from {
				return true
			}
			if f.Thread != (protocol.LinkedThreadRef{}) {
				d.Links = append(d.Links, f.Thread)
			} else if f.uploaded() {
				d.Files = append(d.Files, f.Attachment)
			}
			return false
		})
		return d
	}}
}

// dismissLaunch dismisses a launch and puts what it was to do into the draft of
// a new chat, which opens if the launch was on the screen.
func (s *Shell) dismissLaunch(st *state.AppState, id string, captain bool) {
	if s == nil {
		st.DismissPendingLaunch(id)
		return
	}
	s.syncDraft(st)
	hub, _, _ := strings.Cut(s.DraftChat, " ")
	from, to := state.DraftKey(hub, id), state.DraftKey(hub, "")
	shown := s.currentChatThreadID(st) == id
	d := st.DismissPendingLaunch(id)
	if st.PendingLaunch(id) != nil {
		return // The device couldn't save the change.
	}
	typed := s.Drafts[from]
	if s.DraftChat == from {
		typed, s.DraftText = s.DraftText, ""
	}
	delete(s.Drafts, from)

	d.Text = state.JoinDrafts(d.Text, typed)
	if captain { // whose first message isn't one for a new chat
		s.keepDraftFiles(func(f DraftFile) bool { return f.Chat != from })
		d = state.ComposerDraft{}
	}
	files, kept := slices.Clone(s.files().Peek()), !d.Empty()
	for i := range files {
		if files[i].Chat == from {
			files[i].Chat, kept = to, true
		}
	}
	s.files().Set(files)
	s.addDraftFiles(st, to, d)
	s.leaveThread(st, id, captain)
	s.addDraftText(to, d.Text)
	switch {
	case !kept:
	case shown:
		s.startNewThread(st)
		if d.Start != nil {
			s.DraftHostID, s.DraftProjectID = d.Start.HostID, d.Start.ProjectID
		}
	default:
		if d.Start != nil && s.DraftChat != to {
			s.LeftIn = &ChatPlace{d.Start.HostID, d.Start.ProjectID}
		}
		st.PushToast(state.ToastInfo, "Your message is kept", "It is in the composer of a new thread.")
	}
	st.Touch(state.DomainThreads, state.DomainData, state.DomainNav)
	s.touch()
}
