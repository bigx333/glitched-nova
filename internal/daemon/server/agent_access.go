package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Every agent carries the same token, so the token says that an agent calls
// but not which. The thread comes from the proof that `nova mcp` sends when it
// connects (lifecycle.AgentThreadProof). A thread ID in the parameters is only
// a claim and never raises what a call may do.

type agentThreadContextKey struct{}

func withAgentThread(ctx context.Context, threadID string) context.Context {
	return context.WithValue(ctx, agentThreadContextKey{}, threadID)
}

func agentThreadFromContext(ctx context.Context) string {
	id, _ := ctx.Value(agentThreadContextKey{}).(string)
	return id
}

func forbidden(format string, args ...any) error {
	return protocol.NewRPCError(protocol.ErrCodeForbidden, fmt.Sprintf(format, args...), false)
}

func isUnsetMode(mode protocol.PermissionMode) bool {
	return strings.TrimSpace(string(mode)) == ""
}

// lowerPermissionMode returns the mode that allows less. An unknown mode
// allows least.
func lowerPermissionMode(a, b protocol.PermissionMode) protocol.PermissionMode {
	ra, na, ok := serverPermissionModeRank(a)
	if !ok {
		return a
	}
	rb, nb, ok := serverPermissionModeRank(b)
	if !ok {
		return b
	}
	if rb < ra {
		return nb
	}
	return na
}

// defaultPermissionMode is what a thread or automation without a mode of its
// own runs with today.
func (s *Server) defaultPermissionMode(ctx context.Context) protocol.PermissionMode {
	return s.effectivePermissionMode(ctx, protocol.Thread{})
}

// effectivePermissionMode is what a turn of a local thread runs with.
func (s *Server) effectivePermissionMode(ctx context.Context, t protocol.Thread) protocol.PermissionMode {
	mode, err := hosts.AccessOf(ctx, t, s.store.GetPreferences)
	if err != nil {
		return protocol.PermissionSupervised
	}
	return mode
}

// drivenPermissionMode is the most that a message to a local thread can use: a
// running turn keeps the mode it began with when the thread's is lowered.
func (s *Server) drivenPermissionMode(ctx context.Context, t protocol.Thread) protocol.PermissionMode {
	return higherPermissionMode(s.effectivePermissionMode(ctx, t), s.livePermissionMode(t))
}

func (s *Server) livePermissionMode(t protocol.Thread) protocol.PermissionMode {
	return higherPermissionMode(s.engine.LivePermissionModes(t))
}

// higherPermissionMode returns live if a turn runs with it and it allows more.
func higherPermissionMode(mode, live protocol.PermissionMode) protocol.PermissionMode {
	saved, _, known := serverPermissionModeRank(mode)
	if running, _, ok := serverPermissionModeRank(live); ok && known && live != "" && running > saved {
		return live
	}
	return mode
}

// agentSelf returns the calling agent's own thread. Its ID is empty when the
// caller did not prove one.
func (s *Server) agentSelf(ctx context.Context) protocol.Thread {
	if id := agentThreadFromContext(ctx); id != "" {
		if t, err := s.store.GetThread(ctx, id); err == nil {
			return t
		}
	}
	return protocol.Thread{}
}

// ownAccess is the most that the agent of own, a local thread, may use now. A
// turn that carries out a plan keeps to what the user picked for that.
func (s *Server) ownAccess(ctx context.Context, own protocol.Thread) (protocol.PermissionMode, error) {
	mode, err := hosts.AccessOf(ctx, own, s.store.GetPreferences)
	if picked := s.engine.PickedAccess(own.ID); err == nil && picked != "" {
		mode = lowerPermissionMode(mode, picked)
	}
	return mode, err
}

// agentCeiling is the most that an agent may allow whatever it makes, changes
// or starts: what its own thread runs with.
func (s *Server) agentCeiling(ctx context.Context) protocol.PermissionMode {
	if own := s.agentSelf(ctx); own.ID != "" {
		if mode, err := s.ownAccess(ctx, own); err == nil {
			return mode
		}
	}
	return protocol.PermissionSupervised
}

// accessToSend is asked, or the default if that is blank, for a thread on
// another machine. An agent gives no more than it has by now, and the hub has
// that on record too if the thread is the Captain captainID.
func (s *Server) accessToSend(ctx context.Context, asked protocol.PermissionMode, captainID string) (protocol.PermissionMode, error) {
	mode, err := hosts.AccessOf(ctx, protocol.Thread{PermissionMode: asked}, s.store.GetPreferences)
	id := agentThreadFromContext(ctx)
	if err != nil || rpcScopeFromContext(ctx) != protocol.ScopeAgent || id == "" {
		return mode, err // Without a thread of its own, an agent was held to Supervised.
	}
	own, err := s.store.GetThread(ctx, id)
	if err != nil {
		return "", err
	}
	most, err := s.ownAccess(ctx, own)
	if err != nil {
		return "", err
	}
	if most.AllowsLess(mode) {
		mode = most
		if captainID != "" {
			err = s.store.SetRemoteCaptainMode(ctx, captainID, mode)
		}
	}
	return mode, err
}

