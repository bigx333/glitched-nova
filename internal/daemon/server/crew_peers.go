package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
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
	Deliver []store.CrewReport `json:"deliver,omitempty"` // to threads there

	// JoinFrom is Join only if the thread's Captain is one of From. An older
	// machine doesn't know it and refuses the empty request that it sees.
	JoinFrom *peerCrewJoin `json:"joinFrom,omitempty"`
}

type peerCrewJoin struct {
	peerCrewMember
	From []string `json:"from"` // "" is none
}

// joinCrewRequest has a machine give a thread there a Captain, if its Captain is
// one of from. Without from it does so in any case, which only the user may ask for.
func joinCrewRequest(threadID string, captain store.CrewCaptain, from []string) peerCrewRequest {
	member := peerCrewMember{ThreadID: threadID, Captain: captain}
	if len(from) == 0 {
		return peerCrewRequest{Join: &member}
	}
	return peerCrewRequest{JoinFrom: &peerCrewJoin{member, from}}
}

type peerCrewCreate struct {
	ThreadID     string                      `json:"threadId"`
	Captain      store.CrewCaptain           `json:"captain"`
	Params       protocol.ThreadCreateParams `json:"params"`
	ProjectName  string                      `json:"projectName,omitempty"` // with RepoIdentity: the project to find there
	RepoIdentity string                      `json:"repoIdentity,omitempty"`
	CloneURL     string                      `json:"cloneUrl,omitempty"`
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
		res.Threads, res.Reports, err = s.store.CrewNews(ctx)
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
	case p.JoinFrom != nil:
		j := p.JoinFrom
		if len(j.From) == 0 {
			return nil, store.ErrInvalidInput
		}
		if err := s.refuseCrewHere(ctx, j.Captain.CaptainID); err != nil {
			return nil, err
		}
		changed, err = j.ThreadID, s.store.JoinCrew(ctx, j.ThreadID, j.Captain, j.From...)
	case p.Leave != nil:
		changed, err = p.Leave.ThreadID, s.store.RemoveCaptainCrew(ctx, p.Leave.Captain.CaptainID, p.Leave.ThreadID)
	case p.Captain != nil:
		err = s.store.UpdateCrewCaptain(ctx, *p.Captain)
	case p.Deliver != nil:
		err = s.store.ReceiveCrewReports(ctx, p.Deliver)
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
			p.ProjectID = cmp.Or(p.ProjectID, share.ProjectID)
		}
	}
	if c.ProjectName != "" && p.WorktreePath == "" && p.WorktreeMode != "scratch" {
		id, err := s.projectOf(ctx, protocol.LaunchProject{RepoIdentity: c.RepoIdentity, CloneURL: c.CloneURL})
		if err != nil {
			return protocol.Thread{}, err
		}
		if id == "" {
			return protocol.Thread{}, refuse(protocol.ErrCodePrecondition, "Project %q isn't on %s. Clone it there first.", c.ProjectName, c.Machine)
		}
		p.ProjectID = id
	}
	if p.ProjectID != "" {
		if _, err := s.store.GetProject(ctx, p.ProjectID); errors.Is(err, store.ErrNotFound) {
			return protocol.Thread{}, refuse(protocol.ErrCodePrecondition, "Project %q isn't on %s.", p.ProjectID, c.Machine)
		} else if err != nil {
			return protocol.Thread{}, err
		}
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

// sameRepo compares a project here with one of another machine. A machine that
// only cloned the repo may have its URL as the identity.
func sameRepo(p protocol.Project, there protocol.LaunchProject) bool {
	url := protocol.ProjectCloneURL(p)
	return (p.RepoIdentity != "" && strings.EqualFold(p.RepoIdentity, there.RepoIdentity)) || (url != "" && strings.EqualFold(url, there.CloneURL))
}

func (s *Server) projectOf(ctx context.Context, there protocol.LaunchProject) (string, error) {
	projects, err := s.store.ListProjects(ctx, false)
	for _, p := range projects {
		if sameRepo(p, there) {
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

// callCrewHost calls a machine that has crew. For a Captain on a VM that can be
// the hub itself, which then does the same as any other machine.
func (s *Server) callCrewHost(ctx context.Context, hostID, method string, params, out any) error {
	if s.isRemoteHost(hostID) {
		return s.proxyTypedRPC(ctx, hostID, method, params, out)
	}
	if at, ok := params.(hosts.AtSend); ok {
		var err error
		if params, err = at.Params(ctx); err != nil {
			return err
		}
	}
	return s.callLocal(withRPCScope(ctx, protocol.ScopeFull), method, params, out)
}

// withoutAddress is err for an agent on a VM. A failed connection says how the
// hub reaches the machine, which only the hub's log may show.
func (s *Server) withoutAddress(ctx context.Context, hostID string, err error) error {
	var answer *protocol.RPCError
	if err == nil || errors.As(err, &answer) || !s.isRemoteHost(hostID) {
		return err
	}
	switch mapRPCError(err).Code {
	case protocol.ErrCodeNotFound, protocol.ErrCodeInvalidRequest, protocol.ErrCodeAlreadyExists, protocol.ErrCodeConflict:
		return err // Not about the connection.
	}
	log.Printf("crew on %s: %v", hostID, err)
	text := s.machineName(ctx, hostID) + " can't be reached from the hub."
	if errors.Is(err, hosts.ErrTLSDowngrade) {
		text += " It redirects to an unencrypted connection, which the hub refuses."
	} else if _, ok := errors.AsType[*client.HubRedirectError](err); ok {
		text += " It redirects to another address, which the hub refuses."
	}
	if strings.Contains(err.Error(), protocol.MayHaveArrived) {
		text += " " + protocol.MayHaveArrived
	}
	return protocol.NewRPCError(protocol.ErrCodeUnavailable, text, true)
}

func (s *Server) crewCaptain(ctx context.Context, captain protocol.Thread, parentID string) store.CrewCaptain {
	c := store.CrewCaptain{CaptainID: captain.ID, ParentThreadID: parentID, Title: captain.Title}
	if there, err := s.store.RemoteCaptain(ctx, captain.ID); err == nil {
		c.Rules = there.Rules
	} else {
		c.Rules = s.engine.CrewRules(ctx, captain)
	}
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
	captain, err := s.captain(ctx, link.CaptainID)
	if err != nil {
		return
	}
	c := s.crewCaptain(ctx, captain, "")
	if err := s.callCrewHost(ctx, hostID, methodCrewPeer, peerCrewRequest{Captain: &c}, nil); err != nil {
		log.Printf("crew thread %s: send the crew rules to %s: %v", threadID, hostID, err)
	}
}

// joinCrewElsewhere makes a thread on another machine crew of a Captain here, but
// if free, only one that is in no other crew. The hub writes down first what it
// wants. If the machine doesn't answer, the collections there go on asking.
func (s *Server) joinCrewElsewhere(ctx context.Context, captainID, threadID, hostID string, free bool) error {
	captain, err := s.captain(ctx, captainID)
	if err != nil {
		return err
	}
	if captain.Kind != protocol.ThreadKindCaptain {
		return refuse(protocol.ErrCodeInvalidRequest, "thread %q isn't a Captain", captainID)
	}
	done, err := s.placements.place(hostID, true, func() error {
		host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
		if err != nil || host.Kind != protocol.HostKindSandbox {
			return err
		}
		return s.noCaptainOn(ctx, hostID, captainID)
	})
	defer done()
	if err != nil {
		return err
	}
	th, err := s.threadAnywhere(ctx, threadID)
	if err != nil {
		return err
	}
	link := store.CrewLink{ThreadID: threadID, HostID: hostID, CaptainID: captainID, Title: th.Title, Archived: th.Archived}
	if err := s.store.WantCrewLink(ctx, link, free); err != nil {
		return err
	}
	defer s.subagentPeerLocks.Lock("crew:" + hostID)()
	if link, err = s.store.LastCrewLink(ctx, threadID); err != nil {
		return err
	}
	if link.Leaving || link.CaptainID != captainID || link.HostID != hostID {
		return fmt.Errorf("%w: the thread was taken out of the crew meanwhile", store.ErrConflict)
	}
	if link.Replaces != "" { // Else a collection was faster.
		joinCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := s.askForCrew(joinCtx, link, func(req peerCrewRequest) error {
			return s.callCrewHost(joinCtx, hostID, methodCrewPeer, req, nil)
		}); err != nil {
			return err
		}
	}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, captainID, protocol.HintScopes{ThreadID: captainID})
	return nil
}

// askForCrew has a machine do what the hub wants by l, which it hasn't agreed to.
// If it refuses, the hub no longer wants it.
func (s *Server) askForCrew(ctx context.Context, l store.CrewLink, call func(peerCrewRequest) error) error {
	after := context.WithoutCancel(ctx) // The machine may use up the time.
	captain, err := s.captain(ctx, l.CaptainID)
	if errors.Is(err, store.ErrNotFound) {
		return cmp.Or(s.store.LeaveCrewLink(after, l.ThreadID, l.CaptainID), err)
	} else if err != nil {
		return err
	}
	if err = call(joinCrewRequest(l.ThreadID, s.crewCaptain(ctx, captain, l.ParentThreadID), l.From())); err == nil {
		return s.store.AgreeCrewLink(after, l)
	}
	switch code := mapRPCError(err).Code; {
	case errors.Is(err, hosts.ErrNotSent):
	case code == protocol.ErrCodeInvalidRequest && l.From() != nil:
		err = refuse(code, "%s runs an older Nova that can't tell whether the thread is free. Update it first.", s.machineName(ctx, l.HostID))
		return cmp.Or(s.store.DropCrewLink(after, l), err)
	case code == protocol.ErrCodeNotFound, code == protocol.ErrCodeConflict, code == protocol.ErrCodeForbidden, code == protocol.ErrCodeInvalidRequest:
		return cmp.Or(s.store.DropCrewLink(after, l), err)
	}
	log.Printf("crew thread %s: join on %s: %v", l.ThreadID, l.HostID, err)
	return errCrewUnanswered
}

var errCrewUnanswered = protocol.NewRPCError(protocol.ErrCodeUnavailable, "The machine didn't answer. The thread joins the crew when it does.", false)

// leaveCrewElsewhere undoes the link. Its machine is told now, or by the next
// collection there.
func (s *Server) leaveCrewElsewhere(ctx context.Context, link store.CrewLink) error {
	if err := s.store.LeaveCrewLink(ctx, link.ThreadID, link.CaptainID); err != nil {
		return err
	}
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, link.CaptainID, protocol.HintScopes{ThreadID: link.CaptainID})
	if host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: link.HostID}); err == nil && host.Status == protocol.HostStatusOnline {
		s.tellCrewToLeave(ctx, link.HostID, link)
	}
	return nil
}

