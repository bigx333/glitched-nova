package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Agents on a sandbox run crew on other machines through the hub. The sandbox
// asks over the connection that the hub opened to it, so the hub knows which
// machine asks. Which thread there asks is only that machine's word.

const (
	hubRPCPrefix     = "/hub/rpc/"
	hubHelloPath     = hubRPCPrefix + "hello"
	hubCallPath      = hubRPCPrefix + "call"
	hubCallWait      = 5 * time.Second
	hubCallLimit     = 16 << 20
	crewDeliverRetry = 10 * time.Second
	captainCheckWait = 15 * time.Second
)

// hubCall is an agent's call that its sandbox passes on to the hub.
type hubCall struct {
	Method    string          `json:"method"`
	CommandID string          `json:"commandId,omitempty"`
	Params    json.RawMessage `json:"params"`
	ThreadID  string          `json:"threadId"` // of the agent
	// Mode is the most that the agent may allow.
	Mode protocol.PermissionMode `json:"mode"`
	// Captain is set when the agent's Captain, or itself, is on this sandbox.
	Captain *store.CaptainCard `json:"captain,omitempty"`
	// Project is the one that new crew work on, unless they share a machine.
	Project *protocol.LaunchProject `json:"project,omitempty"`
}

type hubReply struct {
	Result json.RawMessage    `json:"result,omitempty"`
	Error  *protocol.RPCError `json:"error,omitempty"`
}

// --- On the sandbox ---

var errNotManaged = errors.New("the hub doesn't manage this machine")

func hubAway() error {
	return protocol.NewRPCError(protocol.ErrCodeUnavailable, "The Nova hub can't be reached, so crew on other machines can't be started or reached. Nothing was queued. Try again when it is back.", true)
}

// onManagedSandbox reports whether a hub made this machine. Then crew never run
// beside their Captain here.
func (s *Server) onManagedSandbox() bool {
	return s.cfg.SandboxGitHub != nil || s.hubManages.Load()
}

// greetHub finds out whether the hub that has connected made this machine.
func (s *Server) greetHub(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.pool.WaitRelay(ctx); err != nil {
			return
		}
		status, _, err := s.askHub(ctx, hubHelloPath, nil)
		if err == nil {
			s.hubManages.Store(status == http.StatusOK)
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) askHub(ctx context.Context, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, accountpool.RelayBaseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	resp, err := s.pool.RelayClient(hubCallWait).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, hubCallLimit))
	return resp.StatusCode, raw, err
}

// refuseCrewHere keeps new crew off a sandbox that their Captain runs on.
func (s *Server) refuseCrewHere(ctx context.Context, captainID string) error {
	if captainID == "" || !s.onManagedSandbox() {
		return nil
	}
	if captain, err := s.store.GetThread(ctx, captainID); err != nil || captain.Kind != protocol.ThreadKindCaptain {
		return nil
	}
	return refuse(protocol.ErrCodeForbidden, onCaptainsVM)
}

