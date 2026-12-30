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
	mu     sync.Mutex // also held while the messages' errors change
	hosts  map[string]*hostDelivery
	pauses []time.Duration
}

type hostDelivery struct {
	sending string         // the message on its way
	news    chan struct{}  // holds a value if the machine is worth another try
	trying  bool           // to wake the machine and send a message
	opened  *client.Client // the connection that came up meanwhile
	broken  bool           // a thread's messages fail though the machine is there
}

// host returns the delivery to a machine. The caller holds mu.
func (w *waitingDelivery) host(id string) *hostDelivery {
	if w.hosts[id] == nil {
		w.hosts[id] = &hostDelivery{}
	}
	return w.hosts[id]
}

// setTrying begins a try, which is for all news so far, or ends it. It returns
// the connection that came up during the one that ends.
func (w *waitingDelivery) setTrying(hostID string, trying bool) *client.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := w.host(hostID)
	opened := h.opened
	if trying {
		h.news = make(chan struct{}, 1)
	}
	h.trying, h.opened, h.sending = trying, nil, ""
	return opened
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
		_ = s.markWaiting(ctx, hostID, "", "", true)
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
	_ = s.markWaiting(ctx, hostID, "", "", true) // It is kept, whatever becomes of this.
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
// another, in the background.
func (s *Server) deliverWaiting(hostID string) {
	s.goCleanup(func() {
		defer s.subagentPeerLocks.Lock("deliver:" + hostID)()
		s.deliverWaitingTo(s.bgCtx, hostID)
	})
}

func (s *Server) deliverWaitingTo(ctx context.Context, hostID string) {
	for failed := 0; ; {
		if m, err := s.store.NextWaitingMessage(ctx, hostID); m == nil {
			if err != nil && ctx.Err() == nil {
				slog.Error("messages waiting for a machine", "host", hostID, "err", err)
			}
			return
		}
		s.waiting.setTrying(hostID, true)
		m, cli, err := s.tryWaiting(ctx, hostID)
		opened := s.waiting.setTrying(hostID, false)
		if ctx.Err() != nil {
			return // The hub stops. It goes on after the restart.
		}
		if opened != nil && (err == nil || opened != cli) { // It works, or wasn't tried.
			_ = s.markWaiting(ctx, hostID, "", "", true)
		}
		if err == nil {
			if m == nil {
				return
			}
			failed = 0
			continue
		}
		reason, temporary := s.whyNotDelivered(ctx, err, m != nil)
		slog.Warn("messages waiting for a machine", "host", hostID, "failed", failed+1, "temporary", temporary, "err", withoutURLSecrets(err.Error()))
		if temporary && s.pauseDelivery(ctx, hostID, failed) {
			failed++
			continue
		}
		threadID := "" // None of them can get there.
		if m != nil {
			threadID = m.Params.ThreadID
		}
		if s.markWaiting(ctx, hostID, threadID, reason, false) != nil {
			return
		}
		failed = 0
	}
}

// tryWaiting wakes a machine and sends it the next message. It returns that,
// or nil if it came to none, and the connection to the machine.
func (s *Server) tryWaiting(ctx context.Context, hostID string) (*store.WaitingMessage, *client.Client, error) {
	cli, err := s.wakeForWaiting(ctx, hostID)
	if err != nil {
		return nil, nil, err
	}
	m := s.takeWaiting(ctx, hostID) // Another one, if the user cancelled the first meanwhile.
	if m == nil {
		return nil, cli, nil
	}
	sendCtx, cancel := context.WithTimeout(ctx, waitingDeliverTimeout)
	defer cancel()
	if _, err := s.sendToHost(sendCtx, hostID, m.Params); err != nil {
		return m, cli, err
	}
	if err := s.store.DeleteWaitingMessage(ctx, m.Params.CommandID); err != nil {
		slog.Error("messages waiting for a machine", "host", hostID, "err", err)
		return nil, cli, nil
	}
	s.waitingChanged(ctx, hostID, m.Params.ThreadID)
	return m, cli, nil
}

// pauseDelivery waits before the next try, and reports false if there have been
// enough. News ends the pause, but adds no try.
func (s *Server) pauseDelivery(ctx context.Context, hostID string, failed int) bool {
	s.waiting.mu.Lock()
	news := s.waiting.host(hostID).news
	s.waiting.mu.Unlock()
	if failed >= len(s.waiting.pauses) {
		return false
	}
	timer := time.NewTimer(s.waiting.pauses[failed])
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
	var refused *protocol.RPCError
	if sent {
		if s.unreachable(ctx, err) || errors.As(err, &refused) && refused.Retryable {
			return "The machine did not answer.", true
		}
		return "The machine did not accept this message.", false
	}
	if reason, temporary = whyNotReached(err); temporary {
		reason += " The message is sent when the machine is online again."
	}
	return reason, temporary
}

