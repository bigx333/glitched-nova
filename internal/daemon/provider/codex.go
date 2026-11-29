package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"capy/internal/protocol"

	"github.com/google/uuid"
)

const CodexDriverID = "codex"

// CodexConfig configures the native Codex CLI (`codex app-server`) JSON-RPC 2.0 adapter.
type CodexConfig struct {
	BinaryPath        string
	ExtraArgs         []string
	ProbeTimeout      time.Duration
	HeartbeatInterval time.Duration
	Env               map[string]string
}

// CodexAdapter drives the local `codex app-server` CLI over stdio JSON-RPC 2.0.
type CodexAdapter struct {
	cfg CodexConfig
}

// NewCodexAdapter creates a CodexAdapter with the given config.
func NewCodexAdapter(cfg CodexConfig) *CodexAdapter {
	return &CodexAdapter{cfg: cfg}
}

func (a *CodexAdapter) DriverID() string {
	return CodexDriverID
}

func (a *CodexAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{
		Streaming:       true,
		Reasoning:       true,
		ToolUse:         true,
		Images:          true,
		SteerInFlight:   true,
		StopTurnInPlace: true,
		ResumeSession:   true,
		ForkSession:     false,
		RollbackTurn:    false,
		Prewarm:         true,
		PermissionModes: []string{
			string(protocol.PermissionSupervised),
			string(protocol.PermissionAutoEdit),
			string(protocol.PermissionFullAccess),
		},
		EffortLevels: []string{
			string(protocol.EffortMinimal),
			string(protocol.EffortLow),
			string(protocol.EffortMedium),
			string(protocol.EffortHigh),
			string(protocol.EffortXHigh),
		},
		NativePlanMode: false,
	}
}

func (a *CodexAdapter) Models(_ context.Context) ([]protocol.ModelInfo, error) {
	return codexDefaultModels(), nil
}

func codexDefaultModels() []protocol.ModelInfo {
	return []protocol.ModelInfo{
		{
			ID:              "gpt-5.4",
			ProviderID:      CodexDriverID,
			Name:            "GPT-5.4",
			Family:          "gpt-5",
			ContextWindow:   400000,
			MaxOutputTokens: 128000,
			SupportsImages:  true,
			SupportsEffort:  true,
			InputCostPer1M:  2.5,
			OutputCostPer1M: 10.0,
			Enabled:         true,
			Favorite:        true,
			Tags:            []string{"default", "coding"},
		},
		{
			ID:              "gpt-5.3-codex",
			ProviderID:      CodexDriverID,
			Name:            "GPT-5.3 Codex",
			Family:          "codex",
			ContextWindow:   272000,
			MaxOutputTokens: 128000,
			SupportsImages:  true,
			SupportsEffort:  true,
			InputCostPer1M:  2.0,
			OutputCostPer1M: 8.0,
			Enabled:         true,
			Tags:            []string{"coding", "agentic"},
		},
		{
			ID:              "gpt-5.2-codex",
			ProviderID:      CodexDriverID,
			Name:            "GPT-5.2 Codex",
			Family:          "codex",
			ContextWindow:   272000,
			MaxOutputTokens: 128000,
			SupportsImages:  true,
			SupportsEffort:  true,
			InputCostPer1M:  1.75,
			OutputCostPer1M: 7.0,
			Enabled:         true,
			Tags:            []string{"coding"},
		},
		{
			ID:              "o4-mini",
			ProviderID:      CodexDriverID,
			Name:            "o4-mini",
			Family:          "o-series",
			ContextWindow:   200000,
			MaxOutputTokens: 100000,
			SupportsImages:  true,
			SupportsEffort:  true,
			InputCostPer1M:  1.1,
			OutputCostPer1M: 4.4,
			Enabled:         true,
			Tags:            []string{"fast", "reasoning"},
		},
	}
}

// Probe performs a strictly passive check of the Codex CLI: resolves the binary,
// runs `codex --version`, and runs `codex login status` with a 5s timeout.
// It never starts `codex app-server`.
func (a *CodexAdapter) Probe(ctx context.Context) (protocol.ProviderInfo, error) {
	now := time.Now().UTC()
	info := protocol.ProviderInfo{
		ID:           CodexDriverID,
		Name:         "Codex",
		DefaultModel: "gpt-5.4",
		Capabilities: a.Capabilities(),
		Models:       codexDefaultModels(),
		CheckedAt:    &now,
	}

	bin, err := resolveBinary(a.cfg.BinaryPath, "codex")
	if err != nil {
		info.Available = false
		info.Error = err.Error()
		return info, nil
	}
	info.BinaryPath = bin
	info.Available = true

	timeout := a.cfg.ProbeTimeout
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}

	verCtx, cancelVer := context.WithTimeout(ctx, timeout)
	defer cancelVer()
	verOut, verErr := a.runPassiveCmd(verCtx, bin, "--version")
	if verErr != nil {
		info.Error = fmt.Sprintf("codex --version failed: %v", verErr)
	} else {
		info.Version = parseVersionLine(verOut)
	}

	authCtx, cancelAuth := context.WithTimeout(ctx, timeout)
	defer cancelAuth()
	authOut, authErr := a.runPassiveCmd(authCtx, bin, "login", "status")
	if len(authOut) > 0 {
		parseCodexLoginStatus(authOut, &info)
	}
	if authErr != nil && !info.Authenticated {
		if info.Error == "" {
			msg := strings.TrimSpace(string(authOut))
			if msg == "" {
				msg = authErr.Error()
			}
			info.Error = msg
		}
	}

	return info, nil
}