// viaHub passes an agent's call about crew on to the hub. It reports false when
// the call is one for this machine.
func (s *Server) viaHub(ctx context.Context, req protocol.Request) (any, bool, error) {
	if rpcScopeFromContext(ctx) != protocol.ScopeAgent {
		return nil, false, nil
	}
	call := hubCall{Method: req.Method, CommandID: req.CommandID, Params: req.Params}
	var start protocol.CrewStartParams
	var target, captainID string
	switch req.Method {
	case protocol.MethodCaptainCrewStart:
		if err := protocol.UnmarshalParams(req.Params, &start); err != nil {
			return nil, false, nil // The handler says what is wrong.
		}
	case protocol.MethodCaptainCrewList, protocol.MethodThreadGet, protocol.MethodThreadArchive, protocol.MethodThreadUpdate:
		var p protocol.IDParams
		_ = protocol.UnmarshalParams(req.Params, &p)
		target = p.ID
	case protocol.MethodCaptainCrewRemove, protocol.MethodThreadStop, protocol.MethodMessageList, protocol.MethodMessageSend, protocol.MethodThreadNotify:
		var p struct {
			CaptainID string `json:"captainId"`
			ThreadID  string `json:"threadId"`
		}
		_ = protocol.UnmarshalParams(req.Params, &p)
		target, captainID = p.ThreadID, p.CaptainID
	default:
		return nil, false, nil
	}
	own := s.agentSelf(ctx)
	mine := own.CaptainID
	if own.Kind == protocol.ThreadKindCaptain {
		mine = own.ID
	}
	if mine == "" || (captainID != "" && captainID != mine) {
		return nil, false, nil
	}
	captain, cerr := s.store.GetThread(ctx, mine)
	captainHere := cerr == nil
	switch req.Method {
	case protocol.MethodCaptainCrewStart:
	case protocol.MethodCaptainCrewList:
		if target != mine {
			return nil, false, nil
		}
	default:
		if _, err := s.store.GetThread(ctx, target); err == nil || target == "" {
			return nil, false, nil
		}
		if p, err := s.store.CrewCaptain(ctx, own.ID); err == nil && req.Method == protocol.MethodThreadNotify && (target == p.CaptainID || target == p.ParentThreadID) {
			return nil, false, nil // It waits here for the hub to collect it.
		}
	}
	if !s.onManagedSandbox() && !s.pool.RelayAttached() {
		return nil, false, nil
	}

	call.ThreadID, call.Mode = own.ID, s.effectivePermissionMode(ctx, own)
	if captainHere {
		captain.PermissionMode = s.effectivePermissionMode(ctx, captain)
		call.Captain = &store.CaptainCard{Thread: captain}
		if req.Method == protocol.MethodCaptainCrewStart || req.Method == protocol.MethodMessageSend {
			call.Captain.Rules = s.engine.CrewRules(ctx, captain)
		}
	}
	if req.Method == protocol.MethodCaptainCrewStart {
		if id := firstString(start.ProjectID, own.ProjectID, captain.ProjectID); id != "" {
			project, err := s.store.GetProject(ctx, id)
			if err != nil {
				return nil, true, err
			}
			call.Project = &protocol.LaunchProject{Name: project.Name, CloneURL: protocol.ProjectCloneURL(project), RepoIdentity: project.RepoIdentity}
		}
		inheritModel(&start, own)
		start.Effort = cmp.Or(start.Effort, own.Effort)
		raw, err := json.Marshal(start)
		if err != nil {
			return nil, true, err
		}
		call.Params = raw
	}
	res, err := s.callHub(ctx, call)
	if errors.Is(err, errNotManaged) {
		return nil, false, nil
	}
	if req.Method != protocol.MethodCaptainCrewList || !captainHere {
		return res, true, err
	}
	// Crew from before they had to be elsewhere may still be here.
	crew, lerr := s.listCrew(ctx, mine)
	if err != nil || lerr != nil {
		return nil, true, cmp.Or(err, lerr)
	}
	var there protocol.ThreadListResult
	if err := json.Unmarshal(res, &there); err != nil {
		return nil, true, err
	}
	crew = append(crew, there.Threads...)
	return protocol.ThreadListResult{Threads: crew, Total: len(crew)}, true, nil
}

func (s *Server) callHub(ctx context.Context, call hubCall) (json.RawMessage, error) {
	body, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	status, raw, err := s.askHub(ctx, hubCallPath, body)
	if err != nil {
		return nil, hubAway()
	}
	var reply hubReply
	switch {
	case status == http.StatusForbidden:
		return nil, errNotManaged
	case status == http.StatusNotFound:
		return nil, refuse(protocol.ErrCodeUnsupported, "The Nova hub runs an older version that can't run crew for a Captain on a VM. Update it first.")
	case status != http.StatusOK || json.Unmarshal(raw, &reply) != nil:
		return nil, hubAway()
	case reply.Error != nil:
		return nil, reply.Error
	}
	return reply.Result, nil
}

// --- On the hub ---

func (s *Server) serveHubRPC(w http.ResponseWriter, r *http.Request, hostID string) {
	if !s.managesSandbox(r.Context(), hostID) {
		http.Error(w, "not a managed sandbox", http.StatusForbidden)
		return
	}
	switch {
	case r.Method != http.MethodPost:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	case r.URL.Path == hubHelloPath:
	case r.URL.Path == hubCallPath:
		var call hubCall
		var reply hubReply
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, hubCallLimit)).Decode(&call); err != nil {
			reply.Error = protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "unreadable call", false)
		} else if res, err := s.answerSandbox(r.Context(), hostID, call); err != nil {
			reply.Error = mapRPCError(err)
		} else if reply.Result, err = json.Marshal(res); err != nil {
			reply.Error = mapRPCError(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	default:
		http.NotFound(w, r)
	}
}

