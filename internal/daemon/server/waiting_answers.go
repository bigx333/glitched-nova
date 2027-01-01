package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The user's answer to a card of a thread whose machine sleeps waits on the hub
// like a message. Until the machine has it, the hub shows the card as answered.
// One with credentials, or to a secret question, waits in the hub's memory only: if that restarts first,
// the card opens again.

var (
	errAnsweredBefore  = errors.New("This request was already closed. Your answer was not used.")
	errCredentialsGone = errors.New("The hub no longer has the credentials. Discard this and enter them again.")
)

// userAnswer is the user's answer to a card, and when the hub got it.
type userAnswer struct {
	protocol.RequestResolveParams
	given time.Time
}

// sendAnswer sends an answer to a card on hostID, which has to be awake.
func (s *Server) sendAnswer(ctx context.Context, hostID, commandID string, answer userAnswer) (res protocol.RequestResolveResult, err error) {
	p := answer.RequestResolveParams
	var there protocol.RuntimeRequest
	look := func() error {
		there = protocol.RuntimeRequest{}
		// An older novad there looks at the ID only.
		if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodRequestGet, protocol.IDParams{ID: p.ID}, &there); err != nil {
			return err
		}
		if there.ThreadID != p.ThreadID {
			return refuse(protocol.ErrCodeNotFound, "That request is of another thread. Nothing was answered.")
		}
		return nil
	}
	if err := look(); err != nil {
		return res, err
	}
	var captain store.RemoteCaptain
	if there.EndsPlan() && protocol.Allows(p.Resolution.Decision) {
		defer s.accessLocks.Lock(p.ThreadID)() // Changes of a thread's access go one at a time.
		if err := look(); err != nil {         // The lock can take a while.
			return res, err
		}
		if captain, err = s.store.RemoteCaptain(ctx, p.ThreadID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return res, err
		}
		newer, err := s.store.AccessChoiceSince(ctx, p.ThreadID, answer.given)
		if err != nil {
			return res, err
		}
		if newer != nil {
			if there.Status == protocol.RequestStatusPending {
				switch {
				case !newer.Done:
					return res, refuse(protocol.ErrCodePrecondition, "You changed the thread's access after this answer, but it isn't known whether the change arrived. So the plan wasn't carried out. Change the access again before you retry.")
				case newer.Mode == protocol.PermissionPlan:
					return res, refuse(protocol.ErrCodePrecondition, "You chose plan mode after this answer, so the plan wasn't carried out.")
				case newer.Mode == protocol.PermissionFullAccess && there.FullAccessProblem != "":
					return res, refuse(protocol.ErrCodePrecondition, "You chose full access after this answer, but this plan can't be carried out with it. %s", there.FullAccessProblem)
				}
			}
			p.Resolution.Access = "" // The thread has the newer one.
		}
	}
	if p.Resolution.Access != "" {
		if err := s.takesPlanAccess(ctx, hostID); err != nil {
			return res, err
		}
	}
	raw, err := s.hosts.ProxyCommand(ctx, hostID, protocol.MethodRequestResolve, commandID, p)
	if err == nil {
		err = json.Unmarshal(raw, &res)
	} else if captain.HostID != "" && p.Resolution.Access != "" && !errors.Is(err, client.ErrNotSent) && !errors.As(err, new(*protocol.RPCError)) {
		s.goCleanup(func() { s.askAccessGiven(hostID, commandID, p, captain.PermissionMode) })
	}
	// An older novad there doesn't say that it was closed.
	res.AlreadyAnswered = res.AlreadyAnswered || there.Status != protocol.RequestStatusPending && !res.Answered
	if err == nil && captain.HostID != "" && p.Resolution.Access != "" && res.AccessGiven == p.Resolution.Access {
		// The hub has to know what a Captain there may do now.
		err = s.store.ReplaceRemoteCaptainMode(context.WithoutCancel(ctx), p.ThreadID, captain.PermissionMode, res.AccessGiven)
	}
	return res, err
}

