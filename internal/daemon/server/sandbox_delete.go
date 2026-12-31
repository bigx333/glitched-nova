package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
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

// Keep the versions seen before reading the messages. Background sync can
// update the hub's thread list without copying the corresponding history.
type sandboxCopy struct {
	protocol.SandboxDeletePreview
	copied      map[string]chatEnd
	missed      map[string]string
	uncopied    int // before checking for changes
	known       []protocol.Thread
	leaving     map[string]bool
	providerErr error
	revisioned  bool
	changed     bool
}

// copySandboxChats brings the hub's copy of the chats on h up to date and says
// how far that worked. It never wakes the sandbox. The threads in leaving are
// counted as work but aren't kept. With onlyAdd it never drops what the hub
// has, also if the sandbox no longer does.
func (s *Server) copySandboxChats(ctx context.Context, h protocol.Host, leaving []string, onlyAdd bool) sandboxCopy {
	ctx, cancel := context.WithTimeout(ctx, sandboxCopyTimeout)
	defer cancel()
	skip := make(map[string]bool, len(leaving))
	for _, id := range leaving {
		skip[id] = true
	}
	p := sandboxCopy{leaving: skip, copied: make(map[string]chatEnd), missed: make(map[string]string), SandboxDeletePreview: protocol.SandboxDeletePreview{
		HostID:     h.ID,
		ProviderID: h.Sandbox.ProviderID,
		SandboxID:  h.Sandbox.SandboxID,
		Name:       firstString(h.Name, h.Sandbox.SandboxID),
	}}
	fail := func(err error) {
		p.Copy, p.CopyError = protocol.SandboxCopyFailed, err.Error()
		var rpcErr *protocol.RPCError
		if errors.As(err, &rpcErr) {
			p.CopyError = rpcErr.Message
		}
	}
	if h.ID == "" {
		fail(errors.New("the sandbox has no connection to the hub"))
	} else if s.sandboxIsAsleep(h) {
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
		if n := s.saveVisuals(ctx, cli, h.ID, threads, p.missed); n > 0 {
			what := fmt.Sprintf("some images or other visuals of %d of the chats could not be saved", n)
			if p.CopyError != "" {
				what = p.CopyError + "; " + what
			}
			fail(errors.New(what))
		}
	}
	state, err := s.checkSandboxState(ctx, h)
	p.providerErr = err
	if isSandboxNotFound(err) {
		p.Copy, p.CopyError, p.UncopiedThreads = protocol.SandboxCopyGone, "", 0
	}
	// The count is of what is stored, whatever happened above.
	countCtx, cancelCount := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelCount()
	if p.Copy != protocol.SandboxCopyCurrent {
		s.storeSeenThreads(countCtx, h)
	}
	if kept, err := s.store.ListRemoteThreadReplicas(countCtx, h.ID); err == nil {
		p.known = kept
		for _, th := range kept {
			if !skip[th.ID] && isChat(th) {
				p.KeptThreads++
			}
		}
	}
	// Removing another login's sandbox leaves it running. The provider's
	// refusal says nothing about a copy made over the existing connection.
	p.uncopied = p.UncopiedThreads
	if p.Copy != protocol.SandboxCopyGone && !errors.Is(err, sandbox.ErrOtherLogin) {
		p.changed = s.checkSandboxChats(countCtx, &p, state)
	}
	return p
}

// The event high-water mark is machine-wide. Compare the actual last
// message of each chat instead, including edits that keep its ID.
type chatEnd struct {
	revision   int64
	threadTime time.Time
	message    string
	edited     time.Time
	replyRun   string // only for chats being deleted
}

func endOfChat(th protocol.Thread, page *protocol.MessageListResult) chatEnd {
	end := chatEnd{threadTime: th.UpdatedAt}
	if len(page.Messages) != 0 {
		m := page.Messages[len(page.Messages)-1]
		end.message, end.edited = m.ID, m.UpdatedAt
	}
	return end
}

