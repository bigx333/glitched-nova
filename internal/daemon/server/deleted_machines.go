package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// A sandbox can go at any time: deleted here, with its last thread, or by its
// provider. The hub's copy of its chats stays, for reading only, until the
// user deletes the thread or removes what is kept from the machine.
//
// A sandbox that is only removed from Nova is kept in the same way, but still
// exists: its chats go on once the hub is connected to it again.

func (s *Server) loadDeletedMachines(ctx context.Context) error {
	list, err := s.store.ListDeletedMachines(ctx)
	if err != nil {
		return err
	}
	s.deletedMu.Lock()
	for _, m := range list {
		s.deletedMachines[m.HostID] = m
		s.store.CloseReplicas(m.HostID, "")
	}
	s.deletedMu.Unlock()
	// Hubs from before this record only marked the host itself.
	all, err := s.store.ListHosts(ctx, true)
	if err != nil {
		return err
	}
	for _, h := range all {
		if h.Sandbox != nil && h.Sandbox.SandboxState == sandbox.StateDeleted {
			if err := s.keepDeletedMachine(ctx, h); err != nil {
				return err
			}
		}
	}
	return nil
}

// storeSeenThreads stores the threads of h that the hub knows of but has no
// copy of yet: one that was only just made, say.
func (s *Server) storeSeenThreads(ctx context.Context, h protocol.Host) {
	stored, err := s.store.ListRemoteThreadReplicas(ctx, h.ID)
	if err != nil {
		return
	}
	seen := s.remoteThreadsOf(h.ID)
	if len(stored) == 0 && len(seen) == 0 {
		// It slept since before the hub kept copies: all there is are titles.
		seen = h.Sandbox.CachedThreads
	}
	for _, th := range seen {
		if !slices.ContainsFunc(stored, func(have protocol.Thread) bool { return have.ID == th.ID }) {
			_ = s.store.UpsertRemoteThreadReplicaMeta(ctx, h.ID, th)
		}
	}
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

// deletedMachine returns the machine of hostID if only its chats are left here:
// because it is gone, or because it was removed.
func (s *Server) deletedMachine(hostID string) (protocol.DeletedMachine, bool) {
	s.deletedMu.RLock()
	defer s.deletedMu.RUnlock()
	m, ok := s.deletedMachines[strings.TrimSpace(hostID)]
	return m, ok
}

// machineGone reports whether the machine of hostID no longer exists.
func (s *Server) machineGone(hostID string) bool {
	m, known := s.deletedMachine(hostID)
	return known && !m.Removed
}

// errIfMachineDeleted is what every call to a deleted machine gets, and to a
// removed one that isn't in the list again.
func (s *Server) errIfMachineDeleted(hostID string) error {
	m, known := s.deletedMachine(hostID)
	if !known {
		return nil
	}
	if m.Removed {
		if _, err := s.store.GetHost(context.Background(), m.HostID); err == nil {
			return nil
		}
	}
	return keptForReading(m)
}

func keptForReading(m protocol.DeletedMachine) error {
	what := "was deleted. Its chats are kept for reading only."
	if m.Removed {
		what = "was removed from Nova. Its chats are kept for reading; add it again to continue them."
	}
	return protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf("The machine %q %s", m.Name, what), false)
}

// keepDeletedMachine records that the sandbox of h is gone and keeps its chats.
func (s *Server) keepDeletedMachine(ctx context.Context, h protocol.Host) error {
	return s.keepMachine(ctx, h, false)
}

func (s *Server) keepMachine(ctx context.Context, h protocol.Host, removed bool) error {
	if h.ID == "" || h.Sandbox == nil || s.machineGone(h.ID) {
		return nil
	}
	s.storeSeenThreads(ctx, h)
	if changed, err := s.markMachine(ctx, h, removed); err != nil || !changed {
		return err
	}
	if !removed {
		s.releaseSubagentsOf(ctx, h.ID)
	}
	scope := protocol.HintScopes{HostID: h.ID}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, "", scope)
	// What it was waiting for the user to approve is moot.
	s.engine.EmitHint(ctx, protocol.TableRuntimeRequests, protocol.HintUpdate, "", scope)
	return nil
}

