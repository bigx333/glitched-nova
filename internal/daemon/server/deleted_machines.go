package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A sandbox can go at any time: deleted here, with its last thread, or by its
// provider. The hub's copy of its chats stays, for reading only, until the
// user deletes the thread or removes what is kept from the machine.

func (s *Server) loadDeletedMachines(ctx context.Context) error {
	list, err := s.store.ListDeletedMachines(ctx)
	if err != nil {
		return err
	}
	s.deletedMu.Lock()
	for _, m := range list {
		s.deletedMachines[m.HostID] = m
	}
	s.deletedMu.Unlock()
	// Hubs from before this record only marked the host itself.
	all, err := s.store.ListHosts(ctx, true)
	if err != nil {
		return err
	}
	for _, h := range all {
		if h.Sandbox != nil && h.Sandbox.SandboxState == sandbox.StateDeleted {
			if err := s.keepDeletedMachine(ctx, h, false, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// storeSeenThreads stores the threads of h that the hub has no copy of yet.
func (s *Server) storeSeenThreads(ctx context.Context, h protocol.Host) {
	for _, th := range s.uncopiedThreads(ctx, h) {
		_ = s.store.UpsertRemoteThreadReplicaMeta(ctx, h.ID, th)
	}
}

// uncopiedThreads lists the threads of h that the hub knows of but has no copy of
// yet: one that was only just made, say.
func (s *Server) uncopiedThreads(ctx context.Context, h protocol.Host) []protocol.Thread {
	stored, err := s.store.ListRemoteThreadReplicas(ctx, h.ID)
	if err != nil {
		return nil
	}
	seen := s.remoteThreadsOf(h.ID)
	if len(stored) == 0 && len(seen) == 0 {
		// It slept since before the hub kept copies: all there is are titles.
		seen = h.Sandbox.CachedThreads
	}
	return slices.DeleteFunc(slices.Clone(seen), func(th protocol.Thread) bool {
		return th.ID == "" || slices.ContainsFunc(stored, func(have protocol.Thread) bool { return have.ID == th.ID })
	})
}

// knowsOtherThreads reports whether the hub has seen another thread on a host.
func (s *Server) knowsOtherThreads(ctx context.Context, hostID, threadID string) bool {
	stored, err := s.store.ListRemoteThreadReplicas(ctx, hostID)
	return err != nil || slices.ContainsFunc(append(stored, s.remoteThreadsOf(hostID)...), func(th protocol.Thread) bool { return th.ID != threadID })
}

// remoteThreadsOf lists the threads of a host that this run of the hub has seen.
func (s *Server) remoteThreadsOf(hostID string) []protocol.Thread {
	s.remoteIndexMu.RLock()
	defer s.remoteIndexMu.RUnlock()
	var out []protocol.Thread
	for _, th := range s.remoteThreadMeta {
		if th.HostID == hostID {
			out = append(out, th)
		}
	}
	return out
}

func (s *Server) deletedMachine(hostID string) (protocol.DeletedMachine, bool) {
	s.deletedMu.RLock()
	defer s.deletedMu.RUnlock()
	m, ok := s.deletedMachines[strings.TrimSpace(hostID)]
	return m, ok
}

// errIfMachineDeleted is what every call to a deleted machine gets.
func (s *Server) errIfMachineDeleted(hostID string) error {
	if m, gone := s.deletedMachine(hostID); gone {
		return protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf("The machine %q was deleted or removed from Nova. Its chats are kept for reading only.", m.Name), false)
	}
	return nil
}

// keepDeletedMachine records that the sandbox of h is gone and keeps its chats.
// For news, see KeepDeletedMachine of the store. confirmed is what its provider said.
func (s *Server) keepDeletedMachine(ctx context.Context, h protocol.Host, news, confirmed bool) error {
	if _, known := s.deletedMachine(h.ID); known && !news || h.ID == "" || h.Sandbox == nil {
		return nil
	}
	seen := s.uncopiedThreads(ctx, h)
	m := protocol.DeletedMachine{
		HostID:     h.ID,
		Name:       firstString(h.Name, h.Sandbox.SandboxID, h.ID),
		ProviderID: h.Sandbox.ProviderID,
		SandboxID:  h.Sandbox.SandboxID,
		DeletedAt:  time.Now().UTC(),
		Confirmed:  confirmed,
	}
	s.deletedMu.Lock() // The record and the map change together.
	added, err := s.store.KeepDeletedMachine(ctx, m, seen, news)
	if added {
		s.deletedMachines[h.ID] = m
	}
	s.deletedMu.Unlock()
	if err != nil {
		return fmt.Errorf("record the deleted sandbox %q: %w", m.Name, err)
	}
	if !added {
		return nil // Whoever recorded it does the rest.
	}
	if err := s.failWaiting(ctx, h.ID, "", "The machine was deleted or removed from Nova. This message was not sent."); err != nil {
		slog.Error("messages waiting for a deleted sandbox", "host", h.ID, "err", err)
	}
	s.releaseSubagentsOf(ctx, h.ID)
	s.forgetCaptainsOn(ctx, h.ID)
	scope := protocol.HintScopes{HostID: h.ID}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, "", scope)
	// What it was waiting for the user to approve is moot.
	s.engine.EmitHint(ctx, protocol.TableRuntimeRequests, protocol.HintUpdate, "", scope)
	return nil
}

// noteSandboxGone records what the provider said: the sandbox does not exist.
// It reports false if it could not, or the machine was removed meanwhile.
func (s *Server) noteSandboxGone(ctx context.Context, h protocol.Host) bool {
	if h.Sandbox == nil {
		return false
	}
	if err := s.keepDeletedMachine(ctx, h, true, true); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			slog.Error("keep the chats of a deleted sandbox", "err", err)
		}
		return false
	}
	scope := protocol.HintScopes{HostID: h.ID}
	s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, h.Sandbox.SandboxID, scope)
	s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, h.ID, scope)
	return true
}

