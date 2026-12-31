package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

type mockDaemon struct {
	srv *httptest.Server

	mu            sync.Mutex
	token         string
	acks          []protocol.Ack
	cancels       []uint64
	writes        []protocol.TerminalWriteParams
	resizes       []protocol.TerminalResizeParams
	termClosedIDs []string
	attachments   map[string][]byte
	attachCh      chan struct{}
	cancelCh      chan uint64
	ackCh         chan protocol.Ack
	streamItems   []protocol.TerminalEvent
	sendExitEvent bool
	exitCode      int

	activeConnsMu sync.Mutex
	activeConns   map[*websocket.Conn]struct{}
	dialCount     atomic.Int32
}

func newMockDaemon(t *testing.T, token string) *mockDaemon {
	t.Helper()
	m := &mockDaemon{
		token:       token,
		attachments: make(map[string][]byte),
		attachCh:    make(chan struct{}, 8),
		cancelCh:    make(chan uint64, 16),
		ackCh:       make(chan protocol.Ack, 16),
		activeConns: make(map[*websocket.Conn]struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", m.handleWS)
	mux.HandleFunc("/api/attachments", m.handleUpload)
	mux.HandleFunc("/api/attachments/", m.handleDownload)

	m.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		m.closeAllConns()
		m.srv.Close()
	})
	return m
}

