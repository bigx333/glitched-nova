package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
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
	if !own || !s.rememberRemoteThreadInfo(*th, hostID) {
		return false
	}
	s.remoteIndexMu.Lock()
	defer s.remoteIndexMu.Unlock()
	s.threadAsks++
	s.listedThreads[th.ID] = listedThread{hostID, s.threadAsks}
	return true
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
	if link, err := s.store.LastCrewLink(ctx, threadID); err == nil && !link.Leaving {
		return link.HostID, nil
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if captain, err := s.store.RemoteCaptain(ctx, threadID); err == nil {
		return captain.HostID, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	return "", nil
}

// listedThread says that a machine's answers have a thread. Requests are numbered
// as they start, and an answer changes nothing that a later request's said: ask is
// the last that had the thread, and wholeLists has the last complete answer to
// each list. That isn't one number per machine, as a list of Captains alone says
// nothing about the other threads.
type listedThread struct {
	hostID string
	ask    uint64
}

type hostThreads struct {
	hostID     string
	asked      protocol.ThreadListParams
	ask        uint64
	remembered bool // The machine didn't answer. These are from its last answers.
	protocol.ThreadListResult
}

// askedForThreads is for a list that hostID is about to be asked for.
func (s *Server) askedForThreads(hostID string, p protocol.ThreadListParams) hostThreads {
	s.remoteIndexMu.Lock()
	defer s.remoteIndexMu.Unlock()
	s.threadAsks++
	return hostThreads{hostID: hostID, asked: p, ask: s.threadAsks}
}

// listedOn returns the threads that hostID's last answers had.
func (s *Server) listedOn(hostID string) []protocol.Thread {
	s.remoteIndexMu.RLock()
	defer s.remoteIndexMu.RUnlock()
	var out []protocol.Thread
	for id, l := range s.listedThreads {
		if th, ok := s.remoteThreadMeta[id]; ok && l.hostID == hostID && th.HostID == hostID {
			out = append(out, th)
		}
	}
	return out
}

const defaultThreadsElsewhereTimeout = 5 * time.Second

// threadsElsewhere asks the connected machines for the threads that they run.
// Each remote host is queried concurrently with a bounded timeout so a single
// slow or wedged peer cannot stall captain.list or thread.list. One that doesn't
// answer keeps the threads that it had: clients take the list for all there is.
// asleep has those of all sandboxes that didn't, also of ones that p doesn't want.
func (s *Server) threadsElsewhere(ctx context.Context, p protocol.ThreadListParams) (lists []hostThreads, asleep []protocol.Thread) {
	p.HostID = hosts.LocalHostIDAlias
	began := s.machines(ctx)
	remotes := s.toAsk(ctx, began)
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
			l := s.askedForThreads(h.ID, p)
			cli, err := s.hosts.NoWakePeerClient(callCtx, h.ID)
			if err == nil && cli != nil {
				err = cli.Call(callCtx, protocol.MethodThreadList, p, &l.ThreadListResult)
			}
			if err != nil {
				if !client.IsTransportOrUnavailableError(err) {
					return
				}
				l.remembered = true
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

	on := map[string][]string{}
	for i, l := range results {
		if !ok[i] {
			continue
		}
		if !l.remembered {
			s.dropDeleted(ctx, &l) // Before anything reads whose the threads are.
			for _, th := range l.Threads {
				on[th.ID] = append(on[th.ID], l.hostID)
			}
		}
		lists = append(lists, l)
	}
	if p.CaptainID != "" { // Crew stay in sight while their machine is away.
		for _, h := range began {
			// Those of a sandbox are in asleep.
			if !h.IsLocal && h.Enabled && h.Kind != protocol.HostKindSandbox && h.Status != protocol.HostStatusOnline {
				l := s.askedForThreads(h.ID, p)
				l.remembered = true
				lists = append(lists, l)
			}
		}
	}
	// The answers first: they may say that a remembered thread is elsewhere now.
	for _, remembered := range []bool{false, true} {
		for i := range lists {
			if lists[i].remembered == remembered {
				s.ownThreads(ctx, &lists[i], on)
			}
		}
	}
	return lists, s.threadsAsleep(ctx, unanswered(began, s.machines(ctx), lists))
}

// unanswered returns the hosts of now that none of lists is an answer of. One that
// came online since the asking began is as it was then: its connecting clears
// what it had stored.
func unanswered(began, now []protocol.Host, lists []hostThreads) (out []protocol.Host) {
	for _, h := range now {
		if slices.ContainsFunc(lists, func(l hostThreads) bool { return l.hostID == h.ID && !l.remembered }) {
			continue
		}
		if i := slices.IndexFunc(began, func(was protocol.Host) bool { return was.ID == h.ID }); i >= 0 && h.Status == protocol.HostStatusOnline {
			h = began[i]
		}
		out = append(out, h)
	}
	return out
}

// noteListed has the threads of an answer in the lists while the machine doesn't
// answer, and no longer those that it would have had but didn't.
func (s *Server) noteListed(ctx context.Context, l *hostThreads, whole bool) {
	s.noteListedMu.Lock()
	defer s.noteListedMu.Unlock()
	drop := map[string]bool{}
	pick := func(from []protocol.Thread, p protocol.ThreadListParams) {
		res, _ := s.store.PickThreads(ctx, from, p)
		for _, th := range res.Threads {
			drop[th.ID] = true
		}
	}
	p := l.asked
	p.HostID, p.Limit = l.hostID, 0
	whole = whole && p == protocol.ThreadListParams{HostID: p.HostID, Kind: p.Kind, IncludeArchived: p.IncludeArchived, IncludeSubagent: p.IncludeSubagent}
	if whole {
		pick(s.listedOn(l.hostID), p)
	}
	for _, th := range l.Threads {
		delete(drop, th.ID)
	}
	s.remoteIndexMu.Lock()
	later := maps.Clone(s.wholeLists)
	if whole {
		s.wholeLists[p] = max(s.wholeLists[p], l.ask)
	}
	s.remoteIndexMu.Unlock()
	for q, ask := range later {
		if q.HostID == l.hostID && ask > l.ask {
			pick(l.Threads, q) // That answer had them, or they were gone by then.
		}
	}
	s.remoteIndexMu.Lock()
	defer s.remoteIndexMu.Unlock()
	for _, th := range l.Threads {
		if was := s.listedThreads[th.ID]; s.remoteThreads[th.ID] == l.hostID && !drop[th.ID] && (was.hostID != l.hostID || was.ask < l.ask) {
			s.listedThreads[th.ID] = listedThread{l.hostID, l.ask}
		}
	}
	maps.DeleteFunc(s.listedThreads, func(id string, was listedThread) bool {
		return drop[id] && was.hostID == l.hostID && was.ask < l.ask
	})
}

// dropDeleted drops threads that were deleted while the answer was on its way, or
// whose machine was.
func (s *Server) dropDeleted(ctx context.Context, l *hostThreads) {
	had := len(l.Threads)
	l.Threads = s.store.WithoutClosed(ctx, l.hostID, l.Threads)
	l.Total -= had - len(l.Threads)
}

// ownThreads drops the threads that a machine lists but another is on record for, and stores the others. on has the machines that list each thread now: if several
// do and none is on record, none gets there by being first. Such a thread stays
// in the list, and opening it says why it can't be used.
func (s *Server) ownThreads(ctx context.Context, l *hostThreads, on map[string][]string) {
	if l.remembered {
		// Not from the stored copies: the hub keeps chats that are in no list now.
		l.ThreadListResult, _ = s.store.PickThreads(ctx, s.listedOn(l.hostID), l.asked)
		s.dropDeleted(ctx, l)
		return
	}
	listed := len(l.Threads)
	whole := l.Total <= listed
	l.Threads = slices.DeleteFunc(l.Threads, func(th protocol.Thread) bool {
		if len(on[th.ID]) > 1 {
			s.dispute(ctx, th.ID, on[th.ID])
		}
		if len(s.disputed(th.ID)) > 0 {
			return false
		}
		s.remoteIndexMu.RLock()
		was := s.listedThreads[th.ID]
		s.remoteIndexMu.RUnlock()
		if was.hostID == l.hostID && was.ask > l.ask {
			return false // Its data is newer than this too.
		}
		if !s.rememberRemoteThreadInfo(th, l.hostID) && !(s.passToFork(ctx, th.ID, l.hostID) && s.rememberRemoteThreadInfo(th, l.hostID)) {
			return true
		}
		_ = s.store.UpsertRemoteThreadReplicaMeta(ctx, l.hostID, th)
		return false
	})
	l.Total -= listed - len(l.Threads)
	s.noteListed(ctx, l, whole)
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
				cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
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
