package shell

import (
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type ThreadStep int8

const (
	ThreadStepPrev ThreadStep = -1
	ThreadStepNext ThreadStep = 1
)

type sidebarThreadGroup struct {
	key       string
	title     string
	projectID string
	folderID  string
	threads   []protocol.Thread
	// priority groups (Pinned, Needs you, Working) sit above Captains in
	// the Hybrid status grouping; project groups (Scratch included) list
	// under a Projects heading.
	priority, project bool
}

// sidebarSections is the thread list outside Activity mode, in display
// order: the groups shown above Captains, then those below them.
type sidebarSections struct{ above, below []sidebarThreadGroup }

// planSidebarSections groups threads once for both the sidebar and its
// keyboard and swipe order, so the two cannot disagree.
func planSidebarSections(st *state.AppState, threads []protocol.Thread, now time.Time) sidebarSections {
	groups := sidebarGroupedThreads(st, threads, now)
	if st.Sidebar.Mode != state.SidebarHybrid || st.Sidebar.ThreadGrouping != state.GroupStatusProjects {
		return sidebarSections{below: groups}
	}
	var sec sidebarSections
	for _, g := range groups {
		if g.priority {
			sec.above = append(sec.above, g)
		} else {
			sec.below = append(sec.below, g)
		}
	}
	return sec
}

func sidebarFlatGroups(threads []protocol.Thread) []sidebarThreadGroup {
	var pinned, asks, working, settled, automations, recent []protocol.Thread
	for _, th := range threads {
		switch {
		case th.Pinned:
			pinned = append(pinned, th)
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
			asks = append(asks, th)
		case th.Status == protocol.ThreadStatusWorking:
			working = append(working, th)
		case th.Kind == protocol.ThreadKindAutomation:
			automations = append(automations, th)
		case th.Settled || th.Disposition == protocol.DispositionSettled:
			settled = append(settled, th)
		default:
			recent = append(recent, th)
		}
	}

	raw := [6]sidebarThreadGroup{
		{key: "pinned", title: "Pinned", threads: pinned},
		{key: "asks", title: "Needs you", threads: asks},
		{key: "working", title: "Working", threads: working},
		{key: "recent", title: "Recent", threads: recent},
		{key: "settled", title: "Settled", threads: settled},
		{key: "automations", title: "Automations", threads: automations},
	}
	groups := make([]sidebarThreadGroup, 0, len(raw))
	for _, g := range raw {
		if len(g.threads) > 0 {
			groups = append(groups, g)
		}
	}
	return groups
}

func sidebarProjectGroups(st *state.AppState, threads []protocol.Thread) []sidebarThreadGroup {
	projects := st.Projects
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

	groups := make([]sidebarThreadGroup, 0, len(projects)+1)
	for _, proj := range projects {
		list := byProj[proj.ID]
		if len(list) == 0 {
			continue
		}
		groups = append(groups, sidebarThreadGroup{
			key:       "proj-" + proj.ID,
			title:     proj.Name,
			projectID: proj.ID,
			threads:   list,
			project:   true,
		})
		delete(byProj, proj.ID)
	}
	if len(scratch) > 0 {
		groups = append(groups, sidebarThreadGroup{
			key:     "proj-none",
			title:   "Scratch",
			threads: scratch,
			project: true,
		})
	}
	return groups
}

func sidebarFolderGroups(st *state.AppState, threads []protocol.Thread) []sidebarThreadGroup {
	folders := st.Folders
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

	groups := make([]sidebarThreadGroup, 0, len(folders)+1)
	for _, fld := range folders {
		groups = append(groups, sidebarThreadGroup{
			key:      "fld-" + fld.ID,
			title:    fld.Name,
			folderID: fld.ID,
			threads:  byFolder[fld.ID],
		})
	}
	groups = append(groups, sidebarThreadGroup{
		key:     "fld-none",
		title:   "Unfiled",
		threads: byFolder[""],
	})
	return groups
}

func sidebarGroupedThreads(st *state.AppState, threads []protocol.Thread, now time.Time) []sidebarThreadGroup {
	switch st.Sidebar.ThreadGrouping {
	case state.GroupStatusProjects:
		pinned := sidebarThreadGroup{key: "pinned", title: "Pinned", priority: true}
		waiting := sidebarThreadGroup{key: "asks", title: "Needs you", priority: true}
		working := sidebarThreadGroup{key: "working", title: "Working", priority: true}
		sleeping := sidebarThreadGroup{key: "snoozed", title: "Snoozed"}
		settled := sidebarThreadGroup{key: "settled", title: "Settled"}
		var available []protocol.Thread
		for _, th := range threads {
			bucket := classifyActivityThread(st, th, now)
			var group *sidebarThreadGroup
			switch {
			case bucket == actCatSettled:
				group = &settled
			case bucket == actCatSnoozed:
				group = &sleeping
			case st.NeedsYou(th):
				group = &waiting
			case bucket == actCatWorking:
				group = &working
			case th.Pinned:
				group = &pinned
			default:
				available = append(available, th)
				continue
			}
			group.threads = append(group.threads, th)
		}
		groups := []sidebarThreadGroup{pinned, waiting, working}
		groups = append(groups, sidebarProjectGroups(st, available)...)
		groups = append(groups, sleeping, settled)
		return slices.DeleteFunc(groups, func(g sidebarThreadGroup) bool { return len(g.threads) == 0 })
	case state.GroupProjects:
		return sidebarProjectGroups(st, threads)
	case state.GroupFolders:
		return sidebarFolderGroups(st, threads)
	default:
		return sidebarFlatGroups(threads)
	}
}

func activitySectionCollapsed(st *state.AppState, spec activitySectionSpec) bool {
	if !spec.collapsible {
		return false
	}
	if v, ok := st.Sidebar.CollapsedGroups[spec.key]; ok {
		return v
	}
	return spec.defaultCollapsed
}

func collectActivityBucketsAt(st *state.AppState, act *sidebarActivityState, threads []protocol.Thread, now time.Time) [4][]protocol.Thread {
	var buckets [4][]protocol.Thread
	for _, th := range threads {
		cat := shownActivityCategory(st, act, th, now)
		buckets[cat] = append(buckets[cat], th)
	}
	return buckets
}

func VisibleSidebarThreadIDs(st *state.AppState, now time.Time) []string {
	if st == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}

	var out []string
	seen := make(map[string]struct{})
	appendThreads := func(list []protocol.Thread) {
		for _, th := range list {
			if th.ID == "" {
				continue
			}
			if _, ok := seen[th.ID]; ok {
				continue
			}
			seen[th.ID] = struct{}{}
			out = append(out, th.ID)
		}
	}

	appendGroups := func(groups []sidebarThreadGroup) {
		for _, g := range groups {
			if !st.Sidebar.CollapsedGroups[g.key] {
				appendThreads(g.threads)
			}
		}
	}

	switch st.Sidebar.Mode {
	case state.SidebarSplit:
		if st.Sidebar.ActiveSplitTab == state.SplitTabCaptains {
			captains, _ := sidebarCaptains(st)
			appendThreads(captains)
			return out
		}
		appendGroups(planSidebarSections(st, filteredSidebarThreads(st), now).below)

	case state.SidebarModeActivity:
		if !st.Sidebar.CollapsedGroups[captainsGroupKey] {
			captains, _ := sidebarCaptains(st)
			appendThreads(captains)
		}
		buckets := collectActivityBucketsAt(st, nil, filteredSidebarThreads(st), now)
		for _, spec := range activitySections {
			if activitySectionCollapsed(st, spec) {
				continue
			}
			appendThreads(buckets[spec.cat])
		}
		if !activitySectionCollapsed(st, activitySettledSection) {
			appendThreads(buckets[activitySettledSection.cat])
		}

	default:
		sec := planSidebarSections(st, filteredSidebarThreads(st), now)
		appendGroups(sec.above)
		if !st.Sidebar.CollapsedGroups[captainsGroupKey] {
			captains, _ := sidebarCaptains(st)
			appendThreads(captains)
		}
		appendGroups(sec.below)
	}

	return out
}

