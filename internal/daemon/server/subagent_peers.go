package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The public RPCs authorize the caller against its local tree. Only the hub
// can import an external edge on a paired daemon. Do not put this method in
// the agent allowlist or forward an arbitrary client-selected RPC through it.
const methodSubagentPeer = hosts.MethodSubagentPeer

type peerSubagentRequest struct {
	ID            string
	ParentID      string
	Draft         *protocol.Thread
	RepoIdentity  string
	ExpectProject bool
	Start         *protocol.SubagentStartParams
	Message       *protocol.SubagentMessageParams
	Diff          *protocol.SubagentDiffParams
	Publish       *protocol.SubagentOpenPRParams
	Stop          *protocol.SubagentStopParams
	Acknowledge   *time.Time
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
		// Prefer an exact explicit project ID; use repo identity only for
		// implicit inherited project selection.
		projects, err := s.store.ListProjects(ctx, false)
		if err != nil {
			return nil, err
		}
		projectID := ""
		if d.ProjectID != "" {
			for _, proj := range projects {
				if proj.ID == d.ProjectID {
					projectID = proj.ID
					break
				}
			}
		} else if p.RepoIdentity != "" {
			for _, proj := range projects {
				if proj.RepoIdentity == p.RepoIdentity {
					projectID = proj.ID
					break
				}
			}
		}
		if (d.ProjectID != "" || p.ExpectProject) && projectID == "" {
			if d.ProjectID != "" {
				return nil, fmt.Errorf("%w: project %q is unavailable on the target host", store.ErrInvalidInput, d.ProjectID)
			}
			return nil, fmt.Errorf("%w: inherited project is unavailable on the target host", store.ErrInvalidInput)
		}
		d.ProjectID = projectID
		if err := s.engine.CheckThreadModel(ctx, d.ProviderID, d.ModelID); err != nil {
			return nil, err
		}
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
	if p.Start != nil && p.Draft != nil && p.Draft.PermissionMode != "" && t.Subagent.Status == protocol.SubagentStatusDraft {
		// It may be from a start that failed, and the user lowered it since.
		if _, err := s.store.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: t.ID, PermissionMode: &p.Draft.PermissionMode, KeepLowerAccess: true}); err != nil {
			return nil, err
		}
		if t, err = s.store.GetThread(ctx, t.ID); err != nil {
			return nil, err
		}
	}
	if p.Acknowledge != nil {
		return true, s.store.AcknowledgePeerReport(ctx, p.ID, *p.Acknowledge)
	}
	parent := protocol.Thread{ID: p.ParentID, Kind: protocol.ThreadKindThread, ProjectID: t.ProjectID, PermissionMode: t.PermissionMode, WorktreeMode: "checkout"}
	if p.Start != nil {
		if t.ProjectID == "" {
			if p.Start.Placement == protocol.SubagentPlacementFresh {
				return nil, fmt.Errorf("%w: fresh placement requires a project on the target host", store.ErrInvalidInput)
			}
			parent.WorktreePath, err = s.worktrees.EnsureScratch(p.ParentID)
			if err != nil {
				return nil, err
			}
			parent.WorktreeMode = "scratch"
		} else {
			defer s.engine.UseFolders()()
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
			// A retry after a lost successful response reconciles the existing
			// started child instead of clearing the hub's durable watch.
			return s.peerSubagentSnapshot(ctx, p.ID, protocol.SubagentResult{Thread: t, RunID: t.ActiveRunID, Started: true})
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
		result, err = s.engine.OpenSubagentPR(ctx, *p.Publish, s.createPRWithArtifacts, s.subagentPRDetail)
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

// The peer has one wire method for commands, snapshots, diffs and receipts.
// Only commands may start the machine or reset its idle timer.
func (s *Server) callSubagentPeer(ctx context.Context, hostID string, p peerSubagentRequest, out any) error {
	if p.Start == nil && p.Message == nil && p.Publish == nil && p.Stop == nil {
		cli, err := s.hosts.NoWakePeerClient(ctx, hostID)
		if err != nil {
			return err
		}
		if cli == nil {
			return hosts.ErrLocalHost
		}
		return cli.Call(ctx, methodSubagentPeer, p, out)
	}
	return s.proxyTypedRPC(ctx, hostID, methodSubagentPeer, hosts.AtSend(func(ctx context.Context) (_ any, err error) {
		if p.Start != nil {
			p.Draft.PermissionMode, err = s.startAccess(ctx, p.ID, p.Start.Placement)
		}
		return p, err
	}), out)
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
		p.ExpectProject = project != "" || t.ProjectID != ""
		draft := t
		draft.ProjectID = project
		draft.HostID = ""
		draft.WorktreePath = ""
		p.Draft = &draft
	}
	watched := false // by this call
	if p.Start != nil || p.Message != nil {
		// The peer may accept a turn even if the caller disconnects before its
		// response arrives. Register the watch before crossing that boundary.
		if watched, err = s.store.SetPeerActive(ctx, t.ID, true); err != nil {
			return r, err
		}
	}
	if err := s.callSubagentPeer(ctx, t.HostID, p, &r); err != nil {
		// Clear the durable watch only on a definitive peer rejection. Leave
		// ambiguous transport failures active so watchSubagentPeers reconciles,
		// and so an earlier start whose answer was lost: it may run there.
		isPoll := p.Start == nil && p.Message == nil && p.Diff == nil && p.Publish == nil && p.Stop == nil && p.Acknowledge == nil
		if (p.Start != nil && watched && isDefinitivePeerRejection(err)) || (isPoll && t.Subagent.Status == protocol.SubagentStatusDraft && isPeerNotFound(err)) {
			bg := context.WithoutCancel(ctx)
			_, _ = s.store.SetPeerActive(bg, t.ID, false)
			s.engine.ReleaseSubagentAncestors(bg, t.ParentThreadID, t.ActiveRunID)
		}
		return peerSubagentResponse{}, err
	}
	if r.Thread.ID != t.ID || r.Thread.ParentThreadID != t.ParentThreadID || r.Thread.Subagent == nil || r.Thread.Subagent.Path != t.Subagent.Path {
		return peerSubagentResponse{}, errors.New("peer returned an unrelated subagent")
	}
	r.Thread.HostID = t.HostID
	s.rememberRemoteThreadInfo(r.Thread, t.HostID)
	bg := context.WithoutCancel(ctx)
	deactivated, err := s.store.SyncPeerSubagent(bg, r.Thread, r.State, r.Snippet)
	if err != nil {
		return r, err
	}
	// Acknowledge only a durably received report. If disconnected here,
	// replay is harmless because the hub retained the report watermark.
	if r.State.ReportAt != nil {
		ack := peerSubagentRequest{ID: t.ID, ParentID: t.ParentThreadID, Acknowledge: r.State.ReportAt}
		_ = s.callSubagentPeer(ctx, t.HostID, ack, nil)
	}
	// The hub owns read/unread state once the snapshot has been committed.
	// Refresh ReportAt before evaluating changes so a replayed, already-read
	// report does not hide a watch deactivation that should release ancestors.
	if local, err := s.store.GetSubagentState(bg, t.ID); err == nil {
		r.Thread.Subagent.ReportAt = local.ReportAt
	}
	if t.Subagent.Status != r.Thread.Subagent.Status || r.State.ReportAt != nil || deactivated {
		s.engine.PeerSubagentChanged(bg, r.Thread, t.ActiveRunID, deactivated)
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
	if _, err := s.startAccess(ctx, t.ID, p.Placement); err != nil {
		return protocol.SubagentResult{}, err
	}
	if !s.isRemoteHost(t.HostID) {
		return s.engine.StartSubagent(ctx, p)
	}
	if err := s.engine.MayStartUnder(t.ParentThreadID); err != nil {
		return protocol.SubagentResult{}, err
	}
	r, err := s.routePeerSubagent(ctx, t, peerSubagentRequest{Start: &p})
	return r.turnResult(err)
}

// startAccess is what a draft would start with now. It refuses more than its
// parent has.
func (s *Server) startAccess(ctx context.Context, draftID string, placement protocol.SubagentPlacement) (protocol.PermissionMode, error) {
	draft, err := s.store.GetThread(ctx, draftID)
	if err != nil {
		return "", err
	}
	mode, err := hosts.AccessOf(ctx, draft, s.store.GetPreferences)
	if err != nil || placement != protocol.SubagentPlacementFresh {
		return mode, err
	}
	parent, err := s.engine.SubagentParent(ctx, draft.ParentThreadID)
	if err != nil {
		return "", err
	}
	ceiling, err := hosts.AccessOf(ctx, parent, s.store.GetPreferences)
	if err != nil {
		return "", err
	}
	return enforceServerPermissionCeiling(ceiling, mode)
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
				// Leaves the user as long to answer ssh as anything else does.
				poll, cancel := context.WithTimeout(hosts.Unasked(ctx), hosts.DefaultSSHTunnelReadyTimeout+2*time.Second)
				_, _ = s.routePeerSubagent(poll, t, peerSubagentRequest{})
				cancel()
			}
		}
	}
}

