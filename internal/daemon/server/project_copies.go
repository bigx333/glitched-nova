package server

import (
	"cmp"
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// recordCopy records there, on a machine that this hub made, as a copy of the hub's
// project with projectID. It reports whether the hub now knows it as that one.
func (s *Server) recordCopy(ctx context.Context, hostID, projectID string, there protocol.Project) bool {
	if projectID == "" || projectID == there.ID {
		return false
	}
	ctx = context.WithoutCancel(ctx) // The link and who uses it belong together.
	err := s.store.LinkProjectCopy(ctx, store.ProjectCopy{HostID: hostID, CopyID: there.ID, ProjectID: projectID, RootPath: there.RootPath})
	if err != nil {
		slog.Warn("a machine's copy of a project stays a project of its own", "host", hostID, "project", projectID, "err", err)
		return false
	}
	if err := s.hosts.ProjectCopiesChanged(ctx, hostID); err != nil { // The next connection uses the link.
		slog.Warn("closed the connection to a machine, as its copies can't be read", "host", hostID, "err", err)
	}
	// Apps then read the machine's threads again, which names the hub's project.
	s.engine.EmitHint(ctx, protocol.TableProjects, protocol.HintUpdate, projectID, protocol.HintScopes{ProjectID: projectID})
	s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, hostID, protocol.HintScopes{HostID: hostID})
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, "", protocol.HintScopes{HostID: hostID, ProjectID: projectID})
	return true
}

// recordOldCopies records those of a machine's projects that Nova cloned there before
// it recorded that, and gives them the ID of the hub's project.
func (s *Server) recordOldCopies(ctx context.Context, hostID string, there []protocol.Project) {
	if len(there) == 0 || !s.managesSandbox(ctx, hostID) {
		return
	}
	since, err := s.store.ProjectCopiesSince(ctx)
	if err != nil {
		return
	}
	// The hub doesn't know the home folder there.
	clones := filepath.Join("/", sandbox.DataDirName, workspace.ClonesDirName)
	here := s.hubProjects(ctx)
	for i, p := range there {
		if !strings.HasSuffix(filepath.Dir(p.RootPath), clones) || slices.ContainsFunc(here, func(h protocol.Project) bool { return h.ID == p.ID }) {
			continue
		}
		if !p.CreatedAt.Before(since) {
			// Only a machine made from a snapshot has a copy that is known elsewhere.
			if known, err := s.store.ProjectCopiesNamed(ctx, p.ID); err != nil || len(known) == 0 {
				continue
			}
		}
		if id := s.originalOf(ctx, hostID, here, p); s.recordCopy(ctx, hostID, id, p) {
			there[i].ID = id
		}
	}
}

func (s *Server) hubProjects(ctx context.Context) []protocol.Project {
	here, _ := s.store.ListProjectsByHost(ctx, protocol.ProjectListParams{HostID: hosts.LocalHostIDAlias})
	return here
}

// originalOf is the project of the hub that there was cloned from, or "" if that isn't
// certain.
func (s *Server) originalOf(ctx context.Context, hostID string, here []protocol.Project, there protocol.Project) string {
	var ids []string
	for _, p := range here {
		if clonedFrom(p, there) {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) > 1 {
		// The crew there works on the project of its Captain.
		var ofCaptains []string
		links, _ := s.store.CrewLinksOn(ctx, hostID)
		for _, l := range links {
			if captain, err := s.store.GetThread(ctx, l.CaptainID); err == nil && slices.Contains(ids, captain.ProjectID) && !slices.Contains(ofCaptains, captain.ProjectID) {
				ofCaptains = append(ofCaptains, captain.ProjectID)
			}
		}
		ids = ofCaptains
	}
	if len(ids) != 1 {
		return ""
	}
	return ids[0]
}

// clonedFrom compares by the Git remote. Forks have the same first commit, so that
// only counts for a project without a remote.
func clonedFrom(here, there protocol.Project) bool {
	a, b := remoteKey(here), remoteKey(there)
	if a != "" && b != "" {
		return a == b
	}
	return strings.HasPrefix(here.RepoIdentity, "root:") && here.RepoIdentity == there.RepoIdentity
}

func remoteKey(p protocol.Project) string {
	url := p.RepoIdentity // what the user gave, or what Nova read from the folder
	if strings.HasPrefix(url, "root:") || strings.HasPrefix(url, "gitdir:") || strings.HasPrefix(url, "remote:") {
		url = "" // The last is in lower case and lacks the server.
	}
	for _, r := range slices.Backward(p.Repos) {
		url = cmp.Or(r.RemoteURL, url)
	}
	if name, ok := git.NormalizeGitHubShorthand(url); ok {
		return strings.ToLower(name)
	}
	return url // Elsewhere case and ".git" can matter.
}

// ownProjects leaves out what is a copy of a project in here.
func ownProjects(here, there []protocol.Project) []protocol.Project {
	return slices.DeleteFunc(there, func(p protocol.Project) bool {
		return slices.ContainsFunc(here, func(h protocol.Project) bool { return h.ID == p.ID })
	})
}
