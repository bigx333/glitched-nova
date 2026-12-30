package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The user's answer to a card of a thread whose machine sleeps waits on the hub
// like a message. Until the machine has it, the hub shows the card as answered.
// Credentials wait in the hub's memory only: if it restarts first, the card
// opens again.

var (
	errAnsweredBefore  = errors.New("This request was already closed. Your answer was not used.")
	errCredentialsGone = errors.New("The hub no longer has the credentials. Discard this and enter them again.")
)

// sendAnswer sends an answer to a card on hostID, which has to be awake.
func (s *Server) sendAnswer(ctx context.Context, hostID, commandID string, p protocol.RequestResolveParams) (res protocol.RequestResolveResult, err error) {
	// An older novad there looks at the ID only.
	var there protocol.RuntimeRequest
	if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodRequestGet, protocol.IDParams{ID: p.ID}, &there); err != nil {
		return res, err
	}
	if there.ThreadID != p.ThreadID {
		return res, refuse(protocol.ErrCodeNotFound, "That request is of another thread. Nothing was answered.")
	}
	raw, err := s.hosts.ProxyCommand(ctx, hostID, protocol.MethodRequestResolve, commandID, p)
	if err == nil {
		err = json.Unmarshal(raw, &res)
	}
	// An older novad there doesn't say that it was closed.
	res.AlreadyAnswered = res.AlreadyAnswered || there.Status != protocol.RequestStatusPending && !res.Answered
	return res, err
}

// sendWaiting sends what has waited for m's machine, which has to be awake.
func (s *Server) sendWaiting(ctx context.Context, m *store.WaitingMessage) error {
	if m.Answer == nil {
		_, err := s.sendToHost(ctx, m.HostID, m.Params)
		return err
	}
	p := *m.Answer
	if len(p.Resolution.SavedKeys) > 0 {
		if p.Resolution.EnvValues = s.credentialsOf(m.Params.CommandID); p.Resolution.EnvValues == nil {
			return errCredentialsGone
		}
		p.Resolution.SavedKeys = nil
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

func (s *Server) credentialsOf(commandID string) map[string]string {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	return s.waiting.credentials[commandID]
}

// keepAnswer keeps an answer, unless the card has one that waits already.
func (s *Server) keepAnswer(ctx context.Context, hostID, commandID string, p protocol.RequestResolveParams) (res protocol.RequestResolveResult, err error) {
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
		if answerKey(*w.Answer) == answerKey(p) {
			return protocol.RequestResolveResult{RuntimeRequest: answeredCard(card, *w.Answer), AlreadyAnswered: w.Params.CommandID != commandID}, nil
		}
	}
	if values := p.Resolution.EnvValues; len(values) > 0 {
		p.Resolution.SavedKeys = slices.Sorted(maps.Keys(values))
		p.Resolution = secrets.RedactAnswer(p.Resolution, values)
		s.waiting.mu.Lock()
		s.waiting.credentials[commandID] = values
		s.waiting.mu.Unlock()
	}
	err = s.store.AddWaitingMessage(ctx, store.WaitingMessage{
		HostID: hostID, Params: protocol.MessageSendParams{ThreadID: p.ThreadID, CommandID: commandID}, Answer: &p,
		Shown: protocol.QueuedMessage{
			ID: commandID, ThreadID: p.ThreadID, Text: answerShown(card, p.Resolution), Mode: protocol.QueuedMessageModeWaiting, CreatedAt: time.Now().UTC(),
		},
	})
	if err != nil {
		s.forgetCredentials(commandID)
		return res, err
	}
	_ = s.retryWaiting(ctx, hostID, p.ThreadID) // It is kept, whatever becomes of this.
	return protocol.RequestResolveResult{RuntimeRequest: answeredCard(card, p), Answered: true}, nil
}

// forgetCredentials drops those of one answer. Another to the same card may wait.
func (s *Server) forgetCredentials(commandID string) {
	s.waiting.mu.Lock()
	defer s.waiting.mu.Unlock()
	delete(s.waiting.credentials, commandID)
}

// dropLostCredentials takes out the answers whose credentials the last process
// of the hub had, so that their cards open again.
func (s *Server) dropLostCredentials(ctx context.Context) error {
	waiting, err := s.store.WaitingAnswers(ctx)
	for _, w := range waiting {
		if len(w.Answer.Resolution.SavedKeys) > 0 && s.credentialsOf(w.Params.CommandID) == nil {
			err = errors.Join(err, s.store.DeleteWaitingMessage(ctx, w.Params.CommandID))
			s.waitingChanged(ctx, w.HostID, w.Params.ThreadID)
		}
	}
	return err
}

// answeredCard is an open card with an answer that waits. It has no ResolvedAt
// yet, and the apps open it again at once if the user cancels the answer.
func answeredCard(card protocol.RuntimeRequest, p protocol.RequestResolveParams) protocol.RuntimeRequest {
	card.Status, card.Resolution = protocol.RequestStatusResolved, &p.Resolution
	if p.Resolution.Decision == "later" || p.Resolution.Decision == "dismiss" {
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
			if card.Status == protocol.RequestStatusPending && card.Key() == answerKey(*w.Answer) {
				cards[i] = answeredCard(card, *w.Answer)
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
	if !hosts.NeedsWake(h) && (h.Status == protocol.HostStatusOnline || !s.hasWaiting(ctx, p.ThreadID)) {
		err = s.askCards(ctx, hostID, p, &res)
	} else {
		err = errMachineAsleep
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

// answerShown is an answer in the list of what waits. It names credentials, and
// res no longer has their values.
func answerShown(card protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) string {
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
	words = append(words, res.SavedKeys...)
	if res.Note != "" {
		words = append(words, res.Note)
	}
	text := "Your answer"
	if card.Title != "" {
		text = fmt.Sprintf("Your answer to %q", card.Title)
	}
	return strings.TrimSuffix(text+": "+strings.Join(words, ", "), ": ")
}
