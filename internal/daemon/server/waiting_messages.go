package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
var errMachineAsleep = hosts.ErrAsleep

type waitingDelivery struct {
	mu      sync.Mutex               // also held while messages fail or wait again
	sending map[string]string        // the message on its way to each machine
	news    map[string]chan struct{} // holds a value if a machine is worth another try now
	wakes   map[string]int           // tries in a row that did not reach each machine
	held    map[string]heldStart     // the machines whose provider allows no start for now
	pauses  []time.Duration

	answers map[string]protocol.RequestResolveParams // those with InMemory set, by command ID
}

// heldStart is a start that the provider refused until a time that it named.
type heldStart struct {
	until time.Time // by the wall clock, which goes on while the hub sleeps
	why   string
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
// is a sandbox that sleeps or can't be reached. With an answer, that is sent
// instead, and p only has the thread.
func (s *Server) sendOrKeep(ctx context.Context, hostID, commandID string, p protocol.MessageSendParams, answer *protocol.RequestResolveParams) (any, error) {
	p.CommandID = commandID
	send := func(ctx context.Context) (any, error) { return s.sendToHost(ctx, hostID, p, nil) }
	keep := func() (any, error) { return s.keepMessage(ctx, hostID, p) }
	if answer != nil {
		send = func(ctx context.Context) (any, error) { return s.sendAnswer(ctx, hostID, commandID, *answer) }
		keep = func() (any, error) { return s.keepAnswer(ctx, hostID, commandID, *answer) }
	}
	if h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID}); err != nil || h.Kind != protocol.HostKindSandbox {
		if err != nil {
			return nil, err
		}
		return send(ctx)
	}
	if answer == nil && strings.TrimSpace(p.Text) == "" && len(p.AttachmentIDs) == 0 {
		return nil, fmt.Errorf("%w: message text or attachment is required", store.ErrInvalidInput)
	}
	waiting, err := s.store.WaitingMessages(ctx, p.ThreadID)
	if err != nil {
		return nil, err
	}
	// An answer needs no place behind messages, but another one may be first.
	if slices.ContainsFunc(waiting, func(m store.WaitingMessage) bool {
		return answer == nil || m.Answer != nil && m.Answer.ID == answer.ID
	}) {
		return keep()
	}
	sendCtx := ctx
	if commandID != "" {
		var cancel context.CancelFunc
		sendCtx, cancel = context.WithTimeout(ctx, waitingAnswerTimeout)
		defer cancel()
	}
	sendCtx, err = s.prepareAwakeHost(sendCtx, hostID)
	if err == nil {
		_, err = s.hosts.Connect(sendCtx, hostID) // Any failure here is before the send.
	}
	if err != nil {
		var refused *protocol.RPCError
		if errors.As(err, &refused) || ctx.Err() != nil {
			return nil, err
		}
		return keep()
	}
	res, err := send(sendCtx)
	if commandID != "" && s.unreachable(ctx, err) {
		// It may have arrived all the same, which the command ID takes care of.
		return keep()
	}
	if err == nil {
		// The machine is there, so what failed before may work now.
		_ = s.retryWaiting(ctx, hostID, "")
	}
	return res, err
}

// unreachable reports whether err says that a machine gave no answer. What the
// hub or the machine itself refuses is an answer.
func (s *Server) unreachable(ctx context.Context, err error) bool {
	var refused *protocol.RPCError
	return ctx.Err() == nil && !errors.As(err, &refused) && (client.IsTransportOrUnavailableError(err) || errors.Is(err, errMachineAsleep))
}

// sendToHost sends a message to a thread on hostID, which has to be awake. may, if
// any, can still refuse it when all is ready to go out.
func (s *Server) sendToHost(ctx context.Context, hostID string, p protocol.MessageSendParams, may func(context.Context) error) (_ any, err error) {
	s.sendCrewRules(ctx, p.ThreadID, hostID)
	if p.AttachmentIDs, err = s.forwardAttachments(ctx, hostID, p.ThreadID, protocol.MethodMessageSend, p.AttachmentIDs); err != nil {
		return nil, err
	}
	return s.proxyRemoteSend(ctx, hostID, protocol.MethodMessageSend, p.CommandID, p, may)
}

func (s *Server) attachmentsOf(ctx context.Context, ids []string) (out []protocol.Attachment) {
	for _, id := range ids {
		if att, err := s.store.GetAttachment(ctx, id); err == nil {
			out = append(out, att)
		}
	}
	return out
}

