package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// This file decides where crew threads run and starts them. crew_peers.go
// connects those on other machines with their Captain.

// crewConnectTimeout is how long a Captain waits to hear that a machine is away.
const crewConnectTimeout = 10 * time.Second

// crewCreateLimit is more than it takes from the link of a crew thread to the
// thread on another machine. Until then, that it isn't there says nothing.
const crewCreateLimit = sandboxLaunchTimeout + time.Minute

const (
	useShareWith   = "Leave out the machine for a new VM, or use share_with with a crew thread."
	onCaptainsVM   = "Crew can't run on the Captain's own VM. " + useShareWith
	ownWorktreeMsg = "Crew get a worktree of their own on %s. To use the folder of another crew thread, name that thread in share_with."
)

func refuse(code protocol.ErrorCode, format string, args ...any) error {
	return protocol.NewRPCError(code, fmt.Sprintf(format, args...), false)
}

// crewTarget is where a crew thread goes.
type crewTarget struct {
	hostID   string                     // empty for this machine
	provider protocol.SandboxProviderID // of a new VM
	share    protocol.Thread            // the thread it shares a machine with, if it was named
}

func (s *Server) handleCrewStart(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.CrewStartParams](req.Params)
	if err != nil {
		return nil, err
	}
	if err := checkCrewStart(&p); err != nil {
		return nil, err
	}
	if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
		own := s.agentSelf(ctx)
		p.ParentThreadID, p.CaptainID = own.ID, s.crewCaptainOf(ctx, own)
		if p.CaptainID == "" {
			return nil, forbidden("only a Captain and its crew can start crew")
		}
	}
	if p.ParentThreadID == "" {
		p.ParentThreadID = p.CaptainID
	}

	captain, err := s.store.GetThread(ctx, p.CaptainID)
	if errors.Is(err, store.ErrNotFound) {
		// Crew that the hub started on itself for a Captain on one of its VMs.
		if link, lerr := s.store.CrewLink(ctx, p.ParentThreadID); lerr == nil && link.ByHub && link.CaptainID == p.CaptainID {
			if captain, err = s.captain(ctx, p.CaptainID); err != nil {
				return nil, err
			}
			var project *protocol.LaunchProject
			parent := s.agentSelf(ctx)
			if known, perr := s.store.GetProject(ctx, firstString(p.ProjectID, parent.ProjectID)); perr == nil {
				project = launchProject(known)
				project.CloneURL = s.cloneAddress(ctx, known)
			}
			inheritModel(&p, parent)
			return s.startCrew(ctx, p, captain, s.effectivePermissionMode(ctx, captain), project, rpcScopeFromContext(ctx) == protocol.ScopeFull)
		}
		// Crew of a Captain elsewhere: on this machine it can only share.
		if _, cerr := s.store.CrewCaptain(ctx, p.ParentThreadID); cerr == nil {
			return s.startCrewBeside(ctx, p)
		}
		if hostID := s.resolveThreadHost(ctx, p.CaptainID); hostID != "" {
			return nil, refuse(protocol.ErrCodeUnsupported, "This Captain runs on %s. Only the Captain itself can start crew there.", s.machineName(ctx, hostID))
		}
	}
	if err != nil {
		return nil, err
	}
	return s.startCrew(ctx, p, captain, s.effectivePermissionMode(ctx, captain), nil, rpcScopeFromContext(ctx) == protocol.ScopeFull)
}

// startCrew starts crew of a Captain on the hub, or on a sandbox of the hub,
// with at most ceiling. project is the one to work on if the hub has none.
func (s *Server) startCrew(ctx context.Context, p protocol.CrewStartParams, captain protocol.Thread, ceiling protocol.PermissionMode, project *protocol.LaunchProject, userSelected bool) (_ any, err error) {
	if captain.Kind != protocol.ThreadKindCaptain || captain.Archived {
		return nil, refuse(protocol.ErrCodeInvalidRequest, "thread %q isn't an active Captain", p.CaptainID)
	}
	if err := checkCrewStart(&p); err != nil {
		return nil, err
	}
	if p.PermissionMode, err = s.crewPermissionMode(ctx, p, ceiling); err != nil {
		return nil, err
	}
	inheritModel(&p, captain)
	p.Effort = cmp.Or(p.Effort, captain.Effort)

	target, err := s.placeCrew(ctx, p, captain)
	if err != nil {
		return nil, err
	}
	instaBox, err := s.checkInstaBoxPlacement(ctx, captain, target, userSelected)
	if err != nil {
		return nil, err
	}
	if instaBox {
		if p.WorktreeMode != "" && p.WorktreeMode != "worktree" {
			return nil, refuse(protocol.ErrCodeInvalidRequest, "InstaBox crew require a separate Git worktree. Leave the worktree option unset.")
		}
		p.WorktreeMode = "worktree"
	}
	if err := s.haveAttachments(ctx, p.AttachmentIDs); err != nil {
		return nil, err
	}
	ownProject := p.ProjectID != ""
	if parent, err := s.store.GetThread(ctx, p.ParentThreadID); err == nil {
		p.ProjectID = cmp.Or(p.ProjectID, parent.ProjectID)
	}
	if project != nil || s.isRemoteHost(captain.HostID) {
		p.ProjectID = "" // The ID is one of the machine that asks.
	} else {
		p.ProjectID = cmp.Or(p.ProjectID, captain.ProjectID)
	}
	if target.provider == "" && target.hostID == "" {
		return s.startCrewHere(ctx, p, target.share)
	}
	if p.ProjectID != "" {
		// A project that the hub doesn't have is only taken from the machine that the
		// Captain named. Another one could say that it has it too.
		known, err := s.store.GetProject(ctx, p.ProjectID)
		if err == nil {
			project = launchProject(known)
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		} else if !s.isRemoteHost(target.hostID) {
			return nil, refuse(protocol.ErrCodeNotFound, "The hub doesn't have project %q. To use a project of another machine, name that machine with host_id.", p.ProjectID)
		}
	}

	params := protocol.LaunchStartParams{
		ID: p.ID, Title: p.Title,
		Thread: &protocol.ThreadCreateParams{
			HostID: target.hostID, Kind: p.Kind, ProjectID: p.ProjectID, Title: p.Title, ProviderID: p.ProviderID, ModelID: p.ModelID,
			Effort: p.Effort, PermissionMode: p.PermissionMode, WorktreeMode: p.WorktreeMode, BaseBranch: p.BaseBranch, InitialPrompt: p.Prompt, AttachmentIDs: p.AttachmentIDs,
		},
		Crew: newLaunchCrew(ctx, captain.ID, p.ParentThreadID),
	}
	params.Crew.ShareWith, params.Crew.OwnProject, params.Crew.Project = target.share.ID, ownProject, project
	noRemote := func(name string) error {
		return refuse(protocol.ErrCodePrecondition, "Project %q has no Git remote, so a new VM can't clone it. Add a remote first, or start the thread with worktree \"scratch\".", name)
	}
	if project != nil {
		params.ProjectName = project.Name
		if target.provider == "" {
			project.CloneURL = protocol.WithoutLogin(project.CloneURL) // Only compared there.
		} else if p.WorktreeMode != "scratch" && project.CloneURL == "" {
			return nil, noRemote(project.Name)
		}
	}
	if target.provider != "" {
		// Before a VM is made for it. Other machines check for themselves.
		if err := s.engine.CheckThreadModel(ctx, p.ProviderID, p.ModelID); err != nil {
			return nil, err
		}
		params.Thread.HostID = protocol.CloudProviderHostPrefix + string(target.provider)
		if p.WorktreeMode == "scratch" {
			params.Thread.ProjectID, params.Thread.BaseBranch, params.Crew.Project = "", "", nil
		}
	}
	threadID, err := s.launches.startCrew(params)
	if err != nil {
		return nil, err
	}
	th, starting := s.launches.crewThread(threadID)
	if !starting {
		// A repeated request, or a very fast start. It may have left since.
		if link, err := s.store.CrewLink(ctx, threadID); err != nil || link.CaptainID != captain.ID || link.Leaving {
			return nil, refuse(protocol.ErrCodeConflict, "The crew thread that launch %q started is no longer in this crew.", p.ID)
		}
		if th, err = s.threadAnywhere(ctx, threadID); err != nil {
			return nil, err
		}
	}
	place := protocol.CrewPlace{VM: true, New: true, Machine: protocol.SandboxProviderShortName(target.provider)}
	if target.provider == "" {
		place = s.crewPlaceOn(ctx, target.hostID, th.ID, s.crewNames(ctx, captain.ID))
	}
	th.CrewPlace = &place
	return protocol.CrewStartResult{Thread: th, Place: place, Starting: starting, LaunchID: p.ID}, nil
}

