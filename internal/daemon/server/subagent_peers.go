package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The public RPCs authorize the caller against its local tree. Only the hub
// can import an external edge on a paired daemon. Do not put this method in
// the agent allowlist or forward an arbitrary client-selected RPC through it.
const methodSubagentPeer = "subagent.peer"

type peerSubagentRequest struct {
	ID           string
	ParentID     string
	Draft        *protocol.Thread
	RepoIdentity string
	Start        *protocol.SubagentStartParams
	Message      *protocol.SubagentMessageParams
	Diff         *protocol.SubagentDiffParams
	Publish      *protocol.SubagentOpenPRParams
	Stop         *protocol.SubagentStopParams
	Acknowledge  *time.Time
}
type peerSubagentResponse struct {
	Thread  protocol.Thread
	State   store.SubagentState
	Snippet string
	Result  json.RawMessage
}

func (s *Server) handleSubagentPeer(ctx context.Context, req protocol.Request) (any, error) {
	if rpcScopeFromContext(ctx) != protocol.ScopeFull {
		return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "peer authorization required", false)
	}
	p, err := decodeParams[peerSubagentRequest](req.Params)
	if err != nil {
		return nil, err
	}
	if p.ID == "" || p.ParentID == "" || p.ID == p.ParentID {
		return nil, store.ErrInvalidInput
	}
	if _, err := s.store.GetThread(ctx, p.ParentID); !errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: peer parent must be external", store.ErrInvalidInput)
	}
	unlock := s.subagentPeerLocks.Lock(p.ID)
	defer unlock()
	started := false
	t, err := s.store.GetThread(ctx, p.ID)
	if errors.Is(err, store.ErrNotFound) && p.Start != nil && p.Draft != nil {
		d := *p.Draft
		if d.ID != p.ID || d.ParentThreadID != p.ParentID || d.Subagent == nil || protocol.ResolveSubagentPath("", d.Subagent.Path) == "" {
			return nil, store.ErrInvalidInput
		}
		// Bind to a checkout on this machine. Never reuse the caller's path.
		projects, err := s.store.ListProjects(ctx, false)
		if err != nil {
			return nil, err
		}
		projectID := ""
		for _, proj := range projects {
			if proj.ID == d.ProjectID || (p.RepoIdentity != "" && proj.RepoIdentity == p.RepoIdentity) {
				projectID = proj.ID
				break
			}
		}
		if d.ProjectID != "" && projectID == "" {
			return nil, fmt.Errorf("project %q is unavailable on the target host", d.ProjectID)
		}
		d.ProjectID = projectID
		t, err = s.store.ImportSubagentDraft(ctx, d)
		if err != nil {
			return nil, err
		}
		defer func() {
			if !started {
				_ = s.store.DiscardImportedDraft(context.WithoutCancel(ctx), t.ID)
			}
		}()
	} else if err != nil {
		return nil, err
	}
	if t.Archived || t.Subagent == nil || t.ParentThreadID != p.ParentID {
		return nil, store.ErrNotFound
	}
	if p.Acknowledge != nil {
		return true, s.store.AcknowledgePeerReport(ctx, p.ID, *p.Acknowledge)
	}
	parent := protocol.Thread{ID: p.ParentID, Kind: protocol.ThreadKindThread, ProjectID: t.ProjectID, PermissionMode: t.PermissionMode, WorktreeMode: "checkout"}
	if p.Start != nil {
		if t.ProjectID == "" {
			if p.Start.Placement == protocol.SubagentPlacementFresh {
				return nil, errors.New("fresh placement requires a project on the target host")
			}
			parent.WorktreePath, err = s.worktrees.EnsureScratch(p.ParentID)
			if err != nil {
				return nil, err
			}
			parent.WorktreeMode = "scratch"
		} else {
			project, err := s.store.GetProject(ctx, t.ProjectID)
			if err != nil {
				return nil, err
			}
			parent.WorktreePath = project.RootPath
			parent.Branch = project.DefaultBranch
		}
	}
	ctx = s.engine.PeerParentContext(ctx, parent)
	var result any
	switch {
	case p.Start != nil:
		p.Start.ParentThreadID, p.Start.Ref = p.ParentID, p.ID
		if t.Subagent.Status != protocol.SubagentStatusDraft {
			return nil, errors.New("subagent already started")
		}
		result, err = s.engine.StartSubagent(ctx, *p.Start)
		started = err == nil
	case p.Message != nil:
		p.Message.ParentThreadID, p.Message.Ref = p.ParentID, p.ID
		result, err = s.engine.MessageSubagent(ctx, *p.Message)
	case p.Diff != nil:
		p.Diff.ParentThreadID, p.Diff.Ref = p.ParentID, p.ID
		result, err = s.engine.SubagentDiff(ctx, *p.Diff)
	case p.Publish != nil:
		p.Publish.ParentThreadID, p.Publish.Ref = p.ParentID, p.ID
		result, err = s.engine.OpenSubagentPR(ctx, *p.Publish, s.createPRWithArtifacts)
	case p.Stop != nil:
		result, err = s.engine.StopSubagents(ctx, protocol.SubagentStopParams{ParentThreadID: p.ParentID, Ref: p.ID, Teardown: p.Stop.Teardown})
	}
	if err != nil {
		return nil, err
	}
	return s.peerSubagentSnapshot(ctx, p.ID, result)
}