func (s *Server) keepMessage(ctx context.Context, hostID string, p protocol.MessageSendParams) (*protocol.MessageSendResult, error) {
	ctx = context.WithoutCancel(ctx)
	p.CommandID = cmp.Or(p.CommandID, uuid.NewString())
	qm := protocol.QueuedMessage{
		ID: p.CommandID, ThreadID: p.ThreadID, Text: p.Text, Mode: protocol.QueuedMessageModeWaiting, CreatedAt: time.Now().UTC(),
	}
	qm.Attachments = s.attachmentsOf(ctx, p.AttachmentIDs)
	unlock, err := s.engine.LockThread(ctx, p.ThreadID) // A move may be about to archive it.
	if err != nil {
		return nil, err
	}
	err = s.store.AddWaitingMessage(ctx, store.WaitingMessage{HostID: hostID, Params: p, Shown: qm})
	unlock()
	if err != nil {
		return nil, err
	}
	_ = s.retryWaiting(ctx, hostID, p.ThreadID) // It is kept, whatever becomes of this.
	return &protocol.MessageSendResult{Queued: &qm}, nil
}

// waitingChanged has the apps read a thread's queue and cards again, and its status,
// which they showed as working when they sent the message.
func (s *Server) waitingChanged(ctx context.Context, hostID, threadID string) {
	scope := protocol.HintScopes{HostID: hostID, ThreadID: threadID}
	s.engine.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintUpdate, threadID, scope)
	s.engine.EmitHint(ctx, protocol.TableRuntimeRequests, protocol.HintUpdate, threadID, scope)
	s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, threadID, scope)
}

// deliverWaiting wakes hostID and delivers what waits for it, one after
// another, in the background.
func (s *Server) deliverWaiting(hostID string) {
	s.goCleanup(func() {
		defer s.subagentPeerLocks.Lock("deliver:" + hostID)()
		if err := s.deliverWaitingTo(s.bgCtx, hostID); err != nil && s.bgCtx.Err() == nil {
			slog.Error("messages waiting for a machine", "host", hostID, "err", err)
		}
	})
}

// deliverWaitingTo ends when no message is left to try, or with an error of the
// store. The messages wait on then.
func (s *Server) deliverWaitingTo(ctx context.Context, hostID string) error {
	defer s.tellSenders(ctx, hostID)
	defer s.waitingSent(hostID)
	for {
		m, err := s.nextTry(ctx, hostID)
		if m == nil {
			return err
		}
		waker, err := s.store.WakingMessage(ctx, hostID)
		if err != nil {
			return err
		}
		done, limited, err := s.placeForWaiting(ctx, waker)
		if err != nil {
			return err
		} else if limited {
			continue
		}
		sent := false
		awake, cause := s.wakeForWaiting(ctx, hostID, waker != nil)
		if waker == nil && errors.Is(cause, errMachineAsleep) {
			done()
			s.waiting.mu.Lock()
			s.waiting.wakes[hostID] = 0 // That was no try.
			s.waiting.mu.Unlock()
			return nil // The next message that wakes it takes them along, and so does its connection.
		}
		if cause == nil {
			if sent, err = s.takeWaiting(ctx, m); err != nil || !sent {
				done()
				if err != nil {
					return err
				}
				continue // The user cancelled it meanwhile.
			}
			sendCtx, cancel := context.WithTimeout(awake, waitingDeliverTimeout)
			if m.Agent != nil {
				cause = s.sendKeptAgentMessage(sendCtx, m)
			} else {
				cause = s.sendWaiting(sendCtx, m)
			}
			cancel()
		}
		done()
		if ctx.Err() != nil {
			return nil // The hub stops. It goes on after the restart.
		}
		if cause == nil {
			if err := s.store.DeleteWaitingMessage(ctx, m.Params.CommandID); err != nil {
				return err
			}
			s.forgetAnswer(m.Params.CommandID)
			s.waitingChanged(ctx, hostID, m.Params.ThreadID)
			continue
		}
		pause, news, err := s.waitingFailed(ctx, m, sent, cause)
		if err != nil {
			return err
		}
		s.tellSenders(ctx, hostID)
		if s.waitWhileHeld(ctx, hostID, news) {
			continue
		}
		select {
		case <-ctx.Done():
		case <-news:
		case <-time.After(pause):
		}
	}
}

