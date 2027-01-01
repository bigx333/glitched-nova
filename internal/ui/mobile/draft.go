package mobile

import (
	"cmp"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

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
	now := func(chat string) string {
		key := st.DraftKeyNow(chat, hub)
		if of, id, _ := strings.Cut(key, " "); of == hub && state.IsPendingLaunchID(id) && st.LaunchedThread(id) == "" {
			return state.DraftKey(hub, "") // The hub no longer knows which thread that was.
		}
		return key
	}
	for key, text := range maps.Clone(s.Drafts) {
		if to := now(key); to != key {
			delete(s.Drafts, key)
			s.Drafts[to] = state.JoinDrafts(s.Drafts[to], text)
		}
	}
	state.MoveDrafts(st, s.newStarts, hub, func(there, p *protocol.ThreadCreateParams) *protocol.ThreadCreateParams { return cmp.Or(there, p) })
	state.MoveDrafts(st, s.sendWaits, hub, func(_, w *sendWait) *sendWait { return w })
	shows := now(s.DraftChat)
	open := s.ActiveThreadID != "" || s.ComposingNew || s.ActiveTab == TabChat
	if open {
		shows = now(state.DraftKey(hub, st.DraftChat(s.currentChatThreadID(st))))
	}
	from := cmp.Or(now(s.DraftChat), shows) // The first chat takes what is there.
	if !open || shows != from {
		s.leaveLateSend(st)
	}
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

// hasNewDraft reports whether something unsent waits in the new chat.
func (s *Shell) hasNewDraft(st *state.AppState) bool {
	chat := state.DraftKey(st.ActiveHub.ID, "")
	return s.Drafts[chat] != "" || s.DraftChat == chat && s.DraftText != "" || slices.ContainsFunc(s.files().Peek(), func(f DraftFile) bool { return f.Chat == chat })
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
	}, ForgetHub: func(hubID string) {
		ofHub := func(key string) bool { return strings.HasPrefix(key, state.DraftKey(hubID, "")) }
		state.DropHubDrafts(s.Drafts, hubID)
		state.DropHubDrafts(s.newStarts, hubID)
		state.DropHubDrafts(s.sendWaits, hubID)
		s.keepDraftFiles(func(f DraftFile) bool { return !ofHub(f.Chat) })
		if ofHub(s.DraftChat) {
			s.DraftText, s.DraftChat = "", ""
			syncSig(s.draftTextSig, "")
		}
		s.touch()
	}}
}

// LoadDrafts takes over the drafts kept from before the app was closed, and gives
// keep all of them whenever there is something new to keep.
func (s *Shell) LoadDrafts(kept map[string]state.ComposerDraft, keep func(map[string]state.ComposerDraft)) {
	s.keepDrafts, s.keptDrafts = keep, kept
	s.Drafts, s.newStarts = make(map[string]string), make(map[string]*protocol.ThreadCreateParams)
	var files []DraftFile
	for key, d := range kept {
		hub, chat, _ := strings.Cut(key, " ")
		if s.Drafts[key] = d.Text; (chat == "" || strings.HasPrefix(chat, state.NewThreadChat(""))) && d.Start != nil {
			s.newStarts[key] = d.Start
		}
		for _, a := range d.Files {
			f := DraftFile{Attachment: a, Path: a.LocalPath, HubID: hub, Chat: key}
			f.Attachment.LocalPath = ""
			if _, err := os.Stat(f.Path); err != nil && f.uploaded() {
				f.Path = "" // The hub has it.
			} else if err != nil {
				f.Err = fileGone
			}
			files = append(files, f)
		}
		for _, th := range d.Links {
			files = append(files, DraftFile{Thread: th, Chat: key})
		}
	}
	s.RestoreDraftFiles(files)
}

