package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (s *Server) handleReplyActionCreate(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.ReplyActionCreateParams](req.Params)
	if err != nil {
		return nil, err
	}
	threadID := strings.TrimSpace(p.ThreadID)
	if threadID == "" {
		return nil, fmt.Errorf("%w: threadId is required", store.ErrInvalidInput)
	}
	src, err := s.store.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}

	runID, messageID := strings.TrimSpace(p.RunID), strings.TrimSpace(p.MessageID)
	if messageID == "" { // A named reply keeps its run, or has none.
		activeRun, activeMsg := s.engine.ActiveTurnContext(threadID)
		runID = firstString(runID, activeRun)
		messageID = activeMsg
	}
	if messageID == "" {
		msgs, lerr := s.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: threadID, Limit: 20})
		if lerr != nil {
			return nil, lerr
		}
		for i := len(msgs.Messages) - 1; i >= 0; i-- {
			if m := msgs.Messages[i]; m.Role == protocol.RoleAssistant && (m.Status != "aborted" || m.Text != "") { // Not the note of a restart.
				messageID = m.ID
				runID = firstString(runID, m.RunID)
				break
			}
		}
	}

	inputs := make([]protocol.ReplyActionInput, len(p.Actions))
	for i, in := range p.Actions {
		if in.Cwd, err = s.validateReplyActionCwd(ctx, src, in.Cwd); err != nil {
			return nil, err
		}
		inputs[i] = in
	}

	created, err := s.store.CreateReplyActions(ctx, threadID, messageID, runID, inputs)
	if err != nil {
		return nil, err
	}
	for _, a := range created {
		s.publishReplyAction(ctx, a, protocol.HintInsert)
	}
	return protocol.ReplyActionCreateResult{Actions: created}, nil
}

// validateReplyActionCwd checks an optional cwd is an existing directory and
// never points at protected daemon data. An agent may only point inside its
// own thread's workspace or its project.
func (s *Server) validateReplyActionCwd(ctx context.Context, src protocol.Thread, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	cwd := filepath.Clean(raw)
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: cwd %q is not an existing directory", store.ErrInvalidInput, raw)
	}
	target, err := canonicalWorkspacePath(cwd)
	if err != nil {
		return "", fmt.Errorf("%w: cwd %q: %v", store.ErrInvalidInput, raw, err)
	}
	// The path is trimmed on its way to a thread, and would name another folder.
	if strings.TrimSpace(target) != target {
		return "", fmt.Errorf("%w: cwd %q must not start or end with a space", store.ErrInvalidInput, raw)
	}
	if err := s.checkReplyActionDataDirBoundary(target, raw); err != nil {
		return "", err
	}
	if rpcScopeFromContext(ctx) != protocol.ScopeAgent {
		return target, nil
	}
	roots := []string{src.WorktreePath}
	if src.ProjectID != "" {
		if proj, perr := s.store.GetProject(ctx, src.ProjectID); perr == nil {
			roots = append(roots, proj.RootPath)
		}
	}
	for _, root := range roots {
		if canonRoot, rerr := canonicalWorkspacePath(root); rerr == nil && isPathWithin(target, canonRoot) {
			return target, nil
		}
	}
	return "", fmt.Errorf("%w: cwd %q is outside this thread's workspace", store.ErrInvalidInput, raw)
}

func (s *Server) canonicalDataDir() string {
	dataDirRaw := strings.TrimSpace(s.cfg.DataDir)
	if dataDirRaw == "" {
		return ""
	}
	if canon, err := canonicalWorkspacePath(dataDirRaw); err == nil {
		return canon
	}
	if abs, err := filepath.Abs(filepath.Clean(dataDirRaw)); err == nil {
		return abs
	}
	return ""
}

func (s *Server) checkReplyActionDataDirBoundary(target, raw string) error {
	dataDir := s.canonicalDataDir()
	if dataDir != "" && isPathWithinCaseFolded(target, dataDir) && !isAllowedDataDirWorkspace(dataDir, target) {
		return fmt.Errorf("%w: cwd %q inside daemon data directory is forbidden", store.ErrInvalidInput, raw)
	}
	return nil
}