// waitWhileHeld waits until the provider of a machine allows a start again, or the
// machine is online all the same. It reports false if no start was refused.
func (s *Server) waitWhileHeld(ctx context.Context, hostID string, news <-chan struct{}) bool {
	s.waiting.mu.Lock()
	held, was := s.waiting.held[hostID]
	s.waiting.mu.Unlock()
	if !was {
		return false
	}
	s.waitersChanged(ctx, hostID)
	for still := true; still && ctx.Err() == nil && time.Until(held.until) > 0; {
		select {
		case <-ctx.Done():
		case <-news: // Another message is no reason to ask the provider again.
		case <-time.After(min(time.Until(held.until), time.Minute)):
		}
		s.waiting.mu.Lock()
		_, still = s.waiting.held[hostID]
		s.waiting.mu.Unlock()
	}
	s.waiting.mu.Lock()
	delete(s.waiting.held, hostID)
	s.waiting.mu.Unlock()
	s.waitersChanged(ctx, hostID)
	return true
}

// waitersChanged is waitingChanged for all threads that wait for a machine.
func (s *Server) waitersChanged(ctx context.Context, hostID string) {
	threads, err := s.store.ThreadsWaitingFor(ctx, hostID)
	if err != nil && ctx.Err() == nil {
		slog.Error("messages waiting for a machine", "host", hostID, "err", err)
	}
	for _, id := range threads {
		s.waitingChanged(ctx, hostID, id)
	}
}