func isActiveThreadRoute(st *state.AppState) bool {
	route := st.ActiveRoute()
	return route.Kind == state.RouteThread && route.ID != ""
}

func StepSidebarThread(st *state.AppState, step ThreadStep, now time.Time) bool {
	if st == nil || (step != ThreadStepPrev && step != ThreadStepNext) {
		return false
	}
	route := st.ActiveRoute()
	if route.Kind != state.RouteThread || route.ID == "" {
		return false
	}
	ids := VisibleSidebarThreadIDs(st, now)
	if len(ids) == 0 {
		return false
	}

	var targetID string
	if idx := slices.Index(ids, route.ID); idx >= 0 {
		next := idx + int(step)
		if next < 0 || next >= len(ids) {
			return false
		}
		targetID = ids[next]
	} else if step == ThreadStepNext {
		targetID = ids[0]
	} else {
		targetID = ids[len(ids)-1]
	}

	st.OpenOrFocusThread(targetID)
	return true
}

func handleThreadSwipeGestures(st *state.AppState) {
	if st == nil || !macThreadSwipeEnabled {
		return
	}
	c := ui.Current()
	active := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainNav, state.DomainModal, state.DomainPalette)
		return !hasBlockingShellOverlay(st) && isActiveThreadRoute(st)
	})
	ui.Show(active, func() {
		ui.Shortcut(0, ui.KeyBack, func() {
			if c.ShortcutRepeated() {
				return
			}
			StepSidebarThread(st, ThreadStepPrev, c.Now())
		})
		ui.Shortcut(0, ui.KeyForward, func() {
			if c.ShortcutRepeated() {
				return
			}
			StepSidebarThread(st, ThreadStepNext, c.Now())
		})
	})
}
