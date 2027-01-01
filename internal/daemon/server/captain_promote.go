package server

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// promoteElsewhere makes a thread on another machine a Captain with full access,
// and puts it on record. One that already is a Captain there, but isn't on
// record, gets there the same way. known is where the hub thinks that it is. The
// caller has the user's full access.
func (s *Server) promoteElsewhere(ctx context.Context, known string, p protocol.CaptainPromoteThreadParams) (protocol.Thread, error) {
	chosen := time.Now()
	hostID := cmp.Or(p.HostID, known)
	if hostID != known {
		// Without a record of its own, the hub only has what machines claim, which
		// onlyOwner checks.
		_, crewErr := s.store.CrewLink(ctx, p.ThreadID)
		_, captainErr := s.store.RemoteCaptain(ctx, p.ThreadID)
		if crewErr == nil || captainErr == nil || !s.isRemoteHost(hostID) {
			return protocol.Thread{}, refuse(protocol.ErrCodeConflict, "This thread is on %s now. Look at it again before you make it a Captain.", s.machineName(ctx, known))
		}
	}
	if _, err := s.store.RemoteCaptain(ctx, p.ThreadID); err == nil {
		th, err := s.threadAnywhere(ctx, p.ThreadID)
		if err != nil || th.Kind == protocol.ThreadKindCaptain {
			return th, err // Its access stays as the user set it.
		}
		s.forgetCaptain(ctx, p.ThreadID) // Demoted behind the hub's back.
	} else if !errors.Is(err, store.ErrNotFound) {
		return protocol.Thread{}, err
	}
	done, err := s.placeCaptain(ctx, hostID, p.ThreadID)
	defer done()
	if err != nil {
		if th, terr := s.threadAnywhere(ctx, p.ThreadID); p.HostID == "" && terr == nil && th.Kind == protocol.ThreadKindCaptain {
			return th, nil // Already one, from before.
		}
		return protocol.Thread{}, err
	}
	defer s.accessLocks.Lock(p.ThreadID)()
	th, err := s.onlyOwner(ctx, hostID, known, p.ThreadID)
	if err != nil {
		return protocol.Thread{}, err
	}
	if th.Archived || th.Subagent != nil {
		return protocol.Thread{}, refuse(protocol.ErrCodeInvalidRequest, "Only an active thread of its own can become a Captain.")
	}
	if link, err := s.store.LastCrewLink(ctx, p.ThreadID); err == nil {
		if err := s.leaveCrewElsewhere(ctx, link); err != nil {
			return protocol.Thread{}, err
		}
	}
	// Its machine answers these. If one fails, the thread stays off the record
	// and can be made a Captain again.
	p.HostID = ""
	var made protocol.Thread
	if th.Kind != protocol.ThreadKindCaptain { // One keeps its name, avatar and notes.
		if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodCaptainPromoteThread, p, &made); err != nil {
			return protocol.Thread{}, err
		}
	}
	full := protocol.PermissionFullAccess
	if err := s.store.BeginAccessChoice(ctx, p.ThreadID, chosen); err != nil {
		return protocol.Thread{}, err
	}
	if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadUpdate, protocol.ThreadUpdateParams{ID: p.ThreadID, PermissionMode: &full}, &made); err != nil {
		return protocol.Thread{}, err
	}
	made.ID, made.Kind, made.HostID, made.PermissionMode = p.ThreadID, protocol.ThreadKindCaptain, hostID, full
	if err := s.store.SaveRemoteCaptain(context.WithoutCancel(ctx), store.RemoteCaptain{HostID: hostID, PermissionMode: full, CaptainCard: store.CaptainCard{Thread: made}}); err != nil {
		return protocol.Thread{}, err
	}
	if err := s.store.FinishAccessChoice(context.WithoutCancel(ctx), p.ThreadID, chosen, full); err != nil {
		return protocol.Thread{}, err
	}
	if known != hostID {
		s.forgetRemoteThread(known, p.ThreadID) // onlyOwner found that it isn't there.
	}
	s.rememberRemoteThreadInfo(made, hostID)
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, made.ID, protocol.HintScopes{HostID: hostID, ProjectID: made.ProjectID, ThreadID: made.ID})
	return made, nil
}

