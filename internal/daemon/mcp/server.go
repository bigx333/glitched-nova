// Package mcp implements the pure-Go stdio Model Context Protocol (MCP)
// JSON-RPC 2.0 server (`nova mcp`) that exposes Nova-native tools to both
// Claude Code and Codex CLI agents, authenticated via novad's restricted
// ipc-token-agent token and pinned to the calling thread/project.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

const (
	// ProtocolVersion is the MCP specification revision advertised by nova mcp.
	ProtocolVersion = "2025-03-26"
	// ServerName is the MCP serverInfo.name advertised during initialize.
	ServerName = "nova"
	// ServerVersion is the MCP serverInfo.version advertised during initialize.
	ServerVersion = "0.1.0"
	// ServerInstructions is the concise guidance advertised in MCP initialize.
	ServerInstructions = "Use show_visual for crisp native charts, KPI dashboards, tables, and interactive controls; use html_preview then html_render for custom interactive HTML/SVG/Canvas pages embedded inline in the thread; use show_image to display local image files. Never restate in prose what a visual already shows."
)

// Standard JSON-RPC 2.0 error codes.
const (
	JSONRPCParseError     = -32700
	JSONRPCInvalidRequest = -32600
	JSONRPCMethodNotFound = -32601
	JSONRPCInvalidParams  = -32602
	JSONRPCInternalError  = -32603
)