func (a *CodexAdapter) runPassiveCmd(ctx context.Context, bin string, args ...string) ([]byte, error) {
	fullArgs := make([]string, 0, len(a.cfg.ExtraArgs)+len(args))
	fullArgs = append(fullArgs, a.cfg.ExtraArgs...)
	fullArgs = append(fullArgs, args...)
	cmd := exec.CommandContext(ctx, bin, fullArgs...)
	ConfigureProcessGroup(cmd)
	if len(a.cfg.Env) > 0 {
		cmd.Env = buildCommandEnv(a.cfg.Env)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if stdout.Len() > 0 {
			return stdout.Bytes(), err
		}
		if stderr.Len() > 0 {
			return stderr.Bytes(), err
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func parseCodexLoginStatus(raw []byte, info *protocol.ProviderInfo) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}

	// Support JSON output if future Codex versions emit JSON.
	if trimmed[0] == '{' {
		var payload map[string]any
		if err := json.Unmarshal(trimmed, &payload); err == nil {
			for _, key := range []string{"loggedIn", "authenticated", "logged_in"} {
				if b, ok := payload[key].(bool); ok {
					info.Authenticated = b
					break
				}
			}
			for _, key := range []string{"email", "account", "user"} {
				if s, ok := payload[key].(string); ok && strings.TrimSpace(s) != "" {
					info.AccountLabel = strings.TrimSpace(s)
					break
				}
			}
			for _, key := range []string{"plan", "planType", "authMode"} {
				if s, ok := payload[key].(string); ok && strings.TrimSpace(s) != "" {
					info.PlanLabel = strings.TrimSpace(s)
					break
				}
			}
			return
		}
	}

	text := strings.TrimSpace(string(trimmed))
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "not logged in") || strings.Contains(lower, "unauthenticated"):
		info.Authenticated = false
	case strings.Contains(lower, "logged in"):
		info.Authenticated = true
		if strings.Contains(lower, "chatgpt") {
			info.PlanLabel = "ChatGPT"
		} else if strings.Contains(lower, "api key") {
			info.PlanLabel = "API key"
		}
		// Extract email if present in line.
		for _, tok := range strings.Fields(text) {
			clean := strings.Trim(tok, "(),.;:\"'<>")
			if strings.Contains(clean, "@") && strings.Contains(clean, ".") {
				info.AccountLabel = clean
				break
			}
		}
		if info.AccountLabel == "" {
			info.AccountLabel = parseVersionLine(trimmed)
		}
	}
}

func codexApprovalAndSandbox(mode protocol.PermissionMode) (approvalPolicy, sandbox string) {
	switch mode {
	case protocol.PermissionFullAccess:
		return "never", "danger-full-access"
	case protocol.PermissionAutoEdit:
		return "on-request", "workspace-write"
	case protocol.PermissionSupervised:
		return "untrusted", "workspace-write"
	default:
		return "on-request", "workspace-write"
	}
}

// StartSession launches `codex app-server` over stdio JSON-RPC 2.0, completes
// the `initialize` / `initialized` handshake, and starts or resumes a thread.
func (a *CodexAdapter) StartSession(ctx context.Context, req SessionRequest, ctrl *TurnControl) (Session, error) {
	bin, err := resolveBinary(a.cfg.BinaryPath, "codex")
	if err != nil {
		return nil, err
	}
	if ctrl == nil {
		ctrl = NewTurnControl(ctx)
	}

	args := make([]string, 0, len(a.cfg.ExtraArgs)+1+len(req.ExtraArgs))
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, "app-server")
	args = append(args, req.ExtraArgs...)

	cmd := exec.Command(bin, args...)
	ConfigureProcessGroup(cmd)
	if req.Cwd != "" {
		cmd.Dir = req.Cwd
	}
	cmd.Env = buildCommandEnv(a.cfg.Env, req.Env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codex stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("codex stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("codex stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start codex app-server: %w", err)
	}
	ctrl.TrackProcess(cmd.Process.Pid)

	hbInterval := req.HeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = a.cfg.HeartbeatInterval
	}
	if hbInterval <= 0 {
		hbInterval = DefaultHeartbeatInterval
	}

	s := &codexSession{
		cmd:               cmd,
		stdin:             stdin,
		ctrl:              ctrl,
		req:               req,
		providerSessionID: req.ProviderSessionID,
		events:            make(chan AgentEvent, 256),
		stderrBuf:         newTailBuffer(8192),
		done:              make(chan struct{}),
		pendingRPC:        make(map[int64]chan codexRPCResponse),
		serverRequests:    make(map[string]*codexPendingRequest),
		openItems:         make(map[string]*codexOpenItem),
		streamedTextItems: make(map[string]bool),
		cmdOffsets:        make(map[string]int64),
	}

	ctrl.SetStopHook(s.StopTurn)

	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(s.stderrBuf, stderrPipe)
	}()

	go func() {
		select {
		case <-ctrl.Context().Done():
			_ = s.closeInternal(true)
		case <-s.done:
		}
	}()

	s.stopHeartbeat = StartHeartbeat(ctrl.Context(), ctrl, hbInterval, func(ev AgentEvent) {
		ev.ThreadID = s.req.ThreadID
		ev.RunID = s.req.RunID
		s.emit(ev)
	})

	go s.readLoop(stdout, stderrDone)

	// Complete JSON-RPC handshake + thread start/resume.
	if err := s.handshake(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}

	return s, nil
}

type codexRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *codexRPCError) Error() string {
	return fmt.Sprintf("codex rpc error %d: %s", e.Code, e.Message)
}

type codexRPCResponse struct {
	Result json.RawMessage
	Err    error
}

type codexPendingRequest struct {
	ReqID   string
	RawID   json.RawMessage
	Method  string
	Request protocol.RuntimeRequest
}

type codexOpenItem struct {
	ItemID       string
	Kind         protocol.TurnItemKind
	ToolName     string
	Title        string
	InputSummary string
	TouchedPaths []string
	StartedAt    time.Time
}

type codexSession struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	ctrl  *TurnControl
	req   SessionRequest

	nextID  atomic.Int64
	writeMu sync.Mutex

	rpcMu      sync.Mutex
	pendingRPC map[int64]chan codexRPCResponse

	stateMu           sync.Mutex
	providerSessionID string
	activeTurnID      string
	activeMessageID   string
	turnStartedEmit   string
	closed            bool
	serverRequests    map[string]*codexPendingRequest
	openItems         map[string]*codexOpenItem
	streamedTextItems map[string]bool
	cmdOffsets        map[string]int64

	emitMu       sync.RWMutex
	eventsClosed bool
	events       chan AgentEvent

	stderrBuf     *tailBuffer
	stopHeartbeat func()
	done          chan struct{}
}