func checkCrewStart(p *protocol.CrewStartParams) error {
	if strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.ID) == "" {
		return refuse(protocol.ErrCodeInvalidRequest, "a crew thread needs an id and a title")
	}
	switch p.Kind {
	case "":
		p.Kind = protocol.ThreadKindSubagent
	case protocol.ThreadKindSubagent, protocol.ThreadKindThread, protocol.ThreadKindSideThread:
	default:
		return refuse(protocol.ErrCodeInvalidRequest, "a crew thread can't be of kind %q", p.Kind)
	}
	switch p.WorktreeMode {
	case "", "worktree", "checkout", "scratch":
	default:
		return refuse(protocol.ErrCodeInvalidRequest, "unknown worktree mode %q", p.WorktreeMode)
	}
	return nil
}

// inheritModel fills in the provider and the model of from. Another provider may
// not have that model, so there it is left open.
func inheritModel(p *protocol.CrewStartParams, from protocol.Thread) {
	p.ProviderID = cmp.Or(p.ProviderID, from.ProviderID)
	if p.ModelID == "" && p.ProviderID == from.ProviderID {
		p.ModelID = from.ModelID
	}
}

// crewPermissionMode holds a crew thread to what its Captain, and the agent
// that starts it, may do.
func (s *Server) crewPermissionMode(ctx context.Context, p protocol.CrewStartParams, ceiling protocol.PermissionMode) (protocol.PermissionMode, error) {
	if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
		ceiling = lowerPermissionMode(ceiling, s.agentCeiling(ctx))
	}
	if isUnsetMode(p.PermissionMode) {
		return ceiling, nil
	}
	return enforceServerPermissionCeiling(ceiling, p.PermissionMode)
}

