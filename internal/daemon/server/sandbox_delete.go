package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Deleting a sandbox destroys whatever is only on it. Each call that does so
// ends here: it copies the chats first, and refuses, naming what is lost,
// until the caller has confirmed.

const sandboxCopyTimeout = 90 * time.Second

func isSandboxNotFound(err error) bool { return errors.Is(err, sandbox.ErrSandboxNotFound) }

// sandboxHost returns the host record of a sandbox, or what is known without one.
func (s *Server) sandboxHost(ctx context.Context, providerID protocol.SandboxProviderID, sandboxID, hostID, name string) protocol.Host {
	h, err := s.store.GetHost(ctx, hostID)
	if err != nil {
		h = protocol.Host{ID: hostID, Name: name, Kind: protocol.HostKindSandbox}
	}
	if h.Sandbox == nil {
		h.Sandbox = &protocol.HostSandboxMeta{}
	}
	h.Sandbox.ProviderID, h.Sandbox.SandboxID = providerID, sandboxID
	return h
}

// errOtherOnRecord is why the chats of a fork, say, aren't kept: the hub keeps one
// chat per thread, that of the machine on record.
var errOtherOnRecord = errors.New("another machine has the same chats, and the hub keeps only those")

// copySandboxChats brings the hub's copy of the chats on h up to date and says
// how far that worked. It never wakes the sandbox. The threads in leaving are
// about to be deleted and don't count. With onlyAdd it never drops what the hub
// has, also if the sandbox no longer does.
func (s *Server) copySandboxChats(ctx context.Context, h protocol.Host, leaving []string, onlyAdd bool) protocol.SandboxDeletePreview {
	ctx, cancel := context.WithTimeout(ctx, sandboxCopyTimeout)
	defer cancel()
	skip := make(map[string]bool, len(leaving))
	for _, id := range leaving {
		skip[id] = true
	}
	p := protocol.SandboxDeletePreview{
		HostID:     h.ID,
		ProviderID: h.Sandbox.ProviderID,
		SandboxID:  h.Sandbox.SandboxID,
		Name:       firstString(h.Name, h.Sandbox.SandboxID),
	}
	fail := func(err error) {
		p.Copy, p.CopyError = protocol.SandboxCopyFailed, err.Error()
		var rpcErr *protocol.RPCError
		if errors.As(err, &rpcErr) {
			p.CopyError = rpcErr.Message
		}
	}
	if h.ID == "" {
		p.Copy = protocol.SandboxCopyCurrent // Nova never had chats on it.
		return p
	}
	if s.sandboxIsAsleep(h) {
		p.Copy = protocol.SandboxCopyAsleep
		for _, th := range h.Sandbox.CachedThreads {
			if !skip[th.ID] && !s.rememberRemoteThreadInfo(th, h.ID) {
				p.UncopiedThreads++
				fail(errOtherOnRecord)
			}
		}
	} else if cli, err := s.hosts.NoWakePeerClient(ctx, h.ID); err != nil {
		fail(err)
	} else {
		threads := s.copyChatsFrom(ctx, cli, h.ID, skip, onlyAdd, &p, fail)
		if p.Copy == protocol.SandboxCopyCurrent {
			if err := s.collectLastNews(ctx, h.ID); err != nil {
				fail(fmt.Errorf("the last reports of its crew could not be collected: %v", err))
			}
		}
		// Last, because they are large and share the time limit.
		if n := s.saveVisuals(ctx, cli, h.ID, threads); n > 0 {
			what := fmt.Sprintf("some images or other visuals of %d of the chats could not be saved", n)
			if p.CopyError != "" {
				what = p.CopyError + "; " + what
			}
			fail(errors.New(what))
		}
	}
	if p.Copy != protocol.SandboxCopyCurrent && s.checkSandboxGone(ctx, h) {
		p.Copy, p.CopyError, p.UncopiedThreads, p.WorkingThreads = protocol.SandboxCopyGone, "", 0, 0
	}
	// The count is of what is stored, whatever happened above.
	countCtx, cancelCount := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelCount()
	if p.Copy != protocol.SandboxCopyCurrent {
		s.storeSeenThreads(countCtx, h)
	}
	if kept, err := s.store.ListRemoteThreadReplicas(countCtx, h.ID); err == nil {
		for _, th := range kept {
			if !skip[th.ID] && isChat(th) {
				p.KeptThreads++
			}
		}
	}
	if p.Copy == protocol.SandboxCopyFailed && p.KeptThreads == 0 && h.LastSeenAt == nil {
		// Nova never reached it, so there were never chats.
		p.Copy, p.CopyError = protocol.SandboxCopyCurrent, ""
	}
	return p
}

