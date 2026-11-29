package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"capy/internal/protocol"

	"github.com/google/uuid"
)

const (
	ClaudeDriverID = "claude"

	// claudeMaxInlineImageBytes caps inline base64 image blocks in Claude's
	// stream-json user messages at 4 MiB; larger images fall back to file path.
	claudeMaxInlineImageBytes = 4 << 20
)

// ClaudeConfig configures the native Claude Code CLI stdio adapter.
type ClaudeConfig struct {
	BinaryPath        string
	ExtraArgs         []string
	ProbeTimeout      time.Duration
	HeartbeatInterval time.Duration
	Env               map[string]string
}

// ClaudeAdapter drives the local `claude` CLI over `--input-format stream-json`
// and `--output-format stream-json --verbose`.
type ClaudeAdapter struct {
	cfg ClaudeConfig
}

// NewClaudeAdapter creates a ClaudeAdapter with the given config.
func NewClaudeAdapter(cfg ClaudeConfig) *ClaudeAdapter {
	return &ClaudeAdapter{cfg: cfg}
}

func (a *ClaudeAdapter) DriverID() string {
	return ClaudeDriverID
}

func (a *ClaudeAdapter) Capabilities() protocol.ProviderCapabilities {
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
			string(protocol.PermissionPlan),
		},
		EffortLevels: []string{
			string(protocol.EffortLow),
			string(protocol.EffortMedium),
			string(protocol.EffortHigh),
			string(protocol.EffortMax),
		},
		NativePlanMode: true,
	}
}

func (a *ClaudeAdapter) Models(_ context.Context) ([]protocol.ModelInfo, error) {
	return claudeDefaultModels(), nil
}

func claudeDefaultModels() []protocol.ModelInfo {
	return []protocol.ModelInfo{
		{
			ID:              "claude-sonnet-4-6",
			ProviderID:      ClaudeDriverID,
			Name:            "Claude Sonnet 4.6",
			Family:          "claude-4",
			ContextWindow:   200000,
			MaxOutputTokens: 64000,
			SupportsImages:  true,
			SupportsEffort:  true,
			InputCostPer1M:  3.0,
			OutputCostPer1M: 15.0,
			Enabled:         true,
			Favorite:        true,
			Tags:            []string{"default", "coding"},
		},
		{
			ID:              "claude-opus-4-6",
			ProviderID:      ClaudeDriverID,
			Name:            "Claude Opus 4.6",
			Family:          "claude-4",
			ContextWindow:   200000,
			MaxOutputTokens: 64000,
			SupportsImages:  true,
			SupportsEffort:  true,
			InputCostPer1M:  15.0,
			OutputCostPer1M: 75.0,
			Enabled:         true,
			Tags:            []string{"reasoning", "flagship"},
		},
		{
			ID:              "claude-haiku-4-5",
			ProviderID:      ClaudeDriverID,
			Name:            "Claude Haiku 4.5",
			Family:          "claude-4",
			ContextWindow:   200000,
			MaxOutputTokens: 16384,
			SupportsImages:  true,
			SupportsEffort:  false,
			InputCostPer1M:  0.8,
			OutputCostPer1M: 4.0,
			Enabled:         true,
			Tags:            []string{"fast"},
		},
	}
}

