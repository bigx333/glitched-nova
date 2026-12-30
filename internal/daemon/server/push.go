package server

import (
	"context"
	"errors"
	"log/slog"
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
	var told []protocol.PushTold
	var toldTo int64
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
			err = s.push.Register(ctx, p, wc.tokenID)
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
			told, toldTo, err = s.store.SeePushPhone(ctx, p.PhoneID, p.ToldTo)
		}
	case protocol.MethodPushTest:
		err = s.push.Test(ctx, phone.PhoneID)
	case protocol.MethodPushSignOut:
		var p protocol.PushSignOutParams
		if p, err = decodeParams[protocol.PushSignOutParams](req.Params); err == nil {
			err = s.store.SignOutPushPhone(ctx, p.PhoneID, p.SignInID)
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil, refuse(protocol.ErrCodePrecondition, "This phone has signed in again or left since the list was read. Look at it again.")
		}
		if err == nil {
			s.endSignIn(p.SignInID)
		}
	}
	if known, ok := errors.AsType[*push.Error](err); ok {
		return nil, refuse(protocol.ErrCodePrecondition, "%s", known.Message)
	}
	if err != nil {
		return nil, err
	}
	s.followForPush() // before the answer, so that a phone misses nothing after it
	status, err := s.push.Status(ctx)
	status.Told, status.ToldTo = told, toldTo
	if known, ok := errors.AsType[*push.Error](err); ok {
		return nil, refuse(protocol.ErrCodePrecondition, "%s", known.Message)
	}
	return status, err
}

// pushLookupTimeout is how long a machine has to answer about an event.
const pushLookupTimeout = 5 * time.Second

// wsConnContextKey holds the connection that a call came on.
type wsConnContextKey struct{}

// phoneInFront reports whether the app is in front on a phone. A phone that
// went offline can't say that it left, so it has to answer now.
func (s *Server) phoneInFront(ctx context.Context, phoneID string) bool {
	in := func(c *wsConn) bool {
		front := c.phoneInFront.Load()
		return front != nil && *front == phoneID
	}
	s.connsMu.Lock()
	var conns []*wsConn
	for c := range s.conns {
		if in(c) {
			conns = append(conns, c)
		}
	}
	s.connsMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	answers := make(chan bool, len(conns))
	for _, c := range conns {
		go func() { answers <- c.conn.Ping(ctx) == nil && in(c) }()
	}
	for range conns {
		if <-answers {
			return true
		}
	}
	return false
}

// followForPush has the phones told of what happens from now on here and on the
// connected machines, if there is a key and a phone.
func (s *Server) followForPush() {
	if !s.push.Active(s.bgCtx) {
		return
	}
	s.pushFollows.Do(func() {
		sub := s.subscribeForPush()
		s.goCleanup(func() { s.pushLoop(s.bgCtx, sub) })
	})
}

func (s *Server) subscribeForPush() *orchestrator.EventSubscription {
	return s.engine.Hub().Subscribe(orchestrator.EventFilter{
		Kinds:      map[protocol.DeltaKind]bool{protocol.DeltaRuntimeRequest: true, protocol.DeltaRunEnd: true},
		DeltasOnly: true,
	})
}

func (s *Server) pushLoop(ctx context.Context, sub *orchestrator.EventSubscription) {
	for {
		s.pushOpenRequests("")
		for _, h := range s.onlineRemoteHosts(ctx) {
			s.pushOpenRequests(h.ID)
		}
		s.pushEvents(ctx, sub.Events())
		sub.Close()
		if ctx.Err() != nil {
			return
		}
		sub = s.subscribeForPush() // It was too far behind.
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
			s.push.Asked(ctx, d.HostID, d.RuntimeRequest.Request, time.Now())
		case d.RuntimeRequest != nil:
			s.push.Answered(ctx, d.RuntimeRequest.Request)
		case d.RunEnd != nil:
			s.push.Ended(ctx, d.HostID, d.ThreadID, *d.RunEnd)
		}
	}
}

