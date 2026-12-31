package shell

import (
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// sidebarReorderTarget is a sidebar row that dragged threads drop before
// or after. groupIDs are the IDs of its group in display order. Threads
// from other groups drop on it only when crossGroup, as folders file them.
type sidebarReorderTarget struct {
	threadID   string
	groupKey   string
	folderID   string
	crossGroup bool
	isCaptain  bool
	groupIDs   []string
}

func (t sidebarReorderTarget) canAccept(drag DragSidebarThread, edge state.ThreadDropEdge) bool {
	if edge == state.DropNone || drag.ThreadID == "" || drag.ThreadID == t.threadID ||
		state.IsPendingLaunchID(drag.ThreadID) || drag.IsCaptain != t.isCaptain {
		return false
	}
	if drag.GroupKey != t.groupKey {
		return t.crossGroup
	}
	at := slices.Index(t.groupIDs, t.threadID)
	from := slices.Index(t.groupIDs, drag.ThreadID)
	if at < 0 || from < 0 {
		return true
	}
	return !(edge == state.DropBefore && from == at-1) && !(edge == state.DropAfter && from == at+1)
}

// dropEdgeForPoint returns the edge of row nearest at, a point in the window.
func dropEdgeForPoint(row ui.Element, at ui.Point) state.ThreadDropEdge {
	_, ly, ok := row.WindowToLocal(at.X, at.Y)
	h := row.Bounds().H
	if !ok || h <= 0 {
		return state.DropNone
	}
	if ly < h/2 {
		return state.DropBefore
	}
	return state.DropAfter
}

// reorderGroupIDs returns the display order of target's group so reordering
// ranks only that group. With a sidebar filter it has the hidden siblings too,
// each behind the one it follows without the filter.
func reorderGroupIDs(st *state.AppState, target sidebarReorderTarget, now time.Time) []string {
	if st == nil || strings.TrimSpace(st.Sidebar.ThreadFilter) == "" {
		return target.groupIDs
	}
	// Rows that are held in place can differ from the group as it is now.
	ids, at := slices.Clone(target.groupIDs), 0
	for _, id := range unfilteredGroupIDs(st, target, now) {
		if i := slices.Index(ids, id); i >= 0 {
			at = i + 1
			continue
		}
		ids = slices.Insert(ids, at, id)
		at++
	}
	return ids
}

func unfilteredGroupIDs(st *state.AppState, target sidebarReorderTarget, now time.Time) []string {
	if target.isCaptain {
		visible := make([]protocol.Thread, 0, len(st.Captains))
		for _, capThread := range st.Captains {
			if !capThread.Archived {
				visible = append(visible, capThread)
			}
		}
		return threadIDsOf(state.ApplySidebarThreadOrder(visible, st.Preferences.SidebarThreadOrder))
	}
	all := make([]protocol.Thread, 0, len(st.Threads))
	for _, th := range st.Threads {
		if !th.Archived && th.Kind != protocol.ThreadKindCaptain {
			all = append(all, th)
		}
	}
	all = state.ApplySidebarThreadOrder(all, st.Preferences.SidebarThreadOrder)
	if st.Sidebar.Mode == state.SidebarModeActivity {
		buckets := collectActivityBucketsAt(st, nil, all, now)
		for _, spec := range append(slices.Clone(activitySections), activitySettledSection) {
			if spec.key == target.groupKey {
				return threadIDsOf(buckets[spec.cat])
			}
		}
		return target.groupIDs
	}
	for _, g := range st.GroupThreads(all) {
		if g.Key == target.groupKey {
			return threadIDsOf(g.Threads)
		}
	}
	return target.groupIDs
}

// attachSidebarReorderTarget makes row take dragged sidebar threads and
// move them before or after target, drawing an insertion line at that edge
// while one is over it.
func attachSidebarReorderTarget(st *state.AppState, row ui.Element, target sidebarReorderTarget) {
	if state.IsPendingLaunchID(target.threadID) {
		return
	}
	var (
		hoverActive bool
		hoverDrag   DragSidebarThread
		hoverAt     ui.Point
		paintedEdge state.ThreadDropEdge
	)
	edgeAt := func(drag DragSidebarThread, at ui.Point) state.ThreadDropEdge {
		edge := dropEdgeForPoint(row, at)
		if !target.canAccept(drag, edge) {
			return state.DropNone
		}
		return edge
	}
	clearHover := func() {
		hoverActive = false
		if paintedEdge != state.DropNone {
			paintedEdge = state.DropNone
			row.Repaint()
		}
	}
	row.DrawOver(func(pt *ui.Painter, r ui.Rect) {
		if !hoverActive {
			paintedEdge = state.DropNone
			return
		}
		// Compute against live geometry each paint so auto-scroll never shows a
		// stale edge while the pointer stands still.
		edge := edgeAt(hoverDrag, hoverAt)
		paintedEdge = edge
		if edge == state.DropNone {
			return
		}
		accent := pt.Theme().Accent
		y := r.Y + 1
		if edge == state.DropAfter {
			y = r.Y + r.H - 3
		}
		pt.Fill(ui.Rect{X: r.X + 6, Y: y, W: r.W - 12, H: 2}, accent, 1)
		pt.Fill(ui.Rect{X: r.X + 4, Y: y - 1, W: 4, H: 4}, accent, 2)
	})
	row.OnDragMove(func(drag DragSidebarThread, at ui.Point) {
		hoverActive = true
		hoverDrag = drag
		hoverAt = at
		if next := edgeAt(drag, at); next != paintedEdge {
			row.Repaint()
		}
	})
	row.OnDragOver(func(_ DragSidebarThread, over bool) {
		if !over {
			clearHover()
		}
	})
	row.OnDrop(func(drag DragSidebarThread, at ui.Point) {
		clearHover()
		dropEdge := dropEdgeForPoint(row, at)
		if !target.canAccept(drag, dropEdge) {
			return
		}
		filing := target.crossGroup && !drag.IsCaptain && drag.FolderID != target.folderID
		if filing {
			moveThreadToFolder(st, drag.ThreadID, target.folderID)
		}
		// The others keep their places: a section of the Activity view has only some
		// of a project or folder, and the order can name threads that aren't known now.
		groupIDs := st.WithHiddenSiblings(reorderGroupIDs(st, target, time.Now()), target.isCaptain)
		st.MoveSidebarThread(groupIDs, drag.ThreadID, target.threadID, dropEdge, target.isCaptain, filing, func(err error) {
			st.PushToast(state.ToastError, "Order not changed", err.Error())
		})
	})
}

func threadIDsOf(items []protocol.Thread) []string {
	ids := make([]string, len(items))
	for i, th := range items {
		ids[i] = th.ID
	}
	return ids
}