// Keep the answer short and independent of titles, ordering and unrelated
// activity. The same number of losses need not mean the same losses.
func (p *sandboxCopy) risk(kind, id string, version any) {
	data, _ := json.Marshal([]any{kind, id, version})
	sum := sha256.Sum256(data)
	p.LossIDs = append(p.LossIDs, base64.RawURLEncoding.EncodeToString(sum[:16]))
}

// For a chat that goes, a yes covers the rest of this run's reply, even
// if it finishes before the delete. Look back past its output to catch a
// new user message even when the run has already answered it. A chat that
// stays always needs the exact latest version, including streaming edits.
func readChatEnd(ctx context.Context, cli *client.Client, th protocol.Thread, leaving bool) (chatEnd, error) {
	q := protocol.MessageListParams{ThreadID: th.ID, Limit: 1, ItemsByPage: true}
	var run string
	if leaving {
		q.Limit = 8
		run = th.ActiveRunID
	}
	for {
		page, err := cli.MessageList(ctx, q)
		if err != nil {
			return chatEnd{}, err
		}
		if !leaving {
			return endOfChat(th, page), nil
		}
		for len(page.Messages) > 0 {
			m := page.Messages[len(page.Messages)-1]
			if m.Role != protocol.RoleAssistant || m.RunID == "" || (run != "" && m.RunID != run) {
				break
			}
			run, q.BeforeID = m.RunID, m.ID
			page.Messages = page.Messages[:len(page.Messages)-1]
		}
		if len(page.Messages) > 0 || !page.HasMore {
			end := endOfChat(th, page)
			end.replyRun = run
			return end, nil
		}
	}
}