// placeCrew applies the placement rules. It only looks; nothing is created.
func (s *Server) placeCrew(ctx context.Context, p protocol.CrewStartParams, captain protocol.Thread) (crewTarget, error) {
	shareWith, hostID := strings.TrimSpace(p.ShareWith), strings.TrimSpace(p.HostID)
	if shareWith != "" && hostID != "" {
		return crewTarget{}, refuse(protocol.ErrCodeInvalidRequest, "Give share_with or host_id, not both.")
	}
	if shareWith != "" {
		share, err := s.shareWith(ctx, shareWith, captain.ID)
		if err != nil {
			return crewTarget{}, err
		}
		target := crewTarget{share: share}
		if s.isRemoteHost(share.HostID) {
			target.hostID = share.HostID
			err = s.mayHostCrew(ctx, share.HostID, captain)
		} else if s.isRemoteHost(captain.HostID) {
			target.hostID = hosts.LocalHostIDAlias
		}
		return target, err
	}

	if hostID == "" {
		provider, ok := s.crewSandboxProvider()
		if provider != protocol.SandboxProviderInstaBox {
			linked, err := s.hasInstaBoxCrew(ctx, captain.ID)
			if err != nil {
				return crewTarget{}, err
			}
			if linked {
				if s.sandboxes == nil || !s.sandboxes.Secrets().Status(protocol.SandboxProviderInstaBox).Configured {
					return crewTarget{}, refuse(protocol.ErrCodePrecondition, "Configure the InstaBox account to provision another crew VM.")
				}
				provider, ok = protocol.SandboxProviderInstaBox, true
			}
		}
		if ok {
			return crewTarget{provider: provider}, s.checkCheckout(p, "a new VM", true)
		}
		if s.isRemoteHost(captain.HostID) {
			return crewTarget{}, refuse(protocol.ErrCodePrecondition, "The hub has no sandbox account, so it can't make a VM for this thread, and crew can't run on the Captain's own VM. Ask the user to add an account in Settings > Machines & sandboxes.")
		}
		// No sandbox account on the hub: the Captain's machine, which is this one.
		hostID = hosts.LocalHostIDAlias
	}
	if provider, ok := protocol.ParseCloudProviderHostID(hostID); ok {
		if s.sandboxes == nil {
			return crewTarget{}, refuse(protocol.ErrCodeUnavailable, "The hub has no sandbox providers.")
		}
		if _, err := s.sandboxes.Adapter(provider); err != nil {
			return crewTarget{}, err
		}
		return crewTarget{provider: provider}, nil
	}
	hostID, err := s.crewMachine(ctx, hostID, captain)
	if err != nil {
		return crewTarget{}, err
	}
	if !s.isRemoteHost(hostID) {
		target := crewTarget{}
		if s.isRemoteHost(captain.HostID) {
			target.hostID = hosts.LocalHostIDAlias // Its Captain is elsewhere, as for crew on other machines.
		}
		return target, s.checkCheckout(p, s.machineName(ctx, ""), false)
	}
	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil {
		return crewTarget{}, err
	}
	if err := s.mayHostCrew(ctx, hostID, captain); err != nil {
		return crewTarget{}, err
	}
	if s.sandboxGate.settingUp(hostID) && (host.Sandbox == nil || host.Sandbox.ProviderID != protocol.SandboxProviderInstaBox) {
		return crewTarget{}, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("VM %s is still being set up for something else. %s", s.machineName(ctx, hostID), useShareWith), true)
	}
	links, err := s.store.CrewLinksOn(ctx, hostID)
	if err != nil {
		return crewTarget{}, err
	}
	own, _ := crewOn(links, hostID, captain.ID)
	return crewTarget{hostID: hostID}, s.checkCheckout(p, s.machineName(ctx, hostID), own && isEphemeralSandboxHost(host))
}

// crewMachines returns the machines that a Captain can name. It asks none of
// them. VMs with a Captain, or with crew of others, are left out.
func (s *Server) crewMachines(ctx context.Context, captain protocol.Thread) ([]protocol.Host, error) {
	all, err := s.hosts.ListHosts(ctx, protocol.HostListParams{})
	if err != nil {
		return nil, err
	}
	links, err := s.store.CrewLinks(ctx)
	if err != nil {
		return nil, err
	}
	var out []protocol.Host
	for _, h := range all {
		if !h.Enabled {
			continue
		}
		if h.Kind == protocol.HostKindSandbox {
			own, others := crewOn(links, h.ID, captain.ID)
			captains, err := s.store.RemoteCaptainsOn(ctx, h.ID)
			if err != nil {
				return nil, err
			}
			if (others && !own) || len(captains) > 0 || len(s.cachedActiveCaptainsForHostRecord(h.ID, &h)) > 0 || s.sandboxGate.settingUp(h.ID) || (h.Sandbox != nil && h.Sandbox.SandboxState == sandbox.StateDeleted) {
				continue
			}
			h.NotMadeForCrew = !own || !isEphemeralSandboxHost(h)
		}
		out = append(out, h)
	}
	return out, nil
}

// crewOn reports whether a Captain has crew on a machine, and whether others do.
func crewOn(links []store.CrewLink, hostID, captainID string) (own, others bool) {
	for _, l := range links {
		if l.HostID == hostID && !l.Archived {
			own, others = own || l.Active() && l.CaptainID == captainID, others || l.CaptainID != captainID
		}
	}
	return own, others
}

// crewMachine finds a machine by its ID or its name.
func (s *Server) crewMachine(ctx context.Context, ref string, captain protocol.Thread) (string, error) {
	if !s.isRemoteHost(ref) {
		return hosts.LocalHostIDAlias, nil
	}
	if _, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: ref}); err == nil {
		return ref, nil
	}
	var machines []protocol.Host
	var err error
	if s.isRemoteHost(captain.HostID) {
		machines, err = s.crewMachines(ctx, captain)
	} else { // It may know the others, and is told why it can't use one.
		machines, err = s.hosts.ListHosts(ctx, protocol.HostListParams{})
	}
	if err != nil {
		return "", err
	}
	var ids []string
	for _, h := range machines {
		if strings.EqualFold(strings.TrimSpace(h.Name), ref) || (h.IsLocal && strings.EqualFold(h.Hostname, ref)) {
			ids = append(ids, h.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", refuse(protocol.ErrCodeNotFound, "Machine %q not found on the hub, or crew can't run on it. host_list shows those that you can name.", ref)
	case 1:
		return ids[0], nil
	}
	return "", refuse(protocol.ErrCodeInvalidRequest, "The hub has more than one machine called %q. Use the ID: %s.", ref, strings.Join(ids, ", "))
}

// checkCheckout keeps crew out of the project's own checkout on machines that
// weren't made for crew: someone may be working there.
func (s *Server) checkCheckout(p protocol.CrewStartParams, machine string, forCrew bool) error {
	if p.WorktreeMode == "checkout" && !forCrew {
		return refuse(protocol.ErrCodeInvalidRequest, ownWorktreeMsg, machine)
	}
	return nil
}

// crewSandboxProvider is the provider of the hub's sandbox account. A provider
// that needs no account, such as Docker, counts once it was set up.
func (s *Server) crewSandboxProvider() (protocol.SandboxProviderID, bool) {
	if s.sandboxes == nil || s.sandboxes.Secrets() == nil {
		return "", false
	}
	for _, id := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderDocker, protocol.SandboxProviderInstaBox} {
		if _, err := s.sandboxes.Adapter(id); err == nil && s.sandboxes.Secrets().Status(id).Configured {
			return id, true
		}
	}
	return "", false
}

