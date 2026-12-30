package workspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	mcpProtocolVersion   = "2025-03-26"
	defaultMCPCallExpiry = 30 * time.Second
)

type jsonRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *jsonRPCError) Error() string {
	return fmt.Sprintf("mcp rpc error %d: %s", e.Code, e.Message)
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type mcpClientConn interface {
	call(ctx context.Context, method string, params any) (json.RawMessage, error)
	notify(ctx context.Context, method string, params any) error
	close() error
	// ended says that no call can go through any more.
	ended() bool
}

// errMCPSessionGone is a server over HTTP that doesn't know the session, as
// after its restart. It has done nothing with the request.
var errMCPSessionGone = errors.New("mcp http: the server doesn't know the session any more")

type pooledMCP struct {
	digest       string
	conn         mcpClientConn
	instructions string
	tools        []protocol.MCPTool
}

// MCPHost manages connections to stdio and Streamable HTTP/SSE MCP servers,
// executing JSON-RPC 2.0 initialize, tools/list, tools/call, and Probe with
// clean subprocess group teardown.
type MCPHost struct {
	mu         sync.Mutex
	pool       map[string]*pooledMCP
	httpClient *http.Client
}

// NewMCPHost creates a new MCP client host.
func NewMCPHost() *MCPHost {
	return &MCPHost{
		pool: make(map[string]*pooledMCP),
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

// Probe connects to server, runs initialize + tools/list, and returns an
// updated MCPServer snapshot with Status ("ready" or "error"), Tools,
// Instructions, and LastError populated.
func (h *MCPHost) Probe(ctx context.Context, server protocol.MCPServer) (protocol.MCPServer, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res := server
	entry, err := h.ensureConnected(ctx, server, true)
	if err != nil {
		err = withoutKeys(server, err)
		res.Status = "error"
		res.LastError = err.Error()
		res.UpdatedAt = time.Now().UTC()
		return res, err
	}
	res.Status = "ready"
	res.LastError = ""
	res.Instructions = entry.instructions
	res.Tools = append([]protocol.MCPTool(nil), entry.tools...)
	res.UpdatedAt = time.Now().UTC()
	return res, nil
}

// ListTools ensures server is connected and fetches its current tools list.
func (h *MCPHost) ListTools(ctx context.Context, server protocol.MCPServer) (_ []protocol.MCPTool, err error) {
	defer func() { err = withoutKeys(server, err) }()
	if ctx == nil {
		ctx = context.Background()
	}
	entry, err := h.ensureConnected(ctx, server, false)
	if err != nil {
		return nil, err
	}
	tools, err := fetchAllTools(ctx, entry.conn)
	if errors.Is(err, errMCPSessionGone) {
		if entry, err = h.ensureConnected(ctx, server, true); err == nil {
			tools = entry.tools
		}
	}
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	if cur, ok := h.pool[server.ID]; ok && cur == entry {
		cur.tools = tools
	}
	h.mu.Unlock()
	return tools, nil
}

// CallTool invokes a tool on server via JSON-RPC 2.0 `tools/call`.
func (h *MCPHost) CallTool(ctx context.Context, server protocol.MCPServer, toolName string, args json.RawMessage) (_ protocol.MCPCallResult, err error) {
	defer func() { err = withoutKeys(server, err) }()
	if strings.TrimSpace(toolName) == "" {
		return protocol.MCPCallResult{}, errors.New("mcp: toolName is required")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), defaultMCPCallExpiry)
		defer cancel()
	}
	entry, err := h.ensureConnected(ctx, server, false)
	if err != nil {
		return protocol.MCPCallResult{}, err
	}

	var parsedArgs any = map[string]any{}
	if len(bytes.TrimSpace(args)) > 0 && string(bytes.TrimSpace(args)) != "null" {
		if err := json.Unmarshal(args, &parsedArgs); err != nil {
			return protocol.MCPCallResult{}, fmt.Errorf("mcp: invalid tool args json: %w", err)
		}
	}

	params := map[string]any{
		"name":      toolName,
		"arguments": parsedArgs,
	}
	raw, err := entry.conn.call(ctx, "tools/call", params)
	if errors.Is(err, errMCPSessionGone) {
		if entry, err = h.ensureConnected(ctx, server, true); err != nil {
			return protocol.MCPCallResult{}, err
		}
		raw, err = entry.conn.call(ctx, "tools/call", params)
	}
	if err != nil {
		return protocol.MCPCallResult{}, err
	}
	var out struct {
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return protocol.MCPCallResult{Content: raw}, nil
	}
	content := out.Content
	if len(content) == 0 {
		content = raw
	}
	return protocol.MCPCallResult{
		Content: content,
		IsError: out.IsError,
	}, nil
}

// Disconnect closes and removes any active connection for serverID.
func (h *MCPHost) Disconnect(serverID string) {
	h.mu.Lock()
	ent, ok := h.pool[serverID]
	if ok {
		delete(h.pool, serverID)
	}
	h.mu.Unlock()
	if ok && ent.conn != nil {
		_ = ent.conn.close()
	}
}

// CloseAll terminates all pooled MCP connections and child process groups.
func (h *MCPHost) CloseAll() {
	h.mu.Lock()
	entries := make([]*pooledMCP, 0, len(h.pool))
	for _, ent := range h.pool {
		entries = append(entries, ent)
	}
	h.pool = make(map[string]*pooledMCP)
	h.mu.Unlock()

	for _, ent := range entries {
		if ent.conn != nil {
			_ = ent.conn.close()
		}
	}
}

func (h *MCPHost) ensureConnected(ctx context.Context, server protocol.MCPServer, forceRefresh bool) (*pooledMCP, error) {
	digest := mcpConfigDigest(server)
	if server.ID != "" && !forceRefresh {
		h.mu.Lock()
		if ent, ok := h.pool[server.ID]; ok && ent.digest == digest && !ent.conn.ended() {
			h.mu.Unlock()
			return ent, nil
		}
		h.mu.Unlock()
	}

	conn, err := h.dial(ctx, server)
	if err != nil {
		return nil, err
	}

	initRaw, err := conn.call(ctx, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "nova",
			"version": "0.1.0",
		},
	})
	if err != nil {
		_ = conn.close()
		return nil, fmt.Errorf("mcp initialize: %w", err)
	}
	_ = conn.notify(ctx, "notifications/initialized", map[string]any{})

	var initRes struct {
		Instructions string `json:"instructions"`
	}
	_ = json.Unmarshal(initRaw, &initRes)

	tools, err := fetchAllTools(ctx, conn)
	if err != nil {
		_ = conn.close()
		return nil, fmt.Errorf("mcp tools/list: %w", err)
	}

	ent := &pooledMCP{
		digest:       digest,
		conn:         conn,
		instructions: initRes.Instructions,
		tools:        tools,
	}

	if server.ID != "" {
		var prev *pooledMCP
		h.mu.Lock()
		prev = h.pool[server.ID]
		h.pool[server.ID] = ent
		h.mu.Unlock()
		if prev != nil && prev.conn != nil {
			_ = prev.conn.close()
		}
	}
	return ent, nil
}

