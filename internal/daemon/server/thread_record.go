package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The first machine that the hub saw a thread on, or made it on, is on record for
// it. What another one says about the same thread later changes nothing: machines
// are trusted only with their own threads. A thread that really moves gets a new
// ID. Only a fork that the hub made takes over, once its original is deleted.
// s.remoteThreads is a copy of the record. s.threadRoutes has the hosts that only
// know the way to a thread that isn't on record.

// rememberRemoteThread puts hostID on record for a thread that it says it has. It
// reports false if another machine is.
func (s *Server) rememberRemoteThread(threadID, hostID string) bool {
	return s.rememberRemoteThreadInfo(protocol.Thread{ID: threadID}, hostID)
}

func (s *Server) rememberRemoteThreadInfo(th protocol.Thread, hostID string) bool {
	if th.ID == "" || !s.isRemoteHost(hostID) {
		return true
	}
	s.remoteIndexMu.RLock()
	known := s.remoteThreads[th.ID] == hostID
	s.remoteIndexMu.RUnlock()
	if !known {
		s.threadRecordMu.Lock()
		defer s.threadRecordMu.Unlock()
		if len(s.disputed(th.ID)) > 0 {
			return false // Until findThread finds one owner.
		}
		ctx, cancel := context.WithTimeout(s.backgroundContext(), 5*time.Second)
		defer cancel()
		if owner, err := s.threadOnRecord(ctx, th.ID); err != nil || owner != "" && owner != hostID {
			return false
		}
		if owner, err := s.store.RecordThreadHost(ctx, th.ID, hostID); err != nil || owner != hostID {
			return false
		}
	}
	s.remoteIndexMu.Lock()
	defer s.remoteIndexMu.Unlock()
	if known && s.remoteThreads[th.ID] != hostID {
		return false // Another took over meanwhile.
	}
	s.remoteThreads[th.ID] = hostID
	// Some proxy replies only include the fields changed by the RPC.
	prev, had := s.remoteThreadMeta[th.ID]
	if th.Kind == "" && strings.TrimSpace(th.Title) == "" && th.UpdatedAt.IsZero() {
		if !had {
			return true
		}
		th = prev
	}
	th.Kind = cmp.Or(th.Kind, prev.Kind)
	if strings.TrimSpace(th.Title) == "" {
		th.Title = prev.Title
	}
	th.HostID = hostID
	s.remoteThreadMeta[th.ID] = th
	return true
}

// ownThread reports whether a host that answered with th runs it itself.
func ownThread(th protocol.Thread, hostID string) bool {
	at := cmp.Or(th.HostID, hosts.LocalHostIDAlias)
	return at == hosts.LocalHostIDAlias || at == hostID
}

// takeRemoteThread is for a thread as hostID answered it. It is put on record if
// it runs there.
func (s *Server) takeRemoteThread(th *protocol.Thread, hostID string) bool {
	own := ownThread(*th, hostID)
	th.HostID = hostID
	return own && s.rememberRemoteThreadInfo(*th, hostID)
}

// threadOnRecord returns the machine that the hub's own records have a thread of
// another machine on, or "".
func (s *Server) threadOnRecord(ctx context.Context, threadID string) (string, error) {
	if hostID, err := s.crewOnRecord(ctx, threadID); err != nil || hostID != "" {
		return hostID, err
	}
	return s.store.RecordedThreadHost(ctx, threadID)
}