// isChat reports whether the user knows th as a chat of its own. Subagents show
// under their parent. Crew are of that kind too, but work on their own.
func isChat(th protocol.Thread) bool {
	return th.Kind != protocol.ThreadKindSubagent || th.CaptainID != ""
}

func (s *Server) sandboxIsAsleep(h protocol.Host) bool {
	return hosts.BoatNeedsWake(h) || h.Status == protocol.HostStatusStopped ||
		h.Sandbox.SandboxState == sandbox.StateStopped || h.Sandbox.SandboxState == sandbox.StateStopping
}

// saveVisuals copies the visuals of threads that the hub lacks, also those that
// it is copying in the background already, and returns for how many of the
// threads that failed.
func (s *Server) saveVisuals(ctx context.Context, cli *client.Client, hostID string, threads []protocol.Thread) int {
	var failed atomic.Int32
	sem := make(chan struct{}, remoteHistoryFetchConcurrency)
	var wg sync.WaitGroup
	for _, th := range threads {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := s.copyVisualsOfThread(ctx, hostID, cli, th.ID); err != nil && !isPeerNotFound(err) {
				failed.Add(1)
				slog.Warn("save the visuals of a sandbox", "host", hostID, "thread", th.ID, "err", err)
			}
		})
	}
	wg.Wait()
	return int(failed.Load())
}

// copyChatsFrom returns the threads on the sandbox that don't leave.
func (s *Server) copyChatsFrom(ctx context.Context, cli *client.Client, hostID string, skip map[string]bool, onlyAdd bool, p *protocol.SandboxDeletePreview, fail func(error)) []protocol.Thread {
	listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	res, err := cli.ThreadList(listCtx, protocol.ThreadListParams{
		HostID: hosts.LocalHostIDAlias, IncludeArchived: true, IncludeSubagent: true,
	})
	cancel()
	if err != nil {
		fail(err)
		return nil
	}
	p.Copy = protocol.SandboxCopyCurrent
	listed := make(map[string]bool, len(res.Threads))
	var todo []protocol.Thread
	for _, th := range res.Threads {
		listed[th.ID] = true
		if th.ID == "" || skip[th.ID] {
			continue
		}
		if s.rememberRemoteThreadInfo(th, hostID) {
			todo = append(todo, th)
		} else {
			p.UncopiedThreads++
			fail(errOtherOnRecord)
		}
		if th.AtWork() && isChat(th) {
			p.WorkingThreads++
		}
	}
	var mu sync.Mutex
	each := func(threads []protocol.Thread, copy func(protocol.Thread) error) {
		sem := make(chan struct{}, remoteHistoryFetchConcurrency)
		var wg sync.WaitGroup
		for _, th := range threads {
			sem <- struct{}{}
			wg.Go(func() {
				defer func() { <-sem }()
				err := copy(th)
				if isPeerNotFound(err) {
					if !onlyAdd {
						s.forgetRemoteThread(hostID, th.ID) // Deleted meanwhile.
					}
				} else if err != nil {
					mu.Lock()
					defer mu.Unlock()
					p.UncopiedThreads++
					fail(err)
				}
			})
		}
		wg.Wait()
	}
	// The newest messages of every thread come before the older ones of any.
	older := map[string]string{}
	var long []protocol.Thread
	each(todo, func(th protocol.Thread) error {
		if err := s.store.UpsertRemoteThreadReplicaMeta(ctx, hostID, th); err != nil {
			return err
		}
		page, err := s.copyHistoryPage(ctx, cli, hostID, th.ID, "", onlyAdd)
		if err == nil && page.HasMore && len(page.Messages) > 0 {
			mu.Lock()
			defer mu.Unlock()
			long, older[th.ID] = append(long, th), page.Messages[0].ID
		}
		return err
	})
	each(long, func(th protocol.Thread) error {
		mu.Lock()
		before := older[th.ID]
		mu.Unlock()
		// The usual sync reads only the newest page, so it leaves a gap after a
		// longer absence. Copy every page, up to the most that the hub keeps.
		for copied := remoteHistoryCacheDefaultLimit; copied < remoteHistoryMaxBackfillMsgs; {
			page, err := s.copyHistoryPage(ctx, cli, hostID, th.ID, before, onlyAdd)
			if err != nil {
				return err
			}
			if !page.HasMore || len(page.Messages) == 0 {
				return nil
			}
			copied += len(page.Messages)
			before = page.Messages[0].ID
		}
		mu.Lock()
		defer mu.Unlock()
		p.ShortenedThreads++
		return nil
	})

	// A thread deleted on the sandbox while the hub was away must not come back.
	known, err := s.store.ListRemoteThreadReplicas(ctx, hostID)
	if err != nil || onlyAdd {
		return todo
	}
	for _, th := range known {
		if listed[th.ID] || skip[th.ID] {
			continue
		}
		if _, err := cli.ThreadGet(ctx, th.ID); isPeerNotFound(err) {
			s.forgetRemoteThread(hostID, th.ID)
		}
	}
	return todo
}