func (h *MCPHost) dial(ctx context.Context, server protocol.MCPServer) (mcpClientConn, error) {
	switch server.Transport {
	case protocol.MCPTransportStdio, "":
		return newStdioMCPConn(server)
	case protocol.MCPTransportHTTP, protocol.MCPTransportSSE:
		return newHTTPMCPConn(server, h.httpClient)
	default:
		return nil, fmt.Errorf("mcp: unsupported transport %q", server.Transport)
	}
}

func fetchAllTools(ctx context.Context, conn mcpClientConn) ([]protocol.MCPTool, error) {
	var all []protocol.MCPTool
	var cursor string
	for page := 0; page < 16; page++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		} else {
			params = map[string]any{}
		}
		raw, err := conn.call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Tools []struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"inputSchema"`
				Annotations *struct {
					ReadOnlyHint bool `json:"readOnlyHint"`
				} `json:"annotations,omitempty"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, err
		}
		for _, t := range resp.Tools {
			ro := false
			if t.Annotations != nil {
				ro = t.Annotations.ReadOnlyHint
			}
			all = append(all, protocol.MCPTool{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: t.InputSchema,
				Enabled:     true,
				ReadOnly:    ro,
			})
		}
		if resp.NextCursor == "" {
			break
		}
		cursor = resp.NextCursor
	}
	return all, nil
}

