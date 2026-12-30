package state

import (
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// subagentDepth is how many levels below the thread's own children show.
const subagentDepth = 3

// SubagentRow is a thread in the tree below another. Those that the thread
// started itself have depth 0.
type SubagentRow struct {
	Thread protocol.Thread
	Depth  int
}

// SubagentRows lays out ThreadSubagents, each thread before those below it.
func SubagentRows(roots []protocol.Thread, childrenOf func(string) []protocol.Thread) []SubagentRow {
	var rows []SubagentRow
	var walk func(threads []protocol.Thread, depth int)
	walk = func(threads []protocol.Thread, depth int) {
		for _, t := range threads {
			rows = append(rows, SubagentRow{t, depth})
			if depth < subagentDepth {
				walk(childrenOf(t.ID), depth+1)
			}
		}
	}
	walk(roots, 0)
	return rows
}

// ThreadSubagents returns the direct children listed in a thread's
// "Subagents & tasks" card plus a lookup for their descendants. It merges the
// synced cache with fetched thread.children (fetched wins), drops archived
// threads, and leaves out Captain crew, which the "Captain crew" card shows.
func ThreadSubagents(threadID string, crewIDs []string, crew, cached, fetched []protocol.Thread) ([]protocol.Thread, func(string) []protocol.Thread) {
	byID := make(map[string]protocol.Thread, len(cached)+len(fetched))
	for _, t := range cached {
		byID[t.ID] = t
	}
	for _, t := range fetched {
		byID[t.ID] = t
	}
	byParent := make(map[string][]protocol.Thread)
	for _, t := range byID {
		if t.Archived || t.ParentThreadID == "" || t.ParentThreadID == t.ID {
			continue
		}
		byParent[t.ParentThreadID] = append(byParent[t.ParentThreadID], t)
	}
	for _, kids := range byParent {
		slices.SortFunc(kids, func(a, b protocol.Thread) int {
			return strings.Compare(a.ID, b.ID)
		})
	}
	isCrew := make(map[string]bool, len(crewIDs)+len(crew))
	for _, id := range crewIDs {
		isCrew[id] = true
	}
	for _, t := range crew {
		isCrew[t.ID] = true
	}
	var roots []protocol.Thread
	for _, t := range byParent[threadID] {
		if !isCrew[t.ID] && t.CaptainID != threadID {
			roots = append(roots, t)
		}
	}
	return roots, func(parentID string) []protocol.Thread { return byParent[parentID] }
}