// Probe performs a strictly passive check of the Claude Code CLI: resolves the
// binary, checks `--version`, and checks `auth status --json` with a 5s timeout.
// It never launches a Claude session or MCP servers.
func (a *ClaudeAdapter) Probe(ctx context.Context) (protocol.ProviderInfo, error) {
	now := time.Now().UTC()
	info := protocol.ProviderInfo{
		ID:           ClaudeDriverID,
		Name:         "Claude Code",
		DefaultModel: "claude-sonnet-4-6",
		Capabilities: a.Capabilities(),
		Models:       claudeDefaultModels(),
		CheckedAt:    &now,
	}

	bin, err := resolveBinary(a.cfg.BinaryPath, "claude")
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

	// 1. Passive version check.
	verCtx, cancelVer := context.WithTimeout(ctx, timeout)
	defer cancelVer()
	verOut, verErr := a.runPassiveCmd(verCtx, bin, "--version")
	if verErr != nil {
		info.Error = fmt.Sprintf("claude --version failed: %v", verErr)
	} else {
		info.Version = parseVersionLine(verOut)
	}

	// 2. Passive auth status check.
	authCtx, cancelAuth := context.WithTimeout(ctx, timeout)
	defer cancelAuth()
	authOut, authErr := a.runPassiveCmd(authCtx, bin, "auth", "status", "--json")
	if len(authOut) > 0 {
		parseClaudeAuthStatus(authOut, &info)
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

func (a *ClaudeAdapter) runPassiveCmd(ctx context.Context, bin string, args ...string) ([]byte, error) {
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

func parseVersionLine(raw []byte) string {
	line := strings.TrimSpace(string(raw))
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	return line
}

func parseClaudeAuthStatus(raw []byte, info *protocol.ProviderInfo) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		lower := strings.ToLower(string(trimmed))
		if strings.Contains(lower, "logged in") || strings.Contains(lower, "authenticated") {
			info.Authenticated = true
		}
		return
	}

	for _, key := range []string{"loggedIn", "authenticated", "logged_in"} {
		if b, ok := payload[key].(bool); ok {
			info.Authenticated = b
			break
		}
	}
	for _, key := range []string{"email", "accountEmail", "account", "user"} {
		if s, ok := payload[key].(string); ok && strings.TrimSpace(s) != "" {
			info.AccountLabel = strings.TrimSpace(s)
			break
		}
	}
	if info.AccountLabel == "" {
		if acc, ok := payload["account"].(map[string]any); ok {
			if s, ok := acc["email"].(string); ok && s != "" {
				info.AccountLabel = s
			}
		}
	}
	for _, key := range []string{"subscriptionType", "plan", "planType", "billingType", "authMethod"} {
		if s, ok := payload[key].(string); ok && strings.TrimSpace(s) != "" {
			info.PlanLabel = strings.TrimSpace(s)
			break
		}
	}
	if org, ok := payload["orgName"].(string); ok && strings.TrimSpace(org) != "" && info.AccountLabel == "" {
		info.AccountLabel = strings.TrimSpace(org)
	}
}

func claudePermissionMode(mode protocol.PermissionMode) string {
	switch mode {
	case protocol.PermissionAutoEdit:
		return "acceptEdits"
	case protocol.PermissionFullAccess:
		return "bypassPermissions"
	case protocol.PermissionPlan:
		return "plan"
	case protocol.PermissionSupervised:
		return "default"
	default:
		return ""
	}
}

// StartSession launches a persistent Claude Code CLI subprocess speaking
// stream-json NDJSON over stdin/stdout.
func (a *ClaudeAdapter) StartSession(ctx context.Context, req SessionRequest, ctrl *TurnControl) (Session, error) {
	bin, err := resolveBinary(a.cfg.BinaryPath, "claude")
	if err != nil {
		return nil, err
	}
	if ctrl == nil {
		ctrl = NewTurnControl(ctx)
	}

	args := make([]string, 0, len(a.cfg.ExtraArgs)+16+len(req.ExtraArgs))
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args,
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
	)
	if sid := strings.TrimSpace(req.ProviderSessionID); sid != "" {
		args = append(args, "--resume", sid)
	}
	if model := normalizeWireModel(req.Model); model != "" {
		args = append(args, "--model", model)
	}
	if pm := claudePermissionMode(req.PermissionMode); pm != "" {
		args = append(args, "--permission-mode", pm)
	}
	if sp := strings.TrimSpace(req.SystemPrompt); sp != "" {
		args = append(args, "--append-system-prompt", sp)
	}
	if mcp := strings.TrimSpace(req.MCPConfigPath); mcp != "" {
		args = append(args, "--mcp-config", mcp)
	}
	args = append(args, req.ExtraArgs...)

	cmd := exec.Command(bin, args...)
	ConfigureProcessGroup(cmd)
	if req.Cwd != "" {
		cmd.Dir = req.Cwd
	}
	cmd.Env = buildCommandEnv(a.cfg.Env, req.Env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("claude stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("claude stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("claude stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start claude cli: %w", err)
	}
	ctrl.TrackProcess(cmd.Process.Pid)

	hbInterval := req.HeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = a.cfg.HeartbeatInterval
	}
	if hbInterval <= 0 {
		hbInterval = DefaultHeartbeatInterval
	}

	s := &claudeSession{
		cmd:               cmd,
		stdin:             stdin,
		ctrl:              ctrl,
		req:               req,
		providerSessionID: req.ProviderSessionID,
		events:            make(chan AgentEvent, 256),
		stderrBuf:         newTailBuffer(8192),
		done:              make(chan struct{}),
		blocks:            make(map[int]*claudeBlockState),
		openTools:         make(map[string]*claudeOpenTool),
		pendingRequests:   make(map[string]*claudePendingRequest),
		streamedTextMsgs:  make(map[string]bool),
		streamedThinkMsgs: make(map[string]bool),
	}

	ctrl.SetStopHook(s.StopTurn)

	// Drain stderr into bounded tail buffer.
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(s.stderrBuf, stderrPipe)
	}()

	// Watch teardown context cancellation.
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
	return s, nil
}

type claudeBlockState struct {
	BlockType string
	ToolID    string
	ToolName  string
	InputBuf  strings.Builder
}

type claudeOpenTool struct {
	ItemID       string
	ToolCallID   string
	ToolName     string
	Kind         protocol.TurnItemKind
	InputSummary string
	TouchedPaths []string
	StartedAt    time.Time
}

type claudePendingRequest struct {
	RequestID string
	Subtype   string
	ToolName  string
	Input     map[string]any
	Request   protocol.RuntimeRequest
}

type claudeSession struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	ctrl  *TurnControl
	req   SessionRequest

	writeMu sync.Mutex

	stateMu           sync.Mutex
	providerSessionID string
	activeTurnID      string
	activeMessageID   string
	closed            bool
	openTools         map[string]*claudeOpenTool
	pendingRequests   map[string]*claudePendingRequest
	blocks            map[int]*claudeBlockState
	streamedTextMsgs  map[string]bool
	streamedThinkMsgs map[string]bool
	lastUsage         protocol.TokenUsage

	emitMu       sync.RWMutex
	eventsClosed bool
	events       chan AgentEvent

	stderrBuf     *tailBuffer
	stopHeartbeat func()
	done          chan struct{}
}