// shareWith returns the crew thread that another one is to share a machine with.
func (s *Server) shareWith(ctx context.Context, threadID, captainID string) (protocol.Thread, error) {
	if threadID == captainID {
		return protocol.Thread{}, refuse(protocol.ErrCodeInvalidRequest, "share_with takes a crew thread, not the Captain.")
	}
	if _, ok := s.unstartedCrew(ctx, threadID); ok {
		return protocol.Thread{}, protocol.NewRPCError(protocol.ErrCodeConflict, "The crew thread to share with is still starting, or failed to. Try again once it runs.", true)
	}
	// Asking the thread's machine could wake it, which the limit has to allow first.
	if link, err := s.store.CrewLink(ctx, threadID); err == nil && link.CaptainID == captainID {
		return protocol.Thread{ID: link.ThreadID, HostID: link.HostID, CaptainID: link.CaptainID, Title: link.Title}, nil
	}
	share, err := s.store.GetThread(ctx, threadID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return share, err
	}
	if share.CaptainID != captainID {
		return share, refuse(protocol.ErrCodeInvalidRequest, "Thread %q isn't crew of this Captain, so its machine can't be shared.", threadID)
	}
	return share, nil
}

// mayHostCrew refuses machines that captain's crew can't run on: a VM with a
// Captain or only with crew of others, and any other that can't be reached.
func (s *Server) mayHostCrew(ctx context.Context, hostID string, captain protocol.Thread) error {
	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil {
		return err
	}
	name := s.machineName(ctx, hostID)
	if !host.Enabled {
		return refuse(protocol.ErrCodeUnavailable, "%s is disabled on the hub.", name)
	}
	if host.Kind != protocol.HostKindSandbox {
		if host.Status != protocol.HostStatusOnline {
			tryCtx, cancel := context.WithTimeout(ctx, crewConnectTimeout)
			defer cancel()
			if _, err := s.hosts.Connect(tryCtx, hostID); err == nil {
				return nil
			}
			seen := ""
			if host.LastSeenAt != nil {
				seen = " It was last seen at " + host.LastSeenAt.UTC().Format("2006-01-02 15:04 UTC") + "."
			}
			return protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("%s isn't connected to the hub.%s", name, seen), true)
		}
		return nil
	}
	if host.Sandbox != nil && host.Sandbox.SandboxState == sandbox.StateDeleted {
		return refuse(protocol.ErrCodeNotFound, "VM %s was deleted.", name)
	}
	if err := s.noCaptainOn(ctx, hostID, captain.ID); err != nil {
		return err
	}
	links, err := s.store.CrewLinksOn(ctx, hostID)
	if err != nil {
		return err
	}
	if own, others := crewOn(links, hostID, captain.ID); others && !own {
		return refuse(protocol.ErrCodeForbidden, "Crew of another Captain run on VM %s. %s", name, useShareWith)
	}
	return nil
}

func (s *Server) noCaptainOn(ctx context.Context, hostID, captainID string) error {
	if known, err := s.store.RemoteCaptain(ctx, captainID); err == nil && known.HostID == hostID {
		return refuse(protocol.ErrCodeForbidden, onCaptainsVM)
	}
	if s.placements.arriving(hostID, false) {
		return refuse(protocol.ErrCodeForbidden, "Crew can't run on VM %s, because a Captain starts there. %s", s.machineName(ctx, hostID), useShareWith)
	}
	captains := s.activeCaptainsOnHost(ctx, hostID)
	ids, err := s.store.RemoteCaptainsOn(ctx, hostID)
	if err != nil {
		return err
	}
	for _, id := range ids { // Also archived ones, which can come back.
		if known, err := s.store.RemoteCaptain(ctx, id); err == nil {
			captains = append(captains, known.Thread)
		}
	}
	for _, c := range captains {
		if c.ID == captainID {
			return refuse(protocol.ErrCodeForbidden, onCaptainsVM)
		}
		return refuse(protocol.ErrCodeForbidden, "Crew can't run on VM %s, because the Captain %q is there. %s", s.machineName(ctx, hostID), c.Title, useShareWith)
	}
	return nil
}

// noCrewOn refuses to put a Captain on a VM where crew run.
func (s *Server) noCrewOn(ctx context.Context, hostID, except string) error {
	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil || host.Kind != protocol.HostKindSandbox {
		return nil
	}
	if s.placements.arriving(hostID, true) {
		return refuse(protocol.ErrCodeForbidden, "A Captain can't run on VM %s, because a crew thread starts there.", s.machineName(ctx, hostID))
	}
	links, err := s.store.CrewLinksOn(ctx, hostID)
	if err != nil {
		return err
	}
	for _, l := range links {
		if l.ThreadID != except && !l.Archived {
			return refuse(protocol.ErrCodeForbidden, "A Captain can't run on VM %s, because the crew thread %q runs there.", s.machineName(ctx, hostID), l.Title)
		}
	}
	return nil
}

// machineName is what users and agents know a machine by. The app may run
// somewhere else than the hub, so there is no "this computer".
func (s *Server) machineName(ctx context.Context, hostID string) string {
	if s.hosts == nil {
		return "the hub"
	}
	if !s.isRemoteHost(hostID) {
		if name := s.hosts.LocalHost().Hostname; name != "" {
			return name
		}
		return "the hub"
	}
	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil {
		return hostID
	}
	return cmp.Or(strings.TrimSpace(host.Name), strings.TrimSpace(host.Hostname), host.ID)
}

// crewNames maps the Captain's crew on other machines to where they are.
func (s *Server) crewNames(ctx context.Context, captainID string) []store.CrewLink {
	links, _ := s.store.CrewLinksOf(ctx, captainID)
	return links
}

func (s *Server) isSandboxHost(ctx context.Context, hostID string) bool {
	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	return err == nil && host.Kind == protocol.HostKindSandbox
}

func (s *Server) crewPlaceOn(ctx context.Context, hostID, threadID string, crew []store.CrewLink) protocol.CrewPlace {
	place := protocol.CrewPlace{HostID: hostID, Machine: s.machineName(ctx, hostID)}
	if !s.isRemoteHost(hostID) {
		return place
	}
	place.VM = s.isSandboxHost(ctx, hostID)
	for _, l := range crew {
		if place.VM && l.HostID == hostID && l.ThreadID != threadID && !l.Archived {
			place.SharedWith = append(place.SharedWith, fmt.Sprintf("%s (%s)", l.Title, l.ThreadID))
		}
	}
	return place
}

