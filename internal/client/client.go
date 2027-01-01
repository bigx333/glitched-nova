// Package client implements a pure-Go WebSocket NDJSON RPC and HTTP client for
// the Nova local daemon (novad), including a single connection retry supervisor,
// multiplexed unary and streaming RPCs with credit ACKs, attachment transfers,
// and a MyGo plugins/terminal compatible TerminalConn.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultInitialBackoff is the initial reconnect delay after a failed dial.
	DefaultInitialBackoff = 500 * time.Millisecond
	// DefaultMaxBackoff caps exponential reconnect backoff.
	DefaultMaxBackoff = 10 * time.Second
	// DefaultPingTimeout bounds ProbeOrReconnect health pings.
	DefaultPingTimeout = 2 * time.Second
	// DefaultDialTimeout bounds each WebSocket dial attempt.
	DefaultDialTimeout = 10 * time.Second
	// DefaultWriteStallTimeout is long because a slow link may take a while to
	// free enough of the system's send buffer for the next write.
	DefaultWriteStallTimeout = time.Minute
	// DefaultReadLimit allows large snapshots and diff payloads without tripping
	// coder/websocket's 32 KiB default read limit.
	DefaultReadLimit int64 = 64 << 20
	// defaultStreamBuffer sizes per-stream in-memory item queues.
	defaultStreamBuffer = 256
)

var (
	// ErrClientClosed is returned when operations are attempted on a closed Client.
	ErrClientClosed = errors.New("client closed")
	// ErrNotConnected is returned when an RPC is invoked before a connection is active.
	ErrNotConnected = errors.New("client not connected")
	// ErrConnectionLost is returned when the WebSocket drops while an RPC or stream is active.
	ErrConnectionLost = errors.New("daemon connection lost")
)

// State describes the WebSocket client's connection lifecycle state.
type State string

const (
	StateDisconnected State = "disconnected"
	StateConnecting   State = "connecting"
	StateConnected    State = "connected"
	StateReconnecting State = "reconnecting"
)

// BootstrapFunc loads fresh daemon endpoints and authentication credentials.
// It is called on initial Connect and on every reconnect so rotated ipc-tokens
// and restarted daemon ports are picked up automatically.
type BootstrapFunc func(ctx context.Context) (protocol.BootstrapConfig, error)

// StaticBootstrap returns a BootstrapFunc that always yields cfg.
func StaticBootstrap(cfg protocol.BootstrapConfig) BootstrapFunc {
	return func(context.Context) (protocol.BootstrapConfig, error) {
		return cfg, nil
	}
}

// Options configures a Client.
type Options struct {
	// Bootstrap loads daemon endpoints and bearer token / WS ticket.
	// Required unless StaticConfig is provided.
	Bootstrap BootstrapFunc
	// StaticConfig is a convenience alternative to Bootstrap for fixed endpoints.
	StaticConfig *protocol.BootstrapConfig
	// HTTPClient is used for WebSocket handshakes and HTTP attachment requests.
	HTTPClient *http.Client
	// FreshLogin has every HTTP request get its address and login from Bootstrap, as
	// every dial does, instead of using those of the connection.
	FreshLogin bool
	// OnStateChange is invoked whenever the connection State transitions.
	OnStateChange func(State)
	// OnReconnect is invoked after the supervisor establishes a replacement connection.
	OnReconnect func()
	// BeforeRedial prepares the way for a replacement connection. Its error is
	// that of the attempt. Unlike Bootstrap it only runs there, so never twice
	// at once, and Close cancels it and waits for it.
	BeforeRedial func(context.Context) error
	// InitialBackoff sets the initial reconnect backoff (default 500ms).
	InitialBackoff time.Duration
	// MaxBackoff caps reconnect backoff (default 10s).
	MaxBackoff time.Duration
	// PingTimeout bounds ProbeOrReconnect pings (default 2s).
	PingTimeout time.Duration
	// DialTimeout bounds individual dial attempts (default 10s).
	DialTimeout time.Duration
	// WriteStallTimeout closes a connection on which nothing could be sent for
	// this long, so that it reconnects (default 1m).
	WriteStallTimeout time.Duration
	// SilenceLimit closes a connection on which the daemon gives no sign of life for
	// this long, so that it reconnects, see watchSilence. 0 is never.
	SilenceLimit time.Duration
	// OnSilent is invoked before SilenceLimit closes a connection.
	OnSilent func()
	// ReadLimit sets the max inbound WebSocket message size in bytes (default 64 MiB).
	ReadLimit int64
	// ExtraHeaders are sent on every HTTP request and WebSocket dial handshake
	// (e.g. sandbox proxy auth headers like Cookie: _port_auth=... or custom headers).
	ExtraHeaders map[string]string
	// TokenHeader selects the HTTP header carrying the daemon auth token.
	// Defaults to "Authorization" (formatted as "Bearer <token>").
	// Set to "X-Nova-Token" when traversing edge proxies that consume Authorization.
	TokenHeader string
	// Incoming and Outgoing may change each message, which is JSON as
	// encoding/json writes it.
	Incoming, Outgoing func([]byte) []byte
	// Unreached puts a failure on the way to the daemon into words for callers. It
	// never gets the daemon's answer. dial says that err is of a dial, which
	// callers get from Connect and RedialNow alone.
	Unreached func(err error, dial bool) error
}