func (s *Server) copyHistoryPage(ctx context.Context, cli *client.Client, hostID, threadID, before string, onlyAdd bool) (*protocol.MessageListResult, error) {
	store := s.store.UpsertRemoteThreadHistoryCache
	if onlyAdd {
		store = s.store.AddToRemoteThreadHistoryCache
	}
	p := protocol.MessageListParams{ThreadID: threadID, Limit: remoteHistoryCacheDefaultLimit, BeforeID: before}
	for range 5 {
		res, err := cli.MessageList(ctx, p)
		if err != nil {
			return nil, err
		}
		if err := store(ctx, hostID, p, *res); err != nil {
			return nil, err
		}
		// The store drops a page that is older than what it has. Read it again.
		if res.HighSeq == 0 || s.store.GetRemoteThreadReplicaHighSeq(ctx, threadID) <= res.HighSeq {
			return res, nil
		}
	}
	return nil, errors.New("the chat kept changing while it was copied")
}

// errIfCopiesWouldGo refuses to remove a sandbox without deleting it while the
// hub has copies of its chats, unless allowed, because those go with its record.
// The copies of a sandbox that no longer exists stay.
func (s *Server) errIfCopiesWouldGo(ctx context.Context, h protocol.Host, allowed bool) error {
	if h.Sandbox != nil {
		s.storeSeenThreads(ctx, h) // Its record can have titles that are nowhere else.
	}
	n, err := s.store.CountRemoteThreadReplicas(ctx, h.ID)
	if err != nil {
		return err
	}
	if n == 0 || s.checkSandboxGone(ctx, h) || allowed {
		return nil
	}
	copies := "copy of 1 chat"
	if n > 1 {
		copies = fmt.Sprintf("copies of %d chats (subagents included)", n)
	}
	return protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("The sandbox %q was not removed. The hub's %s would go with it; the originals stay on the sandbox. "+
		"Set allowHistoryLoss to remove it anyway, or deleteSandbox to delete the sandbox, which keeps the chats in Nova for reading.", h.Name, copies), false)
}

// deleteSandboxKeepingChats deletes the sandbox of h once the caller has
// confirmed what goes with it.
func (s *Server) deleteSandboxKeepingChats(ctx context.Context, h protocol.Host, confirmed, allowLoss bool) error {
	p := s.copySandboxChats(ctx, h, nil, false)
	if !confirmed || (p.MayLoseMessages() && !allowLoss) {
		return protocol.NewSandboxDeleteNeedsConfirm(fmt.Sprintf("The sandbox %q was not deleted.", p.Name),
			"Set confirm to delete it, and allowHistoryLoss if messages may be lost.", p)
	}
	return s.destroySandbox(ctx, h, nil, nil)
}