// captainOfCaller returns whose crew an agent on hostID may work with: its
// Captain's, or its own. Threads of other machines can't be named.
func (s *Server) captainOfCaller(ctx context.Context, hostID string, call hubCall) (string, error) {
	held := forbidden("thread %q isn't a Captain or crew on this machine", call.ThreadID)
	if call.ThreadID != strings.TrimSpace(call.ThreadID) {
		return "", held // Some lookups would find another thread than others.
	}
	if link, err := s.store.CrewLink(ctx, call.ThreadID); err == nil {
		if link.HostID != hostID || link.Leaving {
			return "", held
		}
		return link.CaptainID, nil
	}
	if s.resolveThreadHost(ctx, call.ThreadID) != hostID {
		return "", held
	}
	known, err := s.store.RemoteCaptain(ctx, call.ThreadID)
	isNew := errors.Is(err, store.ErrNotFound)
	if err != nil && !isNew {
		return "", err
	}
	if !isNew && known.HostID != hostID {
		return "", held
	}
	if call.Captain == nil || call.Captain.Thread.ID != call.ThreadID || call.Captain.Thread.Kind != protocol.ThreadKindCaptain || call.Captain.Thread.Archived {
		return "", held
	}
	// What its machine says that it may do is never recorded: see unchosenMode.
	if isNew || call.Captain.Rules != "" || known.Thread.Title != call.Captain.Thread.Title {
		card := *call.Captain
		card.Rules = cmp.Or(card.Rules, known.Rules)
		if err := s.store.SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: hostID, CaptainCard: card}); err != nil {
			return "", err
		}
	}
	return call.ThreadID, nil
}

// answerSandbox does what an agent on one of the hub's sandboxes asks for, if
// that is about crew of its own Captain.
func (s *Server) answerSandbox(ctx context.Context, hostID string, call hubCall) (any, error) {
	captainID, err := s.captainOfCaller(ctx, hostID, call)
	if err != nil {
		return nil, err
	}
	captain, err := s.captain(ctx, captainID)
	if err != nil {
		return nil, err
	}
	// The checks here stand in for those on an agent of the hub.
	ctx = withRPCScope(ctx, protocol.ScopeFull)
	ceiling := lowerPermissionMode(s.effectivePermissionMode(ctx, captain), call.Mode)
	mayReach := func(threadID string) error {
		if link, err := s.store.CrewLink(ctx, threadID); err == nil && link.CaptainID == captainID && !link.Leaving {
			return nil
		}
		if th, ok := s.launches.crewThread(threadID); ok && th.CaptainID == captainID {
			return nil
		}
		return protocol.NewRPCError(protocol.ErrCodeNotFound, "thread "+threadID+" isn't crew of your Captain", false)
	}
	pass := func(threadID string, params any) (any, error) {
		if err := mayReach(threadID); err != nil {
			return nil, err
		}
		raw, err := protocol.MarshalParams(params)
		if err != nil {
			return nil, err
		}
		return s.dispatchRPC(ctx, protocol.Request{Method: call.Method, CommandID: call.CommandID, Params: raw})
	}

	switch call.Method {
	case protocol.MethodCaptainCrewStart:
		p, err := decodeParams[protocol.CrewStartParams](call.Params)
		if err != nil {
			return nil, err
		}
		p.CaptainID, p.ParentThreadID = captainID, call.ThreadID
		if call.Project == nil {
			p.ProjectID = ""
		}
		note := ""
		known, _ := s.store.RemoteCaptain(ctx, captainID)
		if _, err := enforceServerPermissionCeiling(captain.PermissionMode, cmp.Or(p.PermissionMode, call.Mode)); err != nil && known.HostID != "" && isUnsetMode(known.PermissionMode) {
			note = fmt.Sprintf("Nobody has chosen on the hub what this Captain may do, so its crew start with at most %s (%s). The user can give a crew thread more with the access picker in its chat. Crew of a new Captain made in the app get full access.", accessName(captain.PermissionMode), captain.PermissionMode)
			if !isUnsetMode(p.PermissionMode) {
				return nil, forbidden("%s", note)
			}
		}
		res, err := s.startCrew(ctx, p, captain, ceiling, call.Project)
		if started, ok := res.(protocol.CrewStartResult); ok {
			started.Note = note
			res = started
		}
		return res, err
	case protocol.MethodCaptainCrewList:
		crew, err := s.listCrew(ctx, captainID)
		return protocol.ThreadListResult{Threads: crew, Total: len(crew)}, err
	case protocol.MethodCaptainCrewRemove:
		p, err := decodeParams[protocol.CaptainCrewParams](call.Params)
		if err != nil {
			return nil, err
		}
		p.CaptainID = captainID
		return pass(p.ThreadID, p)
	case protocol.MethodThreadGet:
		p, err := decodeParams[protocol.IDParams](call.Params)
		if err != nil {
			return nil, err
		}
		if p.ID == captainID {
			return captain, nil
		}
		return pass(p.ID, p)
	case protocol.MethodThreadArchive:
		p, err := decodeParams[protocol.ThreadToggleParams](call.Params)
		if err != nil {
			return nil, err
		}
		return pass(p.ID, p)
	case protocol.MethodThreadUpdate:
		p, err := decodeParams[protocol.ThreadUpdateParams](call.Params)
		if err != nil {
			return nil, err
		}
		if p.Title == nil {
			return nil, forbidden("only the title of crew on another machine can be changed")
		}
		return pass(p.ID, protocol.ThreadUpdateParams{ID: p.ID, Title: p.Title, TitleCustom: p.TitleCustom})
	case protocol.MethodThreadStop:
		p, err := decodeParams[protocol.ThreadStopParams](call.Params)
		if err != nil {
			return nil, err
		}
		return pass(p.ThreadID, p)
	case protocol.MethodMessageList:
		p, err := decodeParams[protocol.MessageListParams](call.Params)
		if err != nil {
			return nil, err
		}
		return pass(p.ThreadID, p)
	case protocol.MethodMessageSend:
		p, err := decodeParams[protocol.MessageSendParams](call.Params)
		if err != nil {
			return nil, err
		}
		if len(p.AttachmentIDs) > 0 {
			return nil, refuse(protocol.ErrCodeUnsupported, "Attachments can't be sent to crew on another machine yet.")
		}
		if !isUnsetMode(p.PermissionMode) {
			p.PermissionMode = lowerPermissionMode(ceiling, p.PermissionMode)
		}
		p.MayAskUser = false
		ctx = withRPCScope(ctx, protocol.ScopeAgent) // No more rights than the thread has.
		return pass(p.ThreadID, p)
	case protocol.MethodThreadNotify:
		p, err := decodeParams[protocol.ThreadNotifyParams](call.Params)
		if err != nil {
			return nil, err
		}
		p.FromThreadID = call.ThreadID
		done, err := s.wakeCrewOf(ctx, p.ThreadID, mayReach)
		if err != nil {
			return nil, err
		}
		defer done()
		return pass(p.ThreadID, p)
	}
	return nil, forbidden("%s isn't available to sandboxes", call.Method)
}