// crewCaptainOf is the Captain in whose crew t works, or t if it is one. Only
// here is it decided which record counts: the hub's link if there is one, which
// gives no rights once the thread leaves. Its machine may not know of that yet,
// and its start may still go on. With on, t is all that is known of the thread on
// that machine, and a link to another one says nothing about it.
func (s *Server) crewCaptainOf(ctx context.Context, t protocol.Thread, on ...string) string {
	if t.Kind == protocol.ThreadKindCaptain {
		return t.ID
	}
	link, err := s.store.LastCrewLink(ctx, t.ID)
	if err == nil && link.Active() && (len(on) == 0 || s.remoteID(link.HostID) == on[0]) {
		return link.CaptainID
	} else if !errors.Is(err, store.ErrNotFound) {
		return ""
	}
	if len(on) == 0 {
		if th, ok := s.unstartedCrew(ctx, t.ID); ok {
			return th.CaptainID
		}
	}
	return t.CaptainID
}

// crewByRecord returns a function that gives the threads that other machines list
// the Captain that crewCaptainOf says, and keeps those of captainID if it is set.
// A machine can be asleep and not know yet that a thread has left its crew.
func (s *Server) crewByRecord(ctx context.Context, captainID string) (func([]protocol.Thread) []protocol.Thread, error) {
	all, err := s.store.AllCrewLinks(ctx)
	if err != nil {
		return nil, err
	}
	links := make(map[string]store.CrewLink, len(all))
	for _, l := range all {
		links[l.ThreadID] = l
	}
	return func(threads []protocol.Thread) []protocol.Thread {
		for i := range threads {
			th := &threads[i]
			if l, ok := links[th.ID]; ok && th.Kind != protocol.ThreadKindCaptain {
				th.CaptainID = ""
				if l.Active() && s.remoteID(l.HostID) == th.HostID {
					th.CaptainID = l.CaptainID
				}
			}
		}
		return slices.DeleteFunc(threads, func(th protocol.Thread) bool { return captainID != "" && th.CaptainID != captainID })
	}, nil
}

// recordedMode is the most that a thread on another machine may do, by what the
// hub knows itself. That machine could say anything.
func (s *Server) recordedMode(ctx context.Context, threadID string) protocol.PermissionMode {
	th, _ := s.store.GetThread(ctx, threadID) // A subagent has a row here.
	mode := th.PermissionMode
	if captain, err := s.store.RemoteCaptain(ctx, threadID); err == nil {
		mode = captain.PermissionMode
	}
	if isUnsetMode(mode) {
		return protocol.PermissionFullAccess
	}
	return mode
}

// remoteCeiling is the most that an agent may give a thread on another machine,
// which says that it has mode.
func (s *Server) remoteCeiling(ctx context.Context, threadID string, mode protocol.PermissionMode) protocol.PermissionMode {
	mode = lowerPermissionMode(mode, s.recordedMode(ctx, threadID))
	if own := s.agentSelf(ctx); own.ID != "" {
		mode = lowerPermissionMode(mode, s.agentCeiling(ctx))
	}
	return mode
}

// heldElsewhere is a refusal about a thread of another machine. The hub may know
// that it is crew.
type heldElsewhere struct{ error }

func (e heldElsewhere) Unwrap() error { return e.error }

// agentCaller is the agent that makes a call. ID is empty if it proved none.
type agentCaller struct {
	ID, ParentID, CaptainID string
	Mode                    protocol.PermissionMode
}

// callTarget is a thread that an agent's call is about, all found at once by
// resolveTarget. The check decides by nothing else, and the call goes to HostID
// (empty for this machine) and nowhere else. CaptainID is that of the crew it is
// in, or its own if it is a Captain. A thread whose machine is Gone does nothing.
// Here says that this machine has a row of it. Thread is what its own machine says
// of it, with the access it has there, and is empty if that wasn't asked.
type callTarget struct {
	ID, HostID, ParentID, CaptainID string
	Crew                            string // the Captain, if only its crew lets the caller reach it
	Found, Gone, Here               bool
	Mode                            protocol.PermissionMode // the most it may do
	Thread                          protocol.Thread
}

type callTargetsKey struct{}