func (s *Server) peerSubagentSnapshot(ctx context.Context, id string, result any) (peerSubagentResponse, error) {
	var r peerSubagentResponse
	var err error
	r.Result, err = json.Marshal(result)
	if err != nil {
		return r, err
	}
	r.Thread, err = s.store.GetThread(ctx, id)
	if err != nil {
		return r, err
	}
	r.State, err = s.store.GetSubagentState(ctx, id)
	if err != nil {
		return r, err
	}
	if r.State.ReportAt != nil {
		messages, err := s.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: id, Limit: 20})
		if err != nil {
			return r, err
		}
		for _, m := range messages.Messages {
			if m.Role == protocol.RoleAssistant && m.RunID == r.State.ReportRunID {
				snippet := []rune(strings.TrimSpace(m.Text))
				r.Snippet = string(snippet[:min(2000, len(snippet))])
			}
		}
	}
	return r, nil
}

func (s *Server) routePeerSubagent(ctx context.Context, t protocol.Thread, p peerSubagentRequest) (peerSubagentResponse, error) {
	unlock := s.subagentPeerLocks.Lock(t.ID)
	defer unlock()
	var r peerSubagentResponse
	project, err := s.store.PeerProject(ctx, t.ID)
	if err != nil {
		return r, err
	}
	p.ID, p.ParentID = t.ID, t.ParentThreadID
	if p.Start != nil {
		if p.Start.StackOn != "" {
			sibling, err := s.engine.ResolveSubagent(ctx, t.ParentThreadID, p.Start.StackOn)
			if err != nil || sibling.HostID != t.HostID || sibling.ParentThreadID != t.ParentThreadID {
				return r, errors.New("stackOn requires a sibling on the same host")
			}
			p.Start.StackOn = sibling.ID
		}
		if t.ProjectID != "" {
			if proj, err := s.store.GetProject(ctx, t.ProjectID); err == nil {
				p.RepoIdentity = proj.RepoIdentity
			}
		}
		draft := t
		draft.ProjectID = project
		draft.HostID = ""
		draft.WorktreePath = ""
		p.Draft = &draft
	}
	if p.Start != nil || p.Message != nil {
		// The peer may accept a turn even if the caller disconnects before its
		// response arrives. Register the watch before crossing that boundary.
		if err := s.store.SetPeerActive(ctx, t.ID, true); err != nil {
			return r, err
		}
	}
	if err := s.proxyTypedRPC(ctx, t.HostID, methodSubagentPeer, p, &r); err != nil {
		if p.Start != nil && ctx.Err() == nil {
			_ = s.store.SetPeerActive(ctx, t.ID, false)
		}
		return r, err
	}
	if r.Thread.ID != t.ID || r.Thread.ParentThreadID != t.ParentThreadID || r.Thread.Subagent == nil || r.Thread.Subagent.Path != t.Subagent.Path {
		return r, errors.New("peer returned an unrelated subagent")
	}
	r.Thread.HostID = t.HostID
	s.rememberRemoteThreadInfo(r.Thread, t.HostID)
	if err := s.store.SyncPeerSubagent(context.WithoutCancel(ctx), r.Thread, r.State, r.Snippet); err != nil {
		return r, err
	}
	// Acknowledge only a durably received report. If disconnected here,
	// replay is harmless because the hub retained the report watermark.
	if r.State.ReportAt != nil {
		ack := peerSubagentRequest{ID: t.ID, ParentID: t.ParentThreadID, Acknowledge: r.State.ReportAt}
		_ = s.proxyTypedRPC(ctx, t.HostID, methodSubagentPeer, ack, nil)
	}
	if t.Subagent.Status != r.Thread.Subagent.Status || r.State.ReportAt != nil {
		s.engine.PeerSubagentChanged(context.WithoutCancel(ctx), r.Thread, t.ActiveRunID)
	}
	// The hub owns read/unread state once the snapshot has been committed.
	if local, err := s.store.GetSubagentState(ctx, t.ID); err == nil {
		r.Thread.Subagent.ReportAt = local.ReportAt
	}
	return r, nil
}