// unreached is err, a failure on the way to the daemon, for callers.
func (c *Client) unreached(err error, dial bool) error {
	if err == nil || c.opts.Unreached == nil {
		return err
	}
	return c.opts.Unreached(err, dial)
}

// do sends req to the daemon. What fails on the way is for callers, also while
// they read the answer.
func (c *Client) do(h *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := h.Do(req)
	if err != nil {
		return nil, c.unreached(HubRequestError(err), false)
	}
	resp.Body = &answerBody{resp.Body, c}
	return resp, nil
}

// errorText is the start of what resp, an answer that isn't a success, says. If
// it breaks off before that, nothing of it counts.
func errorText(resp *http.Response) (string, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

type answerBody struct {
	io.ReadCloser
	client *Client
}

func (b *answerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		err = b.client.unreached(err, false)
	}
	return n, err
}

type pendingOp struct {
	id       uint64
	isStream bool

	// Unary response channel (buffered 1).
	unaryCh chan unaryResult

	// Stream delivery state.
	itemCh   chan json.RawMessage
	cancelCh chan struct{}
	termMu   sync.Mutex
	termErr  error
	closed   bool
}

type unaryResult struct {
	resp protocol.Response
	err  error
}

// Client is a multiplexed NDJSON WebSocket RPC and HTTP client for novad.
type Client struct {
	opts Options

	nextID atomic.Uint64

	patience atomic.Pointer[func(method string, params any) time.Duration]

	// pendingMu is always a leaf lock.

	connMu      sync.Mutex
	state       State
	started     bool
	closed      bool
	conn        *websocket.Conn
	outbox      *outbox // conn's, set with it
	connCancel  context.CancelFunc
	bootstrap   protocol.BootstrapConfig
	connectedCh chan struct{}

	pendingMu sync.Mutex
	pending   map[uint64]*pendingOp

	closeCh        chan struct{}
	reconnectNowCh chan struct{}
	redialed       []chan error // who waits for how the next redial goes
	wg             sync.WaitGroup
}

// New constructs a Client with validated defaults. Call Connect to open the socket.
func New(opts Options) (*Client, error) {
	if opts.Bootstrap == nil {
		if opts.StaticConfig == nil {
			return nil, errors.New("client requires Bootstrap or StaticConfig")
		}
		cfg := *opts.StaticConfig
		opts.Bootstrap = StaticBootstrap(cfg)
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	opts.HTTPClient = StayOnHub(opts.HTTPClient)
	if opts.InitialBackoff <= 0 {
		opts.InitialBackoff = DefaultInitialBackoff
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = DefaultMaxBackoff
	}
	if opts.PingTimeout <= 0 {
		opts.PingTimeout = DefaultPingTimeout
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = DefaultDialTimeout
	}
	if opts.WriteStallTimeout <= 0 {
		opts.WriteStallTimeout = DefaultWriteStallTimeout
	}
	if opts.ReadLimit <= 0 {
		opts.ReadLimit = DefaultReadLimit
	}
	if len(opts.ExtraHeaders) > 0 {
		cloned := make(map[string]string, len(opts.ExtraHeaders))
		for k, v := range opts.ExtraHeaders {
			cloned[k] = v
		}
		opts.ExtraHeaders = cloned
	}
	opts.TokenHeader = strings.TrimSpace(opts.TokenHeader)

	return &Client{
		opts:           opts,
		state:          StateDisconnected,
		connectedCh:    make(chan struct{}),
		pending:        make(map[uint64]*pendingOp),
		closeCh:        make(chan struct{}),
		reconnectNowCh: make(chan struct{}, 1),
	}, nil
}

// State returns the client's current connection State.
func (c *Client) State() State {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	return c.stateLocked()
}

// stateLocked is the state for whoever is about to use the connection. One that
// ended counts as lost at once: whoever hears of it from a failed call can already
// wait for the next one, before the supervisor gets to setState. It needs connMu.
func (c *Client) stateLocked() State {
	switch {
	case c.state != StateConnected || c.sendsLocked():
		return c.state
	case c.closed:
		return StateDisconnected
	default:
		return StateReconnecting
	}
}

// BootstrapConfig returns the most recently loaded BootstrapConfig.
func (c *Client) BootstrapConfig() protocol.BootstrapConfig {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	return c.bootstrap
}

// Connect loads bootstrap metadata, dials novad's WebSocket endpoint, and starts
// the single retry supervisor goroutine.
func (c *Client) Connect(ctx context.Context) error {
	c.connMu.Lock()
	if c.closed {
		c.connMu.Unlock()
		return ErrClientClosed
	}
	if c.started {
		state := c.stateLocked()
		ch := c.connectedCh
		c.connMu.Unlock()
		if state == StateConnected {
			return nil
		}
		select {
		case <-ch:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-c.closeCh:
			return ErrClientClosed
		}
	}
	c.started = true
	c.connMu.Unlock()

	c.setState(StateConnecting)

	conn, cfg, err := c.dialOnce(ctx)
	if err != nil {
		c.connMu.Lock()
		c.started = false
		c.connMu.Unlock()
		c.setState(StateDisconnected)
		return err
	}

	errCh := c.installConn(conn, cfg)

	c.wg.Add(1)
	go c.supervisorLoop(errCh)
	return nil
}

// ProbeOrReconnect checks the health of the existing loopback WebSocket via a
// lightweight Ping frame before tearing it down. If the ping fails or the client
// is currently reconnecting, it triggers an immediate reconnect and waits until
// connected or ctx is canceled.
func (c *Client) ProbeOrReconnect(ctx context.Context) error {
	c.connMu.Lock()
	if c.closed {
		c.connMu.Unlock()
		return ErrClientClosed
	}
	started := c.started
	state := c.state
	conn := c.conn
	c.connMu.Unlock()

	if !started {
		return c.Connect(ctx)
	}

	if state == StateConnected && conn != nil {
		pingCtx, cancel := context.WithTimeout(ctx, c.opts.PingTimeout)
		err := conn.Ping(pingCtx)
		cancel()
		if err == nil {
			c.connMu.Lock()
			live := c.conn == conn && c.sendsLocked()
			c.connMu.Unlock()
			if live {
				return nil
			}
		}
		// Tear down the broken socket so the supervisor reconnects immediately.
		_ = conn.CloseNow()
	}

	c.triggerReconnectNow()

	// Wait until the supervisor installs a fresh connection.
	for {
		c.connMu.Lock()
		if c.closed {
			c.connMu.Unlock()
			return ErrClientClosed
		}
		if c.conn != conn && c.sendsLocked() {
			c.connMu.Unlock()
			return nil
		}
		ch := c.connectedCh
		c.connMu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		case <-c.closeCh:
			return ErrClientClosed
		}
	}
}

