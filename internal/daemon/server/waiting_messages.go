package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A message for a sandbox that sleeps waits on the hub, which wakes the
// machine and delivers it. The app needs no connection meanwhile, and a restart
// of the hub loses nothing: a message goes only once the machine has it, and
// its command ID keeps the machine from taking it twice.

const (
	// waitingAnswerTimeout is how long the app waits for a machine that looked
	// awake before the hub keeps the message. The app gives up after 20 seconds.
	waitingAnswerTimeout  = 10 * time.Second
	waitingDeliverTimeout = 10 * time.Minute // for the wake or one message
)

// waitingPauses are the pauses before the hub tries again to reach a machine.
// Its messages show as not delivered after the last.
var waitingPauses = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute}

// errMachineAsleep is what prepareAwakeHost says instead of waking a machine.
var errMachineAsleep = errors.New("the machine is asleep")

type waitingDelivery struct {
	mu      sync.Mutex
	sending map[string]string        // the message on its way to each machine
	news    map[string]chan struct{} // holds a value if a machine is worth another try now
	pauses  []time.Duration          // instead of waitingPauses, in tests
}

func (w *waitingDelivery) newsOf(hostID string) chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.news == nil {
		w.news = map[string]chan struct{}{}
	}
	if w.news[hostID] == nil {
		w.news[hostID] = make(chan struct{}, 1)
	}
	return w.news[hostID]
}

// inSendOrder has run wait for the sends to the same thread that came before
// it, so that the user's messages arrive in the order sent.
func (s *Server) inSendOrder(req protocol.Request, run func()) func() {
	p, _ := decodeParams[protocol.MessageSendParams](req.Params)
	done := make(chan struct{})
	before, _ := s.lastSends.Swap(p.ThreadID, done)
	return func() {
		defer s.lastSends.CompareAndDelete(p.ThreadID, done)
		defer close(done)
		if before != nil {
			<-before.(chan struct{})
		}
		run()
	}
}

// sendOrKeep sends the user's message to a thread on hostID, or keeps it if that
// is a sandbox that sleeps or can't be reached.
func (s *Server) sendOrKeep(ctx context.Context, hostID, commandID string, p protocol.MessageSendParams) (any, error) {
	p.CommandID = commandID
	if h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID}); err != nil || h.Kind != protocol.HostKindSandbox {
		if err != nil {
			return nil, err
		}
		return s.sendToHost(ctx, hostID, p)
	}
	if strings.TrimSpace(p.Text) == "" && len(p.AttachmentIDs) == 0 {
		return nil, fmt.Errorf("%w: message text or attachment is required", store.ErrInvalidInput)
	}
	waiting, err := s.store.WaitingMessages(ctx, p.ThreadID)
	if err != nil {
		return nil, err
	}
	if len(waiting) > 0 {
		return s.keepMessage(ctx, hostID, p)
	}
	sendCtx := ctx
	if commandID != "" {
		var cancel context.CancelFunc
		sendCtx, cancel = context.WithTimeout(ctx, waitingAnswerTimeout)
		defer cancel()
	}
	err = s.prepareAwakeHost(sendCtx, hostID)
	if err == nil {
		_, err = s.hosts.Connect(sendCtx, hostID) // Any failure here is before the send.
	}
	if err != nil {
		var refused *protocol.RPCError
		if errors.As(err, &refused) || ctx.Err() != nil {
			return nil, err
		}
		return s.keepMessage(ctx, hostID, p)
	}
	res, err := s.sendToHost(sendCtx, hostID, p)
	if commandID != "" && s.unreachable(ctx, err) {
		// It may have arrived all the same, which the command ID takes care of.
		return s.keepMessage(ctx, hostID, p)
	}
	if err == nil {
		// The machine is there, so what failed before may work now.
		if err := s.markWaiting(ctx, hostID, "", ""); err != nil {
			slog.Error("messages waiting for a machine", "host", hostID, "err", err)
		}
	}
	return res, err
}

// unreachable reports whether err says that a machine gave no answer. What the
// hub or the machine itself refuses is an answer.
func (s *Server) unreachable(ctx context.Context, err error) bool {
	var refused *protocol.RPCError
	return ctx.Err() == nil && !errors.As(err, &refused) && client.IsTransportOrUnavailableError(err)
}

