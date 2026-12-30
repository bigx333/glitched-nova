package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/protocol"
)

func makeResponse(t *testing.T, id uint64, payloadSize int) protocol.Response {
	t.Helper()
	val := strings.Repeat("x", payloadSize)
	resp, err := protocol.NewOKResponse(id, map[string]string{"data": val})
	if err != nil {
		t.Fatalf("NewOKResponse: %v", err)
	}
	return resp
}

func decodeRespID(t *testing.T, raw []byte) uint64 {
	t.Helper()
	var resp protocol.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return resp.ID
}

func waitForQueuedWrites(t *testing.T, c *wsConn, wantHigh, wantBulk int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.writeMu.Lock()
		h, b := len(c.writeHigh), len(c.writeBulk)
		c.writeMu.Unlock()
		if h == wantHigh && b == wantBulk {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.writeMu.Lock()
	h, b := len(c.writeHigh), len(c.writeBulk)
	c.writeMu.Unlock()
	t.Fatalf("timed out waiting for queued writes: got high=%d bulk=%d, want high=%d bulk=%d", h, b, wantHigh, wantBulk)
}

func TestWSConnPrioritizesSmallResponsesOverQueuedBulk(t *testing.T) {
	t.Parallel()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var order []uint64

	c := newWSConn(nil, nil, protocol.ScopeFull)
	c.writeFn = func(_ context.Context, payload []byte) error {
		id := decodeRespID(t, payload)
		mu.Lock()
		order = append(order, id)
		first := len(order) == 1
		mu.Unlock()
		if first {
			close(firstStarted)
			<-releaseFirst
		}
		return nil
	}
	defer func() {
		c.cancel()
		c.wg.Wait()
	}()

	var wg sync.WaitGroup
	send := func(id uint64, size int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.sendResponseContext(context.Background(), makeResponse(t, id, size)); err != nil {
				t.Errorf("send %d: %v", id, err)
			}
		}()
	}

	// Bulk #1 enters writeFn and holds the wire.
	send(1, wsPriorityResponseBytes+1024)
	<-firstStarted

	// Enqueue bulk #2 first, then two small frames #3 and #4.
	send(2, wsPriorityResponseBytes+1024)
	waitForQueuedWrites(t, c, 0, 1)
	send(3, 64)
	waitForQueuedWrites(t, c, 1, 1)
	send(4, 64)
	waitForQueuedWrites(t, c, 2, 1)

	close(releaseFirst)
	wg.Wait()

	want := []uint64{1, 3, 4, 2}
	if !slices.Equal(order, want) {
		t.Fatalf("write order = %v, want %v (small frames must jump ahead of queued bulk)", order, want)
	}
}

func TestWSConnDropsCanceledQueuedResponses(t *testing.T) {
	t.Parallel()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var order []uint64

	c := newWSConn(nil, nil, protocol.ScopeFull)
	c.writeFn = func(_ context.Context, payload []byte) error {
		id := decodeRespID(t, payload)
		mu.Lock()
		order = append(order, id)
		first := len(order) == 1
		mu.Unlock()
		if first {
			close(firstStarted)
			<-releaseFirst
		}
		return nil
	}
	defer func() {
		c.cancel()
		c.wg.Wait()
	}()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := c.sendResponseContext(context.Background(), makeResponse(t, 1, wsPriorityResponseBytes+1024)); err != nil {
			t.Errorf("send 1: %v", err)
		}
	}()
	<-firstStarted

	// Queue bulk #2 with a cancelable context and small #3 with an active context.
	ctx2, cancel2 := context.WithCancel(context.Background())
	err2Ch := make(chan error, 1)
	go func() {
		err2Ch <- c.sendResponseContext(ctx2, makeResponse(t, 2, wsPriorityResponseBytes+1024))
	}()
	waitForQueuedWrites(t, c, 0, 1)

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := c.sendResponseContext(context.Background(), makeResponse(t, 3, 64)); err != nil {
			t.Errorf("send 3: %v", err)
		}
	}()
	waitForQueuedWrites(t, c, 1, 1)

	// Cancel #2 while #1 is still on the wire; #2 must return immediately and never write.
	cancel2()
	select {
	case err := <-err2Ch:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled send error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled send did not unblock before in-flight write finished")
	}

	close(releaseFirst)
	wg.Wait()

	want := []uint64{1, 3}
	if !slices.Equal(order, want) {
		t.Fatalf("write order = %v, want %v (canceled bulk frame must not be written)", order, want)
	}
}