// whyNotReached says in the user's words why a machine could not be woken or
// reached, and whether that may pass.
func whyNotReached(err error) (reason string, temporary bool) {
	var provider *sandbox.APIError
	var refused *protocol.RPCError
	isRPC := errors.As(err, &refused)
	switch {
	case errors.Is(err, sandbox.ErrOtherLogin):
		return "The sandbox belongs to another login. Sign in with that one in Settings > Machines & sandboxes.", false
	case errors.Is(err, sandbox.ErrMissingCredentials), errors.Is(err, sandbox.ErrUnauthorized), errors.Is(err, sandbox.ErrBoatOAuthRevoked), errors.Is(err, sandbox.ErrBoatOAuthNotConfigured):
		return "The hub is not signed in to the sandbox provider. Sign in in Settings > Machines & sandboxes.", false
	case errors.As(err, &provider) && provider.StatusCode == http.StatusPaymentRequired:
		return "The sandbox provider's account is out of credits.", false
	case errors.Is(err, hosts.ErrHostDisabled):
		return "This machine is turned off in Settings > Machines & sandboxes.", false
	case errors.Is(err, hosts.ErrHostNotFound), errors.Is(err, sandbox.ErrSandboxNotFound), isRPC && refused.Code == protocol.ErrCodeNotFound:
		return "The machine no longer exists.", false
	case errors.Is(err, hosts.ErrHostIdentityMismatch), errors.Is(err, hosts.ErrTLSDowngrade), isRPC && !refused.Retryable:
		return "The hub refused to connect to this machine.", false
	}
	return "The machine could not be reached.", true
}

// whyHostFailed is what the apps show for a sandbox instead of err, which it logs.
func whyHostFailed(hostID string, err error) string {
	slog.Warn("sandbox not reached", "host", hostID, "err", withoutURLSecrets(err.Error()))
	reason, _ := whyNotReached(err)
	return reason
}

var urlInText = regexp.MustCompile(`\b(?:https?|wss?)://[^\s"'<>]+`)

// withoutURLSecrets takes logins and queries, which can hold tokens, out of the
// URLs in text.
func withoutURLSecrets(text string) string {
	return urlInText.ReplaceAllStringFunc(text, func(raw string) string {
		if u, err := url.Parse(raw); err == nil {
			return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
		}
		return "[URL]"
	})
}

func (s *Server) wakeForWaiting(ctx context.Context, hostID string) (*client.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, waitingDeliverTimeout)
	defer cancel()
	if err := s.prepareMessageHost(ctx, hostID); err != nil {
		return nil, err
	}
	if _, err := s.hosts.Connect(ctx, hostID); err != nil {
		return nil, err
	}
	return s.hosts.PeerClient(ctx, hostID)
}

// takeWaiting returns the next message for a machine. It can't be cancelled
// until the try ends.
func (s *Server) takeWaiting(ctx context.Context, hostID string) *store.WaitingMessage {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	m, err := s.store.NextWaitingMessage(ctx, hostID)
	if err != nil {
		slog.Error("messages waiting for a machine", "host", hostID, "err", err)
	}
	if m != nil {
		s.waiting.host(hostID).sending = m.Params.CommandID
	}
	return m
}

// markWaiting notes why the messages for a machine, or those of one thread
// there, could not be delivered. They stay until the machine is online again,
// or the user retries, discards them, or sends another to that machine. "" is
// that: it tries again. Unless force, news since the last try began comes first.
func (s *Server) markWaiting(ctx context.Context, hostID, threadID, reason string, force bool) error {
	s.waiting.mu.Lock()
	h := s.waiting.host(hostID)
	if !force && len(h.news) > 0 {
		s.waiting.mu.Unlock()
		return nil
	}
	h.broken = threadID != ""
	threads, err := s.store.SetWaitingMessagesError(ctx, hostID, threadID, reason)
	again := reason == "" && len(threads) > 0
	if again && len(h.news) < cap(h.news) {
		h.news <- struct{}{}
	}
	s.waiting.mu.Unlock()
	if err != nil {
		slog.Error("messages waiting for a machine", "host", hostID, "err", err)
	}
	for _, id := range threads {
		s.waitingChanged(ctx, hostID, id)
	}
	if again {
		s.deliverWaiting(hostID)
	}
	return err
}

// machineOnline has the messages for a machine go out when a connection to it
// comes up. If a delivery is trying, a first one may be its own: it decides.
// If sending is what failed, a new connection doesn't help: the user decides.
func (s *Server) machineOnline(hostID string, cli *client.Client, first bool) {
	s.waiting.mu.Lock()
	h := s.waiting.host(hostID)
	own := first && h.trying
	if own && !h.broken {
		h.opened = cli
	}
	again := !own && !h.broken
	s.waiting.mu.Unlock()
	if again {
		_ = s.markWaiting(s.bgCtx, hostID, "", "", true)
	}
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
	sending := s.waiting.host(m.HostID).sending == p.ItemID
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
	if err := s.markWaiting(ctx, m.HostID, "", "", true); err != nil {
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