// CanSend reports whether a call can go out on the current connection.
func (c *Client) CanSend() bool {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	return c.sendsLocked()
}

// sendsLocked reports whether the connection still sends. One that was given up
// doesn't, though its WebSocket may answer a ping until it closes a moment later.
// It needs connMu.
func (c *Client) sendsLocked() bool {
	return c.state == StateConnected && c.conn != nil && c.outbox.ctx.Err() == nil
}

// RedialNow has a client that lost its connection dial without a further pause,
// and returns how the first dial from now on went, or nil if one that already
// runs succeeds. After a failure, or the end of ctx, the client goes on dialing.
func (c *Client) RedialNow(ctx context.Context) error {
	result := make(chan error, 1)
	c.connMu.Lock()
	state := c.stateLocked()
	switch {
	case c.closed:
		c.connMu.Unlock()
		return ErrClientClosed
	case state == StateConnected:
		c.connMu.Unlock()
		return nil
	case state != StateReconnecting: // Nobody dials again.
		c.connMu.Unlock()
		return ErrNotConnected
	}
	c.redialed = append(c.redialed, result)
	c.connMu.Unlock()
	c.triggerReconnectNow()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return c.unreached(ctx.Err(), true)
	case <-c.closeCh:
		return ErrClientClosed
	}
}

// takeRedialed returns who waits for a redial by now.
func (c *Client) takeRedialed() []chan error {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	waiting := c.redialed
	c.redialed = nil
	return waiting
}

// Close shuts down the client, stops the retry supervisor, closes any active
// WebSocket connection, and unblocks all pending calls and streams.
func (c *Client) Close() error {
	c.connMu.Lock()
	if c.closed {
		c.connMu.Unlock()
		return nil
	}
	c.closed = true
	conn := c.conn
	cancel := c.connCancel
	c.conn = nil
	c.connCancel = nil
	close(c.closeCh)
	c.connMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "client closing")
	}

	c.wg.Wait()
	c.failAllPending(c.unreached(ErrClientClosed, true))
	c.setState(StateDisconnected)
	return nil
}

// Call invokes a unary NDJSON RPC method and decodes the OK payload into result.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	return c.CallWithCommandID(ctx, method, "", params, result)
}

type routeContextKey struct{}

// Route is how a request came to a hub that makes calls for it.
type Route struct {
	Passed []string // the hubs it passed, ending with that hub
	Search bool     // it looks for something itself, see protocol.SearchesHosts
}

// WithRoute has calls made with the context say which hubs they passed.
func WithRoute(ctx context.Context, r Route) context.Context {
	return context.WithValue(ctx, routeContextKey{}, r)
}

// RouteOf returns what WithRoute set.
func RouteOf(ctx context.Context) Route {
	r, _ := ctx.Value(routeContextKey{}).(Route)
	return r
}

// via returns the hubs that a call of method passed. A search that a request
// needs starts at this hub: the hubs before it were asked for something else.
func via(ctx context.Context, method string) []string {
	r := RouteOf(ctx)
	if !r.Search && len(r.Passed) > 0 && protocol.SearchesHosts(method) {
		return r.Passed[len(r.Passed)-1:]
	}
	return r.Passed
}

// ConnectionLost reports a broken link to a daemon. ErrNotSent distinguishes
// a request still waiting to go out from one whose answer may have been lost.
func ConnectionLost(err error) bool {
	return errors.Is(err, ErrConnectionLost) || errors.Is(err, ErrClientClosed)
}

