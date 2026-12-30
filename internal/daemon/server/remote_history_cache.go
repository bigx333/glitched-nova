package server

import (
	"cmp"
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	remoteHistoryCacheDefaultLimit = 200
	remoteHistoryMaxBackfillMsgs   = 2000
	remoteHistorySyncDebounce      = 150 * time.Millisecond
	remoteHistoryFetchConcurrency  = 4
)

// remoteHistorySyncKey has the host, so that one that only says it has a thread
// doesn't take the place of the one that does.
type remoteHistorySyncKey struct{ hostID, threadID string }

type remoteHistorySyncState struct{ dirty bool }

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
	return client.IsTransportOrUnavailableError(err)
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

	sem := make(chan struct{}, remoteHistoryFetchConcurrency)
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
			s.fetchAndCacheRemoteThreadHistory(snapCtx, hostID, cli, tid, true)
		}()
	}
	wg.Wait()
}

// historyCopied reports whether the hub has all of a chat that it keeps.
func historyCopied(st store.RemoteThreadHistorySyncState) bool {
	return !st.RemoteHasMore || st.MessageCount >= remoteHistoryMaxBackfillMsgs && st.GapMsgID == ""
}

func (s *Server) fetchAndCacheRemoteThreadHistory(ctx context.Context, hostID string, cli *client.Client, threadID string, backfillOlder bool) {
	if s.store == nil || cli == nil || hostID == "" || threadID == "" || ctx.Err() != nil {
		return
	}
	params := protocol.MessageListParams{
		ThreadID: threadID,
		Limit:    remoteHistoryCacheDefaultLimit,
		SinceSeq: s.store.GetRemoteThreadReplicaHighSeq(ctx, threadID),
	}
	res, err := cli.MessageList(ctx, params)
	if err != nil || res == nil {
		return
	}
	_ = s.store.UpsertRemoteThreadHistoryCache(ctx, hostID, params, *res)

	if !backfillOlder || ctx.Err() != nil {
		return
	}
	// Backfill older pages while connected until the thread's full history
	// (up to remoteHistoryMaxBackfillMsgs) is replicated on the hub, gaps first.
	for ctx.Err() == nil {
		syncSt := s.store.GetRemoteThreadHistorySyncState(ctx, threadID)
		from := cmp.Or(syncSt.GapMsgID, syncSt.OldestMsgID)
		if historyCopied(syncSt) || from == "" {
			return
		}
		pageParams := protocol.MessageListParams{
			ThreadID: threadID,
			BeforeID: from,
			Limit:    remoteHistoryCacheDefaultLimit,
		}
		older, oerr := cli.MessageList(ctx, pageParams)
		if oerr != nil || older == nil {
			return
		}
		_ = s.store.UpsertRemoteThreadHistoryCache(ctx, hostID, pageParams, *older)
		if now := s.store.GetRemoteThreadHistorySyncState(ctx, threadID); now.GapMsgID == syncSt.GapMsgID && now.OldestMsgID == syncSt.OldestMsgID {
			return // A newer read came first, so this page was not stored. The next sync goes on.
		}
	}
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
	if existing, ok := s.remoteHistorySync[key]; ok {
		existing.dirty = true
		s.remoteHistorySyncMu.Unlock()
		return
	}
	st := &remoteHistorySyncState{}
	s.remoteHistorySync[key] = st
	s.remoteHistorySyncMu.Unlock()

	s.goCleanup(func() {
		bg := s.backgroundContext()
		for {
			timer := time.NewTimer(remoteHistorySyncDebounce)
			select {
			case <-bg.Done():
				timer.Stop()
				s.remoteHistorySyncMu.Lock()
				delete(s.remoteHistorySync, key)
				s.remoteHistorySyncMu.Unlock()
				return
			case <-timer.C:
			}

			s.remoteHistorySyncMu.Lock()
			st.dirty = false
			s.remoteHistorySyncMu.Unlock()

			if cli := s.hosts.ConnectedPeerClient(hostID); cli != nil {
				syncCtx, cancel := context.WithTimeout(bg, 5*time.Second)
				// The thread itself too: nobody can ask for its title or todos
				// once the sandbox is gone.
				owner := ""
				if th, err := cli.ThreadGet(syncCtx, threadID); err != nil || th == nil {
					owner, _ = s.threadOnRecord(syncCtx, threadID)
				} else if s.takeRemoteThread(th, hostID) {
					owner = hostID
					_ = s.store.UpsertRemoteThreadReplicaMeta(syncCtx, hostID, *th)
				}
				if owner == hostID {
					s.fetchAndCacheRemoteThreadHistory(syncCtx, hostID, cli, threadID, false)
				}
				cancel()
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
// It never wakes a sleeping VM and never resets sandbox idle timers.
func (s *Server) scheduleRemoteHistoryWarm(hostID string, threads []protocol.Thread) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || len(threads) == 0 || s.store == nil || s.hosts == nil || !s.isRemoteHost(hostID) {
		return
	}
	if s.hosts.ConnectedPeerClient(hostID) == nil {
		return
	}
	snapshot := make([]protocol.Thread, len(threads))
	copy(snapshot, threads)

	s.goCleanup(func() {
		bg := s.backgroundContext()
		if bg.Err() != nil {
			return
		}
		cli := s.hosts.ConnectedPeerClient(hostID)
		if cli == nil {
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

		sem := make(chan struct{}, 2)
		var wg sync.WaitGroup
	warmLoop:
		for _, tid := range todo {
			if warmCtx.Err() != nil {
				break
			}
			cliNow := s.hosts.ConnectedPeerClient(hostID)
			if cliNow == nil {
				break
			}
			select {
			case sem <- struct{}{}:
			case <-warmCtx.Done():
				break warmLoop
			}
			wg.Add(1)
			go func(threadID string, c *client.Client) {
				defer wg.Done()
				defer func() { <-sem }()
				s.fetchAndCacheRemoteThreadHistory(warmCtx, hostID, c, threadID, true)
			}(tid, cliNow)
		}
		wg.Wait()
	})
}