// allDrafts are the drafts of all hubs, to keep them. A file that the hub doesn't
// have yet has no ID, and LocalPath is the picker's copy.
func (s *Shell) allDrafts(st *state.AppState) map[string]state.ComposerDraft {
	all := make(map[string]state.ComposerDraft)
	hub := st.ActiveHub.ID
	change := func(key string, edit func(*state.ComposerDraft)) {
		if of, id, _ := strings.Cut(key, " "); of == hub && st.ThreadDeleted(id) {
			return
		}
		d := all[key]
		edit(&d)
		all[key] = d
	}
	addText := func(key, text string) {
		if strings.TrimSpace(text) != "" || st.IsOpenEdit(key) {
			change(key, func(d *state.ComposerDraft) { d.Text = text })
		}
	}
	for key, text := range s.Drafts {
		addText(key, text)
	}
	addText(s.DraftChat, s.DraftText)
	for _, f := range s.files().Peek() {
		if f.Thread.ThreadID != "" {
			change(f.Chat, func(d *state.ComposerDraft) { d.Links = append(d.Links, f.Thread) })
		} else if f.uploaded() || f.Path != "" {
			f.Attachment.LocalPath = f.Path
			change(f.Chat, func(d *state.ComposerDraft) { d.Files = append(d.Files, f.Attachment) })
		}
	}
	for key, d := range all {
		d.Start = s.newStarts[key]
		all[key] = d
	}
	return all
}

// noteNewStart notes where the new chat is to run while something unsent is in it.
func (s *Shell) noteNewStart(st *state.AppState) {
	key := state.DraftKey(st.ActiveHub.ID, "")
	if s.DraftChat != key || s.DraftSettingsOf != "" || s.addingProject || s.picksHub != st.ActiveHub.ID {
		return // The picks are of something else.
	}
	p := protocol.ThreadCreateParams{HostID: s.DraftHostID, ProjectID: s.DraftProjectID}
	if w := s.DraftWork; w.HostID == p.HostID && w.ProjectID == p.ProjectID {
		p.WorktreeMode, p.WorktreePath, p.BaseBranch = w.Mode, w.Path, w.Branch
	}
	if delete(s.newStarts, key); (strings.TrimSpace(s.DraftText) != "" || len(s.filesOf(key)) > 0) && p.HostID+p.ProjectID+p.WorktreeMode != "" {
		s.setNewStart(key, &p)
	}
}

func (s *Shell) setNewStart(key string, p *protocol.ThreadCreateParams) {
	if s.newStarts == nil {
		s.newStarts = make(map[string]*protocol.ThreadCreateParams)
	}
	s.newStarts[key] = p
}

// ChatPlace is where a new chat is to run.
type ChatPlace struct{ HostID, ProjectID string }

// RestoreNewStart puts back where the new chat of a hub was to run, as an older app
// saved it.
func (s *Shell) RestoreNewStart(hubID string, at ChatPlace) {
	s.setNewStart(state.DraftKey(hubID, ""), &protocol.ThreadCreateParams{HostID: at.HostID, ProjectID: at.ProjectID})
}

// resumeNewStart has the new chat run where what waits in it was to. It reports
// false if nothing does.
func (s *Shell) resumeNewStart(st *state.AppState) bool {
	p := s.newStarts[state.DraftKey(st.ActiveHub.ID, "")]
	if p == nil || !s.hasNewDraft(st) {
		return false
	}
	s.useNewStart(p)
	return true
}

func (s *Shell) useNewStart(p *protocol.ThreadCreateParams) {
	s.DraftHostID, s.DraftProjectID = p.HostID, p.ProjectID
	s.DraftWork = WorkPick{HostID: p.HostID, ProjectID: p.ProjectID, Mode: p.WorktreeMode, Path: p.WorktreePath, Branch: p.BaseBranch}
}

// LaunchDrafts snapshots the composer before a synchronous outbox change.
func (s *Shell) LaunchDrafts(st *state.AppState) map[string]state.ComposerDraft {
	s.noteNewStart(st)
	return s.allDrafts(st)
}

