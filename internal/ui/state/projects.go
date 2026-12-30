package state

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const projectListTimeout = 20 * time.Second

// StartProjectRead begins a read of the projects, of which the last begun wins.
// It is safe on any thread.
func (s *AppState) StartProjectRead() (read uint64) { return s.projectReads.Add(1) }

// ShowProjects shows what a read got, unless a later one shows already.
func (s *AppState) ShowProjects(read uint64, res protocol.ProjectListResult) {
	if read < s.projectsRead {
		return
	}
	s.projectsRead = read
	s.Projects, s.projectsAnswered, s.ProjectsListed = res.Projects, res.Answered, true
	// The hub doesn't ask a disabled machine, so these are all that is known of it.
	// One that answered is enabled, whatever the hosts say here so far.
	s.projectsOff = slices.DeleteFunc(slices.Clone(s.projectsOff), func(p protocol.Project) bool {
		return !s.HostDisabled(p.HostID) || slices.Contains(res.Answered, p.HostID)
	})
	s.leaveDisabled()
}

// leaveDisabled takes what is meant for new work on a disabled machine out of the
// window: its projects, and the dialog that adds one there. The projects show
// again once it is enabled, so it doesn't matter whether they or the hosts are
// read first.
func (s *AppState) leaveDisabled() {
	var show, off []protocol.Project
	for _, p := range s.Projects {
		if s.HostDisabled(p.HostID) {
			off = append(off, p)
		} else {
			show = append(show, p)
		}
	}
	changed := len(off) > 0
	for _, p := range s.projectsOff {
		if _, known := s.HostByID(p.HostID); !known || slices.ContainsFunc(s.Projects, func(c protocol.Project) bool { return c.ID == p.ID }) {
			continue
		}
		if s.HostDisabled(p.HostID) {
			off = append(off, p)
		} else {
			show, changed = append(show, p), true
		}
	}
	s.projectsOff = off
	if changed {
		s.Projects = show
	}
	if m := s.AddProjectModal; m.Open && s.HostDisabled(m.HostID) {
		s.CloseAddProjectModal()
		s.PushToast(ToastWarning, s.HostDisplayName(m.HostID)+" is disabled", "Projects can't be added there.")
	}
}

// ProjectsKnown reports whether a machine that shows no project has none. An
// older hub doesn't say so of other machines.
func (s *AppState) ProjectsKnown(hostID string) bool {
	if !s.IsRemoteHost(hostID) || s.IsCloudProviderHost(hostID) {
		return s.ProjectsListed
	}
	return !s.HostDisabled(hostID) && slices.Contains(s.projectsAnswered, strings.TrimSpace(hostID))
}

// ProjectsUnanswered reports whether a machine didn't tell the hub its projects.
func (s *AppState) ProjectsUnanswered(hostID string) bool {
	return s.projectsAnswered != nil && !s.HostDisabled(hostID) && !s.ProjectsKnown(hostID)
}

// HostDisabled reports whether the user turned a machine off. The hub then doesn't
// ask it anything, and nothing new can run there.
func (s *AppState) HostDisabled(hostID string) bool {
	h, ok := s.HostByID(hostID)
	return ok && !h.IsLocal && !h.Enabled
}

// KnownProject finds the project of something that exists already, whose machine
// may be disabled.
func (s *AppState) KnownProject(id string) (protocol.Project, bool) {
	for _, list := range [][]protocol.Project{s.Projects, s.projectsOff} {
		if i := slices.IndexFunc(list, func(p protocol.Project) bool { return p.ID == id }); i >= 0 {
			return list[i], true
		}
	}
	return protocol.Project{}, false
}

// ProjectMachine names the machine of a project where its name alone doesn't say
// which project it is: another one has the same name, or the hub has none for it.
func (s *AppState) ProjectMachine(p protocol.Project) string {
	p, twins := s.projectTwins(p)
	if len(twins) == 0 && !s.IsRemoteHost(p.HostID) {
		return ""
	}
	return s.HostDisplayName(p.HostID)
}

