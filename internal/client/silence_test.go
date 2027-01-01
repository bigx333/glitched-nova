package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/protocol"
)

// silentFor connects to a daemon that does on the first connection what serve says, and
// returns how often the client gave it up.
func silentFor(t *testing.T, limit time.Duration, serve func(ctx context.Context, conn *websocket.Conn)) (*Client, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var silent, dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(-1)
		if dials.Add(1) == 1 {
			serve(r.Context(), conn)
		}
		answerAll(r.Context(), conn, 0)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Options{
		StaticConfig:   &protocol.BootstrapConfig{HTTPURL: srv.URL, WSURL: "ws" + strings.TrimPrefix(srv.URL, "http")},
		InitialBackoff: 10 * time.Millisecond, SilenceLimit: limit, OnSilent: func() { silent.Add(1) },
	})
	if err == nil {
		err = c.Connect(t.Context())
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, &silent, &dials
}

// answerAll answers each request after a while.
func answerAll(ctx context.Context, conn *websocket.Conn, after time.Duration) {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var req protocol.Request
		if json.Unmarshal(data, &req) != nil || req.Method == "" {
			continue
		}
		time.Sleep(after)
		raw, _ := json.Marshal(protocol.Response{ID: req.ID, OK: json.RawMessage(`{}`)})
		if conn.Write(ctx, websocket.MessageText, raw) != nil {
			return
		}
	}
}

// The daemon hangs, and its connection stays open.
func TestASilentDaemonIsNoticed(t *testing.T) {
	t.Parallel()
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	c, silent, dials := silentFor(t, 300*time.Millisecond, func(context.Context, *websocket.Conn) { <-hang })
	err := within(t, "a call", func() error { return c.Call(context.Background(), "test", nil, nil) })
	if !ConnectionLost(err) {
		t.Errorf("a call: %v", err)
	}
	if err := within(t, "the next connection", func() error { return c.RedialNow(t.Context()) }); err != nil {
		t.Error(err)
	}
	if err := c.Call(t.Context(), "test", nil, nil); err != nil || silent.Load() != 1 || dials.Load() != 2 {
		t.Errorf("%v, silent %d times, %d connections", err, silent.Load(), dials.Load())
	}
	time.Sleep(900 * time.Millisecond) // It answers, and nobody uses it.
	if silent.Load() != 1 {
		t.Error("one that is only idle was given up")
	}
}

// What takes long isn't silence.
func TestASlowDaemonIsNotSilent(t *testing.T) {
	t.Parallel()
	const limit = 900 * time.Millisecond
	big := []byte(strings.Repeat("x", 16<<20)) // More than the system's buffers hold.
	for name, tc := range map[string]struct {
		serve func(ctx context.Context, conn *websocket.Conn)
		use   func(t *testing.T, c *Client)
	}{
		"it takes long for each answer": {func(ctx context.Context, conn *websocket.Conn) { answerAll(ctx, conn, limit/3) }, nil},
		"a message comes bit by bit": {func(ctx context.Context, conn *websocket.Conn) {
			w, err := conn.Writer(ctx, websocket.MessageText)
			for range 15 {
				if err == nil {
					_, err = w.Write([]byte(strings.Repeat(" ", 5000)))
				}
				time.Sleep(limit / 5)
			}
			_ = w.Close()
		}, nil},
		"this side takes its items late": {func(ctx context.Context, conn *websocket.Conn) {
			_, data, err := conn.Read(ctx)
			var req protocol.Request
			if err != nil || json.Unmarshal(data, &req) != nil {
				return
			}
			raw, _ := json.Marshal(protocol.Response{ID: req.ID, Item: json.RawMessage(`{}`)})
			for range 2 * defaultStreamBuffer {
				_ = conn.Write(ctx, websocket.MessageText, raw)
			}
		}, func(t *testing.T, c *Client) {
			if _, err := c.Subscribe(t.Context(), protocol.MethodSubscribeEvents, nil); err != nil {
				t.Error(err)
			}
		}},
		"much is on its way to it": {func(context.Context, *websocket.Conn) { time.Sleep(2 * limit) }, func(t *testing.T, c *Client) {
			c.outbox.post(big)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, silent, dials := silentFor(t, limit, tc.serve)
			if tc.use != nil {
				tc.use(t, c)
			}
			time.Sleep(3 * limit)
			if silent.Load() != 0 || dials.Load() != 1 {
				t.Errorf("given up %d times, %d connections", silent.Load(), dials.Load())
			}
		})
	}
}
