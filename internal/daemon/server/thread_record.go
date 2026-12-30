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
// reports false if another machine is, or says that it has it too.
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
		ctx, cancel := context.WithTimeout(s.backgroundContext(), 5*time.Second)
		defer cancel()
		if owner, err := s.putOnRecord(ctx, th.ID, []string{hostID}, nil); err != nil || owner != hostID {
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
	hostID string
	protocol.ThreadListResult
}

// threadsElsewhere asks the connected machines for the threads that they run.
func (s *Server) threadsElsewhere(ctx context.Context, p protocol.ThreadListParams) []hostThreads {
	p.HostID = hosts.LocalHostIDAlias
	var lists []hostThreads
	on := map[string][]string{}
	for _, h := range s.onlineRemoteHosts(ctx) {
		l := hostThreads{hostID: h.ID}
		if s.proxyTypedRPC(ctx, h.ID, protocol.MethodThreadList, p, &l.ThreadListResult) != nil {
			continue
		}
		for i := range l.Threads {
			th := &l.Threads[i]
			th.HostID, th.Kind = h.ID, cmp.Or(th.Kind, p.Kind)
			on[th.ID] = append(on[th.ID], h.ID)
		}
		lists = append(lists, l)
	}
	for i := range lists {
		s.ownThreads(ctx, &lists[i], on)
	}
	return lists
}

// ownThreads drops the threads that a machine lists but another is on record for, and stores the others. on has the machines that list each thread now: if several
// do and none is on record, none gets there by being first. Such a thread stays
// in the list, and opening it says why it can't be used.
func (s *Server) ownThreads(ctx context.Context, l *hostThreads, on map[string][]string) {
	listed := len(l.Threads)
	l.Threads = slices.DeleteFunc(l.Threads, func(th protocol.Thread) bool {
		if len(on[th.ID]) > 1 {
			_, _ = s.putOnRecord(ctx, th.ID, on[th.ID], nil)
		}
		if !s.rememberRemoteThreadInfo(th, l.hostID) && !(s.passToFork(ctx, th.ID, l.hostID) && s.rememberRemoteThreadInfo(th, l.hostID)) {
			return len(s.disputed(ctx, th.ID)) == 0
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
		answered := make([]bool, len(group))
		var wg sync.WaitGroup
		for i, h := range group {
			wg.Go(func() {
				cli, err := s.hosts.PeerClient(ctx, h.ID)
				if err != nil || cli == nil {
					return
				}
				asking, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				th, err := cli.ThreadGet(asking, threadID)
				answered[i] = err == nil || isNotFound(err)
				if err == nil && th != nil && th.ID == threadID {
					found[i] = th
				}
			})
		}
		wg.Wait()
		var says, heard []string
		way := ""
		for i, h := range group {
			if answered[i] {
				heard = append(heard, h.ID)
			}
			if th := found[i]; th != nil && ownThread(*th, h.ID) {
				says = append(says, h.ID)
			} else if th != nil {
				way = cmp.Or(way, h.ID)
			}
		}
		owner, err := s.putOnRecord(ctx, threadID, says, heard)
		if i := slices.IndexFunc(group, func(h protocol.Host) bool { return h.ID == owner }); err == nil && slices.Contains(says, owner) {
			s.rememberRemoteThreadInfo(*found[i], owner)
			return owner
		}
		if err != nil || owner != "" || len(says) > 0 {
			return s.unlessPassed(ctx, owner)
		}
		if way != "" {
			s.remoteIndexMu.Lock()
			s.threadRoutes[threadID] = way
			s.remoteIndexMu.Unlock()
			return way
		}
	}
	return ""
}

// putOnRecord is the only way for a machine to get on record for a thread that
// has none. says are the machines that say now that they have it. One of them gets
// there if no other claim stands. A claim ends only when its machine is in heard,
// those that answered whether they have it, or is gone: never because it is away.
// It returns the machine on record, or "".
func (s *Server) putOnRecord(ctx context.Context, threadID string, says, heard []string) (string, error) {
	s.threadRecordMu.Lock()
	defer s.threadRecordMu.Unlock()
	owner, err := s.threadOnRecord(ctx, threadID)
	if err != nil {
		return "", err
	}
	var claims []string
	if owner == "" {
		stand := slices.DeleteFunc(s.claims(ctx, threadID), func(id string) bool { return slices.Contains(heard, id) })
		for _, id := range slices.Concat(says, stand) {
			if !slices.Contains(claims, id) {
				claims = append(claims, id)
			}
		}
		if len(claims) == 1 && len(says) > 0 {
			if owner, err = s.store.RecordThreadHost(ctx, threadID, claims[0]); err != nil {
				return "", err
			}
			claims = nil
		}
	}
	s.setClaims(threadID, claims)
	return owner, nil
}

// endClaim is for a machine that deleted its thread.
func (s *Server) endClaim(ctx context.Context, threadID, hostID string) {
	s.threadRecordMu.Lock()
	defer s.threadRecordMu.Unlock()
	s.setClaims(threadID, slices.DeleteFunc(s.claims(ctx, threadID), func(id string) bool { return id == hostID }))
}

// setClaims is only for those that hold threadRecordMu.
func (s *Server) setClaims(threadID string, claims []string) {
	s.remoteIndexMu.Lock()
	defer s.remoteIndexMu.Unlock()
	if len(claims) == 0 {
		delete(s.threadClaims, threadID)
	} else {
		s.threadClaims[threadID] = claims
	}
}

// claims returns the machines that said that they have a thread without a record,
// but not those that are gone.
func (s *Server) claims(ctx context.Context, threadID string) []string {
	s.remoteIndexMu.RLock()
	claims := slices.Clone(s.threadClaims[threadID])
	s.remoteIndexMu.RUnlock()
	return slices.DeleteFunc(claims, func(id string) bool {
		_, deleted := s.deletedMachine(id)
		_, err := s.store.GetHost(ctx, id)
		return deleted || errors.Is(err, store.ErrNotFound)
	})
}

// disputed returns the machines that claim a thread, if there are several.
func (s *Server) disputed(ctx context.Context, threadID string) []string {
	if claims := s.claims(ctx, threadID); len(claims) > 1 {
		return claims
	}
	return nil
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
	none := len(s.threadClaims) == 0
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
		if again && len(s.disputed(ctx, id)) > 0 {
			s.findThread(ctx, id)
		}
		if on := s.disputed(ctx, id); len(on) > 0 {
			names := make([]string, len(on))
			for i, hostID := range on {
				names[i] = s.machineName(ctx, hostID)
			}
			return refuse(protocol.ErrCodeConflict, "This thread is on %s, but also on %s. The hub can't tell whose it is. Delete the wrong copy on its machine, or remove that machine, then try again.", names[0], strings.Join(names[1:], " and "))
		}
	}
	return nil
}