// accessName is what the app calls a permission mode.
func accessName(mode protocol.PermissionMode) string {
	switch mode {
	case protocol.PermissionAutoEdit:
		return "\"Approve for me\""
	case protocol.PermissionPlan:
		return "plan mode"
	}
	return "\"Ask for approval\""
}

func (s *Server) wakeCrewOf(ctx context.Context, threadID string, mayReach func(string) error) (func(), error) {
	if err := mayReach(threadID); err != nil {
		return nil, err
	}
	link, err := s.store.CrewLink(ctx, threadID)
	if err != nil {
		return func() {}, nil // Still starting.
	}
	return s.wakeCrewVM(ctx, link.HostID)
}

// captain returns a Captain of the hub or of one of its sandboxes, the latter
// with the permission mode that the user gave it.
func (s *Server) captain(ctx context.Context, id string) (protocol.Thread, error) {
	th, err := s.store.GetThread(ctx, id)
	if !errors.Is(err, store.ErrNotFound) {
		return th, err
	}
	c, err := s.store.RemoteCaptain(ctx, id)
	if err != nil {
		return th, err
	}
	c.Thread.HostID, c.Thread.PermissionMode = c.HostID, c.PermissionMode
	if isUnsetMode(c.PermissionMode) {
		c.Thread.PermissionMode = s.unchosenMode(c.HostID)
	}
	return c.Thread, nil
}

// unchosenMode is what a Captain on a sandbox has while nobody has chosen that
// through the hub: "Approve for me". It is less if a Captain was asked for there
// with less, as this may be that one, before its machine has answered.
func (s *Server) unchosenMode(hostID string) protocol.PermissionMode {
	s.remoteIndexMu.RLock()
	defer s.remoteIndexMu.RUnlock()
	return lowerPermissionMode(protocol.PermissionAutoEdit, cmp.Or(s.askedCaptainModes[hostID], protocol.PermissionAutoEdit))
}

