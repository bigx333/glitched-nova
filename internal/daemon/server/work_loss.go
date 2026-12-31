package server

import (
	"context"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

// errUnlessAgreed refuses a deletion until the caller has named all losses.
func errUnlessAgreed(p protocol.ThreadDeleteParams, losses []protocol.WorkLoss) error {
	if !slices.ContainsFunc(losses, func(l protocol.WorkLoss) bool { return !slices.Contains(p.Agreed, l.ID) }) {
		return nil
	}
	return protocol.NewWorkLossNeedsConfirm(losses...)
}

// errUnlessAgreedToAll refuses a deletion until the caller has agreed to all
// that goes with it.
func errUnlessAgreedToAll(p protocol.ThreadDeleteParams, goes protocol.ThreadDeletePreviewResult) error {
	return protocol.JoinNeedsConfirm(errUnlessConfirmed(p, goes.Sandboxes...), errUnlessAgreed(p, goes.Losses))
}

// goingOn is the threads on another machine that a deletion takes.
type goingOn struct {
	threads   []string
	fresh     []protocol.Thread // subagents that have a worktree of their own
	subagents bool              // of threads on this machine, and nothing else
}

// deletionPreview says what would go with threads, on any machine, and with all
// subagents under them. It is the one place that looks, for the question as for
// the deletion, so that neither can miss what the other sees.
func (s *Server) deletionPreview(ctx context.Context, ids []string) (res protocol.ThreadDeletePreviewResult, err error) {
	there, order := map[string]*goingOn{}, []string(nil)
	on := func(hostID string) *goingOn {
		if there[hostID] == nil {
			there[hostID] = &goingOn{subagents: true}
			order = append(order, hostID)
		}
		return there[hostID]
	}
	var queue []protocol.Thread
	for _, id := range ids {
		if hostID := s.resolveThreadHost(ctx, id); hostID != "" {
			g := on(hostID)
			g.threads, g.subagents = append(g.threads, id), false
		} else if t, err := s.store.GetThread(ctx, id); err == nil {
			queue = append(queue, t)
		}
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		children, err := s.store.ListThreadChildren(ctx, t.ID)
		if err != nil {
			return res, err
		}
		for _, child := range children {
			if child.Subagent != nil {
				queue = append(queue, child)
			}
		}
		if !s.isRemoteHost(t.HostID) {
			res.Add(protocol.ThreadDeletePreviewResult{Losses: s.snapshots.RollbackLosses(t.ID)})
		}
		if t.Subagent == nil || t.Subagent.Status == protocol.SubagentStatusDraft {
			continue
		}
		if !s.isRemoteHost(t.HostID) {
			loss, err := s.engine.SubagentWorkLoss(ctx, t)
			if err != nil {
				return res, err
			}
			res.Add(protocol.ThreadDeletePreviewResult{Losses: []protocol.WorkLoss{loss}})
			continue
		}
		g := on(t.HostID)
		if !slices.Contains(g.threads, t.ID) {
			g.threads = append(g.threads, t.ID)
		}
		if t.Subagent.Placement == protocol.SubagentPlacementFresh {
			g.fresh = append(g.fresh, t)
		}
	}
	for _, hostID := range order {
		if _, gone := s.deletedMachine(hostID); gone {
			continue
		}
		goes, err := s.previewThere(ctx, hostID, *there[hostID])
		if err != nil {
			return res, err
		}
		res.Add(goes)
	}
	return res, nil
}

// previewThere is deletionPreview for the threads on one other machine.
func (s *Server) previewThere(ctx context.Context, hostID string, g goingOn) (res protocol.ThreadDeletePreviewResult, err error) {
	var d remoteDeletion
	if g.subagents {
		leaving := map[string]bool{}
		for _, id := range g.threads {
			leaving[id] = true
		}
		d.host, err = s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
		d.last = err == nil && s.goesWith(ctx, d.host, leaving)
	} else {
		d = s.planRemoteDeletion(ctx, hostID, g.threads...)
	}
	all := slices.Concat(d.with, g.threads)
	if plan := planIn(ctx); plan != nil && !(d.last && s.isOfOtherLogin(ctx, d.host)) {
		held := plan.peers[hostID]
		if held == nil {
			cli := s.hosts.ConnectedPeerClient(hostID)
			if cli == nil && !d.last {
				cli, err = s.hosts.PeerClient(ctx, hostID)
				if err != nil {
					return res, err
				}
			}
			if cli != nil {
				held, err = plan.hold(ctx, hostID, cli, all, d.last)
				if err != nil {
					return res, err
				}
				if held != nil && d.last {
					copy := s.previewWithThreads(ctx, d.host, all)
					held.whole = &copy
				}
			}
		}
		if held != nil {
			if held.whole == nil {
				return held.state.Goes.From(d.host.Name), nil
			}
			_, beyond := onAndBeyond(held.state.Goes)
			res.Add(protocol.ThreadDeletePreviewResult{Sandboxes: []protocol.SandboxDeletePreview{held.whole.SandboxDeletePreview}})
			res.Add(beyond)
			return res, nil
		}
	}
	if d.last {
		res.Add(protocol.ThreadDeletePreviewResult{Sandboxes: []protocol.SandboxDeletePreview{s.previewWithThreads(ctx, d.host, all).SandboxDeletePreview}})
		if !res.Sandboxes[0].OnlyRemove {
			res.Add(s.previewBeyond(ctx, hostID, all))
		}
		return res, nil
	}
	err = s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: all}, &res)
	if protocol.UnknownMethod(err) {
		err = nil
		for _, t := range g.fresh {
			res.Losses = append(res.Losses, protocol.WorkLoss{ID: "unchecked:" + t.ID, Path: t.WorktreePath, Branch: t.Branch, Unchecked: "Nova on " + d.host.Name + " is too old for that"})
		}
	}
	return res.From(d.host.Name), err
}

// previewBeyond asks a sandbox that goes as a whole what goes with its threads
// on further machines, which a yes to deleting the sandbox doesn't cover. It
// neither wakes the sandbox nor fails, as a broken one can be deleted too.
// Without a yes, the sandbox leaves alone what is there.
func (s *Server) previewBeyond(ctx context.Context, hostID string, ids []string) protocol.ThreadDeletePreviewResult {
	cli := s.hosts.ConnectedPeerClient(hostID)
	if cli == nil {
		return protocol.ThreadDeletePreviewResult{}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var all protocol.ThreadDeletePreviewResult
	if cli.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: ids}, &all) != nil {
		return protocol.ThreadDeletePreviewResult{}
	}
	_, beyond := onAndBeyond(all)
	return beyond
}

// onAndBeyond splits what a machine told into what is on it and the rest.
func onAndBeyond(all protocol.ThreadDeletePreviewResult) (on, beyond protocol.ThreadDeletePreviewResult) {
	beyond.Sandboxes = all.Sandboxes
	for _, l := range all.Losses {
		if l.Machine == "" {
			on.Losses = append(on.Losses, l)
		} else {
			beyond.Losses = append(beyond.Losses, l)
		}
	}
	return on, beyond
}
