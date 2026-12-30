package state

import (
	"strings"

	"glitched-nova/internal/protocol"
)

// SidebarCaptains returns the unarchived Captains matching the sidebar
// filter, and how many are unarchived.
func (s *AppState) SidebarCaptains() (visible []protocol.Thread, total int) {
	filter := strings.ToLower(strings.TrimSpace(s.Sidebar.ThreadFilter))
	visible = make([]protocol.Thread, 0, len(s.Captains))
	for _, capThread := range s.Captains {
		if capThread.Archived {
			continue
		}
		total++
		if filter != "" {
			hay := capThread.Title + " " + capThread.Code + " " + capThread.Branch
			if capThread.CaptainMeta != nil {
				hay += " " + capThread.CaptainMeta.Alias + " " + capThread.CaptainMeta.Description
			}
			if !strings.Contains(strings.ToLower(hay), filter) {
				continue
			}
		}
		visible = append(visible, capThread)
	}
	return ApplySidebarThreadOrder(visible, s.Preferences.SidebarThreadOrder), total
}

// SidebarThreads returns the unarchived threads matching the sidebar filter, in
// the sidebar's order.
func (s *AppState) SidebarThreads() []protocol.Thread {
	filter := strings.ToLower(strings.TrimSpace(s.Sidebar.ThreadFilter))
	subagents := s.SubagentSearch(filter, "")
	filtered := make([]protocol.Thread, 0, len(s.Threads))
	for _, th := range s.Threads {
		if th.Archived || th.Kind == protocol.ThreadKindCaptain {
			continue
		}
		if filter != "" && !strings.Contains(strings.ToLower(th.Title+" "+th.Code+" "+th.Branch), filter) && len(subagents(th)) == 0 {
			continue
		}
		filtered = append(filtered, th)
	}
	return ApplySidebarThreadOrder(filtered, s.Preferences.SidebarThreadOrder)
}

// ThreadGroup is a group of threads in the sidebar.
type ThreadGroup struct {
	Key       string
	Title     string
	ProjectID string
	FolderID  string
	Threads   []protocol.Thread
}

// FlatThreadGroups divides threads by what they are at, the pinned ones first.
func FlatThreadGroups(threads []protocol.Thread) []ThreadGroup {
	var pinned, asks, working, settled, automations, recent []protocol.Thread
	for _, th := range threads {
		switch {
		case th.Pinned:
			pinned = append(pinned, th)
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
			asks = append(asks, th)
		case th.AtWork():
			working = append(working, th)
		case th.Kind == protocol.ThreadKindAutomation:
			automations = append(automations, th)
		case th.Settled || th.Disposition == protocol.DispositionSettled:
			settled = append(settled, th)
		default:
			recent = append(recent, th)
		}
	}

	raw := [6]ThreadGroup{
		{Key: "pinned", Title: "Pinned", Threads: pinned},
		{Key: "asks", Title: "Needs you", Threads: asks},
		{Key: "working", Title: "Working", Threads: working},
		{Key: "recent", Title: "Recent", Threads: recent},
		{Key: "settled", Title: "Settled", Threads: settled},
		{Key: "automations", Title: "Automations", Threads: automations},
	}
	groups := make([]ThreadGroup, 0, len(raw))
	for _, g := range raw {
		if len(g.Threads) > 0 {
			groups = append(groups, g)
		}
	}
	return groups
}

// projectThreadGroups divides threads by project, in the order of those.
func (s *AppState) projectThreadGroups(threads []protocol.Thread) []ThreadGroup {
	projects := s.Projects
	knownProj := make(map[string]bool, len(projects))
	for _, proj := range projects {
		knownProj[proj.ID] = true
	}
	byProj := make(map[string][]protocol.Thread)
	var scratch []protocol.Thread
	for _, th := range threads {
		if knownProj[th.ProjectID] {
			byProj[th.ProjectID] = append(byProj[th.ProjectID], th)
		} else {
			scratch = append(scratch, th)
		}
	}

	groups := make([]ThreadGroup, 0, len(projects)+1)
	for _, proj := range projects {
		list := byProj[proj.ID]
		if len(list) == 0 {
			continue
		}
		groups = append(groups, ThreadGroup{
			Key:       "proj-" + proj.ID,
			Title:     s.ProjectLabel(proj),
			ProjectID: proj.ID,
			Threads:   list,
		})
		delete(byProj, proj.ID)
	}
	if len(scratch) > 0 {
		groups = append(groups, ThreadGroup{
			Key:     "proj-none",
			Title:   "Scratch",
			Threads: scratch,
		})
	}
	return groups
}

// folderThreadGroups divides threads by folder, in the order of those. The
// groups of empty folders are there too.
func (s *AppState) folderThreadGroups(threads []protocol.Thread) []ThreadGroup {
	folders := s.Folders
	knownFolder := make(map[string]bool, len(folders))
	for _, fld := range folders {
		knownFolder[fld.ID] = true
	}
	byFolder := make(map[string][]protocol.Thread)
	for _, th := range threads {
		fid := th.FolderID
		if fid != "" && !knownFolder[fid] {
			fid = ""
		}
		byFolder[fid] = append(byFolder[fid], th)
	}

	groups := make([]ThreadGroup, 0, len(folders)+1)
	for _, fld := range folders {
		groups = append(groups, ThreadGroup{
			Key:      "fld-" + fld.ID,
			Title:    fld.Name,
			FolderID: fld.ID,
			Threads:  byFolder[fld.ID],
		})
	}
	groups = append(groups, ThreadGroup{
		Key:     "fld-none",
		Title:   "Unfiled",
		Threads: byFolder[""],
	})
	return groups
}

// GroupThreads divides threads as the user groups the sidebar.
func (s *AppState) GroupThreads(threads []protocol.Thread) []ThreadGroup {
	switch s.Sidebar.ThreadGrouping {
	case GroupProjects:
		return s.projectThreadGroups(threads)
	case GroupFolders:
		return s.folderThreadGroups(threads)
	default:
		return FlatThreadGroups(threads)
	}
}
