package accountpool

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/protocol"
)

// A remote daemon (a cloud sandbox) usually cannot dial the machine that owns
// the pool, so the pool owner dials the remote daemon instead and serves its
// pool backwards over that connection as HTTP/2. The remote daemon treats the
// far end as its parent pool. Credentials stay on the pool owner.
const (
	// RelayPath is the remote daemon's WebSocket route the pool owner dials.
	RelayPath = RoutePrefix + "/relay"

	relayBaseURL        = "http://nova-hub.relay" + RoutePrefix
	relayAvailTTLMS     = int64(2 * 1000)
	relayPingInterval   = 20 * time.Second
	relayPingTimeout    = 15 * time.Second
	relayMaxConcurrency = 1000

	// relayReattachWait is how long a model request waits for a hub that is
	// away. Claude Code drops a request that stays silent for 304 seconds, so
	// this leaves the model some time to begin its answer.
	relayReattachWait = 4*time.Minute + 30*time.Second

	// relayMaxHeldBytes is how much the bodies of the requests that wait for
	// the hub may take together. One request of any allowed size fits.
	relayMaxHeldBytes = maxRequestBodyBytes
)

var (
	errRelayDetached = errors.New("account pool: the Nova app that owns the pool is not connected")
	errRelayServed   = errors.New("account pool: relay connection already served")
	errRelayFull     = fmt.Errorf("%w, and too many requests wait for it", errRelayDetached)
)

func relayProtocols() *http.Protocols {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	return &p
}

func relayHTTP2() *http.HTTP2Config {
	return &http.HTTP2Config{
		MaxConcurrentStreams: relayMaxConcurrency,
		SendPingTimeout:      relayPingInterval,
		PingTimeout:          relayPingTimeout,
	}
}

// wsConn carries the relay's HTTP/2 bytes over a WebSocket. Close skips the
// WebSocket closing handshake, which can stall for seconds on a dead peer.
type wsConn struct {
	net.Conn
	ws *websocket.Conn
}

// RelayConn adapts ws for ServeRelay and AttachRelay. ctx bounds its lifetime.
func RelayConn(ctx context.Context, ws *websocket.Conn) net.Conn {
	return &wsConn{Conn: websocket.NetConn(ctx, ws, websocket.MessageBinary), ws: ws}
}

func (c *wsConn) Close() error {
	err := c.ws.CloseNow()
	_ = c.Conn.Close()
	return err
}

// closeNotifyConn reports its own closure, whichever side of the HTTP stack
// closes it.
type closeNotifyConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
	read atomic.Int64 // bytes of HTTP/2, so without the control frames of a WebSocket
}

