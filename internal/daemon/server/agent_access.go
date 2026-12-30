package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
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

// agentCeiling is the most that an agent may allow whatever it makes, changes
// or starts: what its own thread runs with.
func (s *Server) agentCeiling(ctx context.Context) protocol.PermissionMode {
	if own := s.agentSelf(ctx); own.ID != "" {
		return s.effectivePermissionMode(ctx, own)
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
	most, err := hosts.AccessOf(ctx, own, s.store.GetPreferences)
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

// sameCrew reports whether own may direct target since both work in one crew, of
// which either may be the Captain. Of a thread elsewhere only the ID is needed.
func (s *Server) sameCrew(ctx context.Context, own, target protocol.Thread) bool {
	mine := s.crewCaptainOf(ctx, own)
	return mine != "" && (mine == target.ID || mine == s.crewCaptainOf(ctx, target))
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
	if th, ok := s.launches.crewThread(t.ID); ok && len(on) == 0 {
		return th.CaptainID
	}
	return t.CaptainID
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
		mode = lowerPermissionMode(mode, s.effectivePermissionMode(ctx, own))
	}
	return mode
}

// heldElsewhere is a refusal about a thread of another machine. The hub may know
// that it is crew.
type heldElsewhere struct{ error }

func (e heldElsewhere) Unwrap() error { return e.error }

// mayDrive refuses an agent's call that would have a thread with more rights
// work for it, unless both are in one crew. advice completes "ask the user to
// … themselves".
func (s *Server) mayDrive(ctx context.Context, targetID, advice string) error {
	targetID = strings.TrimSpace(targetID)
	own := s.agentSelf(ctx)
	if targetID == "" || targetID == own.ID {
		return nil
	}
	target, err := s.store.GetThread(ctx, targetID)
	if th, ok := s.launches.crewThread(targetID); ok { // Not started yet.
		target, err = th, nil
	}
	target.ID = targetID
	if s.sameCrew(ctx, own, target) {
		return nil
	}
	held := forbidden("thread %q may do more than you; ask the user to %s themselves", targetID, advice)
	mode := protocol.PermissionMode("")
	switch {
	case err == nil && !s.isRemoteHost(target.HostID):
		mode = s.drivenPermissionMode(ctx, target)
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return held
	default:
		hostID := s.resolveThreadHost(ctx, targetID)
		if hostID == "" {
			if err != nil {
				return nil // The handler reports the missing thread.
			}
			// A remote subagent that is still a draft lives here.
			mode = s.effectivePermissionMode(ctx, target)
			break
		}
		if _, gone := s.deletedMachine(hostID); gone {
			return nil // It can't do anything; the handler says why.
		}
		held = heldElsewhere{held}
		if mode = s.recordedMode(ctx, targetID); mode != protocol.PermissionFullAccess {
			// A turn may still run with more. Only for that its machine's word counts.
			_, _ = s.hosts.Connect(ctx, hostID)
			var there protocol.Thread
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: targetID}, &there); err != nil {
				return held
			}
			if mode = higherPermissionMode(higherPermissionMode(mode, there.PermissionMode), there.LivePermissionMode); isUnsetMode(there.PermissionMode) {
				mode = protocol.PermissionFullAccess // Its default, which only that machine knows.
			}
		}
	}
	top, _, ok := serverPermissionModeRank(s.agentCeiling(ctx))
	want, _, known := serverPermissionModeRank(mode)
	if !ok || !known || want > top {
		return held
	}
	return nil
}

// agentCaller is the agent that makes a call. ID is empty if it proved none.
type agentCaller struct {
	ID, CaptainID string
	Mode          protocol.PermissionMode
}

// callTarget is the thread that an agent's call is about, all found at once by
// resolveTarget. The check decides by nothing else, and the call goes to HostID
// (empty for this machine) and nowhere else. CaptainID is that of the crew it is
// in, or its own if it is a Captain. A thread whose machine is Gone does nothing.
type callTarget struct {
	ID, HostID, ParentID, CaptainID string
	Found, Gone                     bool
	Mode                            protocol.PermissionMode // the most it may do
}

type callTargetKey struct{}