func (s *Server) startSubagent(ctx context.Context, p protocol.SubagentStartParams) (protocol.SubagentResult, error) {
	t, err := s.engine.ResolveSubagent(ctx, p.ParentThreadID, p.Ref)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	if t.Subagent.Status != protocol.SubagentStatusDraft {
		return protocol.SubagentResult{}, fmt.Errorf("%w: expected a draft", store.ErrInvalidInput)
	}
	if p.Placement == protocol.SubagentPlacementFresh {
		parent, err := s.engine.SubagentParent(ctx, t.ParentThreadID)
		if err != nil {
			return protocol.SubagentResult{}, err
		}
		if _, err := enforceServerPermissionCeiling(parent.PermissionMode, t.PermissionMode); err != nil {
			return protocol.SubagentResult{}, err
		}
	}
	if !s.isRemoteHost(t.HostID) {
		return s.engine.StartSubagent(ctx, p)
	}
	r, err := s.routePeerSubagent(ctx, t, peerSubagentRequest{Start: &p})
	return r.turnResult(err)
}

func (r peerSubagentResponse) turnResult(err error) (protocol.SubagentResult, error) {
	var result protocol.SubagentResult
	if err != nil {
		return result, err
	}
	// A short run can finish between the peer's turn commit and snapshot.
	if err := json.Unmarshal(r.Result, &result); err != nil {
		return result, err
	}
	result.Thread = r.Thread
	return result, nil
}

// Active remote children remain durable through a hub restart or a missed
// realtime event. A terminal snapshot takes the child out of the watch set.
func (s *Server) watchSubagentPeers(ctx context.Context) {
	defer s.serveWG.Done()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			ids, err := s.store.ActivePeerSubagents(ctx)
			if err != nil {
				continue
			}
			for _, id := range ids {
				t, err := s.store.GetThread(ctx, id)
				if err != nil || t.Archived || t.Subagent == nil || !s.isRemoteHost(t.HostID) {
					continue
				}
				poll, cancel := context.WithTimeout(ctx, 5*time.Second)
				_, _ = s.routePeerSubagent(poll, t, peerSubagentRequest{})
				cancel()
			}
		}
	}
}

// Walk each foreign subtree under its own root. The returned host ID comes
// from the authorized local edge, not a reference supplied by the caller.
func (s *Server) listSubagentTree(ctx context.Context, p protocol.SubagentListParams) (protocol.SubagentListResult, error) {
	result, err := s.engine.ListSubagents(ctx, p)
	if err != nil || !p.Tree {
		return result, err
	}
	local := result.Subagents
	result.Subagents = []protocol.Thread{}
	for _, t := range local {
		result.Subagents = append(result.Subagents, t)
		if !s.isRemoteHost(t.HostID) || t.Subagent.Status == protocol.SubagentStatusDraft {
			continue
		}
		var remote protocol.SubagentListResult
		if err := s.proxyTypedRPC(ctx, t.HostID, protocol.MethodSubagentList, protocol.SubagentListParams{ParentThreadID: t.ID, Tree: true}, &remote); err != nil {
			return result, err
		}
		for _, child := range remote.Subagents {
			child.HostID = t.HostID
			s.rememberRemoteThreadInfo(child, t.HostID)
			result.Subagents = append(result.Subagents, child)
		}
	}
	return result, nil
}

