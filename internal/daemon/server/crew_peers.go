package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The hub calls these two on the machine of a crew thread. Neither may be in
// the agent allowlist: they create threads and name Captains without checks,
// which the hub did before.
const (
	methodCrewPeer    = "crew.peer"
	methodCrewCollect = hosts.MethodCrewCollect
)

const crewCollectInterval = time.Second

// peerCrewRequest does one of these on a crew thread's machine.
type peerCrewRequest struct {
	Create  *peerCrewCreate    `json:"create,omitempty"`
	Join    *peerCrewMember    `json:"join,omitempty"`    // give a thread there a Captain
	Leave   *peerCrewMember    `json:"leave,omitempty"`   // take it away again
	Captain *store.CrewCaptain `json:"captain,omitempty"` // what is true of it now
}

type peerCrewCreate struct {
	ThreadID     string                      `json:"threadId"`
	Captain      store.CrewCaptain           `json:"captain"`
	Params       protocol.ThreadCreateParams `json:"params"`
	ProjectName  string                      `json:"projectName,omitempty"` // with RepoIdentity: the project to find there
	RepoIdentity string                      `json:"repoIdentity,omitempty"`
	ShareWith    string                      `json:"shareWith,omitempty"`
	Machine      string                      `json:"machine"` // what the hub calls this machine, for messages
}

type peerCrewMember struct {
	ThreadID string            `json:"threadId"`
	Captain  store.CrewCaptain `json:"captain"`
}

type peerCrewResponse struct {
	Thread *protocol.Thread `json:"thread,omitempty"`
}

type crewCollectRequest struct {
	Confirm []string `json:"confirm,omitempty"` // reports the hub has stored
}

type crewCollectResponse struct {
	Threads []store.CrewLink   `json:"threads"`
	Reports []store.CrewReport `json:"reports"`
}

type newCrewContextKey struct{}

type newCrewThread struct {
	id      string
	captain store.CrewCaptain
}

// --- On the crew's machine ---

func (s *Server) handleCrewPeer(ctx context.Context, req protocol.Request) (any, error) {
	if rpcScopeFromContext(ctx) != protocol.ScopeFull {
		return nil, forbidden("peer authorization required")
	}
	if req.Method == methodCrewCollect {
		p, err := decodeParams[crewCollectRequest](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.ConfirmCrewReports(ctx, p.Confirm); err != nil {
			return nil, err
		}
		var res crewCollectResponse
		if res.Reports, err = s.store.UnsentCrewReports(ctx); err != nil {
			return nil, err
		}
		res.Threads, err = s.store.CrewElsewhere(ctx)
		return res, err
	}
	p, err := decodeParams[peerCrewRequest](req.Params)
	if err != nil {
		return nil, err
	}
	changed := ""
	switch {
	case p.Create != nil:
		th, err := s.createCrewFor(ctx, *p.Create)
		if err != nil {
			return nil, err
		}
		return peerCrewResponse{Thread: &th}, nil
	case p.Join != nil:
		changed, err = p.Join.ThreadID, s.store.JoinCrew(ctx, p.Join.ThreadID, p.Join.Captain)
	case p.Leave != nil:
		changed, err = p.Leave.ThreadID, s.store.RemoveCaptainCrew(ctx, p.Leave.Captain.CaptainID, p.Leave.ThreadID)
	case p.Captain != nil:
		err = s.store.UpdateCrewCaptain(ctx, *p.Captain)
	default:
		err = store.ErrInvalidInput
	}
	if err != nil {
		return nil, err
	}
	if changed != "" {
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, changed, protocol.HintScopes{ThreadID: changed})
	}
	return peerCrewResponse{}, nil
}