// askAccessGiven asks a machine what became of an answer whose reply was lost, and
// records the access if the Captain got it. had is the hub's record from before the
// answer. It gives up after a day or when the hub stops: then the record stays lower.
func (s *Server) askAccessGiven(hostID, commandID string, p protocol.RequestResolveParams, had protocol.PermissionMode) {
	ctx, cancel := context.WithTimeout(hosts.WithoutWaking(s.bgCtx, hostID), 24*time.Hour)
	defer cancel()
	for pause := time.Second; ; pause = min(2*pause, time.Minute) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		if _, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID}); errors.Is(err, hosts.ErrHostNotFound) {
			return
		}
		known, err := s.accessGiven(ctx, hostID, commandID, p, had)
		var refused *protocol.RPCError // Such as that the thread is gone. It won't pass.
		if known || errors.As(err, &refused) && !refused.Retryable && refused.Code != protocol.ErrCodeUnavailable && refused.Code != protocol.ErrCodeTimeout {
			if err != nil {
				slog.Error("the access given with a plan", "thread", p.ThreadID, "err", err)
			}
			s.reachedForTest("access asked")
			return
		}
	}
}

// accessGiven is one try of askAccessGiven. It reports whether there is nothing left
// to ask.
func (s *Server) accessGiven(ctx context.Context, hostID, commandID string, p protocol.RequestResolveParams, had protocol.PermissionMode) (known bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, waitingAnswerTimeout)
	defer cancel()
	defer s.accessLocks.Lock(p.ThreadID)()
	var card protocol.RuntimeRequest
	if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodRequestGet, protocol.IDParams{ID: p.ID}, &card); err != nil {
		return false, err
	} else if card.Status == protocol.RequestStatusPending {
		return true, nil // The answer never arrived, and isn't to be given from here.
	}
	// The card is closed, so the same answer again changes nothing. It tells whether it
	// was this one that counted.
	var res protocol.RequestResolveResult
	raw, err := s.hosts.ProxyCommand(ctx, hostID, protocol.MethodRequestResolve, commandID, p)
	if err != nil {
		return false, err
	} else if err := json.Unmarshal(raw, &res); err != nil {
		return true, err
	}
	if !res.Answered || res.Resolution == nil || !res.Resolution.AccessGiven || res.Resolution.Access != p.Resolution.Access {
		return true, nil
	}
	// A choice of the user since then counts more: the hub's record is another by then,
	// or the Captain's thread has another.
	var now protocol.Thread
	if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodThreadGet, protocol.IDParams{ID: p.ThreadID}, &now); err != nil {
		return false, err
	}
	if now.PermissionMode != p.Resolution.Access {
		return true, nil
	}
	return true, s.store.ReplaceRemoteCaptainMode(context.WithoutCancel(ctx), p.ThreadID, had, p.Resolution.Access)
}