func (s *Server) tellCrewToLeave(ctx context.Context, hostID string, l store.CrewLink) {
	_ = s.correctCrew(ctx, hostID, peerCrewRequest{Leave: &peerCrewMember{ThreadID: l.ThreadID, Captain: store.CrewCaptain{CaptainID: l.CaptainID}}})
}

// correctCrew tells a machine whose crew a thread there is. It wakes no machine:
// one that sleeps by now is told after a later collection.
func (s *Server) correctCrew(ctx context.Context, hostID string, req peerCrewRequest) error {
	if !s.isRemoteHost(hostID) {
		return s.callCrewHost(ctx, hostID, methodCrewPeer, req, nil)
	}
	cli, err := s.hosts.NoWakePeerClient(ctx, hostID)
	if err != nil || cli == nil {
		return cmp.Or(err, hosts.ErrNotSent)
	}
	return cli.Call(ctx, methodCrewPeer, req, nil)
}

// releaseCrew lets go of all crew elsewhere of a Captain that is no more.
func (s *Server) releaseCrew(ctx context.Context, captainID string) {
	s.launches.dismissCrewOf(captainID)
	links, _ := s.store.AllCrewLinks(ctx)
	for _, l := range links {
		if l.CaptainID == captainID && !l.Leaving {
			_ = s.leaveCrewElsewhere(ctx, l)
		}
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
	checked := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if time.Since(checked) >= captainCheckWait {
			checked = time.Now()
			s.goCleanup(func() { s.checkCaptains(ctx) })
		}
		if links, err := s.store.AllCrewLinks(ctx); err == nil && len(links) > 0 {
			online := map[string]bool{hosts.LocalHostIDAlias: true}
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
	unlock, ok := s.subagentPeerLocks.TryLock("crew:" + hostID)
	if !ok {
		return // A thread is joining there. The other machines don't wait for it.
	}
	defer unlock()
	_, _, _ = s.collectCrewLocked(ctx, hostID) // The next one tries again.
}

// collectLastNews collects all that crew on a machine have to tell, because the
// machine is about to be deleted. An error means that some of it is still there.
func (s *Server) collectLastNews(ctx context.Context, hostID string) error {
	links, err := s.crewLinksByThread(ctx, hostID)
	if err != nil || len(links) == 0 {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		unlock, ok := s.subagentPeerLocks.TryLock("crew:" + hostID)
		if ok {
			defer unlock()
			break
		}
		select {
		case <-ctx.Done():
			return errors.New("the machine is busy")
		case <-time.After(50 * time.Millisecond):
		}
	}
	for stuck := 0; stuck < 3; {
		found, settled, err := s.collectCrewLocked(ctx, hostID)
		if err != nil || found == 0 {
			return err
		}
		if settled > 0 {
			stuck = 0
		} else {
			stuck++
		}
	}
	return errors.New("it is unclear whose crew some of them are from")
}

// collectCrewLocked asks a machine once, without waking it. It returns how many
// reports the machine had, and how many of those it needn't keep any longer.
func (s *Server) collectCrewLocked(ctx context.Context, hostID string) (found, settled int, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	before, err := s.crewLinksByThread(ctx, hostID)
	if err != nil {
		return 0, 0, err
	}
	call := func(p crewCollectRequest, out any) error {
		return s.callCrewHost(ctx, hostID, methodCrewCollect, p, out)
	}
	if s.isRemoteHost(hostID) {
		cli, err := s.hosts.NoWakePeerClient(ctx, hostID)
		if err != nil {
			return 0, 0, err
		}
		call = func(p crewCollectRequest, out any) error { return cli.Call(ctx, methodCrewCollect, p, out) }
	}
	var res crewCollectResponse
	if err := call(crewCollectRequest{}, &res); err != nil {
		return 0, 0, err
	}
	links, err := s.syncCrewLinks(ctx, hostID, res, before)
	if err != nil || len(res.Reports) == 0 {
		return 0, 0, err
	}
	// A machine speaks only for the crew that the hub has there, and only to
	// those they work for. Those that leave may finish what they had to say.
	mayReport := func(l store.CrewLink, known bool, target string) bool {
		return known && target != "" && (target == l.CaptainID || target == l.ParentThreadID)
	}
	var allowed []store.CrewReport
	var ids []string
	for _, r := range res.Reports {
		id := r.ID
		was, had := before[r.ThreadID]
		is, has := links[r.ThreadID]
		// One to a Captain that the hub doesn't have the thread with goes to the one
		// that it does, or did.
		l := cmp.Or(is, was)
		if l.Replaces != "" {
			continue // Whose crew it is isn't settled.
		}
		if l.Leaving || slices.ContainsFunc(res.Threads, func(t store.CrewLink) bool {
			return t.ThreadID == r.ThreadID && t.CaptainID == r.TargetID
		}) {
			if _, err := s.captain(ctx, r.TargetID); err == nil && l.CaptainID != "" && r.TargetID != l.ParentThreadID {
				r.TargetID = l.CaptainID
			}
		}
		if mayReport(was, had, r.TargetID) || mayReport(is, has, r.TargetID) {
			if !mayReport(is, has, r.TargetID) {
				is = was
			}
			if r.TargetID == is.CaptainID {
				// One that the hub gave to that thread, which can't take it.
				returned, err := s.store.ReturnCrewReport(ctx, id, r.ThreadID, r.TargetID)
				if err != nil {
					return len(res.Reports), 0, err
				}
				if returned {
					ids = append(ids, id)
					continue
				}
			}
			// Machines can't answer for each other's reports either.
			r.ID = hostID + "/" + id
			var p orchestrator.CrewReportPayload
			_ = json.Unmarshal(r.Payload, &p)
			p.CaptainID = is.CaptainID // not what the machine says
			r.Payload, _ = json.Marshal(p)
			allowed = append(allowed, r)
		} else if slices.ContainsFunc(res.Threads, func(t store.CrewLink) bool {
			return t.ThreadID == r.ThreadID && (!has || is.CaptainID != t.CaptainID)
		}) || !s.knowsTarget(ctx, r.TargetID) {
			continue // The next collection settles whose crew it is, or another hub does.
		}
		ids = append(ids, id)
	}
	if err := s.store.ReceiveCrewReports(ctx, allowed); err != nil {
		return len(res.Reports), 0, err
	}
	return len(res.Reports), len(ids), call(crewCollectRequest{Confirm: ids}, nil)
}

// knowsTarget reports whether a refused report is for a thread that the hub knows,
// if only as deleted. Of others it can't tell that nobody waits for the report.
func (s *Server) knowsTarget(ctx context.Context, threadID string) bool {
	_, noThread := s.captain(ctx, threadID)
	_, noLink := s.store.LastCrewLink(ctx, threadID)
	return noThread == nil || noLink == nil || s.store.ThreadDeleted(threadID)
}

func (s *Server) crewLinksByThread(ctx context.Context, hostID string) (map[string]store.CrewLink, error) {
	links, err := s.store.AllCrewLinks(ctx)
	out := map[string]store.CrewLink{}
	for _, l := range links {
		if l.HostID == hostID {
			out[l.ThreadID] = l
		}
	}
	return out, err
}

// syncCrewLinks brings the links of a machine in line with the threads that are
// there, and returns them. The hub decides whose crew a thread is. before are
// the links from before the machine was asked: what changed since then says
// nothing about its answer.
func (s *Server) syncCrewLinks(ctx context.Context, hostID string, res crewCollectResponse, before map[string]store.CrewLink) (map[string]store.CrewLink, error) {
	links, err := s.crewLinksByThread(ctx, hostID)
	if err != nil {
		return nil, err
	}
	changed, there, captains := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for id, l := range links {
		if !l.Leaving && l.Replaces != "" {
			if err := s.askForCrew(ctx, l, func(req peerCrewRequest) error { return s.correctCrew(ctx, hostID, req) }); err == nil {
				l.Replaces, changed[l.CaptainID] = "", true
				links[id] = l
			} else if err != errCrewUnanswered {
				s.tellCaptainOfRefusal(ctx, l, err)
				delete(links, id)
			}
		}
		if l.Active() {
			captains[l.CaptainID] = true
		}
	}
	// Its last reports have to be stored before a link goes.
	pending := func(threadID string) bool {
		return len(res.Reports) >= store.CrewNewsLimit || slices.ContainsFunc(res.Reports, func(r store.CrewReport) bool { return r.ThreadID == threadID })
	}
	for _, t := range res.Threads {
		there[t.ThreadID] = true
		l, known := links[t.ThreadID]
		if known && l.Leaving && l.CaptainID != t.CaptainID && l == before[t.ThreadID] && !pending(t.ThreadID) {
			// It has left. The hub has no record of the crew that it is in now.
			if err := s.store.DropCrewLink(ctx, l); err != nil {
				return nil, err
			}
			delete(links, t.ThreadID)
			known = false
		}
		_, err := s.captain(ctx, t.CaptainID)
		switch {
		case s.launches.stoppedCrew(t.ThreadID):
			s.dropStoppedCrew(t.ThreadID)
		case before[t.ThreadID].Replaces != "", known && l.Replaces != "":
			// The list may be from before the machine agreed.
		case known && l.Leaving:
			if l.CaptainID == t.CaptainID {
				s.tellCrewToLeave(ctx, hostID, t)
			}
		case known && l.CaptainID != t.CaptainID:
			if captain, err := s.captain(ctx, l.CaptainID); err == nil {
				err = s.correctCrew(ctx, hostID, joinCrewRequest(t.ThreadID, s.crewCaptain(ctx, captain, l.ParentThreadID), []string{t.CaptainID}))
				if err != nil && mapRPCError(err).Code == protocol.ErrCodeInvalidRequest {
					if _, told := s.oldCrewHosts.LoadOrStore(hostID, true); !told {
						log.Printf("crew on %s: its Nova is too old to correct whose crew a thread there is. Update it.", hostID)
					}
				}
			}
		case !known && !captains[t.CaptainID]:
			if err == nil { // Else it can be a Captain of another hub.
				s.tellCrewToLeave(ctx, hostID, t)
			}
		case known:
			if !l.Starting && (l.Title != t.Title || l.Archived != t.Archived) {
				l.Title, l.Archived = t.Title, t.Archived
				if err := s.store.DescribeCrewLink(ctx, l.ThreadID, l.Title, l.Archived); err != nil {
					return nil, err
				}
				links[t.ThreadID], changed[l.CaptainID] = l, true
			}
		default:
			// Crew there started more crew beside them. A machine can't claim a
			// thread that is somewhere else, or a parent that isn't its own.
			if owner := s.resolveThreadHost(ctx, t.ThreadID); owner != hostID && (owner != "" || s.isRemoteHost(hostID)) {
				continue
			}
			if parent, ok := links[t.ParentThreadID]; !ok || !parent.Active() || parent.CaptainID != t.CaptainID {
				t.ParentThreadID = t.CaptainID
			}
			t.HostID = hostID
			if err := s.store.AddCrewLink(ctx, t); err != nil {
				return nil, err
			}
			links[t.ThreadID], changed[t.CaptainID] = t, true
		}
	}
	for id, l := range links {
		if pending(id) {
			continue
		}
		// Its machine may still be making it for a hub that is gone. A link from
		// the future is from a clock that was wrong, so it says nothing.
		if age := time.Since(l.CreatedAt); !l.Leaving && age >= 0 && age < crewCreateLimit {
			continue
		}
		if old, ok := before[id]; ok && !there[id] && !old.Starting && old.Leaving == l.Leaving && old.Replaces == l.Replaces && old.CaptainID == l.CaptainID {
			if err := s.store.DropCrewLink(ctx, l); err != nil {
				return nil, err
			}
			delete(links, id)
			changed[l.CaptainID] = true
		}
	}
	for id := range changed {
		s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, id, protocol.HintScopes{ThreadID: id})
	}
	return links, nil
}

// tellCaptainOfRefusal stores the news that a thread won't join after all.
func (s *Server) tellCaptainOfRefusal(ctx context.Context, l store.CrewLink, err error) {
	raw, _ := json.Marshal(orchestrator.CrewReportPayload{Message: &protocol.ThreadNotifyParams{
		FromTitle: l.Title, State: "failed", Summary: "This thread didn't join the crew: " + mapRPCError(err).Message,
	}})
	now := time.Now()
	_ = s.store.ReceiveCrewReports(ctx, []store.CrewReport{{ID: fmt.Sprintf("join:%s@%d", l.ThreadID, now.UnixNano()), ThreadID: l.ThreadID, TargetID: l.CaptainID, Payload: raw, CreatedAt: now}})
}

// captainInstead returns the Captain to tell if the crew thread that r is for can't be.
func captainInstead(r store.CrewReport) string {
	var p orchestrator.CrewReportPayload
	_ = json.Unmarshal(r.Payload, &p)
	return p.CaptainID
}

func (s *Server) isCrewOf(ctx context.Context, captainID, threadID string) bool {
	if l, err := s.store.CrewLink(ctx, threadID); err == nil {
		return l.CaptainID == captainID
	}
	t, err := s.store.GetThread(ctx, threadID)
	return err == nil && t.CaptainID == captainID
}

// undeliverable gives reports to the Captain, or is done with those for the Captain.
func (s *Server) undeliverable(ctx context.Context, reports ...store.CrewReport) {
	for _, r := range reports {
		if id := captainInstead(r); id != "" && id != r.TargetID {
			_ = s.store.RetargetCrewReport(ctx, r.ID, r.TargetID, id)
		} else {
			_ = s.store.MarkCrewReportsDelivered(ctx, r.TargetID, []string{r.ID})
		}
	}
}

func (s *Server) deliverCrewReports(ctx context.Context) {
	reports, err := s.store.UndeliveredCrewReports(ctx)
	if err != nil || len(reports) == 0 {
		return
	}
	var order []string
	byTarget := map[string][]store.CrewReport{}
	for _, r := range reports {
		if id := captainInstead(r); id != "" && id != r.TargetID && !s.isCrewOf(ctx, id, r.TargetID) {
			s.undeliverable(ctx, r) // The Captain gets it with the next delivery.
			continue
		}
		if byTarget[r.TargetID] == nil {
			order = append(order, r.TargetID)
		}
		byTarget[r.TargetID] = append(byTarget[r.TargetID], r)
	}
	for _, target := range order {
		// Nobody gets those for a Captain that is no longer on record.
		hostID := ""
		if _, err := s.store.GetThread(ctx, target); err == nil {
			hostID = s.resolveThreadHost(ctx, target)
		} else if hostID, err = s.crewOnRecord(ctx, target); err != nil {
			continue
		}
		if hostID != "" {
			s.deliverElsewhere(target, hostID, byTarget[target])
			continue
		}
		if err := s.engine.TellCrewNews(ctx, target); err != nil {
			log.Printf("crew reports to %s: %v", target, err)
		}
	}
}