// checkSandboxGone asks the provider whether the sandbox of h still exists.
// Only a definite answer counts; an outage says nothing.
func (s *Server) checkSandboxGone(ctx context.Context, h protocol.Host) bool {
	_, err := s.checkSandboxState(ctx, h)
	return isSandboxNotFound(err)
}

// A provider that can't be reached is evidence of neither sleep nor deletion.
func (s *Server) checkSandboxState(ctx context.Context, h protocol.Host) (string, error) {
	if _, gone := s.deletedMachine(h.ID); gone {
		return "", sandbox.ErrSandboxNotFound
	}
	if s.sandboxes == nil || h.Sandbox == nil || h.Sandbox.SandboxID == "" {
		return "", nil
	}
	state, err := s.sandboxProviderState(ctx, h)
	if isSandboxNotFound(err) {
		s.noteSandboxGone(ctx, h)
	}
	return state, err
}

func (s *Server) sandboxProviderState(ctx context.Context, h protocol.Host) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	inst, err := s.sandboxes.Get(ctx, h.Sandbox.ProviderID, h.Sandbox.SandboxID)
	if err != nil || inst.ID != h.Sandbox.SandboxID {
		return "", err
	}
	return inst.State, nil
}

// releaseSubagentsOf stops waiting for subagents that ran on a deleted machine.
func (s *Server) releaseSubagentsOf(ctx context.Context, hostID string) {
	ids, err := s.store.PeerSubagentsByHost(ctx, hostID)
	if err != nil {
		return
	}
	for _, id := range ids {
		t, err := s.store.GetThread(ctx, id)
		if err != nil || t.Subagent == nil {
			continue
		}
		state, err := s.store.GetSubagentState(ctx, id)
		if err != nil {
			continue
		}
		run := t.ActiveRunID
		if t.Subagent.Status == protocol.SubagentStatusWorking || t.Subagent.Status == protocol.SubagentStatusWaiting {
			t.Subagent.Status = protocol.SubagentStatusFailed
		}
		t.Status, t.ActiveRunID = protocol.ThreadStatusIdle, ""
		state.ReportAt, state.DeferredReportAt = nil, nil
		if deactivated, err := s.store.SyncPeerSubagent(ctx, t, state, ""); err == nil {
			s.engine.PeerSubagentChanged(ctx, t, run, deactivated)
		}
	}
}

// keptThread takes out of a kept thread what only a live machine can continue.
func keptThread(th protocol.Thread) protocol.Thread {
	switch th.Status {
	case protocol.ThreadStatusWorking, protocol.ThreadStatusWaiting, protocol.ThreadStatusBackground:
		th.Status = protocol.ThreadStatusIdle
	}
	th.ActiveRunID, th.LivePermissionMode = "", ""
	th.NeedsAttention, th.AttentionReason = false, ""
	if th.Subagent != nil && (th.Subagent.Status == protocol.SubagentStatusWorking || th.Subagent.Status == protocol.SubagentStatusWaiting) {
		sub := *th.Subagent
		sub.Status = protocol.SubagentStatusFailed
		th.Subagent = &sub
	}
	return th
}