// sendToHost sends a message to a thread on hostID, which has to be awake.
func (s *Server) sendToHost(ctx context.Context, hostID string, p protocol.MessageSendParams) (_ any, err error) {
	s.sendCrewRules(ctx, p.ThreadID, hostID)
	if p.AttachmentIDs, err = s.forwardAttachments(ctx, hostID, p.ThreadID, protocol.MethodMessageSend, p.AttachmentIDs); err != nil {
		return nil, err
	}
	return s.proxyRemoteSend(ctx, hostID, protocol.MethodMessageSend, p.CommandID, p)
}

func (s *Server) keepMessage(ctx context.Context, hostID string, p protocol.MessageSendParams) (*protocol.MessageSendResult, error) {
	ctx = context.WithoutCancel(ctx)
	p.CommandID = cmp.Or(p.CommandID, uuid.NewString())
	qm := protocol.QueuedMessage{
		ID: p.CommandID, ThreadID: p.ThreadID, Text: p.Text, Mode: protocol.QueuedMessageModeWaiting, CreatedAt: time.Now().UTC(),
	}
	for _, id := range p.AttachmentIDs {
		if att, err := s.store.GetAttachment(ctx, id); err == nil {
			qm.Attachments = append(qm.Attachments, att)
		}
	}
	if err := s.store.AddWaitingMessage(ctx, store.WaitingMessage{HostID: hostID, Params: p, Shown: qm}); err != nil {
		return nil, err
	}
	s.waitingChanged(ctx, hostID, p.ThreadID)
	s.deliverWaiting(hostID)
	return &protocol.MessageSendResult{Queued: &qm}, nil
}

// waitingChanged has the apps read a thread's queue again, and its status,
// which they showed as working when they sent the message.
func (s *Server) waitingChanged(ctx context.Context, hostID, threadID string) {
	scope := protocol.HintScopes{HostID: hostID, ThreadID: threadID}
	s.engine.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintUpdate, threadID, scope)
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, threadID, scope)
}

// deliverWaiting wakes hostID and delivers what waits for it, one after
// another, in the background. If that is under way, it ends a pause in it.
func (s *Server) deliverWaiting(hostID string) {
	select {
	case s.waiting.newsOf(hostID) <- struct{}{}:
	default:
	}
	s.goCleanup(func() {
		defer s.subagentPeerLocks.Lock("deliver:" + hostID)()
		s.deliverWaitingTo(s.bgCtx, hostID)
	})
}

func (s *Server) deliverWaitingTo(ctx context.Context, hostID string) {
	defer s.waitingSent(hostID)
	news := s.waiting.newsOf(hostID)
	for failed := 0; ; {
		select {
		case <-news: // This try is for it.
		default:
		}
		if m, err := s.store.NextWaitingMessage(ctx, hostID); m == nil {
			if err != nil && ctx.Err() == nil {
				slog.Error("messages waiting for a machine", "host", hostID, "err", err)
			}
			return
		}
		err := s.wakeForWaiting(ctx, hostID)
		var m *store.WaitingMessage
		if err == nil {
			// Another one, if the user cancelled the first meanwhile.
			if m = s.takeWaiting(ctx, hostID); m == nil {
				return
			}
			sendCtx, cancel := context.WithTimeout(ctx, waitingDeliverTimeout)
			_, err = s.sendToHost(sendCtx, hostID, m.Params)
			cancel()
		}
		if ctx.Err() != nil {
			return // The hub stops. It goes on after the restart.
		}
		if err != nil {
			reason, temporary := s.whyNotDelivered(ctx, err, m != nil)
			slog.Warn("messages waiting for a machine", "host", hostID, "failed", failed+1, "temporary", temporary, "err", withoutURLSecrets(err.Error()))
			if s.pauseDelivery(ctx, news, failed, temporary) {
				failed++
				continue
			}
			threadID := "" // None of them can get there.
			if m != nil && !temporary {
				threadID = m.Params.ThreadID
			}
			err = s.markWaiting(ctx, hostID, threadID, reason)
		} else if err = s.store.DeleteWaitingMessage(ctx, m.Params.CommandID); err == nil {
			s.waitingChanged(ctx, hostID, m.Params.ThreadID)
		}
		if err != nil {
			slog.Error("messages waiting for a machine", "host", hostID, "err", err)
			return
		}
		failed = 0
		s.waitingSent(hostID)
	}
}