// removeSandboxOfOtherLogin takes a sandbox out of Nova that it can't delete,
// as its provider only shows it to another login. Nothing is deleted there but
// the threads in leaving, as far as the sandbox can be reached. With those, the
// caller has just copied the other chats.
func (s *Server) removeSandboxOfOtherLogin(ctx context.Context, h protocol.Host, leaving ...string) error {
	unlock := s.sandboxDeleteLocks.Lock(h.Sandbox.SandboxID)
	defer unlock()
	if !s.checkSandboxGone(ctx, h) && !s.isOfOtherLogin(ctx, h) {
		return protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("The sandbox %q was not removed: Nova can delete it, or can't ask its provider now.", h.Name), false)
	}
	if len(leaving) == 0 {
		s.copySandboxChats(ctx, h, nil, true) // As far as it can be reached.
	}
	// That can have connected it, so that a Captain there shows or can start.
	defer s.placements.locks.Lock(h.ID)()
	if s.placements.arriving(h.ID, false) {
		return protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("The sandbox %q was not removed: a Captain is starting on it.", h.Name), false)
	}
	if err := s.errIfCaptainsLinked(ctx, h, true, leaving...); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	if cli := s.hosts.ConnectedPeerClient(h.ID); cli != nil && len(leaving) > 0 {
		takeOffSandbox(ctx, cli, leaving, 10*time.Second)
	}
	for _, id := range leaving {
		if err := s.forgetThreadOf(ctx, h.ID, id); err != nil {
			return err
		}
	}
	return s.dropSandboxKeepingChats(ctx, h, false)
}

// isOfOtherLogin reports whether only another login of the provider may use the
// sandbox of h, if it still exists.
func (s *Server) isOfOtherLogin(ctx context.Context, h protocol.Host) bool {
	if s.sandboxes == nil || h.Sandbox == nil || h.Sandbox.SandboxID == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	inst, err := s.sandboxes.Get(ctx, h.Sandbox.ProviderID, h.Sandbox.SandboxID)
	return errors.Is(err, sandbox.ErrOtherLogin) || (err == nil && inst.ProviderMeta["access"] == "view")
}

// errIfCaptainsLinked refuses to take away a machine that a Captain runs on.
// One that is gone, or out of reach with another login, can't run any. Those in
// leaving are about to be deleted.
func (s *Server) errIfCaptainsLinked(ctx context.Context, h protocol.Host, removeOnly bool, leaving ...string) error {
	caps := slices.DeleteFunc(s.activeCaptainsOnHost(ctx, h.ID), func(c protocol.Thread) bool { return slices.Contains(leaving, c.ID) })
	if len(caps) == 0 || s.checkSandboxGone(ctx, h) ||
		(removeOnly && s.hosts.ConnectedPeerClient(h.ID) == nil && s.isOfOtherLogin(ctx, h)) {
		return nil
	}
	return sandboxLinkedCaptainsConflictError(caps)
}

var errSetupInterrupted = errors.New("its setup or cleanup was interrupted or took too long, so others may work on it by now")

// destroySandbox deletes a sandbox at its provider and keeps the hub's copy of
// its chats, except for the threads in leaving, which the user deleted. If the
// user didn't ask for it, mayDelete is the renew of the caller's own block.
func (s *Server) destroySandbox(ctx context.Context, h protocol.Host, leaving []string, mayDelete func() bool) error {
	hostID, sandboxID := h.ID, h.Sandbox.SandboxID
	unlock := s.sandboxDeleteLocks.Lock(sandboxID)
	defer unlock()
	// Once the provider has deleted it, the records must follow.
	ctx = context.WithoutCancel(ctx)
	// What its crew said since the user confirmed goes with it otherwise.
	if err := s.collectLastNews(ctx, hostID); err != nil {
		slog.Warn("collect the last reports from a sandbox", "sandbox", sandboxID, "err", err)
	}
	getCtx, cancelGet := context.WithTimeout(ctx, 8*time.Second)
	_, getErr := s.sandboxes.Get(getCtx, h.Sandbox.ProviderID, sandboxID)
	cancelGet()
	if !isSandboxNotFound(getErr) && mayDelete != nil && !mayDelete() {
		s.noteDeleteFailed(ctx, h, errSetupInterrupted)
		return errSetupInterrupted
	}
	if !isSandboxNotFound(getErr) { // Or else it is gone already.
		delCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := s.sandboxes.Delete(delCtx, h.Sandbox.ProviderID, sandboxID); err != nil && !isSandboxNotFound(err) {
			s.noteDeleteFailed(ctx, h, err)
			return err
		}
	}
	for _, id := range leaving {
		if err := s.forgetThreadOf(ctx, hostID, id); err != nil {
			return err
		}
	}
	return s.dropSandboxKeepingChats(ctx, h, true)
}

