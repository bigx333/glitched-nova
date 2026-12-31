package thread

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// draftPlace is the chat whose draft a composer shows.
type draftPlace struct {
	hub, chat string
	host      string // that New thread was to run on, as last looked at
	scratch   bool   // The user chose to work without a project.
}

// draftMove says what becomes of the draft as New thread goes to another project.
type draftMove int

const (
	draftPicked draftMove = iota // goes along, unless the project has its own
	draftJoins                   // goes along, together with the project's own
	draftStays
)

// unsent is what the composer holds, as it is kept.
func (cs *composerState) unsent() state.ComposerDraft {
	d := state.ComposerDraft{Text: cs.Draft.Get(), Start: cs.pendingStart}
	if links := cs.LinkedThreads.Get(); len(links) > 0 {
		d.Links = links
	}
	for _, a := range cs.Attachments.Get() {
		d.Files = append(d.Files, a.file())
	}
	if d.Start == nil && strings.HasPrefix(cs.place.chat, state.NewThreadChat("")) {
		d.Start = cs.start()
	}
	return d
}

// start is where the new thread is to run, or nil if there is no project yet.
func (cs *composerState) start() *protocol.ThreadCreateParams {
	cs.BranchRev.Get() // A pick may be the branch shown already.
	p := &protocol.ThreadCreateParams{
		ProjectID: cs.ProjectID.Get(), HostID: cs.HostID.Get(),
		WorktreeMode: cs.RunOn.Get(), WorktreePath: cs.WorktreePath.Get(),
	}
	if branch := cs.Branch.Get(); cs.UserPickedBranch {
		p.BaseBranch = branch
	}
	if skip := cs.SkipProjectSetup.Get(); p.ProjectID == "" && !skip {
		return nil
	}
	return p
}

// takeDraft gives a composer that isn't mounted yet the draft of chat.
func (cs *composerState) takeDraft(st *state.AppState, chat string) state.ComposerDraft {
	chat = st.DraftChat(chat)
	d := st.Draft(chat)
	cs.place = &draftPlace{hub: st.ActiveHub.Key(), chat: chat, host: cs.HostID.Peek()}
	cs.Draft = ui.NewSignal(d.Text)
	cs.LinkedThreads = ui.NewSignalFunc(d.Links, slices.Equal)
	cs.Attachments = ui.NewSignalFunc(composerFiles(d.Files), nil)
	cs.uploads = ui.NewSignal(st.DraftUploads(cs.place.hub, chat))
	cs.PendingCaretEnd = d.Text != ""
	return d
}

func (a composerAttachment) file() protocol.Attachment {
	return protocol.Attachment{ID: a.ID, Filename: a.Filename, LocalPath: a.Path, MimeType: a.MimeType, Size: a.Size, SHA256: a.SHA256}
}

func composerFiles(files []protocol.Attachment) []composerAttachment {
	var out []composerAttachment
	for _, f := range files {
		out = append(out, composerAttachment{ID: f.ID, Filename: f.Filename, Path: f.LocalPath, MimeType: f.MimeType, Size: f.Size, SHA256: f.SHA256})
	}
	return out
}

func (cs *composerState) loadDraft(d state.ComposerDraft) {
	cs.resetDraft(d.Text)
	cs.editor.caretToEnd()
	cs.LinkedThreads.Set(d.Links)
	cs.Attachments.Set(composerFiles(d.Files))
}

// keepDraft keeps what the composer holds from now on, also after it is gone.
func (cs *composerState) keepDraft(c *ui.Context, st *state.AppState) {
	ui.Effect(func() {
		d, projectID := cs.unsent(), cs.ProjectID.Get()
		ui.Untrack(func() bool {
			home := strings.HasPrefix(cs.place.chat, state.NewThreadChat(""))
			// It is about to go to another project otherwise.
			if !home || cs.pendingStart != nil || cs.place.chat == state.NewThreadChat(projectID) {
				st.SetDraft(cs.place.hub, cs.place.chat, d)
			}
			return true
		})
	})
	ui.OnCleanup(func() {
		cs.gone = true
		st.SetDraft(cs.place.hub, cs.place.chat, ui.Untrack(cs.unsent))
	})
	ui.Watch(func() string {
		st.Track(state.DomainNav)
		return st.DraftChat(cs.place.chat)
	}, func(chat, _ string) { cs.followEdit(st, chat) })
	// What others added to the draft, as a file that arrives late, and the previews of those
	// that a draft brought back.
	ui.Watch(func() uint64 {
		return st.Track(state.DomainNav, state.DomainData) + sentThumbsRev.Get() + sentCardsRev.Get() + uint64(len(cs.Attachments.Get()))
	}, func(_, _ uint64) {
		cs.takeArrived(st)
		if filled := withPreviews(c, st, cs.Attachments.Peek()); !slices.Equal(filled, cs.Attachments.Peek()) {
			cs.Attachments.Set(filled)
		}
	})
}

// followEdit shows the draft of a queued message that is to be edited, or the
// thread's own again. The one that goes is kept already.
func (cs *composerState) followEdit(st *state.AppState, chat string) {
	if chat == cs.place.chat || cs.place.hub != st.ActiveHub.Key() {
		return
	}
	cs.goTo(st, &draftPlace{hub: cs.place.hub, chat: chat, host: cs.place.host})
	cs.loadDraft(st.Draft(chat))
	if cs.Editor.Valid() {
		cs.Editor.Focus()
	}
}

