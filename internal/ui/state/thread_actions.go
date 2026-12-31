package state

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// What the thread menus of the desktop and the phone do.

const threadActionTimeout = 20 * time.Second

// OnHub binds what the user asks for now to the hub on screen. After a switch
// to another one, calls to the returned backend fail, and the returned run
// drops their results.
func (s *AppState) OnHub(run RunCall) (Backend, RunCall) {
	epoch := s.HubEpoch()
	return s.PinHub(), func(timeout time.Duration, work func(ctx context.Context) error, done func(err error)) {
		run(timeout, work, func(err error) {
			if s.HubEpoch() == epoch {
				done(err)
			}
		})
	}
}

// CanRetry reports whether a message of a thread can be answered again: a retry
// stops what the agent does, also one that is on its way.
func (s *AppState) CanRetry(threadID string) bool {
	_ = s.Track(DomainThreads)
	if s.Retries.Has(threadID)() {
		return false
	}
	th, ok := s.KnownThread(threadID)
	return !ok || !th.AtWork() && th.Status != protocol.ThreadStatusWaiting
}

// KnownThread is FindThread that finds threads known only from a Captain's
// roster, or from what a page asked the hub for, as well. The latest counts.
func (s *AppState) KnownThread(id string) (*protocol.Thread, bool) {
	if th := s.read.byID[id]; th != nil {
		return th, true
	}
	return s.listedThread(id)
}

// listedThread finds a thread in the lists and the rosters.
func (s *AppState) listedThread(id string) (*protocol.Thread, bool) {
	if th, ok := s.FindThread(id); ok {
		return th, true
	}
	for _, roster := range s.CaptainRosters {
		for i := range roster {
			if roster[i].ID == id {
				return &roster[i], true
			}
		}
	}
	return nil, false
}

// TryThreadChange shows a change of a thread at once and has the hub make
// it. When the hub refuses, undo takes back what still stands as tried, and
// the reason shows under failed.
func (s *AppState) TryThreadChange(run RunCall, threadID, failed string, change func(*protocol.Thread), undo func(cur *protocol.Thread, tried, was protocol.Thread), call func(ctx context.Context, hub Backend) error) {
	hub, run := s.OnHub(run)
	cur, ok := s.KnownThread(threadID)
	if !ok {
		return
	}
	was := *cur
	s.UpdateThreadCopies(threadID, change)
	tried := was
	change(&tried)
	run(threadActionTimeout, func(ctx context.Context) error { return call(ctx, hub) }, func(err error) {
		if err == nil {
			return
		}
		s.UpdateThreadCopies(threadID, func(th *protocol.Thread) { undo(th, tried, was) })
		s.PushToast(ToastError, failed, err.Error())
	})
}

// CanStop reports whether the thread's agent works on something that Stop ends.
func (s *AppState) CanStop(threadID string) bool {
	th, ok := s.KnownThread(threadID)
	return ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "") &&
		s.PendingLaunch(threadID) == nil && !s.StartingTurn(threadID)
}

// StopBackground leaves the list and the run alone until the agent reports
// what is still running.
func (s *AppState) StopBackground(run RunCall, threadID, stopID string) {
	hub, run := s.OnHub(run)
	run(threadActionTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadStopBackground, protocol.ThreadStopBackgroundParams{ThreadID: threadID, StopID: stopID}, nil)
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Stop failed", err.Error())
		}
	})
}

// StopThread stops the thread's agent.
func (s *AppState) StopThread(run RunCall, threadID string) {
	hub, run := s.OnHub(run)
	cur, ok := s.KnownThread(threadID)
	if !ok {
		return
	}
	was := *cur
	run(threadActionTimeout, func(ctx context.Context) error {
		return hub.StopThread(ctx, protocol.ThreadStopParams{ThreadID: threadID})
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Stop failed", err.Error())
			return
		}
		s.UpdateThreadCopies(threadID, func(th *protocol.Thread) {
			// Another run may have started before the answer came.
			if th.ActiveRunID == was.ActiveRunID && th.Status == was.Status {
				th.Status, th.ActiveRunID = protocol.ThreadStatusIdle, ""
			}
		})
		s.Touch(DomainThreads, DomainData)
	})
}

// CopyThreadLink copies a link that opens the thread in Nova.
func (s *AppState) CopyThreadLink(copyText func(string), threadID string) {
	copyText("nova://thread/" + threadID)
	s.PushToast(ToastInfo, "Link copied", "")
}