// dropSandboxKeepingChats removes the records of a sandbox, but not the hub's
// copy of its chats. Without chats there is nothing to remember it by, so it can
// come back once its owner signs in, who can then delete it.
func (s *Server) dropSandboxKeepingChats(ctx context.Context, h protocol.Host, confirmed bool) error {
	hostID, sandboxID := h.ID, h.Sandbox.SandboxID
	if cur, err := s.store.GetHost(ctx, hostID); err == nil && !store.SameMachine(cur, h) {
		hostID = "" // Another machine has that ID by now.
	}
	if hostID != "" {
		if err := s.keepDeletedMachine(ctx, h, false, confirmed); err != nil {
			return err // The host stays, so that the next look at it tries again.
		}
	}
	if err := s.store.DeleteSandbox(ctx, h); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if hostID != "" && s.hosts.ForgetHost(ctx, hostID) {
		s.forgetRemoteHost(hostID)
	} else {
		hostID = ""
	}
	s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintDelete, sandboxID, protocol.HintScopes{HostID: hostID})
	if hostID != "" {
		s.dropEmptyDeletedMachine(ctx, hostID)
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintDelete, hostID, protocol.HintScopes{HostID: hostID})
	}
	return nil
}

// noteDeleteFailed lists a sandbox that could not be deleted with the error, so
// that the user sees that it still runs and can try again.
func (s *Server) noteDeleteFailed(ctx context.Context, h protocol.Host, cause error) {
	save := s.store.UpdateSandbox
	sb, err := s.store.GetSandbox(ctx, h.Sandbox.SandboxID)
	if err == nil && sb.ProviderID != h.Sandbox.ProviderID {
		return // The record is of another machine.
	}
	if err != nil {
		// Its setup failed before it was stored, or another call deleted it.
		save = func(ctx context.Context, sb protocol.SandboxInstance) (protocol.SandboxInstance, error) {
			return s.store.AddSandbox(ctx, sb, 0)
		}
		sb = protocol.SandboxInstance{
			ID: h.Sandbox.SandboxID, ProviderID: h.Sandbox.ProviderID, HostID: h.ID, Name: h.Name,
			State: firstString(h.Sandbox.SandboxState, sandbox.StateError),
			Size:  h.Sandbox.Size, Image: h.Sandbox.Image,
		}
	}
	sb.LastError = store.DeleteFailedPrefix + cause.Error()
	saved, err := save(ctx, sb)
	if errors.Is(err, store.ErrNotFound) {
		return // Another call deleted it.
	}
	if err != nil {
		slog.Error("record a failed sandbox delete", "sandbox", sb.ID, "err", err)
		return
	}
	scope := protocol.HintScopes{HostID: h.ID}
	if _, err := s.store.GetHost(ctx, h.ID); err != nil && h.ID != "" {
		s.syncSandboxHostRecord(ctx, saved, nil, h.Sandbox.Ephemeral, h.Sandbox.AutoStopIdleMs, h.HasToken)
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintInsert, h.ID, scope)
	}
	s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, saved.ID, scope)
}

// destroyFailedSetup deletes a sandbox whose setup failed, with any thread that
// the setup made there. Nobody is asked, because nobody else could work on it
// while block held.
func (s *Server) destroyFailedSetup(ctx context.Context, h protocol.Host, block *sandboxBlock) error {
	var made []string
	if h.ID != "" {
		for _, th := range s.threadsOnHost(ctx, h.ID) {
			made = append(made, th.ID)
		}
	}
	err := s.destroySandbox(ctx, h, made, block.renew)
	if err != nil {
		slog.Warn("delete a sandbox whose setup failed", "sandbox", h.Sandbox.SandboxID, "err", err)
	}
	return err
}

// failedSetupHost describes a new sandbox that may have no records yet.
func failedSetupHost(sb protocol.SandboxInstance, ephemeral bool, autoStopIdleMs int64) protocol.Host {
	return protocol.Host{
		ID: sb.HostID, Name: sb.Name, Kind: protocol.HostKindSandbox,
		Sandbox: &protocol.HostSandboxMeta{
			ProviderID: sb.ProviderID, SandboxID: sb.ID, SandboxState: sb.State, Size: sb.Size, Image: sb.Image,
			Ephemeral: ephemeral, AutoStopIdleMs: autoStopIdleMs,
		},
	}
}