func (m *mockDaemon) bootstrap() protocol.BootstrapConfig {
	m.mu.Lock()
	tok := m.token
	m.mu.Unlock()
	httpURL := m.srv.URL
	wsURL := "ws" + strings.TrimPrefix(httpURL, "http") + "/ws"
	return protocol.BootstrapConfig{
		HTTPURL:         httpURL,
		WSURL:           wsURL,
		Token:           tok,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
}

func (m *mockDaemon) closeAllConns() {
	m.activeConnsMu.Lock()
	conns := make([]*websocket.Conn, 0, len(m.activeConns))
	for c := range m.activeConns {
		conns = append(conns, c)
	}
	m.activeConnsMu.Unlock()
	for _, c := range conns {
		_ = c.Close(websocket.StatusGoingAway, "server restart")
	}
}

func (m *mockDaemon) handleUpload(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	tok := m.token
	m.mu.Unlock()
	if !lifecycle.ValidateBearer(r.Header.Get("Authorization"), tok) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()
	data, _ := io.ReadAll(file)

	id := "att-1"
	m.mu.Lock()
	m.attachments[id] = data
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(protocol.Attachment{
		ID:       id,
		ThreadID: r.FormValue("threadId"),
		Filename: header.Filename,
		MimeType: header.Header.Get("Content-Type"),
		Size:     int64(len(data)),
	})
}

func (m *mockDaemon) handleDownload(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	tok := m.token
	m.mu.Unlock()
	if !lifecycle.ValidateBearer(r.Header.Get("Authorization"), tok) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/attachments/")
	m.mu.Lock()
	data, ok := m.attachments[id]
	m.mu.Unlock()
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write(data)
}

func (m *mockDaemon) handleWS(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	tok := m.token
	m.mu.Unlock()
	if !lifecycle.ValidateBearer(r.Header.Get("Authorization"), tok) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	m.dialCount.Add(1) // before the client is connected, and may ask for it
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(64 << 20)

	m.activeConnsMu.Lock()
	m.activeConns[conn] = struct{}{}
	m.activeConnsMu.Unlock()
	defer func() {
		m.activeConnsMu.Lock()
		delete(m.activeConns, conn)
		m.activeConnsMu.Unlock()
		_ = conn.CloseNow()
	}()

	var writeMu sync.Mutex
	sendResp := func(ctx context.Context, resp protocol.Response) {
		raw, err := json.Marshal(resp)
		if err != nil {
			return
		}
		raw = append(raw, '\n')
		writeMu.Lock()
		_ = conn.Write(ctx, websocket.MessageText, raw)
		writeMu.Unlock()
	}

	ctx := r.Context()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var req protocol.Request
			if err := json.Unmarshal(line, &req); err != nil {
				continue
			}
			if req.Cancel {
				m.mu.Lock()
				m.cancels = append(m.cancels, req.ID)
				m.mu.Unlock()
				select {
				case m.cancelCh <- req.ID:
				default:
				}
				continue
			}
			if req.Ack > 0 {
				ack := protocol.Ack{ID: req.ID, Ack: req.Ack}
				m.mu.Lock()
				m.acks = append(m.acks, ack)
				m.mu.Unlock()
				select {
				case m.ackCh <- ack:
				default:
				}
				continue
			}

			switch req.Method {
			case protocol.MethodDaemonInfo:
				resp, _ := protocol.NewOKResponse(req.ID, protocol.DaemonInfo{
					Version:         "0.1.0-mock",
					ProtocolVersion: protocol.ProtocolVersion,
					PID:             4242,
				})
				sendResp(ctx, resp)

			case protocol.MethodThreadList:
				resp, _ := protocol.NewOKResponse(req.ID, protocol.ThreadListResult{
					Threads: []protocol.Thread{{ID: "th-1", Title: "Demo Thread"}},
					Total:   1,
				})
				sendResp(ctx, resp)

			case protocol.MethodProjectGet:
				sendResp(ctx, protocol.NewErrorResponse(req.ID, protocol.NewRPCError(protocol.ErrCodeNotFound, "project not found", false)))

			case protocol.MethodReplyActionCreate:
				var p protocol.ReplyActionCreateParams
				_ = protocol.UnmarshalParams(req.Params, &p)
				out := protocol.ReplyActionCreateResult{}
				for i, in := range p.Actions {
					out.Actions = append(out.Actions, protocol.ReplyAction{
						ID: fmt.Sprintf("act_%d", i), ThreadID: p.ThreadID, MessageID: p.MessageID, RunID: p.RunID,
						Ordinal: i, Label: in.Label, Prompt: in.Prompt, Target: in.Target, State: protocol.ReplyActionStateReady,
					})
				}
				resp, _ := protocol.NewOKResponse(req.ID, out)
				sendResp(ctx, resp)

			case protocol.MethodReplyActionList:
				var p protocol.ReplyActionListParams
				_ = protocol.UnmarshalParams(req.Params, &p)
				resp, _ := protocol.NewOKResponse(req.ID, protocol.ReplyActionListResult{Actions: []protocol.ReplyAction{{
					ID: "act_listed", ThreadID: p.ThreadID, MessageID: p.MessageID, Target: protocol.ReplyActionTargetThread, State: protocol.ReplyActionStateReady,
				}}})
				sendResp(ctx, resp)

			case protocol.MethodReplyActionPress:
				var p protocol.ReplyActionPressParams
				_ = protocol.UnmarshalParams(req.Params, &p)
				resp, _ := protocol.NewOKResponse(req.ID, protocol.ReplyActionPressResult{
					Action: protocol.ReplyAction{
						ID: p.ActionID, ThreadID: p.ThreadID, Target: protocol.ReplyActionTargetSubagent,
						State: protocol.ReplyActionStateStarted, StartedThreadID: "thr_started",
					},
					Thread:         &protocol.Thread{ID: "thr_started"},
					AlreadyStarted: true,
				})
				sendResp(ctx, resp)

			case "test.slow":
				// Never answers immediately so caller ctx cancellation can be tested.

			case protocol.MethodSubscribeEvents:
				go func(id uint64) {
					for i := 1; i <= 3; i++ {
						item, _ := protocol.NewStreamItem(id, protocol.RealtimeEvent{
							Type: protocol.RealtimeHint,
							Hint: &protocol.HintEvent{
								Seq:   int64(i),
								Table: protocol.TableThreads,
								Op:    protocol.HintUpdate,
							},
						})
						sendResp(ctx, item)
					}
					sendResp(ctx, protocol.NewStreamDone(id))
				}(req.ID)

			case protocol.MethodSubscribeThread:
				// Emits 1 item then stays open until canceled.
				go func(id uint64) {
					item, _ := protocol.NewStreamItem(id, protocol.RealtimeEvent{
						Type: protocol.RealtimeDelta,
						Delta: &protocol.DeltaEvent{
							Seq:  10,
							Kind: protocol.DeltaTextDelta,
							Text: &protocol.TextDelta{MessageID: "m1", Delta: "hello"},
						},
					})
					sendResp(ctx, item)
				}(req.ID)

			case protocol.MethodTerminalAttach:
				select {
				case m.attachCh <- struct{}{}:
				default:
				}
				m.mu.Lock()
				items := append([]protocol.TerminalEvent(nil), m.streamItems...)
				sendExit := m.sendExitEvent
				exitCode := m.exitCode
				m.mu.Unlock()
				go func(id uint64) {
					for _, ev := range items {
						frame, _ := protocol.NewStreamItem(id, ev)
						sendResp(ctx, frame)
					}
					if sendExit {
						code := exitCode
						frame, _ := protocol.NewStreamItem(id, protocol.TerminalEvent{
							TerminalID: "term-1",
							Seq:        int64(len(items) + 1),
							Kind:       protocol.TerminalEventExit,
							ExitCode:   &code,
						})
						sendResp(ctx, frame)
					}
				}(req.ID)

			case protocol.MethodTerminalWrite:
				var p protocol.TerminalWriteParams
				_ = protocol.UnmarshalParams(req.Params, &p)
				m.mu.Lock()
				m.writes = append(m.writes, p)
				m.mu.Unlock()
				resp, _ := protocol.NewOKResponse(req.ID, protocol.OKResult{OK: true})
				sendResp(ctx, resp)

			case protocol.MethodTerminalResize:
				var p protocol.TerminalResizeParams
				_ = protocol.UnmarshalParams(req.Params, &p)
				m.mu.Lock()
				m.resizes = append(m.resizes, p)
				m.mu.Unlock()
				resp, _ := protocol.NewOKResponse(req.ID, protocol.OKResult{OK: true})
				sendResp(ctx, resp)

			case protocol.MethodTerminalClose:
				var p protocol.IDParams
				_ = protocol.UnmarshalParams(req.Params, &p)
				m.mu.Lock()
				m.termClosedIDs = append(m.termClosedIDs, p.ID)
				m.mu.Unlock()
				resp, _ := protocol.NewOKResponse(req.ID, protocol.OKResult{OK: true})
				sendResp(ctx, resp)

			default:
				resp, _ := protocol.NewOKResponse(req.ID, protocol.OKResult{OK: true})
				sendResp(ctx, resp)
			}
		}
	}
}