// pauseDelivery waits before the next try and reports whether there is to be
// one. News of the machine or from the user ends the pause.
func (s *Server) pauseDelivery(ctx context.Context, news <-chan struct{}, failed int, temporary bool) bool {
	pauses := waitingPauses
	if s.waiting.pauses != nil {
		pauses = s.waiting.pauses
	}
	if !temporary || failed >= len(pauses) {
		select {
		case <-news:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(pauses[failed])
	defer timer.Stop()
	select {
	case <-news:
	case <-timer.C:
	case <-ctx.Done():
	}
	return true
}

// whyNotDelivered says in the user's words why a message could not be
// delivered, and whether that may pass. sent is false if the machine could not
// be woken or reached at all.
func (s *Server) whyNotDelivered(ctx context.Context, err error, sent bool) (reason string, temporary bool) {
	const unreachable = "The machine could not be reached. The message is sent when the machine is online again."
	var refused *protocol.RPCError
	isRPC := errors.As(err, &refused)
	if sent {
		if s.unreachable(ctx, err) || isRPC && refused.Retryable {
			return unreachable, true
		}
		return "The machine did not accept this message.", false
	}
	var provider *sandbox.APIError
	switch {
	case errors.Is(err, sandbox.ErrOtherLogin):
		return "The sandbox belongs to another login. Sign in with that one in Settings > Machines & sandboxes.", false
	case errors.Is(err, sandbox.ErrMissingCredentials), errors.Is(err, sandbox.ErrUnauthorized), errors.Is(err, sandbox.ErrBoatOAuthRevoked), errors.Is(err, sandbox.ErrBoatOAuthNotConfigured):
		return "The hub is not signed in to the sandbox provider. Sign in in Settings > Machines & sandboxes.", false
	case errors.As(err, &provider) && provider.StatusCode == http.StatusPaymentRequired:
		return "The sandbox provider's account is out of credits.", false
	case errors.Is(err, hosts.ErrHostDisabled):
		return "This machine is turned off in Settings > Machines & sandboxes.", false
	case errors.Is(err, hosts.ErrHostNotFound), errors.Is(err, sandbox.ErrSandboxNotFound):
		return "The machine no longer exists.", false
	case isRPC && !refused.Retryable:
		return refused.Message, false // The hub's own words.
	}
	return unreachable, true
}

var urlInText = regexp.MustCompile(`\b(?:https?|wss?)://[^\s"'<>]+`)

// withoutURLSecrets takes logins and queries, which can hold tokens, out of the
// URLs in text.
func withoutURLSecrets(text string) string {
	return urlInText.ReplaceAllStringFunc(text, func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			return "[URL]"
		}
		return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
	})
}

func (s *Server) wakeForWaiting(ctx context.Context, hostID string) error {
	ctx, cancel := context.WithTimeout(ctx, waitingDeliverTimeout)
	defer cancel()
	if err := s.prepareMessageHost(ctx, hostID); err != nil {
		return err
	}
	_, err := s.hosts.Connect(ctx, hostID)
	return err
}

// takeWaiting returns the next message for a machine. It can't be cancelled
// until waitingSent.
func (s *Server) takeWaiting(ctx context.Context, hostID string) *store.WaitingMessage {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	m, err := s.store.NextWaitingMessage(ctx, hostID)
	if err != nil {
		slog.Error("messages waiting for a machine", "host", hostID, "err", err)
	}
	if m != nil {
		if s.waiting.sending == nil {
			s.waiting.sending = map[string]string{}
		}
		s.waiting.sending[hostID] = m.Params.CommandID
	}
	return m
}

func (s *Server) waitingSent(hostID string) {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	delete(s.waiting.sending, hostID)
}