// resolveTarget finds the thread id. If it is on another machine, records here
// count only if they name that one, and it has a parent only if both agree on it.
// Without one the thread counts as having full access, and nothing is woken,
// unless the caller needs the Thread.
func (s *Server) resolveTarget(ctx context.Context, id string, needThread bool) callTarget {
	id = strings.TrimSpace(id)
	t := callTarget{ID: id, HostID: s.remoteID(s.resolveThreadHost(ctx, id)), Mode: protocol.PermissionFullAccess}
	row, err := s.store.GetThread(ctx, id)
	if t.HostID == "" {
		if errors.Is(err, store.ErrNotFound) { // Whatever a launch says, a thread that is here has its own access.
			if th, ok := s.unstartedCrew(ctx, id); ok {
				row, err = th, nil
			}
		}
		if t.Found = err == nil; t.Found {
			t.Here, t.Thread = true, row
			t.Thread.PermissionMode = s.effectivePermissionMode(ctx, row)
			t.ParentID, t.CaptainID, t.Mode = row.ParentThreadID, s.crewCaptainOf(ctx, row, ""), s.drivenPermissionMode(ctx, row)
		}
		return t
	}
	_, t.Gone = s.deletedMachine(t.HostID)
	t.Found = true
	known, recorded := protocol.Thread{ID: id}, protocol.PermissionMode("")
	child := err == nil && row.Subagent != nil && row.HostID == t.HostID
	t.Here = child
	if child {
		recorded = row.PermissionMode
	} else if captain, err := s.store.RemoteCaptain(ctx, id); err == nil && captain.HostID == t.HostID {
		known.Kind, recorded = protocol.ThreadKindCaptain, captain.PermissionMode
	}
	t.CaptainID = s.crewCaptainOf(ctx, known, t.HostID)
	if t.Gone || !child && !needThread && (isUnsetMode(recorded) || recorded == protocol.PermissionFullAccess) {
		return t
	}
	_, _ = s.hosts.Connect(ctx, t.HostID)
	var there protocol.Thread
	if err := s.proxyTypedRPC(ctx, t.HostID, protocol.MethodThreadGet, protocol.IDParams{ID: id}, &there); err != nil || there.ID != id {
		return t
	}
	t.Thread = there
	if child && there.ParentThreadID == row.ParentThreadID {
		t.ParentID = row.ParentThreadID
	}
	if !isUnsetMode(recorded) && !isUnsetMode(there.PermissionMode) { // Else a default, which only that machine knows.
		// The machine could say anything, so its word only counts for more.
		t.Mode = higherPermissionMode(higherPermissionMode(recorded, there.PermissionMode), there.LivePermissionMode)
	}
	return t
}

// remoteID is hostID, or empty if that is this machine.
func (s *Server) remoteID(hostID string) string {
	if s.isRemoteHost(hostID) {
		return hostID
	}
	return ""
}

// mayDrive is the rule for having t work: it may do no more than the agent, or
// both are in one crew. It sees only what was resolved, and so can't look again.
func (by agentCaller) mayDrive(t callTarget, advice string) error {
	top, _, ok := serverPermissionModeRank(by.Mode)
	want, _, known := serverPermissionModeRank(t.Mode)
	switch {
	case t.ID == "" || t.Gone: // The handler says what is wrong.
		return nil
	case !t.Found: // Nothing was checked, so only the hub may take the call.
		return heldElsewhere{fmt.Errorf("%w: thread %s", store.ErrNotFound, t.ID)}
	case t.HostID == "" && t.ID == by.ID, by.CaptainID != "" && by.CaptainID == t.CaptainID, ok && known && want <= top:
		return nil
	}
	return heldElsewhere{forbidden("thread %q may do more than you; ask the user to %s themselves", t.ID, advice)}
}

// mayEnd is mayDrive for stopping or archiving t, which its parent may do too,
// whatever t may do itself.
func (by agentCaller) mayEnd(t callTarget, advice string) error {
	if by.ID != "" && by.ID == t.ParentID {
		return nil
	}
	return by.mayDrive(t, advice)
}

// mayReport is mayDrive for messages, which a thread may also send up to the one
// that started it: its result goes there anyway. That one can be elsewhere, where
// only the hub can bring it, and then t isn't found.
func (by agentCaller) mayReport(t callTarget, advice string) error {
	if t.ID != "" && (t.ID == by.ParentID || !t.Found && t.ID == by.CaptainID) {
		return nil
	}
	return by.mayDrive(t, advice)
}

// mayStart is mayDrive for starting a thread for t. The caller's own Captain can be
// elsewhere, and t then isn't found.
func (by agentCaller) mayStart(t callTarget, advice string) error {
	if t.ID != "" && !t.Found && t.ID == by.CaptainID {
		return nil
	} else if t.ID != "" && !t.Found {
		return forbidden("parent thread %q not found", t.ID)
	}
	return by.mayDrive(t, advice)
}

// mayStartCrew is the rule for the parent of a new thread in the crew of captain. The
// hub reports to that by its ID, so it is the caller or found in the crew, as the
// Captain is too.
func (by agentCaller) mayStartCrew(parent, captain callTarget) error {
	if captain.ID == "" || parent.ID == "" || parent.ID == by.ID || parent.CaptainID == captain.ID {
		return nil
	}
	return fmt.Errorf("%w: thread %s in the crew of %s", store.ErrNotFound, parent.ID, captain.ID)
}

