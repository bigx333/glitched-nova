package server

import (
	"context"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Check before an agent request can open a permission card, or a handler
// can take a thread lock, wake a session or write to a terminal.
func (s *Server) admitChatChange(ctx context.Context, req protocol.Request) (func(), error) {
	switch req.Method {
	case protocol.MethodThreadList, protocol.MethodThreadGet, protocol.MethodThreadChildren,
		protocol.MethodThreadDelete, protocol.MethodThreadDeletePreview, protocol.MethodThreadRollbackPreview, protocol.MethodThreadRollbackState,
		protocol.MethodMessageList, protocol.MethodMessageQueueList, protocol.MethodRequestGet, protocol.MethodRequestList,
		protocol.MethodTerminalList, protocol.MethodReplyActionList, protocol.MethodSubagentRead, protocol.MethodSubagentList, protocol.MethodSubagentDiff:
		return nil, nil
	}
	ns, _, _ := strings.Cut(req.Method, ".")
	switch ns {
	case "thread", "message", "request", "terminal", "subagent", "captain", "reply_action", "tag", "folder":
	default:
		return nil, nil
	}
	var p struct{ ID, ThreadID, ParentThreadID, TargetThreadID, CaptainID, TerminalID, Ref, ActionID string }
	if err := protocol.UnmarshalParams(req.Params, &p); err != nil {
		return nil, nil // The handler diagnoses malformed input.
	}
	if ns == "terminal" && p.TerminalID != "" {
		if term, ok := s.pty.Get(p.TerminalID); ok {
			p.ThreadID = term.ThreadID
		}
	}
	if req.Method == protocol.MethodReplyActionPress && p.ActionID != "" {
		if action, err := s.store.GetReplyAction(ctx, p.ActionID); err == nil {
			p.ThreadID = action.ThreadID
		}
	}
	if ns == "request" && p.ID != "" {
		if card, err := s.store.GetRuntimeRequest(ctx, p.ID); err == nil {
			p.ThreadID = card.ThreadID
		}
	}
	var admitted []func()
	leave := func() {
		for _, done := range admitted {
			done()
		}
	}
	for _, id := range []string{p.ThreadID, p.ParentThreadID, p.TargetThreadID, p.CaptainID, p.ID, p.Ref} {
		if id == "" && len(admitted) > 0 {
			continue
		}
		done, err := s.engine.AdmitChat(ctx, strings.TrimSpace(id))
		if err != nil {
			leave()
			return nil, err
		}
		admitted = append(admitted, done)
	}
	return leave, nil
}

// An edge to another host is reserved by that host, not the local shadow.
func (s *Server) localDeletionIDs(ctx context.Context, roots []string) ([]string, error) {
	ids := slices.Clone(roots)
	for i := 0; i < len(ids); i++ {
		children, err := s.store.ListThreadChildren(ctx, ids[i])
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if child.Subagent != nil && (!s.isRemoteHost(child.HostID) || child.Subagent.Status == protocol.SubagentStatusDraft) && !slices.Contains(ids, child.ID) {
				ids = append(ids, child.ID)
			}
		}
	}
	return ids, nil
}

func (s *Server) reserveDeletion(ctx context.Context, ids []string, whole bool) (*orchestrator.DeletionReservation, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	local, err := s.localDeletionIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	r, err := s.engine.ReserveDeletion(ctx, local, whole)
	if err != nil {
		return nil, nil, err
	}
	// A child could have arrived while admitted calls finished.
	if !whole {
		now, err := s.localDeletionIDs(ctx, ids)
		if err != nil || !slices.Equal(now, local) {
			r.Release()
			return nil, nil, store.ErrConflict
		}
	}
	return r, local, nil
}