// markMachine changes the record, what is in memory and whether chats are copied
// in one step, as unmarkMachine does.
func (s *Server) markMachine(ctx context.Context, h protocol.Host, removed bool) (changed bool, err error) {
	s.deletedMu.Lock()
	defer s.deletedMu.Unlock()
	old, known := s.deletedMachines[h.ID]
	if known && (removed || !old.Removed) {
		return false, nil
	}
	m := protocol.DeletedMachine{
		HostID:     h.ID,
		Name:       firstString(old.Name, h.Name, h.Sandbox.SandboxID, h.ID),
		ProviderID: h.Sandbox.ProviderID,
		SandboxID:  h.Sandbox.SandboxID,
		DeletedAt:  time.Now().UTC(),
		Removed:    removed,
	}
	if err := s.store.SaveDeletedMachine(ctx, m); err != nil {
		return false, fmt.Errorf("record that only the chats of the sandbox %q are left: %w", m.Name, err)
	}
	s.store.CloseReplicas(h.ID, "")
	s.deletedMachines[h.ID] = m
	return true, nil
}

// removeSandboxKeepingChats takes the sandbox of h out of Nova. The sandbox has
// the originals of its chats, so an incomplete copy doesn't stop it.
func (s *Server) removeSandboxKeepingChats(ctx context.Context, h protocol.Host) error {
	if p := s.copySandboxChats(ctx, h, nil); p.MayLoseMessages() || p.ShortenedThreads > 0 {
		slog.Warn("not all messages of a removed sandbox were copied", "sandbox", h.Sandbox.SandboxID, "copy", p.Copy, "shortened", p.ShortenedThreads, "err", p.CopyError)
	}
	if err := ctx.Err(); err != nil {
		return err // The caller has given up, so nothing is removed.
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.hosts.RemoveHostAfter(ctx, h.ID, func() error {
		if err := s.keepMachine(ctx, h, true); err != nil {
			return err
		}
		s.forgetRemoteHost(h.ID)
		return nil
	}); err != nil {
		return err
	}
	s.dropEmptyDeletedMachine(ctx, h.ID)
	return nil
}

// machineIsBack ends the reading-only state of a removed machine, because the
// hub is connecting to it again.
func (s *Server) machineIsBack(hostID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	back, err := s.unmarkMachine(hostID, true, func() error { return s.store.ReturnRemovedMachine(ctx, hostID) })
	if err != nil {
		return fmt.Errorf("record that the machine is back: %w", err)
	}
	if back {
		s.goCleanup(func() { s.renewCopies(s.backgroundContext(), hostID) })
	}
	return nil
}

// renewCopies copies what changed on a machine while it was removed, however
// much that is, and drops the copies of what was deleted there.
func (s *Server) renewCopies(ctx context.Context, hostID string) {
	ctx, cancel := context.WithTimeout(ctx, sandboxCopyTimeout)
	defer cancel()
	cli, err := s.hosts.NoWakePeerClient(ctx, hostID) // Waits until it is connected.
	scope := protocol.HintScopes{HostID: hostID}
	s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, hostID, scope)
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, "", scope)
	if err == nil {
		s.copyChatsFrom(ctx, cli, hostID, nil, &protocol.SandboxDeletePreview{}, func(copyErr error) { err = copyErr })
	}
	if err != nil {
		slog.Warn("copy the chats of a machine that is back", "host", hostID, "err", err)
	}
}

// unmarkMachine makes the hub treat hostID as any other machine, once record has
// dropped it from the store. One that was removed can come back, so its chats
// are copied again. With onlyRemoved it leaves a deleted machine as it is.
func (s *Server) unmarkMachine(hostID string, onlyRemoved bool, record func() error) (bool, error) {
	s.deletedMu.Lock()
	defer s.deletedMu.Unlock()
	m, known := s.deletedMachines[hostID]
	if !known || onlyRemoved && !m.Removed {
		return false, nil
	}
	if err := record(); err != nil {
		return false, err
	}
	if m.Removed {
		s.store.OpenReplicas(hostID)
	}
	delete(s.deletedMachines, hostID)
	return true, nil
}

