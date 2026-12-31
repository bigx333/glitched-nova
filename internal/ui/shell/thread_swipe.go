package shell

import (
	"slices"
	"strconv"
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

func activitySectionCollapsed(st *state.AppState, spec activitySectionSpec) bool {
	if !spec.collapsible {
		return false
	}
	if v, ok := st.Sidebar.CollapsedGroups[spec.key]; ok {
		return v
	}
	return spec.defaultCollapsed
}

// activityGroups divides threads as the Activity sidebar does. The key of a
// group is its activityCategory.
func activityGroups(st *state.AppState, act *sidebarActivityState, threads []protocol.Thread, now time.Time) []state.ThreadGroup {
	var groups []state.ThreadGroup
	for cat, list := range collectActivityBucketsAt(st, act, threads, now) {
		groups = append(groups, state.ThreadGroup{Key: strconv.Itoa(cat), Threads: list})
	}
	return groups
}

func activityBucketsOf(groups []state.ThreadGroup) (buckets [4][]protocol.Thread) {
	for _, g := range groups {
		if cat, err := strconv.Atoi(g.Key); err == nil {
			buckets[cat] = g.Threads
		}
	}
	return buckets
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

	appendGrouped := func() {
		for _, g := range st.StillGroups(threadsList, st.SidebarView(), st.GroupThreads(st.SidebarThreads())) {
			if st.Sidebar.CollapsedGroups[g.Key] {
				continue
			}
			appendThreads(g.Threads)
		}
	}

	switch st.Sidebar.Mode {
	case state.SidebarSplit:
		if st.Sidebar.ActiveSplitTab == state.SplitTabCaptains {
			captains := stillCaptains(st)
			appendThreads(captains)
			return out
		}
		appendGrouped()

	case state.SidebarModeActivity:
		if !st.Sidebar.CollapsedGroups[captainsGroupKey] {
			captains := stillCaptains(st)
			appendThreads(captains)
		}
		buckets := activityBucketsOf(st.StillGroups(threadsList, st.SidebarView(), activityGroups(st, nil, st.SidebarThreads(), now)))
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
		if !st.Sidebar.CollapsedGroups[captainsGroupKey] {
			captains := stillCaptains(st)
			appendThreads(captains)
		}
		appendGrouped()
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
