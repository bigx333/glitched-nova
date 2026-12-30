package hosts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// sendProxy stands before a novad. onSend answers a message in its place, unless
// it returns nil. The first lost answers to messages end the connection instead.
type sendProxy struct {
	onSend    func(id uint64) *protocol.Response
	onArchive func() // before an archiving goes on
	lost      atomic.Int32
	sends     atomic.Int32
}

func (p *sendProxy) start(t *testing.T, novad *server.Server) string {
	t.Helper()
	target, err := url.Parse(novad.URL())
	if err != nil {
		t.Fatal(err)
	}
	plain := httputil.NewSingleHostReverseProxy(target)
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "" {
			plain.ServeHTTP(w, r)
			return
		}
		header := http.Header{}
		for k, v := range r.Header {
			if !strings.HasPrefix(k, "Sec-") && k != "Connection" && k != "Upgrade" {
				header[k] = v
			}
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		back, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(novad.URL(), "http")+r.URL.RequestURI(), &websocket.DialOptions{HTTPHeader: header, Subprotocols: strings.Split(r.Header.Get("Sec-Websocket-Protocol"), ",")})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer back.CloseNow()
		front, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{back.Subprotocol()}})
		if err != nil {
			return
		}
		defer front.CloseNow()
		front.SetReadLimit(-1)
		back.SetReadLimit(-1)
		var send atomic.Uint64
		go func() {
			defer cancel()
			for {
				kind, data, err := front.Read(ctx)
				if err != nil {
					return
				}
				for line := range bytes.Lines(data) {
					var req protocol.Request
					if json.Unmarshal(line, &req) == nil && req.Method == protocol.MethodMessageSend {
						p.sends.Add(1)
						if p.onSend != nil {
							if res := p.onSend(req.ID); res != nil {
								raw, _ := json.Marshal(res)
								if front.Write(ctx, kind, append(raw, '\n')) != nil {
									return
								}
								continue
							}
						}
						send.Store(req.ID)
					} else if req.Method == protocol.MethodThreadArchive && p.onArchive != nil {
						p.onArchive()
					}
					if back.Write(ctx, kind, line) != nil {
						return
					}
				}
			}
		}()
		for {
			kind, data, err := back.Read(ctx)
			if err != nil {
				return
			}
			for line := range bytes.Lines(data) {
				var res protocol.Response
				if id := send.Load(); id != 0 && json.Unmarshal(line, &res) == nil && res.ID == id && p.lost.Add(-1) >= 0 {
					return
				}
			}
			if front.Write(ctx, kind, data) != nil {
				return
			}
		}
	}))
	t.Cleanup(edge.Close)
	return edge.URL
}

