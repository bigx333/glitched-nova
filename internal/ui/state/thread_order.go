package state

import (
	"slices"

	"glitched-nova/internal/protocol"
)

// ThreadDropEdge is the edge of a sidebar row a dragged thread drops on.
type ThreadDropEdge uint8

const (
	DropNone ThreadDropEdge = iota
	DropBefore
	DropAfter
)

// ApplySidebarThreadOrder returns threads ordered by order, the user's
// sidebar order of thread IDs. Threads order does not name sort first, in
// their order in threads, so new threads show on top.
func ApplySidebarThreadOrder(threads []protocol.Thread, order []string) []protocol.Thread {
	if len(order) == 0 || len(threads) <= 1 {
		return threads
	}
	rank := make(map[string]int, len(order))
	for i, id := range order {
		if _, ok := rank[id]; id != "" && !ok {
			rank[id] = i
		}
	}
	rankOf := func(th protocol.Thread) int {
		if r, ok := rank[th.ID]; ok {
			return r
		}
		return -1
	}
	out := slices.Clone(threads)
	slices.SortStableFunc(out, func(a, b protocol.Thread) int { return rankOf(a) - rankOf(b) })
	return out
}

// ReorderSidebarThread moves draggedID to the edge of targetID in baseIDs,
// the sidebar's live IDs in display order, and returns the new sidebar
// order. IDs of currentOrder not in baseIDs and not archived, such as the
// other section's or an offline host's, follow in their order. It returns
// currentOrder and false when the move is invalid, or changes nothing and
// forceRank is false.
func ReorderSidebarThread(baseIDs, currentOrder []string, archivedIDs map[string]bool, draggedID, targetID string, edge ThreadDropEdge, forceRank bool) ([]string, bool) {
	if draggedID == "" || targetID == "" || draggedID == targetID || (edge != DropBefore && edge != DropAfter) {
		return currentOrder, false
	}
	active := uniqueIDs(baseIDs, nil, nil)
	from := slices.Index(active, draggedID)
	if from < 0 || !slices.Contains(active, targetID) {
		return currentOrder, false
	}
	moved := slices.Delete(slices.Clone(active), from, from+1)
	at := slices.Index(moved, targetID)
	if edge == DropAfter {
		at++
	}
	moved = slices.Insert(moved, at, draggedID)
	if !forceRank && slices.Equal(moved, active) {
		return currentOrder, false
	}
	return uniqueIDs(currentOrder, moved, archivedIDs), true
}

// uniqueIDs appends to dst the non-empty IDs of ids not already in dst and
// not in skip, keeping their order.
func uniqueIDs(ids, dst []string, skip map[string]bool) []string {
	seen := make(map[string]bool, len(ids)+len(dst))
	for _, id := range dst {
		seen[id] = true
	}
	for _, id := range ids {
		if id == "" || seen[id] || skip[id] {
			continue
		}
		seen[id] = true
		dst = append(dst, id)
	}
	return dst
}

// ReorderSidebarThread moves draggedID to the edge of targetID among the
// sidebar's Captains (isCaptain) or threads, and stores the new order in
// Preferences. It reports whether the order changed.
func (s *AppState) ReorderSidebarThread(draggedID, targetID string, edge ThreadDropEdge, isCaptain, forceRank bool) bool {
	source := s.Threads
	if isCaptain {
		source = s.Captains
	}
	live := make([]protocol.Thread, 0, len(source))
	for _, th := range source {
		if th.Archived || IsPendingLaunchID(th.ID) || (!isCaptain && th.Kind == protocol.ThreadKindCaptain) {
			continue
		}
		live = append(live, th)
	}
	live = ApplySidebarThreadOrder(live, s.Preferences.SidebarThreadOrder)
	baseIDs := make([]string, len(live))
	for i, th := range live {
		baseIDs[i] = th.ID
	}

	archived := make(map[string]bool)
	for _, list := range [][]protocol.Thread{s.Threads, s.Captains} {
		for _, th := range list {
			if th.Archived {
				archived[th.ID] = true
			}
		}
	}

	order, changed := ReorderSidebarThread(baseIDs, s.Preferences.SidebarThreadOrder, archived, draggedID, targetID, edge, forceRank)
	if !changed {
		return false
	}
	s.Preferences.SidebarThreadOrder = order
	s.Touch(DomainThreads, DomainSidebar)
	return true
}
