package server

import (
	"context"
	"slices"

	"glitched-nova/internal/protocol"
)

// errUnlessAgreed refuses a deletion until the caller has named all losses.
func errUnlessAgreed(p protocol.ThreadDeleteParams, losses []protocol.WorkLoss) error {
	if !slices.ContainsFunc(losses, func(l protocol.WorkLoss) bool { return !slices.Contains(p.LoseWork, l.ID) }) {
		return nil
	}
	return protocol.NewWorkLossNeedsConfirm(losses...)
}

// workLosses returns the work that would go with threads of this machine and all
// subagents under them. Sandboxes that would go as a whole are asked about by
// confirmSubagentSandboxes, and their files with them.
func (s *Server) workLosses(ctx context.Context, ids ...string) ([]protocol.WorkLoss, error) {
	var losses []protocol.WorkLoss
	add := func(more ...protocol.WorkLoss) {
		for _, l := range more {
			if l.ID != "" && !slices.ContainsFunc(losses, func(have protocol.WorkLoss) bool { return have.ID == l.ID }) {
				losses = append(losses, l)
			}
		}
	}
	elsewhere := map[string][]protocol.Thread{}
	var order []string
	seen := map[string]bool{}
	var queue []protocol.Thread
	for _, id := range ids {
		if t, err := s.store.GetThread(ctx, id); err == nil {
			queue = append(queue, t)
		}
	}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		children, err := s.store.ListThreadChildren(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if child.Subagent != nil {
				queue = append(queue, child)
			}
		}
		if t.Subagent == nil || t.Subagent.Status == protocol.SubagentStatusDraft {
			continue
		}
		if !s.isRemoteHost(t.HostID) {
			loss, err := s.engine.SubagentWorkLoss(ctx, t)
			if err != nil {
				return nil, err
			}
			add(loss)
			continue
		}
		if elsewhere[t.HostID] == nil {
			order = append(order, t.HostID)
		}
		elsewhere[t.HostID] = append(elsewhere[t.HostID], t)
	}
	for _, hostID := range order {
		if _, gone := s.deletedMachine(hostID); gone {
			continue
		}
		threads := elsewhere[hostID]
		leaving := map[string]bool{}
		p := protocol.ThreadDeletePreviewParams{}
		for _, t := range threads {
			leaving[t.ID] = true
			p.IDs = append(p.IDs, t.ID)
		}
		host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
		if err == nil && s.goesWith(ctx, host, leaving) {
			continue
		}
		var res protocol.ThreadDeletePreviewResult
		switch err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadDeletePreview, p, &res); {
		case protocol.UnknownMethod(err):
			for _, t := range threads {
				if t.Subagent.Placement == protocol.SubagentPlacementFresh {
					add(protocol.WorkLoss{ID: "unchecked:" + t.ID, Path: t.WorktreePath, Branch: t.Branch, Unchecked: "Nova on " + host.Name + " is too old for that"})
				}
			}
		case err != nil:
			return nil, err
		}
		add(res.Losses...)
	}
	return losses, nil
}