// The old thread is archived only once the conversation is in the new one.
func TestMoveKeepsTheThreadUntilTheConversationArrived(t *testing.T) {
	hosts.ShortConversationWaits(t)
	refuse := func(id uint64) *protocol.Response {
		res := protocol.NewErrorResponse(id, protocol.NewRPCError(protocol.ErrCodeForbidden, "not today", false))
		return &res
	}
	empty := func(id uint64) *protocol.Response {
		res, _ := protocol.NewOKResponse(id, protocol.MessageSendResult{})
		return &res
	}
	var tries atomic.Int32
	refuseAgain := func(id uint64) *protocol.Response {
		if tries.Add(1) == 1 {
			return nil
		}
		return refuse(id)
	}
	broken := func(id uint64) *protocol.Response {
		res := protocol.NewErrorResponse(id, protocol.NewRPCError(protocol.ErrCodeInternal, "disk is full", false))
		return &res
	}
	withhold := func(id uint64) *protocol.Response {
		res, _ := protocol.NewOKResponse(id, protocol.MessageSendResult{Queued: &protocol.QueuedMessage{ID: "q"}})
		return &res
	}
	for name, c := range map[string]struct {
		onSend       func(uint64) *protocol.Response
		lost         int32
		says         string
		there, sends int // new threads, and messages sent to that machine
		arrived      int // messages with the conversation there
	}{
		"it arrives":           {there: 1, sends: 1, arrived: 1},
		"refused":              {onSend: refuse, says: `The new one is now called "Empty: Feature", and you can archive it: forbidden: not today`, there: 1, sends: 1},
		"fails there":          {onSend: broken, says: "it isn't known whether the conversation arrived (internal: disk is full)", there: 1, sends: 3},
		"held back":            {onSend: withhold, says: "hasn't put it in the new thread yet", there: 1, sends: 1},
		"one answer is lost":   {lost: 1, there: 1, sends: 2, arrived: 1},
		"empty answer":         {onSend: empty, says: "it isn't known whether the conversation arrived (the answer was empty)", there: 1, sends: 3},
		"lost, then refused":   {onSend: refuseAgain, lost: 1, says: "it isn't known whether the conversation arrived (forbidden: not today)", there: 1, sends: 2, arrived: 1},
		"every answer is lost": {lost: 99, says: "it isn't known whether the conversation arrived", there: 1, sends: 3, arrived: 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMoveEnv(t)
			if _, err := e.hub.Store().CreateMessage(t.Context(), protocol.Message{ThreadID: e.thread.ID, Role: protocol.RoleUser, Status: "complete", Text: "paint it teal"}); err != nil {
				t.Fatal(err)
			}
			proxy := &sendProxy{onSend: c.onSend}
			proxy.lost.Store(c.lost)
			edge := proxy.start(t, e.peer)
			h, err := e.cli.HostAdd(t.Context(), protocol.HostAddParams{Name: "Edge", Transport: protocol.HostTransportDirect, HTTPURL: edge, WSURL: "ws" + strings.TrimPrefix(edge, "http") + "/ws", Token: e.peer.Tokens().Full})
			if err != nil {
				t.Fatal(err)
			}
			res, err := e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: e.thread.ID, TargetHostID: h.ID, TargetProjectID: e.target.ID, ArchiveSource: true})
			if c.says == "" && (err != nil || len(res.Warnings) > 0) || c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "the old thread stays active")) {
				t.Errorf("moved: %q, %v", res.Warnings, err)
			}
			var rpcErr *protocol.RPCError
			if c.says != "" && (!errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeConflict) {
				t.Errorf("a Captain that is there would be forgotten: %v", err)
			}
			if old, err := e.hub.Store().GetThread(t.Context(), e.thread.ID); err != nil || old.Archived != (c.says == "") {
				t.Errorf("the old thread is archived: %v, %v", old.Archived, err)
			}
			there, err := e.peer.Store().ListThreads(t.Context(), protocol.ThreadListParams{})
			if err != nil || len(there.Threads) != c.there || int(proxy.sends.Load()) != c.sends {
				t.Fatalf("%d new threads after %d sends, %v", len(there.Threads), proxy.sends.Load(), err)
			}
			arrived := 0
			for _, th := range there.Threads {
				msgs, err := e.peer.Store().ListMessages(t.Context(), protocol.MessageListParams{ThreadID: th.ID})
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range msgs.Messages {
					if m.Role == protocol.RoleUser && strings.Contains(m.Text, "paint it teal") {
						arrived++
					}
				}
			}
			if arrived != c.arrived {
				t.Errorf("the conversation arrived %d times", arrived)
			}
		})
	}
}

// A move to the hub itself copies the messages, which can fail too.
func TestMoveHereKeepsTheThreadIfACopyFails(t *testing.T) {
	e := newMoveEnv(t)
	ctx := t.Context()
	if _, err := e.cli.HostConnect(ctx, e.peer.HostID()); err != nil {
		t.Fatal(err)
	}
	away, err := e.peer.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Away", ProviderID: "mock", ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.peer.Store().CreateMessage(ctx, protocol.Message{ThreadID: away.ID, Role: protocol.RoleUser, Status: "complete", Text: "keep me"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER no_copy BEFORE INSERT ON messages WHEN NEW.text = 'keep me' BEGIN SELECT RAISE(ABORT, 'disk is full'); END`}}); err != nil {
		t.Fatal(err)
	}
	_, err = e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: away.ID, TargetHostID: "local", WorktreeMode: "scratch", ArchiveSource: true})
	if err == nil || !strings.Contains(err.Error(), `The new one is now called "Incomplete: Away"`) {
		t.Errorf("moved: %v", err)
	}
	if old, err := e.peer.Store().GetThread(ctx, away.ID); err != nil || old.Archived {
		t.Errorf("the old thread: %+v, %v", old, err)
	}
	here, err := e.hub.Store().ListThreads(ctx, protocol.ThreadListParams{})
	if err != nil || len(here.Threads) != 2 {
		t.Errorf("threads here: %+v, %v", here.Threads, err)
	}
}