func (s *codexSession) Events() <-chan AgentEvent {
	return s.events
}

func (s *codexSession) ProviderSessionID() string {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.providerSessionID
}

func (s *codexSession) emit(ev AgentEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.ThreadID == "" {
		ev.ThreadID = s.req.ThreadID
	}
	if ev.RunID == "" {
		ev.RunID = s.req.RunID
	}

	s.emitMu.RLock()
	defer s.emitMu.RUnlock()
	if s.eventsClosed {
		return
	}
	select {
	case s.events <- ev:
	case <-s.done:
	}
}

func (s *codexSession) closeEvents() {
	s.emitMu.Lock()
	if !s.eventsClosed {
		s.eventsClosed = true
		close(s.events)
	}
	s.emitMu.Unlock()
}

func (s *codexSession) writeFrame(v any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.stateMu.Lock()
	closed := s.closed
	s.stateMu.Unlock()
	if closed {
		return ErrSessionClosed
	}

	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = s.stdin.Write(data)
	return err
}

func (s *codexSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.nextID.Add(1)
	ch := make(chan codexRPCResponse, 1)

	s.rpcMu.Lock()
	s.pendingRPC[id] = ch
	s.rpcMu.Unlock()

	frame := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		frame["params"] = params
	}
	if err := s.writeFrame(frame); err != nil {
		s.rpcMu.Lock()
		delete(s.pendingRPC, id)
		s.rpcMu.Unlock()
		return nil, err
	}

	select {
	case resp := <-ch:
		return resp.Result, resp.Err
	case <-ctx.Done():
		s.rpcMu.Lock()
		delete(s.pendingRPC, id)
		s.rpcMu.Unlock()
		return nil, ctx.Err()
	case <-s.done:
		return nil, ErrSessionClosed
	}
}

func (s *codexSession) notify(method string, params any) error {
	frame := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		frame["params"] = params
	}
	return s.writeFrame(frame)
}

func (s *codexSession) handshake(ctx context.Context) error {
	_, err := s.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "capy",
			"version": "0.1.0",
		},
	})
	if err != nil {
		return fmt.Errorf("codex initialize: %w", err)
	}
	if err := s.notify("initialized", map[string]any{}); err != nil {
		return fmt.Errorf("codex initialized notification: %w", err)
	}

	approvalPolicy, sandbox := codexApprovalAndSandbox(s.req.PermissionMode)
	model := normalizeWireModel(s.req.Model)

	var res json.RawMessage
	resumed := false
	if sid := strings.TrimSpace(s.req.ProviderSessionID); sid != "" {
		resumed = true
		params := map[string]any{
			"threadId": sid,
		}
		if s.req.Cwd != "" {
			params["cwd"] = s.req.Cwd
		}
		if model != "" {
			params["model"] = model
		}
		res, err = s.call(ctx, "thread/resume", params)
		if err != nil {
			return fmt.Errorf("codex thread/resume: %w", err)
		}
	} else {
		params := map[string]any{
			"approvalPolicy": approvalPolicy,
			"sandbox":        sandbox,
		}
		if s.req.Cwd != "" {
			params["cwd"] = s.req.Cwd
		}
		if model != "" {
			params["model"] = model
		}
		if sp := strings.TrimSpace(s.req.SystemPrompt); sp != "" {
			params["developerInstructions"] = sp
		}
		res, err = s.call(ctx, "thread/start", params)
		if err != nil {
			return fmt.Errorf("codex thread/start: %w", err)
		}
	}

	var threadResp struct {
		ThreadID string `json:"threadId"`
		Model    string `json:"model"`
		Cwd      string `json:"cwd"`
		Thread   struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Cwd   string `json:"cwd"`
		} `json:"thread"`
	}
	_ = json.Unmarshal(res, &threadResp)

	sid := threadResp.Thread.ID
	if sid == "" {
		sid = threadResp.ThreadID
	}
	if sid == "" {
		sid = s.req.ProviderSessionID
	}
	resolvedModel := threadResp.Thread.Model
	if resolvedModel == "" {
		resolvedModel = threadResp.Model
	}
	if resolvedModel == "" {
		resolvedModel = model
	}
	resolvedCwd := threadResp.Thread.Cwd
	if resolvedCwd == "" {
		resolvedCwd = threadResp.Cwd
	}
	if resolvedCwd == "" {
		resolvedCwd = s.req.Cwd
	}

	s.stateMu.Lock()
	s.providerSessionID = sid
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind: EventSessionStarted,
		Raw:  res,
		SessionStarted: &SessionStartedEvent{
			ProviderID:        CodexDriverID,
			ProviderSessionID: sid,
			Model:             resolvedModel,
			Cwd:               resolvedCwd,
			Resumed:           resumed,
		},
	})
	return nil
}

// ListModels queries the running app-server via `model/list`, falling back to
// the static Codex catalog if the server does not support it or returns empty.
func (s *codexSession) ListModels(ctx context.Context) ([]protocol.ModelInfo, error) {
	res, err := s.call(ctx, "model/list", map[string]any{})
	if err != nil {
		return codexDefaultModels(), nil
	}
	var payload struct {
		Data   []codexWireModel `json:"data"`
		Models []codexWireModel `json:"models"`
	}
	if err := json.Unmarshal(res, &payload); err != nil {
		return codexDefaultModels(), nil
	}
	wire := payload.Data
	if len(wire) == 0 {
		wire = payload.Models
	}
	if len(wire) == 0 {
		return codexDefaultModels(), nil
	}
	out := make([]protocol.ModelInfo, 0, len(wire))
	for _, m := range wire {
		id := m.ID
		if id == "" {
			id = m.Model
		}
		if id == "" {
			continue
		}
		name := m.DisplayName
		if name == "" {
			name = id
		}
		out = append(out, protocol.ModelInfo{
			ID:             id,
			ProviderID:     CodexDriverID,
			Name:           name,
			Family:         "codex",
			ContextWindow:  m.ContextWindow,
			SupportsImages: true,
			SupportsEffort: true,
			Enabled:        true,
		})
	}
	if len(out) == 0 {
		return codexDefaultModels(), nil
	}
	return out, nil
}

