package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// What an agent tells a thread on a sandbox that sleeps waits with the user's
// messages. Its sender may be asleep itself by the time it is delivered. So one
// that can't be doesn't stay for the user to look at: the sender is told.

var errSenderGone = protocol.NewRPCError(protocol.ErrCodeNotFound, "The sender was deleted, or the thread left the crew.", false)

// notifyOrKeep sends an agent's message to a thread on hostID, or keeps it if
// that is a sandbox that sleeps or can't be reached.
func (s *Server) notifyOrKeep(ctx context.Context, hostID, commandID string, p protocol.ThreadNotifyParams) (any, error) {
	return s.sendOrKeepForAgent(ctx, store.WaitingMessage{HostID: hostID, Agent: &store.AgentMessage{ThreadNotifyParams: p},
		Params: protocol.MessageSendParams{ThreadID: p.ThreadID, CommandID: commandID}})
}

// messageOrKeep is notifyOrKeep for what an agent sends as the user would.
func (s *Server) messageOrKeep(ctx context.Context, hostID, commandID string, p protocol.MessageSendParams) (_ any, err error) {
	if strings.TrimSpace(p.Text) == "" && len(p.AttachmentIDs) == 0 {
		return nil, fmt.Errorf("%w: message text or attachment is required", store.ErrInvalidInput)
	}
	from := agentThreadFromContext(ctx)
	if strings.TrimSpace(string(p.PermissionMode)) != "" { // By what the hub knows. Its machine is asked when it is awake.
		if p.PermissionMode, err = enforceServerPermissionCeiling(s.remoteCeiling(ctx, p.ThreadID, protocol.PermissionFullAccess), p.PermissionMode); err != nil {
			return nil, err
		}
	}
	link, _ := s.store.CrewLink(ctx, from)
	sender, _ := s.captain(ctx, from)
	p.CommandID, p.MayAskUser = commandID, false
	return s.sendOrKeepForAgent(ctx, store.WaitingMessage{HostID: hostID, Params: p, Agent: &store.AgentMessage{Message: true, ThreadNotifyParams: protocol.ThreadNotifyParams{
		ThreadID: p.ThreadID, FromThreadID: from, FromTitle: cmp.Or(sender.Title, link.Title), Summary: p.Text, Delivery: strings.ToLower(strings.TrimSpace(p.Delivery))}}})
}

func (s *Server) sendOrKeepForAgent(ctx context.Context, m store.WaitingMessage) (any, error) {
	hostID, p := m.HostID, m.Agent.ThreadNotifyParams
	m.Agent.Crew = s.sharedCrew(ctx, p.FromThreadID, p.ThreadID)
	m.Params.CommandID = cmp.Or(m.Params.CommandID, "agt_"+uuid.NewString())
	if h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID}); err != nil {
		return nil, err
	} else if h.Kind != protocol.HostKindSandbox {
		return s.sendAgentMessage(ctx, &m)
	}
	if s.hasWaiting(ctx, p.ThreadID) {
		return s.keepAgentMessage(ctx, m)
	}
	sendCtx, cancel := context.WithTimeout(ctx, waitingAnswerTimeout)
	defer cancel()
	err := s.prepareAwakeHost(sendCtx, hostID)
	if err == nil {
		_, err = s.hosts.Connect(sendCtx, hostID)
	}
	if err != nil {
		var refused *protocol.RPCError
		if errors.As(err, &refused) || ctx.Err() != nil {
			return nil, err
		}
		if reason, temporary := whyNotReached(err); !temporary {
			return nil, refuse(protocol.ErrCodePrecondition, "%s The message was not sent.", reason)
		}
		return s.keepAgentMessage(ctx, m)
	}
	res, err := s.sendAgentMessage(sendCtx, &m)
	if s.unreachable(ctx, err) {
		m.Agent.Sent = true
		return s.keepAgentMessage(ctx, m) // Its ID keeps the machine from taking it twice.
	}
	if err == nil {
		_ = s.retryWaiting(ctx, hostID, "")
	}
	return res, err
}