// mayManage is mayDrive for the parent of a subagent. An agent works on the host
// of its own thread, so one elsewhere isn't its.
func (by agentCaller) mayManage(t callTarget, advice string) error {
	if t.HostID != "" {
		return forbidden("an agent can't direct subagents of a thread on another host")
	}
	return by.mayDrive(t, advice)
}

// mayAdd is mayDrive for adding t to the agent's crew. Sharing a crew is what lets
// threads direct each other. An agent takes none out of another crew, which the
// write itself makes sure of as well.
func (by agentCaller) mayAdd(t callTarget, advice string) error {
	if t.CaptainID != "" && t.CaptainID != by.CaptainID {
		return fmt.Errorf("%w: the thread is in another crew", store.ErrConflict)
	}
	return by.mayDrive(t, advice)
}

// actsOn are the methods in which an agent has another thread do something, with
// the parameters that name it and the rule for that.
var actsOn = map[string]struct {
	params []string
	rule   func(agentCaller, callTarget, string) error
	advice string
}{
	protocol.MethodThreadArchive:  {[]string{"id"}, agentCaller.mayEnd, "archive it"},
	protocol.MethodThreadStop:     {[]string{"threadId"}, agentCaller.mayEnd, "stop it"},
	protocol.MethodSubagentStop:   {[]string{"parentThreadId"}, agentCaller.mayEnd, "stop its subagents"},
	protocol.MethodMessageSend:    {[]string{"threadId"}, agentCaller.mayReport, "send it there"},
	protocol.MethodThreadNotify:   {[]string{"threadId"}, agentCaller.mayReport, "send it there"},
	protocol.MethodThreadUpdate:   {[]string{"id"}, agentCaller.mayDrive, "change it"},
	protocol.MethodCaptainCrewAdd: {[]string{"threadId"}, agentCaller.mayAdd, "add it to the crew"},
	// A child reports to its parent and shares its Captain's crew, so naming a
	// thread with more rights would be a way to have that one work.
	protocol.MethodThreadCreate:    {[]string{"parentThreadId", "captainId"}, agentCaller.mayStart, "start it there"},
	protocol.MethodSubagentDraft:   {[]string{"parentThreadId"}, agentCaller.mayManage, "start it there"},
	protocol.MethodSubagentStart:   {[]string{"parentThreadId"}, agentCaller.mayManage, "start it there"},
	protocol.MethodSubagentMessage: {[]string{"parentThreadId"}, agentCaller.mayManage, "start it there"},
}

// resolveTargets finds the threads that an agent's call acts on. It returns the
// check of the call, and the context to carry it out with: in it they stay where
// they were found, whatever becomes known of them meanwhile.
func (s *Server) resolveTargets(ctx context.Context, req protocol.Request) (context.Context, func() error) {
	call, ok := actsOn[req.Method]
	if !ok {
		return ctx, func() error { return nil }
	}
	p, err := decodeParams[struct{ ID, ThreadID, ParentThreadID, CaptainID string }](req.Params)
	if err != nil {
		return ctx, func() error { return err }
	}
	ids := map[string]string{"id": p.ID, "threadId": p.ThreadID, "parentThreadId": p.ParentThreadID, "captainId": p.CaptainID}
	own := s.agentSelf(ctx)
	by := agentCaller{ID: own.ID, ParentID: own.ParentThreadID, CaptainID: s.crewCaptainOf(ctx, own), Mode: s.agentCeiling(ctx)}
	crew, _ := s.store.CrewCaptain(ctx, own.ID)
	var found []callTarget
	for _, name := range call.params {
		// The new thread gets no more access than the first of these has now.
		first := req.Method == protocol.MethodThreadCreate && len(found) == slices.IndexFunc(call.params, func(name string) bool { return strings.TrimSpace(ids[name]) != "" })
		t := s.resolveTarget(ctx, ids[name], first)
		if t.ID != "" && t.HostID == "" && (t.ID == crew.CaptainID || t.ID == crew.ParentThreadID) && t.CaptainID != crew.CaptainID {
			t = callTarget{ID: t.ID, Mode: protocol.PermissionFullAccess} // Elsewhere. One here outside the crew is a copy.
		}
		alone := t // As if it were in no crew. A Captain is no member of its own.
		if alone.CaptainID = ""; t.CaptainID != t.ID && call.rule(by, alone, call.advice) != nil {
			t.Crew = t.CaptainID
		}
		found = append(found, t)
	}
	return context.WithValue(ctx, callTargetsKey{}, found), func() error {
		// All that a crew may do comes with being in it.
		joins := req.Method == protocol.MethodCaptainCrewAdd || req.Method == protocol.MethodThreadCreate && p.CaptainID != ""
		if joins && (by.CaptainID == "" || p.CaptainID != by.CaptainID) {
			return errNotOwnCrew
		}
		for _, t := range found {
			if err := call.rule(by, t, call.advice); err != nil {
				return err
			}
		}
		if req.Method == protocol.MethodThreadCreate {
			return by.mayStartCrew(found[0], found[1])
		}
		return nil
	}
}