func (s *Server) createCrewFor(ctx context.Context, c peerCrewCreate) (protocol.Thread, error) {
	if !strings.HasPrefix(c.ThreadID, "thr_") || c.Captain.CaptainID == "" {
		return protocol.Thread{}, store.ErrInvalidInput
	}
	if _, err := s.store.GetThread(ctx, c.Captain.CaptainID); !errors.Is(err, store.ErrNotFound) {
		return protocol.Thread{}, fmt.Errorf("%w: the Captain is on this machine", store.ErrInvalidInput)
	}
	unlock := s.subagentPeerLocks.Lock(c.ThreadID)
	defer unlock()
	p := c.Params
	if c.ShareWith != "" {
		share, err := s.store.GetThread(ctx, c.ShareWith)
		if err != nil {
			return protocol.Thread{}, err
		}
		if share.CaptainID != c.Captain.CaptainID {
			return protocol.Thread{}, store.ErrNotFound
		}
		if p.WorktreeMode == "checkout" {
			useFolderOf(&p, share)
		} else {
			p.ProjectID = share.ProjectID
		}
	}
	if c.ProjectName != "" && p.WorktreePath == "" && p.WorktreeMode != "scratch" {
		id, err := s.projectOf(ctx, c.RepoIdentity)
		if err != nil {
			return protocol.Thread{}, err
		}
		if id == "" {
			return protocol.Thread{}, refuse(protocol.ErrCodePrecondition, "Project %q isn't on %s. Clone it there first.", c.ProjectName, c.Machine)
		}
		p.ProjectID = id
	}
	if p.WorktreeMode == "" && p.WorktreePath == "" {
		p.WorktreeMode = s.separateFolder(ctx, p.ProjectID)
	}
	prompt := p.InitialPrompt
	p.InitialPrompt = ""
	ctx = context.WithValue(ctx, newCrewContextKey{}, newCrewThread{id: c.ThreadID, captain: c.Captain})
	th, _, err := s.createCrewRow(ctx, "crew:"+c.ThreadID, p, prompt)
	return th, err
}

func (s *Server) projectOf(ctx context.Context, repoIdentity string) (string, error) {
	if repoIdentity == "" {
		return "", nil
	}
	projects, err := s.store.ListProjects(ctx, false)
	for _, p := range projects {
		if p.RepoIdentity == repoIdentity {
			return p.ID, nil
		}
	}
	return "", err
}

// insertThread stores a new thread, with the ID and the Captain that the hub
// gave it if it is crew of a Captain elsewhere.
func (s *Server) insertThread(ctx context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	if c, ok := ctx.Value(newCrewContextKey{}).(newCrewThread); ok {
		return s.store.CreateCrewThread(ctx, c.id, p, c.captain)
	}
	return s.store.CreateThread(ctx, p)
}

// notifyElsewhere keeps a crew thread's message to its Captain, or to the crew
// thread that started it, until the hub collects it. It reports false when the
// target isn't one of them.
func (s *Server) notifyElsewhere(ctx context.Context, p protocol.ThreadNotifyParams) (protocol.ThreadNotifyResult, bool, error) {
	var res protocol.ThreadNotifyResult
	from := p.FromThreadID
	if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
		from = s.agentSelf(ctx).ID
	}
	captain, err := s.store.CrewCaptain(ctx, from)
	if err != nil || (p.ThreadID != captain.CaptainID && p.ThreadID != captain.ParentThreadID) {
		return res, false, nil
	}
	p.FromThreadID = from
	id, err := s.engine.ReportToCaptainElsewhere(ctx, "", from, p.ThreadID, orchestrator.CrewReportPayload{Message: &p})
	res.Item = protocol.TurnItem{ID: id, ThreadID: p.ThreadID, Kind: protocol.TurnItemKindNotification, Title: "On its way to the Captain's machine", CreatedAt: time.Now().UTC()}
	return res, true, err
}

// --- On the hub ---

func (s *Server) crewCaptain(ctx context.Context, captain protocol.Thread, parentID string) store.CrewCaptain {
	c := store.CrewCaptain{CaptainID: captain.ID, ParentThreadID: parentID, Title: captain.Title, Rules: s.engine.CrewRules(ctx, captain)}
	if captain.CaptainMeta != nil {
		c.Alias = captain.CaptainMeta.Alias
	}
	return c
}