// OfferUnarchive tells of threads that were archived, with a way to undo that.
func (s *AppState) OfferUnarchive(title, body string, ids []string) {
	epoch := s.HubEpoch()
	s.PushToastAction(ToastSuccess, title, body, "Undo", func() {
		if s.HubEpoch() != epoch { // The toast outlives a switch to another hub.
			s.PushToast(ToastError, "Not unarchived", "The app uses another hub now.")
			return
		}
		for _, id := range ids {
			s.BringBack(id)
		}
	})
}

// ArchiveThread archives a thread, and offers to bring it back.
func (s *AppState) ArchiveThread(run RunCall, threadID string) {
	title := ""
	if th, ok := s.KnownThread(threadID); ok {
		title = th.Title
	}
	_, onHub := s.OnHub(run)
	told := func(timeout time.Duration, work func(context.Context) error, done func(error)) {
		onHub(timeout, work, func(err error) {
			if done(err); err == nil {
				s.OfferUnarchive("Archived", title, []string{threadID})
			}
		})
	}
	s.TryThreadChange(told, threadID, "Failed to archive thread", func(th *protocol.Thread) { th.Archived = true }, func(cur *protocol.Thread, tried, was protocol.Thread) {
		Back(&cur.Archived, tried.Archived, was.Archived)
	}, func(ctx context.Context, hub Backend) error {
		return hub.ArchiveThread(ctx, threadID, true)
	})
}

// PinThread pins a thread, or unpins it.
func (s *AppState) PinThread(run RunCall, threadID string, pinned bool) {
	s.TryThreadChange(run, threadID, "Failed to pin or unpin thread", func(th *protocol.Thread) { th.Pinned = pinned }, func(cur *protocol.Thread, tried, was protocol.Thread) {
		Back(&cur.Pinned, tried.Pinned, was.Pinned)
	}, func(ctx context.Context, hub Backend) error {
		return hub.PinThread(ctx, threadID, pinned)
	})
}

// DemoteCaptain makes a Captain a thread once the hub has.
func (s *AppState) DemoteCaptain(run RunCall, captainID string) {
	hub, run := s.OnHub(run)
	run(threadActionTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodCaptainDemote, protocol.IDParams{ID: captainID}, nil)
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Failed to demote Captain", err.Error())
			return
		}
		s.UpdateThreadCopies(captainID, func(th *protocol.Thread) { th.Kind, th.CaptainMeta = protocol.ThreadKindThread, nil })
		s.Captains = slices.DeleteFunc(s.Captains, func(t protocol.Thread) bool { return t.ID == captainID })
		s.Touch(DomainThreads)
		s.PushToast(ToastInfo, "Captain demoted", "Converted back to a standard thread")
	})
}

// ConfirmMakeCaptain asks whether a thread becomes a Captain, and makes it one.
func (s *AppState) ConfirmMakeCaptain(run RunCall, threadID string) {
	cur, ok := s.KnownThread(threadID)
	if !ok || !s.CanMakeCaptain(*cur) {
		return
	}
	hub, run := s.OnHub(run)
	th := *cur // What the dialog shows, whatever changes meanwhile.
	title := th.Title
	if title == "" {
		title = "Untitled"
	}
	// The hub refuses if the thread is on another machine than the one named here.
	body := fmt.Sprintf("It stays on %s and can start crew on other machines. It gets full access: it runs commands and changes files without asking. You can change that later in its menu.", s.HostDisplayName(th.HostID))
	if th.CaptainID != "" {
		body += " It stops being crew of its current Captain."
	}
	s.Modal = &ModalState{
		Kind:         "confirm",
		Title:        fmt.Sprintf("Make %q a Captain?", title),
		Body:         body,
		ConfirmLabel: "Make Captain",
		TargetID:     threadID,
		OnConfirm:    func() { s.makeCaptain(hub, run, threadID, th.HostID, title) },
	}
	s.Touch(DomainModal)
}

func (s *AppState) makeCaptain(hub Backend, run RunCall, threadID, hostID, title string) {
	var made protocol.Thread
	run(time.Minute, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodCaptainPromoteThread, protocol.CaptainPromoteThreadParams{ThreadID: threadID, HostID: hostID}, &made)
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, fmt.Sprintf("%q is not a Captain on the hub", title), err.Error())
			return
		}
		s.UnrecordedCaptains = slices.DeleteFunc(slices.Clone(s.UnrecordedCaptains), func(id string) bool { return id == threadID })
		if made.ID == threadID {
			s.UpsertThread(made)
		}
		s.PushToast(ToastSuccess, "Captain ready", fmt.Sprintf("%q can now start crew on other machines.", title))
	})
}