// Config configures an in-process or stdio Nova MCP Server.
type Config struct {
	DataDir        string
	WorkspaceDir   string
	ThreadID       string
	ProjectID      string
	ThreadKind     protocol.ThreadKind
	ExposeAllTools bool
	Client         *client.Client
	In             io.Reader
	Out            io.Writer
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type initializeResult struct {
	ProtocolVersion string             `json:"protocolVersion"`
	Capabilities    serverCapabilities `json:"capabilities"`
	ServerInfo      serverInfo         `json:"serverInfo"`
	Instructions    string             `json:"instructions,omitempty"`
}

type serverCapabilities struct {
	Tools *toolsCapability `json:"tools,omitempty"`
}

type toolsCapability struct {
	ListChanged bool `json:"listChanged"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ToolDefinition describes one MCP tool returned by tools/list.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type toolsListResult struct {
	Tools []ToolDefinition `json:"tools"`
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ContentBlock represents one content item in an MCP tools/call response.
type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// CallToolResult is the MCP tools/call response payload.
type CallToolResult struct {
	Content []ContentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`
}

type invalidArgsError struct {
	msg string
}

func (e *invalidArgsError) Error() string {
	return e.msg
}

func errInvalidArgs(format string, args ...any) error {
	return &invalidArgsError{msg: fmt.Sprintf(format, args...)}
}

// Server implements a line-delimited stdio MCP JSON-RPC 2.0 server backed by
// a connected novad RPC client pinned to a thread/project context.
type Server struct {
	dataDir        string
	workspaceDir   string
	threadID       string
	projectID      string
	exposeAllTools bool
	client         *client.Client
	in             io.Reader
	out            io.Writer

	threadKindMu       sync.Mutex
	threadRole         threadRole
	threadRoleResolved bool

	writeMu   sync.Mutex
	toolOrder []string
	tools     map[string]registeredTool
}

// NewServer constructs a Nova MCP Server with all built-in tools registered.
func NewServer(cfg Config) (*Server, error) {
	in := cfg.In
	if in == nil {
		in = os.Stdin
	}
	out := cfg.Out
	if out == nil {
		out = os.Stdout
	}
	s := &Server{
		dataDir:        strings.TrimSpace(cfg.DataDir),
		workspaceDir:   strings.TrimSpace(cfg.WorkspaceDir),
		threadID:       strings.TrimSpace(cfg.ThreadID),
		projectID:      strings.TrimSpace(cfg.ProjectID),
		exposeAllTools: cfg.ExposeAllTools || parseEnvBool(os.Getenv("NOVA_MCP_EXPOSE_ALL")),
		client:         cfg.Client,
		in:             in,
		out:            out,
		tools:          make(map[string]registeredTool),
	}
	tk := protocol.ThreadKind(strings.ToLower(strings.TrimSpace(string(cfg.ThreadKind))))
	if tk == "" {
		tk = protocol.ThreadKind(strings.ToLower(strings.TrimSpace(os.Getenv("NOVA_THREAD_KIND"))))
	}
	if tk != "" {
		s.threadRole = threadRole{kind: tk}
		s.threadRoleResolved = true
	}
	s.registerDefaultTools()
	return s, nil
}

// AllTools returns the ordered list of all registered MCP tool definitions,
// including both eagerly exposed and deferred tools.
func (s *Server) AllTools() []ToolDefinition {
	defs := make([]ToolDefinition, 0, len(s.toolOrder))
	for _, name := range s.toolOrder {
		defs = append(defs, s.tools[name].def)
	}
	return defs
}

// Tools returns the ordered list of MCP tool definitions exposed in tools/list
// for the server's currently known thread context and discovery mode.
func (s *Server) Tools() []ToolDefinition {
	s.threadKindMu.Lock()
	role := s.threadRole
	s.threadKindMu.Unlock()
	return s.exposedToolsForRole(role)
}

func (s *Server) toolsForContext(ctx context.Context) []ToolDefinition {
	return s.exposedToolsForRole(s.resolveThreadRole(ctx))
}

func (s *Server) resolveThreadRole(ctx context.Context) threadRole {
	s.threadKindMu.Lock()
	if s.threadRoleResolved {
		role := s.threadRole
		s.threadKindMu.Unlock()
		return role
	}
	s.threadKindMu.Unlock()

	if s.client == nil || s.threadID == "" {
		return threadRole{}
	}
	th, err := s.client.ThreadGet(ctx, s.threadID)
	s.threadKindMu.Lock()
	defer s.threadKindMu.Unlock()
	if !s.threadRoleResolved {
		if err == nil && th != nil {
			kind := protocol.ThreadKind(strings.ToLower(strings.TrimSpace(string(th.Kind))))
			capID := strings.TrimSpace(th.CaptainID)
			s.threadRole = threadRole{
				kind:   kind,
				isCrew: capID != "" && capID != strings.TrimSpace(th.ID),
			}
		}
		s.threadRoleResolved = true
	}
	return s.threadRole
}

func parseEnvBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// RunStdio reads daemon.json and ipc-token-agent from dataDir, connects an
// agent-scoped client to novad, and serves MCP JSON-RPC 2.0 over os.Stdin and
// os.Stdout until EOF or ctx cancellation.
func RunStdio(ctx context.Context, dataDir, threadID, projectID string) error {
	return RunStdioWithIO(ctx, dataDir, threadID, projectID, os.Stdin, os.Stdout)
}

// RunStdioWithIO is the stream-injectable equivalent of RunStdio, allowing
// callers and tests to supply explicit io.Reader / io.Writer pipes.
func RunStdioWithIO(ctx context.Context, dataDir, threadID, projectID string, in io.Reader, out io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv(lifecycle.EnvDataDir))
	}
	if dataDir == "" {
		return errors.New("mcp: dataDir is required")
	}

	bootstrap := func(context.Context) (protocol.BootstrapConfig, error) {
		info, err := lifecycle.ReadDaemonInfo(dataDir)
		if err != nil {
			return protocol.BootstrapConfig{}, fmt.Errorf("read daemon info: %w", err)
		}
		agentToken, err := lifecycle.ReadToken(filepath.Join(dataDir, lifecycle.AgentTokenFileName))
		if err != nil {
			return protocol.BootstrapConfig{}, fmt.Errorf("read agent token: %w", err)
		}
		// Says which thread this agent works in. Without it the daemon gives
		// the agent the least that any thread has.
		var headers map[string]string
		if full, err := lifecycle.ReadToken(filepath.Join(dataDir, lifecycle.TokenFileName)); err == nil && strings.TrimSpace(threadID) != "" {
			headers = map[string]string{lifecycle.AgentThreadHeader: lifecycle.AgentThreadProof(threadID, full)}
		}
		return protocol.BootstrapConfig{
			ExtraHeaders:    headers,
			HTTPURL:         info.HTTPURL,
			WSURL:           info.WSURL,
			SocketPath:      info.SocketPath,
			Token:           agentToken,
			Scope:           protocol.ScopeAgent,
			ProtocolVersion: protocol.ProtocolVersion,
			Daemon:          info.DaemonInfo,
		}, nil
	}

	rpcClient, err := client.New(client.Options{Bootstrap: bootstrap})
	if err != nil {
		return fmt.Errorf("mcp: init daemon client: %w", err)
	}
	if err := rpcClient.Connect(ctx); err != nil {
		return fmt.Errorf("mcp: connect to novad: %w", err)
	}
	defer func() { _ = rpcClient.Close() }()

	srv, err := NewServer(Config{
		DataDir:   dataDir,
		ThreadID:  threadID,
		ProjectID: projectID,
		Client:    rpcClient,
		In:        in,
		Out:       out,
	})
	if err != nil {
		return err
	}
	if err := srv.Serve(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

type readLineResult struct {
	line []byte
	err  error
}

// Serve runs the line-delimited MCP JSON-RPC 2.0 loop until EOF on In or ctx
// cancellation.
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	lineCh := make(chan readLineResult, 1)
	go func() {
		defer close(lineCh)
		reader := bufio.NewReaderSize(s.in, 64*1024)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				cp := make([]byte, len(line))
				copy(cp, line)
				select {
				case lineCh <- readLineResult{line: cp}:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				select {
				case lineCh <- readLineResult{err: err}:
				case <-ctx.Done():
				}
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case res, ok := <-lineCh:
			if !ok {
				return nil
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				return res.err
			}
			if err := s.handleLine(ctx, res.line); err != nil {
				return err
			}
		}
	}
}