// targetIn returns what resolveTargets found for the thread id, if ctx is that of
// a call that acts on it.
func targetIn(ctx context.Context, id string) (callTarget, bool) {
	found, _ := ctx.Value(callTargetsKey{}).([]callTarget)
	i := slices.IndexFunc(found, func(t callTarget) bool { return t.ID == strings.TrimSpace(id) })
	if i < 0 {
		return callTarget{}, false
	}
	return found[i], true
}

// unstartedCrew is the crew thread id if its launch answers for it. One that failed
// may have made the thread all the same. That then answers for itself.
func (s *Server) unstartedCrew(ctx context.Context, id string) (protocol.Thread, bool) {
	th, ok := s.launches.crewThread(id)
	if !ok || th.LastError == "" {
		return th, ok
	}
	if _, err := s.store.GetThread(ctx, id); err == nil {
		return th, false
	}
	hostID := s.resolveThreadHost(ctx, id)
	return th, hostID == protocol.CloudProviderHostPrefix || !s.isRemoteHost(hostID)
}

// linkOn refuses to link a new thread on hostID to one of ids that wasn't found on
// that machine: it could only have a copy, which nobody checked.
func linkOn(ctx context.Context, hostID string, ids ...string) error {
	for _, id := range ids {
		if t, _ := targetIn(ctx, id); t.ID != "" && (!t.Found || t.HostID != hostID && (hostID != "" || !t.Here)) {
			return fmt.Errorf("%w: thread %s isn't on the machine of the new one", store.ErrNotFound, t.ID)
		}
	}
	return nil
}

// askToSend has the user asked about a message that the agent may not send by
// itself, for held, if the agent will wait for the answer.
func (s *Server) askToSend(ctx context.Context, p protocol.MessageSendParams, held error) error {
	own := s.agentSelf(ctx)
	if t, _ := targetIn(ctx, p.ThreadID); !p.MayAskUser || own.ID == "" || !t.Here || t.HostID != "" { // One here by now is a copy.
		return held
	}
	card, err := s.engine.AskToSend(ctx, own.ID, p, func(ctx context.Context, t protocol.Thread) (int, protocol.PermissionMode, bool) {
		return serverPermissionModeRank(s.drivenPermissionMode(ctx, t))
	})
	if errors.Is(err, store.ErrNotFound) {
		return held
	} else if err != nil {
		return err
	}
	e := protocol.NewRPCError(protocol.ErrCodeForbidden, fmt.Sprintf("thread %q may do more than you; the user is asked now whether to send it", p.ThreadID), false)
	e.Details, _ = json.Marshal(protocol.SendNeedsUser{RequestID: card.ID, NeedsUser: true})
	return e
}

func (s *Server) beforeAgentSend(ctx context.Context, targetID, text string) error {
	if own := s.agentSelf(ctx); own.ID != "" {
		if own.Kind == protocol.ThreadKindCaptain && targetID != own.ID && s.instaBoxCaptain(ctx, own.ID) && !s.isRemoteHost(s.resolveThreadHost(ctx, targetID)) {
			return forbidden("This Captain cannot restart local work. Queue it with crew_spawn on InstaBox.")
		}
		return s.engine.BeforeAgentSend(ctx, own.ID, targetID, text)
	}
	return nil
}

// ownThreadOnly are the methods whose thread is the author of what they make, or
// the one that asks. TestAgentMethodsAreClassified has what the others do.
var ownThreadOnly = map[string]bool{
	protocol.MethodRequestCreate:      true,
	protocol.MethodReplyActionCreate:  true,
	protocol.MethodVisualPublish:      true,
	protocol.MethodArtifactSave:       true,
	protocol.MethodArtifactAttachPR:   true,
	protocol.MethodPRAutopilotTrigger: true,
	protocol.MethodDriveSyncMount:     true,
}

