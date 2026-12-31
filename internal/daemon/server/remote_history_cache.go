package server

import (
	"cmp"
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	remoteHistoryCacheDefaultLimit   = 200
	remoteHistoryMaxBackfillMsgs     = 2000
	remoteHistorySyncDebounce        = 150 * time.Millisecond
	remoteHistoryFetchConcurrency    = 4
	remoteHistorySnapshotConcurrency = 2
	defaultRemoteHistoryPageTimeout  = 5 * time.Second
	remoteHistoryWarmMaxOlderPages   = 2
	remoteHistoryWarmPagePause       = 50 * time.Millisecond
	remoteHistoryBackoff             = 30 * time.Second
)

// remoteHistorySyncKey has the host, so that one that only says it has a thread
// doesn't take the place of the one that does.
type remoteHistorySyncKey struct{ hostID, threadID string }

type remoteHistorySyncState struct{ dirty bool }

// remoteHistoryHostState serializes background history sync/warm traffic per
// remote host so background backfill cannot saturate a shared peer WebSocket.
type remoteHistoryHostState struct {
	sem          chan struct{}
	warming      bool
	backoffUntil time.Time
	back         chan struct{} // closed when the host is back, which ends the backoff
}

type remoteHistoryFetchOptions struct {
	backfillOlder bool
	maxOlderPages int // <= 0 means unlimited (up to remoteHistoryMaxBackfillMsgs)
	pagePause     time.Duration
	pageTimeout   time.Duration
}

func (s *Server) remoteHistoryHostLocked(hostID string) *remoteHistoryHostState {
	if s.remoteHistoryHosts == nil {
		s.remoteHistoryHosts = make(map[string]*remoteHistoryHostState)
	}
	hs, ok := s.remoteHistoryHosts[hostID]
	if !ok {
		hs = &remoteHistoryHostState{sem: make(chan struct{}, 1), back: make(chan struct{})}
		s.remoteHistoryHosts[hostID] = hs
	}
	return hs
}

// endRemoteHistoryBackoff has the copies of a host that is back go on at once.
func (s *Server) endRemoteHistoryBackoff(hostID string) {
	s.remoteHistorySyncMu.Lock()
	defer s.remoteHistorySyncMu.Unlock()
	if hs := s.remoteHistoryHosts[hostID]; hs != nil {
		hs.backoffUntil = time.Time{}
		close(hs.back)
		hs.back = make(chan struct{})
	}
}

// pauseRemoteHistory is for a copy that failed. back is hs.back from when it
// started: if the host came back since, the failure says nothing about it now.
func (s *Server) pauseRemoteHistory(hs *remoteHistoryHostState, back chan struct{}) {
	s.remoteHistorySyncMu.Lock()
	defer s.remoteHistorySyncMu.Unlock()
	if hs.back == back {
		hs.backoffUntil = time.Now().Add(remoteHistoryBackoff)
	}
}

func (s *Server) remoteHistoryPageTimeoutOrDefault() time.Duration {
	if s.remoteHistoryPageTimeout > 0 {
		return s.remoteHistoryPageTimeout
	}
	return defaultRemoteHistoryPageTimeout
}

func (s *Server) backgroundContext() context.Context {
	s.mu.RLock()
	ctx := s.bgCtx
	s.mu.RUnlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

// shouldFallbackToRemoteHistoryCache reports whether a remote message.list error
// represents an unavailable/sleeping/offline peer rather than a semantic rejection
// (such as invalid params, forbidden, or not found).
func shouldFallbackToRemoteHistoryCache(err error) bool {
	_, repaired := errors.AsType[*notAnsweringError](err)
	return repaired || client.IsTransportOrUnavailableError(err)
}

// cacheRemoteThreadHistories snapshots message histories for threads on hostID
// using an already-connected peer client. It never wakes sleeping VMs and never
// triggers OnProxyActivity, so it cannot reset sandbox idle timers.
func (s *Server) cacheRemoteThreadHistories(ctx context.Context, hostID string, cli *client.Client, threads []protocol.Thread) {
	if s.store == nil || cli == nil || hostID == "" || len(threads) == 0 {
		return
	}
	candidates := make([]protocol.Thread, 0, len(threads))
	for _, th := range threads {
		if strings.TrimSpace(th.ID) == "" {
			continue
		}
		if !s.rememberRemoteThreadInfo(th, hostID) {
			continue
		}
		_ = s.store.UpsertRemoteThreadReplicaMeta(ctx, hostID, th)
		candidates = append(candidates, th)
	}
	if len(candidates) == 0 {
		return
	}
	// Prioritize non-archived threads and most recently updated first.
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Archived != candidates[j].Archived {
			return !candidates[i].Archived
		}
		return candidates[i].UpdatedAt.After(candidates[j].UpdatedAt)
	})

	snapCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	sem := make(chan struct{}, remoteHistorySnapshotConcurrency)
	var wg sync.WaitGroup