// threadsOnHost lists the threads of a remote host without waking it, from the
// hub's copy when the host can't be asked.
func (s *Server) threadsOnHost(ctx context.Context, hostID string) []protocol.Thread {
	listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if cli, err := s.hosts.NoWakePeerClient(listCtx, hostID); err == nil && cli != nil {
		if res, err := cli.ThreadList(listCtx, protocol.ThreadListParams{
			HostID: hosts.LocalHostIDAlias, IncludeArchived: true, IncludeSubagent: true,
		}); err == nil {
			return res.Threads
		}
	}
	out := s.knownBoatThreads(hostID)
	seen := make(map[string]bool, len(out))
	for _, th := range out {
		seen[th.ID] = true
	}
	stored, _ := s.store.ListRemoteThreadReplicas(ctx, hostID)
	for _, th := range stored {
		if !seen[th.ID] {
			out = append(out, th)
		}
	}
	return out
}

// anyLeft reports whether a thread that keeps a sandbox in use stays when the
// threads in leaving go. Crew stay even when the thread that started them goes,
// and archived crew may still have files there.
func anyLeft(threads []protocol.Thread, leaving map[string]bool) bool {
	for _, th := range threads {
		if th.ID == "" || leaving[th.ID] || leaving[th.CaptainID] {
			continue
		}
		// Crew can be of any kind.
		if th.CaptainID != "" || (!th.Archived && th.Kind != protocol.ThreadKindSubagent && !leaving[th.ParentThreadID]) {
			return true
		}
	}
	return false
}

// previewWithThreads is what deleting threads says about the sandbox h that goes
// with them.
func (s *Server) previewWithThreads(ctx context.Context, h protocol.Host, leaving []string) protocol.SandboxDeletePreview {
	other := s.isOfOtherLogin(ctx, h)
	p := s.copySandboxChats(ctx, h, leaving, other)
	// The copy can take a while, and what is confirmed now is deleted right after.
	if p.OnlyRemove = other || s.isOfOtherLogin(ctx, h); p.OnlyRemove {
		_, p.MadeWith, _ = s.store.SandboxLogin(ctx, p.SandboxID)
	}
	return p
}

// errUnlessConfirmed refuses to delete threads until the caller has confirmed
// what happens to each of their sandboxes.
func errUnlessConfirmed(p protocol.ThreadDeleteParams, previews ...protocol.SandboxDeletePreview) error {
	ask, verb := false, "delete"
	names := make([]string, 0, len(previews))
	for _, v := range previews {
		names = append(names, fmt.Sprintf("%q", v.Name))
		if v.OnlyRemove {
			verb = "delete or remove"
		}
		if yes, byID := p.AgreesTo(v); byID {
			ask = ask || !yes
			continue
		}
		remove := slices.Contains(p.RemoveSandboxes, v.SandboxID)
		switch {
		case !v.OnlyRemove: // The login can have changed since the user agreed to a removal.
			ask = ask || remove || !p.DeleteSandbox || (v.MayLoseMessages() && !p.AllowHistoryLoss)
		case p.DeleteSandbox && len(p.RemoveSandboxes) == 0:
			// An app that doesn't know RemoveSandboxes would ask the same again and again.
			return protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("Nothing was deleted. The sandbox %q would have to go too. %s Set removeSandboxes to [%q] to confirm that.",
				v.Name, strings.ReplaceAll(v.Consequences(), "\n\n", " "), v.SandboxID), false)
		default:
			ask = ask || !remove
		}
	}
	if !ask {
		return nil
	}
	return protocol.NewSandboxDeleteNeedsConfirm(
		fmt.Sprintf("Nothing was deleted: this would also %s the sandbox %s, where nothing else is active.", verb, strings.Join(names, ", ")),
		"Set deleteSandbox to confirm, and allowHistoryLoss if messages may be lost. Set removeSandboxes to the IDs of those that can only be removed from Nova.", previews...)
}

// remoteDeletion is what deleting threads on another host comes to.
type remoteDeletion struct {
	host                 protocol.Host
	isSandbox, isCaptain bool     // isCaptain: one of the threads is
	with                 []string // the threads that go with them
	last                 bool     // nothing else is active on the sandbox, so it goes too
}