func (s *Server) sendAgentMessage(ctx context.Context, m *store.WaitingMessage) (any, error) {
	may := func(ctx context.Context) error {
		if !m.Agent.Notice && !s.mayStillSend(ctx, m) {
			return errSenderGone
		}
		return nil
	}
	if m.Agent.Message {
		p := m.Params
		p.Delivery = m.Agent.Delivery
		return s.sendToHostForAgent(ctx, m.HostID, p, m.Agent.Sent, may)
	}
	return s.hosts.ProxyCommand(ctx, m.HostID, protocol.MethodThreadNotify, m.Params.CommandID, hosts.AtSend(func(ctx context.Context) (any, error) {
		return m.Agent.ThreadNotifyParams, may(ctx)
	}))
}

// sendToHostForAgent is sendToHost, but gives the thread no more access than it has.
// One that goes again isn't refused for that, as it may have arrived.
func (s *Server) sendToHostForAgent(ctx context.Context, hostID string, p protocol.MessageSendParams, again bool, may func(context.Context) error) (_ any, err error) {
	if strings.TrimSpace(string(p.PermissionMode)) != "" {
		var cur protocol.Thread
		if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: p.ThreadID}, &cur); err != nil {
			return nil, err
		}
		ceiling := s.remoteCeiling(ctx, p.ThreadID, cur.PermissionMode)
		if again {
			p.PermissionMode = lowerPermissionMode(ceiling, p.PermissionMode)
		} else if p.PermissionMode, err = enforceServerPermissionCeiling(ceiling, p.PermissionMode); err != nil {
			return nil, err
		}
	}
	return s.sendToHost(ctx, hostID, p, may)
}

// keepAgentMessage keeps m, unless the same one from the same sender waits.
func (s *Server) keepAgentMessage(ctx context.Context, m store.WaitingMessage) (any, error) {
	var res protocol.ThreadNotifyResult
	ctx = context.WithoutCancel(ctx)
	m.Shown = protocol.QueuedMessage{ID: m.Params.CommandID, ThreadID: m.Params.ThreadID, Mode: protocol.QueuedMessageModeWaiting, CreatedAt: time.Now().UTC(),
		Text: "From " + cmp.Or(m.Agent.FromTitle, m.Agent.FromThreadID, "an agent") + ": " + m.Agent.Summary, Attachments: s.attachmentsOf(ctx, m.Params.AttachmentIDs)}
	unlock, err := s.engine.LockThread(ctx, m.Params.ThreadID)
	if err != nil {
		return res, err
	}
	s.waiting.mu.Lock()
	waiting, err := s.store.WaitingMessages(ctx, m.Params.ThreadID)
	i := slices.IndexFunc(waiting, func(w store.WaitingMessage) bool {
		id := w.Params.CommandID
		w.Params.CommandID = m.Params.CommandID
		return w.Agent != nil && w.Agent.ThreadNotifyParams == m.Agent.ThreadNotifyParams && reflect.DeepEqual(w.Params, m.Params) &&
			w.Agent.Message == m.Agent.Message && (!m.Agent.Notice || id == m.Params.CommandID)
	})
	if i >= 0 && m.Agent.Sent && !waiting[i].Agent.Sent {
		err = s.store.WaitingMessageSentAs(ctx, waiting[i].Params.CommandID, m.Params.CommandID)
	} else if i >= 0 {
		m = waiting[i]
	} else if err == nil {
		s.waiting.wakes[m.HostID] = 0
		err = s.store.AddWaitingMessage(ctx, m)
	}
	s.waiting.mu.Unlock()
	unlock()
	if err != nil {
		return res, err
	}
	s.waitingChanged(ctx, m.HostID, m.Params.ThreadID)
	s.deliverWaiting(m.HostID)
	res.Item = protocol.TurnItem{ID: m.Shown.ID, ThreadID: m.Shown.ThreadID, Kind: protocol.TurnItemKindNotification, CreatedAt: m.Shown.CreatedAt,
		Title: "Kept until " + s.machineName(ctx, m.HostID) + " is awake. Don't send it again: you are told if it can't be delivered."}
	res.Result.Queued = &m.Shown
	if m.Agent.Message {
		return res.Result, nil
	}
	return res, nil
}

// placeForWaiting holds an agent's message to the limit on crew VMs until done.
func (s *Server) placeForWaiting(ctx context.Context, m *store.WaitingMessage) (done func(), limited bool, err error) {
	if m.Agent == nil {
		return func() {}, false, nil
	}
	var refused *protocol.RPCError
	if done, err = s.wakeCrewVM(ctx, m.HostID); !errors.As(err, &refused) {
		return done, false, err
	}
	s.waiting.mu.Lock()
	s.waiting.wakes[m.HostID]-- // That was no try.
	s.waiting.mu.Unlock()
	return nil, true, s.failSend(ctx, m, refused.Message+whenOnline)
}