// crewOnRecord is threadOnRecord for Captains and their crew only.
func (s *Server) crewOnRecord(ctx context.Context, threadID string) (string, error) {
	if link, err := s.store.CrewLink(ctx, threadID); err == nil {
		return link.HostID, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if captain, err := s.store.RemoteCaptain(ctx, threadID); err == nil {
		return captain.HostID, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	return "", nil
}

type hostThreads struct {
	hostID     string
	remembered bool // The machine didn't answer. These are from its last answers.
	protocol.ThreadListResult
}

const defaultThreadsElsewhereTimeout = 5 * time.Second

// threadsElsewhere asks the connected machines for the threads that they run.
// Each remote host is queried concurrently with a bounded timeout so a single
// slow or wedged peer cannot stall captain.list or thread.list. One that doesn't
// answer keeps the threads that it had: clients take the list for all there is.
func (s *Server) threadsElsewhere(ctx context.Context, p protocol.ThreadListParams) []hostThreads {
	p.HostID = hosts.LocalHostIDAlias
	remotes := s.onlineRemoteHosts(ctx)
	if len(remotes) == 0 {
		return nil
	}
	timeout := s.threadsElsewhereTimeout
	if timeout <= 0 {
		timeout = defaultThreadsElsewhereTimeout
	}

	results := make([]hostThreads, len(remotes))
	ok := make([]bool, len(remotes))
	var wg sync.WaitGroup
	for i, h := range remotes {
		wg.Go(func() {
			callCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			l := hostThreads{hostID: h.ID}
			if err := s.proxyTypedRPC(callCtx, h.ID, protocol.MethodThreadList, p, &l.ThreadListResult); err != nil {
				if !client.IsTransportOrUnavailableError(err) {
					return
				}
				l.ThreadListResult, l.remembered = s.rememberedThreads(ctx, h.ID, p), true
			}
			for j := range l.Threads {
				th := &l.Threads[j]
				th.HostID, th.Kind = h.ID, cmp.Or(th.Kind, p.Kind)
			}
			results[i] = l
			ok[i] = true
		})
	}
	wg.Wait()

	var lists []hostThreads
	on := map[string][]string{}
	for i, l := range results {
		if !ok[i] {
			continue
		}
		if !l.remembered {
			for _, th := range l.Threads {
				on[th.ID] = append(on[th.ID], l.hostID)
			}
		}
		lists = append(lists, l)
	}
	listed := map[string]bool{}
	for i := range lists {
		if l := &lists[i]; !l.remembered {
			s.ownThreads(ctx, l, on)
			for _, th := range l.Threads {
				listed[th.ID] = true
			}
		}
	}
	for i := range lists {
		if l := &lists[i]; l.remembered { // Another machine may have one of them by now.
			had := len(l.Threads)
			l.Threads = slices.DeleteFunc(l.Threads, func(th protocol.Thread) bool { return listed[th.ID] })
			l.Total -= had - len(l.Threads)
		}
	}
	return lists
}

// rememberedThreads answers a list of hostID's threads with what the hub has of
// them, newest first.
func (s *Server) rememberedThreads(ctx context.Context, hostID string, p protocol.ThreadListParams) protocol.ThreadListResult {
	threads, _ := s.store.ListRemoteThreadReplicas(ctx, hostID)
	threads = slices.DeleteFunc(threads, func(th protocol.Thread) bool { return !matchesThreadListParams(th, p) })
	slices.SortStableFunc(threads, func(a, b protocol.Thread) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	res := protocol.ThreadListResult{Threads: threads, Total: len(threads)}
	res.Threads = res.Threads[min(max(p.Offset, 0), len(threads)):]
	if p.Limit > 0 && len(res.Threads) > p.Limit {
		res.Threads = res.Threads[:p.Limit]
	}
	return res
}

// ownThreads drops the threads that a machine lists but another is on record for, and stores the others. on has the machines that list each thread now: if several
// do and none is on record, none gets there by being first. Such a thread stays
// in the list, and opening it says why it can't be used.
func (s *Server) ownThreads(ctx context.Context, l *hostThreads, on map[string][]string) {
	listed := len(l.Threads)
	l.Threads = slices.DeleteFunc(l.Threads, func(th protocol.Thread) bool {
		if len(on[th.ID]) > 1 {
			s.dispute(ctx, th.ID, on[th.ID])
		}
		if len(s.disputed(th.ID)) > 0 {
			return false
		}
		if !s.rememberRemoteThreadInfo(th, l.hostID) && !(s.passToFork(ctx, th.ID, l.hostID) && s.rememberRemoteThreadInfo(th, l.hostID)) {
			return true
		}
		_ = s.store.UpsertRemoteThreadReplicaMeta(ctx, l.hostID, th)
		return false
	})
	l.Total -= listed - len(l.Threads)
}

// passToFork is only for a thread that hostID has just listed.
func (s *Server) passToFork(ctx context.Context, threadID, hostID string) bool {
	s.threadRecordMu.Lock()
	defer s.threadRecordMu.Unlock()
	if owner, err := s.crewOnRecord(ctx, threadID); err != nil || owner != "" {
		return false
	}
	passed, err := s.store.PassToFork(ctx, threadID, hostID)
	return err == nil && passed
}

// findThread asks the connected machines for a thread that isn't on record. If
// two have it, the hub can't tell whose it is: it returns "", and refuseDisputed
// says why.
func (s *Server) findThread(ctx context.Context, threadID string) string {
	var asked, passed []protocol.Host
	route := client.RouteOf(ctx)
	for _, h := range s.onlineRemoteHosts(ctx) {
		if slices.Contains(route.Passed, h.ID) {
			passed = append(passed, h)
		} else {
			asked = append(asked, h)
		}
	}
	for _, group := range [][]protocol.Host{asked, passed} {
		found := make([]*protocol.Thread, len(group))
		var wg sync.WaitGroup
		for i, h := range group {
			wg.Go(func() {
				cli, err := s.hosts.PeerClient(ctx, h.ID)
				if err != nil || cli == nil {
					return
				}
				asking, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				if th, err := cli.ThreadGet(asking, threadID); err == nil && th != nil && th.ID == threadID {
					found[i] = th
				}
			})
		}
		wg.Wait()
		s.remoteIndexMu.Lock()
		delete(s.disputedThreads, threadID)
		s.remoteIndexMu.Unlock()
		var has []int
		way := ""
		for i, th := range found {
			if th == nil {
				continue
			}
			if ownThread(*th, group[i].ID) {
				has = append(has, i)
			} else {
				way = cmp.Or(way, group[i].ID)
			}
		}
		switch {
		case len(has) == 1:
			hostID := group[has[0]].ID
			if !s.rememberRemoteThreadInfo(*found[has[0]], hostID) {
				hostID, _ = s.threadOnRecord(ctx, threadID) // Since just now.
				return s.unlessPassed(ctx, hostID)
			}
			return hostID
		case len(has) > 1:
			var on []string
			for _, i := range has {
				on = append(on, group[i].ID)
			}
			return s.dispute(ctx, threadID, on)
		case way != "":
			if owner, err := s.threadOnRecord(ctx, threadID); err != nil || owner != "" {
				return s.unlessPassed(ctx, owner)
			}
			s.remoteIndexMu.Lock()
			s.threadRoutes[threadID] = way
			s.remoteIndexMu.Unlock()
			return way
		}
	}
	return ""
}

// dispute notes that several machines have a thread, unless one is on record,
// which it returns.
func (s *Server) dispute(ctx context.Context, threadID string, on []string) string {
	s.threadRecordMu.Lock()
	defer s.threadRecordMu.Unlock()
	owner, err := s.threadOnRecord(ctx, threadID)
	if err != nil || owner != "" {
		return owner
	}
	s.remoteIndexMu.Lock()
	s.disputedThreads[threadID] = on
	s.remoteIndexMu.Unlock()
	return ""
}

func (s *Server) disputed(threadID string) []string {
	s.remoteIndexMu.RLock()
	defer s.remoteIndexMu.RUnlock()
	return s.disputedThreads[threadID]
}

// unlessPassed returns the machine on record, or "" if that one was asked before,
// so that two hubs with each other on record don't go in circles.
func (s *Server) unlessPassed(ctx context.Context, owner string) string {
	r := client.RouteOf(ctx)
	if slices.Contains(r.Passed, owner) && (r.Search || slices.Contains(r.Passed[:len(r.Passed)-1], s.hostID)) {
		return ""
	}
	return owner
}

// refuseDisputed is the answer to a request about a thread that several machines
// say they have. With again, it asks whether they still do.
func (s *Server) refuseDisputed(ctx context.Context, req protocol.Request, again bool) error {
	s.remoteIndexMu.RLock()
	none := len(s.disputedThreads) == 0
	s.remoteIndexMu.RUnlock()
	if none {
		return nil
	}
	var ref struct{ ID, ThreadID, CaptainID, ParentThreadID, FromCaptainID, ToCaptainID string }
	if json.Unmarshal(req.Params, &ref) != nil {
		return nil
	}
	for _, id := range []string{ref.ID, ref.ThreadID, ref.CaptainID, ref.ParentThreadID, ref.FromCaptainID, ref.ToCaptainID} {
		id = strings.TrimSpace(id)
		if again && len(s.disputed(id)) > 0 {
			s.findThread(ctx, id)
		}
		if on := s.disputed(id); len(on) > 0 {
			names := make([]string, len(on))
			for i, hostID := range on {
				names[i] = s.machineName(ctx, hostID)
			}
			return refuse(protocol.ErrCodeConflict, "This thread is on %s, but also on %s. The hub can't tell whose it is. Delete the wrong copy on its machine, or remove that machine, then try again.", names[0], strings.Join(names[1:], " and "))
		}
	}
	return nil
}