// ErrNotSent says that a request never went out, so it can't have done anything.
// An error of the sending itself or of the answer leaves that open.
var ErrNotSent = errors.New("nothing was sent")

type notSentError struct{ error }

func (e notSentError) Unwrap() error        { return e.error }
func (e notSentError) Is(target error) bool { return target == ErrNotSent }

// NotSent is err for a request that never went out.
func NotSent(err error) error { return notSentError{err} }

// CallWithCommandID invokes a unary NDJSON RPC method carrying an explicit
// idempotence commandId.
func (c *Client) CallWithCommandID(ctx context.Context, method, commandID string, params any, result any) error {
	if err := ctx.Err(); err != nil {
		return c.unreached(NotSent(err), false)
	}
	ctx, done := c.patient(ctx, method, params)
	defer done()
	rawParams, err := protocol.MarshalParams(params)
	if err != nil {
		return NotSent(fmt.Errorf("marshal params for %s: %w", method, err))
	}

	id := c.nextID.Add(1)
	op := &pendingOp{
		id:      id,
		unaryCh: make(chan unaryResult, 1),
	}

	c.pendingMu.Lock()
	if c.isClosed() {
		c.pendingMu.Unlock()
		return c.unreached(NotSent(ErrClientClosed), false)
	}
	c.pending[id] = op
	c.pendingMu.Unlock()

	req := protocol.Request{
		ID:        id,
		Method:    method,
		Params:    rawParams,
		CommandID: commandID,
		Via:       via(ctx, method),
	}
	if err := c.sendRequest(ctx, req); err != nil {
		return err
	}

	select {
	case res := <-op.unaryCh:
		if res.err != nil {
			return res.err
		}
		if res.resp.Err != nil {
			return res.resp.Err
		}
		if result != nil && len(res.resp.OK) > 0 && string(res.resp.OK) != "null" {
			if err := json.Unmarshal(res.resp.OK, result); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.removePending(id)
		_ = c.post(protocol.NewCancel(id))
		return c.unreached(ctx.Err(), false)
	case <-c.closeCh:
		c.removePending(id)
		return c.unreached(ErrClientClosed, false)
	}
}

// Stream represents an active server-to-client NDJSON RPC stream.
type Stream struct {
	client     *Client
	id         uint64
	op         *pendingOp
	cancelOnce sync.Once
	canceled   atomic.Bool
}

// Subscribe initiates a streaming NDJSON RPC method and returns a Stream handle.
func (c *Client) Subscribe(ctx context.Context, method string, params any) (*Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, c.unreached(NotSent(err), false)
	}
	rawParams, err := protocol.MarshalParams(params)
	if err != nil {
		return nil, NotSent(fmt.Errorf("marshal params for %s: %w", method, err))
	}

	id := c.nextID.Add(1)
	op := &pendingOp{
		id:       id,
		isStream: true,
		itemCh:   make(chan json.RawMessage, defaultStreamBuffer),
		cancelCh: make(chan struct{}),
	}

	c.pendingMu.Lock()
	if c.isClosed() {
		c.pendingMu.Unlock()
		return nil, c.unreached(NotSent(ErrClientClosed), false)
	}
	c.pending[id] = op
	c.pendingMu.Unlock()

	req := protocol.Request{
		ID:     id,
		Method: method,
		Params: rawParams,
		Via:    via(ctx, method),
	}
	if err := c.sendRequest(ctx, req); err != nil {
		close(op.cancelCh) // An item may be waiting for it.
		return nil, err
	}

	return &Stream{
		client: c,
		id:     id,
		op:     op,
	}, nil
}

// ID returns the wire RPC request ID of this stream.
func (s *Stream) ID() uint64 {
	return s.id
}

// Next reads the next stream item and unmarshals it into out (if non-nil).
// It returns (false, nil) on clean stream completion or local Cancel(),
// or (false, err) on RPC error or transport drop.
func (s *Stream) Next(out any) (bool, error) {
	return s.NextContext(context.Background(), out)
}

// NextContext reads the next stream item, honoring ctx cancellation.
func (s *Stream) NextContext(ctx context.Context, out any) (bool, error) {
	select {
	case raw, ok := <-s.op.itemCh:
		if !ok {
			if s.canceled.Load() {
				return false, nil
			}
			s.op.termMu.Lock()
			err := s.op.termErr
			s.op.termMu.Unlock()
			return false, err
		}
		if out != nil && len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, out); err != nil {
				return false, fmt.Errorf("decode stream item (id=%d): %w", s.id, err)
			}
		}
		return true, nil
	case <-s.op.cancelCh:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// Ack sends a credit-window acknowledgement frame for this stream. It does not
// wait until the frame is out.
func (s *Stream) Ack(credits int) error {
	if credits <= 0 {
		return nil
	}
	if s.canceled.Load() {
		return nil
	}
	return s.client.post(protocol.NewAck(s.id, credits))
}

// Cancel terminates this stream locally and sends a cancel frame to the daemon.
// It does not wait until the frame is out. It is safe to call Cancel multiple times.
func (s *Stream) Cancel() error {
	var sendErr error
	s.cancelOnce.Do(func() {
		s.canceled.Store(true)
		s.client.removePending(s.id)
		close(s.op.cancelCh)
		sendErr = s.client.post(protocol.NewCancel(s.id))
		if errors.Is(sendErr, ErrNotConnected) || errors.Is(sendErr, ErrClientClosed) {
			sendErr = nil
		}
	})
	return sendErr
}

