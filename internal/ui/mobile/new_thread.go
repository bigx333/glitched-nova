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
	var git thread.ProjectGit
	if folder := folderOf(st, p.HostID, p.ProjectID); folder == s.gitFolder {
		git = s.projectGit
	}
	return thread.NewThreadParams(st, p, git)
}

// forgetPicks lets a new chat start with the defaults again.
func (s *Shell) forgetPicks() {
	s.DraftSettingsOf, s.DraftProviderID, s.DraftModelID = "", "", ""
	s.DraftEffort, s.DraftSpeed, s.DraftPermission = "", "", ""
}

// draftPicks are the composer's settings.
type draftPicks struct {
	of, provider, model string
	effort              protocol.ReasoningEffort
	speed               protocol.ModelSpeed
	permission          protocol.PermissionMode
	host, project       string
}

func (s *Shell) picks() draftPicks {
	return draftPicks{s.DraftSettingsOf, s.DraftProviderID, s.DraftModelID, s.DraftEffort, s.DraftSpeed, s.DraftPermission, s.DraftHostID, s.DraftProjectID}
}

func (s *Shell) setPicks(p draftPicks) {
	s.DraftSettingsOf, s.DraftProviderID, s.DraftModelID = p.of, p.provider, p.model
	s.DraftEffort, s.DraftSpeed, s.DraftPermission = p.effort, p.speed, p.permission
	s.DraftHostID, s.DraftProjectID = p.host, p.project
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
	}, func(folder, _ projectFolder) {
		if folder.root == "" || st.Backend == nil {
			return
		}
		backend := st.PinHub()
		var git thread.ProjectGit
		s.gitAsked = folder
		s.touch()
		runBackendWithTimeout(st, 5*time.Second, func(ctx context.Context) error {
			git = thread.LookUpProjectGit(ctx, backend, folder.host, folder.root)
			return nil
		}, func(error) {
			if s.gitAsked == folder {
				s.gitAsked = projectFolder{}
			}
			if p := s.newThreadParams(st); folderOf(st, p.HostID, p.ProjectID) == folder {
				s.gitFolder, s.projectGit = folder, git
				s.touch()
			}
		})
	})
}

// checkingProject reports whether Git hasn't said yet if the new chat can have
// a worktree. Its message waits for that.
func (s *Shell) checkingProject(st *state.AppState) bool {
	p := s.newThreadParams(st)
	folder := folderOf(st, p.HostID, p.ProjectID)
	return folder.root != "" && folder == s.gitAsked && folder != s.gitFolder && !st.IsCloudProviderHost(p.HostID)
}

// newThreadNote says with which access the new chat works, and in which folder
// of its project. A sandbox has a clone of its own.
func (s *Shell) newThreadNote(st *state.AppState) string {
	p := s.newThreadParams(st)
	access, _, _, _ := accessModeVisuals(theme.Current(), p.PermissionMode)
	switch {
	case p.ProjectID == "" || st.IsCloudProviderHost(p.HostID):
		return access
	case s.checkingProject(st):
		return "Checking the project… · " + access
	case p.WorktreeMode == "worktree":
		return "New worktree · " + access
	}
	return "Current checkout · " + access
}