// resolveTarget finds the thread id. If it is on another machine, records here
// count only if they name that one, and it has a parent only if both agree on it.
// Without one the thread counts as having full access, and nothing is woken.
func (s *Server) resolveTarget(ctx context.Context, id string) callTarget {
	id = strings.TrimSpace(id)
	t := callTarget{ID: id, HostID: s.remoteID(s.resolveThreadHost(ctx, id)), Mode: protocol.PermissionFullAccess}
	row, err := s.store.GetThread(ctx, id)
	if t.HostID == "" {
		if th, ok := s.launches.crewThread(id); ok { // Not started yet.
			row, err = th, nil
		}
		if t.Found = err == nil; t.Found {
			t.ParentID, t.CaptainID, t.Mode = row.ParentThreadID, s.crewCaptainOf(ctx, row, ""), s.drivenPermissionMode(ctx, row)
		}
		return t
	}
	_, t.Gone = s.deletedMachine(t.HostID)
	t.Found = true
	known, recorded := protocol.Thread{ID: id}, protocol.PermissionMode("")
	child := err == nil && row.Subagent != nil && row.HostID == t.HostID
	if child {
		recorded = row.PermissionMode
	} else if captain, err := s.store.RemoteCaptain(ctx, id); err == nil && captain.HostID == t.HostID {
		known.Kind, recorded = protocol.ThreadKindCaptain, captain.PermissionMode
	}
	t.CaptainID = s.crewCaptainOf(ctx, known, t.HostID)
	if t.Gone || !child && (isUnsetMode(recorded) || recorded == protocol.PermissionFullAccess) {
		return t
	}
	_, _ = s.hosts.Connect(ctx, t.HostID)
	var there protocol.Thread
	if err := s.proxyTypedRPC(ctx, t.HostID, protocol.MethodThreadGet, protocol.IDParams{ID: id}, &there); err != nil || there.ID != id {
		return t
	}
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

// mayAdd is the rule for adding t to the crew of captainID, which has to be the
// agent's own. Sharing a crew is what lets threads direct each other. An agent
// takes none out of another crew, which the write itself makes sure of as well.
func (by agentCaller) mayAdd(t callTarget, captainID string) error {
	if by.CaptainID == "" || captainID != by.CaptainID {
		return errNotOwnCrew
	}
	if t.CaptainID != "" && t.CaptainID != captainID {
		return fmt.Errorf("%w: the thread is in another crew", store.ErrConflict)
	}
	return by.mayDrive(t, "add it to the crew")
}

// resolveAgentEnd returns the check of an agent's call that stops or archives a
// thread or adds it to a crew, and the context to carry the call out with: in it the thread stays
// where it was found, whatever becomes known of it meanwhile.
func (s *Server) resolveAgentEnd(ctx context.Context, req protocol.Request) (context.Context, func() error) {
	p, err := decodeParams[struct{ ID, ThreadID, ParentThreadID, CaptainID string }](req.Params)
	var id, advice string
	switch req.Method {
	case protocol.MethodThreadArchive:
		id, advice = p.ID, "archive it"
	case protocol.MethodThreadStop:
		id, advice = p.ThreadID, "stop it"
	case protocol.MethodSubagentStop:
		id, advice = p.ParentThreadID, "stop its subagents"
	case protocol.MethodCaptainCrewAdd:
		id = p.ThreadID
	default:
		return ctx, func() error { return nil }
	}
	if err != nil {
		return ctx, func() error { return err }
	}
	own, t := s.agentSelf(ctx), s.resolveTarget(ctx, id)
	by := agentCaller{ID: own.ID, CaptainID: s.crewCaptainOf(ctx, own), Mode: s.agentCeiling(ctx)}
	return context.WithValue(ctx, callTargetKey{}, t), func() error {
		if req.Method == protocol.MethodCaptainCrewAdd {
			return by.mayAdd(t, p.CaptainID)
		}
		return by.mayEnd(t, advice)
	}
}

// mayReport is mayDrive for messages, which a thread may also send up to the
// parent that started it: its result goes there anyway.
func (s *Server) mayReport(ctx context.Context, targetID string) error {
	if own := s.agentSelf(ctx); own.ParentThreadID != "" && own.ParentThreadID == strings.TrimSpace(targetID) {
		return nil
	}
	return s.mayDrive(ctx, targetID, "send it there")
}

// askToSend has the user asked about a message that the agent may not send by
// itself, for held, if the agent will wait for the answer.
func (s *Server) askToSend(ctx context.Context, p protocol.MessageSendParams, held error) error {
	own := s.agentSelf(ctx)
	if !p.MayAskUser || own.ID == "" {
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
// was checked, so a field given twice can't slip past the check.
func (s *Server) holdAgentRPC(ctx context.Context, req protocol.Request) (protocol.Request, error) {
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
		return req, s.holdSubagentTurn(ctx, req)
	case protocol.MethodMessageSend:
		p, err := decodeParams[protocol.MessageSendParams](req.Params)
		if err != nil {
			return req, err
		}
		if err := s.mayReport(ctx, p.ThreadID); err != nil {
			return req, s.askToSend(ctx, p, err)
		}
		return req, s.beforeAgentSend(ctx, p.ThreadID, p.Text)
	case protocol.MethodThreadNotify:
		p, err := decodeParams[protocol.ThreadNotifyParams](req.Params)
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
		if err := s.mayReport(ctx, p.ThreadID); err != nil {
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
	case protocol.MethodThreadUpdate:
		p, err := decodeParams[protocol.ThreadUpdateParams](req.Params)
		if err != nil {
			return req, err
		}
		return req, s.mayDrive(ctx, p.ID, "change it")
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
	// All that a crew may do comes with being in it.
	if p.CaptainID != "" {
		if err := s.isOwnCrew(ctx, p.CaptainID); err != nil {
			return nil, err
		}
	}
	// A child reports to its parent, so naming one with more rights would be a way
	// to have that one work.
	if err := s.mayDrive(ctx, p.ParentThreadID, "start it there"); err != nil {
		return nil, err
	}
	ceiling := s.agentCeiling(ctx)
	if !isUnsetMode(p.PermissionMode) {
		p.PermissionMode, err = enforceServerPermissionCeiling(ceiling, p.PermissionMode)
		return p, err
	}
	upID := strings.TrimSpace(firstString(p.ParentThreadID, p.CaptainID))
	up := protocol.Thread{PermissionMode: protocol.PermissionSupervised}
	if upID != "" {
		if hostID := s.resolveThreadHost(ctx, upID); hostID != "" {
			_, _ = s.hosts.Connect(ctx, hostID)
			err = s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: upID}, &up)
		} else {
			up, err = s.store.GetThread(ctx, upID)
			up.PermissionMode = s.effectivePermissionMode(ctx, up)
		}
		if err != nil {
			return nil, forbidden("parent thread %q not found", upID)
		}
	}
	p.PermissionMode = lowerPermissionMode(ceiling, up.PermissionMode)
	return p, nil
}

func (s *Server) holdSubagentParent(ctx context.Context, parentID string) error {
	if s.resolveThreadHost(ctx, parentID) != "" {
		// An agent works on the host of its own thread, so this isn't its.
		return forbidden("an agent can't direct subagents of a thread on another host")
	}
	return s.mayDrive(ctx, parentID, "start it there")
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
	if err := s.holdSubagentParent(ctx, p.ParentThreadID); err != nil {
		return nil, err
	}
	ceiling := s.agentCeiling(ctx)
	if !isUnsetMode(p.PermissionMode) {
		p.PermissionMode, err = enforceServerPermissionCeiling(ceiling, p.PermissionMode)
		return p, err
	}
	p.PermissionMode = ""
	if p.Ref != "" {
		// The draft keeps its mode, so its prompt isn't the agent's to change
		// if that is more than the agent has.
		if draft, derr := s.engine.ResolveSubagent(ctx, p.ParentThreadID, p.Ref); derr == nil {
			if _, err := enforceServerPermissionCeiling(ceiling, s.effectivePermissionMode(ctx, draft)); err != nil {
				return nil, err
			}
		}
		return p, nil
	}
	if parent, perr := s.store.GetThread(ctx, p.ParentThreadID); perr == nil {
		p.PermissionMode = lowerPermissionMode(ceiling, s.effectivePermissionMode(ctx, parent))
	}
	return p, nil
}

// holdSubagentTurn refuses to start or message a subagent that has more
// rights than the agent.
func (s *Server) holdSubagentTurn(ctx context.Context, req protocol.Request) error {
	p, err := decodeParams[struct {
		ParentThreadID string `json:"parentThreadId"`
		Ref            string `json:"ref"`
		ThreadID       string `json:"threadId"`
	}](req.Params)
	if err != nil {
		return err
	}
	if err := s.holdSubagentParent(ctx, p.ParentThreadID); err != nil {
		return err
	}
	ref := firstString(p.Ref, p.ThreadID)
	parent, err := s.engine.SubagentParent(ctx, p.ParentThreadID)
	if err != nil || ref == "" {
		return err
	}
	target, err := s.engine.ResolveSubagent(ctx, parent.ID, ref)
	if err != nil {
		// Perhaps one below a subagent on another host.
		base := ""
		if parent.Subagent != nil {
			base = parent.Subagent.Path
		}
		tree, terr := s.listSubagentTree(ctx, protocol.SubagentListParams{ParentThreadID: parent.ID, Tree: true})
		if terr != nil {
			return terr
		}
		var ok bool
		if target, ok = findSubagent(tree.Subagents, base, ref); !ok {
			return err // Not to the handler, which would look again.
		}
		if s.isRemoteHost(target.HostID) {
			target = protocol.Thread{HostID: target.HostID} // The rest is what its machine says.
		}
	}
	advice := "start it"
	if req.Method == protocol.MethodSubagentMessage {
		advice = "send it there"
	}
	// Starting a draft in the parent's workspace makes it read-only, but the
	// mode it was given still counts: placement is the caller's to choose.
	mode := s.drivenPermissionMode(ctx, target)
	if s.isRemoteHost(target.HostID) && isUnsetMode(target.PermissionMode) && mode != protocol.PermissionPlan {
		mode = protocol.PermissionFullAccess
	}
	if _, err := enforceServerPermissionCeiling(s.agentCeiling(ctx), mode); err != nil {
		return forbidden("subagent %q may do more than you; ask the user to %s themselves", ref, advice)
	}
	return nil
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