// Read the latest message of each thread, then count work from a fresh
// list. Runs can start or finish while the message requests are in flight.
func readChatEnds(ctx context.Context, cli *client.Client, leaving map[string]bool) (*heldChats, map[string]chatEnd) {
	list, err := listSandboxThreads(ctx, cli)
	if err != nil || len(list.Threads) == 0 {
		return list, nil
	}
	ends := make(map[string]chatEnd, len(list.Threads))
	sem := make(chan struct{}, remoteHistoryFetchConcurrency)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, th := range list.Threads {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			end, err := readChatEnd(ctx, cli, th, leaving[th.ID])
			if err == nil {
				mu.Lock()
				ends[th.ID] = end
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	list, _ = listSandboxThreads(ctx, cli)
	return list, ends
}

// checkSandboxChats only reads the machine. A changed copy can be refreshed
// once before the final check. Changes even then need their own answer.
func (s *Server) checkSandboxChats(ctx context.Context, p *sandboxCopy, state string) bool {
	p.WorkingThreads, p.WorkingUnknown, p.LossIDs = 0, false, nil
	p.UncopiedThreads = p.uncopied
	defer func() { slices.Sort(p.LossIDs) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var live *heldChats
	var ends map[string]chatEnd
	cli := s.hosts.ConnectedPeerClient(p.HostID)
	if state == sandbox.StateRunning && cli != nil {
		live, ends = readChatEnds(ctx, cli, p.leaving)
	}
	if live == nil || live.Total > len(live.Threads) {
		p.WorkingUnknown = state != sandbox.StateStopped
		if p.Copy != protocol.SandboxCopyFailed && !(state == sandbox.StateStopped && p.Copy == protocol.SandboxCopyAsleep) {
			p.Copy, p.CopyError = protocol.SandboxCopyFailed, "the newest messages could not be checked"
		}
		if p.MayLoseMessages() || p.WorkingUnknown || len(p.leaving) > 0 {
			p.risk("unchecked", p.HostID, p.Copy)
			for id := range p.leaving {
				p.risk("deleted", id, nil)
			}
			for _, th := range p.known {
				p.risk("last seen", th.ID, th.LastMessageAt)
			}
		}
		return false
	}
	changed := 0
	for _, th := range live.Threads {
		if th.ID == "" {
			continue
		}
		if th.AtWork() && isChat(th) {
			p.WorkingThreads++
			p.risk("work", th.ID, []any{th.ActiveRunID, th.LastRunStartedAt, th.Background})
		}
		end, read := ends[th.ID]
		end.revision = live.Revisions[th.ID]
		saved, copied := p.copied[th.ID]
		why := p.missed[th.ID]
		if p.leaving[th.ID] {
			why = "deleted"
		} else if !copied && why != "" {
			// Even a failed copy has a last seen message to check next time.
			p.copied[th.ID] = end
		} else if !read || !copied || end != saved || end.threadTime != th.UpdatedAt {
			if why == "" {
				p.UncopiedThreads++
			}
			why += "changed"
			changed++
		}
		if why != "" {
			if !read || end.threadTime != th.UpdatedAt {
				p.risk("unchecked", th.ID, th.UpdatedAt)
			}
			if p.leaving[th.ID] && read {
				p.risk(why, th.ID, []any{end.message, end.edited})
				if end.replyRun != "" {
					p.risk("reply", th.ID, end.replyRun)
				}
			} else {
				p.risk(why, th.ID, []any{end.message, end.edited, th.LastMessageAt, end.revision})
			}
		}
	}
	if changed > 0 {
		if p.Copy != protocol.SandboxCopyFailed {
			p.Copy, p.CopyError = protocol.SandboxCopyFailed, "the chats changed after the copy"
		}
	}
	if p.Copy == protocol.SandboxCopyFailed && len(p.missed) == 0 && changed == 0 {
		p.risk("incomplete", p.HostID, p.CopyError)
	}
	return changed > 0
}

func listSandboxThreads(ctx context.Context, cli *client.Client) (*heldChats, error) {
	for _, h := range peersIn(ctx) {
		if h.cli == cli {
			return &h.state, nil
		}
	}
	var state heldChats
	err := cli.Call(ctx, methodDeleteHold, holdRequest{Action: "inspect"}, &state)
	if protocol.UnknownMethod(err) {
		list, err := cli.ThreadList(ctx, protocol.ThreadListParams{
			HostID: hosts.LocalHostIDAlias, IncludeArchived: true, IncludeSubagent: true,
		})
		if err != nil {
			return nil, err
		}
		state.ThreadListResult = *list
	} else if err != nil {
		return nil, err
	}
	return &state, nil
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
func (s *Server) saveVisuals(ctx context.Context, cli *client.Client, hostID string, threads []protocol.Thread, missed map[string]string) int {
	var mu sync.Mutex
	failed := 0
	sem := make(chan struct{}, remoteHistoryFetchConcurrency)
	var wg sync.WaitGroup
	for _, th := range threads {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := s.copyVisualsOfThread(ctx, hostID, cli, th.ID); err != nil && !isPeerNotFound(err) {
				mu.Lock()
				missed[th.ID] += "visuals"
				failed++
				mu.Unlock()
				slog.Warn("save the visuals of a sandbox", "host", hostID, "thread", th.ID, "err", err)
			}
		})
	}
	wg.Wait()
	return failed
}

// copyChatsFrom returns the threads on the sandbox that don't leave.
func (s *Server) copyChatsFrom(ctx context.Context, cli *client.Client, hostID string, skip map[string]bool, onlyAdd bool, p *sandboxCopy, fail func(error)) []protocol.Thread {
	listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	res, err := listSandboxThreads(listCtx, cli)
	cancel()
	if err != nil {
		fail(err)
		return nil
	}
	p.revisioned = res.Revisions != nil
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
			p.missed[th.ID] = "duplicate"
			fail(errOtherOnRecord)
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
					p.missed[th.ID] = "messages"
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
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		end := endOfChat(th, page)
		end.revision = res.Revisions[th.ID]
		p.copied[th.ID] = end
		if page.HasMore && len(page.Messages) > 0 {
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
		p.missed[th.ID] = "shortened"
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

// An old app would answer the same question the same way forever. Leave out
// the confirmation details so that it shows the error instead.
func errIfOldAnswer(p protocol.SandboxDeletePreview, confirmed, allowLoss bool, agreed ...string) error {
	if p.OnlyRemove {
		return nil
	}
	old := slices.ContainsFunc(agreed, func(id string) bool {
		action, box, _ := strings.Cut(id, ":")
		return box == p.SandboxID && strings.HasPrefix(action, "sandbox-delete") && !strings.Contains(action, ".")
	})
	work := p.WorkingUnknown || p.WorkingThreads > 0
	flags := confirmed && (!p.MayLoseMessages() || allowLoss || work)
	if (flags || old) && (work || len(p.LossIDs) > 0) {
		return refuse(protocol.ErrCodeConflict, "The sandbox %q was not deleted. %s Update the app to confirm these losses.", p.Name, strings.ReplaceAll(p.Consequences(), "\n\n", " "))
	}
	return nil
}

// deleteSandboxKeepingChats deletes the sandbox of h once the caller has
// confirmed what goes with it.
func (s *Server) deleteSandboxKeepingChats(ctx context.Context, h protocol.Host, agreed string, confirmed, allowLoss bool) error {
	p := s.copySandboxChats(ctx, h, nil, false)
	if errors.Is(p.providerErr, sandbox.ErrOtherLogin) {
		return p.providerErr
	}
	check := func() error {
		if err := errIfOldAnswer(p.SandboxDeletePreview, agreed == "" && confirmed, allowLoss, agreed); err != nil {
			return err
		}
		if p.CoveredBy(agreed) || (agreed == "" && confirmed && (!p.MayLoseMessages() || allowLoss)) {
			return nil
		}
		return protocol.NewSandboxDeleteNeedsConfirm(fmt.Sprintf("The sandbox %q was not deleted.", p.Name),
			fmt.Sprintf("Set agreed to %q to confirm. The older confirm and allowHistoryLoss can't authorize stopping chats.", p.AgreeID()), p.SandboxDeletePreview)
	}
	// A copy that raced a write gets its usual refresh under the hold.
	// Ask about what we still cannot keep after that refresh.
	if err := check(); err != nil && !(p.changed && (agreed != "" || confirmed)) {
		return err
	}
	return s.destroySandbox(ctx, h, sandboxDeletion{chats: &p, check: check})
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
		_ = takeOffSandbox(ctx, cli, leaving, nil, 10*time.Second)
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

// A user deletion checks the copy against the answer. A failed setup
// already excludes other work and checks that its own block still holds.
type sandboxDeletion struct {
	leaving []string
	chats   *sandboxCopy
	yes     *protocol.ThreadDeleteParams // only when deleting the last threads
	check   func() error
}

func (s *Server) destroyUnusedSandbox(ctx context.Context, h protocol.Host, leaving []string, block *sandboxBlock) error {
	// Cancelling setup can be the very reason for cleanup. The provider
	// calls have their own deadlines, and the setup block must still hold.
	ctx = context.WithoutCancel(ctx)
	return s.destroySandbox(ctx, h, sandboxDeletion{leaving: leaving, check: func() error {
		if block.renew() {
			return nil
		}
		s.noteDeleteFailed(ctx, h, errSetupInterrupted)
		return errSetupInterrupted
	}})
}

// destroySandbox deletes a sandbox at its provider and keeps the hub's copy of
// its chats, except for the threads in leaving, which the user deleted. Check
// permission after waiting for the lock, the crew and the provider.
func (s *Server) destroySandbox(ctx context.Context, h protocol.Host, d sandboxDeletion) error {
	hostID, sandboxID := h.ID, h.Sandbox.SandboxID
	unlock := s.sandboxDeleteLocks.Lock(sandboxID)
	defer unlock()
	// Close admission before the lifecycle lock. An earlier call may need
	// that lock to finish checking or waking this machine.
	var pending uint64
	if d.chats != nil {
		block := s.sandboxGate.block(hostID, "", time.Time{})
		defer block.end()
		pending = block.wait(5 * time.Second)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	// What its crew said since the user confirmed goes with it otherwise.
	if err := s.collectLastNews(ctx, hostID); err != nil {
		slog.Warn("collect the last reports from a sandbox", "sandbox", sandboxID, "err", err)
	}
	if d.chats != nil && !s.sandboxIsAsleep(h) {
		plan := planIn(ctx)
		if plan == nil {
			plan = newDeletionPlan()
			defer plan.release()
			ctx = plan.in(ctx)
		}
		if cli := s.hosts.ConnectedPeerClient(hostID); cli != nil {
			held, err := plan.hold(ctx, hostID, cli, d.leaving, true)
			if err != nil {
				return err
			}
			if held != nil {
				held.whole = d.chats
			}
		}
	}
	if d.yes != nil && peersIn(ctx)[hostID] == nil {
		if err := errUnlessAgreedToAll(*d.yes, s.previewBeyond(ctx, hostID, d.leaving)); err != nil {
			return err
		}
	}
	err := s.deleteAtProvider(ctx, h, d, pending, true)
	if errors.Is(err, errCopyChanged) {
		// Keep admission closed, but don't hold the lifecycle lock while
		// copying. Connecting takes the host manager's outer lock.
		*d.chats = s.copySandboxChats(ctx, h, d.leaving, false)
		err = s.deleteAtProvider(ctx, h, d, pending, false)
	}
	if err != nil {
		return err
	}
	// Once the provider has deleted it, the records must follow.
	ctx = context.WithoutCancel(ctx)
	for _, id := range d.leaving {
		if err := s.forgetThreadOf(ctx, hostID, id); err != nil {
			return err
		}
	}
	return s.dropSandboxKeepingChats(ctx, h, true)
}

var errCopyChanged = errors.New("the chats changed after the copy")

// Lock in the same order as a repair. Release the lifecycle lock before
// forgetting the host, which takes the host manager's outer lock.
func (s *Server) deleteAtProvider(ctx context.Context, h protocol.Host, d sandboxDeletion, pending uint64, canRefresh bool) error {
	id, provider := h.Sandbox.SandboxID, h.Sandbox.ProviderID
	defer s.sandboxLifecycleLocks.Lock(id)()
	state, err := s.sandboxProviderState(ctx, h)
	if isSandboxNotFound(err) {
		return nil
	}
	if errors.Is(err, sandbox.ErrOtherLogin) {
		return err
	}
	if d.chats != nil {
		if s.checkSandboxChats(ctx, d.chats, state) && canRefresh {
			return errCopyChanged
		}
		if pending != 0 {
			d.chats.WorkingUnknown = true
			d.chats.risk("pending", h.ID, pending)
		}
	}
	if err := d.check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Check every participant again before the first irreversible step.
	// Even while Nova is paused the files in a worktree can change.
	held := peersIn(ctx)[h.ID]
	if held != nil {
		check, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := held.check(check); err != nil {
			return err
		}
		if d.yes != nil {
			on, beyond := onAndBeyond(held.state.Goes)
			if err := errUnlessAgreedToAll(*d.yes, beyond); err != nil {
				return err
			}
			p := *d.yes
			p.Agreed = agreedWith(p, on.Losses)
			remove, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer stop()
			if err := held.remove(remove, p); err != nil {
				return err
			}
		}
	} else if d.chats != nil && d.chats.revisioned && state != sandbox.StateStopped {
		return errors.New("the sandbox disconnected before deletion, try again")
	} else if d.yes != nil && state != sandbox.StateStopped {
		if cli := s.hosts.ConnectedPeerClient(h.ID); cli != nil {
			if err := takeOffSandbox(context.WithoutCancel(ctx), cli, d.leaving, d.yes, 10*time.Second); err != nil {
				return err
			}
		}
	}
	ctx = context.WithoutCancel(ctx)
	var pendingDelete submittedDelete
	if held != nil {
		now := time.Now()
		pendingDelete = submittedDelete{HostID: h.ID, SandboxID: id, ProviderID: provider, Token: held.token,
			CheckAfter: now.Add(providerDeleteLimit), Until: now.Add(submittedLimit)}
		if err := pendingDelete.save(s); err != nil {
			return err
		}
		held.submitted = true
	}
	delCtx, cancel := context.WithTimeout(ctx, providerDeleteLimit)
	defer cancel()
	if err := s.sandboxes.Delete(delCtx, provider, id); err != nil && !isSandboxNotFound(err) {
		s.noteDeleteFailed(ctx, h, err)
		if held != nil {
			if delCtx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				pendingDelete.CheckAfter = time.Now()
				_ = pendingDelete.save(s)
			}
			s.watchSubmittedDelete(pendingDelete)
		}
		return err
	}
	if held != nil {
		_ = os.Remove(pendingDelete.path(s))
	}
	return nil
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
	err := s.destroyUnusedSandbox(ctx, h, made, block)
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
		if res, err := listSandboxThreads(listCtx, cli); err == nil {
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
//
// A subagent goes with the thread it works for. One that stays may have work
// there that isn't anywhere else.
func anyLeft(threads []protocol.Thread, leaving map[string]bool) bool {
	parents := make(map[string]string, len(threads))
	for _, th := range threads {
		parents[th.ID] = th.ParentThreadID
	}
	goes := func(id string) bool {
		for range len(threads) + 1 { // No further, should they go round in a circle.
			if id == "" || leaving[id] {
				return id != ""
			}
			id = parents[id]
		}
		return false
	}
	for _, th := range threads {
		if th.ID == "" || leaving[th.ID] || leaving[th.CaptainID] {
			continue
		}
		if sub := th.Subagent; sub != nil && sub.Status != protocol.SubagentStatusDraft && !goes(th.ID) { // An archived one keeps its folder.
			return true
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
func (s *Server) previewWithThreads(ctx context.Context, h protocol.Host, leaving []string) sandboxCopy {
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
	var names, agreements []string
	for _, v := range previews {
		names = append(names, fmt.Sprintf("%q", v.Name))
		agreements = append(agreements, v.AgreeID())
		if v.OnlyRemove {
			verb = "delete or remove"
		}
		yes, byID := p.AgreesTo(v)
		remove := slices.Contains(p.RemoveSandboxes, v.SandboxID)
		if !byID && remove && !v.OnlyRemove {
			ask = true // A yes to removal doesn't cover a change of login.
			continue
		}
		if err := errIfOldAnswer(v, !byID && p.DeleteSandbox, p.AllowHistoryLoss, p.Agreed...); err != nil {
			return err
		}
		if byID {
			ask = ask || !yes
			continue
		}
		switch {
		case !v.OnlyRemove:
			ask = ask || !p.DeleteSandbox || (v.MayLoseMessages() && !p.AllowHistoryLoss)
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
		fmt.Sprintf("Nothing was deleted: this would also %s the sandbox %s.", verb, strings.Join(names, ", ")),
		fmt.Sprintf("To confirm, include %q in agreed. The older deleteSandbox and allowHistoryLoss can't authorize stopping chats.", agreements), previews...)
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

// agreedWith is what the user agreed to, and the losses that this covers.
func agreedWith(p protocol.ThreadDeleteParams, covered []protocol.WorkLoss) []string {
	agreed := slices.Clone(p.Agreed)
	for _, l := range covered {
		agreed = append(agreed, l.ID)
	}
	return agreed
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
	if held := peersIn(ctx)[hostID]; held != nil {
		return s.deleteHeld(ctx, hostID, held, p)
	}
	plan := s.planRemoteDeletion(ctx, hostID, p.ID)
	host, isSandbox, isCaptain, with, last := plan.host, plan.isSandbox, plan.isCaptain, plan.with, plan.last

	if last {
		ids := slices.Concat(with, []string{p.ID})
		preview := s.previewWithThreads(ctx, host, ids)
		goes := protocol.ThreadDeletePreviewResult{Sandboxes: []protocol.SandboxDeletePreview{preview.SandboxDeletePreview}}
		if !preview.OnlyRemove {
			goes.Add(s.previewBeyond(ctx, hostID, ids))
		}
		if err := errUnlessAgreedToAll(p, goes); err != nil {
			return nil, err
		}
		if preview.OnlyRemove {
			if err := s.removeSandboxOfOtherLogin(ctx, host, ids...); err != nil {
				return nil, err
			}
			return protocol.OKResult{OK: true}, nil
		}
		err := s.destroySandbox(ctx, host, sandboxDeletion{
			leaving: ids, chats: &preview, yes: &p,
			check: func() error { return errUnlessConfirmed(p, preview.SandboxDeletePreview) },
		})
		if err != nil {
			return nil, fmt.Errorf("the sandbox %q could not be deleted: %w", preview.Name, err)
		}
		return protocol.OKResult{OK: true}, nil
	}

	if yes, _ := p.AgreesTo(protocol.SandboxDeletePreview{SandboxID: sandboxIDOf(host)}); yes {
		// The user agreed to lose all that is on the sandbox. This isn't the last of
		// the threads there that they are deleting.
		var all protocol.ThreadDeletePreviewResult
		err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: slices.Concat(with, []string{p.ID})}, &all)
		if err != nil && !protocol.UnknownMethod(err) {
			return nil, err
		}
		on, _ := onAndBeyond(all)
		p.Agreed = agreedWith(p, on.Losses)
	}
	if isSandbox && isCaptain {
		// The Captain and its crew also go together when the sandbox stays.
		group := newDeletionPlan()
		defer group.release()
		ctx = group.in(ctx)
		goes, err := s.previewThere(ctx, hostID, goingOn{threads: []string{p.ID}})
		if err != nil {
			return nil, err
		}
		if err := errUnlessAgreedToAll(p, goes); err != nil {
			return nil, err
		}
		if held := group.peers[hostID]; held != nil {
			if err := group.check(ctx); err != nil {
				return nil, err
			}
			return s.deleteHeld(ctx, hostID, held, p)
		}
		// A peer without reservations still deletes one at a time.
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
//
// yes is what the user agreed to if the sandbox itself goes, with all that is on
// it. The error is a refusal to take something on a further machine that they
// weren't asked about. Other failures don't count. Without yes the machine
// stays, and so do the threads with work that isn't anywhere else.
func takeOffSandbox(ctx context.Context, cli *client.Client, ids []string, yes *protocol.ThreadDeleteParams, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	refused := make(chan error, 1)
	go func() {
		defer cancel()
		for _, id := range ids {
			if yes == nil {
				// An older Nova would delete the folders of subagents unasked.
				var goes protocol.ThreadDeletePreviewResult
				if cli.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{id}}, &goes) == nil {
					_, _ = cli.ThreadDelete(ctx, id)
				}
			} else if err := deleteOnLeavingSandbox(ctx, cli, id, *yes); err != nil {
				refused <- err
				return
			}
		}
	}()
	<-ctx.Done()
	select {
	case err := <-refused:
		return err
	default:
		return nil
	}
}

func deleteOnLeavingSandbox(ctx context.Context, cli *client.Client, id string, p protocol.ThreadDeleteParams) error {
	for range 3 { // Work can be added on the sandbox in the meantime.
		_, err := cli.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: id, Agreed: p.Agreed})
		on, beyond := onAndBeyond(protocol.ThreadDeletePreviewResult{Losses: protocol.WorkLossesToConfirm(err), Sandboxes: protocol.SandboxDeletesToConfirm(err)})
		if err := errUnlessAgreedToAll(p, beyond); err != nil {
			return err
		}
		if len(on.Losses) == 0 {
			return nil
		}
		p.Agreed = agreedWith(p, on.Losses)
	}
	return nil
}

// goesWith reports whether a sandbox goes once the subagents in leaving do.
func (s *Server) goesWith(ctx context.Context, host protocol.Host, leaving map[string]bool) bool {
	return isEphemeralSandboxHost(host) && !anyLeft(s.threadsOnHost(ctx, host.ID), leaving) && !s.otherCrewOn(ctx, host.ID, "", true)
}