func (s *claudeSession) Events() <-chan AgentEvent {
	return s.events
}

func (s *claudeSession) ProviderSessionID() string {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.providerSessionID
}

func (s *claudeSession) emit(ev AgentEvent) {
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

func (s *claudeSession) closeEvents() {
	s.emitMu.Lock()
	if !s.eventsClosed {
		s.eventsClosed = true
		close(s.events)
	}
	s.emitMu.Unlock()
}

func (s *claudeSession) writeJSON(v any) error {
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

func (s *claudeSession) SendTurn(ctx context.Context, input TurnInput) error {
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
	s.activeTurnID = turnID
	s.activeMessageID = msgID
	s.blocks = make(map[int]*claudeBlockState)
	s.stateMu.Unlock()

	s.ctrl.BeginTurn(turnID)

	content := buildClaudeUserContent(input)

	payload := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
	if err := s.writeJSON(payload); err != nil {
		s.stateMu.Lock()
		s.activeTurnID = ""
		s.stateMu.Unlock()
		s.ctrl.EndTurn()
		return fmt.Errorf("claude send turn: %w", err)
	}

	s.emit(AgentEvent{
		Kind: EventTurnStarted,
		TurnStarted: &TurnStartedEvent{
			TurnID:    turnID,
			MessageID: msgID,
		},
	})
	if s.ctrl.MarkTurnStarted(turnID) {
		_ = s.sendInterrupt()
	}
	return nil
}

// buildClaudeUserContent constructs multimodal stream-json user content blocks:
// text prompt, inline base64 image blocks for supported images under 4 MiB, and
// local file path references for non-image or oversized attachments.
func buildClaudeUserContent(input TurnInput) []map[string]any {
	content := make([]map[string]any, 0, 1+len(input.Attachments))
	if input.Text != "" {
		content = append(content, map[string]any{
			"type": "text",
			"text": input.Text,
		})
	}
	for _, att := range input.Attachments {
		if imgBlock, ok := buildClaudeImageBlock(att); ok {
			content = append(content, imgBlock)
			continue
		}
		if att.Path != "" {
			label := strings.TrimSpace(att.Filename)
			if label == "" {
				label = filepath.Base(att.Path)
			}
			content = append(content, map[string]any{
				"type": "text",
				"text": fmt.Sprintf("[Attachment: %s (%s)]", label, att.Path),
			})
		} else if label := strings.TrimSpace(att.Filename); label != "" {
			content = append(content, map[string]any{
				"type": "text",
				"text": fmt.Sprintf("[Attachment: %s]", label),
			})
		}
	}
	if len(content) == 0 {
		content = append(content, map[string]any{
			"type": "text",
			"text": input.Text,
		})
	}
	return content
}

func buildClaudeImageBlock(att TurnAttachment) (map[string]any, bool) {
	var data []byte
	if len(att.Data) > 0 {
		if len(att.Data) >= claudeMaxInlineImageBytes {
			return nil, false
		}
		data = att.Data
	} else if att.Path != "" {
		// Quick pre-check: avoid reading large or clearly non-image files.
		prelim := normalizeImageMediaType(att.MimeType, att.Filename, nil)
		explicitNonImage := strings.TrimSpace(att.MimeType) != "" &&
			!strings.HasPrefix(strings.ToLower(strings.TrimSpace(att.MimeType)), "image/") &&
			!strings.HasPrefix(strings.ToLower(strings.TrimSpace(att.MimeType)), "application/octet-stream")
		if explicitNonImage && prelim == "" {
			return nil, false
		}
		info, err := os.Stat(att.Path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() >= claudeMaxInlineImageBytes {
			return nil, false
		}
		raw, err := os.ReadFile(att.Path)
		if err != nil || len(raw) == 0 || len(raw) >= claudeMaxInlineImageBytes {
			return nil, false
		}
		data = raw
	} else {
		return nil, false
	}

	mediaType := normalizeImageMediaType(att.MimeType, att.Filename, data)
	if mediaType == "" {
		return nil, false
	}
	return map[string]any{
		"type": "image",
		"source": map[string]any{
			"type":       "base64",
			"media_type": mediaType,
			"data":       base64.StdEncoding.EncodeToString(data),
		},
	}, true
}

func normalizeImageMediaType(mimeType, filename string, data []byte) string {
	parse := func(raw string) string {
		mt := strings.ToLower(strings.TrimSpace(raw))
		if semi := strings.IndexByte(mt, ';'); semi >= 0 {
			mt = strings.TrimSpace(mt[:semi])
		}
		if mt == "image/jpg" {
			mt = "image/jpeg"
		}
		switch mt {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			return mt
		default:
			return ""
		}
	}

	if mt := parse(mimeType); mt != "" {
		return mt
	}
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(filename))) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	if len(data) > 0 {
		return parse(http.DetectContentType(data))
	}
	return ""
}

func (s *claudeSession) Steer(ctx context.Context, steerID, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Record in at-least-once steer ledger BEFORE writing to subprocess stdin.
	entry := s.ctrl.RecordSteer(steerID, text)

	payload := map[string]any{
		"type":     "user",
		"steer_id": entry.ID,
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": entry.Text},
			},
		},
	}
	if err := s.writeJSON(payload); err != nil {
		return fmt.Errorf("claude steer: %w", err)
	}
	return nil
}

