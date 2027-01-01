package server

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (s *Server) handleSubagentRPC(ctx context.Context, req protocol.Request) (any, error) {
	addr, err := decodeParams[struct {
		ParentThreadID string `json:"parentThreadId"`
		Ref            string `json:"ref"`
		ThreadID       string `json:"threadId"`
	}](req.Params)
	if err != nil {
		return nil, err
	}
	if req.Method == protocol.MethodSubagentOpenPR && rpcScopeFromContext(ctx) != protocol.ScopeFull {
		return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "publishing requires full access", false)
	}
	if addr.ParentThreadID == "" {
		return nil, fmt.Errorf("%w: parentThreadId is required", store.ErrInvalidInput)
	}
	if host := s.resolveThreadHost(ctx, addr.ParentThreadID); host != "" {
		watch := req.Method == protocol.MethodSubagentStart || req.Method == protocol.MethodSubagentMessage
		return s.proxyRemoteThreadRPC(ctx, addr.ParentThreadID, host, req.Method, req.Params, watch)
	}
	parent, err := s.engine.SubagentParent(ctx, addr.ParentThreadID)
	if err != nil {
		return nil, err
	}
	ref := firstString(addr.Ref, addr.ThreadID)
	var target protocol.Thread
	if ref != "" && req.Method != protocol.MethodSubagentStop {
		target, err = s.engine.ResolveSubagent(ctx, parent.ID, ref)
		if err != nil {
			if result, handled, routeErr := s.routeNestedSubagent(ctx, parent, req, ref); handled {
				return result, routeErr
			}
			return nil, err
		}
	}
	remote := s.isRemoteHost(target.HostID)
	switch req.Method {
	case protocol.MethodSubagentDraft:
		p, err := decodeParams[protocol.SubagentDraftParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.Ref = ref
		if p.PermissionMode != "" {
			if target.ID != "" && target.ParentThreadID != parent.ID {
				direct, err := s.engine.SubagentParent(ctx, target.ParentThreadID)
				if err != nil {
					return nil, err
				}
				if _, err := enforceServerPermissionCeiling(s.effectivePermissionMode(ctx, direct), p.PermissionMode); err != nil {
					return nil, err
				}
			}
			p.PermissionMode, err = enforceServerPermissionCeiling(s.effectivePermissionMode(ctx, parent), p.PermissionMode)
			if err != nil {
				return nil, err
			}
		}
		if s.isRemoteHost(p.HostID) {
			if _, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: p.HostID}); err != nil {
				return nil, err
			}
		} else if p.HostID != "" {
			p.HostID = parent.HostID
		}
		return s.engine.DraftSubagent(ctx, p)
	case protocol.MethodSubagentStart:
		p, err := decodeParams[protocol.SubagentStartParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.Ref = ref
		return s.startSubagent(ctx, p)
	case protocol.MethodSubagentMessage:
		p, err := decodeParams[protocol.SubagentMessageParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.Ref = ref
		if remote {
			if target.Subagent.Status == protocol.SubagentStatusDraft {
				return nil, fmt.Errorf("%w: start the draft first", store.ErrInvalidInput)
			}
			r, err := s.routePeerSubagent(ctx, target, peerSubagentRequest{Message: &p})
			return r.turnResult(err)
		}
		return s.engine.MessageSubagent(ctx, p)
	case protocol.MethodSubagentRead:
		p, err := decodeParams[protocol.SubagentReadParams](req.Params)
		if err != nil {
			return nil, err
		}
		if p.Limit == 0 {
			p.Limit = 6
		}
		if p.Limit < 1 || p.Limit > 20 {
			return nil, fmt.Errorf("%w: limit must be 1–20", store.ErrInvalidInput)
		}
		if target.ID == "" {
			return nil, store.ErrInvalidInput
		}
		params := protocol.MessageListParams{ThreadID: target.ID, Limit: p.Limit, ItemsByPage: true}
		var msgs protocol.MessageListResult
		if remote && target.Subagent.Status != protocol.SubagentStatusDraft {
			r, err := s.routePeerSubagent(ctx, target, peerSubagentRequest{})
			if err != nil {
				return nil, err
			}
			target = r.Thread
			if err := s.proxyTypedRPC(ctx, target.HostID, protocol.MethodMessageList, params, &msgs); err != nil {
				return nil, err
			}
		} else {
			msgs, err = s.store.ListMessages(ctx, params)
		}
		return protocol.SubagentReadResult{Thread: target, Messages: msgs.Messages}, err
	case protocol.MethodSubagentList:
		p, err := decodeParams[protocol.SubagentListParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.listSubagentTree(ctx, p)
	case protocol.MethodSubagentStop:
		p, err := decodeParams[protocol.SubagentStopParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.Ref = ref
		return s.stopSubagentTree(ctx, p)
	case protocol.MethodSubagentDiff:
		p, err := decodeParams[protocol.SubagentDiffParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.Ref = ref
		if remote {
			r, err := s.routePeerSubagent(ctx, target, peerSubagentRequest{Diff: &p})
			return r.Result, err
		}
		return s.engine.SubagentDiff(ctx, p)
	case protocol.MethodSubagentOpenPR:
		p, err := decodeParams[protocol.SubagentOpenPRParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.Ref = ref
		if remote {
			r, err := s.routePeerSubagent(ctx, target, peerSubagentRequest{Publish: &p})
			return r.Result, err
		}
		return s.engine.OpenSubagentPR(ctx, p, s.createPRWithArtifacts, s.subagentPRDetail)
	}
	return nil, store.ErrInvalidInput
}

func (s *Server) subagentPRDetail(ctx context.Context, repoPath string, number int, repo string) (protocol.PullRequest, error) {
	if s.pulls == nil {
		return protocol.PullRequest{}, fmt.Errorf("%w: pull request client unavailable", store.ErrInvalidInput)
	}
	return s.pulls.DetailForRepo(ctx, repoPath, number, repo)
}

// Route legacy thread.create callers and reply actions through the same
// lifecycle. A title alone leaves a draft, as with subagent_create.
func (s *Server) createManagedSubagent(ctx context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	if s.isRemoteHost(p.HostID) && len(p.AttachmentIDs) > 0 {
		return protocol.Thread{}, fmt.Errorf("%w: initial attachments are not supported for remote subagents", store.ErrInvalidInput)
	}
	draft := protocol.SubagentDraftParams{ParentThreadID: p.ParentThreadID, Title: firstString(p.Title, "Subagent"), Prompt: p.InitialPrompt,
		HostID: p.HostID, ProjectID: p.ProjectID, ProviderID: p.ProviderID, ModelID: p.ModelID, Effort: p.Effort, PermissionMode: p.PermissionMode}
	result, err := s.engine.DraftSubagent(ctx, draft)
	if err != nil || strings.TrimSpace(p.InitialPrompt) == "" {
		return result.Thread, err
	}
	start := protocol.SubagentStartParams{
		ParentThreadID:     p.ParentThreadID,
		Ref:                result.Thread.ID,
		Placement:          protocol.SubagentPlacementShared,
		InitialAttachments: p.AttachmentIDs,
	}
	if p.WorktreeMode == "worktree" && p.WorktreePath == "" {
		start.Placement = protocol.SubagentPlacementFresh
		start.BaseBranch = p.BaseBranch
	} else if strings.TrimSpace(p.WorktreePath) != "" {
		start.SharedWorktreePath = p.WorktreePath
	}
	started, err := s.startSubagent(ctx, start)
	return started.Thread, err
}

// holdForDeletion keeps rollbacks out of a thread and of all subagents that go
// with it, so that none of them changes between the check and the deletion. It
// returns the subagents.
func (s *Server) holdForDeletion(ctx context.Context, id string) (_ context.Context, below []protocol.Thread, release func(), err error) {
	var releases []func()
	release = func() {
		for _, r := range releases {
			r()
		}
	}
	queue := []string{id}
	for i := 0; i < len(queue); i++ {
		// It first, so that no rollback starts in it once its subagents are known.
		var r func()
		if ctx, r, err = s.engine.HoldForDeletion(ctx, queue[i]); err != nil {
			release()
			return ctx, nil, func() {}, err
		}
		releases = append(releases, r)
		children, err := s.store.ListThreadChildren(ctx, queue[i])
		if err != nil {
			release()
			return ctx, nil, func() {}, err
		}
		for _, t := range children {
			if t.Subagent == nil || slices.Contains(queue, t.ID) {
				continue
			}
			queue, below = append(queue, t.ID), append(below, t)
		}
	}
	return ctx, below, release, nil
}

// checkDeletion asks for all that would be lost with a thread that holdForDeletion
// holds. If subagents go with it, all of them stop, and it asks again: until then they
// can write something that nobody agreed to lose.
func (s *Server) checkDeletion(ctx context.Context, p protocol.ThreadDeleteParams, below []protocol.Thread) error {
	var goes protocol.ThreadDeletePreviewResult
	check := func() (err error) {
		if goes, err = s.deletionPreview(ctx, []string{p.ID}); err != nil {
			return err
		}
		return errUnlessAgreedToAll(p, goes)
	}
	if err := check(); err != nil || len(below) == 0 {
		return err
	}
	// destroySandbox refuses this too, but by then other subagents may be gone.
	if err := s.errUnlessDeletable(ctx, goes.Sandboxes); err != nil {
		return err
	}
	here := []string{p.ID}
	for _, t := range below {
		if !s.isRemoteHost(t.HostID) {
			here = append(here, t.ID)
		}
	}
	s.engine.StopForDeletion(ctx, here...)
	for _, t := range below {
		// A sandbox that goes as a whole may be asleep or broken, and its deletion stops all.
		whole := slices.ContainsFunc(goes.Sandboxes, func(b protocol.SandboxDeletePreview) bool { return b.HostID == t.HostID })
		if _, gone := s.deletedMachine(t.HostID); gone || whole || !s.isRemoteHost(t.HostID) || t.Subagent.Status == protocol.SubagentStatusDraft {
			continue
		}
		raw, _ := json.Marshal(protocol.ThreadStopParams{ThreadID: t.ID, Teardown: true})
		if _, err := s.handleThreadRPC(ctx, protocol.Request{Method: protocol.MethodThreadStop, Params: raw}); err != nil && !isPeerNotFound(err) {
			return err
		}
	}
	if err := check(); err != nil {
		return err
	}
	return s.errUnlessDeletable(ctx, goes.Sandboxes)
}

// Walk only managed subagent edges. Running the normal handlers preserves
// provider teardown, artifact cleanup and UI invalidation for each child.
// A nil del archives the children instead of deleting them.
func (s *Server) cleanupSubagents(ctx context.Context, parent protocol.Thread, del *protocol.ThreadDeleteParams) error {
	remove := del != nil
	children, err := s.store.ListThreadChildren(ctx, parent.ID)
	if err != nil {
		return err
	}
	for _, t := range children {
		if t.Subagent == nil || t.ParentThreadID != parent.ID || (!remove && t.Archived) {
			continue
		}
		method := protocol.MethodThreadArchive
		raw, _ := json.Marshal(protocol.ThreadToggleParams{ID: t.ID, Value: true})
		if remove {
			method = protocol.MethodThreadDelete
			child := *del
			child.ID = t.ID
			raw, _ = json.Marshal(child)
		}
		if _, err := s.handleThreadRPC(ctx, protocol.Request{Method: method, Params: raw}); err != nil {
			return err
		}
	}
	if parent.Subagent != nil {
		if !remove {
			if err := s.engine.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: parent.ID, Teardown: true}); err != nil {
				return err
			}
		}
		var agreed []string
		if remove {
			agreed = del.Agreed
		}
		return s.engine.CleanupSubagentWorktree(ctx, parent, remove, agreed)
	}
	return nil
}