// branchSwitchOf is the thread whose branch is switched, and where it works.
type branchSwitchOf struct{ threadID, folder string }

// branchSwitch is a switch of a branch that the hub hasn't answered yet.
type branchSwitch struct {
	next   func() // sends the one that was asked for since, if any
	stands string // the branch that the thread is on
}

// SwitchBranch checks branch out in folder, which the thread works in, and shows
// it at once. The hub's Git refuses when that would overwrite uncommitted
// changes. The hub gets one switch of a thread in a folder at a time, and of those
// asked for meanwhile only the last, so that the answers come in the order of the
// checkouts. Once the thread works elsewhere, nothing more is sent, and its branch
// there stays as it is.
func (s *AppState) SwitchBranch(run RunCall, threadID, folder, branch string) {
	cur, ok := s.KnownThread(threadID)
	if !ok {
		return
	}
	hub, run := s.OnHub(run)
	was, key := *cur, branchSwitchOf{threadID, folder}
	moved := func(th *protocol.Thread) bool {
		// A thread that moves to another machine is archived on its old one.
		return th.Archived || th.HostID != was.HostID || th.WorktreePath != was.WorktreePath || th.ProjectID != was.ProjectID
	}
	s.UpdateThreadCopies(threadID, func(th *protocol.Thread) { th.Branch = branch })
	sw := s.branchSwitches[key]
	send := func() {
		sw.next = nil
		if now, ok := s.KnownThread(threadID); !ok || moved(now) {
			delete(s.branchSwitches, key)
			return
		}
		run(threadActionTimeout, func(ctx context.Context) error {
			return hub.Call(ctx, protocol.MethodGitCheckout, protocol.GitCheckoutParams{WorktreePath: folder, ThreadID: threadID, Branch: branch}, nil)
		}, func(err error) {
			if err == nil {
				sw.stands = branch
			} else {
				s.PushToast(ToastError, "Could not switch to "+branch, err.Error())
			}
			if sw.next != nil {
				sw.next()
				return
			}
			delete(s.branchSwitches, key)
			s.UpdateThreadCopies(threadID, func(th *protocol.Thread) {
				if th.Branch == branch && !moved(th) {
					th.Branch = sw.stands
				}
			})
		})
	}
	if sw != nil {
		sw.next = send
		return
	}
	sw = &branchSwitch{stands: was.Branch}
	if s.branchSwitches == nil {
		s.branchSwitches = make(map[branchSwitchOf]*branchSwitch)
	}
	s.branchSwitches[key] = sw
	send()
}

// MoveThreadToProject has the thread work in a project, or in none if projectID
// is "". The mode is that of ThreadUpdateParams, and worktreePath the folder of
// an existing worktree. The function moved, if any, is told of the success. A new
// worktree gets into the list with the hint that the hub sends of it.
func (s *AppState) MoveThreadToProject(run RunCall, threadID, projectID, mode, worktreePath, baseBranch string, moved func()) {
	if s == nil || threadID == "" {
		return
	}
	hub, run := s.OnHub(run)
	pid := strings.TrimSpace(projectID)
	md := strings.TrimSpace(mode)
	wp := strings.TrimSpace(worktreePath)
	bb := strings.TrimSpace(baseBranch)

	params := protocol.ThreadUpdateParams{
		ID:           threadID,
		ProjectID:    &pid,
		WorktreeMode: &md,
	}
	if wp != "" {
		params.WorktreePath = &wp
	}
	if bb != "" {
		params.BaseBranch = &bb
	}

	var updated protocol.Thread
	run(threadActionTimeout, func(ctx context.Context) (err error) {
		updated, err = hub.UpdateThread(ctx, params)
		return err
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Failed to move thread", err.Error())
			return
		}
		if s.ThreadDeleted(threadID) {
			return
		}
		if updated.ID == "" {
			updated.ID = threadID
		}
		// Preserve cached fields if a minimal test backend returned only ID.
		if prev, ok := s.FindThread(threadID); ok {
			if updated.Title == "" {
				updated.Title = prev.Title
			}
			if updated.Kind == "" {
				updated.Kind = prev.Kind
			}
			if updated.Status == "" {
				updated.Status = prev.Status
			}
			if updated.ProjectID == "" && pid != "" {
				updated.ProjectID = pid
			}
			if updated.WorktreeMode == "" && md != "" {
				updated.WorktreeMode = md
			}
			if updated.WorktreePath == "" && wp != "" {
				updated.WorktreePath = wp
			}
			if updated.Branch == "" && bb != "" {
				updated.Branch = bb
			}
			if !updated.UpdatedAt.IsZero() && prev.UpdatedAt.After(updated.UpdatedAt) {
				updated = *prev // It has changed again since.
			}
		}
		s.UpsertThread(updated)
		if moved != nil {
			moved()
		}
		summary := "Moved to Scratch workspace"
		if updated.ProjectID != "" {
			projName := updated.ProjectID
			for _, pr := range s.Projects {
				if pr.ID == updated.ProjectID {
					projName = pr.Name
					break
				}
			}
			switch updated.WorktreeMode {
			case "checkout":
				summary = "Checkout · " + projName
			case "existing_worktree", "worktree":
				if updated.WorktreePath != "" {
					summary = "Worktree · " + filepath.Base(updated.WorktreePath)
				} else {
					summary = "Worktree · " + projName
				}
			default:
				summary = projName
			}
		}
		s.PushToast(ToastSuccess, "Workspace updated", summary)
	})
}