func TestClientUnaryErrorAndCallerCancel(t *testing.T) {
	srv := newMockDaemon(t, "token-v1")
	c, err := New(Options{Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) {
		return srv.bootstrap(), nil
	}})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	if c.State() != StateConnected {
		t.Fatalf("expected StateConnected, got %s", c.State())
	}

	info, err := c.DaemonInfo(ctx)
	if err != nil {
		t.Fatalf("DaemonInfo failed: %v", err)
	}
	if info.Version != "0.1.0-mock" || info.PID != 4242 {
		t.Fatalf("unexpected DaemonInfo: %+v", info)
	}

	threads, err := c.ThreadList(ctx, protocol.ThreadListParams{})
	if err != nil {
		t.Fatalf("ThreadList failed: %v", err)
	}
	if len(threads.Threads) != 1 || threads.Threads[0].ID != "th-1" {
		t.Fatalf("unexpected threads: %+v", threads)
	}

	// Structured RPC error
	_, err = c.ProjectGet(ctx, "missing")
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeNotFound {
		t.Fatalf("expected RPCError not_found, got %v", err)
	}

	// Canceling a slow caller must NOT tear down the shared WebSocket.
	slowCtx, slowCancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer slowCancel()
	if err := c.Call(slowCtx, "test.slow", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if _, err := c.DaemonInfo(ctx); err != nil {
		t.Fatalf("subsequent RPC failed after caller cancel: %v", err)
	}
}