type codexWireModel struct {
	ID            string `json:"id"`
	Model         string `json:"model"`
	DisplayName   string `json:"displayName"`
	ContextWindow int64  `json:"contextWindow"`
}

func (s *codexSession) SendTurn(ctx context.Context, input TurnInput) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	turnID := input.TurnID
	if turnID == "" {
		turnID = "turn_" + uuid.NewString()
	}
	msgID := input.MessageID
	if msgID == "" {
		msgID = "msg_" + uuid.NewString()
	}

	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		return ErrSessionClosed
	}
	threadID := s.providerSessionID
	s.activeTurnID = turnID
	s.activeMessageID = msgID
	s.turnStartedEmit = ""
	s.stateMu.Unlock()

	s.ctrl.BeginTurn(turnID)

	inputs := make([]map[string]any, 0, 1+len(input.Attachments))
	if input.Text != "" || len(input.Attachments) == 0 {
		inputs = append(inputs, map[string]any{
			"type": "text",
			"text": input.Text,
		})
	}
	for _, att := range input.Attachments {
		if att.Path != "" && strings.HasPrefix(att.MimeType, "image/") {
			inputs = append(inputs, map[string]any{
				"type": "localImage",
				"path": att.Path,
			})
		} else if att.Path != "" {
			inputs = append(inputs, map[string]any{
				"type": "text",
				"text": fmt.Sprintf("[Attachment: %s (%s)]", att.Filename, att.Path),
			})
		}
	}

	params := map[string]any{
		"threadId": threadID,
		"input":    inputs,
	}
	if model := normalizeWireModel(input.Model); model != "" {
		params["model"] = model
	}
	if input.Effort != "" {
		params["effort"] = string(input.Effort)
	}

	res, err := s.call(ctx, "turn/start", params)
	if err != nil {
		s.stateMu.Lock()
		s.activeTurnID = ""
		s.stateMu.Unlock()
		s.ctrl.EndTurn()
		return fmt.Errorf("codex turn/start: %w", err)
	}

	var startResp struct {
		TurnID string `json:"turnId"`
		Turn   struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(res, &startResp)
	if startResp.Turn.ID != "" {
		turnID = startResp.Turn.ID
	} else if startResp.TurnID != "" {
		turnID = startResp.TurnID
	}

	shouldEmit := false
	s.stateMu.Lock()
	s.activeTurnID = turnID
	if s.turnStartedEmit != turnID {
		s.turnStartedEmit = turnID
		shouldEmit = true
	}
	s.stateMu.Unlock()

	if shouldEmit {
		s.emit(AgentEvent{
			Kind: EventTurnStarted,
			TurnStarted: &TurnStartedEvent{
				TurnID:    turnID,
				MessageID: msgID,
			},
		})
	}
	if s.ctrl.MarkTurnStarted(turnID) {
		_ = s.StopTurn(context.Background())
	}
	return nil
}

func (s *codexSession) Steer(ctx context.Context, steerID, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Record in at-least-once steer ledger BEFORE RPC dispatch.
	entry := s.ctrl.RecordSteer(steerID, text)

	s.stateMu.Lock()
	threadID := s.providerSessionID
	turnID := s.activeTurnID
	s.stateMu.Unlock()

	params := map[string]any{
		"threadId": threadID,
		"input": []map[string]any{
			{"type": "text", "text": entry.Text},
		},
	}
	if turnID != "" {
		params["expectedTurnId"] = turnID
	}

	if _, err := s.call(ctx, "turn/steer", params); err != nil {
		return fmt.Errorf("codex turn/steer: %w", err)
	}

	s.ctrl.AckSteer(entry.ID)
	s.emit(AgentEvent{
		Kind: EventSteered,
		Steered: &SteeredEvent{
			SteerID: entry.ID,
			Text:    entry.Text,
			TurnID:  turnID,
		},
	})
	return nil
}

func (s *codexSession) StopTurn(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.stateMu.Lock()
	threadID := s.providerSessionID
	turnID := s.activeTurnID
	s.stateMu.Unlock()

	params := map[string]any{
		"threadId": threadID,
	}
	if turnID != "" {
		params["turnId"] = turnID
	}
	_, err := s.call(ctx, "turn/interrupt", params)
	if err != nil {
		return fmt.Errorf("codex turn/interrupt: %w", err)
	}
	return nil
}

func (s *codexSession) RespondRequest(ctx context.Context, reqID string, resolution map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.stateMu.Lock()
	pending, ok := s.serverRequests[reqID]
	if ok {
		delete(s.serverRequests, reqID)
	}
	s.stateMu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrRequestNotFound, reqID)
	}

	var result map[string]any
	switch pending.Request.Kind {
	case protocol.RequestKindClarify:
		result = map[string]any{
			"answers": resolution["answers"],
		}
	default:
		decision := strings.ToLower(strings.TrimSpace(asString(resolution["decision"])))
		codexDecision := "decline"
		switch decision {
		case "allow", "accept", "approve":
			codexDecision = "accept"
		case "always", "acceptforsession", "accept_for_session":
			codexDecision = "acceptForSession"
		case "cancel":
			codexDecision = "cancel"
		default:
			codexDecision = "decline"
		}
		result = map[string]any{
			"decision": codexDecision,
		}
		if note := strings.TrimSpace(asString(resolution["note"])); note != "" {
			result["note"] = note
		}
	}

	respFrame := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  map[string]any  `json:"result"`
	}{
		JSONRPC: "2.0",
		ID:      pending.RawID,
		Result:  result,
	}
	if err := s.writeFrame(respFrame); err != nil {
		return fmt.Errorf("codex respond request: %w", err)
	}
	return nil
}