// startCrewHere starts a crew thread on this machine, for a Captain on it.
func (s *Server) startCrewHere(ctx context.Context, p protocol.CrewStartParams, share protocol.Thread) (any, error) {
	c := protocol.ThreadCreateParams{
		HostID: hosts.LocalHostIDAlias, Kind: p.Kind, ProjectID: p.ProjectID, ParentThreadID: p.ParentThreadID, CaptainID: p.CaptainID,
		Title: p.Title, ProviderID: p.ProviderID, ModelID: p.ModelID, Effort: p.Effort, PermissionMode: p.PermissionMode,
		WorktreeMode: p.WorktreeMode, BaseBranch: p.BaseBranch, AttachmentIDs: p.AttachmentIDs,
	}
	if share.ID != "" && p.WorktreeMode == "checkout" {
		useFolderOf(&c, share)
	} else if c.WorktreeMode == "" {
		c.WorktreeMode = s.separateFolder(ctx, c.ProjectID)
	}
	// The rules above were checked. What follows isn't the agent's own doing.
	ctx = withRPCScope(ctx, protocol.ScopeFull)
	th, runID, err := s.createCrewRow(ctx, "crew:"+p.ID, c, p.Prompt)
	if err != nil && th.ID != "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInternal, fmt.Sprintf("Thread %s is there, but without its first message. Send it that with crew_message instead of starting another thread. The message failed: %s", th.ID, mapRPCError(err).Message), false)
	} else if err != nil {
		return nil, err
	}
	place := s.crewPlaceOn(ctx, "", th.ID, nil)
	th.CrewPlace = &place
	return protocol.CrewStartResult{Thread: th, Place: place, RunID: runID}, nil
}

func useFolderOf(c *protocol.ThreadCreateParams, share protocol.Thread) {
	c.ProjectID, c.WorktreePath, c.WorktreeMode, c.BaseBranch = share.ProjectID, share.WorktreePath, share.WorktreeMode, share.Branch
	if c.WorktreeMode == "worktree" {
		c.WorktreeMode = "existing_worktree"
	}
}

// separateFolder is the worktree mode that keeps a thread out of everyone's
// way. Git makes no worktree of a folder without a repository or a commit.
func (s *Server) separateFolder(ctx context.Context, projectID string) string {
	project, err := s.store.GetProject(ctx, projectID)
	if err != nil || strings.TrimSpace(project.RootPath) == "" {
		return "scratch"
	}
	if ident, err := s.git.CheckoutIdentity(ctx, project.RootPath); git.IsNotRepo(err) || (err == nil && ident.HeadSHA == "") {
		return "checkout"
	}
	return "worktree"
}

// folderOfPull returns the folder of proj that has the repository repo, also if
// that was renamed, and its remote there.
func (s *Server) folderOfPull(ctx context.Context, proj protocol.Project, repo string) (dir, remote string, err error) {
	folders := []string{proj.RootPath}
	for _, r := range proj.Repos {
		if r.LocalPath == "" {
			continue
		}
		if strings.EqualFold(r.RepoFullName, repo) {
			folders = slices.Insert(folders, 0, r.LocalPath)
		} else {
			folders = append(folders, r.LocalPath)
		}
	}
	return s.worktrees.RemoteOf(ctx, repo, folders...)
}

type crewFolderContextKey struct{}

// worktreeName is what the worktree of a new thread is called, and whether it
// must be a new one. Crew that are started again find the one they made.
func worktreeName(ctx context.Context, p protocol.ThreadCreateParams) (name string, isNew bool) {
	name = firstString(p.WorktreeName, p.Title, orchestrator.PromptTitle(p.InitialPrompt))
	id, ok := ctx.Value(crewFolderContextKey{}).(string)
	if !ok {
		return name, true
	}
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	return fmt.Sprintf("%s-%x", name, sha256.Sum256([]byte(id)))[:len(name)+9], false
}

// createCrewRow creates a thread on this machine and starts it. The same
// command ID gives the same thread. If its prompt fails it stays, and th is set.
func (s *Server) createCrewRow(ctx context.Context, commandID string, c protocol.ThreadCreateParams, prompt string) (th protocol.Thread, runID string, err error) {
	if err := s.haveAttachments(ctx, c.AttachmentIDs); err != nil {
		return th, "", err
	}
	attachments := c.AttachmentIDs
	c.AttachmentIDs = nil
	ctx = context.WithValue(ctx, crewFolderContextKey{}, commandID)
	raw, err := protocol.MarshalParams(c)
	if err != nil {
		return th, "", err
	}
	made, err := s.dispatchRPC(ctx, protocol.Request{Method: protocol.MethodThreadCreate, CommandID: commandID, Params: raw})
	if err != nil {
		return th, "", err
	}
	th, ok := made.(protocol.Thread)
	if !ok || th.ID == "" {
		return th, "", errors.New("the thread was not created")
	}
	if strings.TrimSpace(prompt) == "" && len(attachments) == 0 {
		return th, "", nil
	}
	sent, err := s.engine.SendMessage(ctx, orchestrator.PromptCommandID(commandID), protocol.MessageSendParams{
		ThreadID: th.ID, Text: prompt, AttachmentIDs: attachments, PermissionMode: c.PermissionMode, StartedBy: cmp.Or(c.StartedBy, protocol.RunByItself),
	})
	if err != nil {
		return th, "", err
	}
	if sent.Run != nil {
		runID = sent.Run.ID
	}
	if fresh, err := s.store.GetThread(ctx, th.ID); err == nil {
		th = fresh
	}
	return th, runID, nil
}