func TestClientStreamingAckAndCancel(t *testing.T) {
	srv := newMockDaemon(t, "token-stream")
	c, err := New(Options{Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) {
		return srv.bootstrap(), nil
	}})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	// Finite stream that ends with done=true.
	stream, err := c.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents failed: %v", err)
	}
	var seqs []int64
	for {
		var ev protocol.RealtimeEvent
		ok, err := stream.Next(&ev)
		if err != nil {
			t.Fatalf("stream.Next error: %v", err)
		}
		if !ok {
			break
		}
		seqs = append(seqs, ev.Hint.Seq)
	}
	if len(seqs) != 3 || seqs[0] != 1 || seqs[2] != 3 {
		t.Fatalf("unexpected stream seqs: %v", seqs)
	}

	// Open-ended stream with Ack + Cancel.
	thStream, err := c.SubscribeThread(ctx, protocol.SubscribeThreadParams{ThreadID: "th-1"})
	if err != nil {
		t.Fatalf("SubscribeThread failed: %v", err)
	}
	var ev protocol.RealtimeEvent
	ok, err := thStream.Next(&ev)
	if err != nil || !ok || ev.Delta == nil || ev.Delta.Text.Delta != "hello" {
		t.Fatalf("unexpected first item: ok=%v err=%v ev=%+v", ok, err, ev)
	}
	if err := thStream.Ack(4); err != nil {
		t.Fatalf("Ack failed: %v", err)
	}
	select {
	case ack := <-srv.ackCh:
		if ack.ID != thStream.ID() || ack.Ack != 4 {
			t.Fatalf("unexpected ack on server: %+v", ack)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for server ack")
	}

	if err := thStream.Cancel(); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
	select {
	case canceledID := <-srv.cancelCh:
		if canceledID != thStream.ID() {
			t.Fatalf("expected cancel id %d, got %d", thStream.ID(), canceledID)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for server cancel")
	}

	ok, err = thStream.Next(&ev)
	if ok || err != nil {
		t.Fatalf("expected (false, nil) after Cancel, got (%v, %v)", ok, err)
	}
}

func TestClientAutoReconnectWithRotatedToken(t *testing.T) {
	srv1 := newMockDaemon(t, "rotated-token-1")
	srv2 := newMockDaemon(t, "rotated-token-2")

	var activeMu sync.Mutex
	active := srv1

	var statesMu sync.Mutex
	var states []State
	reconnectedCh := make(chan struct{}, 2)

	c, err := New(Options{
		Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) {
			activeMu.Lock()
			s := active
			activeMu.Unlock()
			return s.bootstrap(), nil
		},
		InitialBackoff: 30 * time.Millisecond,
		MaxBackoff:     100 * time.Millisecond,
		OnStateChange: func(st State) {
			statesMu.Lock()
			states = append(states, st)
			statesMu.Unlock()
		},
		OnReconnect: func() {
			select {
			case reconnectedCh <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	// ProbeOrReconnect on a healthy connection must NOT reconnect.
	if err := c.ProbeOrReconnect(ctx); err != nil {
		t.Fatalf("ProbeOrReconnect on healthy socket failed: %v", err)
	}
	if srv1.dialCount.Load() != 1 {
		t.Fatalf("expected healthy probe to reuse existing socket (dialCount=1), got %d", srv1.dialCount.Load())
	}

	// Simulate daemon restart with rotated ipc-token on srv2.
	activeMu.Lock()
	active = srv2
	activeMu.Unlock()
	srv1.closeAllConns()
	srv1.srv.Close()

	select {
	case <-reconnectedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for auto-reconnect with rotated token")
	}

	if c.BootstrapConfig().Token != "rotated-token-2" {
		t.Fatalf("expected reloaded token rotated-token-2, got %q", c.BootstrapConfig().Token)
	}

	info, err := c.DaemonInfo(ctx)
	if err != nil {
		t.Fatalf("DaemonInfo after reconnect failed: %v", err)
	}
	if info.PID != 4242 {
		t.Fatalf("unexpected info after reconnect: %+v", info)
	}

	statesMu.Lock()
	gotStates := append([]State(nil), states...)
	statesMu.Unlock()
	hasReconnecting := false
	for _, st := range gotStates {
		if st == StateReconnecting {
			hasReconnecting = true
		}
	}
	if !hasReconnecting {
		t.Fatalf("expected StateReconnecting in state history, got %v", gotStates)
	}
}

// The pause between two dials is an hour here, so only RedialNow ends one.
func TestRedialNow(t *testing.T) {
	srv := newMockDaemon(t, "token")
	refused := errors.New("made-up reason")
	began, result := make(chan struct{}), make(chan error)
	var gated atomic.Bool
	c, err := New(Options{
		Bootstrap: func(ctx context.Context) (protocol.BootstrapConfig, error) {
			if !gated.Load() {
				return srv.bootstrap(), nil
			}
			select {
			case began <- struct{}{}:
			case <-ctx.Done():
				return protocol.BootstrapConfig{}, ctx.Err()
			}
			select {
			case err := <-result:
				return srv.bootstrap(), err
			case <-ctx.Done():
				return protocol.BootstrapConfig{}, ctx.Err()
			}
		},
		InitialBackoff: time.Hour, MaxBackoff: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := c.RedialNow(ctx); !errors.Is(err, ErrNotConnected) {
		t.Errorf("without a connection before: %v", err)
	}
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.RedialNow(ctx); err != nil {
		t.Errorf("while it is connected: %v", err)
	}
	dial := func(what string) {
		t.Helper()
		select {
		case <-began:
		case <-ctx.Done():
			t.Fatal("no dial ", what)
		}
	}
	end := func(err error) {
		t.Helper()
		select {
		case result <- err:
		case <-ctx.Done():
			t.Fatal("the dial is gone")
		}
	}
	redial := func(ctx context.Context) chan error {
		done := make(chan error, 1)
		go func() { done <- c.RedialNow(ctx) }()
		return done
	}
	asked := func(n int) {
		t.Helper()
		for waiting := 0; waiting != n; time.Sleep(time.Millisecond) {
			if ctx.Err() != nil {
				t.Fatal("nobody waits")
			}
			c.connMu.Lock()
			waiting = len(c.redialed)
			c.connMu.Unlock()
		}
	}

	if _, err := c.DaemonInfo(ctx); err != nil { // The server has the connection by now.
		t.Fatal(err)
	}
	gated.Store(true)
	srv.closeAllConns()
	dial("after the loss")
	// One that asks while a dial runs hears of the next one if that fails.
	first := redial(ctx)
	asked(1)
	end(errors.New("from before"))
	dial("without the pause")
	gone, leave := context.WithCancel(ctx)
	second := redial(gone)
	asked(1)
	leave()
	if err := <-second; !errors.Is(err, context.Canceled) {
		t.Errorf("one that left got %v", err)
	}
	end(refused)
	if err := <-first; !errors.Is(err, refused) {
		t.Errorf("the reason is %v", err)
	}
	dial("for the one that left") // It had asked for it.
	third := redial(ctx)
	asked(1)
	end(nil)
	if err := <-third; err != nil || c.State() != StateConnected {
		t.Errorf("the running dial succeeded, but %v, %s", err, c.State())
	}
}

// Whoever hears of a lost connection can wait for the next one, however long the
// supervisor takes. Here it stops between ending the connection and saying so.
func TestLostConnectionIsNotConnected(t *testing.T) {
	for name, end := range map[string]func(*Client, *mockDaemon){
		"closed by the daemon": func(_ *Client, srv *mockDaemon) { srv.closeAllConns() },
		"given up here": func(c *Client, _ *mockDaemon) {
			c.connMu.Lock()
			defer c.connMu.Unlock()
			c.outbox.cancel()
			if c.stateLocked() != StateReconnecting {
				t.Errorf("given up, but %s", c.stateLocked())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newMockDaemon(t, "token")
			lost, goOn := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(goOn) })
			c, err := New(Options{
				Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) { return srv.bootstrap(), nil },
				Unreached: func(err error, _ bool) error {
					if errors.Is(err, ErrConnectionLost) {
						close(lost)
						<-goOn
					}
					return err
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			defer release()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			if err := c.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := c.DaemonInfo(ctx); err != nil { // The server has the connection by now.
				t.Fatal(err)
			}
			end(c, srv)
			select {
			case <-lost:
			case <-ctx.Done():
				t.Fatal("the loss wasn't noticed")
			}
			if s := c.State(); s != StateReconnecting {
				t.Errorf("the connection ended, but the state is %s", s)
			}
			connected, redialed := make(chan error, 1), make(chan error, 1)
			go func() { connected <- c.Connect(ctx) }()
			go func() { redialed <- c.RedialNow(ctx) }()
			for waits := false; !waits; {
				select {
				case err := <-redialed:
					t.Fatalf("RedialNow didn't wait: %v", err)
				case <-time.After(time.Millisecond):
				}
				c.connMu.Lock()
				waits = len(c.redialed) > 0
				c.connMu.Unlock()
			}
			select {
			case err := <-connected:
				t.Fatalf("Connect didn't wait: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			release()
			if err := <-redialed; err != nil {
				t.Errorf("RedialNow: %v", err)
			}
			if err := <-connected; err != nil {
				t.Errorf("Connect: %v", err)
			}
			if _, err := c.DaemonInfo(ctx); err != nil {
				t.Errorf("the next call: %v", err)
			}
		})
	}
}

// The new connection breaks before those who wait for one hear of it: one who came
// before the dial, and one who came after.
func TestRedialNowSkipsABrokenConnection(t *testing.T) {
	srv := newMockDaemon(t, "token")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var c *Client
	redialed := make(chan error, 2)
	waiting := func() int {
		c.connMu.Lock()
		defer c.connMu.Unlock()
		return len(c.redialed)
	}
	wait := func() {
		n := waiting()
		go func() { redialed <- c.RedialNow(ctx) }()
		for waiting() == n && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
	}
	connected, lost, still := 0, 0, 0
	c, err := New(Options{
		Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) { return srv.bootstrap(), nil },
		OnStateChange: func(st State) {
			switch st {
			case StateReconnecting:
				if lost++; lost == 1 {
					wait()
				} else if lost == 2 {
					still = waiting()
				}
			case StateConnected:
				if connected++; connected == 2 {
					c.connMu.Lock()
					c.outbox.cancel()
					c.connMu.Unlock()
					wait()
				}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DaemonInfo(ctx); err != nil { // The server has the connection by now.
		t.Fatal(err)
	}
	srv.closeAllConns()
	for range 2 {
		if err := <-redialed; err != nil {
			t.Errorf("RedialNow: %v", err)
		}
	}
	if _, err := c.DaemonInfo(ctx); err != nil {
		t.Errorf("the next call: %v", err)
	}
	if err := c.Close(); err != nil { // Nothing changes the numbers any more.
		t.Error(err)
	}
	if still != 2 {
		t.Errorf("after the broken connection %d still waited, want 2", still)
	}
}

func TestClientAttachmentsHTTP(t *testing.T) {
	srv := newMockDaemon(t, "token-att")
	c, err := New(Options{Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) {
		return srv.bootstrap(), nil
	}})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	payload := []byte("hello attachment bytes")
	att, err := c.UploadAttachment(ctx, "th-99", "notes.txt", "text/plain", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("UploadAttachment failed: %v", err)
	}
	if att.ID != "att-1" || att.Filename != "notes.txt" || att.ThreadID != "th-99" || att.Size != int64(len(payload)) {
		t.Fatalf("unexpected uploaded attachment: %+v", att)
	}

	rc, ct, err := c.DownloadAttachment(ctx, att.ID)
	if err != nil {
		t.Fatalf("DownloadAttachment failed: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll attachment failed: %v", err)
	}
	if string(got) != string(payload) || !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("unexpected download: body=%q ct=%q", string(got), ct)
	}
}

func TestTerminalConnReadWriteResizeAndDetach(t *testing.T) {
	srv := newMockDaemon(t, "token-term")
	srv.streamItems = []protocol.TerminalEvent{
		{
			TerminalID: "term-1",
			Seq:        1,
			Kind:       protocol.TerminalEventData,
			DataBase64: base64.StdEncoding.EncodeToString([]byte("hello ")),
		},
		{
			TerminalID: "term-1",
			Seq:        2,
			Kind:       protocol.TerminalEventData,
			DataBase64: base64.StdEncoding.EncodeToString([]byte("world!\n")),
		},
	}

	c, err := New(Options{Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) {
		return srv.bootstrap(), nil
	}})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	tc, err := c.OpenTerminalConn(ctx, TerminalConnOptions{
		TerminalID: "term-1",
		ClientID:   "viewer-a",
		Cols:       80,
		Rows:       24,
		AckBatch:   2,
	})
	if err != nil {
		t.Fatalf("OpenTerminalConn failed: %v", err)
	}

	// Read with tiny 4-byte buffer to exercise pendingBuf spillover and ACK batching.
	var received bytes.Buffer
	buf := make([]byte, 4)
	for received.Len() < len("hello world!\n") {
		n, err := tc.Read(buf)
		if err != nil {
			t.Fatalf("TerminalConn.Read failed: %v", err)
		}
		received.Write(buf[:n])
	}
	if received.String() != "hello world!\n" {
		t.Fatalf("unexpected terminal output: %q", received.String())
	}
	if tc.LastSeq() != 2 {
		t.Fatalf("expected LastSeq=2, got %d", tc.LastSeq())
	}

	select {
	case ack := <-srv.ackCh:
		if ack.Ack != 2 {
			t.Fatalf("expected credit ACK=2, got %d", ack.Ack)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for TerminalConn credit ACK")
	}

	// Write > 64 KiB payload to verify chunking and monotonic InputSeq ordering.
	bigInput := bytes.Repeat([]byte("A"), maxTerminalWriteChunk+17)
	n, err := tc.Write(bigInput)
	if err != nil || n != len(bigInput) {
		t.Fatalf("TerminalConn.Write failed: n=%d err=%v", n, err)
	}

	if err := tc.Resize(120, 40); err != nil {
		t.Fatalf("TerminalConn.Resize failed: %v", err)
	}

	srv.mu.Lock()
	if len(srv.writes) != 2 {
		srv.mu.Unlock()
		t.Fatalf("expected 2 chunked writes, got %d", len(srv.writes))
	}
	if srv.writes[0].InputSeq != 1 || srv.writes[1].InputSeq != 2 || srv.writes[0].ClientID != "viewer-a" {
		srv.mu.Unlock()
		t.Fatalf("unexpected write metadata: %+v", srv.writes)
	}
	d1, _ := base64.StdEncoding.DecodeString(srv.writes[0].DataBase64)
	d2, _ := base64.StdEncoding.DecodeString(srv.writes[1].DataBase64)
	if len(d1) != maxTerminalWriteChunk || len(d2) != 17 {
		srv.mu.Unlock()
		t.Fatalf("unexpected chunk sizes: %d, %d", len(d1), len(d2))
	}
	if len(srv.resizes) != 1 || srv.resizes[0].Cols != 120 || srv.resizes[0].Rows != 40 {
		srv.mu.Unlock()
		t.Fatalf("unexpected resizes: %+v", srv.resizes)
	}
	srv.mu.Unlock()

	// Close detaches without calling terminal.close.
	if err := tc.Close(); err != nil {
		t.Fatalf("TerminalConn.Close failed: %v", err)
	}
	select {
	case <-srv.cancelCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected Close to send stream cancel (detach)")
	}
	srv.mu.Lock()
	closedCount := len(srv.termClosedIDs)
	srv.mu.Unlock()
	if closedCount != 0 {
		t.Fatalf("TerminalConn.Close must detach, not call terminal.close (called %d times)", closedCount)
	}

	// Verify TerminalEventExit yields clean io.EOF + ExitCode().
	srv.mu.Lock()
	srv.streamItems = []protocol.TerminalEvent{
		{
			TerminalID: "term-1",
			Seq:        1,
			Kind:       protocol.TerminalEventData,
			DataBase64: base64.StdEncoding.EncodeToString([]byte("bye")),
		},
	}
	srv.sendExitEvent = true
	srv.exitCode = 7
	srv.mu.Unlock()

	tc2, err := c.OpenTerminalConn(ctx, TerminalConnOptions{TerminalID: "term-1"})
	if err != nil {
		t.Fatalf("second OpenTerminalConn failed: %v", err)
	}
	defer tc2.Close()

	all, err := io.ReadAll(tc2)
	if err != nil {
		t.Fatalf("ReadAll on exiting TerminalConn failed: %v", err)
	}
	if string(all) != "bye" {
		t.Fatalf("expected 'bye', got %q", string(all))
	}
	code, ok := tc2.ExitCode()
	if !ok || code != 7 {
		t.Fatalf("expected exit code 7 (ok=true), got %d (ok=%v)", code, ok)
	}
}

func TestClientTokenHeaderAndExtraHeaders(t *testing.T) {
	var (
		mu             sync.Mutex
		wsHeaders      http.Header
		uploadHeaders  http.Header
		downloadHeader http.Header
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		wsHeaders = r.Header.Clone()
		mu.Unlock()
		if r.Header.Get("X-Nova-Token") != "nova-remote-secret" {
			http.Error(w, "missing X-Nova-Token", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer edge-proxy-token" {
			http.Error(w, "missing edge Authorization", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Proxy-Preview-Token") != "preview-123" {
			http.Error(w, "missing preview header", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var req protocol.Request
			if err := json.Unmarshal(bytes.TrimSpace(data), &req); err != nil {
				continue
			}
			resp, _ := protocol.NewOKResponse(req.ID, protocol.HostListResult{
				Hosts: []protocol.Host{{ID: "h1", Name: "Sandbox", Kind: protocol.HostKindSandbox}},
			})
			raw, _ := json.Marshal(resp)
			_ = conn.Write(ctx, websocket.MessageText, append(raw, '\n'))
		}
	})
	mux.HandleFunc("/api/attachments", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		uploadHeaders = r.Header.Clone()
		mu.Unlock()
		if r.Header.Get("X-Nova-Token") != "nova-remote-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.Attachment{ID: "att-x", Filename: "a.txt", Size: 2})
	})
	mux.HandleFunc("/api/attachments/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		downloadHeader = r.Header.Clone()
		mu.Unlock()
		if r.Header.Get("X-Nova-Token") != "nova-remote-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("hi"))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	c, err := New(Options{
		StaticConfig: &protocol.BootstrapConfig{
			HTTPURL: srv.URL,
			WSURL:   wsURL,
			Token:   "nova-remote-secret",
		},
		TokenHeader: "X-Nova-Token",
		ExtraHeaders: map[string]string{
			"Authorization":           "Bearer edge-proxy-token",
			"X-Proxy-Preview-Token": "preview-123",
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect with X-Nova-Token + ExtraHeaders failed: %v", err)
	}
	hosts, err := c.HostList(ctx, protocol.HostListParams{})
	if err != nil || len(hosts.Hosts) != 1 || hosts.Hosts[0].ID != "h1" {
		t.Fatalf("HostList = (%+v, %v)", hosts, err)
	}

	att, err := c.UploadAttachment(ctx, "thr-1", "a.txt", "text/plain", strings.NewReader("hi"))
	if err != nil || att.ID != "att-x" {
		t.Fatalf("UploadAttachment = (%+v, %v)", att, err)
	}
	rc, _, err := c.DownloadAttachment(ctx, "att-x")
	if err != nil {
		t.Fatalf("DownloadAttachment: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "hi" {
		t.Fatalf("DownloadAttachment body = %q, want hi", string(body))
	}

	mu.Lock()
	defer mu.Unlock()
	for name, h := range map[string]http.Header{
		"ws":       wsHeaders,
		"upload":   uploadHeaders,
		"download": downloadHeader,
	} {
		if h.Get("X-Nova-Token") != "nova-remote-secret" {
			t.Fatalf("%s missing X-Nova-Token: %v", name, h)
		}
		if h.Get("Authorization") != "Bearer edge-proxy-token" {
			t.Fatalf("%s missing edge Authorization: %v", name, h)
		}
		if h.Get("X-Proxy-Preview-Token") != "preview-123" {
			t.Fatalf("%s missing X-Proxy-Preview-Token: %v", name, h)
		}
	}
}

func TestClientCloseConcurrentWithActiveStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()

		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			for _, line := range bytes.Split(data, []byte("\n")) {
				line = bytes.TrimSpace(line)
				if len(line) == 0 {
					continue
				}
				var req protocol.Request
				if err := json.Unmarshal(line, &req); err != nil || req.Cancel || req.Ack > 0 {
					continue
				}
				if req.Method == protocol.MethodSubscribeEvents {
					go func(id uint64) {
						var seq int64
						for {
							var batch bytes.Buffer
							for i := 0; i < 64; i++ {
								seq++
								frame, _ := protocol.NewStreamItem(id, protocol.RealtimeEvent{
									Type: protocol.RealtimeHint,
									Hint: &protocol.HintEvent{
										Seq:   seq,
										Table: protocol.TableThreads,
										Op:    protocol.HintUpdate,
									},
								})
								raw, _ := json.Marshal(frame)
								batch.Write(raw)
								batch.WriteByte('\n')
							}
							if err := conn.Write(ctx, websocket.MessageText, batch.Bytes()); err != nil {
								return
							}
						}
					}(req.ID)
				}
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	for iter := 0; iter < 20; iter++ {
		c, err := New(Options{
			StaticConfig: &protocol.BootstrapConfig{
				HTTPURL: srv.URL,
				WSURL:   wsURL,
			},
		})
		if err != nil {
			t.Fatalf("iter %d: New: %v", iter, err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := c.Connect(ctx); err != nil {
			cancel()
			t.Fatalf("iter %d: Connect: %v", iter, err)
		}

		stream, err := c.Subscribe(ctx, protocol.MethodSubscribeEvents, nil)
		if err != nil {
			cancel()
			_ = c.Close()
			t.Fatalf("iter %d: Subscribe: %v", iter, err)
		}

		firstItem := make(chan struct{})
		readerDone := make(chan struct{})
		go func() {
			defer close(readerDone)
			var once sync.Once
			for {
				var ev protocol.RealtimeEvent
				ok, _ := stream.Next(&ev)
				if !ok {
					return
				}
				once.Do(func() { close(firstItem) })
			}
		}()

		select {
		case <-firstItem:
		case <-ctx.Done():
			cancel()
			_ = c.Close()
			t.Fatalf("iter %d: timed out waiting for first stream item", iter)
		}

		closeDone := make(chan error, 1)
		go func() {
			closeDone <- c.Close()
		}()

		select {
		case err := <-closeDone:
			if err != nil {
				cancel()
				t.Fatalf("iter %d: Close returned %v", iter, err)
			}
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatalf("iter %d: Client.Close timed out (possible deadlock)", iter)
		}

		select {
		case <-readerDone:
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatalf("iter %d: stream reader did not exit after Client.Close", iter)
		}
		cancel()
	}
}

func TestClientReplyActionMethods(t *testing.T) {
	srv := newMockDaemon(t, "token-v1")
	c, err := New(Options{Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) {
		return srv.bootstrap(), nil
	}})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	created, err := c.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: "thr_1", MessageID: "msg_1", RunID: "run_1",
		Actions: []protocol.ReplyActionInput{
			{Label: "Fix it", Prompt: "fix the bug", Target: protocol.ReplyActionTargetThread},
			{Label: "Test it", Prompt: "run tests", Target: protocol.ReplyActionTargetSubagent},
		},
	})
	if err != nil {
		t.Fatalf("ReplyActionCreate: %v", err)
	}
	if len(created.Actions) != 2 || created.Actions[1].Label != "Test it" || created.Actions[1].Target != protocol.ReplyActionTargetSubagent ||
		created.Actions[0].MessageID != "msg_1" || created.Actions[0].RunID != "run_1" || created.Actions[0].State != protocol.ReplyActionStateReady {
		t.Fatalf("unexpected create result: %+v", created)
	}

	listed, err := c.ReplyActionList(ctx, protocol.ReplyActionListParams{ThreadID: "thr_1", MessageID: "msg_1"})
	if err != nil {
		t.Fatalf("ReplyActionList: %v", err)
	}
	if len(listed.Actions) != 1 || listed.Actions[0].ID != "act_listed" || listed.Actions[0].ThreadID != "thr_1" || listed.Actions[0].MessageID != "msg_1" {
		t.Fatalf("unexpected list result: %+v", listed)
	}

	pressed, err := c.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ThreadID: "thr_1", ActionID: "act_7"})
	if err != nil {
		t.Fatalf("ReplyActionPress: %v", err)
	}
	if pressed.Action.ID != "act_7" || pressed.Action.State != protocol.ReplyActionStateStarted ||
		pressed.Action.StartedThreadID != "thr_started" || pressed.Thread == nil || pressed.Thread.ID != "thr_started" || !pressed.AlreadyStarted {
		t.Fatalf("unexpected press result: %+v", pressed)
	}
}