func (s *codexSession) Close() error {
	return s.closeInternal(true)
}

func (s *codexSession) closeInternal(killGroup bool) error {
	s.stateMu.Lock()
	alreadyClosed := s.closed
	s.closed = true
	s.stateMu.Unlock()

	if !alreadyClosed {
		s.writeMu.Lock()
		_ = s.stdin.Close()
		s.writeMu.Unlock()
	}

	if killGroup {
		_ = s.ctrl.KillProcessGroup()
	}
	<-s.done
	return nil
}

func (s *codexSession) readLoop(stdout io.Reader, stderrDone <-chan struct{}) {
	defer func() {
		if s.stopHeartbeat != nil {
			s.stopHeartbeat()
		}
		waitErr := s.cmd.Wait()
		<-stderrDone
		s.ctrl.MarkProcessExited()
		s.failPendingRPCs(ErrSessionClosed)
		s.settleOnExit(waitErr)
		close(s.done)
		s.closeEvents()
	}()

	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				s.handleMessage(trimmed)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.emit(AgentEvent{
					Kind: EventError,
					Error: &ErrorEvent{
						Code:    "stdout_read_error",
						Message: err.Error(),
						Fatal:   true,
					},
				})
			}
			return
		}
	}
}

func (s *codexSession) failPendingRPCs(err error) {
	s.rpcMu.Lock()
	pending := s.pendingRPC
	s.pendingRPC = make(map[int64]chan codexRPCResponse)
	s.rpcMu.Unlock()

	for _, ch := range pending {
		select {
		case ch <- codexRPCResponse{Err: err}:
		default:
		}
	}
}

func (s *codexSession) settleOnExit(waitErr error) {
	s.stateMu.Lock()
	openItems := s.openItems
	s.openItems = make(map[string]*codexOpenItem)
	serverReqs := s.serverRequests
	s.serverRequests = make(map[string]*codexPendingRequest)
	activeTurn := s.activeTurnID
	activeMsg := s.activeMessageID
	s.activeTurnID = ""
	s.closed = true
	s.stateMu.Unlock()

	now := time.Now().UTC()
	for _, it := range openItems {
		s.emit(AgentEvent{
			Kind:      EventToolCallUpdate,
			Timestamp: now,
			ToolCallUpdate: &ToolCallUpdateEvent{
				ItemID:     it.ItemID,
				ToolCallID: it.ItemID,
				Kind:       it.Kind,
				Phase:      protocol.TurnPhaseFailed,
				ToolName:   it.ToolName,
				Title:      it.Title,
				DurationMs: time.Since(it.StartedAt).Milliseconds(),
				Error:      "session exited before item completed",
			},
		})
	}
	for _, sr := range serverReqs {
		req := sr.Request
		req.Status = protocol.RequestStatusCanceled
		s.emit(AgentEvent{
			Kind:           EventRuntimeRequest,
			Timestamp:      now,
			RuntimeRequest: &RuntimeRequestEvent{Request: req},
		})
	}

	if activeTurn == "" {
		return
	}

	stderrText := s.stderrBuf.String()
	switch {
	case s.ctrl.Context().Err() != nil:
		s.emit(AgentEvent{
			Kind: EventTurnCompleted,
			TurnCompleted: &TurnCompletedEvent{
				TurnID:    activeTurn,
				MessageID: activeMsg,
				Outcome:   "aborted",
			},
		})
	case s.ctrl.StopRequested():
		s.emit(AgentEvent{
			Kind: EventTurnCompleted,
			TurnCompleted: &TurnCompletedEvent{
				TurnID:    activeTurn,
				MessageID: activeMsg,
				Outcome:   "interrupted",
			},
		})
	case waitErr != nil:
		msg := waitErr.Error()
		if stderrText != "" {
			msg = fmt.Sprintf("%s: %s", msg, stderrText)
		}
		s.emit(AgentEvent{
			Kind: EventError,
			Error: &ErrorEvent{
				Code:    "process_exited",
				Message: msg,
				Fatal:   true,
				Stderr:  stderrText,
			},
		})
		s.emit(AgentEvent{
			Kind: EventTurnCompleted,
			TurnCompleted: &TurnCompletedEvent{
				TurnID:    activeTurn,
				MessageID: activeMsg,
				Outcome:   "error",
				Error:     msg,
			},
		})
	default:
		s.emit(AgentEvent{
			Kind: EventTurnCompleted,
			TurnCompleted: &TurnCompletedEvent{
				TurnID:    activeTurn,
				MessageID: activeMsg,
				Outcome:   "settled",
			},
		})
	}
	s.ctrl.EndTurn()
}

func (s *codexSession) handleMessage(line []byte) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *codexRPCError  `json:"error"`
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}

	hasID := len(msg.ID) > 0 && string(bytes.TrimSpace(msg.ID)) != "null"
	hasMethod := msg.Method != ""

	switch {
	case hasID && !hasMethod:
		// Response to our outgoing JSON-RPC request.
		var id int64
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			return
		}
		s.rpcMu.Lock()
		ch, ok := s.pendingRPC[id]
		if ok {
			delete(s.pendingRPC, id)
		}
		s.rpcMu.Unlock()
		if ok {
			resp := codexRPCResponse{Result: msg.Result}
			if msg.Error != nil {
				resp.Err = msg.Error
			}
			ch <- resp
		}
	case hasID && hasMethod:
		// Server-initiated request (approval or user input).
		s.handleServerRequest(msg.ID, msg.Method, msg.Params, line)
	case !hasID && hasMethod:
		// Server notification.
		s.handleNotification(msg.Method, msg.Params, line)
	}
}