// onlyOwner returns the thread from hostID, if that is the only machine that has
// it. Every machine that can be reached is asked, so that none gets away with
// claiming the thread of another. One that is away has a thread if it was seen
// there before, or if it is the known one.
func (s *Server) onlyOwner(ctx context.Context, hostID, known, threadID string) (protocol.Thread, error) {
	all, err := s.hosts.ListHosts(ctx, protocol.HostListParams{IncludeDisabled: true})
	if err != nil {
		return protocol.Thread{}, err
	}
	seenOn, _, err := s.store.LookupRemoteThreadHistoryCacheHost(ctx, threadID)
	if err != nil {
		return protocol.Thread{}, err
	}
	asking, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		own    protocol.Thread
		ownErr = errors.New("unknown machine")
		others []string
	)
	if seenOn != "" && seenOn != hostID && !slices.ContainsFunc(all, func(h protocol.Host) bool { return h.ID == seenOn }) {
		others = append(others, "a deleted machine")
	}
	for _, h := range all {
		if h.IsLocal {
			continue
		}
		wg.Go(func() {
			th, err := s.askForOwnThread(asking, h, threadID)
			has := err == nil && th.ID == threadID
			if err != nil && !isNotFound(err) {
				has = seenOn == h.ID || known == h.ID || h.Sandbox != nil && slices.ContainsFunc(h.Sandbox.CachedThreads, func(t protocol.Thread) bool { return t.ID == threadID })
			}
			mu.Lock()
			defer mu.Unlock()
			if h.ID == hostID {
				own, ownErr = th, err
			} else if has {
				others = append(others, s.machineName(ctx, h.ID))
			}
		})
	}
	wg.Wait()
	name := s.machineName(ctx, hostID)
	switch {
	case isNotFound(ownErr) || ownErr == nil && own.ID != threadID:
		return own, refuse(protocol.ErrCodeNotFound, "%s doesn't have this thread any more.", name)
	case ownErr != nil:
		return own, protocol.NewRPCError(protocol.ErrCodeUnavailable, "The hub can't reach "+name+" now, so it can't check that this thread is there. Wake or reconnect it, then try again.", true)
	case len(others) > 0:
		slices.Sort(others)
		return own, refuse(protocol.ErrCodeConflict, "This thread is on %s, but also on %s. The hub can't tell whose it is, so it can't become a Captain.", name, strings.Join(others, " and "))
	}
	return own, nil
}

// askForOwnThread asks h for a thread, without waking it. A machine that only
// knows it from another one hasn't found it.
func (s *Server) askForOwnThread(ctx context.Context, h protocol.Host, threadID string) (protocol.Thread, error) {
	var th protocol.Thread
	if !h.Enabled {
		return th, hosts.ErrHostNotFound
	}
	cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
	if err != nil {
		return th, err
	} else if cli == nil {
		return th, hosts.ErrHostNotFound
	}
	if err := cli.Call(ctx, protocol.MethodThreadGet, protocol.IDParams{ID: threadID}, &th); err != nil {
		return th, err
	}
	if !ownThread(th, h.ID) {
		return protocol.Thread{}, nil
	}
	return th, nil
}

// keepSandboxProjects stores the projects of a sandbox, so that they are known
// while it sleeps.
func (s *Server) keepSandboxProjects(ctx context.Context, h protocol.Host, projects []protocol.Project) {
	if h.Sandbox == nil {
		return
	}
	kept := []protocol.Project{}
	for _, p := range projects {
		kept = append(kept, protocol.Project{ID: p.ID, HostID: h.ID, Name: p.Name, RootPath: p.RootPath, RepoIdentity: p.RepoIdentity, DefaultBranch: p.DefaultBranch})
	}
	_ = s.store.SetSandboxProjects(ctx, h.ID, kept)
}

// unrecordedCaptains returns those on this hub's sandboxes that it has no
// record of, which can't have crew on other machines.
func (s *Server) unrecordedCaptains(ctx context.Context, captains []protocol.Thread) []string {
	ids := []string{} // Never nil, see CaptainListResult.
	for _, c := range captains {
		if !s.isRemoteHost(c.HostID) {
			continue
		}
		// A cached Captain is still unrecorded even if the machine was only listed.
		if _, ok := s.sandboxOnRecord(ctx, c.HostID); !ok {
			continue
		}
		if _, err := s.store.RemoteCaptain(ctx, c.ID); errors.Is(err, store.ErrNotFound) {
			ids = append(ids, c.ID)
		}
	}
	return ids
}