// takesPlanAccess refuses a machine that would carry out a plan with another
// access than was picked, because it is too old to know of that. It asks the
// machine itself: what the hub noted can be from another version.
func (s *Server) takesPlanAccess(ctx context.Context, hostID string) error {
	cli, err := s.hosts.PeerClient(ctx, hostID)
	if err != nil {
		return err
	}
	health, err := cli.DaemonHealth(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(health.Capabilities, protocol.CapabilityPlanAccess) {
		return refuse(protocol.ErrCodeUnsupported, "%s runs an older version of Nova that doesn't take an access with a plan. Update Nova there, or change the thread's access before you carry out the plan. Nothing was answered.", s.machineName(ctx, hostID))
	}
	return nil
}

// sendWaiting sends what has waited for m's machine, which has to be awake.
func (s *Server) sendWaiting(ctx context.Context, m *store.WaitingMessage) error {
	if m.Answer == nil {
		_, err := s.sendToHost(ctx, m.HostID, m.Params, nil)
		return err
	}
	p := userAnswer{m.Answer.RequestResolveParams, m.Shown.CreatedAt}
	if m.Answer.InMemory {
		var ok bool
		if p.RequestResolveParams, ok = s.answerInMemory(m.Params.CommandID); !ok {
			return errCredentialsGone
		}
	}
	res, err := s.sendAnswer(ctx, m.HostID, m.Params.CommandID, p)
	if err == nil && res.AlreadyAnswered {
		return errAnsweredBefore
	}
	return err
}

// answerKey tells the card that p answers from all others, as RuntimeRequest.Key does.
func answerKey(p protocol.RequestResolveParams) string {
	return protocol.RuntimeRequest{ID: p.ID, ThreadID: p.ThreadID}.Key()
}

func (s *Server) answerInMemory(commandID string) (protocol.RequestResolveParams, bool) {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	p, ok := s.waiting.answers[commandID]
	return p, ok
}

// keepAnswer keeps an answer, unless the card has one that waits already.
func (s *Server) keepAnswer(ctx context.Context, hostID, commandID string, answer userAnswer) (res protocol.RequestResolveResult, err error) {
	p := answer.RequestResolveParams
	ctx = context.WithoutCancel(ctx)
	unlock, err := s.engine.LockThread(ctx, p.ThreadID) // as in keepMessage
	if err != nil {
		return res, err
	}
	defer unlock()
	waiting, err := s.store.WaitingAnswers(ctx)
	if err != nil {
		return res, err
	}
	card := protocol.RuntimeRequest{ID: p.ID, ThreadID: p.ThreadID, Status: protocol.RequestStatusPending}
	if copied, _, err := s.store.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: p.ThreadID, Limit: 1}); err == nil {
		for _, r := range copied.Requests {
			if r.ID == p.ID {
				card = r
			}
		}
	}
	for _, w := range waiting {
		if answerKey(w.Answer.RequestResolveParams) == answerKey(p) {
			return protocol.RequestResolveResult{RuntimeRequest: answeredCard(card, w.Answer.Resolution), AlreadyAnswered: w.Params.CommandID != commandID}, nil
		}
	}
	stored := store.WaitingAnswer{RequestResolveParams: p}
	if card.AsksSecret() {
		stored.InMemory = true
		stored.Resolution = card.Shown(p.Resolution)
	} else if len(p.Resolution.EnvValues) > 0 || card.Kind == protocol.RequestKindEnvRequest || card.Kind == "" {
		// Any part of what the client sent can hold a credential. The kind isn't
		// known if the hub has no copy of the card.
		stored.InMemory = true
		stored.Resolution = orchestrator.CredentialsAnswer(protocol.RuntimeRequest{}, protocol.RuntimeRequestResolution{Decision: p.Resolution.Decision})
	}
	if err := s.addAnswer(ctx, store.WaitingMessage{
		HostID: hostID, Params: protocol.MessageSendParams{ThreadID: p.ThreadID, CommandID: commandID}, Answer: &stored,
		Shown: protocol.QueuedMessage{
			ID: commandID, ThreadID: p.ThreadID, Text: answerShown(card, stored), Mode: protocol.QueuedMessageModeWaiting, CreatedAt: answer.given.UTC(),
		},
	}, p); err != nil {
		return res, err
	}
	_ = s.retryWaiting(ctx, hostID, p.ThreadID) // It is kept, whatever becomes of this.
	return protocol.RequestResolveResult{RuntimeRequest: answeredCard(card, stored.Resolution), Answered: true}, nil
}

// addAnswer stores m for the answer p. A command ID is of one answer: the row
// that has it already may be of another card.
func (s *Server) addAnswer(ctx context.Context, m store.WaitingMessage, p protocol.RequestResolveParams) error {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	if err := s.store.AddWaitingMessage(ctx, m); err != nil {
		return err
	}
	row, err := s.store.WaitingMessage(ctx, m.Params.CommandID)
	if err != nil {
		return err
	}
	if row == nil || row.Answer == nil || answerKey(row.Answer.RequestResolveParams) != answerKey(p) {
		return refuse(protocol.ErrCodeConflict, "The command ID of this answer was used for something else. Nothing was answered.")
	}
	if m.Answer.InMemory {
		s.waiting.answers[m.Params.CommandID] = p
	}
	return nil
}

// forgetAnswer drops an answer from memory. Another to the same card may wait.
func (s *Server) forgetAnswer(commandID string) {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	delete(s.waiting.answers, commandID)
}

// dropLostAnswers takes out the answers that only the last process of the hub
// had, so that their cards open again.
func (s *Server) dropLostAnswers(ctx context.Context) error {
	waiting, err := s.store.WaitingAnswers(ctx)
	for _, w := range waiting {
		if _, ok := s.answerInMemory(w.Params.CommandID); w.Answer.InMemory && !ok {
			err = errors.Join(err, s.store.DeleteWaitingMessage(ctx, w.Params.CommandID))
			s.waitingChanged(ctx, w.HostID, w.Params.ThreadID)
		}
	}
	return err
}

// answeredCard is an open card with an answer that waits. It has no ResolvedAt
// yet, and the apps open it again at once if the user cancels the answer.
func answeredCard(card protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) protocol.RuntimeRequest {
	card.Status, card.Resolution = protocol.RequestStatusResolved, &res
	if res.Decision == "later" || res.Decision == "dismiss" {
		card.Status = protocol.RequestStatusDismissed
	}
	return card
}

