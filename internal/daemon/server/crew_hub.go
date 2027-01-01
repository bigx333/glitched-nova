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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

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
	hubFilesCallPath = hubRPCPrefix + "call-with-files" // an older hub would drop the files
	hubCaptainPath   = hubRPCPrefix + "place-captain"
	hubCallWait      = 5 * time.Second
	hubCallLimit     = 16 << 20
	crewDeliverRetry = 10 * time.Second
	crewStarterWait  = 10 * time.Minute // then the Captain gets its report; a Captain is tried for good
	captainCheckWait = 15 * time.Second
	captainMakeLimit = 10 * time.Minute
)

const notOnRecord = "The Nova hub has no record of this thread as a Captain, so it can't have crew on other machines. To put it on record, the user can right-click it in the sidebar of the Nova app and choose Make Captain."

// notOnRecordAnswer is what askForCaptain knows that by, also in an older novad.
const notOnRecordAnswer = "The Nova hub has no record of this thread as a Captain, so it can't have crew on other machines. The user can create a new Captain in the Nova app, which can. If this VM ran an older version of Nova when the Captain was made, update the VM first."

// errNotOnRecord answers a thread that only its own machine calls a Captain.
var errNotOnRecord = refuse(protocol.ErrCodeForbidden, notOnRecord)

const addedCrew = "The hub didn't start this thread itself, so it can't work with crew on other machines."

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
	// Files are the attachments that Params name. The hub fetches them.
	Files []protocol.Attachment `json:"files,omitempty"`
	// Placed is the ID of the captainAsk for a new Captain. An older novad has none.
	Placed string `json:"placed,omitempty"`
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

func captainNeedsHub() error {
	return protocol.NewRPCError(protocol.ErrCodeUnavailable, "The Nova hub can't be reached, so no Captain can be created. Try again when it is back.", true)
}

// onManagedSandbox reports whether a hub made this machine. Then crew never run
// beside their Captain here.
func (s *Server) onManagedSandbox() bool {
	return s.cfg.SandboxGitHub != nil || s.hubManages.Load()
}

// greetHub finds out whether the hub that has connected made this machine, and
// sends it changes to its issues until ctx ends, with the connection.
func (s *Server) greetHub(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.pool.WaitRelay(ctx); err != nil {
			return
		}
		status, _, err := s.askHub(ctx, hubCallWait, hubHelloPath, nil)
		if err == nil {
			s.hubManages.Store(status == http.StatusOK)
			s.agentSettings(ctx, "", "")
			s.sendIssueChanges(ctx)
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) askHub(ctx context.Context, wait time.Duration, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, accountpool.RelayBaseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	resp, err := s.pool.RelayClient(wait).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, hubCallLimit))
	return resp.StatusCode, raw, err
}

