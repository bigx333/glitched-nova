package state

import "glitched-nova/internal/protocol"

// lastStarted is the newest thread that the user started, not an agent, or nil.
func (s *AppState) lastStarted() *protocol.Thread {
	var last *protocol.Thread
	for i := range s.Threads {
		th := &s.Threads[i]
		if (th.Kind != "" && th.Kind != protocol.ThreadKindThread) || th.Subagent != nil ||
			th.ParentThreadID != "" || th.CaptainID != "" || th.AutomationID != "" {
			continue
		}
		if last == nil || th.CreatedAt.After(last.CreatedAt) {
			last = th
		}
	}
	return last
}

// NewThreadStart is where a new thread starts: in the project that was just
// added, where something unsent waits, in that of the thread the user is in or
// in the one used last. It is nil if there is none of these.
func (s *AppState) NewThreadStart() *protocol.ThreadCreateParams {
	of := func(th *protocol.Thread) *protocol.ThreadCreateParams {
		p := &protocol.ThreadCreateParams{ProjectID: th.ProjectID}
		if host := s.NormalizeLaunchHostID(th.HostID); !s.IsCloudProviderHost(host) {
			p.HostID = host
		}
		if _, ok := s.LaunchHostOf(p.ProjectID, p.HostID); !ok {
			return nil
		}
		return p
	}
	if s.addedProject != "" {
		return &protocol.ThreadCreateParams{ProjectID: s.addedProject}
	}
	if project, ok := s.LeftNewThread(); ok {
		return &protocol.ThreadCreateParams{ProjectID: project}
	}
	if th, ok := s.FindThread(s.LastThreadID); ok {
		if here := of(th); here != nil {
			return here
		}
	}
	if last := s.lastStarted(); last != nil {
		return of(last)
	}
	return nil
}

// ComposeInProject has new threads start in a project that was just added, until
// the user opens another thread.
func (s *AppState) ComposeInProject(id string) {
	s.addedProject, s.projectAdded = id, id != ""
	s.Touch(DomainNav)
}

// TakeAddedProject hands a project that was just added to the composer of a new
// thread that shows.
func (s *AppState) TakeAddedProject() string {
	if !s.projectAdded {
		return ""
	}
	s.projectAdded = false
	return s.addedProject
}

// launchDraft is what the user wrote for a thread that doesn't start.
func (s *AppState) launchDraft(pl *PendingLaunch) ComposerDraft {
	if pl == nil || pl.Kind == protocol.ThreadKindCaptain {
		return ComposerDraft{}
	}
	from := protocol.ThreadCreateParams{HostID: pl.HostID, ProjectID: pl.ProjectID, WorktreeMode: pl.WorktreeMode}
	if pl.request != nil && pl.request.Thread != nil {
		from = *pl.request.Thread
	}
	d := ComposerDraft{Files: pl.Attachments, Start: &protocol.ThreadCreateParams{
		HostID: from.HostID, ProjectID: from.ProjectID, WorktreeMode: from.WorktreeMode, WorktreePath: from.WorktreePath, BaseBranch: from.BaseBranch,
	}}
	d.Links, d.Text = protocol.SplitMessageLinkedThreads(pl.InitialPrompt)
	return JoinComposerDrafts(d, s.Draft(pl.ID)) // and what was typed since
}

// DismissLaunchToDraft dismisses a launch and puts what it was to do into the
// composer of a new thread, which opens if the launch was on the screen.
func (s *AppState) DismissLaunchToDraft(id string) {
	d := s.launchDraft(s.PendingLaunch(id))
	if !s.takeLaunch(id, &d) {
		return
	}
	r := s.ActiveRoute()
	shown := r.Kind == RouteThread && r.ID == id
	if d.Empty() {
		s.dismissLaunch(id)
		return
	}
	// The draft is there before the thread goes and a new one opens.
	to := DraftKey(s.ActiveHub.Key(), NewThreadChat(d.Start.ProjectID))
	s.addDraft(to, d)
	if s.drafts.moved == nil {
		s.drafts.moved = make(map[string]string)
	}
	s.drafts.moved[DraftKey(s.ActiveHub.Key(), id)] = to
	s.moveUploads(DraftKey(s.ActiveHub.Key(), id), to)
	if shown {
		s.addedProject = d.Start.ProjectID
	}
	s.dismissLaunch(id)
	if !shown {
		s.PushToast(ToastInfo, "Your message is kept", "It is in the composer of a new thread.")
	}
}