// Walk each foreign subtree under its own root. The returned host ID comes
// from the authorized local edge, not a reference supplied by the caller.
func (s *Server) listSubagentTreeWithOwners(ctx context.Context, p protocol.SubagentListParams) (protocol.SubagentListResult, map[string]string, error) {
	owners := map[string]string{}
	result, err := s.engine.ListSubagents(ctx, p)
	if err != nil || !p.Tree {
		return result, owners, err
	}
	local := result.Subagents
	result.Subagents = []protocol.Thread{}
	for _, t := range local {
		result.Subagents = append(result.Subagents, t)
		if !s.isRemoteHost(t.HostID) || t.Subagent.Status == protocol.SubagentStatusDraft {
			continue
		}
		if _, gone := s.deletedMachine(t.HostID); gone {
			continue // Its own subagents went with the machine.
		}
		owners[t.ID] = t.ID
		var remote protocol.SubagentListResult
		if err := s.proxyTypedRPC(ctx, t.HostID, protocol.MethodSubagentList, protocol.SubagentListParams{ParentThreadID: t.ID, Tree: true}, &remote); err != nil {
			return result, owners, err
		}
		for _, child := range remote.Subagents {
			child.HostID = t.HostID
			s.rememberRemoteThreadInfo(child, t.HostID)
			s.rememberRemoteSubagentOwner(child.ID, t.ID)
			owners[child.ID] = t.ID
			result.Subagents = append(result.Subagents, child)
		}
	}
	return result, owners, nil
}