func (s *codexSession) handleServerRequest(rawID json.RawMessage, method string, params json.RawMessage, rawLine []byte) {
	reqID := "codex_req_" + strings.Trim(string(bytes.TrimSpace(rawID)), `"`)
	var p struct {
		ItemID      string   `json:"itemId"`
		CallID      string   `json:"callId"`
		TurnID      string   `json:"turnId"`
		Command     any      `json:"command"`
		Cwd         string   `json:"cwd"`
		Reason      string   `json:"reason"`
		Description string   `json:"description"`
		FilePath    string   `json:"filePath"`
		GrantRoot   string   `json:"grantRoot"`
		Paths       []string `json:"paths"`
		Questions   []struct {
			ID          string `json:"id"`
			Question    string `json:"question"`
			Prompt      string `json:"prompt"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				ID          string `json:"id"`
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	_ = json.Unmarshal(params, &p)

	kind := protocol.RequestKindPermission
	toolName := "commandExecution"
	title := "Approval required"

	switch method {
	case "item/commandExecution/requestApproval", "execCommandApproval":
		toolName = "commandExecution"
		title = "Allow command execution"
	case "item/fileChange/requestApproval", "applyPatchApproval":
		toolName = "fileChange"
		title = "Allow file changes"
	case "item/tool/requestUserInput":
		kind = protocol.RequestKindClarify
		toolName = "requestUserInput"
		title = "Input requested"
	default:
		toolName = method
	}

	cmdStr := formatCodexCommand(p.Command)
	targetPath := p.FilePath
	if targetPath == "" && p.GrantRoot != "" {
		targetPath = p.GrantRoot
	}
	if targetPath == "" && len(p.Paths) > 0 {
		targetPath = p.Paths[0]
	}
	desc := p.Reason
	if desc == "" {
		desc = p.Description
	}
	toolCallID := p.ItemID
	if toolCallID == "" {
		toolCallID = p.CallID
	}

	rtReq := protocol.RuntimeRequest{
		ID:          reqID,
		ThreadID:    s.req.ThreadID,
		RunID:       s.req.RunID,
		ToolCallID:  toolCallID,
		Kind:        kind,
		Status:      protocol.RequestStatusPending,
		Title:       title,
		Description: desc,
		ToolName:    toolName,
		Command:     cmdStr,
		TargetPath:  targetPath,
		CreatedAt:   time.Now().UTC(),
	}

	for i, q := range p.Questions {
		qid := q.ID
		if qid == "" {
			qid = fmt.Sprintf("q_%d", i+1)
		}
		prompt := q.Prompt
		if prompt == "" {
			prompt = q.Question
		}
		cq := protocol.ClarifyQuestion{
			ID:          qid,
			Prompt:      prompt,
			MultiSelect: q.MultiSelect,
			AllowOther:  true,
		}
		for j, o := range q.Options {
			oid := o.ID
			if oid == "" {
				oid = fmt.Sprintf("opt_%d", j+1)
			}
			cq.Options = append(cq.Options, protocol.ClarifyOption{
				ID:          oid,
				Label:       o.Label,
				Description: o.Description,
			})
		}
		rtReq.Questions = append(rtReq.Questions, cq)
	}

	s.stateMu.Lock()
	s.serverRequests[reqID] = &codexPendingRequest{
		ReqID:   reqID,
		RawID:   append(json.RawMessage(nil), rawID...),
		Method:  method,
		Request: rtReq,
	}
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind:           EventRuntimeRequest,
		Raw:            append(json.RawMessage(nil), rawLine...),
		RuntimeRequest: &RuntimeRequestEvent{Request: rtReq},
	})
}

func (s *codexSession) handleNotification(method string, params json.RawMessage, rawLine []byte) {
	switch method {
	case "turn/started":
		var p struct {
			TurnID string `json:"turnId"`
			Turn   struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(params, &p)
		tid := p.Turn.ID
		if tid == "" {
			tid = p.TurnID
		}
		s.stateMu.Lock()
		if tid == "" {
			tid = s.activeTurnID
		}
		s.activeTurnID = tid
		msgID := s.activeMessageID
		shouldEmit := s.turnStartedEmit != tid
		if shouldEmit {
			s.turnStartedEmit = tid
		}
		s.stateMu.Unlock()
		if shouldEmit {
			s.emit(AgentEvent{
				Kind: EventTurnStarted,
				Raw:  append(json.RawMessage(nil), rawLine...),
				TurnStarted: &TurnStartedEvent{
					TurnID:    tid,
					MessageID: msgID,
				},
			})
		}
		if s.ctrl.MarkTurnStarted(tid) {
			go func() { _ = s.StopTurn(context.Background()) }()
		}

	case "item/started":
		s.handleItemStarted(params, rawLine)

	case "item/agentMessage/delta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Delta == "" {
			return
		}
		s.stateMu.Lock()
		msgID := s.activeMessageID
		if p.ItemID != "" {
			s.streamedTextItems[p.ItemID] = true
		}
		s.stateMu.Unlock()
		s.emit(AgentEvent{
			Kind: EventTextDelta,
			Raw:  append(json.RawMessage(nil), rawLine...),
			TextDelta: &TextDeltaEvent{
				MessageID: msgID,
				Delta:     p.Delta,
			},
		})

	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Delta == "" {
			return
		}
		s.stateMu.Lock()
		msgID := s.activeMessageID
		s.stateMu.Unlock()
		s.emit(AgentEvent{
			Kind: EventReasoningDelta,
			Raw:  append(json.RawMessage(nil), rawLine...),
			ReasoningDelta: &ReasoningDeltaEvent{
				MessageID: msgID,
				Delta:     p.Delta,
			},
		})

	case "item/commandExecution/outputDelta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
			Stream string `json:"stream"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Delta == "" {
			return
		}
		stream := p.Stream
		if stream == "" {
			stream = "combined"
		}
		s.stateMu.Lock()
		offset := s.cmdOffsets[p.ItemID]
		s.cmdOffsets[p.ItemID] = offset + int64(len(p.Delta))
		s.stateMu.Unlock()
		s.emit(AgentEvent{
			Kind: EventCommandOutputChunk,
			Raw:  append(json.RawMessage(nil), rawLine...),
			CommandOutputChunk: &CommandOutputChunkEvent{
				ItemID:     p.ItemID,
				ToolCallID: p.ItemID,
				Stream:     stream,
				Chunk:      p.Delta,
				Offset:     offset,
			},
		})

	case "item/fileChange/outputDelta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Delta == "" {
			return
		}
		s.emit(AgentEvent{
			Kind: EventToolCallUpdate,
			Raw:  append(json.RawMessage(nil), rawLine...),
			ToolCallUpdate: &ToolCallUpdateEvent{
				ItemID:        p.ItemID,
				ToolCallID:    p.ItemID,
				Kind:          protocol.TurnItemFileEdit,
				Phase:         protocol.TurnPhaseRunning,
				ToolName:      "fileChange",
				Title:         "File changes",
				OutputPreview: truncatePreview(p.Delta, 500),
			},
		})

	case "item/completed":
		s.handleItemCompleted(params, rawLine)

	case "thread/tokenUsage/updated", "turn/usage":
		s.handleUsageNotification(params, rawLine)

	case "turn/completed":
		s.handleTurnCompleted(params, rawLine)

	case "error":
		var p struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
			Error     struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(params, &p)
		msg := p.Message
		if msg == "" {
			msg = p.Error.Message
		}
		if msg == "" {
			msg = string(params)
		}
		s.emit(AgentEvent{
			Kind: EventError,
			Raw:  append(json.RawMessage(nil), rawLine...),
			Error: &ErrorEvent{
				Code:      p.Code,
				Message:   msg,
				Retryable: p.Retryable,
			},
		})
	}
}

