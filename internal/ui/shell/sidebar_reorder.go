package shell

import (
	"slices"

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

// attachSidebarReorderTarget makes row take dragged sidebar threads and
// move them before or after target, drawing an insertion line at that edge
// while one is over it.
func attachSidebarReorderTarget(st *state.AppState, row ui.Element, target sidebarReorderTarget) {
	if state.IsPendingLaunchID(target.threadID) {
		return
	}
	edge := state.DropNone
	setEdge := func(next state.ThreadDropEdge) {
		if next != edge {
			edge = next
			row.Repaint()
		}
	}
	row.DrawOver(func(pt *ui.Painter, r ui.Rect) {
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
		next := dropEdgeForPoint(row, at)
		if !target.canAccept(drag, next) {
			next = state.DropNone
		}
		setEdge(next)
	})
	row.OnDragOver(func(_ DragSidebarThread, over bool) {
		if !over {
			setEdge(state.DropNone)
		}
	})
	row.OnDrop(func(drag DragSidebarThread, at ui.Point) {
		setEdge(state.DropNone)
		dropEdge := dropEdgeForPoint(row, at)
		accepted := target.canAccept(drag, dropEdge)
		// A row of a folder files what drops on it, as the folder does.
		filing := target.crossGroup && drag.FolderID != target.folderID
		if filing {
			moveThreadToFolder(st, drag.ThreadID, target.folderID)
		}
		if accepted && st.ReorderSidebarThread(drag.ThreadID, target.threadID, dropEdge, target.isCaptain, filing) {
			persistShellLayoutPrefs(st)
		}
	})
}

func threadIDsOf(items []protocol.Thread) []string {
	ids := make([]string, len(items))
	for i, th := range items {
		ids[i] = th.ID
	}
	return ids
}