func (s *Server) listSubagentTree(ctx context.Context, p protocol.SubagentListParams) (protocol.SubagentListResult, error) {
	result, _, err := s.listSubagentTreeWithOwners(ctx, p)
	return result, err
}

func (s *Server) routeNestedSubagent(ctx context.Context, parent protocol.Thread, req protocol.Request, ref string) (any, bool, error) {
	base := ""
	if parent.Subagent != nil {
		base = parent.Subagent.Path
	}
	tree, owners, err := s.listSubagentTreeWithOwners(ctx, protocol.SubagentListParams{ParentThreadID: parent.ID, Tree: true})
	if err != nil {
		return nil, true, err
	}
	if t, ok := findSubagent(tree.Subagents, base, ref); ok && s.isRemoteHost(t.HostID) {
		var params map[string]any
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, true, err
		}
		params["parentThreadId"], params["ref"] = t.ParentThreadID, t.ID
		if ownerID := owners[t.ID]; ownerID != "" && (req.Method == protocol.MethodSubagentStart || req.Method == protocol.MethodSubagentMessage) {
			unlock := s.subagentPeerLocks.Lock(ownerID)
			defer unlock()
			if _, err := s.store.SetPeerActive(ctx, ownerID, true); err != nil {
				return nil, true, err
			}
		}
		raw, err := s.hosts.ProxyRPC(ctx, t.HostID, req.Method, params)
		return raw, true, err
	}
	return nil, false, nil
}