// hubTooOld adds to text, which says that the hub is too old for something, that
// the older novad that is connected may not be the hub that the user knows.
func (s *Server) hubTooOld(text string) string {
	if hub, connected := s.pool.RelayHub(); connected && hub.Outdated() {
		text += " The Nova connected as this machine's hub since " + hub.SinceText() + " is an older version. If the hub is up to date, another novad may be running with a copy of its data."
	}
	return text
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

// askForCaptain has the hub record a Captain that an agent here is about to make,
// and returns the ID and mode for it. The hub decides by its own record of the
// agent. Without one there is no ID, and mode is the most that the agent may give.
func (s *Server) askForCaptain(ctx context.Context, p protocol.CaptainCreateParams) (id string, mode protocol.PermissionMode, err error) {
	own := s.agentSelf(ctx)
	most := s.agentCeiling(ctx)
	unknown := lowerPermissionMode(protocol.PermissionSupervised, most)
	if own.Kind != protocol.ThreadKindCaptain {
		return "", unknown, nil
	}
	raw, err := json.Marshal(protocol.CaptainCreateParams{Title: p.Title, PermissionMode: p.PermissionMode})
	if err != nil {
		return "", "", err
	}
	placed, _ := ctx.Value(captainAskID{}).(string)
	res, err := s.callHub(ctx, hubCall{Method: protocol.MethodCaptainCreate, Params: raw, ThreadID: own.ID, Mode: most, Captain: &store.CaptainCard{Thread: own}, Placed: placed})
	var rpcErr *protocol.RPCError
	switch {
	case errors.Is(err, errNotManaged) || (errors.As(err, &rpcErr) && (rpcErr.Message == notOnRecordAnswer || rpcErr.Code == protocol.ErrCodeUnsupported)):
		return "", unknown, nil
	case errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeUnavailable:
		return "", "", captainNeedsHub()
	case err != nil:
		return "", "", err
	}
	var made protocol.Thread
	if err := json.Unmarshal(res, &made); err != nil {
		return "", "", err
	}
	return made.ID, made.PermissionMode, nil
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
	case protocol.MethodHostList:
		var p protocol.HostListParams
		if err := protocol.UnmarshalParams(req.Params, &p); err != nil || !p.ForCrew {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	own := s.agentSelf(ctx)
	mine := s.crewCaptainOf(ctx, own)
	if mine == "" || (captainID != "" && captainID != mine) {
		return nil, false, nil
	}
	captain, cerr := s.store.GetThread(ctx, mine)
	captainHere := cerr == nil
	switch req.Method {
	case protocol.MethodCaptainCrewStart, protocol.MethodHostList:
	case protocol.MethodCaptainCrewList:
		if target != mine {
			return nil, false, nil
		}
	default:
		_, err := s.store.GetThread(ctx, target)
		here := err == nil
		if t, ok := targetIn(ctx, target); ok {
			here = t.Here
		}
		if here || target == "" {
			return nil, false, nil
		}
		if p, err := s.store.CrewCaptain(ctx, own.ID); err == nil && req.Method == protocol.MethodThreadNotify && (target == p.CaptainID || target == p.ParentThreadID) {
			return nil, false, nil // It waits here for the hub to collect it.
		}
	}
	if !s.onManagedSandbox() && !s.pool.RelayAttached() {
		return nil, false, nil
	}

	call.ThreadID, call.Mode = own.ID, s.callingAccess(own, s.effectivePermissionMode(ctx, own))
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
			call.Project = launchProject(project)
			call.Project.CloneURL = s.cloneAddress(ctx, project) // The hub may not have the project.
		}
		inheritModel(&start, own)
		start.Effort = cmp.Or(start.Effort, own.Effort)
		raw, err := json.Marshal(start)
		if err != nil {
			return nil, true, err
		}
		call.Params = raw
	}
	var with struct {
		AttachmentIDs []string `json:"attachmentIds"`
	}
	if req.Method == protocol.MethodCaptainCrewStart || req.Method == protocol.MethodMessageSend {
		_ = protocol.UnmarshalParams(req.Params, &with)
	}
	for _, id := range with.AttachmentIDs {
		att, err := s.store.GetAttachment(ctx, id)
		if err != nil {
			return nil, true, fmt.Errorf("attachment %s: %w", id, err)
		}
		call.Files = append(call.Files, protocol.Attachment{ID: att.ID, Filename: att.Filename, MimeType: att.MimeType})
	}
	res, err := s.callHub(ctx, call)
	var rpcErr *protocol.RPCError
	if errors.Is(err, errNotManaged) || (errors.As(err, &rpcErr) && rpcErr.Message == addedCrew) {
		return nil, false, nil // What it can do on this machine alone.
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
	if len(call.Files) > 0 {
		return s.callHubAt(ctx, hubFilesCallPath, call)
	}
	return s.callHubAt(ctx, hubCallPath, call)
}

func (s *Server) callHubAt(ctx context.Context, path string, call any) (json.RawMessage, error) {
	body, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	status, raw, err := s.askHub(ctx, hubCallWait, path, body)
	if err != nil {
		return nil, hubAway()
	}
	var reply hubReply
	switch {
	case status == http.StatusForbidden:
		return nil, errNotManaged
	case status == http.StatusNotFound:
		return nil, refuse(protocol.ErrCodeUnsupported, "%s", s.hubTooOld("The Nova hub runs an older version that can't run crew for a Captain on a VM. Update it first."))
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
	case r.URL.Path == hubCallPath || r.URL.Path == hubFilesCallPath:
		answerHubCall(w, r, func(ctx context.Context, call hubCall) (any, error) { return s.answerSandbox(ctx, hostID, call) })
	case r.URL.Path == hubCaptainPath:
		answerHubCall(w, r, func(ctx context.Context, ask captainAsk) (any, error) { return s.answerCaptainAsk(ctx, hostID, ask) })
	case r.URL.Path == hubSettingsPath:
		answerHubCall(w, r, func(ctx context.Context, ask hubSettingsAsk) (any, error) { return s.agentSettingsHere(ctx, ask), nil })
	case r.URL.Path == hubIssueChangePath:
		answerHubCall(w, r, func(ctx context.Context, call hubIssueCall) (any, error) { return s.answerIssueChange(ctx, hostID, call) })
	case r.URL.Path == hubIssuesPath:
		answerHubCall(w, r, func(ctx context.Context, call hubIssueCall) (any, error) { return s.answerIssues(ctx, hostID, call) })
	default:
		http.NotFound(w, r)
	}
}

func answerHubCall[T any](w http.ResponseWriter, r *http.Request, answer func(context.Context, T) (any, error)) {
	var call T
	var reply hubReply
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, hubCallLimit)).Decode(&call); err != nil {
		reply.Error = protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "unreadable call", false)
	} else if res, err := answer(r.Context(), call); err != nil {
		reply.Error = mapRPCError(err)
	} else if reply.Result, err = json.Marshal(res); err != nil {
		reply.Error = mapRPCError(err)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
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
		if !link.ByHub {
			return "", refuse(protocol.ErrCodeForbidden, addedCrew)
		}
		return link.CaptainID, nil
	}
	known, err := s.store.RemoteCaptain(ctx, call.ThreadID)
	if errors.Is(err, store.ErrNotFound) {
		if s.resolveThreadHost(ctx, call.ThreadID) != hostID {
			return "", held
		}
		return "", errNotOnRecord
	} else if err != nil {
		return "", err
	}
	if known.HostID != hostID {
		return "", held
	}
	if call.Captain == nil || call.Captain.Thread.ID != call.ThreadID || call.Captain.Thread.Kind != protocol.ThreadKindCaptain || call.Captain.Thread.Archived {
		return "", held
	}
	// What its machine says that it may do is never recorded.
	if call.Captain.Rules != "" || known.Thread.Title != store.ThreadTitle(call.Captain.Thread.Title) {
		card := *call.Captain
		card.Rules = cmp.Or(card.Rules, known.Rules)
		if err := s.store.UpdateRemoteCaptain(ctx, hostID, card); errors.Is(err, store.ErrNotFound) {
			return "", errNotOnRecord
		} else if err != nil {
			return "", err
		}
	}
	return call.ThreadID, nil
}