func (s *Server) handleReplyActionList(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.ReplyActionListParams](req.Params)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.ThreadID) == "" {
		return nil, fmt.Errorf("%w: threadId is required", store.ErrInvalidInput)
	}
	if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
		var remote protocol.ReplyActionListResult
		if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodReplyActionList, p, &remote); err != nil {
			return nil, err
		}
		return remote, nil
	}
	actions, err := s.store.ListReplyActions(ctx, p.ThreadID, p.MessageID)
	if err != nil {
		return nil, err
	}
	return protocol.ReplyActionListResult{Actions: actions}, nil
}

func (s *Server) handleReplyActionPress(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.ReplyActionPressParams](req.Params)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.ActionID) == "" {
		return nil, fmt.Errorf("%w: actionId is required", store.ErrInvalidInput)
	}
	if p.ThreadID != "" {
		if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
			var remote protocol.ReplyActionPressResult
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodReplyActionPress, p, &remote); err != nil {
				return nil, err
			}
			if remote.Thread != nil {
				s.takeRemoteThread(remote.Thread, hostID)
			}
			return remote, nil
		}
	}

	unlock := s.replyActionLocks.Lock(p.ActionID)
	defer unlock()

	action, err := s.store.GetReplyAction(ctx, p.ActionID)
	if err != nil {
		return nil, err
	}
	if p.ThreadID != "" && action.ThreadID != p.ThreadID {
		return nil, fmt.Errorf("%w: action %s does not belong to thread %s", store.ErrInvalidInput, action.ID, p.ThreadID)
	}
	if action.State == protocol.ReplyActionStateStarted && action.StartedThreadID != "" {
		res := protocol.ReplyActionPressResult{Action: action, AlreadyStarted: true}
		if th, gerr := s.getAnyThread(ctx, action.StartedThreadID); gerr == nil {
			res.Thread = &th
		}
		return res, nil
	}

	src, err := s.store.GetThread(ctx, action.ThreadID)
	if err != nil {
		return nil, err
	}
	created, err := s.startReplyAction(ctx, req.CommandID, action, src)
	// Decouple persistence from the request context so a client disconnect
	// after creating the thread never leaves the action ready in storage.
	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelPersist()
	if err != nil {
		if failed, ferr := s.store.MarkReplyActionFailed(persistCtx, action.ID, err.Error()); ferr == nil {
			s.publishReplyAction(persistCtx, failed, protocol.HintUpdate)
		}
		return nil, err
	}

	updated, err := s.store.MarkReplyActionStarted(persistCtx, action.ID, created.ID, time.Now().UTC())
	if err != nil {
		slog.Warn("reply action: mark started", "action", action.ID, "thread", created.ID, "err", err)
		action.State = protocol.ReplyActionStateStarted
		action.StartedThreadID = created.ID
		return protocol.ReplyActionPressResult{Action: action, Thread: &created}, nil
	}
	s.publishReplyAction(persistCtx, updated, protocol.HintUpdate)
	return protocol.ReplyActionPressResult{Action: updated, Thread: &created}, nil
}