func (s *Server) routeNestedSubagent(ctx context.Context, parent protocol.Thread, req protocol.Request, ref string) (any, bool, error) {
	base := ""
	if parent.Subagent != nil {
		base = parent.Subagent.Path
	}
	tree, err := s.listSubagentTree(ctx, protocol.SubagentListParams{ParentThreadID: parent.ID, Tree: true})
	if err != nil {
		return nil, true, err
	}
	if t, ok := findSubagent(tree.Subagents, base, ref); ok && s.isRemoteHost(t.HostID) {
		var params map[string]any
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, true, err
		}
		params["parentThreadId"], params["ref"] = t.ParentThreadID, t.ID
		raw, err := s.hosts.ProxyRPC(ctx, t.HostID, req.Method, params)
		return raw, true, err
	}
	return nil, false, nil
}

func (s *Server) stopSubagentTree(ctx context.Context, p protocol.SubagentStopParams) (protocol.SubagentStopResult, error) {
	result := protocol.SubagentStopResult{Stopped: []string{}}
	if p.Ref != "" {
		p.Refs = append(p.Refs, p.Ref)
	}
	if p.All == (len(p.Refs) > 0) {
		return result, store.ErrInvalidInput
	}

	// Resolve the entire selection before interrupting any runs. Only expand
	// foreign subtrees when necessary: an offline peer must not block a local stop.
	var targets []protocol.Thread
	expand := p.All
	for _, ref := range p.Refs {
		t, err := s.engine.ResolveSubagent(ctx, p.ParentThreadID, ref)
		if errors.Is(err, store.ErrNotFound) {
			expand = true
			break
		}
		if err != nil {
			return result, err
		}
		targets = append(targets, t)
	}
	if expand {
		parent, err := s.engine.SubagentParent(ctx, p.ParentThreadID)
		if err != nil {
			return result, err
		}
		tree, err := s.listSubagentTree(ctx, protocol.SubagentListParams{ParentThreadID: parent.ID, Tree: true})
		if err != nil {
			return result, err
		}
		targets = tree.Subagents
		if !p.All {
			path := ""
			if parent.Subagent != nil {
				path = parent.Subagent.Path
			}
			targets = nil
			for _, ref := range p.Refs {
				if t, ok := findSubagent(tree.Subagents, path, ref); ok {
					targets = append(targets, t)
				} else {
					return result, store.ErrNotFound
				}
			}
		}
	}
	seen := make(map[string]bool)
	for _, t := range targets {
		if seen[t.ID] || t.Subagent.Status != protocol.SubagentStatusWorking {
			continue
		}
		seen[t.ID] = true
		if s.isRemoteHost(t.HostID) {
			// A direct peer edge needs an immediate snapshot to release any
			// locally deferred ancestors. Deeper edges belong to the peer.
			if _, err := s.store.PeerProject(ctx, t.ID); err == nil {
				if _, err := s.routePeerSubagent(ctx, t, peerSubagentRequest{Stop: &p}); err != nil {
					return result, err
				}
			} else if errors.Is(err, store.ErrNotFound) {
				stop := protocol.SubagentStopParams{ParentThreadID: t.ParentThreadID, Ref: t.ID, Teardown: p.Teardown}
				if _, err := s.hosts.ProxyRPC(ctx, t.HostID, protocol.MethodSubagentStop, stop); err != nil {
					return result, err
				}
			} else {
				return result, err
			}
		} else if err := s.engine.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: t.ID, Teardown: p.Teardown}); err != nil {
			return result, err
		}
		result.Stopped = append(result.Stopped, t.ID)
	}
	result.Count = len(result.Stopped)
	return result, nil
}

func findSubagent(tree []protocol.Thread, parentPath, ref string) (protocol.Thread, bool) {
	path := protocol.ResolveSubagentPath(parentPath, ref)
	for _, t := range tree {
		if t.ID == ref || (t.Subagent != nil && t.Subagent.Path == path) {
			return t, true
		}
	}
	return protocol.Thread{}, false
}