// withAnswers shows the cards whose answer waits here as answered. It leaves
// out those that don't have the status, if one is given.
func (s *Server) withAnswers(ctx context.Context, cards []protocol.RuntimeRequest, status protocol.RuntimeRequestStatus) []protocol.RuntimeRequest {
	waiting, err := s.store.WaitingAnswers(ctx)
	if err != nil {
		slog.Error("answers waiting for a machine", "err", err)
	}
	cards = slices.Clone(cards)
	for i, card := range cards {
		for _, w := range waiting {
			if card.Status == protocol.RequestStatusPending && card.Key() == answerKey(w.Answer.RequestResolveParams) {
				cards[i] = answeredCard(card, w.Answer.Resolution)
			}
		}
	}
	return slices.DeleteFunc(cards, func(r protocol.RuntimeRequest) bool { return status != "" && r.Status != status })
}

// askCards asks hostID for its cards, and shows those whose answer waits here as
// answered. The machine doesn't know of that, so the status is checked here.
func (s *Server) askCards(ctx context.Context, hostID string, p protocol.RequestListParams, res *protocol.RequestListResult) error {
	status := p.Status
	if status != protocol.RequestStatusPending { // Those are fewer, and answers only close cards.
		p.Status = ""
	}
	err := s.proxyTypedRPC(ctx, hostID, protocol.MethodRequestList, p, res)
	res.Requests = s.withAnswers(ctx, res.Requests, status)
	return err
}

// remoteCards returns the cards of a thread on hostID. Like remoteQueue, it
// leaves a machine that sleeps asleep and doesn't wait for one that wakes.
func (s *Server) remoteCards(ctx context.Context, hostID string, p protocol.RequestListParams) (res protocol.RequestListResult, err error) {
	h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err != nil {
		return res, err
	}
	err = errMachineAsleep
	if !hosts.NeedsWake(h) && (h.Status == protocol.HostStatusOnline || !s.hasWaiting(ctx, p.ThreadID)) {
		err = s.askCards(ctx, hostID, p, &res)
	}
	if errors.Is(err, errMachineAsleep) || shouldFallbackToRemoteHistoryCache(err) {
		copied, ok, cerr := s.store.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: p.ThreadID, Limit: 1})
		if cerr != nil || !ok {
			return res, err
		}
		res.Requests, err = s.withAnswers(ctx, copied.Requests, p.Status), nil
	}
	return res, err
}

// noteAnswers corrects the hub's copies of threads: one whose cards all have
// answers that wait here doesn't wait for the user.
func (s *Server) noteAnswers(ctx context.Context, threads []protocol.Thread) {
	waiting, _ := s.store.WaitingAnswers(ctx) // withAnswers logs an error
	for i := range threads {
		th := &threads[i]
		if !slices.ContainsFunc(waiting, func(w store.WaitingMessage) bool { return w.Params.ThreadID == th.ID }) {
			continue
		}
		copied, _, err := s.store.GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 1})
		if err != nil || len(s.withAnswers(ctx, copied.Requests, protocol.RequestStatusPending)) > 0 {
			continue
		}
		th.NeedsAttention, th.AttentionReason = false, ""
		if th.Status == protocol.ThreadStatusWaiting {
			th.Status = protocol.ThreadStatusIdle
		}
	}
}

// answerShown is an answer in the list of what waits. Of one that is only in
// memory, it says no more than what the card asked.
func answerShown(card protocol.RuntimeRequest, answer store.WaitingAnswer) string {
	text, res := "Your answer", answer.Resolution
	if card.Title != "" {
		text = fmt.Sprintf("Your answer to %q", card.Title)
	}
	if answer.InMemory && !card.AsksSecret() {
		return text
	}
	var words []string
	switch res.Decision {
	case "allow", "deny", "later", "dismiss":
		words = append(words, strings.ToUpper(res.Decision[:1])+res.Decision[1:])
	case "always":
		words = append(words, "Always allow")
	}
	for _, q := range card.Questions {
		for _, v := range res.Answers[q.ID] {
			if i := slices.IndexFunc(q.Options, func(o protocol.ClarifyOption) bool { return o.ID == v }); i >= 0 {
				v = q.Options[i].Label
			}
			words = append(words, v)
		}
	}
	return strings.TrimSuffix(text+": "+strings.Join(words, ", "), ": ")
}