// startReplyAction creates and starts the action's thread through thread.create
// so worktree resolution, remote forwarding, and hints match any other thread.
// It never touches src's run.
func (s *Server) startReplyAction(ctx context.Context, commandID string, action protocol.ReplyAction, src protocol.Thread) (protocol.Thread, error) {
	providerID, modelID := s.resolveReplyActionModel(ctx, src, action.ModelID)
	params := protocol.ThreadCreateParams{
		HostID:         src.HostID,
		ProjectID:      src.ProjectID,
		Title:          action.Label,
		ProviderID:     providerID,
		ModelID:        modelID,
		Effort:         src.Effort,
		Speed:          src.Speed,
		PermissionMode: src.PermissionMode,
	}
	if action.Cwd != "" {
		target, err := canonicalWorkspacePath(action.Cwd)
		if err != nil {
			return protocol.Thread{}, fmt.Errorf("%w: cwd %q: %v", store.ErrInvalidInput, action.Cwd, err)
		}
		// Cwd was resolved when the button was made and checked. If it leads
		// elsewhere now, a link took its place.
		if target != action.Cwd {
			return protocol.Thread{}, fmt.Errorf("%w: %q is no longer the folder this button was made for", store.ErrInvalidInput, action.Cwd)
		}
		if err := s.checkReplyActionDataDirBoundary(target, action.Cwd); err != nil {
			return protocol.Thread{}, err
		}
		params.WorktreeMode = "existing_worktree"
		params.WorktreePath = target
	}

	switch action.Target {
	case protocol.ReplyActionTargetSubagent:
		params.Kind = protocol.ThreadKindSubagent
		params.ParentThreadID = src.ID
		// Only a Captain's own subagent reports under CaptainID; a crew
		// member's subagent must report back to the crew member via ParentThreadID.
		if src.Kind == protocol.ThreadKindCaptain {
			params.CaptainID = src.ID
		}
		if action.Cwd == "" && src.WorktreePath != "" && src.HostID == "" {
			params.WorktreeMode = src.WorktreeMode
			params.WorktreePath = src.WorktreePath
		}
		params.InitialPrompt = action.Prompt
	case protocol.ReplyActionTargetThread:
		params.Kind = protocol.ThreadKindThread
		ref := protocol.LinkedThreadRef{
			ThreadID:  src.ID,
			Title:     src.Title,
			Code:      src.Code,
			IsCaptain: src.Kind == protocol.ThreadKindCaptain,
		}
		body := action.Prompt
		if action.MessageID != "" {
			body = fmt.Sprintf("Started from [this reply](thread:%s#%s) in %s (message `%s`).\n\n%s",
				src.ID, action.MessageID, protocol.FormatThreadLinkMarkdown(ref), action.MessageID, action.Prompt)
		}
		params.InitialPrompt = protocol.ComposeMessageWithLinkedThreads(body, []protocol.LinkedThreadRef{ref})
	default:
		return protocol.Thread{}, fmt.Errorf("%w: invalid reply action target %q", store.ErrInvalidInput, action.Target)
	}

	raw, err := json.Marshal(params)
	if err != nil {
		return protocol.Thread{}, err
	}
	out, err := s.handleThreadRPC(ctx, protocol.Request{Method: protocol.MethodThreadCreate, Params: raw, CommandID: commandID})
	if err != nil {
		return protocol.Thread{}, err
	}
	th, ok := out.(protocol.Thread)
	if !ok {
		return protocol.Thread{}, fmt.Errorf("thread.create returned %T", out)
	}
	return th, nil
}

// resolveReplyActionModel applies an action's model override to the source
// thread's provider and model. It accepts "provider/model" when provider is
// registered, or a bare model that belongs to exactly one provider; any other
// override keeps the source provider.
func (s *Server) resolveReplyActionModel(ctx context.Context, src protocol.Thread, override string) (providerID, modelID string) {
	if override == "" {
		return src.ProviderID, src.ModelID
	}
	if s.registry == nil {
		return src.ProviderID, override
	}
	if prefix, rest, ok := strings.Cut(override, "/"); ok && rest != "" {
		if _, err := s.registry.Get(prefix); err == nil {
			return prefix, rest
		}
	}
	providers, err := s.registry.Providers(ctx)
	if err != nil {
		return src.ProviderID, override
	}
	var owners []string
	for _, info := range providers {
		for _, m := range info.Models {
			if m.ID == override {
				if info.ID == src.ProviderID {
					return src.ProviderID, override
				}
				owners = append(owners, info.ID)
				break
			}
		}
	}
	if len(owners) == 1 {
		return owners[0], override
	}
	return src.ProviderID, override
}

func (s *Server) getAnyThread(ctx context.Context, id string) (protocol.Thread, error) {
	th, err := s.store.GetThread(ctx, id)
	if err == nil || !errors.Is(err, store.ErrNotFound) {
		return th, err
	}
	hostID := s.resolveThreadHost(ctx, id)
	if hostID == "" {
		return th, err
	}
	var remote protocol.Thread
	if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: id}, &remote); err != nil {
		return protocol.Thread{}, err
	}
	remote.HostID = hostID
	return remote, nil
}

func (s *Server) publishReplyAction(ctx context.Context, a protocol.ReplyAction, op protocol.HintOp) {
	s.engine.EmitHint(ctx, protocol.TableReplyActions, op, a.ID, protocol.HintScopes{ThreadID: a.ThreadID, RunID: a.RunID})
	s.engine.Hub().PublishDelta(protocol.DeltaEvent{
		Kind:        protocol.DeltaReplyAction,
		ThreadID:    a.ThreadID,
		RunID:       a.RunID,
		Timestamp:   a.UpdatedAt,
		ReplyAction: &protocol.ReplyActionDelta{Action: a},
	})
}