func (s *Server) rememberRemoteSubagentOwner(threadID, ownerID string) {
	if threadID == "" || ownerID == "" {
		return
	}
	s.remoteIndexMu.Lock()
	if s.remoteSubagentOwners == nil {
		s.remoteSubagentOwners = make(map[string]string)
	}
	s.remoteSubagentOwners[threadID] = ownerID
	s.remoteIndexMu.Unlock()
}

// resolveRemoteSubagentOwner returns the exact local direct subagent_peers edge
// that owns threadID on hostID, never activating unrelated settled peers.
// Returns an error instead of "" when subtree inspection fails before ownership
// can be confirmed or ruled out.
func (s *Server) resolveRemoteSubagentOwner(ctx context.Context, threadID, hostID string) (string, error) {
	if threadID == "" || !s.isRemoteHost(hostID) {
		return "", nil
	}
	if _, err := s.store.PeerProject(ctx, threadID); err == nil {
		return threadID, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	s.remoteIndexMu.RLock()
	ownerID := s.remoteSubagentOwners[threadID]
	meta, known := s.remoteThreadMeta[threadID]
	s.remoteIndexMu.RUnlock()
	if ownerID != "" {
		if _, err := s.store.PeerProject(ctx, ownerID); err == nil {
			return ownerID, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
	}
	if known && meta.Kind != protocol.ThreadKindSubagent && meta.Subagent == nil {
		return "", nil
	}
	peers, err := s.store.PeerSubagentsByHost(ctx, hostID)
	if err != nil {
		return "", err
	}
	if len(peers) == 0 {
		return "", nil
	}
	var lookupErr error
	for _, peerID := range peers {
		var remote protocol.SubagentListResult
		if perr := s.proxyTypedRPC(ctx, hostID, protocol.MethodSubagentList, protocol.SubagentListParams{ParentThreadID: peerID, Tree: true}, &remote); perr != nil {
			if lookupErr == nil {
				lookupErr = perr
			}
			continue
		}
		for _, child := range remote.Subagents {
			s.rememberRemoteSubagentOwner(child.ID, peerID)
			if child.ID == threadID {
				return peerID, nil
			}
		}
	}
	if lookupErr != nil {
		return "", lookupErr
	}
	return "", nil
}

func (s *Server) proxyRemoteThreadRPC(ctx context.Context, threadID, hostID, method string, params any, watchSubagent bool) (any, error) {
	return s.proxyRemoteThreadCommand(ctx, threadID, hostID, method, "", params, watchSubagent)
}

func (s *Server) proxyRemoteThreadCommand(ctx context.Context, threadID, hostID, method, commandID string, params any, watchSubagent bool) (any, error) {
	if watchSubagent {
		ownerID, err := s.resolveRemoteSubagentOwner(ctx, threadID, hostID)
		if err != nil {
			return nil, err
		}
		if ownerID != "" {
			unlock := s.subagentPeerLocks.Lock(ownerID)
			defer unlock()
			if _, err := s.store.SetPeerActive(ctx, ownerID, true); err != nil {
				return nil, err
			}
		}
	}
	return s.hosts.ProxyCommand(ctx, hostID, method, commandID, params)
}

func isDefinitivePeerRejection(err error) bool {
	if errors.Is(err, store.ErrInvalidInput) || errors.Is(err, store.ErrNotFound) || errors.Is(err, hosts.ErrNotSent) {
		return true
	}
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Retryable {
		return false
	}
	switch rpcErr.Code {
	case protocol.ErrCodeInvalidRequest, protocol.ErrCodeUnauthorized, protocol.ErrCodeForbidden,
		protocol.ErrCodeNotFound, protocol.ErrCodeAlreadyExists,
		protocol.ErrCodePrecondition, protocol.ErrCodeUnsupported:
		return true
	default:
		return false
	}
}

func isPeerNotFound(err error) bool {
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound
}

func (s *Server) stopSubagentTree(ctx context.Context, p protocol.SubagentStopParams) (protocol.SubagentStopResult, error) {
	result := protocol.SubagentStopResult{Stopped: []string{}}
	if p.All == (p.Ref != "" || len(p.Refs) > 0) {
		return result, fmt.Errorf("%w: provide refs or all=true", store.ErrInvalidInput)
	}
	// Resolve locally first so an offline peer does not block a local stop.
	var targets []protocol.Thread
	var err error
	expand := p.All
	if !expand {
		targets, err = s.engine.ResolveSubagentStopTargets(ctx, p)
		if errors.Is(err, store.ErrNotFound) {
			expand = true
		} else if err != nil {
			return result, err
		}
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
			refs := append([]string(nil), p.Refs...)
			if p.Ref != "" {
				refs = append(refs, p.Ref)
			}
			path := ""
			if parent.Subagent != nil {
				path = parent.Subagent.Path
			}
			targets = nil
			seen := make(map[string]bool)
			for _, ref := range refs {
				t, ok := findSubagent(tree.Subagents, path, ref)
				if !ok {
					return result, store.ErrNotFound
				}
				if !seen[t.ID] {
					targets = append(targets, t)
					seen[t.ID] = true
				}
			}
		}
	}
	for _, t := range targets {
		if t.Subagent.Status != protocol.SubagentStatusWorking {
			continue
		}
		stopped, err := s.stopSubagent(ctx, t, p)
		if stopped {
			result.Stopped = append(result.Stopped, t.ID)
		}
		if err != nil {
			// Wrapped, a peer's error would reach the caller without this text.
			failed := *mapRPCError(err)
			failed.Message = fmt.Sprintf("thread %s: %s", t.ID, failed.Message)
			if len(result.Stopped) > 0 {
				failed.Message += fmt.Sprintf(" (already stopped: %s)", strings.Join(result.Stopped, ", "))
			}
			return result, &failed
		}
	}
	result.Count = len(result.Stopped)
	return result, nil
}

// stopSubagent reports whether it stopped t. It can have despite an error: then its
// machine did, and noting that here failed. Without one it may not have: the run can
// have ended there before the hub heard of it.
func (s *Server) stopSubagent(ctx context.Context, t protocol.Thread, p protocol.SubagentStopParams) (bool, error) {
	if !s.isRemoteHost(t.HostID) {
		err := s.engine.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: t.ID, Teardown: p.Teardown})
		return err == nil, err
	}
	// A direct peer edge needs an immediate snapshot to release any
	// locally deferred ancestors. Deeper edges belong to the peer.
	var answer json.RawMessage
	_, err := s.store.PeerProject(ctx, t.ID)
	if err == nil {
		var r peerSubagentResponse
		r, err = s.routePeerSubagent(ctx, t, peerSubagentRequest{Stop: &p})
		answer = r.Result
	} else if errors.Is(err, store.ErrNotFound) {
		stop := protocol.SubagentStopParams{ParentThreadID: t.ParentThreadID, Ref: t.ID, Teardown: p.Teardown}
		answer, err = s.hosts.ProxyRPC(ctx, t.HostID, protocol.MethodSubagentStop, stop)
	}
	var there protocol.SubagentStopResult
	return json.Unmarshal(answer, &there) == nil && slices.Contains(there.Stopped, t.ID), err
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