// UploadAttachment uploads binary file data to POST /api/attachments using
// multipart/form-data with Bearer authentication.
func (c *Client) UploadAttachment(ctx context.Context, threadID, filename, mimeType string, body io.Reader) (*protocol.Attachment, error) {
	cfg, err := c.ensureHTTPBootstrap(ctx)
	if err != nil {
		return nil, err
	}
	if cfg.HTTPURL == "" {
		return nil, errors.New("daemon httpUrl is empty")
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if threadID != "" {
		if err := mw.WriteField("threadId", threadID); err != nil {
			return nil, fmt.Errorf("write threadId field: %w", err)
		}
	}
	if filename == "" {
		filename = "attachment"
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, filename))
	h.Set("Content-Type", mimeType)
	part, err := mw.CreatePart(h)
	if err != nil {
		return nil, fmt.Errorf("create multipart file part: %w", err)
	}
	if body != nil {
		if _, err := io.Copy(part, body); err != nil {
			return nil, fmt.Errorf("copy attachment body: %w", err)
		}
	}
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("close multipart writer: %w", err)
	}

	endpoint, err := appendHubURLPath(cfg.HTTPURL, "/api/attachments")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &buf)
	if err != nil {
		return nil, err
	}
	c.applyAuthHeaders(req.Header, cfg)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	// This lets net/http send it again when the hub closed the idle connection
	// that it went out on. The header itself isn't sent.
	req.Header["Idempotency-Key"] = []string{}

	// The client's timeout covers the sending too, which takes longer the
	// larger the file is.
	uploader := *c.opts.HTTPClient
	if uploader.Timeout > 0 {
		uploader.Timeout += uploadTime(req.ContentLength)
	}
	resp, err := c.do(&uploader, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		text, err := errorText(resp)
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("upload attachment failed (HTTP %d): %s", resp.StatusCode, text)
	}

	var att protocol.Attachment
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&att); err != nil {
		return nil, fmt.Errorf("decode uploaded attachment: %w", err)
	}
	return &att, nil
}

// uploadTime is what sending n bytes may take: a second for each 64 kB, which
// is a line of half a megabit.
func uploadTime(n int64) time.Duration {
	return time.Duration(max(n, 0)/(64<<10)) * time.Second
}

// DownloadAttachment streams an attachment body from GET /api/attachments/:id.
// The caller must close the returned io.ReadCloser.
func (c *Client) DownloadAttachment(ctx context.Context, attachmentID string) (io.ReadCloser, string, error) {
	return c.downloadAttachment(ctx, attachmentID, c.streamHTTPClient())
}

// DownloadOwnAttachment is DownloadAttachment from a daemon that isn't trusted
// to name another place to read from: it follows no redirect.
func (c *Client) DownloadOwnAttachment(ctx context.Context, attachmentID string) (io.ReadCloser, string, error) {
	direct := c.streamHTTPClient()
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c.downloadAttachment(ctx, attachmentID, direct)
}

func (c *Client) downloadAttachment(ctx context.Context, attachmentID string, httpClient *http.Client) (io.ReadCloser, string, error) {
	if strings.TrimSpace(attachmentID) == "" {
		return nil, "", errors.New("attachmentID is required")
	}
	return c.downloadBlob(ctx, httpClient, "/api/attachments/"+url.PathEscape(attachmentID), "download attachment "+attachmentID)
}

// DownloadArtifact streams the authenticated blob without exposing a daemon
// token to a browser or external media player. The caller closes the body.
func (c *Client) DownloadArtifact(ctx context.Context, threadID, sha256 string) (io.ReadCloser, string, error) {
	if threadID == "" || len(sha256) != 64 {
		return nil, "", errors.New("threadID and SHA-256 are required")
	}
	return c.downloadBlob(ctx, c.streamHTTPClient(), "/api/artifacts/"+url.PathEscape(threadID)+"/"+url.PathEscape(sha256), "download artifact")
}

// ProxyArtifactHTTP forwards an authenticated artifact GET request (including
// Range and conditional headers) to this peer daemon and streams the response.
func (c *Client) ProxyArtifactHTTP(ctx context.Context, w http.ResponseWriter, r *http.Request, threadID, sha256 string) error {
	if threadID == "" || len(sha256) != 64 {
		return errors.New("threadID and SHA-256 are required")
	}
	cfg, err := c.ensureHTTPBootstrap(ctx)
	if err != nil {
		return err
	}
	if cfg.HTTPURL == "" {
		return errors.New("daemon httpUrl is empty")
	}
	endpoint, err := appendHubURLPath(cfg.HTTPURL, "/api/artifacts/"+url.PathEscape(threadID)+"/"+url.PathEscape(sha256))
	if err != nil {
		return err
	}
	method := http.MethodGet
	if r.Method == http.MethodHead {
		method = http.MethodHead
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return err
	}
	c.applyAuthHeaders(req.Header, cfg)
	for _, hdr := range []string{"Range", "If-Range", "If-Modified-Since", "If-None-Match"} {
		if v := r.Header.Get(hdr); v != "" {
			req.Header.Set(hdr, v)
		}
	}
	resp, err := c.do(c.streamHTTPClient(), req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	for _, hdr := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Content-Disposition", "Cache-Control", "ETag", "Last-Modified", "Content-Security-Policy"} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		// Headers are already sent; abort the HTTP connection so the caller
		// does not treat an incomplete recording transfer as successful.
		panic(http.ErrAbortHandler)
	}
	return nil
}

