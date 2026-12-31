package state

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// The hub does all the work of a launch (protocol.Launch). This file requests
// launches and mirrors the hub's records as placeholder threads.

type (
	LaunchStep       = protocol.LaunchStep
	LaunchStepStatus = protocol.LaunchStepStatus
)

const (
	LaunchStepPending = protocol.LaunchStepPending
	LaunchStepRunning = protocol.LaunchStepRunning
	LaunchStepDone    = protocol.LaunchStepDone
	LaunchStepError   = protocol.LaunchStepError
)

const (
	launchCallTimeout    = 10 * time.Second
	launchDeliverTimeout = 3 * time.Minute

	// dismissedRev hides every record of a launch dismissed here.
	dismissedRev = math.MaxInt64
)

// StartLaunch asks the hub to set up a thread or Captain and opens its
// placeholder at once. It returns the placeholder's ID, which LaunchedThread
// maps to the thread once the hub has made it. The placeholder shows
// attachments, those of the thread's first message. An empty ID means the
// device could not keep the request and the composer must keep the draft.
func (s *AppState) StartLaunch(p protocol.LaunchStartParams, attachments ...protocol.Attachment) string {
	if s.ActiveHub.Key() == "" {
		s.PushToast(ToastError, "Could not save launch", "Choose a hub first.")
		return ""
	}
	p.ID = s.NextPendingLaunchID()
	msg := UnsentMessage{CommandID: p.ID, Launch: &p, Attachments: attachments}
	if !s.recordLaunch(msg, true) {
		return ""
	}
	return p.ID
}

const WaitingForHub = "Waiting for the hub"

const unknownLaunchOutcome = "This may have started more than a day ago. Check your threads before sending it again."

// The hub forgets completed launches after a day. An old launch.start could
// create another thread. launch.retry, in contrast, never starts an unknown ID.
func (m UnsentMessage) launchExpired() bool {
	return m.Launch != nil && m.LaunchStatus == "" && m.MayHaveArrived && time.Since(m.At) >= waitingLimit
}

// recordLaunch keeps the whole request before opening the chat or calling
// launch.start. A retry uses the same ID, even after a lost reply.
func (s *AppState) recordLaunch(msg UnsentMessage, open bool) bool {
	save := func() (err error) {
		msg, _, err = s.RecordSend(msg.CommandID, msg, true)
		return err
	}
	var err error
	if open && msg.Launch.Thread != nil && s.TransferLaunch != nil {
		err = s.TransferLaunch(msg.CommandID, msg.Launch.Thread.ProjectID, nil, save)
	} else {
		err = save()
	}
	if err != nil {
		s.PushToast(ToastError, "Could not save launch", err.Error())
		return false
	}
	s.showUnsentLaunch(msg, open)
	return true
}

func (s *AppState) restoreUnsentLaunches() {
	for id, msgs := range s.UnsentMessages {
		for _, m := range msgs {
			if m.Launch != nil && s.forThisHub(m) && s.PendingLaunch(id) == nil {
				s.showUnsentLaunch(m, false)
			}
		}
	}
}

func (s *AppState) showUnsentLaunch(m UnsentMessage, open bool) {
	pl := &PendingLaunch{request: m.Launch, startedHere: true, Attachments: m.Attachments}
	s.fillPendingLaunch(pl, protocol.NewLaunch(*m.Launch, m.At))
	if m.LaunchStatus != "" {
		pl.confirmedAt = time.Now()
		pl.Waiting = m.LaunchStatus == protocol.LaunchRunning
		pl.Steps = nil
	} else if !m.Sending {
		pl.Waiting = m.Waiting
		pl.localOnly = !m.MayHaveArrived
		pl.Steps = nil
	}
	if open {
		if pl.Kind == protocol.ThreadKindCaptain && s.ShowNewCaptainModal {
			s.CloseNewCaptainModal()
		}
		s.StartPendingLaunch(pl)
	} else {
		s.showPendingLaunch(pl)
	}
	if m.Sending {
		s.deliverLaunch(pl, m)
	} else if !pl.Waiting {
		s.FailPendingLaunch(pl.ID, m.Reason)
		if m.launchExpired() {
			pl.RetryFn = nil
		}
	}
}