// What the user writes in the old thread during the move doesn't go along.
func TestMoveKeepsAThreadThatGotAMessageMeanwhile(t *testing.T) {
	e := newMoveEnv(t)
	proxy := &sendProxy{onSend: func(uint64) *protocol.Response {
		if _, err := e.hub.Store().CreateMessage(context.Background(), protocol.Message{ThreadID: e.thread.ID, Role: protocol.RoleUser, Status: "complete", Text: "one more thing"}); err != nil {
			t.Error(err)
		}
		return nil
	}}
	edge := proxy.start(t, e.peer)
	h, err := e.cli.HostAdd(t.Context(), protocol.HostAddParams{Name: "Edge", Transport: protocol.HostTransportDirect, HTTPURL: edge, WSURL: "ws" + strings.TrimPrefix(edge, "http") + "/ws", Token: e.peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: e.thread.ID, TargetHostID: h.ID, TargetProjectID: e.target.ID, ArchiveSource: true})
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "the old thread stays active") {
		t.Errorf("moved: %q, %v", res.Warnings, err)
	}
	if old, err := e.hub.Store().GetThread(t.Context(), e.thread.ID); err != nil || old.Archived {
		t.Errorf("the old thread is archived: %v, %v", old.Archived, err)
	}
}

func TestFailedMoveKeepsTheNewNameOfTheThread(t *testing.T) {
	e := newMoveEnv(t)
	proxy := &sendProxy{onSend: func(id uint64) *protocol.Response {
		there, err := e.peer.Store().ListThreads(context.Background(), protocol.ThreadListParams{})
		if err != nil || len(there.Threads) != 1 {
			t.Errorf("threads there: %+v, %v", there.Threads, err)
			return nil
		}
		mine := "My name"
		if _, err := e.peer.Store().UpdateThread(context.Background(), protocol.ThreadUpdateParams{ID: there.Threads[0].ID, Title: &mine}); err != nil {
			t.Error(err)
		}
		res := protocol.NewErrorResponse(id, protocol.NewRPCError(protocol.ErrCodeForbidden, "not today", false))
		return &res
	}}
	edge := proxy.start(t, e.peer)
	h, err := e.cli.HostAdd(t.Context(), protocol.HostAddParams{Name: "Edge", Transport: protocol.HostTransportDirect, HTTPURL: edge, WSURL: "ws" + strings.TrimPrefix(edge, "http") + "/ws", Token: e.peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: e.thread.ID, TargetHostID: h.ID, TargetProjectID: e.target.ID, ArchiveSource: true}); err == nil || !strings.Contains(err.Error(), `"Empty: My name"`) {
		t.Errorf("moved: %v", err)
	}
	there, err := e.peer.Store().ListThreads(t.Context(), protocol.ThreadListParams{})
	if err != nil || len(there.Threads) != 1 || there.Threads[0].Title != "Empty: My name" {
		t.Errorf("threads there: %+v, %v", there.Threads, err)
	}
}

