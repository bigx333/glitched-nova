package server

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/push"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
)

// handlePushRPC handles what the apps say about notifications on phones. Its
// methods need full scope, so no agent can call them.
func (s *Server) handlePushRPC(ctx context.Context, req protocol.Request) (any, error) {
	if s.onManagedSandbox() {
		return nil, refuse(protocol.ErrCodeUnsupported, "Only the Nova hub sends notifications to phones.")
	}
	phone, err := decodeParams[protocol.PushPhoneParams](req.Params)
	if err != nil {
		return nil, err
	}
	wc, _ := ctx.Value(wsConnContextKey{}).(*wsConn)
	switch req.Method {
	case protocol.MethodPushStatus:
	case protocol.MethodPushSetKeys:
		var p protocol.PushSetKeysParams
		if protocol.UnmarshalParams(req.Params, &p) != nil {
			return nil, refuse(protocol.ErrCodeInvalidRequest, "The keys can't be read.") // The error may quote them.
		}
		err = s.push.SetKeys(p)
	case protocol.MethodPushRemoveKeys:
		err = s.push.RemoveKeys()
	case protocol.MethodPushRegister:
		var p protocol.PushRegisterParams
		if p, err = decodeParams[protocol.PushRegisterParams](req.Params); err == nil && wc != nil {
			err = s.push.Register(ctx, p, wc.auth)
		}
	case protocol.MethodPushUnregister:
		err = s.store.RemovePushPhone(ctx, phone.PhoneID, "")
	case protocol.MethodPushPresence:
		var p protocol.PushPresenceParams
		if p, err = decodeParams[protocol.PushPresenceParams](req.Params); err == nil && wc != nil {
			front := ""
			if p.InFront {
				front = p.PhoneID
			}
			wc.phoneInFront.Store(&front)
			err = s.store.SeePushPhone(ctx, p.PhoneID)
		}
	}
	if known, ok := errors.AsType[*push.Error](err); ok {
		return nil, refuse(protocol.ErrCodePrecondition, "%s", known.Message)
	}
	if err != nil {
		return nil, err
	}
	status, err := s.push.Status(ctx)
	if known, ok := errors.AsType[*push.Error](err); ok {
		return nil, refuse(protocol.ErrCodePrecondition, "%s", known.Message)
	}
	return status, err
}

// wsConnContextKey holds the connection that a call came on.
type wsConnContextKey struct{}

// authOf returns the token that a client connected with, as authenticateBearer
// finds it.
func authOf(r *http.Request) string {
	return extractRawAuthToken(cmp.Or(strings.TrimSpace(r.Header.Get("X-Nova-Token")), r.Header.Get("Authorization")))
}

// phoneInFront reports whether the app is in front on a phone. A phone that
// went offline can't say that it left, so it has to answer now.
func (s *Server) phoneInFront(ctx context.Context, phoneID string) bool {
	s.connsMu.Lock()
	var conns []*wsConn
	for c := range s.conns {
		if front := c.phoneInFront.Load(); front != nil && *front == phoneID {
			conns = append(conns, c)
		}
	}
	s.connsMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	answers := make(chan bool, len(conns))
	for _, c := range conns {
		go func() { answers <- c.conn.Ping(ctx) == nil }()
	}
	for range conns {
		if <-answers {
			return true
		}
	}
	return false
}

// followForPush has the phones told of what happens here and on the connected
// machines.
func (s *Server) followForPush(ctx context.Context) {
	for ctx.Err() == nil {
		sub := s.engine.Hub().Subscribe(orchestrator.EventFilter{
			Kinds: map[protocol.DeltaKind]bool{protocol.DeltaRuntimeRequest: true, protocol.DeltaRunEnd: true},
			// No hints, but unlike with DeltasOnly the subscription ends when
			// events of a machine were missed.
			Tables: map[string]bool{"none": true},
		})
		s.pushOpenRequests(ctx)
		s.pushEvents(ctx, sub.Events())
		sub.Close()
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *Server) pushEvents(ctx context.Context, events <-chan protocol.RealtimeEvent) {
	for {
		var ev protocol.RealtimeEvent
		var ok bool
		select {
		case <-ctx.Done():
			return
		case ev, ok = <-events:
			if !ok {
				return
			}
		}
		switch d := ev.Delta; {
		case d == nil:
		case d.RuntimeRequest != nil && d.RuntimeRequest.Request.Status == protocol.RequestStatusPending:
			s.push.Asked(ctx, d.RuntimeRequest.Request, time.Now())
		case d.RuntimeRequest != nil:
			s.push.Answered(ctx, d.RuntimeRequest.Request)
		case d.RunEnd != nil:
			s.push.Ended(ctx, d.ThreadID, *d.RunEnd, time.Now())
		}
	}
}

// pushOpenRequests makes up for events that the hub missed. A phone gets each
// request once.
func (s *Server) pushOpenRequests(ctx context.Context) {
	if !s.push.Active(ctx) {
		return
	}
	var open protocol.RequestListResult
	if s.callLocal(ctx, protocol.MethodRequestList, protocol.RequestListParams{Status: protocol.RequestStatusPending}, &open) != nil {
		return
	}
	for _, r := range open.Requests {
		s.push.Asked(ctx, r, r.CreatedAt)
	}
}

// pushText returns what a notification says. Unless the user wants to see the
// thread's title, it is the same for all threads: it goes through Google and
// may show on a locked phone.
func (s *Server) pushText(ctx context.Context, ev store.PushEvent) (title, body string, tell bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	prefs, err := s.store.GetPreferences(ctx)
	if err != nil {
		return "", "", false, err
	}
	crew := false
	if prefs.PushThreadTitles || ev.RunStatus == protocol.RunStatusCompleted {
		var th protocol.Thread
		th, err = s.threadForPush(ctx, ev.ThreadID)
		if errors.Is(err, store.ErrNotFound) {
			return "", "", false, nil // deleted
		}
		if prefs.PushThreadTitles {
			body = th.Title
		}
		_, noLink := s.store.CrewLink(ctx, ev.ThreadID)
		crew = notice.IsCrew(th, noLink == nil)
	}
	if ev.RequestID != "" {
		r, gone := s.store.GetRuntimeRequest(ctx, ev.RequestID)
		answered := gone == nil && r.ThreadID == ev.ThreadID && r.Status != protocol.RequestStatusPending
		return notice.NeedsInput, body, !answered, nil
	}
	title, tell = notice.RunEnd(ev.RunStatus, crew)
	if ev.RunStatus != protocol.RunStatusCompleted {
		err = nil // It is told of whoever's thread it is.
	}
	return title, body, tell, err
}

// threadForPush returns a thread here or on another machine, which it doesn't
// wake for that.
func (s *Server) threadForPush(ctx context.Context, id string) (protocol.Thread, error) {
	hostID := s.resolveThreadHost(ctx, id)
	if hostID == "" {
		return s.store.GetThread(ctx, id)
	}
	cli, err := s.hosts.NoWakePeerClient(ctx, hostID)
	if err == nil && cli != nil {
		var th protocol.Thread
		if err = cli.Call(ctx, protocol.MethodThreadGet, protocol.IDParams{ID: id}, &th); err == nil {
			return th, nil
		}
	}
	s.remoteIndexMu.RLock()
	defer s.remoteIndexMu.RUnlock()
	if th, ok := s.remoteThreadMeta[id]; ok {
		return th, nil
	}
	return protocol.Thread{}, cmp.Or(err, errMachineAsleep)
}
