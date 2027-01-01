package state

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// CanSteer reports whether threadID's provider can take a message into its
// running turn (ProviderCapabilities.SteerInFlight). While a turn is running
// the hub steers into that turn's provider, so the composer's own picks,
// providerID and hostID, only fill in what the thread doesn't say.
func (s *AppState) CanSteer(threadID, providerID, hostID string) bool {
	if th, ok := s.KnownThread(threadID); ok {
		if th.Subagent != nil || s.AccessNotice(threadID) != "" {
			return false
		}
		if th.ActiveRunID != "" || th.Status == protocol.ThreadStatusWorking {
			providerID = cmp.Or(th.ProviderID, providerID)
		}
		providerID = cmp.Or(providerID, th.ProviderID)
		hostID = cmp.Or(th.HostID, hostID)
	}
	if providerID == "" {
		return false
	}
	return s.capabilities(providerID, hostID).SteerInFlight
}

// TakesDenyReason reports whether the agent that asks req gets the user's words with a
// denial.
func (s *AppState) TakesDenyReason(req protocol.RuntimeRequest) bool {
	if req.Kind != protocol.RequestKindPermission || req.ToolName == protocol.ToolCrossThreadSend {
		return false
	}
	th, ok := s.CrewThread(req.ThreadID)
	return ok && s.capabilities(cmp.Or(req.ProviderID, th.ProviderID), th.HostID).DenyReason
}

func (s *AppState) capabilities(providerID, hostID string) protocol.ProviderCapabilities {
	provs := s.ProvidersForHost(hostID)
	if len(provs) == 0 && s.IsRemoteHost(hostID) {
		provs = s.ProvidersForHost("")
	}
	if i := slices.IndexFunc(provs, func(p protocol.ProviderInfo) bool { return p.ID == providerID }); i >= 0 {
		return provs[i].Capabilities
	}
	return protocol.ProviderCapabilities{}
}

// QueuePausedNote says what has the messages of a paused queue go out.
const QueuePausedNote = "Paused. Send now or a new message resumes it."

// QueuePaused reports whether the queued messages of a thread wait for the user: Nova
// restarted since, or the last turn was stopped or failed.
func (s *AppState) QueuePaused(threadID string) bool {
	if slices.ContainsFunc(s.QueuedFollowUps(threadID), func(qm protocol.QueuedMessage) bool { return qm.Held }) {
		return true
	}
	th, ok := s.KnownThread(threadID)
	if !ok || th.AtWork() || th.LastRunLimit != nil && th.LastRunLimit.Then == protocol.LimitContinues {
		return false
	}
	switch th.LastRunStatus {
	case protocol.RunStatusInterrupted, protocol.RunStatusAborted, protocol.RunStatusFailed:
		return true
	}
	return false // A turn that ended well is followed by the next message at once.
}

// BusyDelivery is how a message sent while the agent works reaches it: "steer"
// if the provider can and the user didn't choose Queue, otherwise "queue".
func (s *AppState) BusyDelivery(canSteer bool) string {
	if !canSteer || s.Preferences.QueueWhileBusy() {
		return "queue"
	}
	return "steer"
}

// StartingTurn reports whether threadID's turn is still to be confirmed by the
// hub, which can take minutes while a sandbox wakes.
func (s *AppState) StartingTurn(threadID string) bool {
	if th, ok := s.KnownThread(threadID); ok && th.ActiveRunID != "" {
		return false
	}
	return slices.ContainsFunc(s.ActiveMessages[threadID], func(m protocol.Message) bool {
		saved, sending := s.sendingMessages[m.ID]
		return sending && saved == nil
	})
}

// QueuedFollowUps lists the user's messages waiting for threadID's turn to end.
func (s *AppState) QueuedFollowUps(threadID string) []protocol.QueuedMessage {
	return slices.DeleteFunc(slices.Clone(s.QueuedMessages[threadID]), func(qm protocol.QueuedMessage) bool {
		mode := strings.TrimSpace(qm.Mode)
		return strings.EqualFold(mode, protocol.QueuedMessageModeNotification) || mode == protocol.QueuedMessageModeWaiting
	})
}