func (s *claudeSession) StopTurn(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.sendInterrupt()
}

func (s *claudeSession) sendInterrupt() error {
	payload := map[string]any{
		"type":       "control_request",
		"request_id": "int_" + uuid.NewString(),
		"request": map[string]any{
			"subtype": "interrupt",
		},
	}
	if err := s.writeJSON(payload); err != nil {
		return fmt.Errorf("claude interrupt: %w", err)
	}
	return nil
}

func (s *claudeSession) RespondRequest(ctx context.Context, reqID string, resolution map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.stateMu.Lock()
	pending, ok := s.pendingRequests[reqID]
	if ok {
		delete(s.pendingRequests, reqID)
	}
	s.stateMu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrRequestNotFound, reqID)
	}

	decision := strings.ToLower(strings.TrimSpace(asString(resolution["decision"])))
	respBody := map[string]any{}

	switch pending.Request.Kind {
	case protocol.RequestKindClarify:
		respBody["behavior"] = "allow"
		updatedInput := make(map[string]any, len(pending.Input)+1)
		for k, v := range pending.Input {
			updatedInput[k] = v
		}
		if answers, exists := resolution["answers"]; exists {
			updatedInput["answers"] = answers
			respBody["answers"] = answers
		}
		respBody["updatedInput"] = updatedInput
	default:
		if decision == "deny" || decision == "reject" || decision == "cancel" {
			respBody["behavior"] = "deny"
			msg := strings.TrimSpace(asString(resolution["note"]))
			if msg == "" {
				msg = "Denied by user"
			}
			respBody["message"] = msg
		} else {
			respBody["behavior"] = "allow"
			if updated, exists := resolution["updatedInput"]; exists {
				respBody["updatedInput"] = updated
			} else if pending.Input != nil {
				respBody["updatedInput"] = pending.Input
			}
			if decision == "always" {
				if rule := strings.TrimSpace(asString(resolution["rulePattern"])); rule != "" {
					respBody["updatedPermissions"] = []map[string]any{
						{"type": "addRules", "ruleContent": rule, "behavior": "allow"},
					}
				}
			}
		}
	}

	frame := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": reqID,
			"response":   respBody,
		},
	}
	if err := s.writeJSON(frame); err != nil {
		return fmt.Errorf("claude respond request: %w", err)
	}
	return nil
}

func (s *claudeSession) Close() error {
	return s.closeInternal(true)
}