// pushOpenRequests makes up for events of a machine, or of this one with "",
// that the hub missed: it was away, or the machine was.
func (s *Server) pushOpenRequests(hostID string) {
	s.goCleanup(func() {
		ctx, cancel := context.WithTimeout(s.bgCtx, 20*time.Second)
		defer cancel()
		if !s.push.Active(ctx) {
			return
		}
		var open protocol.RequestListResult
		var err error
		pending := protocol.RequestListParams{Status: protocol.RequestStatusPending}
		if cli := s.hosts.ConnectedPeerClient(hostID); cli != nil {
			err = cli.Call(ctx, protocol.MethodRequestList, pending, &open)
		} else if !s.isRemoteHost(hostID) {
			open.Requests, err = s.store.ListRuntimeRequests(ctx, pending)
		}
		if err != nil {
			slog.Warn("open requests for phones", "host", hostID, "err", err)
			return
		}
		for _, r := range s.withAnswers(ctx, open.Requests, protocol.RequestStatusPending) {
			s.push.Asked(ctx, hostID, r, r.CreatedAt)
		}
	})
}

// pushText returns what a notification says. If the user hides the
// thread's title, it is the same for all threads: it goes through Google and
// may show on a locked phone.
func (s *Server) pushText(ctx context.Context, ev store.PushEvent) (title, body string, tell bool, err error) {
	prefs, err := s.store.GetPreferences(ctx)
	if err != nil {
		return "", "", false, err
	}
	crew := false
	if !prefs.PushHideTitles || ev.RunStatus == protocol.RunStatusCompleted {
		var th protocol.Thread
		th, err = s.threadForPush(ctx, ev)
		if errors.Is(err, store.ErrNotFound) {
			return "", "", false, nil // deleted
		}
		if !prefs.PushHideTitles {
			body = th.Title
		}
		_, noLink := s.store.CrewLink(ctx, ev.ThreadID)
		crew = notice.IsCrew(th, noLink == nil)
	}
	if ev.RequestID != "" {
		return notice.NeedsInput, body, s.stillAsks(ctx, ev), nil
	}
	title, tell = notice.RunEnd(ev.RunStatus, crew)
	if ev.RunStatus != protocol.RunStatusCompleted {
		err = nil // It is told of whoever's thread it is.
	}
	return title, body, tell, err
}

// stillAsks reports whether a request waits for the user, as far as the hub can
// tell without waking its machine. An answer may itself wait here for that.
func (s *Server) stillAsks(ctx context.Context, ev store.PushEvent) bool {
	r := protocol.RuntimeRequest{ID: ev.RequestID, ThreadID: ev.ThreadID, Status: protocol.RequestStatusPending}
	var now protocol.RuntimeRequest
	err := errMachineAsleep
	if cli := s.hosts.ConnectedPeerClient(ev.HostID); cli != nil {
		asking, cancel := context.WithTimeout(ctx, pushLookupTimeout)
		defer cancel()
		err = cli.Call(asking, protocol.MethodRequestGet, protocol.IDParams{ID: r.ID}, &now)
	} else if !s.isRemoteHost(ev.HostID) {
		now, err = s.store.GetRuntimeRequest(ctx, r.ID)
	}
	if err == nil && now.Key() == r.Key() {
		r.Status = now.Status
	}
	return !isNotFound(err) && !errors.Is(err, store.ErrNotFound) && len(s.withAnswers(ctx, []protocol.RuntimeRequest{r}, protocol.RequestStatusPending)) > 0
}

// threadForPush returns the thread of an event, without waking its machine.
func (s *Server) threadForPush(ctx context.Context, ev store.PushEvent) (protocol.Thread, error) {
	if !s.isRemoteHost(ev.HostID) {
		return s.store.GetThread(ctx, ev.ThreadID)
	}
	err := errMachineAsleep
	if cli := s.hosts.ConnectedPeerClient(ev.HostID); cli != nil {
		asking, cancel := context.WithTimeout(ctx, pushLookupTimeout)
		defer cancel()
		var th *protocol.Thread
		if th, err = cli.ThreadGet(asking, ev.ThreadID); err == nil {
			return *th, nil
		}
	}
	s.remoteIndexMu.RLock()
	defer s.remoteIndexMu.RUnlock()
	if th, ok := s.remoteThreadMeta[ev.ThreadID]; ok {
		return th, nil
	}
	return protocol.Thread{}, err
}