// WaitingMessages lists the messages that the hub keeps until threadID's
// machine is awake.
func (s *AppState) WaitingMessages(threadID string) []protocol.QueuedMessage {
	return slices.DeleteFunc(slices.Clone(s.QueuedMessages[threadID]), func(qm protocol.QueuedMessage) bool {
		return qm.Mode != protocol.QueuedMessageModeWaiting
	})
}

// WaitingTitle says what msgs wait for, and why they could not be delivered if
// that was tried, or why they wait on.
func WaitingTitle(msgs []protocol.QueuedMessage) (title, reason string) {
	for _, qm := range msgs {
		if qm.Error != "" {
			return fmt.Sprintf("Not delivered (%d)", len(msgs)), LocalTimes(qm.Error)
		}
		reason = cmp.Or(reason, LocalTimes(qm.Reason))
	}
	return fmt.Sprintf("Waiting for the machine to wake (%d)", len(msgs)), reason
}

// RetryWaiting has the hub try again to wake the machine of threadID and to
// deliver what waits for it.
func (s *AppState) RetryWaiting(threadID, itemID string) {
	before := s.QueuedMessages[threadID]
	queue := slices.Clone(before)
	for i := range queue {
		queue[i].Error = ""
	}
	s.QueuedMessages[threadID] = queue
	s.Touch(DomainMessages, DomainData)
	epoch := s.HubEpoch()
	s.RunAfterAccessPick(threadID, 20*time.Second, func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodMessageQueueNow, protocol.MessageQueueItemParams{ThreadID: threadID, ItemID: itemID}, nil)
	}, func(err error) {
		if err == nil || epoch != s.HubEpoch() {
			return
		}
		now := slices.Clone(s.QueuedMessages[threadID])
		for i := range now {
			if at := slices.IndexFunc(before, func(qm protocol.QueuedMessage) bool { return qm.ID == now[i].ID }); at >= 0 && now[i].Error == "" {
				now[i].Error = before[at].Error
			}
		}
		s.QueuedMessages[threadID] = now
		s.Touch(DomainMessages, DomainData)
		s.PushToast(ToastError, "Could not retry", err.Error())
	})
}