// ProjectPlace is ProjectMachine, with the folder if another project has the same
// name: as much of its end as tells it from the others on that machine. One
// without a folder has its repository, and part of its ID if that repeats too.
func (s *AppState) ProjectPlace(p protocol.Project) string {
	machine := s.ProjectMachine(p)
	p, twins := s.projectTwins(p)
	if len(twins) == 0 {
		return machine
	}
	twins = slices.DeleteFunc(twins, func(o protocol.Project) bool { return s.HostDisplayName(o.HostID) != machine })
	where := folderOrRepo(p)
	id := p.ID[max(0, len(p.ID)-6):]
	if where == "" {
		return machine + " · " + id
	}
	if slices.ContainsFunc(twins, func(o protocol.Project) bool { return folderOrRepo(o) == where }) {
		return machine + " · " + where + " · " + id
	}
	parts := strings.Split(where, "/")
	for n := min(2, len(parts)); n <= len(parts); n++ {
		where = strings.Join(parts[len(parts)-n:], "/")
		if !slices.ContainsFunc(twins, func(o protocol.Project) bool { return strings.HasSuffix("/"+folderOrRepo(o), "/"+where) }) {
			break
		}
	}
	return machine + " · " + where
}

// folderOrRepo is a project's folder, or the owner/name of its repository.
func folderOrRepo(p protocol.Project) string {
	return cmp.Or(strings.Trim(p.RootPath, "/"), repoInAddress(ProjectCloneURL(p)))
}

// repoInAddress is the end of the path in a repository's address, or "". The rest
// isn't for showing, as it can have a password in it, and neither is a path that
// may be a part of one.
func repoInAddress(address string) string {
	_, path, short := strings.Cut(address, ":")
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil || strings.Contains(u.RawQuery+u.Fragment, "@") {
			return ""
		}
		path = u.Path
	} else if !short {
		return ""
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) < 2 || slices.Contains(parts, "") || strings.ContainsAny(path, "@?#:") {
		return ""
	}
	return strings.Join(parts[len(parts)-2:], "/")
}

// ProjectLabel names a project on one line, with its ProjectPlace.
func (s *AppState) ProjectLabel(p protocol.Project) string {
	name := cmp.Or(strings.TrimSpace(p.Name), p.RootPath, folderOrRepo(p), p.ID)
	if place := s.ProjectPlace(p); place != "" {
		return name + " · " + place
	}
	return name
}

// projectTwins returns p as the list has it, which is not as it is on a machine
// with a copy, and the others of its name.
func (s *AppState) projectTwins(p protocol.Project) (protocol.Project, []protocol.Project) {
	var twins []protocol.Project
	for _, o := range s.Projects {
		if o.ID == p.ID {
			p = o
		} else if strings.EqualFold(strings.TrimSpace(o.Name), strings.TrimSpace(p.Name)) {
			twins = append(twins, o)
		}
	}
	return p, twins
}

// ProjectGone reports whether a project that was chosen for something new is no
// longer listed, as after its machine was disabled.
func (s *AppState) ProjectGone(id string) bool {
	return id != "" && !slices.ContainsFunc(s.Projects, func(p protocol.Project) bool { return p.ID == id })
}

// RefuseGoneProject tells the user to choose another project if that one is gone.
func (s *AppState) RefuseGoneProject(id string) bool {
	gone := s.ProjectGone(id)
	if gone {
		s.PushToast(ToastWarning, "Choose a project", "The chosen project is no longer available.")
	}
	return gone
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
	for _, h := range s.Hosts {
		if s.ProjectsUnanswered(h.ID) {
			names = append(names, s.HostDisplayName(h.ID))
		}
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
	if s.readingProjects != 0 {
		return
	}
	read := s.StartProjectRead()
	s.readingProjects = read
	epoch := s.HubEpoch()
	hub := s.PinHub()
	var res protocol.ProjectListResult
	run(projectListTimeout, func(ctx context.Context) (err error) {
		res, err = hub.ListProjects(ctx, protocol.ProjectListParams{})
		return err
	}, func(err error) {
		if s.HubEpoch() != epoch {
			return
		}
		s.readingProjects = 0
		if err != nil {
			s.PushToast(ToastError, "Couldn't read the projects", err.Error())
			return
		}
		s.ShowProjects(read, res)
		s.Touch(DomainData)
		if names := s.UnansweredNames(); names != "" {
			s.PushToast(ToastWarning, "No answer", names+" didn't answer.")
		}
	})
}