func (c *Client) downloadBlob(ctx context.Context, httpClient *http.Client, path, op string) (io.ReadCloser, string, error) {
	cfg, err := c.ensureHTTPBootstrap(ctx)
	if err != nil {
		return nil, "", err
	}
	if cfg.HTTPURL == "" {
		return nil, "", errors.New("daemon httpUrl is empty")
	}

	endpoint, err := appendHubURLPath(cfg.HTTPURL, path)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	c.applyAuthHeaders(req.Header, cfg)

	resp, err := c.do(httpClient, req)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		text, err := errorText(resp)
		if err != nil {
			return nil, "", err
		}
		return nil, "", &HubHTTPError{Op: op, StatusCode: resp.StatusCode, Message: text}
	}
	return resp.Body, resp.Header.Get("Content-Type"), nil
}

// streamHTTPClient clones the configured HTTP client without a total-request
// timeout so large artifact/attachment bodies stream without truncation while
// still honoring per-request ctx cancellation and transport timeouts.
func (c *Client) streamHTTPClient() *http.Client {
	if c.opts.HTTPClient == nil {
		return &http.Client{}
	}
	cloned := *c.opts.HTTPClient
	cloned.Timeout = 0
	return &cloned
}

func (c *Client) ensureHTTPBootstrap(ctx context.Context) (protocol.BootstrapConfig, error) {
	c.connMu.Lock()
	cfg := c.bootstrap
	c.connMu.Unlock()
	if c.opts.FreshLogin {
		ctx, cancel := context.WithTimeout(ctx, c.opts.DialTimeout)
		defer cancel()
		return c.opts.Bootstrap(ctx)
	}
	if cfg.HTTPURL != "" {
		return cfg, nil
	}
	loaded, err := c.opts.Bootstrap(ctx)
	if err != nil {
		return protocol.BootstrapConfig{}, fmt.Errorf("load bootstrap for HTTP request: %w", err)
	}
	c.connMu.Lock()
	if c.bootstrap.HTTPURL == "" {
		c.bootstrap = loaded
	}
	c.connMu.Unlock()
	return loaded, nil
}

func (c *Client) dialOnce(ctx context.Context) (*websocket.Conn, protocol.BootstrapConfig, error) {
	return c.dialWS(ctx, "", nil)
}

func (c *Client) redialOnce(ctx context.Context) (*websocket.Conn, protocol.BootstrapConfig, error) {
	if before := c.opts.BeforeRedial; before != nil {
		if err := before(ctx); err != nil {
			return nil, protocol.BootstrapConfig{}, err
		}
	}
	return c.dialOnce(ctx)
}

// DialPath opens a separate authenticated WebSocket to another route on the
// same daemon. The caller owns the returned connection.
func (c *Client) DialPath(ctx context.Context, path string) (*websocket.Conn, error) {
	return c.DialPathWith(ctx, path, nil)
}

// DialPathWith is DialPath with more headers. When the daemon refuses, the error
// is a *DialRefusedError.
func (c *Client) DialPathWith(ctx context.Context, path string, header http.Header) (*websocket.Conn, error) {
	conn, _, err := c.dialWS(ctx, path, header)
	return conn, err
}

// DialRefusedError is a dial that was answered, but not with a WebSocket.
type DialRefusedError struct {
	error
	Response *http.Response // with the start of its body
}

func (e *DialRefusedError) Unwrap() error { return e.error }

// dialWS dials the daemon's WebSocket endpoint, or path on the same daemon
// when path is not empty.
func (c *Client) dialWS(ctx context.Context, path string, header http.Header) (*websocket.Conn, protocol.BootstrapConfig, error) {
	dialCtx, cancel := context.WithTimeout(ctx, c.opts.DialTimeout)
	defer cancel()

	cfg, err := c.opts.Bootstrap(dialCtx)
	if err != nil {
		return nil, protocol.BootstrapConfig{}, fmt.Errorf("bootstrap: %w", err)
	}
	if strings.TrimSpace(cfg.WSURL) == "" {
		return nil, protocol.BootstrapConfig{}, errors.New("bootstrap returned empty wsUrl")
	}

	wsURL := cfg.WSURL
	if path != "" {
		u, err := url.Parse(wsURL)
		if err != nil {
			return nil, protocol.BootstrapConfig{}, fmt.Errorf("parse wsUrl: %w", err)
		}
		u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/ws") + path
		u.RawPath = ""
		wsURL = u.String()
	}
	headers := http.Header{}
	maps.Copy(headers, header)
	c.applyAuthHeaders(headers, cfg)
	if cfg.Token == "" && cfg.Ticket != "" {
		u, err := url.Parse(wsURL)
		if err != nil {
			return nil, protocol.BootstrapConfig{}, fmt.Errorf("parse wsUrl: %w", err)
		}
		q := u.Query()
		q.Set("ticket", cfg.Ticket)
		u.RawQuery = q.Encode()
		wsURL = u.String()
	}

	conn, resp, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPClient: c.opts.HTTPClient,
		HTTPHeader: headers,
	})
	if err != nil {
		err = fmt.Errorf("dial %s: %w", shortHubURL(cfg.WSURL), HubRequestError(err))
		if path == "" { // DialPath's errors only go to a log.
			err = c.unreached(err, true)
		}
		if resp != nil {
			err = &DialRefusedError{err, resp}
		}
		return nil, protocol.BootstrapConfig{}, err
	}
	conn.SetReadLimit(c.opts.ReadLimit)
	return conn, cfg, nil
}