func (cs *composerState) takeArrived(st *state.AppState) {
	if st.ActiveHub.Key() != cs.place.hub {
		return
	}
	more := st.TakeArrived(cs.place.chat)
	if more.Text != "" {
		cs.resetDraft(state.JoinDrafts(cs.Draft.Peek(), more.Text))
	}
	if len(more.Links) > 0 {
		cs.LinkedThreads.Set(slices.Concat(cs.LinkedThreads.Peek(), more.Links))
	}
	if len(more.Files) > 0 {
		cs.Attachments.Set(slices.Concat(cs.Attachments.Peek(), composerFiles(more.Files)))
	}
}

func withPreviews(c *ui.Context, st *state.AppState, atts []composerAttachment) []composerAttachment {
	atts = slices.Clone(atts)
	for i := range atts {
		f := atts[i].file()
		if atts[i].Thumb == nil {
			atts[i].Thumb = sentAttachmentThumbCtx(c, st, f)
		}
		if atts[i].Card == nil && isAnnotationAttachment(f) {
			atts[i].Card, _ = sentAnnotationCard(c, st, f)
		}
	}
	return atts
}

// left reports whether the composer doesn't show the draft of u any more.
func (cs *composerState) left(st *state.AppState, u *state.DraftUploads) bool {
	return u.Chat != "" && (cs.gone || u != cs.uploads.Peek() || u.Hub != st.ActiveHub.Key())
}

// attach adds an uploaded file to the draft that it was picked for.
func (cs *composerState) attach(st *state.AppState, u *state.DraftUploads, a composerAttachment) {
	if u = st.UploadsNow(u); cs.left(st, u) {
		st.AddToDraft(u.Hub, u.Chat, state.ComposerDraft{Files: []protocol.Attachment{a.file()}})
		return
	}
	cs.Attachments.Update(func(prev []composerAttachment) []composerAttachment {
		return append(slices.Clone(prev), a)
	})
	cs.AttachPathText.Set("")
	cs.ShowAttachBar.Set(false)
}

// goTo shows the uploads of the draft at place, which is New thread's. What
// waited to be sent was for where it was.
func (cs *composerState) goTo(st *state.AppState, place *draftPlace) {
	cs.uploads.Peek().Cancel()
	cs.place = place
	cs.uploads.Set(st.DraftUploads(place.hub, place.chat))
}

// moveDraft shows the draft of the chosen project's next new thread.
func (cs *composerState) moveDraft(st *state.AppState, how draftMove) {
	defer func() { cs.place.host, cs.place.scratch = cs.HostID.Peek(), cs.SkipProjectSetup.Peek() }()
	from, to := cs.place, state.NewThreadChat(cs.ProjectID.Peek())
	if to == from.chat {
		return
	}
	if from.chat == state.NewThreadChat("") && !from.scratch && how == draftPicked {
		how = draftJoins // There was no project yet when it was written.
	}
	there := st.Draft(to)
	if how == draftStays || how == draftPicked && !there.Empty() {
		// What is left is kept already, as it was before the choice.
		cs.goTo(st, &draftPlace{hub: from.hub, chat: to})
		cs.loadDraft(there)
		if there.Start != nil && (how == draftStays || cs.HostID.Peek() == from.host) {
			cs.startWith(st, there.Start)
		} else if there.Start != nil {
			cs.runAs(there.Start) // The machine was chosen just now.
		}
		return
	}
	d := ui.Untrack(cs.unsent)
	st.SetDraft(from.hub, from.chat, state.ComposerDraft{})
	from.chat = to
	cs.uploads.Set(st.MoveDraftUploads(cs.uploads.Peek(), to)) // The files on their way go along.
	if !there.Empty() {
		d = state.JoinComposerDrafts(there, d)
		cs.loadDraft(d)
	}
	st.SetDraft(from.hub, to, d)
}

// resume takes over where the new thread of d was to run, or else start, once
// that can be told.
func (cs *composerState) resume(d state.ComposerDraft, start *protocol.ThreadCreateParams) {
	if cs.pendingStart = d.Start; d.Start == nil && start != nil && start.ProjectID != "" {
		cs.pendingStart = start
	}
}

// startWith chooses where a new thread was to run. If its project is gone, the
// choice stays as it is.
func (cs *composerState) startWith(st *state.AppState, p *protocol.ThreadCreateParams) {
	if p.ProjectID == "" {
		if host := st.NormalizeLaunchHostID(p.HostID); host != cs.HostID.Peek() {
			selectHomeHost(st, cs, host)
		}
		cs.pickScratch()
		return
	}
	// A sandbox clones a project that has no folder on any machine.
	host := st.NormalizeLaunchHostID(p.HostID)
	ok := slices.ContainsFunc(st.ProjectsForHost(host), func(pr protocol.Project) bool { return pr.ID == p.ProjectID })
	if !ok {
		host, ok = st.LaunchHostOf(p.ProjectID, p.HostID)
	}
	if ok {
		cs.goToProjectOn(st, p.ProjectID, host)
		cs.runAs(p)
	}
}

// runAs sets the worktree and branch of p, which only mean something on its machine.
func (cs *composerState) runAs(p *protocol.ThreadCreateParams) {
	if p.WorktreeMode == "" || p.ProjectID == "" || p.HostID != cs.HostID.Peek() {
		return
	}
	cs.RunOn.Set(p.WorktreeMode)
	cs.WorktreePath.Set(p.WorktreePath)
	if p.BaseBranch != "" {
		cs.Branch.Set(p.BaseBranch)
		cs.UserPickedBranch = true
	}
}