type codexItemPayload struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	Status           string `json:"status"`
	Text             string `json:"text"`
	Command          any    `json:"command"`
	AggregatedOutput string `json:"aggregatedOutput"`
	ExitCode         *int   `json:"exitCode"`
	DurationMs       int64  `json:"durationMs"`
	Server           string `json:"server"`
	Tool             string `json:"tool"`
	Query            string `json:"query"`
	Error            string `json:"error"`
	Changes          []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	} `json:"changes"`
}

func (s *codexSession) handleItemStarted(params json.RawMessage, rawLine []byte) {
	var wrapper struct {
		Item codexItemPayload `json:"item"`
	}
	if err := json.Unmarshal(params, &wrapper); err != nil {
		return
	}
	it := wrapper.Item
	if it.ID == "" {
		return
	}
	if it.Type == "agentMessage" || it.Type == "userMessage" || it.Type == "reasoning" {
		return
	}

	kind, toolName, title, summary, paths := describeCodexItem(it)
	s.stateMu.Lock()
	s.openItems[it.ID] = &codexOpenItem{
		ItemID:       it.ID,
		Kind:         kind,
		ToolName:     toolName,
		Title:        title,
		InputSummary: summary,
		TouchedPaths: paths,
		StartedAt:    time.Now(),
	}
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind: EventToolCallUpdate,
		Raw:  append(json.RawMessage(nil), rawLine...),
		ToolCallUpdate: &ToolCallUpdateEvent{
			ItemID:       it.ID,
			ToolCallID:   it.ID,
			Kind:         kind,
			Phase:        protocol.TurnPhaseRunning,
			ToolName:     toolName,
			Title:        title,
			InputSummary: summary,
			TouchedPaths: paths,
		},
	})
}

func (s *codexSession) handleItemCompleted(params json.RawMessage, rawLine []byte) {
	var wrapper struct {
		Item codexItemPayload `json:"item"`
	}
	if err := json.Unmarshal(params, &wrapper); err != nil {
		return
	}
	it := wrapper.Item
	if it.ID == "" {
		return
	}

	if it.Type == "agentMessage" {
		s.stateMu.Lock()
		alreadyStreamed := s.streamedTextItems[it.ID]
		msgID := s.activeMessageID
		s.stateMu.Unlock()
		if !alreadyStreamed && it.Text != "" {
			s.emit(AgentEvent{
				Kind: EventTextDelta,
				Raw:  append(json.RawMessage(nil), rawLine...),
				TextDelta: &TextDeltaEvent{
					MessageID: msgID,
					Delta:     it.Text,
					Done:      true,
				},
			})
		}
		return
	}
	if it.Type == "userMessage" || it.Type == "reasoning" {
		return
	}

	kind, toolName, title, summary, paths := describeCodexItem(it)

	s.stateMu.Lock()
	prev := s.openItems[it.ID]
	delete(s.openItems, it.ID)
	s.stateMu.Unlock()

	dur := it.DurationMs
	if dur == 0 && prev != nil {
		dur = time.Since(prev.StartedAt).Milliseconds()
	}
	if summary == "" && prev != nil {
		summary = prev.InputSummary
	}
	if len(paths) == 0 && prev != nil {
		paths = prev.TouchedPaths
	}

	phase := protocol.TurnPhaseDone
	errText := it.Error
	if strings.EqualFold(it.Status, "failed") || strings.EqualFold(it.Status, "declined") || (it.ExitCode != nil && *it.ExitCode != 0) {
		phase = protocol.TurnPhaseFailed
		if errText == "" && it.ExitCode != nil {
			errText = fmt.Sprintf("exit code %d", *it.ExitCode)
		}
	}

	if kind == protocol.TurnItemCommand && it.AggregatedOutput != "" {
		s.stateMu.Lock()
		prevOff := s.cmdOffsets[it.ID]
		s.stateMu.Unlock()
		if prevOff == 0 {
			s.emit(AgentEvent{
				Kind: EventCommandOutputChunk,
				CommandOutputChunk: &CommandOutputChunkEvent{
					ItemID:     it.ID,
					ToolCallID: it.ID,
					Stream:     "combined",
					Chunk:      it.AggregatedOutput,
					Offset:     0,
					Finished:   true,
					ExitCode:   it.ExitCode,
				},
			})
		}
	}

	s.emit(AgentEvent{
		Kind: EventToolCallUpdate,
		Raw:  append(json.RawMessage(nil), rawLine...),
		ToolCallUpdate: &ToolCallUpdateEvent{
			ItemID:        it.ID,
			ToolCallID:    it.ID,
			Kind:          kind,
			Phase:         phase,
			ToolName:      toolName,
			Title:         title,
			InputSummary:  summary,
			OutputPreview: truncatePreview(it.AggregatedOutput, 500),
			TouchedPaths:  paths,
			ExitCode:      it.ExitCode,
			DurationMs:    dur,
			Error:         errText,
		},
	})
}