func (s *Server) handleLine(ctx context.Context, raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}

	var req jsonRPCRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		return s.writeResponse(jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error: &jsonRPCError{
				Code:    JSONRPCParseError,
				Message: fmt.Sprintf("parse error: %v", err),
			},
		})
	}

	isNotification := len(bytes.TrimSpace(req.ID)) == 0
	if (req.JSONRPC != "" && req.JSONRPC != "2.0") || strings.TrimSpace(req.Method) == "" {
		if isNotification {
			return nil
		}
		return s.writeError(req.ID, JSONRPCInvalidRequest, "invalid JSON-RPC 2.0 request")
	}

	// MCP notifications (such as notifications/initialized) must never emit responses.
	if isNotification || strings.HasPrefix(req.Method, "notifications/") {
		return nil
	}

	switch req.Method {
	case "initialize":
		return s.writeResult(req.ID, initializeResult{
			ProtocolVersion: ProtocolVersion,
			Capabilities: serverCapabilities{
				Tools: &toolsCapability{ListChanged: false},
			},
			ServerInfo: serverInfo{
				Name:    ServerName,
				Version: ServerVersion,
			},
			Instructions: ServerInstructions,
		})

	case "ping":
		return s.writeResult(req.ID, map[string]any{})

	case "tools/list":
		return s.writeResult(req.ID, toolsListResult{Tools: s.toolsForContext(ctx)})

	case "tools/call":
		return s.handleToolsCall(ctx, req.ID, req.Params)

	default:
		return s.writeError(req.ID, JSONRPCMethodNotFound, fmt.Sprintf("method not found: %s", req.Method))
	}
}