func (c *Client) applyAuthHeaders(h http.Header, cfg protocol.BootstrapConfig) {
	for k, v := range cfg.ExtraHeaders {
		if k = strings.TrimSpace(k); k != "" {
			h.Set(k, v)
		}
	}
	for k, v := range c.opts.ExtraHeaders {
		if k = strings.TrimSpace(k); k != "" {
			h.Set(k, v)
		}
	}
	if cfg.Token == "" {
		return
	}
	tokenHeader := c.opts.TokenHeader
	if tokenHeader == "" {
		tokenHeader = strings.TrimSpace(cfg.TokenHeader)
	}
	if tokenHeader == "" || strings.EqualFold(tokenHeader, "Authorization") {
		h.Set("Authorization", "Bearer "+cfg.Token)
		return
	}
	h.Set(tokenHeader, cfg.Token)
}

func (c *Client) installConn(conn *websocket.Conn, cfg protocol.BootstrapConfig) <-chan error {
	connCtx, connCancel := context.WithCancel(context.Background())

	c.connMu.Lock()
	if c.closed {
		c.connMu.Unlock()
		connCancel()
		_ = conn.CloseNow()
		errCh := make(chan error, 1)
		close(errCh)
		return errCh
	}
	c.conn = conn
	out := &outbox{conn: conn, ctx: connCtx, cancel: connCancel, stall: c.opts.WriteStallTimeout}
	c.outbox = out
	c.connCancel = connCancel
	c.bootstrap = cfg
	changed := c.state != StateConnected
	c.state = StateConnected
	close(c.connectedCh) // Under the same lock as the state, which waiters look at.
	c.connectedCh = make(chan struct{})
	c.connMu.Unlock()

	errCh := make(chan error, 1)
	signs := &signsOfLife{}
	c.wg.Add(1)
	go c.readLoop(conn, connCtx, signs, errCh)
	if c.opts.SilenceLimit > 0 {
		c.wg.Add(1)
		go c.watchSilence(out, signs)
	}
	if cb := c.opts.OnStateChange; changed && cb != nil {
		cb(StateConnected)
	}
	return errCh
}

func (c *Client) readLoop(conn *websocket.Conn, connCtx context.Context, signs *signsOfLife, errCh chan<- error) {
	defer c.wg.Done()
	for {
		signs.reading.Store(true)
		_, r, err := conn.Reader(connCtx)
		var data []byte
		if err == nil {
			data, err = io.ReadAll(heardReader{r, signs})
		}
		signs.reading.Store(false)
		if err != nil {
			select {
			case errCh <- err:
			case <-c.closeCh:
			}
			close(errCh)
			return
		}
		c.dispatchPayload(data, connCtx)
	}
}

func (c *Client) dispatchPayload(data []byte, connCtx context.Context) {
	if c.opts.Incoming != nil {
		data = c.opts.Incoming(data)
	}
	lines := bytes.Split(data, []byte("\n"))
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var resp protocol.Response
		if err := json.Unmarshal(line, &resp); err != nil {
			continue
		}
		c.dispatchResponse(resp, connCtx)
	}
}

func (c *Client) dispatchResponse(resp protocol.Response, connCtx context.Context) {
	c.pendingMu.Lock()
	op, ok := c.pending[resp.ID]
	if !ok {
		c.pendingMu.Unlock()
		return
	}

	if !op.isStream {
		delete(c.pending, resp.ID)
		c.pendingMu.Unlock()
		op.unaryCh <- unaryResult{resp: resp}
		return
	}

	if resp.Done || resp.Err != nil {
		delete(c.pending, resp.ID)
		c.pendingMu.Unlock()
		op.termMu.Lock()
		if !op.closed {
			if resp.Err != nil {
				op.termErr = resp.Err
			}
			op.closed = true
			close(op.itemCh)
		}
		op.termMu.Unlock()
		return
	}
	c.pendingMu.Unlock()

	if len(resp.Item) > 0 {
		itemCopy := make(json.RawMessage, len(resp.Item))
		copy(itemCopy, resp.Item)
		select {
		case op.itemCh <- itemCopy:
		case <-op.cancelCh:
		case <-connCtx.Done():
		case <-c.closeCh:
		}
	}
}