// deliverLaunch sends pl's request until the hub answers. The hub starts an ID
// only once, so sending again after a lost connection is safe.
func (s *AppState) deliverLaunch(pl *PendingLaunch, msg UnsentMessage) {
	backend, epoch, req := s.PinHub(), s.HubEpoch(), *pl.request
	deliverCtx, cancel := context.WithCancel(context.Background())
	pl.cancelDelivery = cancel
	background := s.Window() != nil || s.asyncDispatch != nil
	var l protocol.Launch
	s.runAsync(launchDeliverTimeout, func(ctx context.Context) error {
		for {
			if msg.launchExpired() {
				return protocol.NewRPCError(protocol.ErrCodeConflict, unknownLaunchOutcome, false)
			}
			err := callLaunchStart(deliverCtx, backend, req, &l)
			var rpcErr *protocol.RPCError
			if err == nil || errors.As(err, &rpcErr) || !background || s.HubEpoch() != epoch {
				return err
			}
			select {
			case <-ctx.Done():
				return err
			case <-deliverCtx.Done():
				return err
			case <-time.After(time.Second):
			}
		}
	}, func(err error) {
		cancel()
		if s.HubEpoch() != epoch || s.PendingLaunch(req.ID) != pl || !pl.confirmedAt.IsZero() {
			return // switched, dismissed, or already confirmed by the hub's records
		}
		if err == nil {
			s.ApplyLaunch(l)
			return
		}
		s.KeepUnsent(req.ID, msg, err)
		s.wantHub()
		s.SendWaitingOf(req.ID)
	})
}

func callLaunchStart(ctx context.Context, backend Backend, req protocol.LaunchStartParams, l *protocol.Launch) error {
	ctx, cancel := context.WithTimeout(ctx, launchCallTimeout)
	defer cancel()
	return backend.Call(ctx, protocol.MethodLaunchStart, req, l)
}

func launchDeliveryError(err error) string {
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) {
		return "Could not reach the hub: " + err.Error()
	}
	if rpcErr.Code == protocol.ErrCodeNotFound && strings.Contains(rpcErr.Message, protocol.MethodLaunchStart) {
		return "This hub runs an older novad that cannot launch threads for this app. Update novad on the hub."
	}
	return rpcErr.Message
}

// RetryLaunch has the hub run a failed launch again.
func (s *AppState) RetryLaunch(id string) {
	pl := s.PendingLaunch(id)
	if pl == nil || !pl.Failed || s.Backend == nil {
		return
	}
	if pl.confirmedAt.IsZero() && pl.request != nil {
		if i := s.unsentAt(id, id); i >= 0 {
			msg := s.UnsentMessages[id][i]
			if msg.launchExpired() {
				pl.RetryFn = nil
				s.FailPendingLaunch(id, unknownLaunchOutcome)
				return
			}
			s.recordLaunch(msg, false)
		}
		return
	}
	backend, epoch := s.PinHub(), s.HubEpoch()
	var l protocol.Launch
	s.runAsync(launchCallTimeout, func(ctx context.Context) error {
		return backend.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: id}, &l)
	}, func(err error) {
		if epoch != s.HubEpoch() {
			return
		}
		if err != nil {
			s.PushToast(ToastError, "Retry failed", err.Error())
			return
		}
		pl.startedHere = true
		s.ApplyLaunch(l)
	})
}

// ComposerPlaceholder explains why a pending thread can't take another message.
func (pl *PendingLaunch) ComposerPlaceholder() string {
	switch {
	case pl.Waiting:
		return WaitingForHub
	case pl.CanEditPrompt():
		return "Message not sent"
	case pl.Failed:
		return "Setup failed — retry or dismiss above"
	default:
		return "Setting up environment…"
	}
}

// CanEditPrompt reports whether this device has a failed first message to edit.
func (pl *PendingLaunch) CanEditPrompt() bool {
	return pl.Failed && pl.request != nil && pl.request.Thread != nil
}