// addEdge pairs the peer with the hub again, through the proxy.
func (e *moveEnv) addEdge(t *testing.T, proxy *sendProxy) string {
	t.Helper()
	edge := proxy.start(t, e.peer)
	h, err := e.cli.HostAdd(t.Context(), protocol.HostAddParams{Name: "Edge", Transport: protocol.HostTransportDirect, HTTPURL: edge, WSURL: "ws" + strings.TrimPrefix(edge, "http") + "/ws", Token: e.peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	return h.ID
}

func TestOneMoveAtATime(t *testing.T) {
	e := newMoveEnv(t)
	arrived, goOn := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	edge := e.addEdge(t, &sendProxy{onSend: func(id uint64) *protocol.Response {
		if sends.Add(1) == 1 {
			close(arrived)
			<-goOn
		}
		res := protocol.NewErrorResponse(id, protocol.NewRPCError(protocol.ErrCodeForbidden, "not today", false))
		return &res
	}})
	move := protocol.ThreadMoveHostParams{ThreadID: e.thread.ID, TargetHostID: edge, TargetProjectID: e.target.ID, ArchiveSource: true}
	first := make(chan error, 1)
	go func() {
		first <- e.cli.Call(t.Context(), protocol.MethodThreadMoveHost, move, nil)
	}()
	release := sync.OnceFunc(func() { close(goOn) })
	defer release()
	select {
	case <-arrived:
	case err := <-first:
		t.Fatalf("the first move ended early: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the first move doesn't get to its message")
	}
	soon, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := e.cli.Call(soon, protocol.MethodThreadMoveHost, move, nil)
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeConflict || rpcErr.Message != "This thread is already being moved to Edge." {
		t.Errorf("the second move: %v", err)
	}
	if there, err := e.peer.Store().ListThreads(t.Context(), protocol.ThreadListParams{}); err != nil || len(there.Threads) != 1 {
		t.Errorf("%d new threads, %v", len(there.Threads), err)
	}
	release()
	if err := <-first; err == nil || !strings.Contains(err.Error(), "not today") {
		t.Errorf("the first move: %v", err)
	}
	// It has ended, though it failed.
	if _, err := e.hubMove(t, move); err == nil || !strings.Contains(err.Error(), "not today") {
		t.Errorf("a move after it: %v", err)
	}
}

// A message that comes to the old thread after the last look at it stops the
// archiving, on the machine that has the thread.
func TestMoveKeepsAThreadThatGotAMessageAtTheEnd(t *testing.T) {
	for name, late := range map[string]bool{"nothing came": false, "a message came": true, "the hub keeps one": true} {
		t.Run(name, func(t *testing.T) {
			e := newMoveEnv(t)
			ctx := t.Context()
			away, err := e.peer.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Away", ProviderID: "mock", ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			var archived atomic.Bool
			edge := e.addEdge(t, &sendProxy{onArchive: func() {
				archived.Store(true)
				if name == "a message came" {
					say(t, e.peer.Store(), away.ID, "one more thing")
				}
			}})
			if _, err := e.cli.HostConnect(ctx, edge); err != nil {
				t.Fatal(err)
			}
			if name == "the hub keeps one" {
				archived.Store(true) // It doesn't even ask.
				if err := e.hub.Store().AddWaitingMessage(ctx, store.WaitingMessage{HostID: edge, Params: protocol.MessageSendParams{CommandID: "w", ThreadID: away.ID, Text: "later"}, Shown: protocol.QueuedMessage{ID: "w", ThreadID: away.ID, Text: "later"}}); err != nil {
					t.Fatal(err)
				}
			}
			res, err := e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: away.ID, TargetHostID: "local", WorktreeMode: "scratch", ArchiveSource: true})
			if err != nil || !archived.Load() || late != (len(res.Warnings) == 1 && strings.Contains(res.Warnings[0], "the old thread stays active")) {
				t.Errorf("moved: %q, %v; asked to archive: %v", res.Warnings, err, archived.Load())
			}
			if old, err := e.peer.Store().GetThread(ctx, away.ID); err != nil || old.Archived == late {
				t.Errorf("the old thread is archived: %v, %v", old.Archived, err)
			}
		})
	}
}

// A thread with something to do isn't archived either.
func TestArchiveIfLast(t *testing.T) {
	e := newMoveEnv(t)
	st, ctx := e.hub.Store(), t.Context()
	for name, c := range map[string]struct {
		change func(id string) error
		last   string
		want   bool
	}{
		"nothing came": {want: true},
		"a message": {change: func(id string) error {
			_, err := st.CreateMessage(ctx, protocol.Message{ThreadID: id, Role: protocol.RoleUser, Text: "wait"})
			return err
		}},
		"a queued message": {change: func(id string) error {
			_, err := st.EnqueueMessage(ctx, protocol.QueuedMessage{ThreadID: id, Text: "then this"})
			return err
		}},
		"a turn": {change: func(id string) error {
			return st.UpdateThreadRuntimeState(ctx, id, protocol.ThreadStatusWorking, "run", false)
		}},
		"another last message": {last: "msg"},
	} {
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: name, ProviderID: "mock", ModelID: "mock-fast"})
		if err == nil && c.change != nil {
			err = c.change(th.ID)
		}
		if err != nil {
			t.Fatal(name, err)
		}
		_, err = e.cli.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: th.ID, Value: true, IfLastMessage: &c.last})
		if now, gerr := st.GetThread(ctx, th.ID); gerr != nil || now.Archived != c.want || (err == nil) != c.want {
			t.Errorf("%s: archived %v, %v, %v", name, now.Archived, err, gerr)
		}
	}
	// A stop that hangs may have the lock.
	unlock, err := e.hub.Engine().LockThread(ctx, e.thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	soon, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := e.hub.Engine().ArchiveIfLast(soon, e.thread.ID, "", true); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("while the thread is locked: %v", err)
	}
	unlock()
	if err := e.hub.Engine().ArchiveIfLast(ctx, e.thread.ID, "", true); err != nil {
		t.Errorf("after it: %v", err)
	}
}