// sendKeptAgentMessage sends m, which was kept.
func (s *Server) sendKeptAgentMessage(ctx context.Context, m *store.WaitingMessage) error {
	if m.Agent.Delivery == "interrupt" && m.Agent.Sent {
		m.Agent.Delivery = "auto" // The turn that runs now may be a later one.
	}
	_, err := s.sendAgentMessage(ctx, m)
	return err
}

// mayStillSend reports whether the hub's own records have the sender of m, and
// the thread in the crew and on the machine that it was in. The right to send was
// checked before, and this is asked last, as files and waking take a while.
func (s *Server) mayStillSend(ctx context.Context, m *store.WaitingMessage) bool {
	from, crew := m.Agent.FromThreadID, m.Agent.Crew
	if _, err := s.store.GetThread(ctx, from); from != "" && errors.Is(err, store.ErrNotFound) {
		if hostID, err := s.threadOnRecord(ctx, from); err == nil && hostID == "" {
			return false
		}
	}
	link, err := s.store.CrewLink(ctx, m.Agent.ThreadID)
	return crew == "" || err != nil && !errors.Is(err, store.ErrNotFound) || link.CaptainID == crew && link.HostID == m.HostID && !link.Leaving
}

// sharedCrew returns the Captain that both threads work for, if there is one.
func (s *Server) sharedCrew(ctx context.Context, from, to string) string {
	if t, _ := targetIn(ctx, to); t.Crew != "" {
		return t.Crew
	}
	link, _ := s.store.CrewLink(ctx, to)
	own, _ := s.store.GetThread(ctx, from)
	if other, _ := s.store.CrewLink(ctx, from); slices.Contains([]string{from, own.CaptainID, other.CaptainID}, link.CaptainID) {
		return link.CaptainID
	}
	return ""
}

// tellSenders tells the senders of the messages to hostID that failed. Each is
// kept until then, so that a restart loses none.
func (s *Server) tellSenders(ctx context.Context, hostID string) {
	failed, err := s.store.FailedAgentMessages(ctx, hostID)
	if err != nil {
		slog.Error("messages waiting for a machine", "host", hostID, "err", err)
	}
	for _, m := range failed {
		if s.tellSender(ctx, m, m.Shown.Error) != nil {
			continue // It is told with the next one, or after a restart.
		}
		_ = s.store.DeleteWaitingMessage(ctx, m.Params.CommandID)
		s.waitingChanged(ctx, hostID, m.Params.ThreadID)
	}
}

// tellSender tells the agent that sent m why it isn't delivered. An error means
// that it may be told later.
func (s *Server) tellSender(ctx context.Context, m store.WaitingMessage, reason string) error {
	if m.Agent == nil || m.Agent.Notice || m.Agent.FromThreadID == "" {
		return nil
	}
	title := m.Params.ThreadID
	if th, ok, _ := s.store.GetRemoteThreadReplica(ctx, title); ok {
		title = strings.TrimSpace(th.Title + " (" + title + ")")
	}
	id, p := "notice:"+m.Params.CommandID, protocol.ThreadNotifyParams{ThreadID: m.Agent.FromThreadID, FromTitle: "Nova", State: "failed", Delivery: "auto",
		Summary: "Your message to " + title + " was not delivered. " + strings.TrimSuffix(reason, whenOnline) + " Nova doesn't try again. The message was: " + store.Cut(m.Agent.Summary, maxNotifyBytes/2)}
	var err error
	if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
		_, err = s.keepAgentMessage(ctx, store.WaitingMessage{HostID: hostID, Agent: &store.AgentMessage{ThreadNotifyParams: p, Notice: true},
			Params: protocol.MessageSendParams{ThreadID: p.ThreadID, CommandID: id}})
	} else {
		_, err = s.engine.DeliverAgentNotification(ctx, orchestrator.AgentNotificationParams{CommandID: id, TargetThreadID: p.ThreadID,
			FromTitle: p.FromTitle, State: p.State, Summary: p.Summary, Delivery: p.Delivery})
	}
	if err == nil || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalidInput) {
		return nil // Told, or it is deleted or archived.
	}
	slog.Warn("tell the sender of a message", "thread", p.ThreadID, "err", err)
	return err
}
