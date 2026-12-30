package state

import (
	"errors"
	"time"

	"glitched-nova/internal/protocol"
)

// AnswerRequest shows a request as answered before the hub has said so. The
// function it returns takes that back, for a hub that didn't get the answer:
// the card returns, unless the hub has settled the request meanwhile.
// Secret values stay out of the state.
func (s *AppState) AnswerRequest(threadID, reqID string, status protocol.RuntimeRequestStatus, res protocol.RuntimeRequestResolution) (takeBack func()) {
	now := time.Now()
	mine := &now
	res.EnvValues = nil
	find := func() *protocol.RuntimeRequest {
		reqs := s.ActiveRequests[threadID]
		for i := range reqs {
			if reqs[i].ID == reqID {
				return &reqs[i]
			}
		}
		return nil
	}
	var before protocol.RuntimeRequest
	if req := find(); req != nil {
		before = *req
		req.Status, req.Resolution, req.ResolvedAt = status, &res, mine
	}
	s.NoteRequestsChanged(threadID)

	type attention struct {
		reason string
		status protocol.ThreadStatus
	}
	had := attention{}
	if th, ok := s.FindThread(threadID); ok {
		had = attention{th.AttentionReason, th.Status}
	}
	hasPending := len(s.PendingRequestsFor(threadID)) > 0
	s.UpdateThreadCopies(threadID, func(th *protocol.Thread) {
		th.NeedsAttention = hasPending
		if hasPending {
			return
		}
		th.AttentionReason = ""
		if th.Status == protocol.ThreadStatusWaiting {
			if status == protocol.RequestStatusDismissed && th.ActiveRunID == "" {
				th.Status = protocol.ThreadStatusIdle
			} else {
				th.Status = protocol.ThreadStatusWorking
			}
		}
	})
	s.Touch(DomainData, DomainThreads)

	return func() {
		req := find()
		if req == nil || req.ResolvedAt != mine {
			return
		}
		*req = before
		s.NoteRequestsChanged(threadID)
		if before.Status == protocol.RequestStatusPending {
			s.UpdateThreadCopies(threadID, func(th *protocol.Thread) {
				th.NeedsAttention = true
				if th.AttentionReason == "" {
					th.AttentionReason = had.reason
				}
				if had.status == protocol.ThreadStatusWaiting {
					th.Status = had.status
				}
			})
		}
		s.Touch(DomainData, DomainThreads)
	}
}

// AnswerLostTitle and AnswerLostBody say that an answer didn't reach the
// hub. The error isn't quoted: it can hold a credential from the answer.
const (
	AnswerLostTitle = "Your answer was not delivered"
	AnswerLostBody  = "The agent is still waiting. Answer again."
)

// AnswerParams addresses an answer to the thread that asks, on its machine.
func (s *AppState) AnswerParams(threadID, reqID string, res protocol.RuntimeRequestResolution) protocol.RequestResolveParams {
	return protocol.RequestResolveParams{ID: reqID, ThreadID: threadID, HostID: s.threadHostID(threadID), Resolution: res}
}

// CrewSecretNote says on a crew thread's card in its Captain's chat where a
// secret goes.
const CrewSecretNote = "The value goes to this crew thread only."

// RequestReason is the line of a permission card that says why the agent
// program asks.
func RequestReason(req protocol.RuntimeRequest) string { return "Why it asks: " + req.Reason }

// ErrAlreadyAnswered is what Backend.ResolveRequest returns for an answer to a
// request that was closed before.
var ErrAlreadyAnswered = errors.New("the request was already closed")

// AnswerDone ends an answer that AnswerRequest has shown: a lost one brings the
// card back, and one that came too late is said not to count.
func (s *AppState) AnswerDone(err error, takeBack func()) {
	switch {
	case errors.Is(err, ErrAlreadyAnswered):
		s.PushToast(ToastInfo, "This request was already closed", "It was answered somewhere else, or the agent withdrew it. Your answer was not used.")
	case err != nil:
		takeBack()
		s.TellAnswerLost()
	}
}

// TellAnswerLost shows that an answer didn't reach the hub.
func (s *AppState) TellAnswerLost() { s.PushToast(ToastError, AnswerLostTitle, AnswerLostBody) }

// Back returns a value to what it was, unless it has changed again since it
// was tried.
func Back[V comparable](cur *V, tried, was V) {
	if *cur == tried {
		*cur = was
	}
}