// holdAgentRPC holds a call made with an agent's token to the rights of that
// agent's thread. It returns the call to carry out, written again from what
// was checked, so a field given twice can't slip past the check. mayAct is the
// check of resolveTargets.
func (s *Server) holdAgentRPC(ctx context.Context, req protocol.Request, mayAct func() error) (protocol.Request, error) {
	switch req.Method {
	case protocol.MethodThreadCreate, protocol.MethodSubagentDraft, protocol.MethodSubagentStart, protocol.MethodSubagentMessage, protocol.MethodTerminalCreate, protocol.MethodTerminalWrite, protocol.MethodGitCommit:
		if own := s.agentSelf(ctx); own.Kind == protocol.ThreadKindCaptain && s.instaBoxCaptain(ctx, own.ID) {
			return req, forbidden("Use crew_spawn to queue this work on InstaBox. Only the user can select local execution.")
		}
	}
	var (
		held any
		err  error
	)
	if ownThreadOnly[req.Method] {
		p, err := decodeParams[struct {
			ThreadID string `json:"threadId"`
		}](req.Params)
		if err != nil {
			return req, err
		}
		if own := agentThreadFromContext(ctx); own == "" || p.ThreadID != own {
			return req, forbidden("an agent can call %s only for its own thread", req.Method)
		}
	}
	if req.Method == protocol.MethodThreadNotify {
		p, err := decodeNotify(req.Params)
		if err != nil {
			return req, err
		}
		// First, and not by the recipient: another machine and the hub, which may
		// get a call that is refused here, see only this machine.
		own := s.agentSelf(ctx)
		p.FromThreadID, p.FromTitle = own.ID, firstString(own.Title, own.Code, own.ID)
		if req.Params, err = json.Marshal(p); err != nil {
			return req, err
		}
	}
	if refused := mayAct(); refused != nil {
		if req.Method == protocol.MethodMessageSend {
			p, err := decodeParams[protocol.MessageSendParams](req.Params)
			if err != nil {
				return req, err
			}
			return req, s.askToSend(ctx, p, refused)
		}
		return req, refused
	}
	switch req.Method {
	case protocol.MethodAutomationCreate:
		held, err = s.holdAutomationCreate(ctx, req)
	case protocol.MethodAutomationUpdate:
		held, err = s.holdAutomationUpdate(ctx, req)
	case protocol.MethodAutomationTrigger:
		held, err = s.holdAutomationTrigger(ctx, req)
	case protocol.MethodThreadCreate:
		held, err = s.holdThreadCreate(ctx, req)
	case protocol.MethodSubagentDraft:
		held, err = s.holdSubagentDraft(ctx, req)
	case protocol.MethodSubagentStart, protocol.MethodSubagentMessage:
		held, err = s.holdSubagentTurn(ctx, req)
	case protocol.MethodMessageSend:
		p, err := decodeParams[protocol.MessageSendParams](req.Params)
		if err != nil {
			return req, err
		}
		return req, s.beforeAgentSend(ctx, p.ThreadID, p.Text)
	case protocol.MethodThreadNotify:
		p, err := decodeNotify(req.Params)
		if err != nil {
			return req, err
		}
		return req, s.beforeAgentSend(ctx, p.ThreadID, p.Summary)
	case protocol.MethodRequestCreate:
		p, err := decodeParams[protocol.RequestCreateParams](req.Params)
		if err != nil {
			return req, err
		}
		if p.Kind == protocol.RequestKindEnvRequest {
			own, err := s.store.GetThread(ctx, p.ThreadID)
			if err != nil {
				return req, err
			}
			if own.ParentThreadID != "" || own.Kind == protocol.ThreadKindSubagent {
				return req, forbidden("a child thread can't ask the user for credentials; ask the thread that started it")
			}
		}
		held = p
	case protocol.MethodMemorySave:
		p, err := decodeParams[protocol.MemorySaveParams](req.Params)
		if err != nil {
			return req, err
		}
		p.SourceThreadID = agentThreadFromContext(ctx)
		held = p
	case protocol.MethodReplyActionCreate:
		p, err := decodeParams[protocol.ReplyActionCreateParams](req.Params)
		if err != nil {
			return req, err
		}
		p.RunID = "" // That of the reply, which the handler finds if none is named.
		if p.MessageID != "" {
			msg, err := s.store.GetMessage(ctx, p.MessageID)
			if err != nil || msg.ThreadID != p.ThreadID || msg.Role != protocol.RoleAssistant {
				return req, forbidden("an agent can add buttons only to its own replies")
			}
			p.RunID = msg.RunID
		}
		held = p
	case protocol.MethodCaptainCrewRemove:
		p, err := decodeParams[protocol.CaptainCrewParams](req.Params)
		if err != nil {
			return req, err
		}
		return req, s.isOwnCrew(ctx, p.CaptainID)
	default:
		return req, nil
	}
	if err != nil {
		return req, err
	}
	raw, err := json.Marshal(held)
	if err != nil {
		return req, err
	}
	req.Params = raw
	return req, nil
}

var errNotOwnCrew = forbidden("an agent may only change its own Captain's crew")

// isOwnCrew refuses an agent's call that would change the crew of another Captain
// than its own, or itself.
func (s *Server) isOwnCrew(ctx context.Context, captainID string) error {
	if mine := s.crewCaptainOf(ctx, s.agentSelf(ctx)); mine == "" || captainID != mine {
		return errNotOwnCrew
	}
	return nil
}

// --- Automations ---

// An automation runs later and on its own, so the mode is checked whenever an
// agent makes, changes or starts one. A mode left out is stored as it is now:
// a default raised later must not raise the agent's prompt with it.