// startCrewBeside starts crew for a crew thread whose Captain is on another
// machine. This machine can't reach the hub by itself yet, so the new thread
// has to share one that is here.
func (s *Server) startCrewBeside(ctx context.Context, p protocol.CrewStartParams) (any, error) {
	if os.Getenv(sandbox.EnvCrewSandboxProvider) == string(protocol.SandboxProviderInstaBox) {
		if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
			return nil, forbidden("Ask your Captain to start a dedicated InstaBox VM. Only the user can select an existing VM.")
		}
		if p.WorktreeMode != "" && p.WorktreeMode != "worktree" {
			return nil, refuse(protocol.ErrCodeInvalidRequest, "InstaBox crew require a separate Git worktree.")
		}
		p.WorktreeMode = "worktree"
	}
	if p.ShareWith == "" || p.HostID != "" {
		return nil, refuse(protocol.ErrCodeUnsupported, "Crew on another machine than their Captain can't get a new VM yet. Pass share_with with your own thread ID (%s), or ask your Captain to start the thread.", p.ParentThreadID)
	}
	share, err := s.store.GetThread(ctx, p.ShareWith)
	if err != nil || share.CaptainID != p.CaptainID {
		return nil, refuse(protocol.ErrCodeInvalidRequest, "Thread %q isn't crew of your Captain on this machine.", p.ShareWith)
	}
	if p.PermissionMode, err = s.crewPermissionMode(ctx, p, s.effectivePermissionMode(ctx, share)); err != nil {
		return nil, err
	}
	p.ProjectID = cmp.Or(p.ProjectID, share.ProjectID)
	inheritModel(&p, share)
	p.Effort = cmp.Or(p.Effort, share.Effort)
	return s.startCrewHere(ctx, p, share)
}

// listCrew returns the Captain's crew on all machines, with where they run. It
// wakes no machine: for one that is away it returns what the hub knows.
func (s *Server) listCrew(ctx context.Context, captainID string) ([]protocol.Thread, error) {
	var crew []protocol.Thread
	if _, err := s.store.RemoteCaptain(ctx, captainID); err != nil {
		if crew, err = s.store.ListCaptainCrew(ctx, captainID); err != nil {
			return nil, err
		}
	}
	s.hydrateThreadsAttention(ctx, crew)
	links := s.crewNames(ctx, captainID)
	byID := map[string]protocol.Thread{}
	asked := map[string]bool{}
	for _, l := range links {
		if asked[l.HostID] {
			continue
		}
		asked[l.HostID] = true
		if host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: l.HostID}); err != nil || host.Status != protocol.HostStatusOnline {
			continue
		}
		if !s.isRemoteHost(l.HostID) {
			continue // Read below.
		}
		var remote protocol.ThreadListResult
		if s.proxyTypedRPC(ctx, l.HostID, protocol.MethodCaptainCrewList, protocol.IDParams{ID: captainID}, &remote) == nil {
			for _, th := range remote.Threads {
				th.HostID, th.CrewPlace = l.HostID, nil
				s.rememberRemoteThreadInfo(th, l.HostID)
				byID[th.ID] = th
			}
		}
	}
	for _, l := range links {
		if l.Archived || slices.ContainsFunc(crew, func(t protocol.Thread) bool { return t.ID == l.ThreadID }) {
			continue
		}
		th, ok := byID[l.ThreadID]
		if !s.isRemoteHost(l.HostID) {
			var err error
			th, err = s.store.GetThread(ctx, l.ThreadID)
			ok = err == nil
		}
		if starting, is := s.launches.crewThread(l.ThreadID); is && (!ok || starting.LastError == "") {
			th, ok = starting, true
		}
		if !ok {
			if th, ok, _ = s.store.GetRemoteThreadReplica(ctx, l.ThreadID); !ok {
				th = protocol.Thread{ID: l.ThreadID, Kind: protocol.ThreadKindThread, Status: protocol.ThreadStatusIdle, CreatedAt: l.CreatedAt, UpdatedAt: l.CreatedAt}
			}
			if th.Title == "" {
				th.Title = l.Title
			}
		}
		th.HostID, th.CaptainID, th.ParentThreadID = l.HostID, l.CaptainID, cmp.Or(l.ParentThreadID, l.CaptainID)
		crew = append(crew, th)
	}
	for _, th := range s.launches.crewOf(captainID) {
		if _, ok := s.unstartedCrew(ctx, th.ID); ok && s.crewCaptainOf(ctx, th) == captainID && !slices.ContainsFunc(crew, func(t protocol.Thread) bool { return t.ID == th.ID }) {
			crew = append(crew, th)
		}
	}
	for i := range crew {
		if crew[i].CrewPlace == nil {
			place := s.crewPlaceOn(ctx, crew[i].HostID, crew[i].ID, links)
			crew[i].CrewPlace = &place
		}
	}
	return crew, nil
}

// --- The limit ---

// wakesCrewVM reports whether work on a machine would wake a VM that the limit
// is for. A VM that the user made stays theirs, and Nova never puts it to sleep
// for its crew.
func (s *Server) wakesCrewVM(ctx context.Context, hostID string) bool {
	host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	return err == nil && isEphemeralSandboxHost(host) && s.isHostStoppedSandbox(ctx, hostID)
}

// checkCrewLimit refuses another running crew VM when the hub has as many as it
// may. setUp are the machines being set up now, by title, in launches of crew.
// The caller holds the launch lock, so starts at the same time can't pass it.
func (s *Server) checkCrewLimit(ctx context.Context, settingUp []string, madeHosts map[string]bool) error {
	prefs, err := s.store.GetPreferences(ctx)
	if err != nil {
		return err
	}
	limit := prefs.EffectiveCrewVMLimit()
	links, err := s.store.CrewLinks(ctx)
	if err != nil {
		return err
	}
	running := slices.Clone(settingUp)
	seen := map[string]bool{}
	for _, l := range links {
		if seen[l.HostID] || madeHosts[l.HostID] {
			continue
		}
		seen[l.HostID] = true
		host, err := s.store.GetHost(ctx, l.HostID)
		if err != nil || host.Kind != protocol.HostKindSandbox || host.Sandbox == nil || !host.Sandbox.Ephemeral || s.isHostStoppedSandbox(ctx, l.HostID) || host.Sandbox.SandboxState == sandbox.StateDeleted {
			continue
		}
		running = append(running, fmt.Sprintf("%s (%s)", l.Title, l.ThreadID))
	}
	if len(running) < limit {
		return nil
	}
	return refuse(protocol.ErrCodeRateLimited, "The hub runs %d crew VMs and may run %d. Running: %s. A VM stops counting when it goes to sleep after its crew are done. Until then, share one with share_with, or ask the user to raise the limit in Settings.",
		len(running), limit, strings.Join(running, ", "))
}

