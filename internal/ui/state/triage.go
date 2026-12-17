package state

import (
	"cmp"
	"errors"
	"time"

	"glitched-nova/internal/protocol"
)

// TriageState captures a thread's inbox triage fields.
type TriageState struct {
	Disposition  protocol.ThreadDisposition
	Settled      bool
	SnoozedUntil *time.Time
}

// TriageOf returns th's current triage fields with SnoozedUntil cloned.
func TriageOf(th *protocol.Thread) TriageState {
	t := TriageState{Disposition: th.Disposition, Settled: th.Settled}
	if th.SnoozedUntil != nil {
		u := *th.SnoozedUntil
		t.SnoozedUntil = &u
	}
	return t
}

// ApplyTo writes t's fields onto th, cloning SnoozedUntil.
func (t TriageState) ApplyTo(th *protocol.Thread) {
	th.Disposition, th.Settled = t.Disposition, t.Settled
	th.SnoozedUntil = nil
	if t.SnoozedUntil != nil {
		u := *t.SnoozedUntil
		th.SnoozedUntil = &u
	}
}

// Equal reports whether t and o represent the same triage state.
func (t TriageState) Equal(o TriageState) bool {
	sameUntil := (t.SnoozedUntil == nil) == (o.SnoozedUntil == nil) &&
		(t.SnoozedUntil == nil || t.SnoozedUntil.Equal(*o.SnoozedUntil))
	return t.Disposition == o.Disposition && t.Settled == o.Settled && sameUntil
}

// TriageSender persists threadID's triage update and calls done on the UI thread.
type TriageSender func(threadID string, next TriageState, done func(protocol.Thread, error))

type triageSave struct {
	confirmed TriageState
	desired   TriageState
	failTitle string
	toastID   string
	dirty     bool
}

// SaveThreadTriage applies next optimistically, invokes confirm (which returns
// any confirmation toast ID), and serializes persistence per thread. A later
// action while a save is in flight updates desired without replacing the last
// server-confirmed rollback target, so rejected overlapping actions never
// restore an unconfirmed intermediate state.
func (s *AppState) SaveThreadTriage(threadID string, next TriageState, failTitle string, confirm func() string, send TriageSender) {
	if s == nil || threadID == "" {
		return
	}
	var before TriageState
	if cur, ok := s.FindThread(threadID); ok {
		before = TriageOf(cur)
	}
	s.UpdateThreadCopies(threadID, next.ApplyTo)

	if q := s.triageSaves[threadID]; q != nil {
		if q.toastID != "" {
			s.DismissToast(q.toastID)
		}
		q.desired = cloneTriage(next)
		q.failTitle = failTitle
		q.toastID = confirm()
		q.dirty = true
		return
	}

	toastID := confirm()
	if s.Backend == nil {
		return
	}
	if s.triageSaves == nil {
		s.triageSaves = map[string]*triageSave{}
	}
	q := &triageSave{
		confirmed: before,
		desired:   cloneTriage(next),
		failTitle: failTitle,
		toastID:   toastID,
	}
	s.triageSaves[threadID] = q
	s.flushTriage(threadID, q, send)
}

func (s *AppState) flushTriage(threadID string, q *triageSave, send TriageSender) {
	sent := cloneTriage(q.desired)
	failTitle := q.failTitle
	toastID := q.toastID
	q.dirty = false
	send(threadID, cloneTriage(sent), func(updated protocol.Thread, err error) {
		if err == nil {
			q.confirmed = sent
		}
		if q.dirty {
			s.UpdateThreadCopies(threadID, q.desired.ApplyTo)
			s.flushTriage(threadID, q, send)
			return
		}
		delete(s.triageSaves, threadID)
		if errors.Is(err, ErrBackendUnavailable) {
			return
		}
		if err != nil {
			if th, ok := s.FindThread(threadID); ok && TriageOf(th).Equal(sent) {
				s.UpdateThreadCopies(threadID, q.confirmed.ApplyTo)
			}
			if toastID != "" {
				s.DismissToast(toastID)
			}
			s.PushToast(ToastError, failTitle, err.Error())
			return
		}
		if updated.ID == "" {
			return
		}
		if th, ok := s.FindThread(threadID); ok {
			updated.Title = cmp.Or(updated.Title, th.Title)
			updated.Kind = cmp.Or(updated.Kind, th.Kind)
			updated.Status = cmp.Or(updated.Status, th.Status)
			updated.ProjectID = cmp.Or(updated.ProjectID, th.ProjectID)
		}
		updated.Disposition = cmp.Or(updated.Disposition, sent.Disposition)
		updated.Settled = sent.Settled
		if sent.SnoozedUntil == nil {
			updated.SnoozedUntil = nil
		} else if updated.SnoozedUntil == nil {
			u := *sent.SnoozedUntil
			updated.SnoozedUntil = &u
		}
		s.UpsertThread(updated)
	})
}

func cloneTriage(t TriageState) TriageState {
	if t.SnoozedUntil != nil {
		u := *t.SnoozedUntil
		t.SnoozedUntil = &u
	}
	return t
}
