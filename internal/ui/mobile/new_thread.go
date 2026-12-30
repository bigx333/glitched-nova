package mobile

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// newThreadParams is what the new chat would start with now.
func (s *Shell) newThreadParams(st *state.AppState) protocol.ThreadCreateParams {
	p := protocol.ThreadCreateParams{
		HostID:    cmp.Or(st.NormalizeLaunchHostID(s.DraftHostID), s.DraftHostID),
		ProjectID: s.DraftProjectID,
	}
	if s.DraftSettingsOf == "" {
		p.ProviderID, p.ModelID, p.Effort = s.DraftProviderID, s.DraftModelID, s.DraftEffort
		p.Speed, p.PermissionMode = s.DraftSpeed, s.DraftPermission
	}
	return s.completeNewThread(st, p)
}

func (s *Shell) completeNewThread(st *state.AppState, p protocol.ThreadCreateParams) protocol.ThreadCreateParams {
	return completeWork(st, s.pickedWork(st, p), &s.gitLookup)
}

// completeWork completes p, which has what was picked for something new.
func completeWork(st *state.AppState, p protocol.ThreadCreateParams, git *gitLookup) protocol.ThreadCreateParams {
	p = thread.NewThreadParams(st, p, git.of(st, p))
	if p.WorktreeMode != "worktree" && !st.IsCloudProviderHost(p.HostID) {
		p.BaseBranch = "" // The hub looks which one the folder has.
	}
	return p
}

// gitLookup asks Git about the project that something new starts in.
type gitLookup struct {
	gitAsked    projectFolder // that Git is being asked about
	gitQuestion int           // counts the times it was
	gitFolder   projectFolder // that projectGit is of
	projectGit  thread.ProjectGit
}

// of is what Git said of the project of p, if it has been asked.
func (g *gitLookup) of(st *state.AppState, p protocol.ThreadCreateParams) thread.ProjectGit {
	if folderOf(st, p.HostID, p.ProjectID) == g.gitFolder {
		return g.projectGit
	}
	return thread.ProjectGit{}
}

// checking reports whether Git hasn't said yet if p can have a worktree.
func (g *gitLookup) checking(st *state.AppState, p protocol.ThreadCreateParams) bool {
	folder := folderOf(st, p.HostID, p.ProjectID)
	return folder.root != "" && folder == g.gitAsked && folder != g.gitFolder && !st.IsCloudProviderHost(p.HostID)
}

// forget drops the answer that is on its way.
func (g *gitLookup) forget() {
	g.gitQuestion++
	g.gitAsked = projectFolder{}
}

// forgetPicks lets a new chat start with the defaults again.
func (s *Shell) forgetPicks() {
	s.DraftSettingsOf, s.DraftProviderID, s.DraftModelID = "", "", ""
	s.DraftEffort, s.DraftSpeed, s.DraftPermission, s.draftBeforePlan = "", "", "", ""
	s.DraftWork = WorkPick{}
}

// draftPicks are the composer's settings.
type draftPicks struct {
	of, provider, model string
	effort              protocol.ReasoningEffort
	speed               protocol.ModelSpeed
	permission, before  protocol.PermissionMode
	host, project       string
	work                WorkPick
}

func (s *Shell) picks() draftPicks {
	return draftPicks{s.DraftSettingsOf, s.DraftProviderID, s.DraftModelID, s.DraftEffort, s.DraftSpeed, s.DraftPermission, s.draftBeforePlan, s.DraftHostID, s.DraftProjectID, s.DraftWork}
}

func (s *Shell) setPicks(p draftPicks) {
	s.DraftSettingsOf, s.DraftProviderID, s.DraftModelID = p.of, p.provider, p.model
	s.DraftEffort, s.DraftSpeed, s.DraftPermission, s.draftBeforePlan = p.effort, p.speed, p.permission, p.before
	s.DraftHostID, s.DraftProjectID, s.DraftWork = p.host, p.project, p.work
}

// projectFolder is a project's folder on a machine of a hub.
type projectFolder struct{ hub, host, root string }

// folderOf is the folder to ask Git about, or none, as on a sleeping machine.
func folderOf(st *state.AppState, hostID, projectID string) projectFolder {
	for _, proj := range st.ProjectsForHost(hostID) {
		if proj.ID != projectID || strings.TrimSpace(proj.RootPath) == "" {
			continue
		}
		if st.IsCloudProviderHost(hostID) {
			hostID = proj.HostID // The sandbox isn't there yet.
		}
		if st.SameHost(hostID, "") {
			hostID = "" // which has several names
		}
		if !st.BoatHostStatus(hostID).DeferReads {
			return projectFolder{st.ActiveHub.ID, hostID, proj.RootPath}
		}
	}
	return projectFolder{}
}

// watchNewThread asks the machine of the new chat for its models, and Git about
// the project, now and when another is chosen.
func (s *Shell) watchNewThread(st *state.AppState) {
	ui.Watch(func() string {
		_ = st.Track(state.DomainData, state.DomainConnection)
		_ = s.track()
		return s.newThreadParams(st).HostID
	}, func(host, _ string) { s.loadHostProviders(st, host) })
	ui.Watch(func() projectFolder {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		_ = s.track()
		p := s.newThreadParams(st)
		return folderOf(st, p.HostID, p.ProjectID)
	}, func(folder, _ projectFolder) { s.askProjectGit(st, folder) })
}

func (s *Shell) askProjectGit(st *state.AppState, folder projectFolder) {
	s.gitLookup.ask(st, s, folder, s.newThreadParams)
}

// ask asks Git about folder, unless it is being asked already. Only
// the answer to the last question counts, if params still has that folder.
func (g *gitLookup) ask(st *state.AppState, s *Shell, folder projectFolder, params func(*state.AppState) protocol.ThreadCreateParams) {
	if folder.root == "" || folder == g.gitAsked || st.Backend == nil {
		return
	}
	backend := st.PinHub()
	var git thread.ProjectGit
	g.gitAsked = folder
	g.gitQuestion++
	question := g.gitQuestion
	s.touch()
	runBackendWithTimeout(st, 5*time.Second, func(ctx context.Context) error {
		git = thread.LookUpProjectGit(ctx, backend, folder.host, folder.root)
		return nil
	}, func(error) {
		if question != g.gitQuestion {
			return
		}
		g.gitAsked = projectFolder{}
		if g.gitFolder == folder && !git.Known && !git.OneFolder {
			return // What it said before is better than nothing.
		}
		if p := params(st); folderOf(st, p.HostID, p.ProjectID) == folder {
			g.gitFolder, g.projectGit = folder, git
			s.touch()
		}
	})
}

// checkingProject reports whether Git hasn't said yet if the new chat can have
// a worktree. Its message waits for that.
func (s *Shell) checkingProject(st *state.AppState) bool {
	return s.gitLookup.checking(st, s.newThreadParams(st))
}

// newThreadNote says with which access the new chat works, and in which folder
// of its project. A sandbox has a clone of its own.
func (s *Shell) newThreadNote(st *state.AppState) string {
	p := s.newThreadParams(st)
	access, _, _, _ := accessModeVisuals(theme.Current(), p.PermissionMode)
	place := s.newChatWork(st).place(st)
	switch {
	case p.ProjectID == "" || place == "New sandbox":
		return access
	case s.checkingProject(st):
		return "Checking the project… · " + access
	}
	return place + " · " + access
}
