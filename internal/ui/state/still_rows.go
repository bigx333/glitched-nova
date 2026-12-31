package state

import (
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// stillRows keeps the rows of thread lists where they are while the user points
// at them, so that a click reaches the row it was aimed at. What the rows say
// goes on changing.
type stillRows struct {
	held    bool
	waiting bool // a list would look different without the hold
	lists   map[string]stillList
	subs    map[string][]string // by thread, the IDs of the subagents below it
	moved   map[string]bool     // see MoveRow
}

// stillList is a list as it was last shown. Another view of it, such as another
// filter, starts anew.
type stillList struct {
	view   string
	groups []ThreadGroup
}

// HoldRows keeps the rows of the thread lists in place, or lets them go. It
// reports whether the lists are to be shown again, as something waited.
func (s *AppState) HoldRows(on bool) (changed bool) {
	r := &s.still
	if r.held == on {
		return false
	}
	changed = !on && r.waiting
	r.held, r.waiting = on, false
	if !on {
		r.moved = nil
	}
	return changed
}

// SidebarView tells the views of the sidebar's lists apart for ShowGroups.
func (s *AppState) SidebarView() string {
	parts := []string{string(s.Sidebar.Mode), string(s.Sidebar.ThreadGrouping), strings.TrimSpace(s.Sidebar.ThreadFilter)}
	return strings.Join(append(parts, s.Preferences.SidebarThreadOrder...), "\n")
}

// ShowGroups returns the groups of a list as it is to show them now, and
// remembers them.
func (s *AppState) ShowGroups(list, view string, groups []ThreadGroup) []ThreadGroup {
	r := &s.still
	shown := s.StillGroups(list, view, groups)
	if r.lists == nil {
		r.lists = make(map[string]stillList)
	}
	was := r.lists[list]
	r.lists[list] = stillList{view, shown}
	if !r.held || was.groups == nil || was.view != view {
		return shown
	}
	// What the user took away, such as an archived thread, may come back.
	for _, g := range was.groups {
		for _, th := range g.Threads {
			if !slices.ContainsFunc(shown, func(g ThreadGroup) bool {
				return slices.ContainsFunc(g.Threads, func(t protocol.Thread) bool { return t.ID == th.ID })
			}) {
				s.MoveRow(th.ID)
			}
		}
	}
	if !slices.EqualFunc(shown, groups, func(a, b ThreadGroup) bool {
		return a.Key == b.Key && slices.EqualFunc(a.Threads, b.Threads, func(a, b protocol.Thread) bool { return a.ID == b.ID })
	}) {
		r.waiting = true
	}
	return shown
}

// StillGroups is what ShowGroups returns, for others than the list itself.
//
// While the rows are held, each thread stays where it was. Only a thread that
// the user files elsewhere, archives, or has just started moves.
func (s *AppState) StillGroups(list, view string, groups []ThreadGroup) []ThreadGroup {
	was := s.still.lists[list]
	if !s.still.held || was.groups == nil || was.view != view {
		return groups
	}
	now := make(map[string]protocol.Thread)
	byKey := make(map[string]ThreadGroup, len(groups))
	for _, g := range groups {
		byKey[g.Key] = g
		for _, th := range g.Threads {
			now[th.ID] = th
		}
	}

	type place struct {
		group ThreadGroup
		rows  []protocol.Thread
	}
	out := make([]place, 0, len(groups))
	stays := make(map[string]bool, len(now))
	known := make(map[string]bool, len(now))
	for _, g := range was.groups {
		p := place{group: g}
		cur, there := byKey[g.Key]
		if there {
			p.group = cur
		}
		for _, th := range g.Threads {
			known[th.ID] = true
			if cur, ok := now[th.ID]; ok && !s.still.moved[th.ID] && !filedElsewhere(th, cur) {
				stays[th.ID] = true
				p.rows = append(p.rows, cur)
			}
		}
		if there || len(p.rows) > 0 {
			out = append(out, p)
		}
	}
	if len(known) == 0 {
		return groups // There was nothing to point at.
	}

	open := s.ActiveRoute()
	for gi, g := range groups {
		for ti, th := range g.Threads {
			if stays[th.ID] || !known[th.ID] && !s.still.moved[th.ID] && (open.Kind != RouteThread || open.ID != th.ID) {
				continue
			}
			at := slices.IndexFunc(out, func(p place) bool { return p.group.Key == g.Key })
			if at < 0 {
				at = afterLast(out, groups[:gi], func(p place) string { return p.group.Key }, func(g ThreadGroup) string { return g.Key })
				out = slices.Insert(out, at, place{group: g})
			}
			id := func(th protocol.Thread) string { return th.ID }
			i := afterLast(out[at].rows, g.Threads[:ti], id, id)
			out[at].rows = slices.Insert(out[at].rows, i, th)
		}
	}

	still := make([]ThreadGroup, 0, len(out))
	for _, p := range out {
		if g := p.group; len(p.rows) > 0 || len(byKey[g.Key].Threads) == 0 { // else all its threads show elsewhere
			still = append(still, ThreadGroup{Key: g.Key, Title: g.Title, ProjectID: g.ProjectID, FolderID: g.FolderID, Threads: p.rows})
		}
	}
	return still
}

// MoveRow lets a held row go where it belongs, as the user moved the thread.
func (s *AppState) MoveRow(threadID string) {
	if s.still.moved == nil {
		s.still.moved = make(map[string]bool)
	}
	s.still.moved[threadID] = true
}

// afterLast is the place in list behind the last of before that is in it, or the
// start.
func afterLast[T, B any](list []T, before []B, key func(T) string, keyBefore func(B) string) int {
	for _, b := range slices.Backward(before) {
		if i := slices.IndexFunc(list, func(t T) bool { return key(t) == keyBefore(b) }); i >= 0 {
			return i + 1
		}
	}
	return 0
}

// filedElsewhere reports whether the user moved a thread, and not its work.
func filedElsewhere(was, now protocol.Thread) bool {
	until := was.SnoozedUntil == now.SnoozedUntil ||
		was.SnoozedUntil != nil && now.SnoozedUntil != nil && was.SnoozedUntil.Equal(*now.SnoozedUntil)
	return !until || was.Pinned != now.Pinned || was.FolderID != now.FolderID || was.ProjectID != now.ProjectID ||
		was.Settled != now.Settled || was.Disposition != now.Disposition
}

// ShowSubagentTree returns the subagents that a list shows below a thread.
// While the rows are held, none comes in between or moves.
func (s *AppState) ShowSubagentTree(threadID string) []NestedSubagent {
	r := &s.still
	tree := SubagentTree(threadID, s.SubagentsForParent)
	ids := make([]string, len(tree))
	for i, sub := range tree {
		ids[i] = sub.ID
	}
	was, known := r.subs[threadID]
	if !r.held || !known {
		if r.subs == nil {
			r.subs = make(map[string][]string)
		}
		r.subs[threadID] = ids
		return tree
	}
	if slices.Equal(was, ids) {
		return tree
	}
	r.waiting = true
	shown := make([]NestedSubagent, 0, len(was))
	for _, id := range was {
		if i := slices.Index(ids, id); i >= 0 {
			shown = append(shown, tree[i])
		}
	}
	return shown
}