// startingAnswers are the calls that a crew thread's launch answers until it runs.
var startingAnswers = []string{protocol.MethodThreadGet, protocol.MethodThreadStop, protocol.MethodThreadArchive, protocol.MethodMessageSend}

// answerSandbox does what an agent on one of the hub's sandboxes asks for, if
// that is about crew of its own Captain.
func (s *Server) answerSandbox(ctx context.Context, hostID string, call hubCall) (any, error) {
	// The sandbox makes a Captain that isn't on record all the same. Without a note
	// that it lets go, as for an older one, crew stay off it for as long as that may
	// take.
	notOnRecord := func() error {
		if !s.placements.holds(captainAsk{ID: call.Placed}.key(hostID)) {
			if _, err := s.answerCaptainAsk(ctx, hostID, captainAsk{ID: uuid.NewString()}); err != nil {
				return err
			}
		}
		return refuse(protocol.ErrCodeForbidden, notOnRecordAnswer)
	}
	captainID, err := s.captainOfCaller(ctx, hostID, call)
	if errors.Is(err, errNotOnRecord) && call.Method == protocol.MethodCaptainCrewList {
		return protocol.ThreadListResult{}, nil // Its older crew are on its own machine.
	}
	if errors.Is(err, errNotOnRecord) && call.Method == protocol.MethodCaptainCreate {
		return nil, notOnRecord()
	}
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
	// It returns where the thread is by the link that lets the Captain reach it. One
	// that is still starting is on no machine that anything can go to.
	mayReach := func(threadID string) (callTarget, error) {
		t := callTarget{ID: threadID, CaptainID: captainID, Crew: captainID, Found: true}
		th, launch := s.unstartedCrew(ctx, threadID) // First, as a start that ends leaves a link.
		link, err := s.store.CrewLink(ctx, threadID)
		linked := err == nil && link.CaptainID == captainID
		if !linked && !(launch && errors.Is(err, store.ErrNotFound) && s.crewCaptainOf(ctx, th) == captainID) {
			return t, protocol.NewRPCError(protocol.ErrCodeNotFound, "thread "+threadID+" isn't crew of your Captain", false)
		}
		if t.HostID = s.remoteID(link.HostID); !linked || launch && !s.mayBeMade(th) {
			t.HostID = protocol.CloudProviderHostPrefix
		}
		t.Here = t.HostID == ""
		return t, nil
	}
	// What the launch says of its failure is for the hub alone.
	notRunning := func(threadID string) error {
		if th, _ := s.launches.crewThread(threadID); th.LastError != "" {
			return refuse(protocol.ErrCodePrecondition, "This crew thread didn't start.")
		}
		return protocol.NewRPCError(protocol.ErrCodeConflict, "This crew thread is still starting. Try again once it runs.", true)
	}
	carry := func(ctx context.Context, t callTarget, params any) (any, error) {
		starting := t.HostID == protocol.CloudProviderHostPrefix
		if starting && !slices.Contains(startingAnswers, call.Method) {
			return nil, notRunning(t.ID)
		}
		ctx = context.WithValue(ctx, callTargetsKey{}, []callTarget{t})
		raw, err := protocol.MarshalParams(params)
		if err != nil {
			return nil, err
		}
		res, err := s.dispatchRPC(ctx, protocol.Request{Method: call.Method, CommandID: call.CommandID, Params: raw})
		if starting && err != nil { // Also if the launch ended since, and so no longer answers.
			return nil, notRunning(t.ID)
		}
		return res, s.asUnreached(t.HostID, err)
	}
	pass := func(threadID string, params any) (any, error) {
		t, err := mayReach(threadID)
		if err != nil {
			return nil, err
		}
		return carry(ctx, t, params)
	}

	switch call.Method {
	case protocol.MethodCaptainCreate:
		p, err := decodeParams[protocol.CaptainCreateParams](call.Params)
		if err != nil {
			return nil, err
		}
		if call.ThreadID != captainID {
			return nil, notOnRecord() // The hub keeps no mode of crew.
		}
		done, err := s.placeCaptain(ctx, hostID, "")
		defer done()
		if err != nil {
			return nil, err
		}
		if p.PermissionMode, err = enforceServerPermissionCeiling(ceiling, cmp.Or(p.PermissionMode, ceiling)); err != nil {
			return nil, err
		}
		// The VM makes it on its own, so no other call asks whether it may.
		leave, err := s.enterSandbox(ctx, hostID, "hub.captain.create")
		if err != nil {
			return nil, err
		}
		defer leave()
		return s.expectCaptain(ctx, hostID, p)
	case protocol.MethodCaptainCrewStart:
		p, err := decodeParams[protocol.CrewStartParams](call.Params)
		if err != nil {
			return nil, err
		}
		p.CaptainID, p.ParentThreadID = captainID, call.ThreadID
		if call.Project == nil {
			p.ProjectID = ""
		}
		if p.AttachmentIDs, err = s.fetchAttachments(ctx, hostID, "", p.AttachmentIDs, call.Files); err != nil {
			return nil, err
		}
		return s.startCrew(ctx, p, captain, ceiling, call.Project)
	case protocol.MethodHostList:
		p, err := decodeParams[protocol.HostListParams](call.Params)
		if err != nil {
			return nil, err
		}
		machines, err := s.machinesForAgent(ctx, captain, p.Kind)
		return protocol.HostListResult{Hosts: machines}, err
	case protocol.MethodCaptainCrewList:
		crew, err := s.listCrew(ctx, captainID)
		s.threadFacts(ctx, crew)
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
		t, err := mayReach(p.ThreadID)
		if err != nil {
			return nil, err
		}
		if p.AttachmentIDs, err = s.fetchAttachments(ctx, hostID, p.ThreadID, p.AttachmentIDs, call.Files); err != nil {
			return nil, err
		}
		if !isUnsetMode(p.PermissionMode) {
			p.PermissionMode = lowerPermissionMode(ceiling, p.PermissionMode)
		}
		p.MayAskUser, p.StartedBy = false, protocol.RunByItself
		if t.Here {
			// The files took a while. On the way to another machine, mayStillSend asks.
			if now, err := mayReach(p.ThreadID); err != nil {
				return nil, err
			} else if !now.Here {
				return nil, notRunning(p.ThreadID)
			}
			s.sendCrewRules(ctx, p.ThreadID, "")
		}
		ctx = withAgentThread(withRPCScope(ctx, protocol.ScopeAgent), call.ThreadID) // No more rights than the thread has.
		return carry(ctx, t, p)
	case protocol.MethodThreadNotify:
		p, err := decodeNotify(call.Params)
		if err != nil {
			return nil, err
		}
		p.FromThreadID = call.ThreadID
		t, err := mayReach(p.ThreadID)
		if err != nil {
			return nil, err
		}
		if !p.NoWake {
			done, err := s.wakeCrewVM(ctx, t.HostID)
			if err != nil {
				return nil, err
			}
			defer done()
		}
		return carry(ctx, t, p)
	}
	return nil, forbidden("%s isn't available to sandboxes", call.Method)
}

