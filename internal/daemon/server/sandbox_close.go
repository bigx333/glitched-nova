package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// Private full-scope RPC. The token ties a submit or reopen to one close,
// even across a lost connection or a restart of either daemon.
const methodSandboxClose = "sandbox.closeForDelete"
const drainLimit = 30 * time.Second
const sendLimit = 3 * time.Second // For a response that is on its way when the sandbox closes.
const closeLimit = 3 * time.Minute
const submittedLimit = 30 * time.Minute

type closureRequest struct{ Action, Token string }
type sandboxClosure struct {
	Token     string
	Until     time.Time
	Submitted bool
}

func (s *Server) closurePath() string { return filepath.Join(s.cfg.DataDir, "closed.json") }

func (s *Server) readClosure() error {
	b, err := os.ReadFile(s.closurePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &s.closed); err != nil {
		return err
	}
	if !s.closed.Until.After(time.Now()) {
		s.closed = sandboxClosure{}
		return os.Remove(s.closurePath())
	}
	return nil
}

func (s *Server) writeClosure(c sandboxClosure) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.closurePath(), b, 0600); err != nil {
		return err
	}
	s.closed = c
	s.timeReopen()
	return nil
}

func (s *Server) timeReopen() {
	if s.reopenTimer != nil {
		s.reopenTimer.Stop()
	}
	s.reopenTimer = time.AfterFunc(time.Until(s.closed.Until), func() {
		s.closeMu.Lock()
		defer s.closeMu.Unlock()
		if s.shutting.Load() || s.draining != nil || s.active != nil || time.Now().Before(s.closed.Until) {
			return
		}
		if err := s.reopen(); err != nil {
			slog.Error("reopen sandbox", "error", err)
			s.reopenTimer.Reset(5 * time.Second)
		}
	})
}

func (s *Server) reopen() error {
	if s.active != nil {
		return nil
	}
	cfg := s.cfg
	cfg.Store = s.store
	if cfg.OnShutdown == nil {
		cfg.OnShutdown = s.triggerAsyncShutdown
	}
	next, err := New(cfg)
	if err != nil {
		return err
	}
	next.signInConns = s.signInConns
	next.hubManages.Store(s.hubManages.Load())
	next.tokens, next.addr, next.wsURL, next.httpURL = s.tokens, s.addr, s.wsURL, s.httpURL
	next.startedAt, next.started, next.httpServer = s.startedAt, true, s.httpServer
	next.routes = next.httpRoutes()
	ctx := context.Background()
	if err := next.recoverRuntime(ctx); err != nil {
		return err
	}
	if err := os.Remove(s.closurePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.reopenTimer != nil {
		s.reopenTimer.Stop()
	}
	s.closed = sandboxClosure{}
	port := 0
	if addr, ok := s.listener.Addr().(*net.TCPAddr); ok {
		port = addr.Port
	}
	next.ready.Store(true)
	next.startRuntime(ctx, port)
	s.active = next
	return nil
}

func errSandboxClosed() *protocol.RPCError {
	return protocol.NewRPCError(protocol.ErrCodePrecondition, "the sandbox is closed for deletion", true)
}

func (s *Server) changeClosure(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[closureRequest](req.Params)
	if err != nil {
		return nil, err
	}
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.shutting.Load() || s.draining != nil || p.Token == "" || s.closed.Token != "" && s.closed.Token != p.Token {
		return nil, errSandboxClosed()
	}
	switch p.Action {
	case "open":
		return nil, s.reopen()
	case "submit":
		if s.active != nil || !s.closed.Until.After(time.Now()) {
			return nil, errSandboxClosed()
		}
		return nil, s.writeClosure(sandboxClosure{Token: p.Token, Until: time.Now().Add(submittedLimit), Submitted: true})
	case "close":
		if s.active == nil {
			return nil, errSandboxClosed()
		}
		current := s.active
		if !current.onManagedSandbox() {
			return nil, forbidden("only a managed sandbox can close for deletion")
		}
		if err := s.writeClosure(sandboxClosure{Token: p.Token, Until: time.Now().Add(closeLimit)}); err != nil {
			return nil, err
		}
		s.active = nil
		// Teardown must outlive both a lost connection and the wait limit.
		// A late drain is a failed close, never permission to delete.
		done := make(chan struct{})
		s.draining = done
		var work []protocol.Thread
		go func() {
			defer close(done)
			all := context.Background()
			<-current.stopRuntime(all, func() { work, err = current.engine.ShutdownForDeletion(all) })
			if err == nil {
				err = current.engine.FinishDeletion(all)
			}
		}()
		wait, cancel := context.WithTimeout(ctx, drainLimit)
		defer cancel()
		s.closeMu.Unlock()
		select {
		case <-done:
			s.closeMu.Lock()
			s.draining = nil
			if s.shutting.Load() {
				return nil, errSandboxClosed()
			}
		case <-wait.Done():
			s.closeMu.Lock()
			go s.reopenAfterDrain(done)
			return nil, wait.Err()
		}
		if err != nil {
			return nil, errors.Join(err, s.reopen())
		}
		return slices.DeleteFunc(work, func(th protocol.Thread) bool { return !isChat(th) }), nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "unknown close action", false)
}

func (s *Server) reopenAfterDrain(done <-chan struct{}) {
	<-done
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	s.draining = nil
	if !s.shutting.Load() {
		if err := s.reopen(); err != nil {
			slog.Error("reopen after failed close", "error", err)
			s.timeReopen()
		}
	}
}

// Only local reads needed for the final copy are available. In particular
// no normal RPC dispatch, forwarding, streams or terminal lanes run here.
func (c *wsConn) readClosed(req protocol.Request) {
	s := c.server
	ctx := c.ctx
	var res any
	var err error
	if c.scope != protocol.ScopeFull {
		err = errSandboxClosed()
	} else {
		switch req.Method {
		case protocol.MethodDaemonInfo, protocol.MethodDaemonHealth:
			res, err = s.routeRPC(ctx, req)
		case protocol.MethodThreadList:
			var p protocol.ThreadListParams
			if err = protocol.UnmarshalParams(req.Params, &p); err == nil {
				res, err = s.store.ListThreads(ctx, p)
			}
		case protocol.MethodThreadGet:
			var p protocol.IDParams
			if err = protocol.UnmarshalParams(req.Params, &p); err == nil {
				res, err = s.store.GetThread(ctx, p.ID)
			}
		case protocol.MethodMessageList:
			var p protocol.MessageListParams
			if err = protocol.UnmarshalParams(req.Params, &p); err == nil {
				p.AllTurnItems = !p.ItemsByPage
				res, err = s.store.ListMessages(ctx, p)
			}
		case protocol.MethodVisualList:
			res, err = s.handleVisualList(ctx, req)
		case methodCrewCollect:
			var news crewCollectResponse
			news.Closed = true
			news.Threads, news.Reports, news.Waiting, err = s.store.CrewNews(ctx)
			res = news
		default:
			err = errSandboxClosed()
		}
	}
	c.reply(ctx, req, res, err)
}

// serveLocked answers under closeMu, which the caller has locked for reading, and
// releases it before anything goes out: a client may stop reading.
func (s *Server) serveLocked(w http.ResponseWriter, r *http.Request) {
	res := bufferedResponse{header: make(http.Header), status: http.StatusOK}
	func() {
		defer s.closeMu.RUnlock()
		s.routes.ServeHTTP(&res, r)
	}()
	maps.Copy(w.Header(), res.header)
	w.WriteHeader(res.status)
	_, _ = w.Write(res.body.Bytes())
}

type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) WriteHeader(status int)      { b.status = status }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }

// requestBody knows when it has been read to its end. The server then listens on
// the connection for the next request, which an expired deadline would break.
type requestBody struct {
	io.ReadCloser
	over atomic.Bool
}

func (b *requestBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.over.Store(true)
	}
	return n, err
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	// Keep the connection and its credentials across restarts. Each RPC
	// separately enters the current runtime.
	_, route := s.routes.Handler(r)
	switch route {
	case "GET /ws", "POST " + lifecycle.LoginProofPath:
		s.routes.ServeHTTP(w, r)
		return
	}
	if s.closeMu.TryRLock() {
		current := s.active
		if current == nil && (route == "GET /healthz" || route == "GET /api/visuals/{id}") {
			s.serveLocked(w, r)
			return
		}
		if current != nil && !s.shutting.Load() {
			if route == "POST /api/ws-ticket" {
				s.serveLocked(w, r)
				return
			}
			current.calls.Add(1)
			s.closeMu.RUnlock()
			defer current.calls.Done()
			// The close waits for what the handler does to the store, not for a
			// client that stopped sending or reading.
			conn := http.NewResponseController(w)
			var body *requestBody
			if r.Body != nil && r.Body != http.NoBody {
				body = &requestBody{ReadCloser: r.Body}
				r.Body = body
			}
			done := make(chan struct{})
			stop := context.AfterFunc(current.bgCtx, func() {
				defer close(done)
				_ = conn.SetWriteDeadline(time.Now().Add(sendLimit))
				if body != nil && !body.over.Load() {
					// Close alone can block behind Read or try to drain the body.
					// Interrupt the socket first and finish before returning w.
					_ = conn.SetReadDeadline(time.Now())
					_ = body.Close()
				}
			})
			defer func() {
				if !stop() {
					<-done
				}
			}()
			current.routes.ServeHTTP(w, r)
			return
		}
		s.closeMu.RUnlock()
	}
	http.Error(w, "sandbox closed for deletion", http.StatusServiceUnavailable)
}
