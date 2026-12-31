package server

import (
	"context"
	"errors"
	"strings"

	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/protocol"
)

// handleGitHubSyncRPC turns the sync of a project's issues with GitHub on and off.
func (s *Server) handleGitHubSyncRPC(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.GitHubSyncStartParams](req.Params)
	if err != nil {
		return nil, err
	}
	if s.onManagedSandbox() {
		return nil, refuse(protocol.ErrCodeUnsupported, "Only the Nova hub syncs issues with GitHub.")
	}
	if hostID := s.resolveProjectHost(ctx, p.ProjectID); hostID != "" {
		return nil, s.refuseCopy(ctx, p.ProjectID, hostID)
	}
	proj, err := s.store.GetProject(ctx, p.ProjectID)
	if err != nil {
		return nil, err
	}
	if s.isRemoteHost(proj.HostID) && req.Method != protocol.MethodProjectGitHubSyncStop {
		return nil, s.refuseCopy(ctx, proj.ID, proj.HostID)
	}
	switch req.Method {
	case protocol.MethodProjectGitHubSyncOffer:
		offer, err := s.issueSync.Offer(ctx, proj)
		return offer, syncError(err)
	case protocol.MethodProjectGitHubSyncStart:
		defer s.engine.UseFolders()()
		err = s.issueSync.Start(ctx, p)
	default:
		err = s.issueSync.Stop(ctx, proj.ID)
	}
	if err != nil {
		return nil, syncError(err)
	}
	s.gitHubSyncChanged(proj.ID, "")
	return s.store.GetProject(ctx, proj.ID)
}

// refuseCopy names the hub's own project for the repository of one on another
// machine.
func (s *Server) refuseCopy(ctx context.Context, projectID, hostID string) error {
	there, hub := s.machineName(ctx, hostID), s.machineName(ctx, "")
	var copied protocol.Project
	own, err := s.store.ListProjects(ctx, false)
	if err == nil {
		err = s.callLocal(ctx, protocol.MethodProjectGet, protocol.IDParams{ID: projectID}, &copied)
	}
	elsewhere := refuse(protocol.ErrCodeUnsupported, "This project is on %s. Only a project on %s can sync its issues with GitHub. Turn the sync on for the one there, or add the repository there first.", there, hub)
	if err != nil {
		return elsewhere
	}
	// A fork begins with the same commit, so only the name on GitHub counts.
	name := knownGitHubRepo(copied)
	if name == "" {
		return elsewhere
	}
	unsure := false
	for _, p := range own {
		if s.isRemoteHost(p.HostID) {
			continue
		}
		on, err := s.gitHubRepoOf(ctx, p) // What the offer goes by.
		if folder := (*githubissues.FolderError)(nil); errors.As(err, &folder) {
			on = folder.Known
		}
		unsure = unsure || err != nil && on == ""
		if strings.EqualFold(on, name) {
			at := ""
			if p.RootPath != "" {
				at = ", the one in " + p.RootPath
			}
			return refuse(protocol.ErrCodeUnsupported, "This is the copy on %s. Turn the sync on for %s on %s%s.", there, p.Name, hub, at)
		}
	}
	if unsure {
		return elsewhere
	}
	return refuse(protocol.ErrCodeUnsupported, "This project is only on %s. Only a project on %s can sync its issues with GitHub. Add the repository there first.", there, hub)
}

// syncError keeps the words that are meant for the user.
func syncError(err error) error {
	var known *githubissues.Error
	if errors.As(err, &known) {
		text := known.Message
		if known.Problem == githubissues.Unreachable || known.Problem == githubissues.RateLimited {
			text += " Try again later."
		}
		return refuse(protocol.ErrCodePrecondition, "%s", text)
	}
	return err
}

func (s *Server) gitHubSyncChanged(projectID, issueID string) {
	ctx, scopes := context.Background(), protocol.HintScopes{ProjectID: projectID, IssueID: issueID}
	if issueID == "" {
		s.engine.EmitHint(ctx, protocol.TableProjects, protocol.HintUpdate, projectID, scopes)
		return
	}
	s.engine.EmitHint(ctx, protocol.TableIssues, protocol.HintUpdate, issueID, scopes)
	s.engine.EmitHint(ctx, protocol.TableIssueComments, protocol.HintUpdate, issueID, scopes)
}

// sendIssuesSoon has changes to issues here go to GitHub without waiting for the
// next poll, whoever made them.
func (s *Server) sendIssuesSoon(h protocol.HintEvent) {
	if h.Table == protocol.TableIssues || h.Table == protocol.TableIssueComments {
		s.issueSync.Kick()
	}
}