// takeLaunch must succeed before the placeholder goes or a draft replaces it.
// Otherwise a restart could send what the user took back.
func (s *AppState) takeLaunch(id string, edit *ComposerDraft) bool {
	if s == nil || id == "" {
		return false
	}
	if i := s.unsentAt(id, id); i >= 0 {
		msgs := s.UnsentMessages[id]
		if !s.forThisHub(msgs[i]) {
			return false
		}
		remove := func() error { return s.changeUnsent(id, slices.Delete(slices.Clone(msgs), i, i+1)) }
		var err error
		if edit != nil && edit.Start != nil && s.TransferLaunch != nil {
			err = s.TransferLaunch(id, edit.Start.ProjectID, edit, remove)
		} else {
			err = remove()
		}
		if err != nil {
			s.PushToast(ToastError, "Could not take the message back", err.Error())
			return false
		}
	}
	return true
}

// DismissPendingLaunch removes a launch and its placeholder thread, and has
// the hub stop and forget it. It returns what the user wrote for it.
func (s *AppState) DismissPendingLaunch(id string) (d ComposerDraft) {
	if !s.takeLaunch(id, nil) {
		return d
	}
	d = s.launchDraft(s.PendingLaunch(id))
	s.dismissLaunch(id)
	return d
}

// EditPendingLaunch hands the first message to the phone's new-chat composer.
func (s *AppState) EditPendingLaunch(id string) ComposerDraft {
	d := s.launchDraft(s.PendingLaunch(id))
	if !s.takeLaunch(id, &d) {
		return ComposerDraft{}
	}
	s.dismissLaunch(id)
	return d
}

func (s *AppState) dismissLaunch(id string) {
	pl := s.PendingLaunch(id)
	if pl != nil && pl.cancelDelivery != nil {
		pl.cancelDelivery()
	}
	s.setLaunchRev(id, dismissedRev)
	delete(s.PendingLaunches, id)
	s.RemoveThread(id)
	if pl != nil && pl.localOnly {
		return
	}
	epoch := s.HubEpoch()
	s.sendDismiss(id, func(err error) {
		if err != nil && s.HubEpoch() == epoch {
			s.PushToast(ToastWarning, "Not deleted on the hub yet", err.Error()+". Until it is, it may show again.")
		}
	})
}

func (s *AppState) sendDismiss(id string, done func(error)) {
	if s.Backend != nil {
		call := s.Backend.Call
		if b, ok := s.Backend.(interface {
			PinCall() func(context.Context, string, any, any) error
		}); ok {
			call = b.PinCall() // this hub, even if the user switches right away
		}
		s.runAsync(launchCallTimeout, func(ctx context.Context) error {
			return call(ctx, protocol.MethodLaunchDismiss, protocol.IDParams{ID: id}, nil)
		}, done)
	}
}