func (s *claudeSession) closeInternal(killGroup bool) error {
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

func (s *claudeSession) readLoop(stdout io.Reader, stderrDone <-chan struct{}) {
	defer func() {
		if s.stopHeartbeat != nil {
			s.stopHeartbeat()
		}
		waitErr := s.cmd.Wait()
		<-stderrDone
		s.ctrl.MarkProcessExited()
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
				s.handleLine(trimmed)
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

func (s *claudeSession) settleOnExit(waitErr error) {
	s.stateMu.Lock()
	openTools := s.openTools
	s.openTools = make(map[string]*claudeOpenTool)
	pendingReqs := s.pendingRequests
	s.pendingRequests = make(map[string]*claudePendingRequest)
	activeTurn := s.activeTurnID
	activeMsg := s.activeMessageID
	s.activeTurnID = ""
	s.closed = true
	s.stateMu.Unlock()

	now := time.Now().UTC()
	for _, t := range openTools {
		s.emit(AgentEvent{
			Kind:      EventToolCallUpdate,
			Timestamp: now,
			ToolCallUpdate: &ToolCallUpdateEvent{
				ItemID:     t.ItemID,
				ToolCallID: t.ToolCallID,
				Kind:       t.Kind,
				Phase:      protocol.TurnPhaseFailed,
				ToolName:   t.ToolName,
				Title:      t.ToolName,
				DurationMs: time.Since(t.StartedAt).Milliseconds(),
				Error:      "session exited before tool completed",
			},
		})
	}
	for _, p := range pendingReqs {
		req := p.Request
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

func (s *claudeSession) handleLine(line []byte) {
	var env struct {
		Type      string          `json:"type"`
		Subtype   string          `json:"subtype"`
		SessionID string          `json:"session_id"`
		SteerID   string          `json:"steer_id"`
		Text      string          `json:"text"`
		Model     string          `json:"model"`
		Cwd       string          `json:"cwd"`
		Tools     []string        `json:"tools"`
		Event     json.RawMessage `json:"event"`
		Message   json.RawMessage `json:"message"`
		RequestID string          `json:"request_id"`
		Request   json.RawMessage `json:"request"`
		IsError   bool            `json:"is_error"`
		Result    string          `json:"result"`
		Error     string          `json:"error"`
		CostUSD   float64         `json:"total_cost_usd"`
		Usage     json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(line, &env); err != nil {
		// Ignore non-JSON diagnostic lines written to stdout.
		return
	}

	if env.SessionID != "" {
		s.stateMu.Lock()
		s.providerSessionID = env.SessionID
		s.stateMu.Unlock()
	}

	switch env.Type {
	case "system":
		s.handleSystem(env.Subtype, env.SessionID, env.Model, env.Cwd, env.Tools, env.SteerID, env.Text, line)
	case "stream_event":
		s.handleStreamEvent(env.Event, line)
	case "assistant":
		s.handleAssistant(env.Message, line)
	case "user":
		s.handleUser(env.Message, env.SteerID, line)
	case "control_request":
		s.handleControlRequest(env.RequestID, env.Request, line)
	case "result":
		s.handleResult(env.Subtype, env.IsError, env.Result, env.Error, env.CostUSD, env.Usage, line)
	}
}

func (s *claudeSession) handleSystem(subtype, sessionID, model, cwd string, tools []string, steerID, text string, raw []byte) {
	switch subtype {
	case "init", "":
		if sessionID == "" {
			s.stateMu.Lock()
			sessionID = s.providerSessionID
			s.stateMu.Unlock()
		}
		s.emit(AgentEvent{
			Kind: EventSessionStarted,
			Raw:  append(json.RawMessage(nil), raw...),
			SessionStarted: &SessionStartedEvent{
				ProviderID:        ClaudeDriverID,
				ProviderSessionID: sessionID,
				Model:             model,
				Tools:             tools,
				Cwd:               cwd,
				Resumed:           s.req.ProviderSessionID != "",
			},
		})
	case "steered", "steer_ack":
		acked, ok := s.ctrl.AckSteer(steerID)
		id := steerID
		steerText := text
		if ok {
			id = acked.ID
			if steerText == "" {
				steerText = acked.Text
			}
		}
		s.emit(AgentEvent{
			Kind: EventSteered,
			Raw:  append(json.RawMessage(nil), raw...),
			Steered: &SteeredEvent{
				SteerID: id,
				Text:    steerText,
				TurnID:  s.ctrl.ActiveTurnID(),
			},
		})
	}
}

func (s *claudeSession) handleStreamEvent(rawEvent json.RawMessage, rawLine []byte) {
	if len(rawEvent) == 0 {
		return
	}
	var ev struct {
		Type         string `json:"type"`
		Index        int    `json:"index"`
		ContentBlock struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Message struct {
			ID    string          `json:"id"`
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(rawEvent, &ev); err != nil {
		return
	}

	s.stateMu.Lock()
	msgID := s.activeMessageID
	s.stateMu.Unlock()

	switch ev.Type {
	case "message_start":
		if ev.Message.ID != "" {
			s.stateMu.Lock()
			s.activeMessageID = ev.Message.ID
			msgID = ev.Message.ID
			s.stateMu.Unlock()
		}
		if len(ev.Message.Usage) > 0 {
			if u, ok := parseClaudeUsage(ev.Message.Usage, 0); ok {
				s.mergeAndEmitUsage(u)
			}
		}
	case "content_block_start":
		blk := &claudeBlockState{
			BlockType: ev.ContentBlock.Type,
			ToolID:    ev.ContentBlock.ID,
			ToolName:  ev.ContentBlock.Name,
		}
		s.stateMu.Lock()
		s.blocks[ev.Index] = blk
		s.stateMu.Unlock()
		if blk.BlockType == "tool_use" {
			itemID := blk.ToolID
			if itemID == "" {
				itemID = fmt.Sprintf("tool_%d", ev.Index)
			}
			kind := classifyToolKind(blk.ToolName)
			s.stateMu.Lock()
			s.openTools[itemID] = &claudeOpenTool{
				ItemID:     itemID,
				ToolCallID: itemID,
				ToolName:   blk.ToolName,
				Kind:       kind,
				StartedAt:  time.Now(),
			}
			s.stateMu.Unlock()
			s.emit(AgentEvent{
				Kind: EventToolCallUpdate,
				ToolCallUpdate: &ToolCallUpdateEvent{
					ItemID:     itemID,
					ToolCallID: itemID,
					Kind:       kind,
					Phase:      protocol.TurnPhaseForming,
					ToolName:   blk.ToolName,
					Title:      blk.ToolName,
				},
			})
		}
	case "content_block_delta":
		switch ev.Delta.Type {
		case "text_delta":
			if ev.Delta.Text != "" {
				s.stateMu.Lock()
				if msgID != "" {
					s.streamedTextMsgs[msgID] = true
				}
				s.stateMu.Unlock()
				s.emit(AgentEvent{
					Kind: EventTextDelta,
					Raw:  append(json.RawMessage(nil), rawLine...),
					TextDelta: &TextDeltaEvent{
						MessageID: msgID,
						Index:     ev.Index,
						Delta:     ev.Delta.Text,
					},
				})
			}
		case "thinking_delta":
			if ev.Delta.Thinking != "" {
				s.stateMu.Lock()
				if msgID != "" {
					s.streamedThinkMsgs[msgID] = true
				}
				s.stateMu.Unlock()
				s.emit(AgentEvent{
					Kind: EventReasoningDelta,
					Raw:  append(json.RawMessage(nil), rawLine...),
					ReasoningDelta: &ReasoningDeltaEvent{
						MessageID: msgID,
						Index:     ev.Index,
						Delta:     ev.Delta.Thinking,
					},
				})
			}
		case "input_json_delta":
			s.stateMu.Lock()
			blk := s.blocks[ev.Index]
			var toolID, toolName, partial string
			if blk != nil {
				blk.InputBuf.WriteString(ev.Delta.PartialJSON)
				toolID = blk.ToolID
				toolName = blk.ToolName
				partial = blk.InputBuf.String()
			}
			s.stateMu.Unlock()
			if toolID != "" {
				s.emit(AgentEvent{
					Kind: EventToolCallUpdate,
					ToolCallUpdate: &ToolCallUpdateEvent{
						ItemID:       toolID,
						ToolCallID:   toolID,
						Kind:         classifyToolKind(toolName),
						Phase:        protocol.TurnPhaseForming,
						ToolName:     toolName,
						Title:        toolName,
						InputJSON:    partial,
						InputSummary: truncatePreview(partial, 200),
					},
				})
			}
		}
	case "content_block_stop":
		s.stateMu.Lock()
		blk := s.blocks[ev.Index]
		delete(s.blocks, ev.Index)
		s.stateMu.Unlock()
		if blk != nil && blk.BlockType == "tool_use" && blk.ToolID != "" {
			rawInput := blk.InputBuf.String()
			var parsed map[string]any
			_ = json.Unmarshal([]byte(rawInput), &parsed)
			summary := summarizeToolInput(blk.ToolName, parsed, rawInput)
			paths := extractTouchedPaths(parsed)
			kind := classifyToolKind(blk.ToolName)
			s.stateMu.Lock()
			if ot, ok := s.openTools[blk.ToolID]; ok {
				ot.InputSummary = summary
				ot.TouchedPaths = paths
			}
			s.stateMu.Unlock()
			s.emit(AgentEvent{
				Kind: EventToolCallUpdate,
				ToolCallUpdate: &ToolCallUpdateEvent{
					ItemID:       blk.ToolID,
					ToolCallID:   blk.ToolID,
					Kind:         kind,
					Phase:        protocol.TurnPhaseRunning,
					ToolName:     blk.ToolName,
					Title:        blk.ToolName,
					InputSummary: summary,
					InputJSON:    rawInput,
					TouchedPaths: paths,
				},
			})
		}
	case "message_delta":
		if len(ev.Usage) > 0 {
			if u, ok := parseClaudeUsage(ev.Usage, 0); ok {
				s.mergeAndEmitUsage(u)
			}
		}
	}
}

func (s *claudeSession) handleAssistant(rawMsg json.RawMessage, rawLine []byte) {
	if len(rawMsg) == 0 {
		return
	}
	var msg struct {
		ID      string            `json:"id"`
		Content []json.RawMessage `json:"content"`
		Usage   json.RawMessage   `json:"usage"`
	}
	if err := json.Unmarshal(rawMsg, &msg); err != nil {
		return
	}

	s.stateMu.Lock()
	if msg.ID != "" {
		s.activeMessageID = msg.ID
	}
	msgID := s.activeMessageID
	alreadyStreamedText := s.streamedTextMsgs[msgID]
	alreadyStreamedThink := s.streamedThinkMsgs[msgID]
	s.stateMu.Unlock()

	for idx, rawBlock := range msg.Content {
		var blk struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(rawBlock, &blk); err != nil {
			continue
		}
		switch blk.Type {
		case "text":
			if !alreadyStreamedText && blk.Text != "" {
				s.emit(AgentEvent{
					Kind: EventTextDelta,
					Raw:  append(json.RawMessage(nil), rawLine...),
					TextDelta: &TextDeltaEvent{
						MessageID: msgID,
						Index:     idx,
						Delta:     blk.Text,
						Done:      true,
					},
				})
			}
		case "thinking":
			if !alreadyStreamedThink && blk.Thinking != "" {
				s.emit(AgentEvent{
					Kind: EventReasoningDelta,
					Raw:  append(json.RawMessage(nil), rawLine...),
					ReasoningDelta: &ReasoningDeltaEvent{
						MessageID: msgID,
						Index:     idx,
						Delta:     blk.Thinking,
						Done:      true,
					},
				})
			}
		case "tool_use":
			var parsed map[string]any
			_ = json.Unmarshal(blk.Input, &parsed)
			inputJSON := string(blk.Input)
			summary := summarizeToolInput(blk.Name, parsed, inputJSON)
			paths := extractTouchedPaths(parsed)
			kind := classifyToolKind(blk.Name)

			s.stateMu.Lock()
			if existing, ok := s.openTools[blk.ID]; ok {
				existing.InputSummary = summary
				existing.TouchedPaths = paths
			} else {
				s.openTools[blk.ID] = &claudeOpenTool{
					ItemID:       blk.ID,
					ToolCallID:   blk.ID,
					ToolName:     blk.Name,
					Kind:         kind,
					InputSummary: summary,
					TouchedPaths: paths,
					StartedAt:    time.Now(),
				}
			}
			s.stateMu.Unlock()

			s.emit(AgentEvent{
				Kind: EventToolCallUpdate,
				Raw:  append(json.RawMessage(nil), rawLine...),
				ToolCallUpdate: &ToolCallUpdateEvent{
					ItemID:       blk.ID,
					ToolCallID:   blk.ID,
					Kind:         kind,
					Phase:        protocol.TurnPhaseRunning,
					ToolName:     blk.Name,
					Title:        blk.Name,
					InputSummary: summary,
					InputJSON:    inputJSON,
					TouchedPaths: paths,
				},
			})
		}
	}

	if len(msg.Usage) > 0 {
		if u, ok := parseClaudeUsage(msg.Usage, 0); ok {
			s.mergeAndEmitUsage(u)
		}
	}
}

func (s *claudeSession) handleUser(rawMsg json.RawMessage, steerID string, rawLine []byte) {
	if steerID != "" {
		acked, ok := s.ctrl.AckSteer(steerID)
		text := ""
		if ok {
			text = acked.Text
		}
		s.emit(AgentEvent{
			Kind: EventSteered,
			Raw:  append(json.RawMessage(nil), rawLine...),
			Steered: &SteeredEvent{
				SteerID: steerID,
				Text:    text,
				TurnID:  s.ctrl.ActiveTurnID(),
			},
		})
	}
	if len(rawMsg) == 0 {
		return
	}
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(rawMsg, &msg); err != nil {
		return
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		return
	}

	for _, blk := range blocks {
		if blk.Type != "tool_result" {
			continue
		}
		outputText := extractClaudeContentText(blk.Content)
		s.stateMu.Lock()
		ot := s.openTools[blk.ToolUseID]
		delete(s.openTools, blk.ToolUseID)
		s.stateMu.Unlock()

		kind := protocol.TurnItemToolCall
		toolName := ""
		var durationMs int64
		var paths []string
		if ot != nil {
			kind = ot.Kind
			toolName = ot.ToolName
			durationMs = time.Since(ot.StartedAt).Milliseconds()
			paths = ot.TouchedPaths
		}

		if kind == protocol.TurnItemCommand && outputText != "" {
			s.emit(AgentEvent{
				Kind: EventCommandOutputChunk,
				CommandOutputChunk: &CommandOutputChunkEvent{
					ItemID:     blk.ToolUseID,
					ToolCallID: blk.ToolUseID,
					Stream:     "combined",
					Chunk:      outputText,
					Offset:     0,
					Finished:   true,
				},
			})
		}

		phase := protocol.TurnPhaseDone
		errText := ""
		if blk.IsError {
			phase = protocol.TurnPhaseFailed
			errText = truncatePreview(outputText, 500)
		}
		s.emit(AgentEvent{
			Kind: EventToolCallUpdate,
			Raw:  append(json.RawMessage(nil), rawLine...),
			ToolCallUpdate: &ToolCallUpdateEvent{
				ItemID:        blk.ToolUseID,
				ToolCallID:    blk.ToolUseID,
				Kind:          kind,
				Phase:         phase,
				ToolName:      toolName,
				Title:         toolName,
				OutputPreview: truncatePreview(outputText, 500),
				TouchedPaths:  paths,
				DurationMs:    durationMs,
				Error:         errText,
			},
		})
	}
}

func (s *claudeSession) handleControlRequest(reqID string, rawReq json.RawMessage, rawLine []byte) {
	if reqID == "" {
		reqID = "req_" + uuid.NewString()
	}
	var cr struct {
		Subtype     string         `json:"subtype"`
		ToolName    string         `json:"tool_name"`
		ToolUseID   string         `json:"tool_use_id"`
		Input       map[string]any `json:"input"`
		Description string         `json:"description"`
		Title       string         `json:"title"`
		Questions   []struct {
			ID          string `json:"id"`
			Question    string `json:"question"`
			Prompt      string `json:"prompt"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				ID          string `json:"id"`
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	_ = json.Unmarshal(rawReq, &cr)

	kind := protocol.RequestKindPermission
	if cr.Subtype == "ask_user_question" || cr.Subtype == "clarify" || strings.EqualFold(cr.ToolName, "AskUserQuestion") {
		kind = protocol.RequestKindClarify
	} else if cr.Subtype == "env_request" {
		kind = protocol.RequestKindEnvRequest
	}

	title := cr.Title
	if title == "" {
		if cr.ToolName != "" {
			title = fmt.Sprintf("Allow %s", cr.ToolName)
		} else {
			title = "Permission requested"
		}
	}

	rtReq := protocol.RuntimeRequest{
		ID:          reqID,
		ThreadID:    s.req.ThreadID,
		RunID:       s.req.RunID,
		ToolCallID:  cr.ToolUseID,
		Kind:        kind,
		Status:      protocol.RequestStatusPending,
		Title:       title,
		Description: cr.Description,
		ToolName:    cr.ToolName,
		CreatedAt:   time.Now().UTC(),
	}

	if cr.Input != nil {
		if cmdStr := asString(cr.Input["command"]); cmdStr != "" {
			rtReq.Command = cmdStr
		}
		if pathStr := asString(cr.Input["file_path"]); pathStr != "" {
			rtReq.TargetPath = pathStr
		} else if pathStr := asString(cr.Input["path"]); pathStr != "" {
			rtReq.TargetPath = pathStr
		}
		// Extract AskUserQuestion questions when nested inside tool input.
		if len(cr.Questions) == 0 {
			if rawQs, ok := cr.Input["questions"]; ok {
				if qBytes, err := json.Marshal(rawQs); err == nil {
					_ = json.Unmarshal(qBytes, &cr.Questions)
				}
			}
		}
	}

	for i, q := range cr.Questions {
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
	s.pendingRequests[reqID] = &claudePendingRequest{
		RequestID: reqID,
		Subtype:   cr.Subtype,
		ToolName:  cr.ToolName,
		Input:     cr.Input,
		Request:   rtReq,
	}
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind:           EventRuntimeRequest,
		Raw:            append(json.RawMessage(nil), rawLine...),
		RuntimeRequest: &RuntimeRequestEvent{Request: rtReq},
	})
}

func (s *claudeSession) handleResult(subtype string, isError bool, resultText, errField string, costUSD float64, rawUsage json.RawMessage, rawLine []byte) {
	var finalUsage *protocol.TokenUsage
	if u, ok := parseClaudeUsage(rawUsage, costUSD); ok {
		merged := s.mergeAndEmitUsage(u)
		finalUsage = &merged
	} else if costUSD > 0 {
		s.stateMu.Lock()
		s.lastUsage.EstimatedCostUSD = costUSD
		u := s.lastUsage
		s.stateMu.Unlock()
		finalUsage = &u
		s.emit(AgentEvent{
			Kind:        EventUsageUpdate,
			UsageUpdate: &UsageUpdateEvent{Usage: u},
		})
	}

	s.stateMu.Lock()
	turnID := s.activeTurnID
	msgID := s.activeMessageID
	s.activeTurnID = ""
	openTools := s.openTools
	s.openTools = make(map[string]*claudeOpenTool)
	s.stateMu.Unlock()

	// Settle any remaining open tool calls at turn boundary.
	for _, t := range openTools {
		phase := protocol.TurnPhaseDone
		if isError || subtype == "interrupted" {
			phase = protocol.TurnPhaseFailed
		}
		s.emit(AgentEvent{
			Kind: EventToolCallUpdate,
			ToolCallUpdate: &ToolCallUpdateEvent{
				ItemID:     t.ItemID,
				ToolCallID: t.ToolCallID,
				Kind:       t.Kind,
				Phase:      phase,
				ToolName:   t.ToolName,
				Title:      t.ToolName,
				DurationMs: time.Since(t.StartedAt).Milliseconds(),
			},
		})
	}

	outcome := "settled"
	errMsg := ""
	switch {
	case subtype == "interrupted" || s.ctrl.StopRequested():
		outcome = "interrupted"
	case isError || strings.HasPrefix(subtype, "error"):
		outcome = "error"
		errMsg = errField
		if errMsg == "" {
			errMsg = resultText
		}
		if errMsg == "" {
			errMsg = subtype
		}
	}

	s.emit(AgentEvent{
		Kind: EventTurnCompleted,
		Raw:  append(json.RawMessage(nil), rawLine...),
		TurnCompleted: &TurnCompletedEvent{
			TurnID:     turnID,
			MessageID:  msgID,
			Outcome:    outcome,
			StopReason: subtype,
			Usage:      finalUsage,
			Error:      errMsg,
		},
	})
	s.ctrl.EndTurn()
}

func (s *claudeSession) mergeAndEmitUsage(u protocol.TokenUsage) protocol.TokenUsage {
	s.stateMu.Lock()
	if u.InputTokens > 0 {
		s.lastUsage.InputTokens = u.InputTokens
	}
	if u.OutputTokens > 0 {
		s.lastUsage.OutputTokens = u.OutputTokens
	}
	if u.CacheReadTokens > 0 {
		s.lastUsage.CacheReadTokens = u.CacheReadTokens
	}
	if u.CacheWriteTokens > 0 {
		s.lastUsage.CacheWriteTokens = u.CacheWriteTokens
	}
	if u.EstimatedCostUSD > 0 {
		s.lastUsage.EstimatedCostUSD = u.EstimatedCostUSD
	}
	s.lastUsage.TotalTokens = s.lastUsage.InputTokens + s.lastUsage.OutputTokens + s.lastUsage.CacheReadTokens + s.lastUsage.CacheWriteTokens
	merged := s.lastUsage
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind:        EventUsageUpdate,
		UsageUpdate: &UsageUpdateEvent{Usage: merged},
	})
	return merged
}

func parseClaudeUsage(raw json.RawMessage, costUSD float64) (protocol.TokenUsage, bool) {
	if len(raw) == 0 {
		return protocol.TokenUsage{}, false
	}
	var u struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return protocol.TokenUsage{}, false
	}
	total := u.InputTokens + u.OutputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	if total == 0 && costUSD == 0 {
		return protocol.TokenUsage{}, false
	}
	return protocol.TokenUsage{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
		TotalTokens:      total,
		EstimatedCostUSD: costUSD,
	}, true
}

func extractClaudeContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var sb strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(p.Text)
			}
		}
		return sb.String()
	}
	return string(raw)
}