func (s *Server) holdAutomationCreate(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.AutomationCreateParams](req.Params)
	if err != nil {
		return nil, err
	}
	p.PermissionMode, err = s.holdAutomationMode(ctx, p.PermissionMode)
	return p, err
}

func (s *Server) holdAutomationUpdate(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.AutomationUpdateParams](req.Params)
	if err != nil {
		return nil, err
	}
	var mode protocol.PermissionMode
	if p.PermissionMode != nil {
		mode, err = s.holdAutomationMode(ctx, *p.PermissionMode)
	} else {
		mode, err = s.checkAutomationMode(ctx, p.ID)
	}
	p.PermissionMode = &mode
	return p, err
}

func (s *Server) holdAutomationTrigger(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.IDParams](req.Params)
	if err != nil {
		return nil, err
	}
	_, err = s.checkAutomationMode(ctx, p.ID)
	return p, err
}

func (s *Server) holdAutomationMode(ctx context.Context, asked protocol.PermissionMode) (protocol.PermissionMode, error) {
	ceiling := s.agentCeiling(ctx)
	if isUnsetMode(asked) {
		return lowerPermissionMode(ceiling, s.defaultPermissionMode(ctx)), nil
	}
	return enforceServerPermissionCeiling(ceiling, asked)
}

// checkAutomationMode refuses an automation whose runs may do more than the
// agent, and returns the mode they have.
func (s *Server) checkAutomationMode(ctx context.Context, id string) (protocol.PermissionMode, error) {
	auto, err := s.store.GetAutomation(ctx, id)
	if err != nil {
		return "", err
	}
	mode := auto.PermissionMode
	if isUnsetMode(mode) {
		mode = s.defaultPermissionMode(ctx)
	}
	return enforceServerPermissionCeiling(s.agentCeiling(ctx), mode)
}

// --- Threads and subagents ---

func (s *Server) holdThreadCreate(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.ThreadCreateParams](req.Params)
	if err != nil {
		return nil, err
	}
	p.ID = ""
	ceiling := s.agentCeiling(ctx)
	if !isUnsetMode(p.PermissionMode) {
		p.PermissionMode, err = enforceServerPermissionCeiling(ceiling, p.PermissionMode)
		return p, err
	}
	upID := strings.TrimSpace(firstString(p.ParentThreadID, p.CaptainID))
	up := protocol.Thread{PermissionMode: protocol.PermissionSupervised}
	if upID != "" {
		t, _ := targetIn(ctx, upID)
		if up = t.Thread; up.ID == "" {
			return nil, forbidden("parent thread %q not found", upID)
		}
	}
	p.PermissionMode = lowerPermissionMode(ceiling, up.PermissionMode)
	return p, nil
}

func (s *Server) holdSubagentDraft(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.SubagentDraftParams](req.Params)
	if err != nil {
		return nil, err
	}
	alias, err := decodeParams[struct {
		ThreadID string `json:"threadId"`
	}](req.Params)
	if err != nil {
		return nil, err
	}
	p.Ref = firstString(p.Ref, alias.ThreadID)
	parent, target, err := s.resolveSubagent(ctx, p.ParentThreadID, p.Ref)
	if err != nil {
		return nil, err
	}
	p.Ref = target.ID // The handler looks it up again.
	ceiling := s.agentCeiling(ctx)
	if !isUnsetMode(p.PermissionMode) {
		p.PermissionMode, err = enforceServerPermissionCeiling(ceiling, p.PermissionMode)
		return p, err
	}
	p.PermissionMode = ""
	if p.Ref != "" {
		// The draft keeps its mode, so its prompt isn't the agent's to change
		// if that is more than the agent has.
		_, err := enforceServerPermissionCeiling(ceiling, s.subagentMode(ctx, target))
		return p, err
	}
	p.PermissionMode = lowerPermissionMode(ceiling, s.effectivePermissionMode(ctx, parent))
	return p, nil
}

// resolveSubagent returns the parent and its subagent ref, which can also be one
// below a subagent on another host. Of that only the ID and the host count.
func (s *Server) resolveSubagent(ctx context.Context, parentID, ref string) (parent, target protocol.Thread, err error) {
	parent, err = s.engine.SubagentParent(ctx, parentID)
	if err != nil || ref == "" {
		return parent, target, err
	}
	if target, err = s.engine.ResolveSubagent(ctx, parent.ID, ref); err == nil {
		return parent, target, nil
	}
	base := ""
	if parent.Subagent != nil {
		base = parent.Subagent.Path
	}
	tree, terr := s.listSubagentTree(ctx, protocol.SubagentListParams{ParentThreadID: parent.ID, Tree: true})
	if terr != nil {
		return parent, target, terr
	}
	target, ok := findSubagent(tree.Subagents, base, ref)
	if !ok {
		return parent, target, err // Not to the handler, which would look again.
	}
	if s.isRemoteHost(target.HostID) {
		target = protocol.Thread{ID: target.ID, HostID: target.HostID} // The rest is what its machine says.
	}
	return parent, target, nil
}