// ApplyLaunch mirrors a launch record from the hub. Any client may have
// started the launch.
func (s *AppState) ApplyLaunch(l protocol.Launch) {
	if l.ID == "" || l.Rev <= s.launchRevs[l.ID] || l.Status == protocol.LaunchDone && l.Thread == nil {
		return
	}
	s.setLaunchRev(l.ID, l.Rev)
	pl := s.PendingLaunch(l.ID)
	if pl != nil && pl.request != nil && pl.confirmedAt.IsZero() {
		if pl.cancelDelivery != nil {
			pl.cancelDelivery()
		}
		if pl.request.Thread != nil && l.Status != protocol.LaunchDismissed {
			s.messageAccepted()
		}
	}
	if i := s.unsentAt(l.ID, l.ID); i >= 0 && s.forThisHub(s.UnsentMessages[l.ID][i]) {
		m := s.UnsentMessages[l.ID][i]
		switch l.Status {
		case protocol.LaunchDone, protocol.LaunchDismissed:
			s.SentUnsent(l.ID, l.ID)
		case protocol.LaunchRunning, protocol.LaunchFailed:
			// Accepting the request isn't starting the thread. Keep the full
			// local request through setup, without sending it a second time.
			if m.LaunchStatus != l.Status || m.Reason != l.Error {
				m.Sending, m.Waiting, m.NoAnswer = false, false, false
				m.LaunchStatus, m.Reason = l.Status, l.Error
				s.SaveUnsentMessage(l.ID, m)
			}
		}
	}
	switch l.Status {
	case protocol.LaunchDismissed:
		if pl != nil {
			delete(s.PendingLaunches, l.ID)
			s.RemoveThread(l.ID)
		}
		return
	case protocol.LaunchDone:
		if s.ThreadDeleted(l.Thread.ID) { // before this client heard of the launch
			if pl != nil {
				s.RemoveThread(l.ID)
			}
			return
		}
		if s.launchedThreads == nil {
			s.launchedThreads = make(map[string]string)
		}
		s.launchedThreads[l.ID] = l.Thread.ID
		s.moveDrafts()
		th := *l.Thread
		if cur, ok := s.FindThread(th.ID); ok {
			th = *cur // newer than the record, which has the thread as created
		}
		if pl != nil {
			s.CompletePendingLaunch(l.ID, th)
			if pl.startedHere && pl.Kind == protocol.ThreadKindCaptain {
				s.PushToast(ToastSuccess, "Captain created", th.Title)
			}
		}
		s.Touch(DomainThreads, DomainNav)
		return
	}
	if pl == nil {
		pl = &PendingLaunch{}
	}
	wasFailed := pl.Failed
	s.fillPendingLaunch(pl, l)
	pl.Waiting, pl.localOnly = false, false
	pl.confirmedAt = time.Now()
	s.showPendingLaunch(pl)
	if pl.Failed && !wasFailed && pl.startedHere {
		s.toastLaunchFailure(pl)
	}
}

// ApplyLaunches mirrors the hub's launch.list, requested at asked.
func (s *AppState) ApplyLaunches(launches []protocol.Launch, asked time.Time) {
	listed := make(map[string]bool, len(launches))
	for _, l := range launches {
		listed[l.ID] = true
		if s.launchRevs[l.ID] == dismissedRev {
			s.sendDismiss(l.ID, func(error) {}) // the hub missed it
		}
		s.ApplyLaunch(l)
	}
	for id, pl := range s.PendingLaunches {
		if !listed[id] && !pl.confirmedAt.IsZero() && pl.confirmedAt.Before(asked) {
			if s.unsentAt(id, id) >= 0 {
				// An absent record can also mean that the hub pruned it.
				if !pl.Failed {
					s.FailPendingLaunch(id, "The hub no longer lists this launch. Check your threads before sending it again.")
				}
				continue
			}
			delete(s.PendingLaunches, id) // dismissed while this client was away
			s.RemoveThread(id)
		}
	}
	s.launchesListed = true
	s.moveDrafts()
	s.Touch(DomainThreads, DomainData)
}

// LaunchedThread resolves a placeholder ID: to its thread once launched, to
// itself while it is setting up, and to "" when the launch is gone.
func (s *AppState) LaunchedThread(id string) string {
	if !IsPendingLaunchID(id) {
		return id
	}
	if tid := s.launchedThreads[id]; tid != "" {
		return tid
	}
	if s.PendingLaunch(id) != nil || !s.launchesListed {
		return id
	}
	return ""
}

func (s *AppState) hideUnsentLaunches() {
	for id, pl := range s.PendingLaunches {
		if pl.request != nil {
			s.interruptLaunch(pl)
			s.RemoveThread(id)
		}
	}
}

func (s *AppState) interruptLaunch(pl *PendingLaunch) {
	if pl.cancelDelivery != nil {
		pl.cancelDelivery()
	}
	if i := s.unsentAt(pl.ID, pl.ID); i >= 0 {
		s.UnsentMessages[pl.ID][i].interrupted()
	}
}

func (s *AppState) resetLaunches() {
	for _, pl := range s.PendingLaunches {
		s.interruptLaunch(pl)
	}
	s.PendingLaunches = make(map[string]*PendingLaunch)
	s.launchRevs, s.launchedThreads, s.launchesListed = nil, nil, false
}

func (s *AppState) setLaunchRev(id string, rev int64) {
	if s.launchRevs == nil {
		s.launchRevs = make(map[string]int64)
	}
	s.launchRevs[id] = rev
}