// sendCrewRules brings the machine of a crew thread up to date about its
// Captain, before a message goes there. Crew keep the older rules if it fails.
func (s *Server) sendCrewRules(ctx context.Context, threadID, hostID string) {
	link, err := s.store.CrewLink(ctx, threadID)
	if err != nil {
		return
	}
	captain, err := s.store.GetThread(ctx, link.CaptainID)
	if err != nil {
		return
	}
	c := s.crewCaptain(ctx, captain, "")
	if err := s.proxyTypedRPC(ctx, hostID, methodCrewPeer, peerCrewRequest{Captain: &c}, nil); err != nil {
		log.Printf("crew thread %s: send the crew rules to %s: %v", threadID, hostID, err)
	}
}

// joinCrewElsewhere makes a thread on another machine crew of a Captain here.
func (s *Server) joinCrewElsewhere(ctx context.Context, captainID, threadID, hostID string) error {
	captain, err := s.store.GetThread(ctx, captainID)
	if err != nil {
		return err
	}
	if captain.Kind != protocol.ThreadKindCaptain {
		return refuse(protocol.ErrCodeInvalidRequest, "thread %q isn't a Captain", captainID)
	}
	if host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID}); err != nil {
		return err
	} else if host.Kind == protocol.HostKindSandbox {
		if err := s.noCaptainOn(ctx, hostID, captainID); err != nil {
			return err
		}
	}
	th, err := s.threadAnywhere(ctx, threadID)
	if err != nil {
		return err
	}
	join := peerCrewMember{ThreadID: threadID, Captain: s.crewCaptain(ctx, captain, "")}
	if err := s.proxyTypedRPC(ctx, hostID, methodCrewPeer, peerCrewRequest{Join: &join}, nil); err != nil {
		return err
	}
	if err := s.store.SaveCrewLink(ctx, store.CrewLink{ThreadID: threadID, HostID: hostID, CaptainID: captainID, Title: th.Title, Archived: th.Archived}); err != nil {
		return err
	}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, captainID, protocol.HintScopes{ThreadID: captainID})
	return nil
}

// leaveCrewElsewhere undoes the link. A machine that is away hears of it when
// the hub next collects there.
func (s *Server) leaveCrewElsewhere(ctx context.Context, link store.CrewLink) error {
	if err := s.store.DeleteCrewLink(ctx, link.ThreadID); err != nil {
		return err
	}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, link.CaptainID, protocol.HintScopes{ThreadID: link.CaptainID})
	if host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: link.HostID}); err == nil && host.Status == protocol.HostStatusOnline {
		_ = s.proxyTypedRPC(ctx, link.HostID, methodCrewPeer, peerCrewRequest{Leave: &peerCrewMember{ThreadID: link.ThreadID, Captain: store.CrewCaptain{CaptainID: link.CaptainID}}}, nil)
	}
	return nil
}

// releaseCrew lets go of all crew elsewhere of a Captain that is no more.
func (s *Server) releaseCrew(ctx context.Context, captainID string) {
	s.launches.dismissCrewOf(captainID)
	for _, l := range s.crewNames(ctx, captainID) {
		_ = s.leaveCrewElsewhere(ctx, l)
	}
}

// watchCrew collects what crew on other machines have to tell and delivers it.
// Reports wait on their machine until the hub has stored them, and on the hub
// until the Captain has them, so neither a restart nor a lost connection loses
// or repeats one.
func (s *Server) watchCrew(ctx context.Context) {
	defer s.serveWG.Done()
	tick := time.NewTicker(crewCollectInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if links, err := s.store.CrewLinks(ctx); err == nil && len(links) > 0 {
			online := map[string]bool{}
			for _, h := range s.onlineRemoteHosts(ctx) {
				online[h.ID] = true
			}
			var wg sync.WaitGroup
			for _, l := range links {
				if online[l.HostID] {
					delete(online, l.HostID)
					wg.Go(func() { s.collectCrew(ctx, l.HostID) })
				}
			}
			wg.Wait()
		}
		s.deliverCrewReports(ctx)
	}
}

