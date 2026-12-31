package state

import (
	"cmp"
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
// attachments, those of the thread's first message.
func (s *AppState) StartLaunch(p protocol.LaunchStartParams, attachments ...protocol.Attachment) string {
	p.ID = s.NextPendingLaunchID()
	pl := &PendingLaunch{request: &p, hubID: s.ActiveHub.ID, startedHere: true, Attachments: attachments}
	s.fillPendingLaunch(pl, protocol.NewLaunch(p, time.Now()))
	s.StartPendingLaunch(pl)
	s.deliverLaunch(pl)
	return p.ID
}

// deliverLaunch sends pl's request until the hub answers. The hub starts an ID
// only once, so sending again after a lost connection is safe.
func (s *AppState) deliverLaunch(pl *PendingLaunch) {
	backend, epoch, req := s.PinHub(), s.HubEpoch(), *pl.request
	deliverCtx, cancel := context.WithCancel(context.Background())
	pl.cancelDelivery = cancel
	background := s.Window() != nil || s.asyncDispatch != nil
	var l protocol.Launch
	s.runAsync(launchDeliverTimeout, func(ctx context.Context) error {
		for {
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
		if err == nil && req.Thread != nil {
			s.messageAccepted()
		}
		if s.HubEpoch() != epoch {
			if err == nil {
				s.leftLaunches = slices.DeleteFunc(s.leftLaunches, func(left *PendingLaunch) bool { return left == pl })
			} else if slices.Contains(s.leftLaunches, pl) {
				s.PushToast(ToastError, "Could not start "+pl.Title, "It waits on the hub you left.")
			}
			return
		}
		if s.PendingLaunch(req.ID) != pl {
			return // dismissed, or already done
		}
		if err == nil {
			s.ApplyLaunch(l)
			return
		}
		if pl.confirmedAt.IsZero() {
			s.FailPendingLaunch(req.ID, launchDeliveryError(err))
			s.toastLaunchFailure(pl)
		}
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
		s.fillPendingLaunch(pl, protocol.NewLaunch(*pl.request, time.Now()))
		s.showPendingLaunch(pl)
		s.deliverLaunch(pl)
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

// DismissPendingLaunch removes a launch and its placeholder thread, and has
// the hub stop and forget it. It returns what the user wrote for it.
func (s *AppState) DismissPendingLaunch(id string) (d ComposerDraft) {
	if s == nil || id == "" {
		return d
	}
	d = s.launchDraft(s.PendingLaunch(id))
	if pl := s.PendingLaunch(id); pl != nil && pl.cancelDelivery != nil {
		pl.cancelDelivery()
	}
	s.setLaunchRev(id, dismissedRev)
	delete(s.PendingLaunches, id)
	s.RemoveThread(id)
	epoch := s.HubEpoch()
	s.sendDismiss(id, func(err error) {
		if err != nil && s.HubEpoch() == epoch {
			s.PushToast(ToastWarning, "Not deleted on the hub yet", err.Error()+". Until it is, it may show again.")
		}
	})
	return d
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
	if l.ID == "" || l.Rev <= s.launchRevs[l.ID] {
		return
	}
	s.setLaunchRev(l.ID, l.Rev)
	pl := s.PendingLaunch(l.ID)
	switch l.Status {
	case protocol.LaunchDismissed:
		if pl != nil {
			delete(s.PendingLaunches, l.ID)
			s.RemoveThread(l.ID)
		}
		return
	case protocol.LaunchDone:
		if l.Thread == nil {
			return
		}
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
			delete(s.PendingLaunches, id) // dismissed while this client was away
			s.RemoveThread(id)
		}
	}
	// Those started here just before the user left this hub.
	s.leftLaunches = slices.DeleteFunc(s.leftLaunches, func(pl *PendingLaunch) bool {
		if pl.hubID != s.ActiveHub.ID {
			return false
		}
		if s.launchRevs[pl.ID] == 0 { // the hub has said nothing of it
			s.showPendingLaunch(pl)
			s.FailPendingLaunch(pl.ID, cmp.Or(pl.Error, "You switched to another hub before this one answered."))
		}
		return true
	})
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

func (s *AppState) resetLaunches() {
	for _, pl := range s.PendingLaunches {
		if pl.cancelDelivery != nil {
			pl.cancelDelivery()
		}
		if pl.confirmedAt.IsZero() && pl.request != nil {
			s.leftLaunches = append(s.leftLaunches, pl)
		}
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