func (c *closeNotifyConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func newCloseNotifyConn(c net.Conn) *closeNotifyConn {
	return &closeNotifyConn{Conn: c, done: make(chan struct{})}
}

func (c *closeNotifyConn) Close() error {
	err := net.ErrClosed
	c.once.Do(func() {
		err = c.Conn.Close()
		close(c.done)
	})
	return err
}

// singleConnListener hands out one connection, then blocks until it closes.
type singleConnListener struct {
	conn *closeNotifyConn
	once sync.Once
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	var first net.Conn
	l.once.Do(func() { first = l.conn })
	if first != nil {
		return first, nil
	}
	<-l.conn.done
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error   { return l.conn.Close() }
func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

// ServeRelay serves this pool to the remote daemon at the far end of conn,
// attributing its requests to hostID, until conn closes or ctx ends. attached
// runs once the remote daemon has started using the relay.
func (s *Service) ServeRelay(ctx context.Context, conn net.Conn, hostID string, attached func()) error {
	c := newCloseNotifyConn(conn)
	defer c.Close()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()

	pool := s.Handler()
	s.relayHandlersMu.RLock()
	handlers := maps.Clone(s.relayHandlers)
	s.relayHandlersMu.RUnlock()
	var once sync.Once
	srv := &http.Server{
		Protocols: relayProtocols(),
		HTTP2:     relayHTTP2(),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for prefix, h := range handlers {
				if strings.HasPrefix(r.URL.Path, prefix) {
					h(w, r, hostID)
					return
				}
			}
			if attached != nil {
				once.Do(attached)
			}
			token, err := s.secrets.ForHost(hostID)
			if err != nil {
				http.Error(w, "account pool unavailable", http.StatusServiceUnavailable)
				return
			}
			r.Header.Del("Authorization")
			r.Header.Set(HubTokenHeader, token)
			pool.ServeHTTP(w, r)
		}),
	}
	err := srv.Serve(&singleConnListener{conn: c})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// relayParent is the parent pool reached through AttachRelay.
type relayParent struct {
	pool  ParentPool
	avail *ParentAvailability
	wait  time.Duration

	maxHeld int64

	mu       sync.Mutex
	held     int64 // bytes of the request bodies that wait
	conn     *http.ClientConn
	wire     *closeNotifyConn   // under conn
	hub      RelayHub           // serves conn, or did last
	refused  map[[2]string]bool // hub and holder of each refusal
	admitted chan struct{}      // holds the RelayAdmission that is out
	attached chan struct{}
	everUsed bool
	closed   bool

	log func(string)
}

func newRelayParent(now func() int64) *relayParent {
	r := &relayParent{wait: relayReattachWait, maxHeld: relayMaxHeldBytes, attached: make(chan struct{}), refused: map[[2]string]bool{}, admitted: make(chan struct{}, 1)}
	r.log = func(text string) { fmt.Fprintln(os.Stderr, "novad: "+text) }
	client := &http.Client{Transport: r}
	r.pool = ParentPool{BaseURL: relayBaseURL, client: client}
	r.avail = NewParentAvailability(r.pool, client, now)
	r.avail.ttlMS = relayAvailTTLMS
	// A dropped relay must not send live sessions back to a local login the
	// sandbox does not have; keep the last answer until the owner reconnects.
	r.avail.keepOnError = true
	return r
}

func (r *relayParent) current() (conn *http.ClientConn, attached <-chan struct{}, closed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn != nil && r.conn.Err() == nil {
		return r.conn, r.attached, r.closed
	}
	return nil, r.attached, r.closed
}

func (r *relayParent) used() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.everUsed
}

// RoundTrip sends req over the live relay, waiting for the pool owner to
// reconnect when there is none.
func (r *relayParent) RoundTrip(req *http.Request) (*http.Response, error) {
	return r.roundTrip(req, r.wait)
}

func (r *relayParent) roundTrip(req *http.Request, wait time.Duration) (*http.Response, error) {
	conn, err := r.await(req, wait)
	if err != nil {
		return nil, err
	}
	return conn.RoundTrip(req)
}

// await returns the connection to the pool owner, once there is one. While req
// waits for that, its body counts towards maxHeld.
func (r *relayParent) await(req *http.Request, wait time.Duration) (*http.ClientConn, error) {
	size := max(req.ContentLength, 0)
	r.mu.Lock()
	if r.conn != nil && r.conn.Err() == nil {
		defer r.mu.Unlock()
		return r.conn, nil
	}
	if size > 0 && r.held+size > r.maxHeld {
		r.mu.Unlock()
		return nil, errRelayFull
	}
	r.held += size
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.held -= size
		r.mu.Unlock()
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		conn, attached, closed := r.current()
		switch {
		case closed:
			return nil, errRelayDetached
		case conn != nil:
			return conn, nil
		}
		select {
		case <-attached:
		case <-timer.C:
			return nil, errRelayDetached
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
}

func (r *relayParent) availability(ctx context.Context) protocol.PoolAvailability {
	if !r.used() {
		return protocol.PoolAvailability{}
	}
	if conn, _, _ := r.current(); conn == nil {
		return r.avail.Last()
	}
	return r.avail.Get(ctx)
}

func (r *relayParent) attach(conn *http.ClientConn, wire *closeNotifyConn, adm RelayAdmission) bool {
	hub := adm.hub
	hub.Since = time.Now()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return false
	}
	prev, was := r.conn, r.hub
	first := !r.everUsed
	r.conn, r.wire, r.hub, r.everUsed = conn, wire, hub, true
	close(r.attached)
	r.attached = make(chan struct{})
	r.mu.Unlock()
	adm.Release() // Nothing below may hold up the next hub.
	if first {
		r.log(fmt.Sprintf("hub connected (%s)", hub))
	} else if hub.Process != was.Process {
		r.log(fmt.Sprintf("another hub connected (%s) in place of the one of %s (%s)", hub, was.SinceText(), was))
	}
	if prev != nil {
		_ = prev.Close()
	}
	r.avail.Expire()
	return true
}