func (s *codexSession) handleUsageNotification(params json.RawMessage, rawLine []byte) {
	var p struct {
		TokenUsage struct {
			Total struct {
				InputTokens           int64 `json:"inputTokens"`
				CachedInputTokens     int64 `json:"cachedInputTokens"`
				OutputTokens          int64 `json:"outputTokens"`
				ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
				TotalTokens           int64 `json:"totalTokens"`
			} `json:"total"`
			ModelContextWindow int64 `json:"modelContextWindow"`
		} `json:"tokenUsage"`
		InputTokens     int64 `json:"inputTokens"`
		OutputTokens    int64 `json:"outputTokens"`
		CachedTokens    int64 `json:"cachedInputTokens"`
		ReasoningTokens int64 `json:"reasoningOutputTokens"`
		TotalTokens     int64 `json:"totalTokens"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}

	u := protocol.TokenUsage{
		InputTokens:     p.TokenUsage.Total.InputTokens,
		OutputTokens:    p.TokenUsage.Total.OutputTokens,
		CacheReadTokens: p.TokenUsage.Total.CachedInputTokens,
		ReasoningTokens: p.TokenUsage.Total.ReasoningOutputTokens,
		TotalTokens:     p.TokenUsage.Total.TotalTokens,
	}
	if u.TotalTokens == 0 && (p.InputTokens > 0 || p.OutputTokens > 0 || p.TotalTokens > 0) {
		u.InputTokens = p.InputTokens
		u.OutputTokens = p.OutputTokens
		u.CacheReadTokens = p.CachedTokens
		u.ReasoningTokens = p.ReasoningTokens
		u.TotalTokens = p.TotalTokens
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}

	var ctxUsage *protocol.ContextUsage
	if p.TokenUsage.ModelContextWindow > 0 {
		pct := float64(u.TotalTokens) / float64(p.TokenUsage.ModelContextWindow) * 100
		ctxUsage = &protocol.ContextUsage{
			UsedTokens:  u.TotalTokens,
			LimitTokens: p.TokenUsage.ModelContextWindow,
			PercentUsed: pct,
		}
	}

	s.emit(AgentEvent{
		Kind: EventUsageUpdate,
		Raw:  append(json.RawMessage(nil), rawLine...),
		UsageUpdate: &UsageUpdateEvent{
			Usage:        u,
			ContextUsage: ctxUsage,
		},
	})
}

func (s *codexSession) handleTurnCompleted(params json.RawMessage, rawLine []byte) {
	var p struct {
		TurnID string `json:"turnId"`
		Status string `json:"status"`
		Turn   struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(params, &p)

	s.stateMu.Lock()
	turnID := p.Turn.ID
	if turnID == "" {
		turnID = p.TurnID
	}
	if turnID == "" {
		turnID = s.activeTurnID
	}
	msgID := s.activeMessageID
	s.activeTurnID = ""
	openItems := s.openItems
	s.openItems = make(map[string]*codexOpenItem)
	s.stateMu.Unlock()

	status := p.Turn.Status
	if status == "" {
		status = p.Status
	}

	for _, it := range openItems {
		phase := protocol.TurnPhaseDone
		if status == "failed" || status == "interrupted" {
			phase = protocol.TurnPhaseFailed
		}
		s.emit(AgentEvent{
			Kind: EventToolCallUpdate,
			ToolCallUpdate: &ToolCallUpdateEvent{
				ItemID:     it.ItemID,
				ToolCallID: it.ItemID,
				Kind:       it.Kind,
				Phase:      phase,
				ToolName:   it.ToolName,
				Title:      it.Title,
				DurationMs: time.Since(it.StartedAt).Milliseconds(),
			},
		})
	}

	outcome := "settled"
	errMsg := ""
	switch strings.ToLower(status) {
	case "interrupted", "cancelled", "canceled":
		outcome = "interrupted"
	case "failed", "error":
		outcome = "error"
		if p.Turn.Error != nil {
			errMsg = p.Turn.Error.Message
		}
	default:
		if s.ctrl.StopRequested() {
			outcome = "interrupted"
		}
	}

	s.emit(AgentEvent{
		Kind: EventTurnCompleted,
		Raw:  append(json.RawMessage(nil), rawLine...),
		TurnCompleted: &TurnCompletedEvent{
			TurnID:     turnID,
			MessageID:  msgID,
			Outcome:    outcome,
			StopReason: status,
			Error:      errMsg,
		},
	})
	s.ctrl.EndTurn()
}

func describeCodexItem(it codexItemPayload) (protocol.TurnItemKind, string, string, string, []string) {
	switch it.Type {
	case "commandExecution":
		cmd := formatCodexCommand(it.Command)
		return protocol.TurnItemCommand, "commandExecution", "Run command", truncatePreview(cmd, 200), nil
	case "fileChange":
		paths := make([]string, 0, len(it.Changes))
		for _, c := range it.Changes {
			if c.Path != "" {
				paths = append(paths, c.Path)
			}
		}
		summary := strings.Join(paths, ", ")
		return protocol.TurnItemFileEdit, "fileChange", "Edit files", truncatePreview(summary, 200), paths
	case "mcpToolCall":
		name := it.Tool
		if it.Server != "" {
			name = "mcp__" + it.Server + "__" + it.Tool
		}
		return protocol.TurnItemMCPTool, name, name, name, nil
	case "webSearch":
		return protocol.TurnItemWebSearch, "webSearch", "Web search", truncatePreview(it.Query, 200), nil
	default:
		kind := classifyToolKind(it.Type)
		return kind, it.Type, it.Type, "", nil
	}
}

func formatCodexCommand(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	default:
		return ""
	}
}