func (s *Server) planRemoteDeletion(ctx context.Context, hostID string, ids ...string) remoteDeletion {
	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	d := remoteDeletion{host: host, isSandbox: err == nil && host.Kind == protocol.HostKindSandbox && host.Sandbox != nil}
	d.isCaptain = slices.ContainsFunc(ids, s.isRemoteCaptainCached)
	if !d.isSandbox {
		return d
	}
	threads := s.threadsOnHost(ctx, hostID)
	leaving := map[string]bool{}
	for _, id := range ids {
		leaving[id] = true
	}
	for _, id := range ids {
		for _, th := range threads {
			d.isCaptain = d.isCaptain || th.CaptainID == id || (th.ID == id && th.Kind == protocol.ThreadKindCaptain)
		}
		for _, with := range threadsDeletedWith(threads, id) {
			if !leaving[with] {
				leaving[with] = true
				d.with = append(d.with, with)
			}
		}
	}
	d.last = (host.Sandbox.Ephemeral || d.isCaptain) && !anyLeft(threads, leaving) && !s.crewOnBeside(ctx, hostID, ids, true)
	return d
}

// deletionPreview says what would go with threads, on any machine, for one
// question about all of it.
func (s *Server) deletionPreview(ctx context.Context, ids []string) (res protocol.ThreadDeletePreviewResult, err error) {
	var here, order []string
	there := map[string][]string{}
	for _, id := range ids {
		hostID := s.resolveThreadHost(ctx, id)
		if hostID == "" {
			here = append(here, id)
			continue
		}
		if there[hostID] == nil {
			order = append(order, hostID)
		}
		there[hostID] = append(there[hostID], id)
	}
	if res.Sandboxes, err = s.subagentSandboxes(ctx, here...); err != nil {
		return res, err
	}
	if res.Losses, err = s.workLosses(ctx, here...); err != nil {
		return res, err
	}
	for _, hostID := range order {
		if _, gone := s.deletedMachine(hostID); gone {
			continue
		}
		d := s.planRemoteDeletion(ctx, hostID, there[hostID]...)
		all := slices.Concat(d.with, there[hostID])
		if d.last {
			res.Sandboxes = append(res.Sandboxes, s.previewWithThreads(ctx, d.host, all))
			continue
		}
		there, err := s.previewOn(ctx, hostID, all)
		if err != nil {
			return res, err
		}
		res.Losses, res.Sandboxes = append(res.Losses, there.Losses...), append(res.Sandboxes, there.Sandboxes...)
	}
	return res, nil
}

// previewOn asks another machine what goes with its threads. An older one can't
// say.
func (s *Server) previewOn(ctx context.Context, hostID string, ids []string) (res protocol.ThreadDeletePreviewResult, err error) {
	err = s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: ids}, &res)
	if protocol.UnknownMethod(err) {
		err = nil
	}
	return res, err
}

func sandboxIDOf(h protocol.Host) string {
	if h.Sandbox == nil {
		return ""
	}
	return h.Sandbox.SandboxID
}