snapLoop:
	for _, th := range candidates {
		tid := th.ID
		select {
		case sem <- struct{}{}:
		case <-snapCtx.Done():
			break snapLoop
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			_ = s.fetchAndCacheRemoteThreadHistory(snapCtx, hostID, cli, tid, remoteHistoryFetchOptions{
				backfillOlder: true,
				pageTimeout:   s.remoteHistoryPageTimeoutOrDefault(),
			})
		}()
	}
	wg.Wait()
}

// historyCopied reports whether the hub has all of a chat that it keeps.
func historyCopied(st store.RemoteThreadHistorySyncState) bool {
	return !st.RemoteHasMore || st.MessageCount >= remoteHistoryMaxBackfillMsgs && st.GapMsgID == ""
}

func (s *Server) fetchAndCacheRemoteThreadHistory(ctx context.Context, hostID string, cli *client.Client, threadID string, opts remoteHistoryFetchOptions) error {
	if s.store == nil || cli == nil || hostID == "" || threadID == "" {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	pageTimeout := opts.pageTimeout
	if pageTimeout <= 0 {
		pageTimeout = s.remoteHistoryPageTimeoutOrDefault()
	}
	callMessageList := func(params protocol.MessageListParams) (*protocol.MessageListResult, error) {
		pageCtx, cancel := context.WithTimeout(ctx, pageTimeout)
		defer cancel()
		return cli.MessageList(pageCtx, params)
	}

	params := protocol.MessageListParams{
		ThreadID: threadID,
		Limit:    remoteHistoryCacheDefaultLimit,
		SinceSeq: s.store.GetRemoteThreadReplicaHighSeq(ctx, threadID),
	}
	res, err := callMessageList(params)
	if err != nil {
		return err
	}
	if res == nil {
		return nil
	}
	_ = s.store.UpsertRemoteThreadHistoryCache(ctx, hostID, params, *res)

	if !opts.backfillOlder || ctx.Err() != nil {
		return ctx.Err()
	}
	// Backfill older pages while connected until the thread's full history
	// (up to remoteHistoryMaxBackfillMsgs) is replicated on the hub, gaps first.
	for pages := 0; ctx.Err() == nil; pages++ {
		if opts.maxOlderPages > 0 && pages >= opts.maxOlderPages {
			return nil
		}
		syncSt := s.store.GetRemoteThreadHistorySyncState(ctx, threadID)
		from := cmp.Or(syncSt.GapMsgID, syncSt.OldestMsgID)
		if historyCopied(syncSt) || from == "" {
			return nil
		}
		if opts.pagePause > 0 {
			timer := time.NewTimer(opts.pagePause)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		pageParams := protocol.MessageListParams{
			ThreadID: threadID,
			BeforeID: from,
			Limit:    remoteHistoryCacheDefaultLimit,
		}
		older, oerr := callMessageList(pageParams)
		if oerr != nil {
			return oerr
		}
		if older == nil {
			return nil
		}
		_ = s.store.UpsertRemoteThreadHistoryCache(ctx, hostID, pageParams, *older)
		if now := s.store.GetRemoteThreadHistorySyncState(ctx, threadID); now.GapMsgID == syncSt.GapMsgID && now.OldestMsgID == syncSt.OldestMsgID {
			return nil // A newer read came first, so this page was not stored. The next sync goes on.
		}
	}
	return ctx.Err()
}

// scheduleRemoteHistorySync coalesces and debounces background history caching
// after remote message mutations or completed turns. Uses ConnectedPeerClient
// directly so it never wakes a sleeping VM or resets sandbox idle timers.
func (s *Server) scheduleRemoteHistorySync(hostID, threadID string) {
	hostID = strings.TrimSpace(hostID)
	threadID = strings.TrimSpace(threadID)
	if hostID == "" || threadID == "" || s.store == nil || s.hosts == nil || !s.isRemoteHost(hostID) {
		return
	}
	if s.hosts.ConnectedPeerClient(hostID) == nil {
		return
	}

	key := remoteHistorySyncKey{hostID, threadID}
	s.remoteHistorySyncMu.Lock()
	hs := s.remoteHistoryHostLocked(hostID)
	if existing, ok := s.remoteHistorySync[key]; ok {
		existing.dirty = true
		s.remoteHistorySyncMu.Unlock()
		return
	}
	st := &remoteHistorySyncState{}
	s.remoteHistorySync[key] = st
	hostSem := hs.sem
	s.remoteHistorySyncMu.Unlock()

	s.goCleanup(func() {
		bg := s.backgroundContext()
		for {
			wait := remoteHistorySyncDebounce
			s.remoteHistorySyncMu.Lock()
			if rem := time.Until(hs.backoffUntil); rem > wait {
				wait = rem
			}
			back := hs.back
			s.remoteHistorySyncMu.Unlock()

			timer := time.NewTimer(wait)
			select {
			case <-bg.Done():
				timer.Stop()
				s.remoteHistorySyncMu.Lock()
				delete(s.remoteHistorySync, key)
				s.remoteHistorySyncMu.Unlock()
				return
			case <-back:
				timer.Stop()
			case <-timer.C:
			}

			// Acquire the per-host semaphore before starting the RPC timeout
			// budget so a concurrent warm pass cannot starve this sync.
			select {
			case hostSem <- struct{}{}:
			case <-bg.Done():
				s.remoteHistorySyncMu.Lock()
				delete(s.remoteHistorySync, key)
				s.remoteHistorySyncMu.Unlock()
				return
			}

			s.remoteHistorySyncMu.Lock()
			inBackoff := time.Now().Before(hs.backoffUntil)
			back = hs.back
			if !inBackoff {
				st.dirty = false
			}
			s.remoteHistorySyncMu.Unlock()

			if inBackoff {
				<-hostSem
				if s.hosts.ConnectedPeerClient(hostID) == nil {
					s.remoteHistorySyncMu.Lock()
					delete(s.remoteHistorySync, key)
					s.remoteHistorySyncMu.Unlock()
					return
				}
				continue
			}

			var syncErr error
			cli := s.hosts.ConnectedPeerClient(hostID)
			if cli != nil {
				pageTimeout := s.remoteHistoryPageTimeoutOrDefault()
				syncCtx, cancel := context.WithTimeout(bg, pageTimeout)
				// The thread itself too: nobody can ask for its title or todos
				// once the sandbox is gone.
				owner := ""
				th, err := cli.ThreadGet(syncCtx, threadID)
				if err != nil {
					syncErr = err
					if !client.IsTransportOrUnavailableError(err) {
						owner, _ = s.threadOnRecord(syncCtx, threadID)
					}
				} else if th == nil {
					owner, _ = s.threadOnRecord(syncCtx, threadID)
				} else if s.takeRemoteThread(th, hostID) {
					owner = hostID
					_ = s.store.UpsertRemoteThreadReplicaMeta(syncCtx, hostID, *th)
				}
				if owner == hostID {
					if ferr := s.fetchAndCacheRemoteThreadHistory(syncCtx, hostID, cli, threadID, remoteHistoryFetchOptions{
						backfillOlder: false,
						pageTimeout:   pageTimeout,
					}); ferr != nil {
						syncErr = ferr
					} else if th != nil && th.LastRunStatus == "" && !th.AtWork() {
						// From an older novad. Only the chat says how its run ended, see threadFacts.
						s.engine.EmitHint(syncCtx, protocol.TableThreads, protocol.HintUpdate, threadID, protocol.HintScopes{HostID: hostID, ThreadID: threadID})
					}
				}
				cancel()
			}

			backoffErr := client.IsTransportOrUnavailableError(syncErr)
			if backoffErr {
				// Publish backoff before releasing hostSem so queued warm/sync
				// workers immediately see it on admission.
				s.pauseRemoteHistory(hs, back)
			}
			<-hostSem

			if backoffErr {
				if s.hosts.ConnectedPeerClient(hostID) == nil {
					s.remoteHistorySyncMu.Lock()
					delete(s.remoteHistorySync, key)
					s.remoteHistorySyncMu.Unlock()
					return
				}
				continue
			}

			s.remoteHistorySyncMu.Lock()
			if !st.dirty {
				delete(s.remoteHistorySync, key)
				s.remoteHistorySyncMu.Unlock()
				return
			}
			s.remoteHistorySyncMu.Unlock()
		}
	})
}

// scheduleRemoteHistoryWarm opportunistically populates the local SQLite cache
// for uncached or stale remote threads observed on an already-connected host.
// It runs at most one serialized warm pass per host, caps backfill pages per
// pass with brief inter-page pauses, and backs off on timeout/transport errors
// so background caching cannot saturate the shared peer WebSocket.
func (s *Server) scheduleRemoteHistoryWarm(hostID string, threads []protocol.Thread) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || len(threads) == 0 || s.store == nil || s.hosts == nil || !s.isRemoteHost(hostID) {
		return
	}
	if s.hosts.ConnectedPeerClient(hostID) == nil {
		return
	}

	now := time.Now()
	s.remoteHistorySyncMu.Lock()
	hs := s.remoteHistoryHostLocked(hostID)
	if hs.warming || now.Before(hs.backoffUntil) {
		s.remoteHistorySyncMu.Unlock()
		return
	}
	hs.warming = true
	hostSem := hs.sem
	s.remoteHistorySyncMu.Unlock()

	snapshot := make([]protocol.Thread, len(threads))
	copy(snapshot, threads)

	s.goCleanup(func() {
		defer func() {
			s.remoteHistorySyncMu.Lock()
			hs.warming = false
			s.remoteHistorySyncMu.Unlock()
		}()

		bg := s.backgroundContext()
		if bg.Err() != nil {
			return
		}
		if s.hosts.ConnectedPeerClient(hostID) == nil {
			return
		}
		warmCtx, cancel := context.WithTimeout(bg, 15*time.Second)
		defer cancel()

		statusByID, err := s.store.ListRemoteThreadHistoryCacheStatus(warmCtx, hostID)
		if err != nil {
			return
		}

		// Warm non-archived threads first, most recently updated first.
		sort.SliceStable(snapshot, func(i, j int) bool {
			if snapshot[i].Archived != snapshot[j].Archived {
				return !snapshot[i].Archived
			}
			return snapshot[i].UpdatedAt.After(snapshot[j].UpdatedAt)
		})

		var todo []string
		for _, th := range snapshot {
			tid := strings.TrimSpace(th.ID)
			if tid == "" || th.AtWork() || !s.rememberRemoteThread(tid, hostID) {
				continue
			}
			if prev, ok := statusByID[tid]; ok {
				if historyCopied(prev) && !th.UpdatedAt.After(prev.SyncedAt) {
					continue
				}
			}
			s.remoteHistorySyncMu.Lock()
			_, inFlight := s.remoteHistorySync[remoteHistorySyncKey{hostID, tid}]
			if !inFlight {
				s.remoteHistorySync[remoteHistorySyncKey{hostID, tid}] = &remoteHistorySyncState{}
			}
			s.remoteHistorySyncMu.Unlock()
			if inFlight {
				continue
			}
			todo = append(todo, tid)
		}
		if len(todo) == 0 {
			return
		}

		defer func() {
			var resync []string
			s.remoteHistorySyncMu.Lock()
			for _, tid := range todo {
				if st, ok := s.remoteHistorySync[remoteHistorySyncKey{hostID, tid}]; ok {
					dirty := st.dirty
					delete(s.remoteHistorySync, remoteHistorySyncKey{hostID, tid})
					if dirty {
						resync = append(resync, tid)
					}
				}
			}
			s.remoteHistorySyncMu.Unlock()
			for _, tid := range resync {
				s.scheduleRemoteHistorySync(hostID, tid)
			}
		}()

		for i, tid := range todo {
			if warmCtx.Err() != nil {
				break
			}
			s.remoteHistorySyncMu.Lock()
			back := hs.back
			s.remoteHistorySyncMu.Unlock()
			cliNow := s.hosts.ConnectedPeerClient(hostID)
			if cliNow == nil {
				break
			}
			if i > 0 && remoteHistoryWarmPagePause > 0 {
				timer := time.NewTimer(remoteHistoryWarmPagePause)
				select {
				case <-warmCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			select {
			case hostSem <- struct{}{}:
			case <-warmCtx.Done():
				return
			}
			s.remoteHistorySyncMu.Lock()
			inBackoff := time.Now().Before(hs.backoffUntil)
			s.remoteHistorySyncMu.Unlock()
			if inBackoff {
				<-hostSem
				break
			}
			ferr := s.fetchAndCacheRemoteThreadHistory(warmCtx, hostID, cliNow, tid, remoteHistoryFetchOptions{
				backfillOlder: true,
				maxOlderPages: remoteHistoryWarmMaxOlderPages,
				pagePause:     remoteHistoryWarmPagePause,
				pageTimeout:   s.remoteHistoryPageTimeoutOrDefault(),
			})
			backoffErr := client.IsTransportOrUnavailableError(ferr)
			if backoffErr {
				// Publish backoff before releasing hostSem so waiting sync/warm
				// workers immediately see it on admission.
				s.pauseRemoteHistory(hs, back)
			}
			<-hostSem
			if backoffErr {
				break
			}
		}
	})
}