func (s *Server) machinesForAgent(ctx context.Context, captain protocol.Thread, kind protocol.HostKind) ([]protocol.Host, error) {
	machines, err := s.crewMachines(ctx, captain)
	out := []protocol.Host{}
	for _, h := range machines {
		if kind == "" || kind == h.Kind {
			out = append(out, forSandbox(h))
		}
	}
	return out, err
}

// forSandbox is what a sandbox learns of another machine: not how to reach it.
func forSandbox(h protocol.Host) protocol.Host {
	out := protocol.Host{ID: h.ID, Name: h.Name, Kind: h.Kind, Status: h.Status, Enabled: h.Enabled, Platform: h.Platform, Arch: h.Arch, Version: h.Version, LastSeenAt: h.LastSeenAt, IsLocal: h.IsLocal, NotMadeForCrew: h.NotMadeForCrew}
	for _, c := range h.Capabilities {
		if strings.HasPrefix(c, "provider:") || strings.HasPrefix(c, "model:") {
			out.Capabilities = append(out.Capabilities, c)
		}
	}
	return out
}

// captain returns a Captain of the hub or of one of its sandboxes, the latter
// with the permission mode that the user gave it. One on record there has at most
// a copy on the hub, since a thread that moves gets a new ID.
func (s *Server) captain(ctx context.Context, id string) (protocol.Thread, error) {
	c, err := s.store.RemoteCaptain(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return s.store.GetThread(ctx, id)
	} else if err != nil {
		return protocol.Thread{}, err
	}
	c.Thread.HostID, c.Thread.PermissionMode = c.HostID, c.PermissionMode
	if isUnsetMode(c.PermissionMode) {
		c.Thread.PermissionMode = protocol.PermissionFullAccess // Until the user chooses.
	}
	return c.Thread, nil
}

