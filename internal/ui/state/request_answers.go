package state

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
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
		res = before.Shown(res)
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

// waits reports whether req still waits: an answer from another chat or device
// can arrive before this press.
func (s *AppState) waits(req protocol.RuntimeRequest) bool {
	return slices.ContainsFunc(s.ActiveRequests[req.ThreadID], func(r protocol.RuntimeRequest) bool {
		return r.ID == req.ID && r.Status == protocol.RequestStatusPending
	})
}

// ResolveRequest shows the answer to a request and sends it. The card comes
// back if the hub doesn't get it. "later" and "dismiss" close a card without
// an answer.
func (s *AppState) ResolveRequest(req protocol.RuntimeRequest, res protocol.RuntimeRequestResolution) {
	if s == nil || req.ID == "" {
		return
	}
	if !s.waits(req) {
		return
	}
	status := protocol.RequestStatusResolved
	if res.Decision == "later" || res.Decision == "dismiss" {
		status = protocol.RequestStatusDismissed
	}
	answer := s.AnswerParams(req.ThreadID, req.ID, res)
	takeBack := s.AnswerRequest(req.ThreadID, req.ID, status, res)
	hub, run := s.OnHub(s.RunBackend) // Another hub must not get it: it can hold a secret.
	run(0, func(ctx context.Context) error {
		return hub.ResolveRequest(ctx, answer)
	}, func(err error) { s.AnswerDone(err, takeBack) })
}

// AnswerPermission answers a permission card: "allow", "always", "deny" or
// "later". Only a denial takes reason, which is for the agent.
func (s *AppState) AnswerPermission(req protocol.RuntimeRequest, decision, reason string) {
	res := protocol.RuntimeRequestResolution{Decision: decision}
	switch decision {
	case "always":
		res.RulePattern = cmp.Or(req.ToolName, req.Command)
	case "deny":
		if s.TakesDenyReason(req) {
			res.Note = strings.TrimSpace(reason)
		}
	}
	s.ResolveRequest(req, res)
}

// SecretMissing reports whether a value that req needs is empty. The hub
// refuses such an answer, after the card has shown it as given. A field
// still composing will commit its text when the user presses Save.
func SecretMissing(req protocol.RuntimeRequest, value func(protocol.EnvRequestField) (text string, composing bool)) bool {
	return slices.ContainsFunc(req.EnvFields, func(f protocol.EnvRequestField) bool {
		if !f.Required {
			return false
		}
		text, composing := value(f)
		return !composing && strings.TrimSpace(text) == ""
	})
}

// AnswerSecrets saves the values that req asks for, for its thread or project.
// An empty one is left out: it would replace a value saved before.
func (s *AppState) AnswerSecrets(req protocol.RuntimeRequest, scope protocol.EnvVarScope, value func(protocol.EnvRequestField) string) {
	vals := make(map[string]string, len(req.EnvFields))
	for _, f := range req.EnvFields {
		if v := value(f); v != "" {
			vals[f.Key] = v
		}
	}
	s.ResolveRequest(req, protocol.RuntimeRequestResolution{Decision: "submit", EnvValues: vals, EnvScope: scope})
}

// CrewSecretNote says where a secret goes when answering in another chat.
const CrewSecretNote = "The value goes to the requesting thread only."

// SecretNote says where the values that req asks for go, besides the thread or
// the project that its button names. crew is set in another thread's chat.
func SecretNote(req protocol.RuntimeRequest, crew bool) string {
	switch {
	case req.EnvFile != "":
		return "Also written to the git-ignored file " + req.EnvFile + " in the thread's folder. Other threads that work in that folder can read it."
	case crew:
		return CrewSecretNote
	}
	return ""
}

// RequestReason is the line of a permission card that says why the agent
// program asks.
func RequestReason(req protocol.RuntimeRequest) string { return "Why it asks: " + req.Reason }

// RequestTarget is what a permission card names as the target: nothing if the
// changes that it shows say it.
func RequestTarget(req protocol.RuntimeRequest) string {
	paths := make([]string, 0, len(req.Files))
	for _, f := range req.Files {
		paths = append(paths, cmp.Or(f.OldPath, f.Path))
	}
	if len(paths) > 0 && req.TargetPath == strings.Join(paths, ", ") {
		return ""
	}
	return req.TargetPath
}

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

// TellAnswerLost shows that an answer didn't reach the hub. It replaces the
// notice of an earlier try that still shows.
func (s *AppState) TellAnswerLost() {
	s.Toasts = slices.DeleteFunc(s.Toasts, func(t Toast) bool { return t.Title == AnswerLostTitle })
	s.PushToast(ToastError, AnswerLostTitle, AnswerLostBody)
}

// Back returns a value to what it was, unless it has changed again since it
// was tried.
func Back[V comparable](cur *V, tried, was V) {
	if *cur == tried {
		*cur = was
	}
}