// MoveTargetHosts are the machines that a thread can move to.
func (s *AppState) MoveTargetHosts(th protocol.Thread) []protocol.Host {
	if s == nil {
		return nil
	}
	currentHostID := th.HostID
	curRemote := s.IsRemoteHost(currentHostID)
	out := make([]protocol.Host, 0, len(s.Hosts)+1)
	hasLocal := false
	for _, h := range s.Hosts {
		if h.IsLocal || h.Kind == protocol.HostKindLocal || h.ID == "local" {
			hasLocal = true
			if curRemote {
				out = append(out, h)
			}
			continue
		}
		if _, gone := s.DeletedMachine(h.ID); gone || h.ID == "" || h.ID == currentHostID || s.HostDisabled(h.ID) {
			continue
		}
		if h.Kind == protocol.HostKindSandbox {
			if h.Status != protocol.HostStatusError {
				out = append(out, h)
			}
			continue
		}
		if h.Status == protocol.HostStatusOnline || h.Status == protocol.HostStatusConnecting {
			out = append(out, h)
		}
	}
	if curRemote && !hasLocal {
		out = append([]protocol.Host{{
			ID:        "local",
			Name:      "Local Mac",
			Kind:      protocol.HostKindLocal,
			Transport: protocol.HostTransportLocal,
			Status:    protocol.HostStatusOnline,
			IsLocal:   true,
			Enabled:   true,
		}}, out...)
	}
	if th.Kind == protocol.ThreadKindCaptain {
		out = slices.DeleteFunc(out, func(h protocol.Host) bool { return !s.CaptainCanMoveTo(h.ID) })
	}
	return out
}

// MoveTargetLabel names h in the menu that moves a thread. A remote hub
// calls its own machine local, so it goes by the app's name for the hub.
func (s *AppState) MoveTargetLabel(h protocol.Host) (name, subtitle string) {
	if place := s.HostPlace(h.ID); place.Hub {
		return place.Label, place.Title
	}
	return cmp.Or(h.Name, s.HostDisplayName(h.ID)), moveTargetSubtitle(h)
}

func moveTargetSubtitle(h protocol.Host) string {
	if h.IsLocal || h.Kind == protocol.HostKindLocal {
		return "This computer"
	}
	parts := make([]string, 0, 2)
	if h.Sandbox != nil && h.Sandbox.ProviderID != "" {
		parts = append(parts, SandboxProviderShortName(h.Sandbox.ProviderID))
	}
	if h.Status != "" {
		parts = append(parts, string(h.Status))
	}
	return strings.Join(parts, " · ")
}