// keptThreads lists the threads of every deleted machine.
func (s *Server) keptThreads(ctx context.Context) []protocol.Thread {
	s.deletedMu.RLock()
	hostIDs := make([]string, 0, len(s.deletedMachines))
	for id := range s.deletedMachines {
		hostIDs = append(hostIDs, id)
	}
	s.deletedMu.RUnlock()
	var out []protocol.Thread
	for _, id := range hostIDs {
		list, err := s.store.ListRemoteThreadReplicas(ctx, id)
		if err != nil {
			slog.Warn("list kept threads", "host", id, "err", err)
			continue
		}
		for _, th := range list {
			out = append(out, keptThread(th))
		}
	}
	return out
}

// deletedThreadHost returns the deleted machine that threadID ran on, or "".
func (s *Server) deletedThreadHost(ctx context.Context, threadID string) string {
	s.deletedMu.RLock()
	none := len(s.deletedMachines) == 0
	s.deletedMu.RUnlock()
	if none || threadID == "" {
		return ""
	}
	hostID := ""
	if t, err := s.store.GetThread(ctx, threadID); err == nil {
		if t.Subagent == nil || t.Subagent.Status == protocol.SubagentStatusDraft {
			return ""
		}
		hostID = t.HostID
	} else if hostID, _, err = s.store.LookupRemoteThreadHistoryCacheHost(ctx, threadID); err != nil {
		return ""
	}
	if _, gone := s.deletedMachine(hostID); !gone {
		return ""
	}
	return hostID
}

// handleKeptThreadRPC answers a thread.* or message.* call about a thread of a
// deleted machine from the hub's copy. It reports false for any other thread.
func (s *Server) handleKeptThreadRPC(ctx context.Context, req protocol.Request) (any, bool, error) {
	var ref struct {
		ID       string `json:"id"`
		ThreadID string `json:"threadId"`
	}
	if json.Unmarshal(req.Params, &ref) != nil {
		return nil, false, nil // The handler reports it.
	}
	id := strings.TrimSpace(firstString(ref.ThreadID, ref.ID))
	hostID := s.deletedThreadHost(ctx, id)
	if hostID == "" {
		return nil, false, nil
	}
	out, err := s.keptThreadRPC(ctx, req, id, hostID)
	return out, true, err
}

