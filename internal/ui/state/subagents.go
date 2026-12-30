package state

import (
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// SubagentsForParent returns the non-archived subagents directly under
// parentThreadID, oldest first.
func (s *AppState) SubagentsForParent(parentThreadID string) []protocol.Thread {
	if parentThreadID == "" {
		return nil
	}
	var out []protocol.Thread
	for _, th := range s.Subagents {
		if th.ParentThreadID == parentThreadID && nestedSubagent(th) {
			out = append(out, th)
		}
	}
	sortSubagents(out)
	return out
}

// SubagentsByParent is SubagentsForParent of every thread that has some, for a
// list of many threads.
func (s *AppState) SubagentsByParent() map[string][]protocol.Thread {
	out := map[string][]protocol.Thread{}
	for _, th := range s.Subagents {
		if nestedSubagent(th) {
			out[th.ParentThreadID] = append(out[th.ParentThreadID], th)
		}
	}
	for _, list := range out {
		sortSubagents(list)
	}
	return out
}

func nestedSubagent(th protocol.Thread) bool {
	return th.Kind == protocol.ThreadKindSubagent && th.ParentThreadID != "" && th.ParentThreadID != th.ID && !th.Archived
}

func sortSubagents(list []protocol.Thread) {
	slices.SortStableFunc(list, func(a, b protocol.Thread) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// NestedSubagent is a subagent in a list, Depth levels below the first ones.
type NestedSubagent struct {
	protocol.Thread
	Depth int
}

// SubagentTree returns the subagents under a thread, each before its own.
func SubagentTree(threadID string, childrenOf func(string) []protocol.Thread) []NestedSubagent {
	var out []NestedSubagent
	seen := map[string]bool{threadID: true}
	var add func(id string, depth int)
	add = func(id string, depth int) {
		if depth >= protocol.MaxSubagentDepth {
			return
		}
		for _, sub := range childrenOf(id) {
			if sub.ID == "" || seen[sub.ID] {
				continue
			}
			seen[sub.ID] = true
			out = append(out, NestedSubagent{sub, depth})
			add(sub.ID, depth+1)
		}
	}
	add(threadID, 0)
	return out
}

// SubagentSearch returns what finds the subagents under a thread, at any depth,
// whose title has every word of query and that have the status, if one is given.
// Without both it finds none, and neither does it under a Captain, whose
// subagents no list shows.
func (s *AppState) SubagentSearch(query, status string) func(th protocol.Thread) []NestedSubagent {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 && status == "" {
		return func(protocol.Thread) []NestedSubagent { return nil }
	}
	byParent := s.SubagentsByParent()
	return func(th protocol.Thread) []NestedSubagent {
		if len(byParent[th.ID]) == 0 || s.IsCaptain(th) {
			return nil
		}
		return slices.DeleteFunc(SubagentTree(th.ID, func(id string) []protocol.Thread { return byParent[id] }), func(sub NestedSubagent) bool {
			title := strings.ToLower(sub.Title)
			return status != "" && !strings.EqualFold(string(sub.Status), status) || slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(title, w) })
		})
	}
}

// SubagentLine is what a list says under a subagent's title, "" for one of
// before subagents had a state of their own.
func SubagentLine(sub protocol.Thread) string {
	a := sub.Subagent
	if a == nil {
		return ""
	}
	line := a.Path + " · " + string(a.Status)
	if a.Placement != "" {
		line += " · " + string(a.Placement)
	}
	return line
}

// SubagentForGlyph is sub as its status glyph takes it: settled once it is done.
func SubagentForGlyph(sub protocol.Thread) protocol.Thread {
	if a := sub.Subagent; a != nil {
		sub.Settled = a.Status == protocol.SubagentStatusDone
	} else if sub.Status == protocol.ThreadStatusIdle && sub.ActiveRunID == "" {
		// Legacy Crew rows do not carry a lifecycle summary.
		sub.Settled = true
	}
	return sub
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
	byParent[threadID] = roots
	return roots, func(parentID string) []protocol.Thread { return byParent[parentID] }
}