func TestWSConnBulkNotStarvedByContinuousHighTraffic(t *testing.T) {
	t.Parallel()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var order []uint64

	c := newWSConn(nil, nil, protocol.ScopeFull)
	c.writeFn = func(_ context.Context, payload []byte) error {
		id := decodeRespID(t, payload)
		mu.Lock()
		order = append(order, id)
		first := len(order) == 1
		mu.Unlock()
		if first {
			close(firstStarted)
			<-releaseFirst
		}
		return nil
	}
	defer func() {
		c.cancel()
		c.wg.Wait()
	}()

	var wg sync.WaitGroup
	send := func(id uint64, size int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.sendResponseContext(context.Background(), makeResponse(t, id, size))
		}()
	}

	send(1, 64)
	<-firstStarted

	const totalHigh = wsMaxConsecutiveHighWrites + 4
	send(999, wsPriorityResponseBytes+1024)
	waitForQueuedWrites(t, c, 0, 1)
	for i := 0; i < totalHigh; i++ {
		send(uint64(100+i), 64)
	}
	waitForQueuedWrites(t, c, totalHigh, 1)

	close(releaseFirst)
	wg.Wait()

	bulkIdx := slices.Index(order, 999)
	if bulkIdx < 0 {
		t.Fatalf("bulk frame never written: %v", order)
	}
	if bulkIdx > 1+wsMaxConsecutiveHighWrites {
		t.Fatalf("bulk frame written at index %d (after %d high frames), want <= %d", bulkIdx, bulkIdx-1, 1+wsMaxConsecutiveHighWrites)
	}
}

type blockingNetConn struct {
	net.Conn
	blockWrites atomic.Bool
	writing     chan struct{}
	closed      chan struct{}
	closeOnce   sync.Once
}

func (b *blockingNetConn) Write(p []byte) (int, error) {
	if b.blockWrites.Load() {
		select {
		case b.writing <- struct{}{}:
		default:
		}
		<-b.closed
		return 0, net.ErrClosed
	}
	return b.Conn.Write(p)
}

func (b *blockingNetConn) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return b.Conn.Close()
}

func TestWSConnWriteStallClosesConnAndReleasesQueuedSenders(t *testing.T) {
	t.Parallel()

	peerClosed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		<-peerClosed
	}))
	defer srv.Close()
	defer close(peerClosed)

	var wrapped *blockingNetConn
	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				raw, err := new(net.Dialer).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				wrapped = &blockingNetConn{
					Conn:    raw,
					writing: make(chan struct{}, 1),
					closed:  make(chan struct{}),
				}
				return wrapped, nil
			},
		},
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{HTTPClient: httpClient})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	c := newWSConn(nil, conn, protocol.ScopeFull)
	c.writeStall = 120 * time.Millisecond
	defer c.cleanup()

	// Block underlying socket writes after the WS handshake succeeds.
	wrapped.blockWrites.Store(true)

	err1Ch := make(chan error, 1)
	go func() {
		err1Ch <- c.sendResponseContext(context.Background(), makeResponse(t, 1, wsWriteChunkBytes*2))
	}()
	select {
	case <-wrapped.writing:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for bulk write to enter blocked socket")
	}

	// Queue a second sender behind the stalled bulk write.
	err2Ch := make(chan error, 1)
	go func() {
		err2Ch <- c.sendResponseContext(context.Background(), makeResponse(t, 2, 64))
	}()
	waitForQueuedWrites(t, c, 1, 0)

	for i, ch := range []chan error{err1Ch, err2Ch} {
		select {
		case err := <-ch:
			if err == nil {
				t.Fatalf("sender %d unexpectedly succeeded on stalled socket", i+1)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("sender %d hung instead of unblocking after write stall timeout", i+1)
		}
	}
	if c.ctx.Err() == nil {
		t.Fatal("expected wsConn context to be canceled after write stall")
	}
}
