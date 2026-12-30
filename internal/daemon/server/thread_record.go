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
// ID. s.remoteThreads is a copy of the record, and also has the hosts that only
// know the way to a thread.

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

// threadOnRecord returns the machine that the hub's own records have a thread of
// another machine on, or "".
func (s *Server) threadOnRecord(ctx context.Context, threadID string) (string, error) {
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
	return s.store.RecordedThreadHost(ctx, threadID)
}

// ownThreads drops the threads that hostID lists but another machine is on record
// for, and stores the others. on has the machines that list each thread now: if several
// do and none is on record, none gets there by being first. Such a thread stays
// in the list, and opening it says why it can't be used.
func (s *Server) ownThreads(ctx context.Context, hostID string, threads []protocol.Thread, on map[string][]string) []protocol.Thread {
	return slices.DeleteFunc(threads, func(th protocol.Thread) bool {
		if len(on[th.ID]) > 1 {
			s.dispute(ctx, th.ID, on[th.ID])
		}
		if len(s.disputed(th.ID)) > 0 {
			return false
		}
		if !s.rememberRemoteThreadInfo(th, hostID) {
			return true
		}
		_ = s.store.UpsertRemoteThreadReplicaMeta(ctx, hostID, th)
		return false
	})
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
			if at := cmp.Or(th.HostID, hosts.LocalHostIDAlias); at == hosts.LocalHostIDAlias || at == group[i].ID {
				has = append(has, i)
			} else {
				way = cmp.Or(way, group[i].ID)
			}
		}
		switch {
		case len(has) == 1:
			hostID := group[has[0]].ID
			s.rememberRemoteThreadInfo(*found[has[0]], hostID)
			return hostID
		case len(has) > 1:
			var on []string
			for _, i := range has {
				on = append(on, group[i].ID)
			}
			return s.dispute(ctx, threadID, on)
		case way != "":
			s.remoteIndexMu.Lock()
			s.remoteThreads[threadID] = way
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

// refuseDisputed is the answer to a request about a thread that several machines
// say they have.
func (s *Server) refuseDisputed(ctx context.Context, req protocol.Request) error {
	s.remoteIndexMu.RLock()
	none := len(s.disputedThreads) == 0
	s.remoteIndexMu.RUnlock()
	if none {
		return nil
	}
	var ref struct{ ID, ThreadID, CaptainID, ParentThreadID string }
	if json.Unmarshal(req.Params, &ref) != nil {
		return nil
	}
	for _, id := range []string{ref.ID, ref.ThreadID, ref.CaptainID, ref.ParentThreadID} {
		if on := s.disputed(strings.TrimSpace(id)); len(on) > 0 {
			names := make([]string, len(on))
			for i, hostID := range on {
				names[i] = s.machineName(ctx, hostID)
			}
			return refuse(protocol.ErrCodeConflict, "This thread is on %s, but also on %s. The hub can't tell whose it is. Delete the wrong copy on its machine, or remove that machine, then try again.", names[0], strings.Join(names[1:], " and "))
		}
	}
	return nil
}