// askCaptainMode notes that a Captain with mode is about to be made on hostID.
func (s *Server) askCaptainMode(ctx context.Context, hostID string, mode protocol.PermissionMode) {
	if isUnsetMode(mode) {
		mode = s.defaultPermissionMode(ctx)
	}
	s.remoteIndexMu.Lock()
	defer s.remoteIndexMu.Unlock()
	s.askedCaptainModes[hostID] = lowerPermissionMode(cmp.Or(s.askedCaptainModes[hostID], mode), mode)
}

// keepCaptainMode stores the mode that was chosen through the hub for a thread on
// another machine, if that is a Captain on a sandbox. None is a choice too: the
// hub's default.
func (s *Server) keepCaptainMode(ctx context.Context, th protocol.Thread, hostID string, mode protocol.PermissionMode) error {
	if isUnsetMode(mode) {
		mode = s.defaultPermissionMode(ctx)
	}
	if _, err := s.store.RemoteCaptain(ctx, th.ID); errors.Is(err, store.ErrNotFound) && th.Kind == protocol.ThreadKindCaptain && s.managesSandbox(ctx, hostID) {
		if err := s.store.SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: hostID, PermissionMode: mode, CaptainCard: store.CaptainCard{Thread: th}}); err != nil {
			return err
		}
	}
	return s.store.SetRemoteCaptainMode(ctx, th.ID, mode)
}

// forgetCaptain lets go of the crew of a Captain on a sandbox that is no more.
func (s *Server) forgetCaptain(ctx context.Context, captainID string) {
	if _, err := s.store.RemoteCaptain(ctx, captainID); err == nil {
		s.releaseCrew(ctx, captainID)
		_ = s.store.DeleteRemoteCaptain(ctx, captainID)
	}
}

// deliverElsewhere hands reports to the machine of a Captain, or of the crew
// thread that started the one that reports. That machine keeps them until it
// has shown them, and ignores one it had before.
func (s *Server) deliverElsewhere(target, hostID string, reports []store.CrewReport) {
	if _, busy := s.crewDelivering.LoadOrStore(target, true); busy {
		return
	}
	s.goCleanup(func() {
		defer s.crewDelivering.Delete(target)
		ctx, cancel := context.WithTimeout(s.bgCtx, 2*time.Minute)
		defer cancel()
		err := s.prepareMessageHost(ctx, hostID)
		if err == nil {
			err = s.proxyTypedRPC(ctx, hostID, methodCrewPeer, peerCrewRequest{Deliver: reports}, nil)
		}
		var ids []string
		for _, r := range reports {
			ids = append(ids, r.ID)
		}
		if err == nil || errors.Is(err, store.ErrNotFound) || isNotFound(err) {
			_ = s.store.MarkCrewReportsDelivered(context.WithoutCancel(ctx), ids)
			return
		}
		log.Printf("crew reports to %s on %s: %v", target, hostID, err)
		select {
		case <-s.bgCtx.Done():
		case <-time.After(crewDeliverRetry):
		}
	})
}

// checkCaptains forgets Captains that were deleted or demoted on their own
// machine. It wakes none.
func (s *Server) checkCaptains(ctx context.Context) {
	var wg sync.WaitGroup
	for _, h := range s.onlineRemoteHosts(ctx) {
		if ids, _ := s.store.RemoteCaptainsOn(ctx, h.ID); len(ids) > 0 {
			wg.Go(func() { s.checkCaptainsOn(ctx, h.ID, ids) })
		}
	}
	wg.Wait()
}

func (s *Server) checkCaptainsOn(ctx context.Context, hostID string, ids []string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cli, err := s.hosts.NoWakePeerClient(ctx, hostID)
	if err != nil || cli == nil {
		return
	}
	for _, id := range ids {
		var th protocol.Thread
		err := cli.Call(ctx, protocol.MethodThreadGet, protocol.IDParams{ID: id}, &th)
		if isNotFound(err) || (err == nil && th.Kind != protocol.ThreadKindCaptain) {
			s.forgetCaptain(ctx, id)
		}
	}
}

func isNotFound(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound && !strings.Contains(rpcErr.Message, "unknown RPC method")
}

func (s *Server) forgetCaptainsOn(ctx context.Context, hostID string) {
	ids, _ := s.store.RemoteCaptainsOn(ctx, hostID)
	for _, id := range ids {
		s.forgetCaptain(ctx, id)
	}
}