// markWaiting notes why the messages for a machine, or those of one thread
// there, could not be delivered. They stay until the machine is online again,
// or the user retries, discards them, or sends another to that machine. "" is
// that: it tries again.
func (s *Server) markWaiting(ctx context.Context, hostID, threadID, reason string) error {
	threads, err := s.store.SetWaitingMessagesError(ctx, hostID, threadID, reason)
	for _, id := range threads {
		s.waitingChanged(ctx, hostID, id)
	}
	if reason == "" && len(threads) > 0 {
		s.deliverWaiting(hostID)
	}
	return err
}

// handleWaitingMessageRPC cancels or retries a message that waits here. It
// reports false for any other call.
func (s *Server) handleWaitingMessageRPC(ctx context.Context, req protocol.Request) (any, bool, error) {
	if req.Method != protocol.MethodMessageQueueCancel && req.Method != protocol.MethodMessageQueueNow {
		return nil, false, nil
	}
	p, err := decodeParams[protocol.MessageQueueItemParams](req.Params)
	if err != nil {
		return nil, false, nil // The handler reports it.
	}
	s.waiting.mu.Lock()
	list, err := s.store.WaitingMessages(ctx, p.ThreadID)
	i := slices.IndexFunc(list, func(m store.WaitingMessage) bool { return m.Shown.ID == p.ItemID })
	if i < 0 {
		s.waiting.mu.Unlock()
		return nil, err != nil, err
	}
	m := list[i]
	sending := s.waiting.sending[m.HostID] == p.ItemID
	if req.Method == protocol.MethodMessageQueueCancel && !sending {
		err = s.store.DeleteWaitingMessage(ctx, p.ItemID)
	}
	s.waiting.mu.Unlock()
	if req.Method == protocol.MethodMessageQueueCancel {
		if sending {
			return nil, true, refuse(protocol.ErrCodeConflict, "This message is being delivered now.")
		}
		s.waitingChanged(ctx, m.HostID, p.ThreadID)
		return protocol.OKResult{OK: true}, true, err
	}
	if err := s.errIfMachineDeleted(m.HostID); err != nil {
		return nil, true, err
	}
	if err := s.markWaiting(ctx, m.HostID, "", ""); err != nil {
		return nil, true, err
	}
	m.Shown.Error = ""
	return protocol.MessageSendResult{Queued: &m.Shown}, true, nil
}

// remoteQueue returns the queue of a thread on hostID. A machine that sleeps
// stays asleep, and one that messages wait for may not answer: the hub's copy
// of the queue has to do.
func (s *Server) remoteQueue(ctx context.Context, hostID string, p protocol.IDParams) (protocol.MessageQueueListResult, error) {
	var res protocol.MessageQueueListResult
	h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil {
		return res, err
	}
	if !hosts.NeedsWake(h) && !s.hasWaiting(ctx, p.ID) {
		err = s.proxyTypedRPC(ctx, hostID, protocol.MethodMessageQueueList, p, &res)
		if !shouldFallbackToRemoteHistoryCache(err) {
			return res, err
		}
	}
	cached, _, err := s.store.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: p.ID, Limit: 1})
	return protocol.MessageQueueListResult{Items: cached.Queue}, err
}

func (s *Server) hasWaiting(ctx context.Context, threadID string) bool {
	list, err := s.store.WaitingMessages(ctx, threadID)
	return err != nil || len(list) > 0
}

// sinceForWaiting is the SinceSeq to read a chat with. An answer that nothing
// changed would leave out the messages that wait here.
func (s *Server) sinceForWaiting(ctx context.Context, p protocol.MessageListParams) int64 {
	if s.hasWaiting(ctx, p.ThreadID) {
		return 0
	}
	return p.SinceSeq
}

// withWaiting adds the messages that wait here to a queue that came from the
// thread's machine, or from the hub's copy of it.
func (s *Server) withWaiting(ctx context.Context, threadID string, queue []protocol.QueuedMessage) []protocol.QueuedMessage {
	list, err := s.store.WaitingMessages(ctx, threadID)
	if err != nil {
		slog.Error("messages waiting for a machine", "thread", threadID, "err", err)
	}
	queue = slices.Clip(queue)
	for _, m := range list {
		m.Shown.Position = len(queue)
		queue = append(queue, m.Shown)
	}
	return queue
}