// deleteRemoteThread deletes a thread on another host, and its sandbox when
// nothing else is active there and the caller has confirmed that.
func (s *Server) deleteRemoteThread(ctx context.Context, hostID string, p protocol.ThreadDeleteParams) (any, error) {
	plan := s.planRemoteDeletion(ctx, hostID, p.ID)
	host, isSandbox, isCaptain, with, last := plan.host, plan.isSandbox, plan.isCaptain, plan.with, plan.last

	if last {
		ids := slices.Concat(with, []string{p.ID})
		preview := s.previewWithThreads(ctx, host, ids)
		if err := errUnlessConfirmed(p, preview); err != nil {
			return nil, err
		}
		if preview.OnlyRemove {
			if err := s.removeSandboxOfOtherLogin(ctx, host, ids...); err != nil {
				return nil, err
			}
			return protocol.OKResult{OK: true}, nil
		}
		// Take them off the sandbox first: it may turn out that it can't be
		// deleted. That is worth a try also if not everything could be copied.
		if cli := s.hosts.ConnectedPeerClient(hostID); cli != nil {
			takeOffSandbox(ctx, cli, ids, 10*time.Second)
		}
		if err := s.destroySandbox(ctx, host, ids, nil); err != nil {
			return nil, fmt.Errorf("the sandbox %q could not be deleted: %w", preview.Name, err)
		}
		return protocol.OKResult{OK: true}, nil
	}

	if yes, _ := p.AgreesTo(protocol.SandboxDeletePreview{SandboxID: sandboxIDOf(host)}); yes {
		// The user agreed to lose all that is on the sandbox. This isn't the last of
		// the threads there that they are deleting.
		there, err := s.previewOn(ctx, hostID, slices.Concat(with, []string{p.ID}))
		if err != nil {
			return nil, err
		}
		p.Agreed = slices.Clone(p.Agreed)
		for _, l := range there.Losses {
			p.Agreed = append(p.Agreed, l.ID)
		}
	}
	if isSandbox && isCaptain {
		// Ask about all of them before the first one goes. An older machine can't say.
		there, err := s.previewOn(ctx, hostID, slices.Concat(with, []string{p.ID}))
		if err != nil {
			return nil, err
		}
		if err := protocol.JoinNeedsConfirm(errUnlessConfirmed(p, there.Sandboxes...), errUnlessAgreed(p, there.Losses)); err != nil {
			return nil, err
		}
		for _, id := range with {
			if _, err := s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadDelete, protocol.ThreadDeleteParams{ID: id, Agreed: p.Agreed}); err != nil && !isPeerNotFound(err) {
				return nil, err // It is still on the sandbox.
			}
			if err := s.forgetThreadOf(ctx, hostID, id); err != nil {
				return nil, err
			}
		}
	}
	res, err := s.hosts.ProxyRPC(ctx, hostID, protocol.MethodThreadDelete, protocol.ThreadDeleteParams{ID: p.ID, Agreed: p.Agreed})
	if err != nil {
		if !isPeerNotFound(err) || !isSandbox {
			return nil, err
		}
		res = json.RawMessage(`{"ok":true}`)
	}
	return res, s.forgetThreadOf(ctx, hostID, p.ID)
}

// takeOffSandbox deletes threads on a sandbox, but waits no longer than limit.
// The context does not end a write to a sandbox that has stopped reading. Such
// a write is left behind, as other calls share the connection, and ends with it.
func takeOffSandbox(ctx context.Context, cli *client.Client, ids []string, limit time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	go func() {
		defer cancel()
		for _, id := range ids {
			_, _ = cli.ThreadDelete(ctx, id)
		}
	}()
	<-ctx.Done()
}

// goesWith reports whether a sandbox goes once the subagents in leaving do.
func (s *Server) goesWith(ctx context.Context, host protocol.Host, leaving map[string]bool) bool {
	return isEphemeralSandboxHost(host) && !anyLeft(s.threadsOnHost(ctx, host.ID), leaving) && !s.otherCrewOn(ctx, host.ID, "", true)
}

// subagentSandboxes returns the sandboxes that would go with threads of this
// machine, as their subagents are the last thing on them.
func (s *Server) subagentSandboxes(ctx context.Context, ids ...string) ([]protocol.SandboxDeletePreview, error) {
	leaving := map[string]map[string]bool{}
	var order []string
	queue := slices.Clone(ids)
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	for len(queue) > 0 {
		children, err := s.store.ListThreadChildren(ctx, queue[0])
		if err != nil {
			return nil, err
		}
		queue = queue[1:]
		for _, t := range children {
			if t.Subagent == nil || seen[t.ID] {
				continue
			}
			seen[t.ID] = true
			queue = append(queue, t.ID)
			if !s.isRemoteHost(t.HostID) || t.Subagent.Status == protocol.SubagentStatusDraft {
				continue
			}
			if leaving[t.HostID] == nil {
				leaving[t.HostID] = map[string]bool{}
				order = append(order, t.HostID)
			}
			leaving[t.HostID][t.ID] = true
		}
	}
	var ask []protocol.SandboxDeletePreview
	for _, hostID := range order {
		if _, gone := s.deletedMachine(hostID); gone {
			continue
		}
		host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
		if err != nil || !s.goesWith(ctx, host, leaving[hostID]) {
			continue
		}
		ids := make([]string, 0, len(leaving[hostID]))
		for id := range leaving[hostID] {
			ids = append(ids, id)
		}
		ask = append(ask, s.previewWithThreads(ctx, host, ids))
	}
	return ask, nil
}