func mcpConfigDigest(s protocol.MCPServer) string {
	raw, _ := json.Marshal(struct {
		Transport protocol.MCPTransport
		Command   string
		Args      []string
		Cwd       string
		Env       map[string]string
		URL       string
		Headers   map[string]string
	}{
		Transport: s.Transport,
		Command:   s.Command,
		Args:      s.Args,
		Cwd:       s.Cwd,
		Env:       s.Env,
		URL:       s.URL,
		Headers:   s.Headers,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// --- Stdio JSON-RPC 2.0 MCP Connection ---

type stdioMCPConn struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	writeMu  sync.Mutex
	nextID   atomic.Int64

	mu       sync.Mutex
	pending  map[int64]chan jsonRPCResponse
	closed   bool
	closeErr error
	stderr   bytes.Buffer

	closeOnce sync.Once
	readDone  chan struct{}
}

func buildStdioMCPEnv(baseEnv []string, serverEnv map[string]string) []string {
	env := make([]string, 0, len(baseEnv)+len(serverEnv))
	for _, entry := range baseEnv {
		k, _, ok := strings.Cut(entry, "=")
		if !ok || k == "" || k == "NOVA_REMOTE_TOKEN" || k == "NOVA_HUB_TOKEN" {
			continue
		}
		env = append(env, entry)
	}
	for k, v := range serverEnv {
		if k != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func newStdioMCPConn(server protocol.MCPServer) (*stdioMCPConn, error) {
	if strings.TrimSpace(server.Command) == "" {
		return nil, errors.New("mcp stdio: command is required")
	}
	cmd := exec.Command(server.Command, server.Args...)
	if strings.TrimSpace(server.Cwd) != "" {
		cmd.Dir = server.Cwd
	}
	cmd.Env = buildStdioMCPEnv(os.Environ(), server.Env)
	setProcessGroup(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}

	c := &stdioMCPConn{
		cmd:      cmd,
		stdin:    stdin,
		pending:  make(map[int64]chan jsonRPCResponse),
		readDone: make(chan struct{}),
	}
	cmd.Stderr = &limitedBuffer{buf: &c.stderr, max: 16 << 10}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("mcp stdio: start %q: %w", server.Command, err)
	}

	go c.readLoop(stdout)
	return c, nil
}

func (c *stdioMCPConn) readLoop(stdout io.Reader) {
	defer close(c.readDone)
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var resp jsonRPCResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			continue
		}
		if len(resp.ID) == 0 {
			// Server notification — ignore for unary RPC calls.
			continue
		}
		var id int64
		if err := json.Unmarshal(resp.ID, &id); err != nil {
			continue
		}
		c.mu.Lock()
		ch, ok := c.pending[id]
		if ok {
			delete(c.pending, id)
		}
		c.mu.Unlock()
		if ok {
			ch <- resp
		}
	}

	waitErr := c.cmd.Wait()
	c.mu.Lock()
	c.closed = true
	if waitErr != nil {
		tail := strings.TrimSpace(c.stderr.String())
		if tail != "" {
			c.closeErr = fmt.Errorf("mcp stdio exited (%v): %s", waitErr, tail)
		} else {
			c.closeErr = fmt.Errorf("mcp stdio exited: %w", waitErr)
		}
	} else {
		c.closeErr = io.EOF
	}
	for id, ch := range c.pending {
		delete(c.pending, id)
		close(ch)
	}
	c.mu.Unlock()
}

func (c *stdioMCPConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan jsonRPCResponse, 1)

	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		return nil, err
	}
	c.pending[id] = ch
	c.mu.Unlock()

	req := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}
	if err := c.writeJSONLine(req); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			c.mu.Lock()
			err := c.closeErr
			c.mu.Unlock()
			return nil, err
		}
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *stdioMCPConn) notify(_ context.Context, method string, params any) error {
	return c.writeJSONLine(jsonRPCRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}

func (c *stdioMCPConn) writeJSONLine(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(raw)
	return err
}

func (c *stdioMCPConn) close() error {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		if c.cmd.Process != nil {
			killProcessGroup(c.cmd.Process.Pid)
		}
		<-c.readDone
	})
	return nil
}