// wakeCrewVM applies the limit to an agent's message that would wake a crew VM,
// and holds a place for the VM until done is called. The user's own messages
// always go through.
func (s *Server) wakeCrewVM(ctx context.Context, hostID string) (done func(), err error) {
	links, err := s.store.CrewLinksOn(ctx, hostID)
	if err != nil || len(links) == 0 {
		return func() {}, err
	}
	return s.launches.wake(ctx, hostID)
}

// otherCrewOn reports whether the hub has more crew on a machine than threadID.
// Those that are archived count only for whether it may be deleted.
func (s *Server) otherCrewOn(ctx context.Context, hostID, threadID string, archived bool) bool {
	return s.crewOnBeside(ctx, hostID, []string{threadID}, archived)
}

// crewOnBeside is otherCrewOn for several threads.
func (s *Server) crewOnBeside(ctx context.Context, hostID string, threadIDs []string, archived bool) bool {
	links, err := s.store.CrewLinksOn(ctx, hostID)
	return err != nil || slices.ContainsFunc(links, func(l store.CrewLink) bool {
		return !slices.Contains(threadIDs, l.ThreadID) && (archived || !l.Archived)
	})
}

// --- Launches of crew ---

// newLaunchCrew is where every start of crew on another machine begins. It notes
// the agent that asks, as the launch may go on without its request.
func newLaunchCrew(ctx context.Context, captainID, parentID string) *protocol.LaunchCrew {
	c := &protocol.LaunchCrew{ThreadID: "thr_" + uuid.NewString(), CaptainID: captainID, ParentThreadID: parentID}
	if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
		c.AskedBy = agentThreadFromContext(ctx)
	}
	return c
}

// unsettledStart refuses to start a crew thread again while an earlier start of
// it, on the machine of l, may still have made it.
func (s *Server) unsettledStart(ctx context.Context, l store.CrewLink) error {
	return refuse(protocol.ErrCodeConflict, "An earlier start of this thread on %s isn't settled yet: the thread may run there. Try again once that machine has been reached, or delete it first.", s.machineName(ctx, l.HostID))
}