func (s *Server) keptThreadRPC(ctx context.Context, req protocol.Request, id, hostID string) (any, error) {
	switch req.Method {
	case protocol.MethodThreadGet:
		return s.getKeptThread(ctx, id, hostID)

	case protocol.MethodThreadChildren:
		children, err := s.store.ListRemoteThreadChildrenReplica(ctx, id)
		if err != nil {
			return nil, err
		}
		for i := range children {
			children[i] = keptThread(children[i])
		}
		return protocol.ThreadChildrenResult{Children: children}, nil

	case protocol.MethodThreadArchive, protocol.MethodThreadPin, protocol.MethodThreadSettle:
		p, err := decodeParams[protocol.ThreadToggleParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.changeKeptThread(ctx, id, hostID, func(th *protocol.Thread) {
			switch req.Method {
			case protocol.MethodThreadPin:
				th.Pinned = p.Value
			case protocol.MethodThreadSettle:
				th.Settled = p.Value
			default:
				th.Archived, th.ArchivedAt = p.Value, nil
				if p.Value {
					now := time.Now().UTC()
					th.ArchivedAt = &now
				}
			}
		})

	case protocol.MethodThreadMarkRead:
		p, err := decodeParams[protocol.ThreadMarkReadParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.markThreadRead(ctx, p)

	case protocol.MethodThreadDelete:
		return s.deleteKeptThread(ctx, id, hostID)

	case protocol.MethodThreadPromptSuggestion:
		return protocol.ThreadPromptSuggestionResult{}, nil

	case protocol.MethodMessageList:
		p, err := decodeParams[protocol.MessageListParams](req.Params)
		if err != nil {
			return nil, err
		}
		p.SinceSeq, p.AllTurnItems = s.sinceForWaiting(ctx, p), !p.ItemsByPage
		return s.keptMessages(ctx, p)

	case protocol.MethodMessageQueueList:
		res, err := s.keptMessages(ctx, protocol.MessageListParams{ThreadID: id, Limit: 1})
		return protocol.MessageQueueListResult{Items: res.Queue}, err

	case protocol.MethodMessageSend, protocol.MethodMessageSteer, protocol.MethodMessageEdit, protocol.MethodMessageRetry:
		m, _ := s.deletedMachine(hostID)
		return nil, protocol.NewRPCError(protocol.ErrCodeNotFound,
			fmt.Sprintf("The machine %q was deleted or removed from Nova. This message was not sent. The chat is kept for reading; start a new thread to continue.", m.Name), false)
	}
	return nil, s.errIfMachineDeleted(hostID)
}

func (s *Server) getKeptThread(ctx context.Context, id, hostID string) (protocol.Thread, error) {
	th, ok, err := s.store.GetRemoteThreadReplica(ctx, id)
	if err == nil && !ok {
		// A subagent of a thread here is known by its own row.
		th, err = s.store.GetThread(ctx, id)
	}
	if err != nil {
		return protocol.Thread{}, err
	}
	th.HostID = hostID
	return keptThread(th), nil
}

func (s *Server) keptMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	res, ok, err := s.store.GetRemoteThreadHistoryCache(ctx, p)
	if err != nil {
		return res, err
	}
	if !ok {
		return protocol.MessageListResult{Messages: []protocol.Message{}, Cached: true}, nil
	}
	for i := range res.Requests { // Nothing is left that could take an answer.
		if res.Requests[i].Status == protocol.RequestStatusPending {
			res.Requests[i].Status = protocol.RequestStatusCanceled
		}
	}
	for i := range res.Messages {
		if res.Messages[i].Status == "streaming" {
			res.Messages[i].Status = "aborted"
		}
	}
	return res, nil
}

func (s *Server) changeKeptThread(ctx context.Context, id, hostID string, change func(*protocol.Thread)) (protocol.Thread, error) {
	th, err := s.getKeptThread(ctx, id, hostID)
	if err != nil {
		return th, err
	}
	change(&th)
	if err := s.store.UpdateKeptThread(ctx, th); err != nil {
		return th, err
	}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, id, protocol.HintScopes{HostID: hostID, ThreadID: id})
	return th, nil
}