func (r *relayParent) detach(conn *http.ClientConn) {
	r.mu.Lock()
	if r.conn == conn {
		r.conn = nil
	}
	r.mu.Unlock()
}

func (r *relayParent) close() {
	r.mu.Lock()
	conn := r.conn
	r.conn = nil
	if !r.closed {
		r.closed = true
		close(r.attached)
	}
	r.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// RelayBaseURL is the pool owner's address for requests made with RelayClient.
const RelayBaseURL = "http://nova-hub.relay"

// ErrRelayDetached reports that the pool owner is not connected.
var ErrRelayDetached = errRelayDetached

type relayHandler = func(w http.ResponseWriter, r *http.Request, hostID string)

// SetRelayHandler also serves paths that start with prefix to the remote
// daemons of ServeRelay that connect from now on. h gets the host that asks,
// and has to check what that host may do. Each prefix has one handler, and no
// prefix may start with another. Paths without a handler are answered with 404.
func (s *Service) SetRelayHandler(prefix string, h relayHandler) {
	s.relayHandlersMu.Lock()
	defer s.relayHandlersMu.Unlock()
	if s.relayHandlers == nil {
		s.relayHandlers = map[string]relayHandler{}
	}
	s.relayHandlers[prefix] = h
}

type relayTransport struct {
	relay *relayParent
	wait  time.Duration
}

func (t relayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.relay.roundTrip(req, t.wait)
}

// RelayClient sends requests to the pool owner over the attached relay. With
// none attached it waits up to wait, then fails with ErrRelayDetached.
func (s *Service) RelayClient(wait time.Duration) *http.Client {
	return &http.Client{Transport: relayTransport{relay: s.relay, wait: wait}}
}

// RelayAttached reports whether a pool owner is connected now.
func (s *Service) RelayAttached() bool {
	conn, _, closed := s.relay.current()
	return conn != nil && !closed
}

// RelaySeen reports whether a pool owner has connected since the start.
func (s *Service) RelaySeen() bool { return s.relay.used() }

// WaitRelaySeen blocks until RelaySeen, even if that relay is gone again by then,
// or ctx ends.
func (s *Service) WaitRelaySeen(ctx context.Context) error {
	for {
		// Taken before the look, so that no relay comes between them unseen.
		_, attached, closed := s.relay.current()
		switch {
		case s.RelaySeen():
			return nil
		case closed:
			return errRelayDetached
		}
		select {
		case <-attached:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// WaitRelay blocks until a relay is attached or ctx ends.
func (s *Service) WaitRelay(ctx context.Context) error {
	for {
		conn, attached, closed := s.relay.current()
		switch {
		case closed:
			return errRelayDetached
		case conn != nil:
			return nil
		}
		select {
		case <-attached:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// AttachRelay uses the pool served at the far end of conn as this daemon's
// parent pool, as adm of AdmitRelay allows. It blocks until conn closes, ctx
// ends, or another relay replaces this one.
func (s *Service) AttachRelay(ctx context.Context, conn net.Conn, adm RelayAdmission) error {
	c := newCloseNotifyConn(conn)
	defer c.Close()
	defer adm.Release()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()

	var once sync.Once
	pings := relayHTTP2()
	pings.SendPingTimeout, pings.PingTimeout = relayQuiet, relayPingInterval+relayPingTimeout-relayQuiet
	tr := &http.Transport{
		Protocols: relayProtocols(),
		HTTP2:     pings,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			var first net.Conn
			once.Do(func() { first = c })
			if first == nil {
				return nil, errRelayServed
			}
			return first, nil
		},
	}
	host := strings.TrimSuffix(strings.TrimPrefix(relayBaseURL, "http://"), RoutePrefix)
	setup := time.AfterFunc(relaySetupTimeout, func() { _ = c.Close() }) // It writes, and holds the place.
	cc, err := tr.NewClientConn(ctx, "http", host+":80")
	if !setup.Stop() && err == nil {
		err = os.ErrDeadlineExceeded // The timer has closed c, or is about to.
	}
	if err != nil {
		return err
	}
	defer cc.Close()
	if !s.relay.attach(cc, c, adm) {
		return errRelayDetached
	}
	defer s.relay.detach(cc)
	adm.Attached()
	s.relay.availability(ctx)
	s.changed()

	<-c.done
	return ctx.Err()
}