func (c *Client) supervisorLoop(errCh <-chan error) {
	defer c.wg.Done()

	for {
		select {
		case <-c.closeCh:
			return
		case readErr := <-errCh:
			if c.isClosed() {
				return
			}
			c.teardownCurrentConn()
			c.failAllPending(c.unreached(fmt.Errorf("%w: %v", ErrConnectionLost, readErr), false))
			c.setState(StateReconnecting)

			nextErrCh, ok := c.reconnectLoop()
			if !ok {
				return
			}
			errCh = nextErrCh
		}
	}
}

func (c *Client) reconnectLoop() (<-chan error, bool) {
	backoff := c.opts.InitialBackoff
	firstAttempt := true

	for {
		if c.isClosed() {
			return nil, false
		}

		if !firstAttempt {
			wait := jitteredBackoff(backoff)
			timer := time.NewTimer(wait)
			select {
			case <-c.closeCh:
				timer.Stop()
				return nil, false
			case <-c.reconnectNowCh:
				timer.Stop()
				backoff = c.opts.InitialBackoff
			case <-timer.C:
				backoff = min(backoff*2, c.opts.MaxBackoff)
			}
		}
		firstAttempt = false

		// Drain any pending reconnect trigger before dialing.
		select {
		case <-c.reconnectNowCh:
		default:
		}
		waiting := c.takeRedialed()

		dialCtx, cancel := context.WithCancel(context.Background())
		stopCancel := make(chan struct{})
		go func() {
			select {
			case <-c.closeCh:
				cancel()
			case <-stopCancel:
			}
		}()

		conn, cfg, err := c.redialOnce(dialCtx)
		close(stopCancel)
		cancel()

		if c.isClosed() {
			if conn != nil {
				_ = conn.CloseNow()
			}
			return nil, false
		}
		if err != nil {
			for _, w := range waiting {
				w <- err
			}
			continue
		}

		errCh := c.installConn(conn, cfg)
		if c.isClosed() {
			return nil, false
		}
		if cb := c.opts.OnReconnect; cb != nil {
			cb()
		}
		c.connMu.Lock()
		waiting, c.redialed = append(waiting, c.redialed...), nil
		if !c.sendsLocked() { // It broke already, so they wait for the next one.
			waiting, c.redialed = nil, waiting
		}
		c.connMu.Unlock()
		for _, w := range waiting {
			w <- nil
		}
		return errCh, true
	}
}

func (c *Client) teardownCurrentConn() {
	c.connMu.Lock()
	conn := c.conn
	cancel := c.connCancel
	c.conn = nil
	c.connCancel = nil
	c.connMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.CloseNow()
	}
}

// sendRequest sends the request of a pending call or stream, for as long as ctx
// allows. On an error the call is no longer pending.
func (c *Client) sendRequest(ctx context.Context, req protocol.Request) error {
	out, m, err := c.enqueue(req)
	if err != nil {
		err = NotSent(err)
	} else {
		select {
		case err = <-m.sent:
		case <-ctx.Done():
			err = ctx.Err()
			if out.drop(m) {
				err = NotSent(err)
			} else {
				// It still goes out whole, so the daemon must be told.
				_ = c.post(protocol.NewCancel(req.ID))
			}
		}
	}
	if err != nil {
		c.removePending(req.ID)
	}
	return c.unreached(err, false)
}

// post sends v without waiting until it is out.
func (c *Client) post(v any) error {
	_, _, err := c.enqueue(v)
	return err
}

func (c *Client) enqueue(v any) (*outbox, *outMessage, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	if c.opts.Outgoing != nil {
		payload = c.opts.Outgoing(payload)
	}
	c.connMu.Lock()
	defer c.connMu.Unlock()
	if c.closed {
		return nil, nil, ErrClientClosed
	}
	if c.conn == nil {
		return nil, nil, ErrNotConnected
	}
	return c.outbox, c.outbox.post(append(payload, '\n')), nil
}

func (c *Client) removePending(id uint64) {
	c.pendingMu.Lock()
	delete(c.pending, id)
	c.pendingMu.Unlock()
}

func (c *Client) failAllPending(err error) {
	c.pendingMu.Lock()
	ops := make([]*pendingOp, 0, len(c.pending))
	for id, op := range c.pending {
		ops = append(ops, op)
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()

	for _, op := range ops {
		if !op.isStream {
			select {
			case op.unaryCh <- unaryResult{err: err}:
			default:
			}
			continue
		}
		op.termMu.Lock()
		if !op.closed {
			op.termErr = err
			op.closed = true
			close(op.itemCh)
		}
		op.termMu.Unlock()
	}
}

func (c *Client) setState(next State) {
	c.connMu.Lock()
	if c.state == next {
		c.connMu.Unlock()
		return
	}
	c.state = next
	cb := c.opts.OnStateChange
	c.connMu.Unlock()

	if cb != nil {
		cb(next)
	}
}

func (c *Client) isClosed() bool {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	return c.closed
}

func (c *Client) triggerReconnectNow() {
	select {
	case c.reconnectNowCh <- struct{}{}:
	default:
	}
}

func jitteredBackoff(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	// Apply +/-25% jitter around base to avoid synchronized reconnect storms.
	factor := 0.75 + rand.Float64()*0.5
	return time.Duration(float64(base) * factor)
}