func (s *AppState) toastLaunchFailure(pl *PendingLaunch) {
	title := "Could not start thread"
	if pl.Kind == protocol.ThreadKindCaptain {
		title = "Could not launch Captain"
	}
	s.PushToast(ToastError, title, pl.Error)
}

func (s *AppState) fillPendingLaunch(pl *PendingLaunch, l protocol.Launch) {
	pl.ID, pl.Kind, pl.Title = l.ID, l.Kind, l.Title
	pl.HostID, pl.HostLabel = l.HostID, s.HostDisplayName(l.HostID)
	pl.ProjectID, pl.ProjectName = l.ProjectID, l.ProjectName
	pl.WorktreeMode, pl.Branch = l.WorktreeMode, l.Branch
	pl.ProviderID, pl.ModelID, pl.InitialPrompt = l.ProviderID, l.ModelID, l.Prompt
	if pl.request != nil && pl.request.Thread != nil {
		pl.InitialPrompt = pl.request.Thread.InitialPrompt
	}
	if len(pl.Attachments) == 0 {
		pl.Attachments = l.Attachments
	}
	pl.StartedAt, pl.Steps = l.StartedAt, l.Steps
	pl.Failed, pl.Error = l.Status == protocol.LaunchFailed, l.Error
	id := l.ID
	pl.RetryFn = func() { s.RetryLaunch(id) }
}

// showPendingLaunch puts pl's placeholder thread and prompt into the caches.
func (s *AppState) showPendingLaunch(pl *PendingLaunch) {
	if s.PendingLaunches == nil {
		s.PendingLaunches = make(map[string]*PendingLaunch)
	}
	s.PendingLaunches[pl.ID] = pl
	th := protocol.Thread{
		ID:           pl.ID,
		Kind:         pl.Kind,
		Title:        pl.Title,
		Status:       protocol.ThreadStatusWorking,
		HostID:       pl.HostID,
		ProjectID:    pl.ProjectID,
		WorktreeMode: pl.WorktreeMode,
		Branch:       pl.Branch,
		ProviderID:   pl.ProviderID,
		ModelID:      pl.ModelID,
		CreatedAt:    pl.StartedAt,
		UpdatedAt:    pl.StartedAt,
	}
	delete(s.ThreadErrors, pl.ID)
	if pl.Failed {
		th.Status, th.LastError = protocol.ThreadStatusError, pl.Error
		if s.ThreadErrors == nil {
			s.ThreadErrors = make(map[string]string)
		}
		s.ThreadErrors[pl.ID] = pl.Error
	}
	delete(s.read.deleted, pl.ID) // The placeholder comes back with its launch.
	s.UpsertThread(th)
	shown := s.ActiveMessages[pl.ID]
	if prompt := strings.TrimSpace(pl.InitialPrompt); (prompt != "" || len(pl.Attachments) > 0) && len(shown) == 0 {
		s.ActiveMessages[pl.ID] = []protocol.Message{{
			ID:            unsavedMessageID("init", pl.ID),
			ThreadID:      pl.ID,
			Role:          protocol.RoleUser,
			Status:        "complete",
			Text:          prompt,
			Attachments:   pl.Attachments,
			ActiveVersion: 1,
			VersionCount:  1,
			CreatedAt:     pl.StartedAt,
			UpdatedAt:     pl.StartedAt,
		}}
	} else if len(shown) == 1 && len(shown[0].Attachments) == 0 && len(pl.Attachments) > 0 {
		withFiles := shown[0] // The hub listed them only now.
		withFiles.Attachments = pl.Attachments
		s.ActiveMessages[pl.ID] = []protocol.Message{withFiles}
	}
	s.Touch(DomainThreads, DomainMessages)
}

// RestorePendingThreads puts back the placeholders that a fresh thread list
// from the hub, which does not have them, replaced.
func (s *AppState) RestorePendingThreads() {
	for id, pl := range s.PendingLaunches {
		if _, ok := s.FindThread(id); !ok {
			s.showPendingLaunch(pl)
		}
	}
}
