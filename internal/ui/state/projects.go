package state

import (
	"context"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const projectListTimeout = 20 * time.Second

// SetProjects shows the projects that the hub listed.
func (s *AppState) SetProjects(res protocol.ProjectListResult) {
	s.Projects, s.projectsUnanswered, s.ProjectsListed = res.Projects, res.Unanswered, true
}

// ProjectsKnown reports whether a machine that shows no project has none. An
// older hub doesn't say so of other machines.
func (s *AppState) ProjectsKnown(hostID string) bool {
	if !s.ProjectsListed {
		return false
	}
	if !s.IsRemoteHost(hostID) || s.IsCloudProviderHost(hostID) {
		return true
	}
	return s.projectsUnanswered != nil && !s.ProjectsUnanswered(hostID)
}

// ProjectsUnanswered reports whether a machine didn't tell the hub its projects.
func (s *AppState) ProjectsUnanswered(hostID string) bool {
	return slices.Contains(s.projectsUnanswered, strings.TrimSpace(hostID))
}

// NoProjects says that a machine didn't tell its projects, or else otherwise.
func (s *AppState) NoProjects(hostID, otherwise string) string {
	if s.ProjectsUnanswered(hostID) {
		return s.HostDisplayName(hostID) + " didn't answer, so its projects don't show."
	}
	return otherwise
}

// UnansweredNames names the machines that didn't tell the hub their projects, or
// is "".
func (s *AppState) UnansweredNames() string {
	const most = 3
	var names []string
	for _, id := range s.projectsUnanswered {
		names = append(names, s.HostDisplayName(id))
	}
	switch n := len(names); {
	case n == 0:
		return ""
	case n == 1:
		return names[0]
	case n > most:
		return strings.Join(names[:most], ", ") + " and more"
	default:
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
}

// ReadProjects reads the projects of all machines again, for the user.
func (s *AppState) ReadProjects(run RunCall) {
	if s.readingProjects {
		return
	}
	s.readingProjects = true
	epoch := s.HubEpoch()
	hub := s.PinHub()
	var res protocol.ProjectListResult
	run(projectListTimeout, func(ctx context.Context) (err error) {
		res, err = hub.ListProjects(ctx, protocol.ProjectListParams{})
		return err
	}, func(err error) {
		s.readingProjects = false
		if s.HubEpoch() != epoch {
			return
		}
		if err != nil {
			s.PushToast(ToastError, "Couldn't read the projects", err.Error())
			return
		}
		s.SetProjects(res)
		s.Touch(DomainData)
		if names := s.UnansweredNames(); names != "" {
			s.PushToast(ToastWarning, "No answer", names+" didn't answer.")
		}
	})
}