func (s *Server) collectCrew(ctx context.Context, hostID string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	asked := time.Now()
	var res crewCollectResponse
	if err := s.proxyTypedRPC(ctx, hostID, methodCrewCollect, crewCollectRequest{}, &res); err != nil {
		return
	}
	captains, err := s.syncCrewLinks(ctx, hostID, res.Threads, asked)
	if err != nil || len(res.Reports) == 0 {
		return
	}
	// A machine speaks only for crew that the hub knows are there.
	var allowed []store.CrewReport
	var ids []string
	for _, r := range res.Reports {
		ids = append(ids, r.ID)
		if captains[r.TargetID] {
			// Machines can't answer for each other's reports either.
			r.ID = hostID + "/" + r.ID
			allowed = append(allowed, r)
		}
	}
	if s.store.ReceiveCrewReports(ctx, allowed) == nil {
		_ = s.proxyTypedRPC(ctx, hostID, methodCrewCollect, crewCollectRequest{Confirm: ids}, nil)
	}
}

// syncCrewLinks brings the links of a machine in line with the threads that are
// there. It returns the threads that crew there may report to.
func (s *Server) syncCrewLinks(ctx context.Context, hostID string, threads []store.CrewLink, asked time.Time) (map[string]bool, error) {
	links, err := s.store.CrewLinksOn(ctx, hostID)
	if err != nil {
		return nil, err
	}
	targets, captains, byID := map[string]bool{}, map[string]bool{}, map[string]store.CrewLink{}
	for _, l := range links {
		targets[l.CaptainID], captains[l.CaptainID], byID[l.ThreadID] = true, true, l
		if l.ParentThreadID != "" {
			targets[l.ParentThreadID] = true
		}
	}
	changed := map[string]bool{}
	for _, t := range threads {
		l, known := byID[t.ThreadID]
		delete(byID, t.ThreadID)
		if known && l.CaptainID == t.CaptainID {
			if !l.Starting && (l.Title != t.Title || l.Archived != t.Archived) {
				l.Title, l.Archived = t.Title, t.Archived
				changed[l.CaptainID] = true
				if err := s.store.SaveCrewLink(ctx, l); err != nil {
					return nil, err
				}
			}
			continue
		}
		if !known && captains[t.CaptainID] {
			// Crew there started more crew beside them.
			t.HostID = hostID
			changed[t.CaptainID] = true
			if err := s.store.SaveCrewLink(ctx, t); err != nil {
				return nil, err
			}
			continue
		}
		if known {
			// The hub decides whose crew it is.
			if captain, err := s.store.GetThread(ctx, l.CaptainID); err == nil {
				_ = s.proxyTypedRPC(ctx, hostID, methodCrewPeer, peerCrewRequest{Join: &peerCrewMember{ThreadID: t.ThreadID, Captain: s.crewCaptain(ctx, captain, l.ParentThreadID)}}, nil)
			}
			continue
		}
		_ = s.proxyTypedRPC(ctx, hostID, methodCrewPeer, peerCrewRequest{Leave: &peerCrewMember{ThreadID: t.ThreadID, Captain: store.CrewCaptain{CaptainID: t.CaptainID}}}, nil)
	}
	for _, l := range byID {
		if !l.Starting && l.CreatedAt.Before(asked) {
			changed[l.CaptainID] = true
			if err := s.store.DeleteCrewLink(ctx, l.ThreadID); err != nil {
				return nil, err
			}
		}
	}
	for id := range changed {
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, id, protocol.HintScopes{ThreadID: id})
	}
	return targets, nil
}

func (s *Server) deliverCrewReports(ctx context.Context) {
	reports, err := s.store.UndeliveredCrewReports(ctx)
	if err != nil || len(reports) == 0 {
		return
	}
	var order []string
	byTarget := map[string][]store.CrewReport{}
	for _, r := range reports {
		if byTarget[r.TargetID] == nil {
			order = append(order, r.TargetID)
		}
		byTarget[r.TargetID] = append(byTarget[r.TargetID], r)
	}
	for _, target := range order {
		done := s.engine.DeliverCrewReports(ctx, target, byTarget[target])
		if err := s.store.MarkCrewReportsDelivered(context.WithoutCancel(ctx), done); err != nil {
			log.Printf("crew reports to %s: %v", target, err)
		}
	}
}