// subagentMode is the most that a subagent may do. Elsewhere the default is one
// that only its machine knows, except for what still goes there with that of here.
func (s *Server) subagentMode(ctx context.Context, t protocol.Thread) protocol.PermissionMode {
	mode := s.drivenPermissionMode(ctx, t)
	known := t.Subagent != nil && (t.Subagent.Placement == protocol.SubagentPlacementShared || t.Subagent.Status == protocol.SubagentStatusDraft)
	if s.isRemoteHost(t.HostID) && isUnsetMode(t.PermissionMode) && (!known || mode != protocol.PermissionPlan) {
		return protocol.PermissionFullAccess
	}
	return mode
}

// holdSubagentTurn refuses to start or message a subagent that has more
// rights than the agent.
func (s *Server) holdSubagentTurn(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[struct {
		protocol.SubagentStartParams
		ThreadID string `json:"threadId"`
	}](req.Params)
	if err != nil {
		return nil, err
	}
	ref := firstString(p.Ref, p.ThreadID)
	_, target, err := s.resolveSubagent(ctx, p.ParentThreadID, ref)
	if err != nil {
		return nil, err
	}
	// Starting a draft in the parent's workspace makes it read-only, but the
	// mode it was given still counts: placement is the caller's to choose.
	advice := "start it"
	if req.Method == protocol.MethodSubagentMessage {
		advice = "send it there"
	}
	if _, err := enforceServerPermissionCeiling(s.agentCeiling(ctx), s.subagentMode(ctx, target)); ref != "" && err != nil {
		return nil, forbidden("subagent %q may do more than you; ask the user to %s themselves", ref, advice)
	}
	if p.Ref = target.ID; req.Method == protocol.MethodSubagentStart {
		return p.SubagentStartParams, nil
	}
	m, err := decodeParams[protocol.SubagentMessageParams](req.Params)
	m.Ref = target.ID
	return m, err
}

// --- Files ---

// An agent works on the host of its own thread, so nothing elsewhere is its.
var errAgentElsewhere = forbidden("an agent can only look into its own workspace")

// agentRoots returns the folders an agent may read through the daemon, with
// links resolved: its thread's workspace, which holds the mounted Drive too,
// and its scratch folder.
func (s *Server) agentRoots(ctx context.Context) ([]string, protocol.Thread, error) {
	own := s.agentSelf(ctx)
	if own.ID == "" {
		return nil, own, forbidden("the agent's own thread is not known")
	}
	dir := own.WorktreePath
	if strings.TrimSpace(dir) == "" && own.ProjectID != "" {
		if proj, err := s.store.GetProject(ctx, own.ProjectID); err == nil {
			dir = proj.RootPath
		}
	}
	dirs := []string{dir}
	if dataDir := s.canonicalDataDir(); dataDir != "" {
		dirs = append(dirs, filepath.Join(dataDir, "scratch", own.ID))
	}
	var roots []string
	for _, d := range dirs {
		if canon, err := canonicalWorkspacePath(d); err == nil {
			roots = append(roots, canon)
		}
	}
	return roots, own, nil
}

// agentPath resolves the links of raw and refuses what is outside the agent's
// folders.
func (s *Server) agentPath(ctx context.Context, raw string) (string, error) {
	roots, _, err := s.agentRoots(ctx)
	if err != nil {
		return "", err
	}
	// Later steps trim paths, which could name another folder.
	if target, cerr := canonicalWorkspacePath(raw); cerr == nil && strings.TrimSpace(target) == target {
		for _, root := range roots {
			if isPathWithin(target, root) {
				return target, nil
			}
		}
	}
	return "", forbidden("%q is outside the agent's workspace", raw)
}

// agentGitDir is agentPath for a repository. A .git file can point anywhere,
// so the repository must also be the workspace's or its project's.
func (s *Server) agentGitDir(ctx context.Context, raw string) (string, error) {
	dir, err := s.agentPath(ctx, raw)
	if err != nil {
		return "", err
	}
	known, own, err := s.agentRoots(ctx)
	if err != nil {
		return "", err
	}
	found, err := s.git.CheckoutIdentity(ctx, dir)
	if err != nil {
		return "", err
	}
	if own.ProjectID != "" {
		if proj, perr := s.store.GetProject(ctx, own.ProjectID); perr == nil && strings.TrimSpace(proj.RootPath) != "" {
			if home, herr := s.git.CheckoutIdentity(ctx, proj.RootPath); herr == nil {
				known = append(known, home.CommonGitDir)
			}
		}
	}
	if isPathWithin(dir, found.Path) {
		for _, root := range known {
			if isPathWithin(found.CommonGitDir, root) {
				return dir, nil
			}
		}
	}
	return "", forbidden("%q belongs to a repository outside the agent's workspace", raw)
}