// SendQueuedNow sends a queued message without waiting for the turn to end. It
// goes back in the queue if the hub still has it there after failing.
func (s *AppState) SendQueuedNow(threadID string, qm protocol.QueuedMessage) {
	s.noteSend(threadID)
	s.QueuedMessages[threadID] = slices.DeleteFunc(s.QueuedMessages[threadID], func(x protocol.QueuedMessage) bool {
		return x.ID == qm.ID
	})
	// Append steered message optimistically to timeline.
	now, shown := time.Now(), unsavedMessageID("steer", qm.ID)
	s.ActiveMessages[threadID] = append(s.ActiveMessages[threadID], protocol.Message{
		ID:          shown,
		ThreadID:    threadID,
		Role:        protocol.RoleUser,
		Status:      "complete",
		Text:        qm.Text,
		Attachments: slices.Clone(qm.Attachments),
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	s.Touch(DomainMessages)
	epoch := s.HubEpoch()
	var queue protocol.MessageQueueListResult
	s.RunAfterAccessPick(threadID, s.MessageTimeout(threadID, 20*time.Second), func(ctx context.Context, hub Backend) error {
		err := hub.Call(ctx, protocol.MethodMessageQueueNow, protocol.MessageQueueItemParams{
			ThreadID: threadID,
			ItemID:   qm.ID,
		}, nil)
		// QueueSendNow may have removed the item before dispatch failed.
		if err != nil {
			_ = hub.Call(ctx, protocol.MethodMessageQueueList, protocol.IDParams{ID: threadID}, &queue)
		}
		return err
	}, func(err error) {
		if err == nil || epoch != s.HubEpoch() {
			return
		}
		s.ActiveMessages[threadID] = slices.DeleteFunc(s.ActiveMessages[threadID], func(m protocol.Message) bool { return m.ID == shown })
		same := func(item protocol.QueuedMessage) bool { return item.ID == qm.ID }
		if i := slices.IndexFunc(queue.Items, same); i >= 0 && !slices.ContainsFunc(s.QueuedMessages[threadID], same) {
			s.QueuedMessages[threadID] = append(s.QueuedMessages[threadID], queue.Items[i])
		}
		s.Touch(DomainMessages, DomainData)
		s.PushToast(ToastError, "Could not send queued message", err.Error())
	})
}

// CancelQueued takes a message out of threadID's queue. It goes back where it
// was if the hub didn't take it out.
func (s *AppState) CancelQueued(threadID, itemID string) {
	queue := s.QueuedMessages[threadID]
	at := slices.IndexFunc(queue, func(x protocol.QueuedMessage) bool { return x.ID == itemID })
	if at < 0 {
		return
	}
	item := queue[at]
	s.QueuedMessages[threadID] = slices.Delete(slices.Clone(queue), at, at+1)
	s.Touch(DomainMessages)
	epoch, backend := s.HubEpoch(), s.PinHub()
	var left protocol.MessageQueueListResult
	var listErr error
	s.RunBackend(20*time.Second, func(ctx context.Context) error {
		err := backend.Call(ctx, protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{
			ThreadID: threadID,
			ItemID:   itemID,
		}, nil)
		if err != nil {
			listErr = backend.Call(ctx, protocol.MethodMessageQueueList, protocol.IDParams{ID: threadID}, &left)
		}
		return err
	}, func(err error) {
		if err == nil || epoch != s.HubEpoch() {
			return
		}
		// The message still waits, unless the hub says it was sent already.
		same := func(x protocol.QueuedMessage) bool { return x.ID == itemID }
		now := s.QueuedMessages[threadID]
		if (listErr != nil || slices.ContainsFunc(left.Items, same)) && !slices.ContainsFunc(now, same) {
			s.QueuedMessages[threadID] = slices.Insert(slices.Clone(now), min(at, len(now)), item)
		}
		s.Touch(DomainMessages, DomainData)
		s.PushToast(ToastError, "Could not cancel the queued message", err.Error())
	})
}

// ImagesUnsupported returns why providerID on hostID cannot take images, or ""
// when it can or is not known yet.
func (s *AppState) ImagesUnsupported(providerID, hostID string) string {
	provs := s.ProvidersForHost(hostID)
	if len(provs) == 0 && s.IsRemoteHost(hostID) {
		provs = s.ProvidersForHost("")
	}
	for _, pr := range provs {
		if pr.ID == providerID && providerID != "" && !pr.Capabilities.Images {
			return cmp.Or(pr.Name, pr.ID) + " doesn't support image attachments"
		}
	}
	return ""
}

// attachmentSendTime is what copying atts to a thread's host may add to a
// send: a second for each 64 kB, as the client allows an upload.
func attachmentSendTime(atts []protocol.Attachment) time.Duration {
	var size int64
	for _, a := range atts {
		size += a.Size
	}
	return time.Duration(size/(64<<10)) * time.Second
}

func (s *AppState) messageAccepted() {
	if s.OnMessageAccepted != nil {
		s.OnMessageAccepted()
	}
}

const unsavedPrefix = "unsaved-"

// unsavedMessageID makes the ID of a message that shows before the hub has
// saved it. All such IDs come from here, for IsSavedMessageID.
func unsavedMessageID(kind, id string) string { return unsavedPrefix + kind + "-" + id }

// IsSavedMessageID reports whether id is one that the hub knows.
func IsSavedMessageID(id string) bool {
	return id != "" && !strings.HasPrefix(id, unsavedPrefix)
}

// PostMessage shows a message at once, as sent or as queued, and sends it.
// params.Delivery, "steer" or "queue", says how it reaches a running turn.
// It names no access, but waits for a change of it that is under way.
// With giveBack it stays with the thread's unsent messages until the hub has it,
// and waits there while the hub is away. It says no if it couldn't be kept there:
// then the user still needs it where they wrote it.
func (s *AppState) PostMessage(params protocol.MessageSendParams, atts []protocol.Attachment, isRunning, giveBack bool) bool {
	again := params.CommandID != ""
	if !again {
		params.CommandID = uuid.NewString()
	}
	if giveBack {
		msg := UnsentMessage{CommandID: params.CommandID, Text: params.Text, Attachments: atts}
		msg.setParams(params)
		if i := s.unsentAt(params.ThreadID, msg.CommandID); i >= 0 {
			msg.MayHaveArrived = s.UnsentMessages[params.ThreadID][i].MayHaveArrived
		}
		if _, waits, err := s.RecordSend(params.ThreadID, msg, false); err != nil {
			s.PushToast(ToastError, "Message not sent", err.Error()+". It is still in the message box.")
			return false
		} else if waits {
			return true
		}
	}
	s.sendMessage(params, atts, isRunning, giveBack, again)
	return true
}

// SendUnsentAgain sends one of the thread's unsent messages once more, with
// the settings in params. It keeps its command ID, so that the hub doesn't
// store it twice. It says no if the message isn't there anymore.
func (s *AppState) SendUnsentAgain(params protocol.MessageSendParams, commandID string, isRunning bool) bool {
	i := s.unsentAt(params.ThreadID, commandID)
	if i < 0 || s.UnsentMessages[params.ThreadID][i].Sending {
		return false
	}
	msg := s.UnsentMessages[params.ThreadID][i]
	msg.setParams(params)
	if _, waits, err := s.RecordSend(params.ThreadID, msg, true); err != nil {
		s.PushToast(ToastError, "Message not sent", err.Error())
	} else if !waits {
		s.sendMessage(msg.params(params.ThreadID), msg.Attachments, isRunning, true, true)
	}
	return true
}

// sendMessage makes the call for a message, which RecordSend has kept if giveBack
// is set. again says that the hub may know it.
func (s *AppState) sendMessage(params protocol.MessageSendParams, atts []protocol.Attachment, isRunning, giveBack, again bool) {
	threadID, text, delivery := params.ThreadID, params.Text, params.Delivery
	s.noteSend(threadID)
	now := time.Now()
	prevStatus := protocol.ThreadStatusIdle
	if th, ok := s.KnownThread(threadID); ok && th != nil {
		prevStatus = th.Status
	}

	steer := isRunning && params.Delivery == "steer" && s.AccessNotice(threadID) == ""
	// After a wait for the hub the status here may be old. An idle thread starts
	// with a queued message too.
	i := s.unsentAt(threadID, params.CommandID)
	if waited := i >= 0 && s.UnsentMessages[threadID][i].Waiting; !waited || params.Delivery != "queue" {
		params.Delivery = "auto"
	}
	var optimisticID, queuedID string
	if isRunning && !steer {
		params.Delivery = "queue"
		qm := protocol.QueuedMessage{
			ID:          unsavedMessageID("queued", strconv.FormatInt(now.UnixNano(), 10)),
			ThreadID:    threadID,
			Text:        text,
			Attachments: atts,
			Mode:        "queue",
			Position:    len(s.QueuedMessages[threadID]),
			CreatedAt:   now,
		}
		queuedID = qm.ID
		if s.QueuedMessages == nil {
			s.QueuedMessages = make(map[string][]protocol.QueuedMessage)
		}
		s.QueuedMessages[threadID] = append(s.QueuedMessages[threadID], qm)
		s.TrackSendingMessage(qm.ID)
		s.Touch(DomainData)
	} else {
		msg := protocol.Message{
			ID:            unsavedMessageID("user", strconv.FormatInt(now.UnixNano(), 10)),
			ThreadID:      threadID,
			Role:          protocol.RoleUser,
			Status:        "complete",
			Text:          text,
			Attachments:   atts,
			ActiveVersion: 1,
			VersionCount:  1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if s.ActiveMessages == nil {
			s.ActiveMessages = make(map[string][]protocol.Message)
		}
		s.ActiveMessages[threadID] = append(s.ActiveMessages[threadID], msg)
		s.Touch(DomainMessages)
		optimisticID = msg.ID
		s.TrackSendingMessage(msg.ID)
		if !steer {
			delete(s.ThreadErrors, threadID)
			s.Touch(DomainData)
			s.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
		}
	}

	// The hub goes by the access the thread has: what is shown here may be old.
	params.PermissionMode = ""

	epoch, hubID := s.HubEpoch(), s.ActiveHub.Key()
	// The hub answers once the thread's host has the attachments.
	timeout := s.MessageTimeout(threadID, 20*time.Second) + attachmentSendTime(atts)
	var res protocol.MessageSendResult
	s.RunAfterAccessPick(threadID, timeout, func(ctx context.Context, hub Backend) (err error) {
		res, err = hub.SendMessage(ctx, params)
		return err
	}, func(err error) {
		s.SendingMessageAnswered(threadID, cmp.Or(optimisticID, queuedID), res)
		s.Touch(DomainData) // for StartingTurn
		if err == nil {
			s.messageAccepted()
		}
		var detail string // "" if the user needn't do anything
		if err != nil {
			detail = err.Error()
		}
		if giveBack {
			// Once this answer shows.
			defer func() {
				if err == nil {
					s.SentUnsent(threadID, params.CommandID)
				} else {
					s.SendWaitingOf(threadID)
				}
			}()
			if err != nil {
				msg := UnsentMessage{CommandID: params.CommandID, Text: text, Attachments: atts, HubID: hubID, Sending: true}
				if i := s.unsentAt(threadID, params.CommandID); i >= 0 {
					msg = s.UnsentMessages[threadID][i]
				}
				params.Delivery = delivery
				msg.setParams(params)
				detail = s.KeepUnsent(threadID, msg, err)
			}
		}
		if s.HubEpoch() != epoch {
			if detail != "" && giveBack {
				s.PushToast(ToastError, "Failed to send message", "It waits in its thread on the hub you left.")
			}
			return
		}
		if err == nil {
			if again && res.Message == nil && res.Queued == nil {
				// The hub had it, and it has been taken out of the queue since.
				shown := cmp.Or(optimisticID, queuedID)
				s.ActiveMessages[threadID] = slices.DeleteFunc(s.ActiveMessages[threadID], func(m protocol.Message) bool { return m.ID == shown })
				s.QueuedMessages[threadID] = slices.DeleteFunc(s.QueuedMessages[threadID], func(m protocol.QueuedMessage) bool { return m.ID == shown })
				s.Touch(DomainMessages, DomainData)
			}
			// The hub had it already, and its turn is over, or it waits for the
			// machine to wake: no event will say so.
			waits := res.Queued != nil && res.Queued.Mode == protocol.QueuedMessageModeWaiting
			if (again || waits) && !steer && (res.Run == nil || res.Run.CompletedAt != nil) {
				if cur, ok := s.KnownThread(threadID); ok && cur.Status == protocol.ThreadStatusWorking && cur.ActiveRunID == "" {
					s.SetThreadStatus(threadID, prevStatus)
				}
			}
			return
		}
		if !steer {
			if cur, ok := s.KnownThread(threadID); ok && cur.Status == protocol.ThreadStatusWorking && cur.ActiveRunID == "" {
				s.SetThreadStatus(threadID, prevStatus)
			}
			if s.ThreadErrors == nil {
				s.ThreadErrors = make(map[string]string)
			}
			if detail != "" {
				s.ThreadErrors[threadID] = err.Error()
			}
			s.Touch(DomainData)
		}
		if optimisticID != "" {
			s.ActiveMessages[threadID] = slices.DeleteFunc(s.ActiveMessages[threadID], func(m protocol.Message) bool { return m.ID == optimisticID })
			s.Touch(DomainMessages)
		}
		if queuedID != "" {
			s.QueuedMessages[threadID] = slices.DeleteFunc(s.QueuedMessages[threadID], func(m protocol.QueuedMessage) bool { return m.ID == queuedID })
			s.Touch(DomainData)
		}
		if detail != "" {
			s.PushToast(ToastError, "Failed to send message"+s.inThread(threadID), detail)
		}
	})
}

// RunBackend runs work off the UI thread, then apply on it.
func (s *AppState) RunBackend(timeout time.Duration, work func(ctx context.Context) error, apply func(err error)) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if s.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := work(ctx)
		if apply != nil {
			apply(err)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := work(ctx)
		if apply != nil {
			s.Dispatch(func() {
				apply(err)
			})
		}
	}()
}