// createCrewElsewhere creates the thread of a crew launch on another machine
// that is ready for it.
func (s *Server) createCrewElsewhere(ctx context.Context, p protocol.LaunchStartParams) (_ protocol.Thread, err error) {
	c, t := *p.Crew, *p.Thread
	hostID := t.HostID
	defer func() { err = s.asUnreached(hostID, err) }()
	captain, err := s.captain(ctx, c.CaptainID)
	if err != nil {
		return protocol.Thread{}, fmt.Errorf("the Captain: %w", err)
	}
	if captain.Kind != protocol.ThreadKindCaptain || captain.Archived {
		return protocol.Thread{}, refuse(protocol.ErrCodePrecondition, "%q isn't an active Captain any more.", captain.Title)
	}
	create := peerCrewCreate{ThreadID: c.ThreadID, Captain: s.crewCaptain(ctx, captain, c.ParentThreadID), Params: t, ShareWith: c.ShareWith, Machine: s.machineName(ctx, hostID)}
	create.Params.HostID, create.Params.CaptainID, create.Params.ParentThreadID, create.Params.LaunchID = "", "", "", p.ID
	if project, err := s.store.GetProject(ctx, t.ProjectID); err == nil {
		// The project of the hub. That machine has its own ID for it.
		create.Params.ProjectID, create.ProjectName, create.RepoIdentity, create.CloneURL = "", project.Name, project.RepoIdentity, protocol.ProjectCloneURL(project)
	} else if c.Project != nil && t.ProjectID == "" {
		create.ProjectName, create.RepoIdentity, create.CloneURL = c.Project.Name, protocol.WithoutLogin(c.Project.RepoIdentity), protocol.WithoutLogin(c.Project.CloneURL)
	}
	if c.ShareWith != "" && !c.OwnProject {
		create.ProjectName, create.Params.ProjectID = "", ""
	}
	link := store.CrewLink{ThreadID: c.ThreadID, HostID: hostID, CaptainID: c.CaptainID, ParentThreadID: c.ParentThreadID, Title: p.Title, Starting: true, ByHub: true}
	if c.ShareWith != "" {
		// Beside a thread that is only said to be there, this one is no better.
		share, err := s.store.CrewLink(ctx, c.ShareWith)
		link.ByHub = err == nil && share.ByHub
	}
	// An earlier try may have made the thread, though its answer was lost. Then
	// its link stands, and only the try that placed a link may remove it.
	placed := false
	placeLink := func() error {
		there, ours, err := s.store.PlaceCrewLink(ctx, link)
		if err != nil {
			return err
		}
		if there.HostID != hostID || there.CaptainID != c.CaptainID || !there.Active() {
			return s.unsettledStart(ctx, there)
		}
		placed = ours
		return nil
	}
	done, err := s.placements.place(hostID, true, func() error {
		if s.isRemoteHost(hostID) { // A Captain or other crew may have come since.
			if err := s.mayHostCrew(ctx, hostID, captain); err != nil {
				return err
			}
		}
		return placeLink()
	})
	defer done()
	if err != nil {
		return protocol.Thread{}, err
	}
	if !placed {
		// A collection may drop that link, as long as the thread isn't there.
		defer s.subagentPeerLocks.Lock("crew:" + hostID)()
		if err := placeLink(); err != nil {
			return protocol.Thread{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, sandboxLaunchTimeout)
	defer cancel()
	unlink := func() {
		if placed {
			_ = s.store.DeleteCrewLink(context.WithoutCancel(ctx), c.ThreadID)
		}
	}
	if s.isRemoteHost(hostID) { // Now that the machine is taken, and the lock is free again.
		if create.Params.AttachmentIDs, err = s.forwardAttachments(ctx, hostID, "", methodCrewPeer, t.AttachmentIDs); err != nil {
			unlink()
			return protocol.Thread{}, err
		}
	}
	var res peerCrewResponse
	err = s.callCrewHost(ctx, hostID, methodCrewPeer, hosts.AtSend(func(ctx context.Context) (any, error) {
		// The Captain and who asked may have fewer rights by now.
		now, err := s.captain(ctx, c.CaptainID)
		if err != nil {
			return nil, err
		}
		ceiling, err := hosts.AccessOf(ctx, now, s.store.GetPreferences)
		if err != nil {
			return nil, err
		}
		if c.AskedBy != "" {
			asker, err := s.store.GetThread(ctx, c.AskedBy)
			if err != nil {
				return nil, err
			}
			most, err := hosts.AccessOf(ctx, asker, s.store.GetPreferences)
			if err != nil {
				return nil, err
			}
			ceiling = lowerPermissionMode(ceiling, most)
		}
		create.Params.PermissionMode, create.Params.AccessBeforePlan = ceiling, ""
		if !isUnsetMode(t.PermissionMode) {
			create.Params.PermissionMode = lowerPermissionMode(ceiling, t.PermissionMode)
		}
		return peerCrewRequest{Create: &create}, nil
	}), &res)
	if err == nil && (res.Thread == nil || res.Thread.ID != c.ThreadID) {
		err = errors.New("the machine returned another thread")
	}
	bg := context.WithoutCancel(ctx)
	if err != nil {
		if protocol.UnknownMethod(err) {
			err = refuse(protocol.ErrCodeUnsupported, "%s runs an older version of Nova that can't run crew for another machine. Update it first.", s.machineName(ctx, hostID))
		}
		if isDefinitivePeerRejection(err) && placed {
			unlink()
			return protocol.Thread{}, err
		}
		if !placed && (!isDefinitivePeerRejection(err) || errors.Is(err, hosts.ErrNotSent)) {
			return protocol.Thread{}, err // Without an answer, this says nothing about the earlier try.
		}
		// It may run there all the same. The next collection finds out.
	}
	if serr := s.store.CrewLinkStarted(bg, c.ThreadID); serr != nil && err == nil {
		err = serr
	}
	if err != nil {
		return protocol.Thread{}, err
	}
	if res.Thread.HostID = hostID; s.isRemoteHost(hostID) {
		s.noteSandboxUse(bg, hostID)
		s.rememberRemoteThreadInfo(*res.Thread, hostID)
	}
	s.engine.EmitHint(bg, protocol.TableThreads, protocol.HintUpdate, captain.ID, protocol.HintScopes{ThreadID: captain.ID, ProjectID: captain.ProjectID})
	return *res.Thread, nil
}

// mayBeMade reports whether an earlier start may have made the crew thread th, which
// its launch answers for, or its own if that failed: the answer can be lost.
func (s *Server) mayBeMade(th protocol.Thread) bool {
	link, err := s.store.LastCrewLink(context.Background(), th.ID)
	return err == nil && (th.LastError != "" || link.CreatedAt.Before(th.CreatedAt)) || err != nil && !errors.Is(err, store.ErrNotFound)
}

// endStart stops or forgets the start of a crew thread for a call that ends the
// thread. Without ended, the call has to go on to the thread itself, on hostID.
func (s *Server) endStart(ctx context.Context, threadID string) (th protocol.Thread, hostID string, ended bool) {
	th, starts := s.launches.crewThread(threadID)
	if _, only := s.unstartedCrew(ctx, threadID); only && !s.mayBeMade(th) && s.launches.dismissCrew(threadID, false) {
		return th, "", true
	}
	hostID = s.resolveThreadHost(ctx, threadID)
	if starts {
		_, err := s.store.GetThread(ctx, threadID)
		if s.isRemoteHost(hostID) {
			err = s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: threadID}, nil)
		}
		if isPeerNotFound(err) && s.launches.dismissCrew(threadID, true) {
			return th, "", true
		}
	}
	if starts && th.LastError == "" {
		s.launches.dismissCrew(threadID, false)
	}
	return th, hostID, false
}

// archiveStoppedCrew stops and archives a crew thread that was made all the same when
// its start was stopped. It may be in use, so only the user deletes it.
func (s *Server) archiveStoppedCrew(threadID string) {
	s.goCleanup(func() {
		unlock, ok := s.subagentPeerLocks.TryLock("stopped:" + threadID)
		if !ok {
			return
		}
		defer unlock()
		if !s.launches.stoppedCrew(threadID) { // Done since, and the user may have brought it back.
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(s.bgCtx), time.Minute)
		defer cancel()
		err := s.callLocal(ctx, protocol.MethodThreadStop, protocol.ThreadStopParams{ThreadID: threadID}, nil)
		if err == nil {
			err = s.callLocal(ctx, protocol.MethodThreadArchive, protocol.ThreadToggleParams{ID: threadID, Value: true}, nil)
		}
		if err != nil { // The thread may still come. A collection that has it tries again.
			log.Printf("crew thread %s: archive it after its start was stopped: %v", threadID, err)
			return
		}
		s.launches.stopSettled(threadID)
	})
}

// tellCaptainOfFailedStart stores the news that a crew thread won't start.
func (s *Server) tellCaptainOfFailedStart(l protocol.Launch, p protocol.LaunchStartParams) {
	s.tellCaptainOfFailure(fmt.Sprintf("launch:%s@%d", l.ID, l.Rev), store.CrewLink{ThreadID: p.Crew.ThreadID, CaptainID: p.Crew.CaptainID, Title: p.Title},
		"Starting this crew thread failed: "+l.Error+"\nIt can be retried in the app, or started again with crew_spawn.", l.UpdatedAt)
}

func (s *Server) tellCaptainOfFailure(id string, l store.CrewLink, text string, at time.Time) {
	raw, err := json.Marshal(orchestrator.CrewReportPayload{Message: &protocol.ThreadNotifyParams{
		FromTitle: l.Title, State: "failed", Status: string(protocol.RunStatusFailed), Summary: text,
	}})
	if err != nil {
		return
	}
	_ = s.store.ReceiveCrewReports(context.Background(), []store.CrewReport{{ID: id, ThreadID: l.ThreadID, TargetID: l.CaptainID, Payload: raw, CreatedAt: at}})
}