// switchNewDraft keeps the other project's text, files and worktree together
// when editing a failed launch. Picking that project brings them back.
func (s *Shell) switchNewDraft(st *state.AppState, project string, editing bool) {
	hub := st.ActiveHub.ID
	current := state.DraftKey(hub, "")
	want := state.DraftKey(hub, state.NewThreadChat(project))
	next := s.newStarts[want]
	if !editing && next == nil {
		return // An ordinary project pick takes the draft along.
	}
	s.noteNewStart(st)
	old := s.newStarts[current]
	if old == nil && s.hasNewDraft(st) {
		old = &protocol.ThreadCreateParams{} // A scratch draft.
		s.setNewStart(current, old)
	}
	if next == nil && (old == nil || old.ProjectID == project) {
		return
	}
	if s.Drafts == nil {
		s.Drafts = make(map[string]string)
	}
	shown := s.DraftChat == current
	if shown {
		s.Drafts[current] = s.DraftText
	}
	files := slices.Clone(s.files().Peek())
	move := func(from, to string) {
		s.Drafts[to] = s.Drafts[from]
		delete(s.Drafts, from)
		s.newStarts[to] = s.newStarts[from]
		delete(s.newStarts, from)
		for i := range files {
			if files[i].Chat == from {
				files[i].Chat = to
			}
		}
	}
	s.cancelSendWait(current)
	if old != nil && old.ProjectID != project {
		move(current, state.DraftKey(hub, state.NewThreadChat(old.ProjectID)))
	}
	if next != nil {
		move(want, current)
	}
	if shown {
		s.DraftText = s.Drafts[current]
		delete(s.Drafts, current)
		syncSig(s.draftTextSig, s.DraftText)
	}
	s.files().Set(files)
	if next != nil && shown {
		s.useNewStart(next)
	}
}

// NoteDrafts has the drafts kept if they changed.
func (s *Shell) NoteDrafts(st *state.AppState) {
	if s.noteNewStart(st); s.keepDrafts == nil {
		return
	}
	all := s.allDrafts(st)
	if maps.EqualFunc(all, s.keptDrafts, func(d, was state.ComposerDraft) bool { d.At = was.At; return reflect.DeepEqual(d, was) }) {
		return
	}
	now := time.Now()
	for key, d := range all {
		was, had := s.keptDrafts[key]
		if d.At = was.At; !had || !reflect.DeepEqual(d, was) {
			d.At = now
		}
		all[key] = d
	}
	s.keptDrafts = all
	s.keepDrafts(all)
}

// watchDrafts keeps the drafts as they change.
func (s *Shell) watchDrafts(st *state.AppState) {
	ui.Effect(func() {
		_, _, _, _ = st.TrackAll(), s.track(), s.draftTextSig.Get(), s.files().Get()
		ui.Untrack(func() bool {
			// The new chat can show without a call of startNewThread, as after a start.
			if s.DraftChat != s.notedChat && s.picksHub == st.ActiveHub.ID && s.DraftChat == state.DraftKey(st.ActiveHub.ID, "") && s.DraftSettingsOf+s.DraftHostID+s.DraftProjectID == "" && s.resumeNewStart(st) {
				s.touch()
			}
			s.notedChat = s.DraftChat
			s.NoteDrafts(st)
			return true
		})
	})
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
	if pl := st.PendingLaunch(id); pl != nil && pl.CanEditPrompt() {
		s.switchNewDraft(st, pl.ProjectID, true)
	}
	d := st.EditPendingLaunch(id)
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
	if d.Start != nil && kept {
		s.setNewStart(to, d.Start)
	}
	switch {
	case !kept:
	case shown:
		s.startNewThread(st)
		if d.Start != nil {
			s.useNewStart(d.Start)
		}
	default:
		st.PushToast(state.ToastInfo, "Your message is kept", "It is in the composer of a new thread.")
	}
	st.Touch(state.DomainThreads, state.DomainData, state.DomainNav)
	s.touch()
}