func (s *Server) handleToolsCall(ctx context.Context, id json.RawMessage, rawParams json.RawMessage) error {
	if len(bytes.TrimSpace(rawParams)) == 0 {
		return s.writeError(id, JSONRPCInvalidParams, "missing params for tools/call")
	}
	var params callToolParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return s.writeError(id, JSONRPCInvalidParams, fmt.Sprintf("invalid tools/call params: %v", err))
	}
	toolName := strings.TrimSpace(params.Name)
	if toolName == "" {
		return s.writeError(id, JSONRPCInvalidParams, "tool name is required")
	}

	tool, ok := s.tools[toolName]
	if !ok {
		return s.writeError(id, JSONRPCInvalidParams, fmt.Sprintf("unknown tool: %s", toolName))
	}

	args := bytes.TrimSpace(params.Arguments)
	if len(args) == 0 || bytes.Equal(args, []byte("null")) {
		args = []byte("{}")
	} else if args[0] != '{' {
		return s.writeError(id, JSONRPCInvalidParams, "tool arguments must be a JSON object")
	} else if !json.Valid(args) {
		return s.writeError(id, JSONRPCInvalidParams, "invalid JSON in tool arguments")
	}

	var news []protocol.CrewNews
	var read []string // What was cut off stays unread.
	defer func() {
		if news != nil { // Also with nothing read: it ends a crew_wait.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = s.client.CrewNews(ctx, protocol.CrewNewsParams{Read: read})
		}
	}()
	ctx = context.WithValue(ctx, newsKey{}, &news)
	result, err := tool.call(ctx, args)
	if err != nil {
		var argErr *invalidArgsError
		if errors.As(err, &argErr) {
			return s.writeError(id, JSONRPCInvalidParams, argErr.Error())
		}
		return s.writeResult(id, CallToolResult{
			Content: []ContentBlock{{
				Type: "text",
				Text: textForAgent(err),
			}},
			IsError: true,
		})
	}

	if direct, ok := result.(*CallToolResult); ok && direct != nil {
		return s.writeResult(id, *direct)
	}
	if direct, ok := result.(CallToolResult); ok {
		return s.writeResult(id, direct)
	}

	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return s.writeError(id, JSONRPCInternalError, fmt.Sprintf("encode tool result: %v", err))
	}
	if err := s.writeResult(id, CallToolResult{
		Content: []ContentBlock{{
			Type: "text",
			Text: string(encoded),
		}},
		IsError: false,
	}); err != nil {
		return err
	}
	for _, n := range news {
		if n.ID != "" && bytes.Contains(encoded, []byte(n.ID)) {
			read = append(read, n.ID)
		}
	}
	return nil
}

type newsKey struct{}

// unreadNews returns what the calling thread hasn't read yet from the given
// threads. It counts as read once it is in the tool's output.
func (s *Server) unreadNews(ctx context.Context, until time.Time, threadIDs ...string) []protocol.CrewNews {
	res, _ := s.client.CrewNews(ctx, protocol.CrewNewsParams{ThreadIDs: threadIDs, Until: until}) // An older novad has none.
	if given, ok := ctx.Value(newsKey{}).(*[]protocol.CrewNews); ok {
		*given = append([]protocol.CrewNews{}, res.News...) // Of crew_wait, only the last answer goes out.
	}
	return res.News
}

func (s *Server) writeResult(id json.RawMessage, result any) error {
	return s.writeResponse(jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	})
}

func (s *Server) writeError(id json.RawMessage, code int, message string) error {
	if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	return s.writeResponse(jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &jsonRPCError{
			Code:    code,
			Message: message,
		},
	})
}

func (s *Server) writeResponse(resp jsonRPCResponse) error {
	raw, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("marshal mcp response: %w", err)
	}
	raw = append(raw, '\n')

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.out.Write(raw)
	return err
}

// textForAgent is err with its code, which tells an agent whether it makes sense
// to try again or another way.
func textForAgent(err error) string {
	text := err.Error()
	if rpc := (*protocol.RPCError)(nil); errors.As(err, &rpc) && rpc.Message != "" {
		return strings.Replace(text, rpc.Message, string(rpc.Code)+": "+rpc.Message, 1)
	}
	return text
}