// The hub starts crew only for Captains on its record. They get there when the
// user creates one through the hub, moves one of the hub's own or on record, or
// makes a thread one, and when a Captain on the record makes one. What a machine
// claims puts none there.

// expectCaptain records a Captain before its machine makes it, so that it isn't
// lost with that machine's answer. It returns the ID and mode for it.
func (s *Server) expectCaptain(ctx context.Context, hostID string, p protocol.CaptainCreateParams) (protocol.Thread, error) {
	th := protocol.Thread{ID: "thr_" + uuid.NewString(), Kind: protocol.ThreadKindCaptain, Title: p.Title, PermissionMode: p.PermissionMode}
	return th, s.store.SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: hostID, PermissionMode: p.PermissionMode, AskedAt: time.Now(), CaptainCard: store.CaptainCard{Thread: th}})
}

// makeCaptain has create make a Captain on another machine. On a sandbox it is
// one on record, under the ID that create gets. create returns the ID that the
// machine answered with. Another one, as from an older novad, isn't recorded: it
// could be a thread of any machine.
func (s *Server) makeCaptain(ctx context.Context, hostID, title string, mode protocol.PermissionMode, create func(id string) (string, error)) error {
	if !s.managesSandbox(ctx, hostID) {
		_, err := create("")
		return err
	}
	th, err := s.expectCaptain(ctx, hostID, protocol.CaptainCreateParams{Title: title, PermissionMode: mode})
	if err != nil {
		return err
	}
	made, err := create(th.ID)
	bg := context.WithoutCancel(ctx)
	if isDefinitivePeerRejection(err) || (err == nil && made != th.ID) {
		_ = s.store.DeleteRemoteCaptain(bg, th.ID)
	} else if err == nil {
		err = s.store.RemoteCaptainMade(bg, th.ID)
	}
	return err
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
		starter := captainInstead(reports[0]) != "" && captainInstead(reports[0]) != target
		ctx, err := s.prepareMessageHost(ctx, hostID)
		if err == nil && starter {
			err = s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: target}, nil)
		}
		if err == nil {
			err = s.proxyTypedRPC(ctx, hostID, methodCrewPeer, peerCrewRequest{Deliver: reports}, nil)
		}
		var ids []string
		for _, r := range reports {
			ids = append(ids, r.ID)
		}
		if err == nil {
			_ = s.store.MarkCrewReportsDelivered(context.WithoutCancel(ctx), target, ids)
			return
		}
		if errors.Is(err, store.ErrNotFound) || isNotFound(err) || (starter && time.Since(reports[0].CreatedAt) > crewStarterWait) {
			s.undeliverable(context.WithoutCancel(ctx), reports...)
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
		known, err := s.store.RemoteCaptain(ctx, id)
		if err != nil {
			continue
		}
		var th protocol.Thread
		err = cli.Call(ctx, protocol.MethodThreadGet, protocol.IDParams{ID: id}, &th)
		if isNotFound(err) && time.Since(known.AskedAt) < captainMakeLimit {
			continue // It may still be in the making.
		}
		if isNotFound(err) || (err == nil && th.Kind != protocol.ThreadKindCaptain) {
			s.forgetCaptain(ctx, id)
		} else if err == nil && !known.AskedAt.IsZero() {
			_ = s.store.RemoteCaptainMade(ctx, id)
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
