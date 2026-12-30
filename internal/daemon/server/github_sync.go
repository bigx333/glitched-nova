package server

import (
	"context"
	"errors"
	"os"
	"strings"

	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/runtime/git"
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
	if s.resolveProjectHost(ctx, p.ProjectID) != "" {
		return nil, refuse(protocol.ErrCodeUnsupported, "This project is on another machine. Only projects on the hub can sync their issues with GitHub.")
	}
	proj, err := s.store.GetProject(ctx, p.ProjectID)
	if err != nil {
		return nil, err
	}
	switch req.Method {
	case protocol.MethodProjectGitHubSyncOffer:
		offer, err := s.issueSync.Offer(ctx, proj)
		return offer, syncError(err)
	case protocol.MethodProjectGitHubSyncStart:
		if s.isRemoteHost(proj.HostID) {
			return nil, refuse(protocol.ErrCodeUnsupported, "This project is on another machine. Only projects on the hub can sync their issues with GitHub.")
		}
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

// syncError keeps the words that are meant for the user.
func syncError(err error) error {
	var known *githubissues.Error
	if errors.As(err, &known) {
		return refuse(protocol.ErrCodePrecondition, "%s", known.Message)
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

const noSuchRemote = 2 // the exit code of git remote get-url

// gitHubRepoOf returns the owner/name of a project's repository on GitHub, or ""
// if it has none. A folder counts as what its origin is now.
func (s *Server) gitHubRepoOf(ctx context.Context, proj protocol.Project) (string, error) {
	url := protocol.ProjectCloneURL(proj)
	if proj.RootPath != "" {
		if _, err := os.Stat(proj.RootPath); err != nil {
			return "", err
		}
		out, err := s.git.RunText(ctx, proj.RootPath, git.PriorityBackground, nil, "remote", "get-url", "origin")
		var failed *git.GitError
		if err != nil && !git.IsNotRepo(err) && !(errors.As(err, &failed) && failed.ExitCode == noSuchRemote) {
			return "", err
		}
		url = strings.TrimSpace(out)
	}
	if !strings.Contains(url, ":") { // A folder can look like owner/name.
		return "", nil
	}
	name, _ := git.NormalizeGitHubShorthand(url)
	return name, nil
}