// deleteKeptThread deletes a thread of a deleted machine for good, with what
// goes with it on a live one: a Captain's crew, or a thread's subagents.
func (s *Server) deleteKeptThread(ctx context.Context, id, hostID string) (any, error) {
	m, _ := s.deletedMachine(hostID)
	err := s.whileKept(m, func() error {
		list, err := s.store.ListRemoteThreadReplicas(ctx, hostID)
		if err != nil {
			return err
		}
		for _, gone := range append(threadsDeletedWith(list, id), id) {
			if err := s.forgetThreadOf(ctx, hostID, gone); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.dropEmptyDeletedMachine(ctx, hostID)
	return protocol.OKResult{OK: true}, nil
}

// forgetThreadOf removes all that the hub has of a remote thread.
func (s *Server) forgetThreadOf(ctx context.Context, hostID, id string) error {
	s.store.CloseReplica(hostID, id)
	s.freshSandboxes.Delete(hostID)
	s.forgetRemoteThread(hostID, id)
	waiting, err := s.store.WaitingMessages(ctx, id)
	for _, m := range waiting {
		if m.HostID == hostID && err == nil {
			err = s.tellSender(ctx, m, "The thread was deleted.")
		}
	}
	if err != nil {
		return err
	}
	if err := s.store.DeleteWaitingMessagesOf(ctx, hostID, id); err != nil {
		return err
	}
	for _, m := range waiting {
		if m.HostID == hostID {
			s.forgetAnswer(m.Params.CommandID)
		}
	}
	if link, err := s.store.CrewLink(ctx, id); err == nil && link.HostID == hostID {
		_ = s.store.DeleteCrewLink(ctx, id)
	}
	if captain, err := s.store.RemoteCaptain(ctx, id); err == nil && captain.HostID == hostID {
		s.forgetCaptain(ctx, id)
	}
	if shadow, err := s.store.GetThread(ctx, id); err == nil && shadow.Subagent != nil && shadow.HostID == hostID {
		if err := s.store.DeleteThread(ctx, id); err != nil {
			return err
		}
		s.engine.ReleaseSubagentAncestors(ctx, shadow.ParentThreadID, shadow.ActiveRunID)
	}
	s.engine.EmitHintEvent(ctx, s.threadGone(ctx, protocol.HintEvent{
		Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: id, Scopes: protocol.HintScopes{HostID: hostID, ThreadID: id},
	}))
	return nil
}

// threadGone is what to tell the clients when a host deleted a thread. They know
// a thread by its ID alone, so while another machine has it, such as a fork of
// the sandbox, it only changed its place.
func (s *Server) threadGone(ctx context.Context, h protocol.HintEvent) protocol.HintEvent {
	if owner, known := s.threadHostBesides(ctx, h.EntityID, h.Scopes.HostID); known {
		h.Op, h.Scopes.HostID = protocol.HintUpdate, owner
	}
	return h
}

// threadsDeletedWith returns the threads that go when root is deleted: the
// whole crew of a Captain, and otherwise the managed subagents.
func threadsDeletedWith(threads []protocol.Thread, root string) []string {
	captain := false
	for _, th := range threads {
		captain = captain || th.CaptainID == root || (th.ID == root && th.Kind == protocol.ThreadKindCaptain)
	}
	if captain {
		return collectDescendantThreadIDs(threads, root)
	}
	managed := make([]protocol.Thread, 0, len(threads))
	for _, th := range threads {
		if th.Subagent != nil && th.CaptainID == "" {
			managed = append(managed, th)
		}
	}
	return collectDescendantThreadIDs(managed, root)
}

// dropEmptyDeletedMachine forgets a deleted machine that nothing is kept from.
// One that still has a host record is listed there, so it stays known.
func (s *Server) dropEmptyDeletedMachine(ctx context.Context, hostID string) {
	m, _ := s.deletedMachine(hostID)
	if err := s.whileKept(m, func() error { return s.dropMarker(ctx, m, s.store.ForgetEmptyMachine) }); err != nil {
		return
	}
	s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, hostID, protocol.HintScopes{HostID: hostID})
}

// forgetMarker forgets a deleted machine. The chats go first: if this is
// interrupted, the machine is still listed and can be forgotten again.
func (s *Server) forgetMarker(ctx context.Context, m protocol.DeletedMachine) error {
	if err := s.store.DeleteKeptChats(ctx, m); err != nil {
		return err
	}
	return s.dropMarker(ctx, m, s.store.ForgetDeletedMachine)
}

func (s *Server) dropMarker(ctx context.Context, m protocol.DeletedMachine, drop func(context.Context, protocol.DeletedMachine) error) error {
	s.deletedMu.Lock()
	defer s.deletedMu.Unlock()
	err := drop(ctx, m)
	if err == nil {
		delete(s.deletedMachines, m.HostID)
	}
	return err
}

// whileKept runs forget if m is still kept. Only one runs per host ID, and all
// that remove the record of a machine do, so m stays kept until it ends.
func (s *Server) whileKept(m protocol.DeletedMachine, forget func() error) error {
	defer s.forgetLocks.Lock(m.HostID)()
	if now, kept := s.deletedMachine(m.HostID); !kept || !now.DeletedAt.Equal(m.DeletedAt) {
		return nil // Someone else did it.
	}
	return forget()
}

// forgetDeletedMachine removes everything kept from a deleted machine, because
// the user asked for it.
func (s *Server) forgetDeletedMachine(ctx context.Context, hostID string) error {
	m, gone := s.deletedMachine(hostID)
	if !gone {
		return protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf("no deleted machine %q", hostID), false)
	}
	return s.whileKept(m, func() error { return s.forgetKept(ctx, m) })
}

func (s *Server) forgetKept(ctx context.Context, m protocol.DeletedMachine) error {
	list, err := s.store.ListRemoteThreadReplicas(ctx, m.HostID)
	if err != nil {
		return err
	}
	subs, err := s.store.PeerSubagentsByHost(ctx, m.HostID)
	if err != nil {
		return err
	}
	for _, th := range list {
		subs = append(subs, th.ID)
	}
	for _, id := range subs {
		if err := s.forgetThreadOf(ctx, m.HostID, id); err != nil {
			return err
		}
	}
	if err := s.forgetMarker(ctx, m); err != nil {
		return err
	}
	s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintDelete, m.SandboxID, protocol.HintScopes{HostID: m.HostID})
	op := protocol.HintUpdate
	if s.hosts.ForgetHost(ctx, m.HostID) {
		s.forgetRemoteHost(m.HostID)
		op = protocol.HintDelete
	}
	s.engine.EmitHint(ctx, protocol.TableHosts, op, m.HostID, protocol.HintScopes{HostID: m.HostID})
	return nil
}