func (c *stdioMCPConn) ended() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

type limitedBuffer struct {
	mu  sync.Mutex
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buf.Len() < l.max {
		rem := l.max - l.buf.Len()
		if len(p) > rem {
			l.buf.Write(p[:rem])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

// --- Streamable HTTP / SSE JSON-RPC 2.0 MCP Connection ---

type httpMCPConn struct {
	url       string
	headers   map[string]string
	client    *http.Client
	nextID    atomic.Int64
	mu        sync.Mutex
	sessionID string
}

func newHTTPMCPConn(server protocol.MCPServer, client *http.Client) (*httpMCPConn, error) {
	if strings.TrimSpace(server.URL) == "" {
		return nil, errors.New("mcp http: url is required")
	}
	hdrs := make(map[string]string, len(server.Headers))
	for k, v := range server.Headers {
		hdrs[k] = v
	}
	return &httpMCPConn{
		url:     strings.TrimSpace(server.URL),
		headers: hdrs,
		client:  client,
	}, nil
}

func (c *httpMCPConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	body, err := json.Marshal(jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	c.mu.Lock()
	session := c.sessionID
	c.mu.Unlock()
	if session != "" {
		req.Header.Set("MCP-Session-Id", session)
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && session != "" {
		return nil, errMCPSessionGone
	}

	if sid := strings.TrimSpace(resp.Header.Get("MCP-Session-Id")); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.mu.Unlock()
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp http %s: status %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var rpcResp jsonRPCResponse
	if strings.Contains(ct, "text/event-stream") {
		parsed, ok := parseSSEJSONRPC(raw, id)
		if !ok {
			return nil, fmt.Errorf("mcp sse %s: no JSON-RPC response in event stream", method)
		}
		rpcResp = parsed
	} else {
		if err := json.Unmarshal(raw, &rpcResp); err != nil {
			return nil, fmt.Errorf("mcp http %s: decode response: %w", method, err)
		}
	}
	if rpcResp.Error != nil {
		return nil, rpcResp.Error
	}
	return rpcResp.Result, nil
}

func (c *httpMCPConn) notify(ctx context.Context, method string, params any) error {
	body, err := json.Marshal(jsonRPCRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	c.mu.Lock()
	if c.sessionID != "" {
		req.Header.Set("MCP-Session-Id", c.sessionID)
	}
	c.mu.Unlock()
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return nil
}

func (c *httpMCPConn) close() error { return nil }

func (c *httpMCPConn) ended() bool { return false }

func parseSSEJSONRPC(raw []byte, expectedID int64) (jsonRPCResponse, bool) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	var dataBuf bytes.Buffer
	var fallback jsonRPCResponse
	hasFallback := false

	flushEvent := func() (jsonRPCResponse, bool) {
		if dataBuf.Len() == 0 {
			return jsonRPCResponse{}, false
		}
		payload := bytes.TrimSpace(dataBuf.Bytes())
		dataBuf.Reset()
		var resp jsonRPCResponse
		if err := json.Unmarshal(payload, &resp); err != nil {
			return jsonRPCResponse{}, false
		}
		if len(resp.ID) > 0 {
			var id int64
			if json.Unmarshal(resp.ID, &id) == nil && id == expectedID {
				return resp, true
			}
		}
		if len(resp.Result) > 0 || resp.Error != nil {
			fallback = resp
			hasFallback = true
		}
		return jsonRPCResponse{}, false
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if matched, ok := flushEvent(); ok {
				return matched, true
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(val)
		}
	}
	if matched, ok := flushEvent(); ok {
		return matched, true
	}
	return fallback, hasFallback
}