// changeKept runs change with the machine that hostID still is, if only its
// chats are left. A removed one can't come back meanwhile. A deleted one can't
// anyway, and change may need its host lock.
func (s *Server) changeKept(ctx context.Context, hostID string, change func(protocol.DeletedMachine) error) error {
	var err error
	done := false
	if m, _ := s.deletedMachine(hostID); m.Removed {
		s.hosts.WithHostLock(ctx, hostID, func(func()) {
			if m, _ := s.deletedMachine(hostID); m.Removed {
				done, err = true, change(m)
			}
		})
	}
	if done {
		return err
	}
	m, kept := s.deletedMachine(hostID)
	if !kept {
		return protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf("no deleted or removed machine %q", hostID), false)
	}
	return change(m)
}

// noteSandboxGone records what the provider said: the sandbox does not exist.
func (s *Server) noteSandboxGone(ctx context.Context, h protocol.Host) {
	if h.Sandbox == nil {
		return
	}
	if sb, err := s.store.GetSandbox(ctx, h.Sandbox.SandboxID); err == nil {
		sb.State = sandbox.StateDeleted
		if saved, err := s.store.UpsertSandbox(ctx, sb); err == nil {
			s.syncSandboxHostRecordWithCache(ctx, saved, nil, false, 0, false, nil)
		}
	}
	if err := s.keepDeletedMachine(ctx, h); err != nil {
		slog.Error("keep the chats of a deleted sandbox", "err", err)
	}
	scope := protocol.HintScopes{HostID: h.ID}
	s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, h.Sandbox.SandboxID, scope)
	s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, h.ID, scope)
}

// checkSandboxGone asks the provider whether the sandbox of h still exists.
// Only a definite answer counts; an outage says nothing.
func (s *Server) checkSandboxGone(ctx context.Context, h protocol.Host) bool {
	if s.machineGone(h.ID) {
		return true
	}
	if s.sandboxes == nil || h.Sandbox == nil || h.Sandbox.SandboxID == "" {
		return false
	}
	getCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if _, err := s.sandboxes.Get(getCtx, h.Sandbox.ProviderID, h.Sandbox.SandboxID); !isSandboxNotFound(err) {
		return false
	}
	s.noteSandboxGone(ctx, h)
	return true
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
	case protocol.ThreadStatusWorking, protocol.ThreadStatusWaiting:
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

// keptThreads lists the threads of every deleted or removed machine.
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
		return s.changeKeptThread(ctx, id, hostID, func(th *protocol.Thread) {
			th.UnreadCount = 0
			if p.Unread {
				th.UnreadCount = 1
			}
		})

	case protocol.MethodThreadDelete:
		return protocol.OKResult{OK: true}, s.changeKept(ctx, hostID, func(m protocol.DeletedMachine) error { return s.deleteKeptThread(ctx, id, m) })

	case protocol.MethodThreadPromptSuggestion:
		return protocol.ThreadPromptSuggestionResult{}, nil

	case protocol.MethodMessageList:
		p, err := decodeParams[protocol.MessageListParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.keptMessages(ctx, p)

	case protocol.MethodMessageQueueList:
		res, err := s.keptMessages(ctx, protocol.MessageListParams{ThreadID: id, Limit: 1})
		return protocol.MessageQueueListResult{Items: res.Queue}, err

	case protocol.MethodMessageSend, protocol.MethodMessageSteer, protocol.MethodMessageEdit, protocol.MethodMessageRetry:
		m, _ := s.deletedMachine(hostID)
		text := "The machine %q was deleted. This message was not sent. The chat is kept for reading; start a new thread to continue."
		if m.Removed {
			text = "The machine %q was removed from Nova. This message was not sent. The chat is kept for reading; add the machine again to continue."
		}
		return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf(text, m.Name), false)
	}
	m, _ := s.deletedMachine(hostID)
	return nil, keptForReading(m)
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
func (s *Server) deleteKeptThread(ctx context.Context, id string, m protocol.DeletedMachine) error {
	hostID := m.HostID
	if m.Removed {
		if _, err := s.store.GetThread(ctx, id); err == nil {
			return keptForReading(m) // The hub's own record of a subagent that still exists.
		}
	}
	list, err := s.store.ListRemoteThreadReplicas(ctx, hostID)
	if err != nil {
		return err
	}
	for _, gone := range append(threadsDeletedWith(list, id), id) {
		if err := s.forgetThreadOf(ctx, hostID, gone); err != nil {
			return err
		}
	}
	s.dropEmptyDeletedMachine(ctx, hostID)
	return nil
}