// nextTry returns the next message for a machine that may still be tried, or
// nil. It gives up on those before it.
func (s *Server) nextTry(ctx context.Context, hostID string) (*store.WaitingMessage, error) {
	w, tries := &s.waiting, len(s.waiting.pauses)+1
	w.mu.Lock()
	defer w.mu.Unlock()
	for {
		m, err := s.store.NextWaitingMessage(ctx, hostID)
		switch {
		case m == nil:
			return nil, err
		case m.Sends >= tries:
			err = s.failSend(ctx, m, notAnswered)
		case w.wakes[hostID] >= tries+len(w.news[hostID]): // One more if it came online during the last.
			w.wakes[hostID] = tries - 1 // From now on, one for each connection.
			err = s.failWaiting(ctx, hostID, "", notReached+whenOnline)
		default:
			w.wakes[hostID]++
			w.news[hostID] = make(chan struct{}, 1)
			return m, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// waitingFailed returns the pause before the next try after one that failed
// with cause, and what ends it early. If that won't pass, it gives up.
func (s *Server) waitingFailed(ctx context.Context, m *store.WaitingMessage, sent bool, cause error) (pause time.Duration, news <-chan struct{}, err error) {
	w := &s.waiting
	reason, temporary := s.whyNotDelivered(ctx, m, cause, sent)
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.sending, m.HostID)
	tries := w.wakes[m.HostID]
	if sent {
		if m, err = s.store.WaitingMessage(ctx, m.Params.CommandID); m == nil {
			return 0, nil, err // The user cancelled it.
		}
		tries = m.Sends
	}
	why := client.WithoutURLSecrets(cause.Error())
	if sent && m.Answer != nil && m.Answer.InMemory {
		why = "not logged, as it may quote a credential"
	}
	slog.Warn("messages waiting for a machine", "host", m.HostID, "sent", sent, "tries", tries, "temporary", temporary, "err", why)
	var refused *sandbox.APIError
	switch {
	case !sent && errors.As(cause, &refused) && !refused.RetryAt.IsZero() && (tries == 0 || len(w.news[m.HostID]) == 0): // Or it came online meanwhile.
		// That was no try, and another one before then is refused too.
		w.wakes[m.HostID] = max(tries-1, 0)
		w.held[m.HostID], news = heldStart{refused.RetryAt.Round(0), reason}, w.news[m.HostID]
	case tries == 0: // The user asked for it meanwhile.
	case !temporary && sent:
		err = s.failSend(ctx, m, reason)
	case !temporary:
		w.wakes[m.HostID] = len(w.pauses) // as in nextTry
		err = s.failWaiting(ctx, m.HostID, "", reason)
	case tries <= len(w.pauses):
		pause, news = w.pauses[tries-1], w.news[m.HostID]
	}
	return pause, news, err
}

const (
	notReached  = "The machine could not be reached."
	whenOnline  = " The message is sent when the machine is online again."
	notAnswered = "The machine did not answer."
)

// whyNotDelivered says in the user's words why a message could not be sent, or
// its machine not be reached, and whether that may pass.
func (s *Server) whyNotDelivered(ctx context.Context, m *store.WaitingMessage, err error, sent bool) (reason string, temporary bool) {
	var refused *protocol.RPCError
	if errors.Is(err, errSenderGone) {
		return errSenderGone.Message, false
	} else if errors.Is(err, errAnsweredBefore) || errors.Is(err, errCredentialsGone) {
		return err.Error(), false
	}
	if sent {
		if m.Answer != nil && errors.As(err, &refused) && (refused.Code == protocol.ErrCodePrecondition || refused.Code == protocol.ErrCodeUnsupported) {
			return refused.Message + " Discard this answer to open the card again.", false
		}
		if s.unreachable(ctx, err) || errors.As(err, &refused) && (refused.Retryable || m.Agent != nil && refused.Code == protocol.ErrCodeInternal) {
			return notAnswered, true
		}
		return "The machine did not accept this message.", false
	}
	reason, temporary = whyNotReached(err)
	var limit *sandbox.APIError
	if errors.As(err, &limit) && !limit.RetryAt.IsZero() {
		at := protocol.UTCMinute(limit.RetryAt)
		if strings.Contains(reason, at) {
			return reason + " Nova tries again then.", true
		}
		return strings.TrimSuffix(reason, ".") + ". Nova tries again at " + at + ".", true
	}
	if temporary {
		reason += whenOnline
	}
	return reason, temporary
}

// whyNotReached says in the user's words why a machine could not be woken or
// reached, and whether that may pass.
func whyNotReached(err error) (reason string, temporary bool) {
	var provider *sandbox.APIError
	var refused *protocol.RPCError
	isRPC := errors.As(err, &refused)
	var taken *portTakenError
	switch {
	case errors.As(err, &taken):
		return fmt.Sprintf("Another program on this sandbox (%s) uses the port that Nova needs. Stop that program.", taken.program), true
	case errors.Is(err, errOtherNovad):
		return errOtherNovad.Message, true
	case errors.Is(err, errNovadSlow):
		return errNovadSlow.Message, true
	case errors.Is(err, errStillHangs):
		return errStillHangs.Message, true
	case errors.Is(err, errNotStarted):
		return "Nova stopped on this sandbox and could not be started again. The hub keeps trying.", true
	case errors.Is(err, sandbox.ErrOtherLogin):
		return "The sandbox belongs to another login. Sign in with that one in Settings > Machines & sandboxes.", false
	case errors.Is(err, sandbox.ErrMissingCredentials), errors.Is(err, sandbox.ErrUnauthorized), errors.Is(err, sandbox.ErrBoatOAuthRevoked), errors.Is(err, sandbox.ErrBoatOAuthNotConfigured):
		return "The hub is not signed in to the sandbox provider. Sign in in Settings > Machines & sandboxes.", false
	case errors.As(err, &provider) && provider.StatusCode == http.StatusPaymentRequired:
		return "The sandbox provider's account is out of credits.", false
	case errors.As(err, &provider) && (provider.StatusCode == http.StatusTooManyRequests || !provider.RetryAt.IsZero() || provider.IsFinal()):
		return provider.Explain()
	case errors.Is(err, hosts.ErrNotProven):
		return "Something else than this machine's Nova answers at its address, so the hub sent it no login. Stop the machine and start it again.", true
	case errors.Is(err, hosts.ErrTokenRefused):
		return "The sandbox refused the hub's login. Put it to sleep and wake it to repair this.", true
	case errors.Is(err, hosts.ErrHostDisabled):
		return "This machine is turned off in Settings > Machines & sandboxes.", false
	case errors.Is(err, hosts.ErrHostNotFound), errors.Is(err, sandbox.ErrSandboxNotFound), isRPC && refused.Code == protocol.ErrCodeNotFound:
		return "The machine no longer exists.", false
	case errors.Is(err, hosts.ErrHostIdentityMismatch), errors.Is(err, hosts.ErrTLSDowngrade), isRPC && !refused.Retryable:
		return "The hub refused to connect to this machine.", false
	}
	return notReached, true
}

// whyHostFailed is what the apps show for a sandbox instead of err.
func whyHostFailed(err error) string {
	reason, _ := whyNotReached(err)
	return reason
}

// wakeForWaiting is one attempt to reach a machine, which starts it only with wake. The send has to use the returned
// context, which wakes the machine no more: the next attempt decides that anew.
func (s *Server) wakeForWaiting(ctx context.Context, hostID string, wake bool) (context.Context, error) {
	tryCtx, cancel := context.WithTimeout(ctx, waitingDeliverTimeout)
	defer cancel()
	ready, err := s.prepareHost(tryCtx, hostID, wake)
	if err != nil {
		return ctx, err
	}
	if _, err = s.hosts.Connect(ready, hostID); err != nil {
		return ctx, err
	}
	s.reachedForTest("connected")
	return hosts.SameWaking(ctx, ready), nil
}

// takeWaiting reports whether m still waits, and counts the send that follows.
// It can't be cancelled until waitingSent or waitingFailed.
func (s *Server) takeWaiting(ctx context.Context, m *store.WaitingMessage) (bool, error) {
	w := &s.waiting
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wakes[m.HostID], w.news[m.HostID] = 0, make(chan struct{}, 1) // The connection itself is no news.
	now, err := s.store.WaitingMessage(ctx, m.Params.CommandID)
	if err != nil || now == nil || now.Shown.Error != "" {
		return false, err
	}
	if _, err := s.store.CountWaitingSend(ctx, m.Params.CommandID); err != nil {
		return false, err
	}
	*m = *now // It may have changed since nextTry. Sent is from before this send.
	w.sending[m.HostID] = m.Params.CommandID
	return true, nil
}

func (s *Server) waitingSent(hostID string) {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	delete(s.waiting.sending, hostID)
}

// failSend is failWaiting for a send. An agent's message and an answer fail alone.
func (s *Server) failSend(ctx context.Context, m *store.WaitingMessage, reason string) error {
	if m.Agent != nil {
		defer s.waitingChanged(ctx, m.HostID, m.Params.ThreadID)
		return s.store.FailAgentMessage(ctx, m.Params.CommandID, reason)
	}
	if m.Answer != nil {
		defer s.waitingChanged(ctx, m.HostID, m.Params.ThreadID)
		return s.store.FailWaitingAnswer(ctx, m.Params.CommandID, reason)
	}
	return s.failWaiting(ctx, m.HostID, m.Params.ThreadID, reason)
}

// failWaiting notes why the messages for a machine could not be delivered. They
// stay until retryWaiting, or the user discards them. With a threadID, sending
// to that thread failed.
func (s *Server) failWaiting(ctx context.Context, hostID, threadID, reason string) error {
	threads, err := s.store.FailWaitingMessages(ctx, hostID, threadID, reason)
	for _, id := range threads {
		s.waitingChanged(ctx, hostID, id)
	}
	return err
}

// retryWaiting has the messages for a machine wait again: it is online, or the
// user asks for threadID. For other threads, a send that failed stays so.
func (s *Server) retryWaiting(ctx context.Context, hostID, threadID string) error {
	s.waiting.mu.Lock()
	_, free := s.waiting.held[hostID]
	if threadID != "" {
		s.waiting.wakes[hostID], free = 0, false
	} else {
		delete(s.waiting.held, hostID)
	}
	threads, err := s.store.RetryWaitingMessages(ctx, hostID, threadID)
	if news := s.waiting.news[hostID]; (len(threads) > 0 || free) && len(news) < cap(news) {
		news <- struct{}{}
	}
	s.waiting.mu.Unlock()
	if err != nil {
		slog.Error("messages waiting for a machine", "host", hostID, "err", err)
	}
	for _, id := range threads {
		s.waitingChanged(ctx, hostID, id)
	}
	if len(threads) > 0 {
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
	told := m.Agent != nil && !m.Agent.Notice
	if req.Method == protocol.MethodMessageQueueCancel && !sending && told {
		err = s.store.FailAgentMessage(ctx, p.ItemID, "The user cancelled it.")
	} else if req.Method == protocol.MethodMessageQueueCancel && !sending {
		if err = s.store.DeleteWaitingMessage(ctx, p.ItemID); err == nil {
			delete(s.waiting.answers, p.ItemID)
		}
	}
	s.waiting.mu.Unlock()
	if req.Method == protocol.MethodMessageQueueCancel {
		if sending {
			return nil, true, refuse(protocol.ErrCodeConflict, "This message is being delivered now.")
		}
		if told {
			s.tellSenders(context.WithoutCancel(ctx), m.HostID)
		}
		s.waitingChanged(ctx, m.HostID, p.ThreadID)
		return protocol.OKResult{OK: true}, true, err
	}
	if err := s.errIfMachineDeleted(m.HostID); err != nil {
		return nil, true, err
	}
	if err := s.retryWaiting(ctx, m.HostID, p.ThreadID); err != nil {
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
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	for _, m := range list {
		if m.Shown.Error == "" {
			m.Shown.Reason = s.waiting.held[m.HostID].why
		}
		m.Shown.Position = len(queue)
		queue = append(queue, m.Shown)
	}
	return queue
}