// MoveThreadToHost moves a thread to another machine and has open show it
// there. Where follow is set and says no, as the user has gone elsewhere, the
// notice of the move offers to open it instead.
func (s *AppState) MoveThreadToHost(run RunCall, threadID, targetHostID string, open func(threadID string), follow func() bool) {
	if s == nil || threadID == "" || targetHostID == "" {
		return
	}
	params := protocol.ThreadMoveHostParams{
		ThreadID:          threadID,
		TargetHostID:      targetHostID,
		IncludeDirtyPatch: true,
		ArchiveSource:     true,
	}
	var res protocol.ThreadMoveHostResult
	hub, run := s.OnHub(run)
	run(threadActionTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadMoveHost, params, &res)
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Failed to move thread", err.Error())
			return
		}
		// A warning may be that the old thread could not be archived. The hub
		// announces what became of it.
		if len(res.Warnings) == 0 {
			s.UpdateThreadCopies(threadID, func(th *protocol.Thread) { th.Archived = true })
		}
		var offer func()
		if res.TargetThread.ID != "" {
			if res.TargetThread.HostID == "" && s.IsRemoteHost(targetHostID) {
				res.TargetThread.HostID = targetHostID
			}
			s.UpsertThread(res.TargetThread)
			if follow == nil || follow() {
				open(res.TargetThread.ID)
			} else {
				epoch := s.HubEpoch()
				offer = func() {
					if s.HubEpoch() == epoch { // The notice outlives a switch.
						open(res.TargetThread.ID)
					}
				}
			}
		}
		dest := s.HostDisplayName(targetHostID)
		if place := s.HostPlace(targetHostID); place.Hub {
			dest = place.Label
		}
		body := "Moved to " + dest
		if res.OnlyInOldThread != "" {
			body += " · Only in the old thread: " + res.OnlyInOldThread
		}
		if len(res.Warnings) > 0 {
			body += " · Warning: " + strings.Join(res.Warnings, "; ")
		}
		if offer != nil {
			s.PushToastAction(ToastSuccess, "Thread moved", body, "Open", offer)
			return
		}
		s.PushToast(ToastSuccess, "Thread moved", body)
	})
}

// stillCaptain says that nothing was done if another client has made the
// Captain a thread, or archived it, while the user was asked about it.
func (s *AppState) stillCaptain(id string) bool {
	if th, ok := s.KnownThread(id); ok && th.Kind == protocol.ThreadKindCaptain && !th.Archived {
		return true
	}
	s.PushToast(ToastInfo, "The thread has changed", "Nothing was done.")
	return false
}

// ConfirmDeleteCaptain asks whether to delete a Captain, and deletes it. A
// launch that isn't finished goes at once.
func (s *AppState) ConfirmDeleteCaptain(run RunCall, captainID, title string, gone func()) {
	if IsPendingLaunchID(captainID) {
		s.DeleteCaptain(run, captainID, title, gone)
		return
	}
	s.ConfirmDeleteThreads(run, []string{captainID}, fmt.Sprintf("Delete %q?", title), "Its messages are deleted too.", func(how protocol.ThreadDeleteParams) {
		if s.stillCaptain(captainID) {
			s.deleteCaptain(run, captainID, title, how, gone)
		}
	})
}

// DeleteCaptain deletes a Captain. gone, if set, runs once it is.
func (s *AppState) DeleteCaptain(run RunCall, captainID, title string, gone func()) {
	s.deleteCaptain(run, captainID, title, protocol.ThreadDeleteParams{}, gone)
}

func (s *AppState) deleteCaptain(run RunCall, captainID, title string, how protocol.ThreadDeleteParams, gone func()) {
	if s == nil || captainID == "" {
		return
	}
	if IsPendingLaunchID(captainID) {
		s.DismissPendingLaunch(captainID)
		return
	}
	s.PushToast(ToastInfo, "Deleting Captain", title)
	// Another client may make it a thread before the user answers about its sandbox.
	still := func() bool { return s.stillCaptain(captainID) }
	hub, run := s.OnHub(run)
	how.ID = captainID
	s.deleteThread(hub, run, how, still, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Failed to delete Captain", err.Error())
			return
		}
		s.dropDeletedCaptain(captainID, title)
		if gone != nil {
			gone()
		}
	})
}