// forgetThreadOf removes all that the hub has of a remote thread.
func (s *Server) forgetThreadOf(ctx context.Context, hostID, id string) error {
	s.store.CloseReplicas(hostID, id)
	s.freshSandboxes.Delete(hostID)
	s.forgetRemoteThread(id)
	if m, _ := s.deletedMachine(hostID); m.Removed {
		// The thread is still on the machine, and with whom it works.
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintDelete, id, protocol.HintScopes{HostID: hostID, ThreadID: id})
		return nil
	}
	_ = s.store.DeleteCrewLink(ctx, id)
	if shadow, err := s.store.GetThread(ctx, id); err == nil && shadow.Subagent != nil && shadow.HostID == hostID {
		if err := s.store.DeleteThread(ctx, id); err != nil {
			return err
		}
		s.engine.ReleaseSubagentAncestors(ctx, shadow.ParentThreadID, shadow.ActiveRunID)
	}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintDelete, id, protocol.HintScopes{HostID: hostID, ThreadID: id})
	return nil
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
	if _, err := s.store.GetHost(ctx, hostID); err == nil {
		return
	}
	if list, err := s.store.ListRemoteThreadReplicas(ctx, hostID); err != nil || len(list) > 0 {
		return
	}
	if subs, err := s.store.PeerSubagentsByHost(ctx, hostID); err != nil || len(subs) > 0 {
		return
	}
	if dropped, err := s.unmarkMachine(hostID, false, func() error { return s.store.ForgetDeletedMachine(ctx, hostID) }); err != nil || !dropped {
		return
	}
	s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, hostID, protocol.HintScopes{HostID: hostID})
}

// forgetDeletedMachine removes everything kept from a deleted machine, because
// the user asked for it.
func (s *Server) forgetDeletedMachine(ctx context.Context, m protocol.DeletedMachine) error {
	list, err := s.store.ListRemoteThreadReplicas(ctx, m.HostID)
	if err != nil {
		return err
	}
	var subs []string
	if !m.Removed {
		if subs, err = s.store.PeerSubagentsByHost(ctx, m.HostID); err != nil {
			return err
		}
	}
	for _, th := range list {
		subs = append(subs, th.ID)
	}
	for _, id := range subs {
		if err := s.forgetThreadOf(ctx, m.HostID, id); err != nil {
			return err
		}
	}
	// One that its provider deleted still has its host and sandbox records. If
	// a removed one has them, it is in the list again and stays there.
	if h, err := s.store.GetHost(ctx, m.HostID); err == nil && h.Sandbox != nil && !m.Removed {
		if err := s.hosts.RemoveHost(ctx, m.HostID); err != nil {
			return err
		}
		_ = s.store.DeleteSandbox(ctx, m.SandboxID)
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintDelete, m.SandboxID, protocol.HintScopes{HostID: m.HostID})
	}
	s.forgetRemoteHost(m.HostID)
	if _, err := s.unmarkMachine(m.HostID, false, func() error { return s.store.ForgetDeletedMachine(ctx, m.HostID) }); err != nil {
		return err
	}
	change := protocol.HintDelete
	if m.Removed {
		change = protocol.HintUpdate
	}
	s.engine.EmitHint(ctx, protocol.TableHosts, change, m.HostID, protocol.HintScopes{HostID: m.HostID})
	return nil
}