// dropDeletedCaptain takes a Captain that the hub has deleted out of the
// window, with its crew and its sandbox when nothing else is on that.
func (s *AppState) dropDeletedCaptain(captainID, title string) {
	hostID := ""
	if th, ok := s.FindThread(captainID); ok {
		hostID = strings.TrimSpace(th.HostID)
	}
	isSandboxHost := false
	if _, gone := s.DeletedMachine(hostID); hostID != "" && !gone {
		if h, ok := s.HostByID(hostID); ok && h.Kind == protocol.HostKindSandbox {
			isSandboxHost = true
		} else {
			for _, sb := range s.Sandboxes {
				if sb.HostID == hostID {
					isSandboxHost = true
					break
				}
			}
		}
	}

	if isSandboxHost {
		var childIDs []string
		for _, th := range s.Threads {
			if th.ID != "" && th.ID != captainID && th.HostID == hostID && (th.CaptainID == captainID || th.ParentThreadID == captainID) {
				childIDs = append(childIDs, th.ID)
			}
		}
		for _, cid := range childIDs {
			s.RemoveThread(cid)
		}
	}
	s.RemoveThread(captainID)

	prunedSandbox := false
	if isSandboxHost && hostID != "" {
		hasRemaining := false
		for _, th := range s.Threads {
			if !th.Archived && th.HostID == hostID {
				hasRemaining = true
				break
			}
		}
		if !hasRemaining {
			for _, cp := range s.Captains {
				if !cp.Archived && cp.HostID == hostID {
					hasRemaining = true
					break
				}
			}
		}
		if !hasRemaining {
			name := s.HostDisplayName(hostID)
			s.MachineDeleted(hostID, name)
			for _, sb := range slices.Clone(s.Sandboxes) {
				if sb.HostID == hostID {
					s.RemoveSandbox(sb.ID)
				}
			}
			prunedSandbox = true
		}
	}

	toastTitle := "Captain deleted"
	if prunedSandbox {
		toastTitle = "Captain and linked sandbox deleted"
	}
	s.PushToast(ToastInfo, toastTitle, title)
}

// RetryCaptain runs a Captain that failed again.
func (s *AppState) RetryCaptain(run RunCall, capThread protocol.Thread) {
	if s == nil || capThread.ID == "" {
		return
	}
	captainID := capThread.ID
	if pl := s.PendingLaunch(captainID); pl != nil && pl.RetryFn != nil {
		pl.RetryFn()
		return
	}
	hub, run := s.OnHub(run)
	was, hadError := s.ThreadErrors[captainID]
	delete(s.ThreadErrors, captainID)
	s.SetThreadStatus(captainID, protocol.ThreadStatusWorking)
	s.PushToast(ToastInfo, "Retrying Captain", capThread.Title)

	onDone := func(err error) {
		if err != nil {
			if th, ok := s.KnownThread(captainID); ok && th.Status == protocol.ThreadStatusWorking && th.ActiveRunID == "" {
				s.SetThreadStatus(captainID, protocol.ThreadStatusError)
				s.UpdateThreadCopies(captainID, func(th *protocol.Thread) {
					th.LastError = capThread.LastError
				})
				if hadError {
					s.ThreadErrors[captainID] = was
				}
			}
			s.PushToast(ToastError, "Retry failed", err.Error())
		}
	}
	timeout := s.MessageTimeout(captainID, 15*time.Second)
	run = s.WaitForAccessPick(captainID, run)
	if msgID := s.LastUserMessageID(captainID); msgID != "" {
		run(timeout, func(ctx context.Context) error {
			return hub.Call(ctx, protocol.MethodMessageRetry, protocol.MessageRetryParams{
				ThreadID:  captainID,
				MessageID: msgID,
			}, nil)
		}, onDone)
		return
	}
	// It names no access or model: the hub goes by what the Captain has.
	params := protocol.MessageSendParams{
		ThreadID:   captainID,
		Text:       "Retry starting this Captain session and report your status.",
		ProviderID: capThread.ProviderID,
		Effort:     capThread.Effort,
		Speed:      capThread.Speed,
	}
	run(timeout, func(ctx context.Context) error {
		_, err := hub.SendMessage(ctx, params)
		if errors.Is(err, ErrBackendUnavailable) {
			return hub.Call(ctx, protocol.MethodMessageSend, params, nil)
		}
		return err
	}, onDone)
}

// CompactThread has the agent summarize the earlier turns of a thread. done
// runs once it has.
func (s *AppState) CompactThread(threadID string, done func()) {
	s.PushToast(ToastInfo, "Compacting the context", "The agent summarizes earlier turns. This may take a few minutes.")
	hub, run := s.OnHub(s.RunBackend)
	run(0, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadCompact, protocol.ThreadCompactParams{ThreadID: threadID}, nil)
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "The context wasn't compacted", err.Error())
			return
		}
		if done != nil {
			done()
		}
		s.PushToast(ToastInfo, "Context compacted", "Earlier turns summarized.")
	})
}
