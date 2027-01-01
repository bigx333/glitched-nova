package provider

import (
	"bufio"
	"bytes"
	"cmp"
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
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"glitched-nova/internal/protocol"

	"github.com/google/uuid"
)

const (
	// AntigravityDriverID is the provider driver ID for Google Antigravity (`agy acp`).
	AntigravityDriverID = "antigravity"

	acpProtocolVersion     = 1
	acpMaxInlineImageBytes = 4 << 20
	defaultAntigravityHint = "Run 'agy acp --login' to authenticate."
)

// ACPConfig configures a generic Agent Client Protocol (ACP) JSON-RPC 2.0 stdio adapter.
// Future ACP-compatible CLIs can instantiate NewACPAdapter directly with their own binary and args.
type ACPConfig struct {
	DriverID              string
	DisplayName           string
	BinaryPath            string
	DefaultBinary         string
	BaseArgs              []string
	FullAccessArgs        []string
	ExtraArgs             []string
	ProbeTimeout          time.Duration
	ModelDiscoveryTimeout time.Duration
	KillGrace             time.Duration
	HeartbeatInterval     time.Duration
	LoginHint             string
	Env                   map[string]string
}

// AntigravityConfig configures the Google Antigravity (`agy acp`) ACP provider adapter.
type AntigravityConfig struct {
	BinaryPath            string
	BaseArgs              []string
	ExtraArgs             []string
	ProbeTimeout          time.Duration
	ModelDiscoveryTimeout time.Duration
	KillGrace             time.Duration
	HeartbeatInterval     time.Duration
	LoginHint             string
	Env                   map[string]string
}

// ACPAdapter drives an ACP-compatible CLI agent over stdio JSON-RPC 2.0 NDJSON.
type ACPAdapter struct {
	cfg ACPConfig

	mu           sync.RWMutex
	cachedModels []protocol.ModelInfo
	defaultModel string
	cachedLoaded bool
}

// NewAntigravityAdapter creates an ACPAdapter preconfigured for Google Antigravity (`agy acp --stdio`).
func NewAntigravityAdapter(cfg AntigravityConfig) *ACPAdapter {
	baseArgs := cfg.BaseArgs
	if len(baseArgs) == 0 {
		baseArgs = []string{"acp", "--stdio"}
	}
	loginHint := strings.TrimSpace(cfg.LoginHint)
	if loginHint == "" {
		loginHint = defaultAntigravityHint
	}
	return NewACPAdapter(ACPConfig{
		DriverID:              AntigravityDriverID,
		DisplayName:           "Antigravity",
		BinaryPath:            cfg.BinaryPath,
		DefaultBinary:         "agy",
		BaseArgs:              baseArgs,
		FullAccessArgs:        []string{"--dangerously-skip-permissions"},
		ExtraArgs:             cfg.ExtraArgs,
		ProbeTimeout:          cfg.ProbeTimeout,
		ModelDiscoveryTimeout: cfg.ModelDiscoveryTimeout,
		KillGrace:             cfg.KillGrace,
		HeartbeatInterval:     cfg.HeartbeatInterval,
		LoginHint:             loginHint,
		Env:                   cfg.Env,
	})
}

// NewACPAdapter creates a reusable ACPAdapter with normalized defaults.
func NewACPAdapter(cfg ACPConfig) *ACPAdapter {
	if strings.TrimSpace(cfg.DriverID) == "" {
		cfg.DriverID = AntigravityDriverID
	}
	if strings.TrimSpace(cfg.DisplayName) == "" {
		if cfg.DriverID == AntigravityDriverID {
			cfg.DisplayName = "Antigravity"
		} else {
			cfg.DisplayName = strings.ToUpper(cfg.DriverID[:1]) + cfg.DriverID[1:]
		}
	}
	if strings.TrimSpace(cfg.DefaultBinary) == "" {
		if cfg.DriverID == AntigravityDriverID {
			cfg.DefaultBinary = "agy"
		} else {
			cfg.DefaultBinary = cfg.DriverID
		}
	}
	if len(cfg.BaseArgs) == 0 && cfg.DefaultBinary == "agy" {
		cfg.BaseArgs = []string{"acp", "--stdio"}
	}
	if strings.TrimSpace(cfg.LoginHint) == "" && cfg.DefaultBinary == "agy" {
		cfg.LoginHint = defaultAntigravityHint
	}
	return &ACPAdapter{cfg: cfg}
}

func (a *ACPAdapter) DriverID() string {
	return a.cfg.DriverID
}

func (a *ACPAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{
		Streaming:       true,
		Reasoning:       true,
		ToolUse:         true,
		Images:          true,
		SteerInFlight:   false,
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

// CachedModels returns the most recently discovered live ACP models and default model.
func (a *ACPAdapter) CachedModels() ([]protocol.ModelInfo, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.cachedModels) == 0 {
		return nil, a.defaultModel
	}
	out := make([]protocol.ModelInfo, len(a.cachedModels))
	copy(out, a.cachedModels)
	return out, a.defaultModel
}

func (a *ACPAdapter) setCachedModels(models []protocol.ModelInfo, defaultModel string) {
	cloned := make([]protocol.ModelInfo, len(models))
	copy(cloned, models)
	a.mu.Lock()
	a.cachedModels = cloned
	a.defaultModel = strings.TrimSpace(defaultModel)
	a.cachedLoaded = true
	a.mu.Unlock()
}

func (a *ACPAdapter) observeSessionModel(modelID string) {
	modelID = normalizeWireModel(modelID)
	if modelID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, m := range a.cachedModels {
		if m.ID == modelID {
			return
		}
	}
	a.cachedModels = append(a.cachedModels, protocol.ModelInfo{
		ID:             modelID,
		ProviderID:     a.DriverID(),
		Name:           modelID,
		Family:         acpModelFamily(modelID),
		SupportsImages: true,
		SupportsEffort: true,
		Enabled:        true,
	})
	if a.defaultModel == "" {
		a.defaultModel = modelID
	}
}

func (a *ACPAdapter) probeTimeout() time.Duration {
	if a.cfg.ProbeTimeout > 0 {
		return a.cfg.ProbeTimeout
	}
	return DefaultProbeTimeout
}

func (a *ACPAdapter) modelDiscoveryTimeout() time.Duration {
	if a.cfg.ModelDiscoveryTimeout > 0 {
		return a.cfg.ModelDiscoveryTimeout
	}
	return DefaultModelDiscoveryTimeout
}

func (a *ACPAdapter) killGrace() time.Duration {
	if a.cfg.KillGrace > 0 {
		return a.cfg.KillGrace
	}
	return DefaultKillGrace
}

func (a *ACPAdapter) loginHint() string {
	if h := strings.TrimSpace(a.cfg.LoginHint); h != "" {
		return h
	}
	return fmt.Sprintf("Authenticate %s before starting a session.", a.cfg.DisplayName)
}

// Models returns live-discovered ACP models, probing on demand if not yet cached.
func (a *ACPAdapter) Models(ctx context.Context) ([]protocol.ModelInfo, error) {
	a.mu.RLock()
	if a.cachedLoaded {
		out := make([]protocol.ModelInfo, len(a.cachedModels))
		copy(out, a.cachedModels)
		a.mu.RUnlock()
		return out, nil
	}
	a.mu.RUnlock()

	bin, err := resolveBinary(a.cfg.BinaryPath, a.cfg.DefaultBinary)
	if err != nil {
		a.setCachedModels(nil, "")
		return nil, nil
	}

	discCtx, cancel := context.WithTimeout(ctx, a.modelDiscoveryTimeout())
	defer cancel()

	res := a.probeACP(discCtx, bin)
	if !res.authenticated {
		a.setCachedModels(nil, "")
		return nil, nil
	}
	a.setCachedModels(res.models, res.defaultModel)
	out := make([]protocol.ModelInfo, len(res.models))
	copy(out, res.models)
	return out, nil
}

// Probe checks binary availability, passive `--version`, and runs a short-lived
// ACP stdio `initialize` -> `session/new` probe to verify authentication and
// discover live models.
func (a *ACPAdapter) Probe(ctx context.Context) (protocol.ProviderInfo, error) {
	now := time.Now().UTC()
	info := protocol.ProviderInfo{
		ID:           a.DriverID(),
		Name:         a.cfg.DisplayName,
		Capabilities: a.Capabilities(),
		CheckedAt:    &now,
	}

	bin, err := resolveBinary(a.cfg.BinaryPath, a.cfg.DefaultBinary)
	if err != nil {
		a.setCachedModels(nil, "")
		info.Available = false
		info.Error = err.Error()
		return info, nil
	}
	info.BinaryPath = bin
	info.Available = true

	// 1. Passive version check.
	verCtx, cancelVer := context.WithTimeout(ctx, a.probeTimeout())
	defer cancelVer()
	verOut, verErr := a.runPassiveVersionCmd(verCtx, bin)
	if verErr == nil {
		info.Version = parseVersionLine(verOut)
	}

	// 2. Short-lived ACP stdio probe (`initialize` -> `session/new`).
	discCtx, cancelDisc := context.WithTimeout(ctx, a.modelDiscoveryTimeout())
	defer cancelDisc()

	probeRes := a.probeACP(discCtx, bin)
	if info.Version == "" && probeRes.agentVersion != "" {
		info.Version = probeRes.agentVersion
	}
	info.Authenticated = probeRes.authenticated
	if probeRes.authenticated {
		a.setCachedModels(probeRes.models, probeRes.defaultModel)
		info.Models = probeRes.models
		info.DefaultModel = probeRes.defaultModel
	} else {
		a.setCachedModels(nil, "")
		if probeRes.errMsg != "" {
			info.Error = probeRes.errMsg
		} else if verErr != nil {
			info.Error = fmt.Sprintf("%s --version failed: %v", a.cfg.DefaultBinary, verErr)
		}
	}

	return info, nil
}

func (a *ACPAdapter) runPassiveVersionCmd(ctx context.Context, bin string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, "--version")
	ConfigureProcessGroup(cmd)
	cmd.Env = buildCommandEnv(a.cfg.Env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if stdout.Len() > 0 {
		return stdout.Bytes(), err
	}
	if stderr.Len() > 0 {
		return stderr.Bytes(), err
	}
	return nil, err
}

// --- ACP Wire Types ---

type acpRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *acpRPCError) Error() string {
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

func (e *acpRPCError) isAuthError() bool {
	if e == nil {
		return false
	}
	if e.Code == -32000 {
		return true
	}
	lower := strings.ToLower(e.Message)
	return strings.Contains(lower, "auth") ||
		strings.Contains(lower, "login") ||
		strings.Contains(lower, "sign in") ||
		strings.Contains(lower, "credential") ||
		strings.Contains(lower, "unauthorized")
}

type acpInitializeResult struct {
	ProtocolVersion   int                  `json:"protocolVersion"`
	AgentCapabilities acpAgentCapabilities `json:"agentCapabilities"`
	AgentInfo         *acpImplementation   `json:"agentInfo,omitempty"`
	AuthMethods       []acpAuthMethod      `json:"authMethods,omitempty"`
}

type acpImplementation struct {
	Name    string `json:"name,omitempty"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version,omitempty"`
}

type acpAuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type acpAgentCapabilities struct {
	LoadSession        bool                  `json:"loadSession"`
	PromptCapabilities acpPromptCapabilities `json:"promptCapabilities"`
	MCPCapabilities    acpMCPCapabilities    `json:"mcpCapabilities"`
	Meta               struct {
		Antigravity struct {
			TurnUsage    bool `json:"turnUsage"`
			SystemPrompt struct {
				Append bool `json:"append"`
			} `json:"systemPrompt"`
		} `json:"antigravity"`
	} `json:"_meta"`
}

type acpPromptCapabilities struct {
	Image           *bool `json:"image,omitempty"`
	Audio           *bool `json:"audio,omitempty"`
	EmbeddedContext *bool `json:"embeddedContext,omitempty"`
}

type acpMCPCapabilities struct {
	HTTP bool `json:"http"`
	SSE  bool `json:"sse"`
}

type acpConfigOption struct {
	ID           string            `json:"id"`
	Name         string            `json:"name,omitempty"`
	Description  string            `json:"description,omitempty"`
	Category     string            `json:"category,omitempty"`
	Type         string            `json:"type,omitempty"`
	CurrentValue string            `json:"currentValue,omitempty"`
	Options      []json.RawMessage `json:"options,omitempty"`
}

type acpConfigSelectValue struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type acpConfigSelectGroup struct {
	Group   string                 `json:"group"`
	Name    string                 `json:"name,omitempty"`
	Options []acpConfigSelectValue `json:"options,omitempty"`
}

type acpModelInfoWire struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type acpModelsState struct {
	CurrentModelID  string             `json:"currentModelId,omitempty"`
	AvailableModels []acpModelInfoWire `json:"availableModels,omitempty"`
}

type acpModeInfoWire struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type acpModesState struct {
	CurrentModeID  string            `json:"currentModeId,omitempty"`
	AvailableModes []acpModeInfoWire `json:"availableModes,omitempty"`
}

// IsAntigravityGeminiModel reports whether model names a Gemini model on
// Antigravity. Non-Gemini models on Antigravity (such as Claude) are excluded
// from automatic idle compaction.
func IsAntigravityGeminiModel(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gemini")
}

type acpAvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type acpSessionResult struct {
	SessionID         string                `json:"sessionId,omitempty"`
	ConfigOptions     []acpConfigOption     `json:"configOptions,omitempty"`
	Models            *acpModelsState       `json:"models,omitempty"`
	Modes             *acpModesState        `json:"modes,omitempty"`
	AvailableCommands []acpAvailableCommand `json:"availableCommands,omitempty"`
}

type acpPermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name,omitempty"`
	Kind     string `json:"kind,omitempty"` // allow_once | allow_always | reject_once | reject_always
}

type acpToolLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

type acpNameValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// --- Probe Implementation ---

type acpProbeOutcome struct {
	authenticated bool
	agentVersion  string
	models        []protocol.ModelInfo
	defaultModel  string
	errMsg        string
}

func (a *ACPAdapter) probeACP(ctx context.Context, bin string) acpProbeOutcome {
	args := make([]string, 0, len(a.cfg.BaseArgs)+len(a.cfg.ExtraArgs))
	args = append(args, a.cfg.BaseArgs...)
	args = append(args, a.cfg.ExtraArgs...)

	cmd := exec.Command(bin, args...)
	ConfigureProcessGroup(cmd)
	cmd.Env = buildCommandEnv(a.cfg.Env)

	cwd := resolveACPCwd("")
	if cwd != "" {
		cmd.Dir = cwd
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return acpProbeOutcome{errMsg: fmt.Sprintf("acp probe stdin pipe: %v", err)}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return acpProbeOutcome{errMsg: fmt.Sprintf("acp probe stdout pipe: %v", err)}
	}
	stderrBuf := newTailBuffer(4096)
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		return acpProbeOutcome{errMsg: fmt.Sprintf("start %s acp probe: %v", a.cfg.DefaultBinary, err)}
	}

	ctrl := NewTurnControl(ctx)
	ctrl.SetKillGrace(300 * time.Millisecond)
	ctrl.TrackProcess(cmd.Process.Pid)

	cleanup := func() {
		_ = stdin.Close()
		_ = ctrl.KillProcessGroup()
		_ = cmd.Wait()
		ctrl.MarkProcessExited()
	}

	resCh := make(chan acpProbeOutcome, 1)
	go func() {
		defer close(resCh)
		reader := bufio.NewReaderSize(stdout, 64*1024)
		var nextID int64

		writeJSON := func(v any) error {
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			b = append(b, '\n')
			_, err = stdin.Write(b)
			return err
		}

		call := func(method string, params any) (json.RawMessage, error) {
			nextID++
			reqID := nextID
			frame := map[string]any{
				"jsonrpc": "2.0",
				"id":      reqID,
				"method":  method,
			}
			if params != nil {
				frame["params"] = params
			}
			if err := writeJSON(frame); err != nil {
				return nil, err
			}
			for {
				line, err := reader.ReadBytes('\n')
				if len(line) > 0 {
					trimmed := bytes.TrimSpace(line)
					if len(trimmed) > 0 {
						var env struct {
							ID     json.RawMessage `json:"id"`
							Method string          `json:"method"`
							Result json.RawMessage `json:"result"`
							Error  *acpRPCError    `json:"error"`
						}
						if json.Unmarshal(trimmed, &env) == nil {
							hasID := len(env.ID) > 0 && string(bytes.TrimSpace(env.ID)) != "null"
							if hasID && env.Method != "" {
								// Defensive reply to any server-initiated request during probe.
								_ = writeJSON(map[string]any{
									"jsonrpc": "2.0",
									"id":      env.ID,
									"error":   &acpRPCError{Code: -32601, Message: "unsupported method during probe: " + env.Method},
								})
								continue
							}
							if hasID && env.Method == "" {
								var gotID int64
								if json.Unmarshal(env.ID, &gotID) == nil && gotID == reqID {
									if env.Error != nil {
										return nil, env.Error
									}
									return env.Result, nil
								}
							}
						}
					}
				}
				if err != nil {
					return nil, err
				}
			}
		}

		initRaw, err := call("initialize", acpInitializeParams())
		if err != nil {
			resCh <- a.classifyProbeError(err, nil, stderrBuf.String())
			return
		}
		var initResp acpInitializeResult
		_ = json.Unmarshal(initRaw, &initResp)

		var agentVer string
		if initResp.AgentInfo != nil {
			agentVer = strings.TrimSpace(initResp.AgentInfo.Version)
		}

		sessRaw, err := call("session/new", map[string]any{
			"cwd":        cwd,
			"mcpServers": []any{},
		})
		if err != nil {
			out := a.classifyProbeError(err, initResp.AuthMethods, stderrBuf.String())
			out.agentVersion = agentVer
			resCh <- out
			return
		}

		var sessResp acpSessionResult
		_ = json.Unmarshal(sessRaw, &sessResp)

		supportsImages := true
		if initResp.AgentCapabilities.PromptCapabilities.Image != nil {
			supportsImages = *initResp.AgentCapabilities.PromptCapabilities.Image
		}
		models, defModel := parseACPModels(a.DriverID(), sessResp, supportsImages)
		resCh <- acpProbeOutcome{
			authenticated: true,
			agentVersion:  agentVer,
			models:        models,
			defaultModel:  defModel,
		}
	}()

	select {
	case <-ctx.Done():
		cleanup()
		msg := ctx.Err().Error()
		if st := stderrBuf.String(); st != "" {
			msg = fmt.Sprintf("%s: %s", msg, truncatePreview(st, 300))
		}
		return acpProbeOutcome{errMsg: msg}
	case res := <-resCh:
		cleanup()
		return res
	}
}

func (a *ACPAdapter) classifyProbeError(err error, authMethods []acpAuthMethod, stderrTail string) acpProbeOutcome {
	var rpcErr *acpRPCError
	if errors.As(err, &rpcErr) {
		if rpcErr.isAuthError() || (len(authMethods) > 0 && rpcErr.Code < 0 && strings.Contains(strings.ToLower(rpcErr.Message), "session")) {
			return acpProbeOutcome{
				authenticated: false,
				errMsg:        a.loginHint(),
			}
		}
		return acpProbeOutcome{
			authenticated: false,
			errMsg:        rpcErr.Error(),
		}
	}
	lowerStderr := strings.ToLower(stderrTail)
	if strings.Contains(lowerStderr, "not authenticated") ||
		strings.Contains(lowerStderr, "unauthenticated") ||
		strings.Contains(lowerStderr, "not logged in") ||
		strings.Contains(lowerStderr, "please login") ||
		strings.Contains(lowerStderr, "run 'agy acp --login'") {
		return acpProbeOutcome{
			authenticated: false,
			errMsg:        a.loginHint(),
		}
	}
	msg := err.Error()
	if stderrTail != "" {
		msg = fmt.Sprintf("%s: %s", msg, truncatePreview(stderrTail, 300))
	}
	return acpProbeOutcome{
		authenticated: false,
		errMsg:        msg,
	}
}

func acpInitializeParams() map[string]any {
	return map[string]any{
		"protocolVersion": acpProtocolVersion,
		"clientCapabilities": map[string]any{
			"fs": map[string]any{
				"readTextFile":  false,
				"writeTextFile": false,
			},
			"terminal": false,
		},
		"clientInfo": map[string]any{
			"name":    "glitched-nova",
			"title":   "Glitched Nova",
			"version": "1.0.0",
		},
	}
}

func resolveACPCwd(reqCwd string) string {
	cwd := strings.TrimSpace(reqCwd)
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil && wd != "" {
			cwd = wd
		} else {
			cwd = os.TempDir()
		}
	}
	if abs, err := filepath.Abs(cwd); err == nil && abs != "" {
		return abs
	}
	return cwd
}

// --- ACP Model & Config Option Parsing ---

func flattenACPConfigOptionValues(opt acpConfigOption) []acpConfigSelectValue {
	var out []acpConfigSelectValue
	for _, raw := range opt.Options {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		// Check for grouped options (`{"group": ..., "options": [...]}`).
		var grp acpConfigSelectGroup
		if json.Unmarshal(trimmed, &grp) == nil && len(grp.Options) > 0 {
			for _, item := range grp.Options {
				if strings.TrimSpace(item.Value) != "" {
					out = append(out, item)
				}
			}
			continue
		}
		var val acpConfigSelectValue
		if json.Unmarshal(trimmed, &val) == nil && strings.TrimSpace(val.Value) != "" {
			out = append(out, val)
		}
	}
	return out
}

func findACPConfigOption(opts []acpConfigOption, matchFn func(acpConfigOption) bool) (acpConfigOption, bool) {
	for _, opt := range opts {
		if matchFn(opt) {
			return opt, true
		}
	}
	return acpConfigOption{}, false
}

func isACPModelConfigOption(opt acpConfigOption) bool {
	cat := strings.ToLower(strings.TrimSpace(opt.Category))
	id := strings.ToLower(strings.TrimSpace(opt.ID))
	return cat == "model" || cat == "models" || id == "model"
}

func isACPModeConfigOption(opt acpConfigOption) bool {
	cat := strings.ToLower(strings.TrimSpace(opt.Category))
	id := strings.ToLower(strings.TrimSpace(opt.ID))
	return cat == "mode" || id == "mode" || id == "permission_mode" || id == "permissionmode"
}

func isACPEffortConfigOption(opt acpConfigOption) bool {
	cat := strings.ToLower(strings.TrimSpace(opt.Category))
	id := strings.ToLower(strings.TrimSpace(opt.ID))
	return cat == "thought_level" || cat == "reasoning_effort" || cat == "effort" || cat == "thinking" ||
		strings.Contains(id, "effort") || strings.Contains(id, "thought") || strings.Contains(id, "reasoning") || strings.Contains(id, "thinking")
}

func parseACPModels(providerID string, sess acpSessionResult, supportsImages bool) ([]protocol.ModelInfo, string) {
	_, hasEffortOpt := findACPConfigOption(sess.ConfigOptions, isACPEffortConfigOption)
	supportsEffort := true
	if len(sess.ConfigOptions) > 0 && !hasEffortOpt {
		// Still allow effort when models schema doesn't expose configOptions;
		// only keep true by default if any effort option exists or configOptions lacks effort info.
		supportsEffort = true
	}

	var out []protocol.ModelInfo
	seen := make(map[string]int)
	var defaultModel string

	addModel := func(id, name string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		name = strings.TrimSpace(name)
		if name == "" {
			name = id
		}
		if idx, exists := seen[id]; exists {
			if out[idx].Name == out[idx].ID && name != id {
				out[idx].Name = name
			}
			return
		}
		seen[id] = len(out)
		out = append(out, protocol.ModelInfo{
			ID:             id,
			ProviderID:     providerID,
			Name:           name,
			Family:         acpModelFamily(id),
			SupportsImages: supportsImages,
			SupportsEffort: supportsEffort,
			Enabled:        true,
		})
	}

	// Schema 1: `configOptions` entry with category == "model" or id == "model".
	if opt, ok := findACPConfigOption(sess.ConfigOptions, isACPModelConfigOption); ok {
		if cv := strings.TrimSpace(opt.CurrentValue); cv != "" {
			defaultModel = cv
		}
		for _, v := range flattenACPConfigOptionValues(opt) {
			addModel(v.Value, v.Name)
		}
	}

	// Schema 2: `models` object (`currentModelId` + `availableModels`).
	if sess.Models != nil {
		if defaultModel == "" && strings.TrimSpace(sess.Models.CurrentModelID) != "" {
			defaultModel = strings.TrimSpace(sess.Models.CurrentModelID)
		}
		for _, m := range sess.Models.AvailableModels {
			addModel(m.ModelID, m.Name)
		}
	}

	// Ensure default model appears in list if server only reported currentModelId.
	if defaultModel != "" {
		if _, exists := seen[defaultModel]; !exists {
			addModel(defaultModel, defaultModel)
		}
		out = markACPDefaultModel(out, defaultModel)
	}
	return out, defaultModel
}

func markACPDefaultModel(models []protocol.ModelInfo, defaultID string) []protocol.ModelInfo {
	if defaultID == "" || len(models) == 0 {
		return models
	}
	idx := -1
	for i := range models {
		models[i].Tags = slices.DeleteFunc(models[i].Tags, func(tag string) bool { return tag == "default" })
		if models[i].ID == defaultID {
			idx = i
			models[i].Tags = append(models[i].Tags, "default")
		}
	}
	if idx > 0 {
		def := models[idx]
		copy(models[1:idx+1], models[0:idx])
		models[0] = def
	}
	return models
}

func acpModelFamily(id string) string {
	lower := strings.ToLower(strings.TrimSpace(id))
	switch {
	case strings.Contains(lower, "gemini"):
		return "gemini"
	case strings.Contains(lower, "claude"):
		return "claude"
	case strings.Contains(lower, "gpt"):
		return "gpt"
	default:
		return "acp"
	}
}

// --- MCP Config Translation ---

// parseACPMCPServers reads Nova's generated `{"mcpServers": {...}}` file and
// translates it into ACP's `mcpServers` array format (sorted deterministically).
func parseACPMCPServers(path string, caps acpMCPCapabilities) []map[string]any {
	out := make([]map[string]any, 0)
	path = strings.TrimSpace(path)
	if path == "" {
		return out
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var doc struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.MCPServers) == 0 {
		return out
	}

	names := make([]string, 0, len(doc.MCPServers))
	for name := range doc.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		srv := doc.MCPServers[name]
		transport := strings.ToLower(strings.TrimSpace(srv.Type))
		if transport == "" {
			if strings.TrimSpace(srv.Command) == "" && strings.TrimSpace(srv.URL) != "" {
				transport = "http"
			} else {
				transport = "stdio"
			}
		}

		switch transport {
		case "http":
			if !caps.HTTP || strings.TrimSpace(srv.URL) == "" {
				continue
			}
			out = append(out, map[string]any{
				"type":    "http",
				"name":    name,
				"url":     strings.TrimSpace(srv.URL),
				"headers": sortedACPNameValues(srv.Headers),
			})
		case "sse":
			if !caps.SSE || strings.TrimSpace(srv.URL) == "" {
				continue
			}
			out = append(out, map[string]any{
				"type":    "sse",
				"name":    name,
				"url":     strings.TrimSpace(srv.URL),
				"headers": sortedACPNameValues(srv.Headers),
			})
		default:
			if strings.TrimSpace(srv.Command) == "" {
				continue
			}
			args := srv.Args
			if args == nil {
				args = []string{}
			}
			out = append(out, map[string]any{
				"name":    name,
				"command": strings.TrimSpace(srv.Command),
				"args":    args,
				"env":     sortedACPNameValues(srv.Env),
			})
		}
	}
	return out
}

func sortedACPNameValues(m map[string]string) []acpNameValue {
	if len(m) == 0 {
		return []acpNameValue{}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]acpNameValue, 0, len(keys))
	for _, k := range keys {
		out = append(out, acpNameValue{Name: k, Value: m[k]})
	}
	return out
}

// --- Session Launch & Runtime ---

// StartSession launches an ACP stdio subprocess, runs `initialize`, creates or
// resumes a session (`session/load` with fallback to `session/new`), injects
// MCP servers, and applies requested model, permission mode, and effort.
func (a *ACPAdapter) StartSession(ctx context.Context, req SessionRequest, ctrl *TurnControl) (Session, error) {
	if req.DisableTools || req.OneQuestion {
		return nil, fmt.Errorf("%w: acp provider cannot enforce a tool-free read-only review boundary", ErrUnsupported)
	}
	bin, err := resolveBinary(a.cfg.BinaryPath, a.cfg.DefaultBinary)
	if err != nil {
		return nil, err
	}
	if ctrl == nil {
		ctrl = NewTurnControl(ctx)
	}
	if req.Access == nil && req.PermissionMode != "" {
		req.Access = NewSessionAccess(req.PermissionMode, ctrl)
	}
	ctrl.SetKillGrace(a.killGrace())

	args := make([]string, 0, len(a.cfg.BaseArgs)+len(a.cfg.FullAccessArgs)+len(a.cfg.ExtraArgs)+len(req.ExtraArgs))
	args = append(args, a.cfg.BaseArgs...)
	if req.PermissionMode == protocol.PermissionFullAccess && len(a.cfg.FullAccessArgs) > 0 {
		args = append(args, a.cfg.FullAccessArgs...)
	}
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, req.ExtraArgs...)

	cmd := exec.Command(bin, args...)
	ConfigureProcessGroup(cmd)
	cwd := resolveACPCwd(req.Cwd)
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Env = buildCommandEnv(a.cfg.Env, req.Env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, launchError("start "+a.cfg.DefaultBinary+" acp", cmd.Dir, err)
	}
	ctrl.TrackProcess(cmd.Process.Pid)

	hbInterval := req.HeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = a.cfg.HeartbeatInterval
	}
	if hbInterval <= 0 {
		hbInterval = DefaultHeartbeatInterval
	}

	s := &acpSession{
		adapter:        a,
		cmd:            cmd,
		stdin:          stdin,
		ctrl:           ctrl,
		req:            req,
		cwd:            cwd,
		events:         make(chan AgentEvent, 256),
		stderrBuf:      newTailBuffer(8192),
		done:           make(chan struct{}),
		pendingRPC:     make(map[int64]func(acpRPCResponse)),
		serverRequests: make(map[string]*acpPendingRequest),
		openItems:      make(map[string]*acpOpenItem),
		commandsCh:     make(chan struct{}),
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

	if err := s.handshake(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}

	return s, nil
}

type acpRPCResponse struct {
	Result json.RawMessage
	Err    error
}

type acpPendingRequest struct {
	opened  uint64
	ReqID   string
	RawID   json.RawMessage
	Options []acpPermissionOption
	Request protocol.RuntimeRequest
}

type acpOpenItem struct {
	ItemID       string
	Kind         protocol.TurnItemKind
	ToolName     string
	Title        string
	InputSummary string
	InputJSON    string
	TouchedPaths []string
	StartedAt    time.Time
	Formed       bool            // It was pending. What came then may never come again in full.
	Content      json.RawMessage // The last that came, which can have diffs.
}

type acpSession struct {
	adapter *ACPAdapter
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	ctrl    *TurnControl
	req     SessionRequest
	cwd     string

	nextID  atomic.Int64
	writeMu sync.Mutex
	cards   permissionCards

	rpcMu      sync.Mutex
	pendingRPC map[int64]func(acpRPCResponse)

	stateMu           sync.Mutex
	providerSessionID string
	agentCaps         acpAgentCapabilities
	configOptions     []acpConfigOption
	modelsState       *acpModelsState
	modesState        *acpModesState
	currentModel      string
	currentModeID     string
	modeChecked       bool
	switchingMode     bool
	modeDuringSwitch  string
	autoApprovalOff   bool
	currentEffort     protocol.ReasoningEffort
	cost     costMeter
	turnCost float64 // of the turn in progress
	firstTurnSent     bool
	tellInstructions  string // goes with the next message
	untold            bool   // The next turn brings the conversation its instructions,
	tells             bool   // as the active one does.
	loadingHistory    bool
	activeTurnID      string
	activeMessageID   string
	activePromptRPCID int64
	closed            bool
	granted           bool // "Always" was chosen, which only the agent knows.
	serverRequests    map[string]*acpPendingRequest
	openItems         map[string]*acpOpenItem
	blockSeq          int
	textBlock         acpTextBlock
	thoughtBlock      acpTextBlock
	failure           agyFailure
	availableCommands []string
	commandsKnown     bool
	commandsCh        chan struct{}
	commandsOnce      sync.Once

	emitMu       sync.RWMutex
	eventsClosed bool
	events       chan AgentEvent

	stderrBuf     *tailBuffer
	stopHeartbeat func()
	done          chan struct{}
}

func (s *acpSession) Events() <-chan AgentEvent {
	return s.events
}

func (s *acpSession) ProviderSessionID() string {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.providerSessionID
}

func (s *acpSession) emit(ev AgentEvent) {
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
	s.ctrl.emit(s.events, s.done, ev)
}

func (s *acpSession) closeEvents() {
	s.emitMu.Lock()
	if !s.eventsClosed {
		s.eventsClosed = true
		s.ctrl.logLostEvents(s.req.ThreadID)
		close(s.events)
	}
	s.emitMu.Unlock()
}

func (s *acpSession) writeFrame(v any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.stateMu.Lock()
	closed := s.closed || s.req.Access.State().Stopping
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

func (s *acpSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return s.callChecked(ctx, method, params, nil)
}

// Apply a mode reply on the reader before it can process a subsequent
// notification or tool request. The waiter may not have resumed yet.
func (s *acpSession) callChecked(ctx context.Context, method string, params any, check func(json.RawMessage) error) (json.RawMessage, error) {
	id := s.nextID.Add(1)
	ch := make(chan acpRPCResponse, 1)

	s.rpcMu.Lock()
	s.pendingRPC[id] = func(reply acpRPCResponse) {
		if check != nil {
			if reply.Err == nil {
				reply.Err = ctx.Err()
			}
			if reply.Err == nil {
				reply.Err = check(reply.Result)
			}
			if reply.Err != nil {
				s.req.Access.stop()
			}
		}
		ch <- reply
	}
	s.rpcMu.Unlock()

	frame := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		frame["params"] = params
	}
	if err := s.req.Access.write(ctx, s.stdin, func() error { return s.writeFrame(frame) }); err != nil {
		s.rpcMu.Lock()
		delete(s.pendingRPC, id)
		s.rpcMu.Unlock()
		return nil, explainQuit(err, method == "initialize", s.cmd, s.ctrl, s.done, s.stderrBuf)
	}

	select {
	case resp := <-ch:
		return resp.Result, explainQuit(resp.Err, method == "initialize", s.cmd, s.ctrl, s.done, s.stderrBuf)
	case <-ctx.Done():
		s.rpcMu.Lock()
		delete(s.pendingRPC, id)
		s.rpcMu.Unlock()
		return nil, explainQuit(ctx.Err(), method == "initialize", s.cmd, s.ctrl, s.done, s.stderrBuf)
	case <-s.done:
		select {
		case resp := <-ch: // It answered before it quit.
			return resp.Result, explainQuit(resp.Err, method == "initialize", s.cmd, s.ctrl, s.done, s.stderrBuf)
		default:
		}
		return nil, explainQuit(ErrSessionClosed, method == "initialize", s.cmd, s.ctrl, s.done, s.stderrBuf)
	}
}

func (s *acpSession) notify(method string, params any) error {
	frame := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		frame["params"] = params
	}
	return s.writeFrame(frame)
}

func (s *acpSession) handshake(ctx context.Context) error {
	initRaw, err := s.call(ctx, "initialize", acpInitializeParams())
	if err != nil {
		if stderr := lastWords(s.ctrl.clean(s.stderrBuf)); stderr != "" && !errors.Is(err, ErrSessionClosed) {
			return fmt.Errorf("acp initialize: %w (%s)", err, stderr)
		}
		return fmt.Errorf("acp initialize: %w", err)
	}
	var initResp acpInitializeResult
	_ = json.Unmarshal(initRaw, &initResp)

	s.stateMu.Lock()
	s.agentCaps = initResp.AgentCapabilities
	s.stateMu.Unlock()

	mcpServers := parseACPMCPServers(s.req.MCPConfigPath, initResp.AgentCapabilities.MCPCapabilities)
	instructions := strings.TrimSpace(s.req.SystemPrompt)
	appends := initResp.AgentCapabilities.Meta.Antigravity.SystemPrompt.Append
	open := func(params map[string]any, instructions string) map[string]any {
		params["cwd"], params["mcpServers"] = s.cwd, mcpServers
		if appends && s.req.SystemPrompt != "" {
			params["_meta"] = map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]any{"append": instructions}}}
		}
		return params
	}

	var sessRaw json.RawMessage
	var sessResp acpSessionResult
	resumed := false
	reqResumeID := strings.TrimSpace(s.req.ProviderSessionID)

	if s.req.ResumeOnly && reqResumeID == "" {
		return fmt.Errorf("%w: missing acp session id for resume-only compaction", ErrCompactDeclined)
	}

	if reqResumeID != "" && initResp.AgentCapabilities.LoadSession {
		s.stateMu.Lock()
		s.loadingHistory = true
		s.stateMu.Unlock()

		loadRaw, loadErr := s.call(ctx, "session/load", open(map[string]any{"sessionId": reqResumeID}, instructionsNow+instructions))

		s.stateMu.Lock()
		s.loadingHistory = false
		s.stateMu.Unlock()

		if loadErr == nil {
			resumed = true
			sessRaw = loadRaw
			_ = json.Unmarshal(loadRaw, &sessResp)
			if strings.TrimSpace(sessResp.SessionID) == "" {
				sessResp.SessionID = reqResumeID
			}
		} else if !s.req.ResumeOnly && !SaysSessionGone(loadErr.Error()) {
			// Whoever asked decides whether to try again; only an agent that
			// doesn't know the session gets a new one here.
			return fmt.Errorf("acp session/load: %w", loadErr)
		}
	}

	if !resumed && s.req.ResumeOnly && reqResumeID != "" {
		// Try session/resume for ACP servers that expose resume without LoadSession.
		resRaw, resErr := s.call(ctx, "session/resume", open(map[string]any{"sessionId": reqResumeID}, instructionsNow+instructions))
		if resErr == nil {
			resumed = true
			sessRaw = resRaw
			_ = json.Unmarshal(resRaw, &sessResp)
			if strings.TrimSpace(sessResp.SessionID) == "" {
				sessResp.SessionID = reqResumeID
			}
		}
	}

	if !resumed {
		if s.req.ResumeOnly {
			return fmt.Errorf("%w: could not resume acp session %q", ErrCompactDeclined, reqResumeID)
		}
		newRaw, newErr := s.call(ctx, "session/new", open(map[string]any{}, instructions))
		if newErr != nil {
			var rpcErr *acpRPCError
			if errors.As(newErr, &rpcErr) && rpcErr.isAuthError() {
				return fmt.Errorf("%w: %s", ErrNotAuthenticated, s.adapter.loginHint())
			}
			if stderr := lastWords(s.ctrl.clean(s.stderrBuf)); stderr != "" && !errors.Is(newErr, ErrSessionClosed) {
				return fmt.Errorf("acp session/new: %w (%s)", newErr, stderr)
			}
			return fmt.Errorf("acp session/new: %w", newErr)
		}
		sessRaw = newRaw
		_ = json.Unmarshal(newRaw, &sessResp)
	}

	if len(sessResp.AvailableCommands) > 0 {
		s.recordAvailableCommands(sessResp.AvailableCommands)
	}

	sid := strings.TrimSpace(sessResp.SessionID)
	if sid == "" {
		sid = "acp_" + uuid.NewString()
	}

	s.stateMu.Lock()
	s.providerSessionID = sid
	if !s.req.ResumeOnly && instructions != "" {
		switch {
		case resumed:
			// In the message too if it appends: nothing says that a conversation it
			// already has takes the new ones.
			s.tellInstructions = s.req.instructionsUpdate()
			s.untold = s.tellInstructions != ""
		case !appends:
			s.tellInstructions, s.untold = instructions, true
			// Otherwise they aren't in the conversation itself, so the next start tells it all.
		}
	}
	s.cost = newCostMeter(s.adapter.DriverID(), map[bool]string{true: sid}[resumed])
	s.configOptions = sessResp.ConfigOptions
	s.modelsState = sessResp.Models
	s.modesState = sessResp.Modes
	if opt, ok := findACPConfigOption(sessResp.ConfigOptions, isACPModelConfigOption); ok && opt.CurrentValue != "" {
		s.currentModel = opt.CurrentValue
	} else if sessResp.Models != nil && sessResp.Models.CurrentModelID != "" {
		s.currentModel = sessResp.Models.CurrentModelID
	}
	if opt, ok := findACPConfigOption(sessResp.ConfigOptions, isACPModeConfigOption); ok && opt.CurrentValue != "" {
		s.currentModeID = opt.CurrentValue
	} else if sessResp.Modes != nil && sessResp.Modes.CurrentModeID != "" {
		s.currentModeID = sessResp.Modes.CurrentModeID
	}
	s.stateMu.Unlock()

	// Apply requested model, permission mode, and effort.
	if reqModel := normalizeWireModel(s.req.Model); reqModel != "" {
		_ = s.applyModel(ctx, reqModel)
	}
	if s.req.Effort != "" {
		_ = s.applyEffort(ctx, s.req.Effort)
	}
	// Check last: changing another option may also change the mode.
	if mode := s.req.PermissionMode; mode != "" {
		if err := s.applyPermissionMode(ctx, mode, false); err != nil {
			return fmt.Errorf("ACP did not confirm %s access: %w", mode, err)
		}
	}

	s.stateMu.Lock()
	resolvedModel := s.currentModel
	if resolvedModel == "" {
		resolvedModel = normalizeWireModel(s.req.Model)
	}
	s.stateMu.Unlock()

	if s.req.ResumeOnly {
		if !IsAntigravityGeminiModel(resolvedModel) {
			return fmt.Errorf("%w: model %q is not eligible for idle compaction", ErrCompactDeclined, resolvedModel)
		}
		// Allow an immediate trailing available_commands_update notification to arrive.
		if !s.hasCommandsKnown() {
			timer := time.NewTimer(60 * time.Millisecond)
			select {
			case <-s.commandsCh:
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
			timer.Stop()
		}
		if offered, known := s.offersCommand("compact"); known && !offered {
			return fmt.Errorf("%w: session does not offer /compact command", ErrCompactDeclined)
		}
	}

	if s.adapter != nil && resolvedModel != "" {
		s.adapter.observeSessionModel(resolvedModel)
	}

	s.emit(AgentEvent{
		Kind: EventSessionStarted,
		Raw:  sessRaw,
		SessionStarted: &SessionStartedEvent{
			ProviderID:        s.adapter.DriverID(),
			ProviderSessionID: sid,
			Model:             resolvedModel,
			Cwd:               s.cwd,
			Resumed:           resumed,
		},
	})
	return nil
}

func (s *acpSession) applyModel(ctx context.Context, requested string) error {
	requested = normalizeWireModel(requested)
	if requested == "" {
		return nil
	}

	s.stateMu.Lock()
	sid := s.providerSessionID
	cur := s.currentModel
	opts := append([]acpConfigOption(nil), s.configOptions...)
	modelsState := s.modelsState
	s.stateMu.Unlock()

	if strings.EqualFold(cur, requested) {
		return nil
	}

	if opt, ok := findACPConfigOption(opts, isACPModelConfigOption); ok {
		val := matchACPOptionValue(flattenACPConfigOptionValues(opt), requested)
		if val == "" {
			val = requested
		}
		res, err := s.call(ctx, "session/set_config_option", map[string]any{
			"sessionId": sid,
			"configId":  opt.ID,
			"value":     val,
		})
		if err != nil {
			return err
		}
		s.applyConfigOptionResponse(res)
		s.stateMu.Lock()
		s.currentModel = val
		s.stateMu.Unlock()
		return nil
	}

	target := requested
	if modelsState != nil {
		for _, m := range modelsState.AvailableModels {
			if strings.EqualFold(m.ModelID, requested) || strings.EqualFold(m.Name, requested) {
				target = m.ModelID
				break
			}
		}
	}
	if _, err := s.call(ctx, "session/set_model", map[string]any{
		"sessionId": sid,
		"modelId":   target,
	}); err != nil {
		return err
	}
	s.stateMu.Lock()
	s.currentModel = target
	s.stateMu.Unlock()
	return nil
}

func (s *acpSession) LowerPermission(ctx context.Context, mode protocol.PermissionMode) error {
	s.cards.wire.Lock()
	defer s.cards.wire.Unlock()
	return s.setMode(ctx, mode)
}

// setMode runs with cards.wire held, including when approving a plan.
func (s *acpSession) setMode(ctx context.Context, mode protocol.PermissionMode) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Stop granting requests here before writing. A tool request can follow
	// the reply on the reader goroutine before the caller even wakes up.
	s.stateMu.Lock()
	s.autoApprovalOff = true
	s.stateMu.Unlock()
	err := s.applyPermissionMode(ctx, mode, true)
	if err != nil {
		s.req.Access.stop()
	}
	return err
}

func (s *acpSession) applyPermissionMode(ctx context.Context, mode protocol.PermissionMode, live bool) (err error) {
	s.stateMu.Lock()
	s.switchingMode, s.modeDuringSwitch = true, ""
	sid := s.providerSessionID
	cur := s.currentModeID
	opts := append([]acpConfigOption(nil), s.configOptions...)
	modesState := s.modesState
	s.stateMu.Unlock()

	opt, config := findACPConfigOption(opts, isACPModeConfigOption)
	var vals []acpConfigSelectValue
	if config {
		vals = flattenACPConfigOptionValues(opt)
	} else if modesState != nil {
		for _, m := range modesState.AvailableModes {
			vals = append(vals, acpConfigSelectValue{Value: m.ID, Name: m.Name, Description: m.Description})
		}
	}
	// Never use a partial match for a permission ("dont_ask" contains "ask").
	want := exactACPModeValue(vals, acpModeCandidateTokens(mode))
	defer func() {
		s.stateMu.Lock()
		if s.switchingMode && live {
			s.cards.revision++ // The switch wasn't confirmed.
		}
		s.switchingMode = false
		s.stateMu.Unlock()
	}()
	// A reply that names the mode overrules what was reported before it.
	confirm := func(named bool) error {
		s.stateMu.Lock()
		defer s.stateMu.Unlock()
		if !s.switchingMode || !named && s.modeDuringSwitch != "" && s.modeDuringSwitch != want || live && s.granted {
			return ErrUnsupported
		}
		s.modeChecked = true
		s.switchingMode, s.currentModeID = false, want
		if live {
			s.cards.revision++
		}
		if s.req.Access == nil {
			s.req.Access = NewSessionAccess(mode, s.ctrl)
		} else if s.req.Access.Confirm(mode).Stopping {
			return ErrUnsupported
		}
		return nil
	}
	if want == "" {
		// Modes are optional in ACP. At startup Nova can still ask for
		// each action unless the agent advertises a wider default. This
		// cannot establish read-only access or confirm a live reduction.
		if !live && !mode.AllowsLess(cmp.Or(acpAccess(cur, vals), protocol.PermissionSupervised)) {
			want = cur
			return confirm(false)
		}
		return ErrUnsupported
	}
	if !live && strings.EqualFold(want, cur) {
		return confirm(false)
	}
	if config {
		_, err = s.callChecked(ctx, "session/set_config_option", map[string]any{
			"sessionId": sid, "configId": opt.ID, "value": want,
		}, func(res json.RawMessage) error {
			if got := s.applyConfigOptionResponse(res); got.ID != opt.ID || got.CurrentValue != want {
				return ErrUnsupported
			}
			return confirm(true)
		})
		return err
	}

	// ACP v1 allows set_mode during generation. Its successful result is
	// an object (normally {}), with no required mode echo.
	_, err = s.callChecked(ctx, "session/set_mode", map[string]any{
		"sessionId": sid, "modeId": want,
	}, func(res json.RawMessage) error {
		var reply *struct {
			ModeID, CurrentModeID *string
			Success               *bool
		}
		if json.Unmarshal(res, &reply) != nil || reply == nil || reply.Success != nil && !*reply.Success ||
			reply.ModeID != nil && *reply.ModeID != want || reply.CurrentModeID != nil && *reply.CurrentModeID != want {
			return ErrUnsupported
		}
		return confirm(reply.ModeID != nil || reply.CurrentModeID != nil)
	})
	return err
}

// acpAccess leaves an unrecognized mode unclassified.
func acpAccess(id string, values []acpConfigSelectValue) protocol.PermissionMode {
	v := acpConfigSelectValue{Value: id}
	for _, opt := range values {
		if opt.Value == id {
			v.Name = opt.Name
			break
		}
	}
	for _, mode := range []protocol.PermissionMode{protocol.PermissionFullAccess, protocol.PermissionAutoEdit, protocol.PermissionSupervised, protocol.PermissionPlan} {
		if exactACPModeValue([]acpConfigSelectValue{v}, acpModeCandidateTokens(mode)) != "" {
			return mode
		}
	}
	return ""
}

// An ACP agent can leave a mode on its own. Revoke the process at the
// reader, before another tool can run, and notify the engine of the change.
func (s *acpSession) observeMode(id string) {
	s.stateMu.Lock()
	previous := s.currentModeID
	s.currentModeID = id
	if s.switchingMode {
		// An empty success must agree with the last report made during
		// this request, including the one before the first prompt.
		s.modeDuringSwitch = id
	}
	if !s.modeChecked {
		// The agent can announce its default during session/new. Its
		// limit starts at the startup check, before the first prompt.
		s.stateMu.Unlock()
		return
	}
	access := s.req.Access.State()
	if access.Limit == "" || access.Stopping {
		s.stateMu.Unlock()
		return
	}
	var values []acpConfigSelectValue
	if opt, ok := findACPConfigOption(s.configOptions, isACPModeConfigOption); ok {
		values = flattenACPConfigOptionValues(opt)
	} else if s.modesState != nil {
		for _, m := range s.modesState.AvailableModes {
			values = append(values, acpConfigSelectValue{Value: m.ID, Name: m.Name})
		}
	}
	mode := acpAccess(id, values)
	if mode == "" && previous == id {
		s.stateMu.Unlock()
		return // The same unnamed startup policy, reported again.
	}
	mode = cmp.Or(mode, protocol.PermissionFullAccess) // A new unknown mode may be wider.
	if mode == access.current || s.switchingMode && !access.Upper.AllowsLess(mode) {
		s.stateMu.Unlock()
		return
	}
	s.cards.revision++
	s.autoApprovalOff = true
	if s.granted && mode.AllowsLess(access.current) {
		// A notification says nothing about earlier exemptions.
		s.stateMu.Unlock()
		return
	}
	s.stateMu.Unlock()
	s.req.Access.Report(mode)
	s.emit(AgentEvent{Kind: EventPermissionMode, PermissionMode: mode})
}

func (s *acpSession) applyEffort(ctx context.Context, effort protocol.ReasoningEffort) error {
	if effort == "" {
		return nil
	}
	s.stateMu.Lock()
	sid := s.providerSessionID
	cur := s.currentEffort
	opts := append([]acpConfigOption(nil), s.configOptions...)
	s.stateMu.Unlock()

	if cur == effort {
		return nil
	}

	opt, ok := findACPConfigOption(opts, isACPEffortConfigOption)
	if !ok {
		return nil
	}
	val := matchACPEffortValue(flattenACPConfigOptionValues(opt), effort)
	if val == "" || strings.EqualFold(val, opt.CurrentValue) {
		s.stateMu.Lock()
		s.currentEffort = effort
		s.stateMu.Unlock()
		return nil
	}
	res, err := s.call(ctx, "session/set_config_option", map[string]any{
		"sessionId": sid,
		"configId":  opt.ID,
		"value":     val,
	})
	if err != nil {
		return err
	}
	s.applyConfigOptionResponse(res)
	s.stateMu.Lock()
	s.currentEffort = effort
	s.stateMu.Unlock()
	return nil
}

func (s *acpSession) applyConfigOptionResponse(raw json.RawMessage) (mode acpConfigOption) {
	if len(raw) == 0 {
		return
	}
	var resp struct {
		ConfigOptions []acpConfigOption `json:"configOptions"`
	}
	if json.Unmarshal(raw, &resp) == nil && len(resp.ConfigOptions) > 0 {
		s.stateMu.Lock()
		s.configOptions = resp.ConfigOptions
		if opt, ok := findACPConfigOption(resp.ConfigOptions, isACPModelConfigOption); ok && opt.CurrentValue != "" {
			s.currentModel = opt.CurrentValue
		}
		if opt, ok := findACPConfigOption(resp.ConfigOptions, isACPModeConfigOption); ok && opt.CurrentValue != "" {
			s.currentModeID, mode = opt.CurrentValue, opt
		}
		s.stateMu.Unlock()
	}
	return mode
}

func matchACPOptionValue(values []acpConfigSelectValue, target string) string {
	t := strings.TrimSpace(target)
	if t == "" {
		return ""
	}
	for _, v := range values {
		if v.Value == t {
			return v.Value
		}
	}
	for _, v := range values {
		if strings.EqualFold(v.Value, t) || strings.EqualFold(v.Name, t) {
			return v.Value
		}
	}
	return ""
}

func acpModeCandidateTokens(mode protocol.PermissionMode) []string {
	switch mode {
	case protocol.PermissionPlan:
		return []string{"plan", "plan_mode", "readonly", "read_only", "read_only_mode", "readonly_mode"}
	case protocol.PermissionAutoEdit:
		return []string{"accept_edits", "accept-edits", "acceptedits", "auto_edit", "auto-edit", "autoedit", "edit", "code"}
	case protocol.PermissionFullAccess:
		return []string{"bypass", "bypass_permissions", "bypasspermissions", "full_access", "full-access", "yolo", "auto", "dont_ask", "dontask"}
	case protocol.PermissionSupervised:
		return []string{"default", "ask", "supervised", "normal", "standard"}
	default:
		return nil
	}
}

func normalizeToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, " ", "_")
	return s
}

func exactACPModeValue(values []acpConfigSelectValue, candidates []string) string {
	for _, cand := range candidates {
		nc := normalizeToken(cand)
		for _, v := range values {
			if normalizeToken(v.Value) == nc || normalizeToken(v.Name) == nc {
				return v.Value
			}
		}
	}
	return ""
}

func matchACPModeValue(values []acpConfigSelectValue, candidates []string) string {
	if exact := exactACPModeValue(values, candidates); exact != "" {
		return exact
	}
	for _, cand := range candidates {
		nc := normalizeToken(cand)
		for _, v := range values {
			nv := normalizeToken(v.Value)
			nn := normalizeToken(v.Name)
			if strings.Contains(nv, nc) || strings.Contains(nn, nc) {
				return v.Value
			}
		}
	}
	return ""
}

func matchACPEffortValue(values []acpConfigSelectValue, effort protocol.ReasoningEffort) string {
	var candidates []string
	switch effort {
	case protocol.EffortInstant, protocol.EffortMinimal:
		candidates = []string{string(effort), "minimal", "none", "off", "low"}
	case protocol.EffortLow:
		candidates = []string{"low", "minimal", "fast"}
	case protocol.EffortMedium:
		candidates = []string{"medium", "med", "balanced", "default", "normal"}
	case protocol.EffortHigh:
		candidates = []string{"high", "deep"}
	case protocol.EffortXHigh, protocol.EffortMax:
		candidates = []string{string(effort), "max", "xhigh", "very_high", "highest", "high"}
	default:
		candidates = []string{string(effort)}
	}
	return matchACPModeValue(values, candidates)
}

func (s *acpSession) supportsImagePrompt() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.agentCaps.PromptCapabilities.Image != nil {
		return *s.agentCaps.PromptCapabilities.Image
	}
	return true
}

func (s *acpSession) SendTurn(ctx context.Context, input TurnInput) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	turnID := strings.TrimSpace(input.TurnID)
	if turnID == "" {
		turnID = "turn_" + uuid.NewString()
	}
	msgID := strings.TrimSpace(input.MessageID)
	if msgID == "" {
		msgID = "msg_" + uuid.NewString()
	}

	s.stateMu.Lock()
	if s.closed || s.req.Access.State().Stopping {
		s.stateMu.Unlock()
		return explainQuit(ErrSessionClosed, false, s.cmd, s.ctrl, s.done, s.stderrBuf)
	}
	if s.activeTurnID != "" {
		s.stateMu.Unlock()
		return ErrTurnInProgress
	}
	sid := s.providerSessionID
	tell := s.tellInstructions
	if input.Compact { // A command, which is one only by itself.
		tell = ""
	}
	includeSkills := !s.firstTurnSent && len(s.req.Skills.List) > 0
	s.stateMu.Unlock()

	if newModel := normalizeWireModel(input.Model); newModel != "" {
		_ = s.applyModel(ctx, newModel)
	}
	if input.Effort != "" {
		_ = s.applyEffort(ctx, input.Effort)
	}

	blocks := make([]map[string]any, 0, 3+len(input.Attachments))
	if tell != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": asInstructions(tell)})
	}
	if includeSkills {
		if skillBlock := FormatPromptSkillList(s.req.Skills); skillBlock != "" {
			blocks = append(blocks, map[string]any{
				"type": "text",
				"text": skillBlock,
			})
		}
	}
	blocks = append(blocks, buildACPUserBlocks(input.Text, input.Attachments, s.supportsImagePrompt())...)

	rpcID := s.nextID.Add(1)

	s.stateMu.Lock()
	if s.closed || s.req.Access.State().Stopping {
		s.stateMu.Unlock()
		return explainQuit(ErrSessionClosed, false, s.cmd, s.ctrl, s.done, s.stderrBuf)
	}
	if s.activeTurnID != "" {
		s.stateMu.Unlock()
		return ErrTurnInProgress
	}
	s.activeTurnID = turnID
	s.activeMessageID = msgID
	s.textBlock, s.thoughtBlock = acpTextBlock{}, acpTextBlock{} // Its message IDs may start anew.
	s.failure = agyFailure{}
	s.activePromptRPCID = rpcID
	s.tells = s.untold && (tell != "" || s.tellInstructions == "")
	s.firstTurnSent = true
	s.cost.next()
	s.turnCost = 0
	s.stateMu.Unlock()

	s.ctrl.BeginTurn(turnID)

	frame := map[string]any{
		"jsonrpc": "2.0",
		"id":      rpcID,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    blocks,
		},
	}
	if err := s.writeFrame(frame); err != nil {
		s.stateMu.Lock()
		if s.activePromptRPCID == rpcID {
			s.activeTurnID = ""
			s.activeMessageID = ""
			s.activePromptRPCID = 0
		}
		s.stateMu.Unlock()
		s.ctrl.EndTurn()
		return fmt.Errorf("acp session/prompt: %w", err)
	}

	s.emit(AgentEvent{
		Kind: EventTurnStarted,
		TurnStarted: &TurnStartedEvent{
			TurnID:    turnID,
			MessageID: msgID,
		},
	})

	if s.ctrl.MarkTurnStarted(turnID) {
		go func() { _ = s.StopTurn(context.Background()) }()
	}
	return nil
}

// buildACPUserBlocks converts a prompt and its attachments into ACP prompt
// content blocks.
func buildACPUserBlocks(text string, attachments []TurnAttachment, allowImages bool) []map[string]any {
	text, attachments = inlineAnnotations(text, attachments)
	blocks := make([]map[string]any, 0, 1+len(attachments))
	if text != "" || len(attachments) == 0 {
		blocks = append(blocks, map[string]any{
			"type": "text",
			"text": text,
		})
	}
	for _, att := range attachments {
		blocks = append(blocks, buildACPAttachmentBlock(att, allowImages))
	}
	return blocks
}

func buildACPAttachmentBlock(att TurnAttachment, allowImages bool) map[string]any {
	mimeType := strings.TrimSpace(att.MimeType)
	data := att.Data
	if len(data) == 0 && strings.TrimSpace(att.Path) != "" {
		if info, err := os.Stat(att.Path); err == nil && !info.IsDir() && info.Size() > 0 && info.Size() <= acpMaxInlineImageBytes {
			if raw, err := os.ReadFile(att.Path); err == nil {
				data = raw
			}
		}
	}
	if mimeType == "" && len(data) > 0 {
		mimeType = http.DetectContentType(data)
	}
	if allowImages && strings.HasPrefix(strings.ToLower(mimeType), "image/") && len(data) > 0 && len(data) <= acpMaxInlineImageBytes {
		return map[string]any{
			"type":     "image",
			"data":     base64.StdEncoding.EncodeToString(data),
			"mimeType": mimeType,
		}
	}
	name := strings.TrimSpace(att.Filename)
	if name == "" && att.Path != "" {
		name = filepath.Base(att.Path)
	}
	if name == "" {
		name = "attachment"
	}
	if strings.TrimSpace(att.Path) != "" {
		return map[string]any{
			"type": "text",
			"text": fmt.Sprintf("[Attachment: %s (%s)]", name, att.Path),
		}
	}
	return map[string]any{
		"type": "text",
		"text": fmt.Sprintf("[Attachment: %s]", name),
	}
}

func (s *acpSession) Steer(context.Context, string, string, []TurnAttachment) error {
	return fmt.Errorf("%w: acp does not support in-flight steering", ErrUnsupported)
}

func (s *acpSession) StopTurn(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	s.stateMu.Lock()
	sid := s.providerSessionID
	closed := s.closed
	pending := s.serverRequests
	s.serverRequests = make(map[string]*acpPendingRequest)
	s.stateMu.Unlock()

	if closed {
		return nil
	}

	// Cancel any pending permission prompts so the server unblocks cleanly.
	now := time.Now().UTC()
	for _, pr := range pending {
		_ = s.writePermissionResponse(pr.RawID, map[string]any{"outcome": "cancelled"})
		req := pr.Request
		req.Status = protocol.RequestStatusCanceled
		s.emit(AgentEvent{
			Kind:           EventRuntimeRequest,
			Timestamp:      now,
			RuntimeRequest: &RuntimeRequestEvent{Request: req},
		})
	}

	if sid == "" {
		return nil
	}
	if err := s.notify("session/cancel", map[string]any{
		"sessionId": sid,
	}); err != nil && !errors.Is(err, ErrSessionClosed) {
		return fmt.Errorf("acp session/cancel: %w", err)
	}
	return nil
}

func (s *acpSession) RespondRequest(ctx context.Context, reqID string, resolution map[string]any) error {
	s.cards.wire.Lock()
	defer s.cards.wire.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	s.stateMu.Lock()
	pending, ok := s.serverRequests[reqID]
	if !ok {
		s.stateMu.Unlock()
		return fmt.Errorf("%w: %s", ErrRequestNotFound, reqID)
	}
	delete(s.serverRequests, reqID)
	// Only the engine's approval of a plan carries afterPlan. The pending
	// request keeps no tool name or input, since cancellations are journaled.
	if after := protocol.PermissionMode(asString(resolution["afterPlan"])); after != "" {
		s.stateMu.Unlock()
		if !after.Valid() || after.OrPlan() == protocol.PermissionPlan {
			return ErrPlanAccess
		}
		if after != s.req.Access.State().current && s.setMode(ctx, after) != nil {
			return ErrPlanAccess
		}
		s.stateMu.Lock()
	}
	canGrant := s.cards.canGrant(s.req.Access, pending.opened, pending.Request)
	outcome := s.permissionOutcomeLocked(pending.Options, resolution, canGrant)
	s.stateMu.Unlock()
	if err := s.writePermissionResponse(pending.RawID, outcome); err != nil {
		return fmt.Errorf("acp respond request: %w", err)
	}
	if outcome["outcome"] == "cancelled" && (protocol.Allows(asString(resolution["decision"])) || acpAllowOnce(resolution)) {
		// The cancellation reached ACP, but the user's approval didn't.
		return ErrUnsupported
	}
	return nil
}

func (s *acpSession) writePermissionResponse(rawID json.RawMessage, outcome map[string]any) error {
	respFrame := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  map[string]any  `json:"result"`
	}{
		JSONRPC: "2.0",
		ID:      rawID,
		Result: map[string]any{
			"outcome": outcome,
		},
	}
	return s.writeFrame(respFrame)
}

// Check the final option, including explicit IDs and fallbacks. Even an
// automatic approval can leave a grant if the agent only offers "always".
func (s *acpSession) permissionOutcomeLocked(options []acpPermissionOption, resolution map[string]any, canGrant bool) map[string]any {
	outcome := selectACPPermissionOutcome(options, resolution)
	for _, selected := range options {
		if selected.OptionID != outcome["optionId"] {
			continue
		}
		if canGrant {
			if strings.HasSuffix(strings.ToLower(selected.Kind), "_always") {
				s.granted = true
			}
			return outcome
		}
		switch strings.ToLower(selected.Kind) {
		case "allow_once", "reject_once":
			return outcome
		case "allow_always", "reject_always":
			once := strings.TrimSuffix(strings.ToLower(selected.Kind), "_always") + "_once"
			for _, opt := range options {
				if strings.EqualFold(opt.Kind, once) && opt.OptionID != "" {
					return map[string]any{"outcome": "selected", "optionId": opt.OptionID}
				}
			}
		}
	}
	return map[string]any{"outcome": "cancelled"}
}

func acpAllowOnce(resolution map[string]any) bool {
	switch strings.ToLower(strings.TrimSpace(asString(resolution["decision"]))) {
	case "allow", "allow_once", "approve", "approved", "accept", "once":
		return true
	}
	return false
}

func selectACPPermissionOutcome(options []acpPermissionOption, resolution map[string]any) map[string]any {
	findByKind := func(kinds ...string) string {
		for _, k := range kinds {
			for _, opt := range options {
				if strings.EqualFold(opt.Kind, k) && opt.OptionID != "" {
					return opt.OptionID
				}
			}
		}
		return ""
	}

	// A one-off approval never authorizes a persistent option, including
	// an explicit ID paired with that decision.
	if acpAllowOnce(resolution) {
		if id := findByKind("allow_once"); id != "" {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		return map[string]any{"outcome": "cancelled"}
	}

	// Explicit optionId wins. permissionOutcomeLocked verifies it.
	if rawOptID := strings.TrimSpace(asString(resolution["optionId"])); rawOptID != "" {
		return map[string]any{"outcome": "selected", "optionId": rawOptID}
	}

	decision := strings.ToLower(strings.TrimSpace(asString(resolution["decision"])))
	switch decision {
	case "cancel", "cancelled", "canceled":
		return map[string]any{"outcome": "cancelled"}

	case "always", "allow_always", "acceptforsession", "accept_for_session", "approved_for_session":
		if id := findByKind("allow_always", "allow_once"); id != "" {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		return map[string]any{"outcome": "cancelled"}

	case "reject_always", "deny_always":
		if id := findByKind("reject_always", "reject_once"); id != "" {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		return map[string]any{"outcome": "cancelled"}

	default:
		// "deny", "reject", "reject_once", "decline", "later", "dismiss"
		if id := findByKind("reject_once", "reject_always"); id != "" {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		return map[string]any{"outcome": "cancelled"}
	}
}

func (s *acpSession) Close() error {
	return s.closeInternal(true)
}

func (s *acpSession) closeInternal(killGroup bool) error {
	s.stateMu.Lock()
	alreadyClosed := s.closed
	s.closed = true
	s.stateMu.Unlock()

	if !alreadyClosed {
		_ = s.stdin.Close() // Without writeMu: it ends a write to an agent that reads no more.
	}

	s.ctrl.limitRoom()
	if killGroup {
		_ = s.ctrl.KillProcessGroup()
	}
	<-s.done
	return nil
}

// --- Read Loop & Message Dispatch ---

func (s *acpSession) readLoop(stdout io.Reader, stderrDone <-chan struct{}) {
	defer func() {
		if s.stopHeartbeat != nil {
			s.stopHeartbeat()
		}
		waitErr := reap(s.cmd, s.ctrl, stderrDone)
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

func (s *acpSession) failPendingRPCs(err error) {
	s.rpcMu.Lock()
	pending := s.pendingRPC
	s.pendingRPC = make(map[int64]func(acpRPCResponse))
	s.rpcMu.Unlock()

	for _, respond := range pending {
		respond(acpRPCResponse{Err: err})
	}
}

func (s *acpSession) settleOnExit(waitErr error) {
	s.releaseHeldText()
	s.stateMu.Lock()
	openItems := s.openItems
	s.openItems = make(map[string]*acpOpenItem)
	serverReqs := s.serverRequests
	s.serverRequests = make(map[string]*acpPendingRequest)
	activeTurn := s.activeTurnID
	activeMsg := s.activeMessageID
	s.activeTurnID = ""
	s.activeMessageID = ""
	s.activePromptRPCID = 0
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
				Error:      "session exited before tool call completed",
				Formed:     it.Formed,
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

	stderrText := s.ctrl.clean(s.stderrBuf)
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

func (s *acpSession) handleMessage(line []byte) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *acpRPCError    `json:"error"`
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}

	hasID := len(msg.ID) > 0 && string(bytes.TrimSpace(msg.ID)) != "null"
	hasMethod := msg.Method != ""

	switch {
	case hasID && !hasMethod:
		var id int64
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			return
		}
		s.rpcMu.Lock()
		respond, ok := s.pendingRPC[id]
		if ok {
			delete(s.pendingRPC, id)
		}
		s.rpcMu.Unlock()
		if ok {
			resp := acpRPCResponse{Result: msg.Result}
			if msg.Error != nil {
				resp.Err = msg.Error
			}
			respond(resp)
			return
		}

		// Check if this is the response to an in-flight `session/prompt`.
		s.stateMu.Lock()
		isPromptResp := id != 0 && id == s.activePromptRPCID
		s.stateMu.Unlock()
		if isPromptResp {
			s.handlePromptResponse(msg.Result, msg.Error, line)
		}

	case hasID && hasMethod:
		s.handleServerRequest(msg.ID, msg.Method, msg.Params, line)

	case !hasID && hasMethod:
		s.handleNotification(msg.Method, msg.Params, line)
	}
}

func (s *acpSession) handlePromptResponse(result json.RawMessage, rpcErr *acpRPCError, rawLine []byte) {
	s.stateMu.Lock()
	turnID := s.activeTurnID
	msgID := s.activeMessageID
	s.activeTurnID = ""
	s.activeMessageID = ""
	s.activePromptRPCID = 0
	held := s.failure.held
	s.failure.held = nil
	stopped := s.ctrl.StopRequested()
	s.stateMu.Unlock()

	defer s.ctrl.EndTurn()

	var p struct {
		StopReason string           `json:"stopReason"`
		Usage      *acpUsagePayload `json:"usage,omitempty"`
		Meta       *struct {
			Usage *acpUsagePayload `json:"usage,omitempty"`
		} `json:"_meta,omitempty"`
	}
	_ = json.Unmarshal(result, &p)

	stopReason := strings.TrimSpace(p.StopReason)
	failed := ""
	if held != nil {
		if rpcErr == nil && !stopped && stopReason == "end_turn" {
			failed = agyFailureText(*held)
		} else {
			s.emit(*held)
		}
	}

	if turnID == "" {
		return
	}

	if rpcErr != nil {
		outcome := "error"
		if s.ctrl.StopRequested() || strings.Contains(strings.ToLower(rpcErr.Message), "cancel") {
			outcome = "interrupted"
		} else {
			s.emit(AgentEvent{
				Kind: EventError,
				Raw:  append(json.RawMessage(nil), rawLine...),
				Error: &ErrorEvent{
					Code:    fmt.Sprintf("acp_%d", rpcErr.Code),
					Message: rpcErr.Message,
				},
			})
		}
		s.emit(AgentEvent{
			Kind: EventTurnCompleted,
			Raw:  append(json.RawMessage(nil), rawLine...),
			TurnCompleted: &TurnCompletedEvent{
				TurnID:    turnID,
				MessageID: msgID,
				Outcome:   outcome,
				Error:     rpcErr.Message,
			},
		})
		return
	}

	usagePayload := p.Usage
	if usagePayload == nil && p.Meta != nil {
		usagePayload = p.Meta.Usage
	}
	var tokenUsage *protocol.TokenUsage
	if usagePayload != nil {
		u, cu := usagePayload.toProtocol()
		u.EstimatedCostUSD = s.costOfTurn(u.EstimatedCostUSD)
		if u.TotalTokens > 0 || u.InputTokens > 0 || u.OutputTokens > 0 || cu != nil {
			tokenUsage = &u
			s.emit(AgentEvent{
				Kind: EventUsageUpdate,
				Raw:  append(json.RawMessage(nil), rawLine...),
				UsageUpdate: &UsageUpdateEvent{
					Usage:        u,
					ContextUsage: cu,
				},
			})
		}
	}

	outcome := "settled"
	if strings.EqualFold(stopReason, "cancelled") || strings.EqualFold(stopReason, "canceled") || stopped {
		outcome = "interrupted"
	}
	errMsg := ""
	if failed != "" {
		var code string
		outcome = "error"
		code, errMsg = explainAgyFailure(failed, s.adapter.loginHint())
		s.emit(AgentEvent{
			Kind:  EventError,
			Raw:   append(json.RawMessage(nil), rawLine...),
			Error: &ErrorEvent{Code: code, Message: errMsg},
		})
	}

	// After any other end the model may not have seen the message.
	if outcome == "settled" {
		s.stateMu.Lock()
		told := s.tells
		if told {
			s.tellInstructions, s.untold, s.tells = "", false, false
		}
		s.stateMu.Unlock()
		if told {
			s.emit(AgentEvent{Kind: EventInstructionsTold})
		}
	}
	s.emit(AgentEvent{
		Kind: EventTurnCompleted,
		Raw:  append(json.RawMessage(nil), rawLine...),
		TurnCompleted: &TurnCompletedEvent{
			TurnID:     turnID,
			MessageID:  msgID,
			Outcome:    outcome,
			Error:      errMsg,
			StopReason: stopReason,
			Usage:      tokenUsage,
		},
	})
}

func (s *acpSession) handleServerRequest(rawID json.RawMessage, method string, params json.RawMessage, rawLine []byte) {
	if method != "session/request_permission" {
		// Defensive JSON-RPC Method Not Found for unsupported client methods
		// (including fs/read_text_file, fs/write_text_file, terminal/*) so the
		// ACP agent never blocks waiting for a reply.
		_ = s.writeFrame(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   *acpRPCError    `json:"error"`
		}{
			JSONRPC: "2.0",
			ID:      append(json.RawMessage(nil), rawID...),
			Error:   &acpRPCError{Code: -32601, Message: "unsupported client method: " + method},
		})
		return
	}

	var p struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ToolCallID string            `json:"toolCallId"`
			Title      string            `json:"title"`
			Kind       string            `json:"kind"`
			Status     string            `json:"status"`
			RawInput   json.RawMessage   `json:"rawInput"`
			Locations  []acpToolLocation `json:"locations"`
			Content    json.RawMessage   `json:"content"`
		} `json:"toolCall"`
		Options []acpPermissionOption `json:"options"`
	}
	_ = json.Unmarshal(params, &p)

	// Auto-approve when running in PermissionFullAccess mode.
	s.stateMu.Lock()
	if !s.autoApprovalOff && s.req.PermissionMode == protocol.PermissionFullAccess {
		outcome := s.permissionOutcomeLocked(p.Options, map[string]any{"decision": "allow_once"}, true)
		if outcome["outcome"] == "cancelled" {
			outcome = s.permissionOutcomeLocked(p.Options, map[string]any{"decision": "always"}, true)
		}
		s.stateMu.Unlock()
		_ = s.writePermissionResponse(append(json.RawMessage(nil), rawID...), outcome)
		return
	}
	s.stateMu.Unlock()

	rawIDTrimmed := strings.Trim(string(bytes.TrimSpace(rawID)), `"`)
	reqID := "acp_req_" + rawIDTrimmed
	if rawIDTrimmed == "" {
		reqID = "acp_req_" + uuid.NewString()
	}

	var inputMap map[string]any
	rawInputStr := ""
	if len(p.ToolCall.RawInput) > 0 && string(bytes.TrimSpace(p.ToolCall.RawInput)) != "null" {
		rawInputStr = strings.TrimSpace(string(p.ToolCall.RawInput))
		_ = json.Unmarshal(p.ToolCall.RawInput, &inputMap)
	}

	toolName := strings.TrimSpace(p.ToolCall.Kind)
	if toolName == "" {
		toolName = strings.TrimSpace(p.ToolCall.Title)
	}
	if toolName == "" {
		toolName = "tool"
	}

	title := strings.TrimSpace(p.ToolCall.Title)
	if title == "" {
		title = "Allow " + toolName
	}

	cmdStr := extractACPCommand(inputMap)
	paths := collectACPTouchedPaths(p.ToolCall.Locations, inputMap)
	targetPath := strings.Join(paths, ", ")
	desc := summarizeToolInput(toolName, inputMap, rawInputStr)
	if desc == toolName {
		desc = ""
	}

	rtReq := protocol.RuntimeRequest{
		ID:          reqID,
		ThreadID:    s.req.ThreadID,
		RunID:       s.req.RunID,
		ToolCallID:  p.ToolCall.ToolCallID,
		Kind:        protocol.RequestKindPermission,
		Status:      protocol.RequestStatusPending,
		Title:       title,
		Description: desc,
		RawInput:    true,
		ToolName:    toolName,
		Command:     cmdStr,
		TargetPath:  targetPath,
		CreatedAt:   time.Now().UTC(),
	}

	content, input := p.ToolCall.Content, append(json.RawMessage(nil), params...)
	s.stateMu.Lock()
	if item := s.openItems[strings.TrimSpace(p.ToolCall.ToolCallID)]; item != nil && !given(content) {
		content = item.Content // The request can name the call only.
		input, _ = json.Marshal([]json.RawMessage{params, content})
	}
	s.serverRequests[reqID] = &acpPendingRequest{
		opened:  s.cards.revision,
		ReqID:   reqID,
		RawID:   append(json.RawMessage(nil), rawID...),
		Options: append([]acpPermissionOption(nil), p.Options...),
		// Only what names it: a cancel goes into the journal too, and its texts may have secrets.
		Request: protocol.RuntimeRequest{ID: reqID, ThreadID: rtReq.ThreadID, RunID: rtReq.RunID, ToolCallID: rtReq.ToolCallID, Kind: rtReq.Kind, CreatedAt: rtReq.CreatedAt},
	}
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind:           EventRuntimeRequest,
		Raw:            append(json.RawMessage(nil), rawLine...),
		RuntimeRequest: &RuntimeRequestEvent{Request: rtReq, Edits: acpFileEdits(content, s.req.Cwd), Input: input},
	})
}

// given reports whether an ACP message has a field: null is as good as none.
func given(field json.RawMessage) bool { return len(field) > 0 && string(field) != "null" }

func (s *acpSession) recordAvailableCommands(cmds []acpAvailableCommand) {
	names := make([]string, 0, len(cmds))
	for _, c := range cmds {
		n := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(c.Name)), "/")
		if n != "" {
			names = append(names, n)
		}
	}
	s.stateMu.Lock()
	s.availableCommands = names
	s.commandsKnown = true
	s.stateMu.Unlock()
	s.commandsOnce.Do(func() {
		if s.commandsCh != nil {
			close(s.commandsCh)
		}
	})
}

func (s *acpSession) hasCommandsKnown() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.commandsKnown
}

func (s *acpSession) offersCommand(name string) (offered bool, known bool) {
	want := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "/")
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if !s.commandsKnown {
		return false, false
	}
	for _, c := range s.availableCommands {
		if c == want {
			return true, true
		}
	}
	return false, true
}

// acpTextBlock is a run of message or thought chunks. Agents that send a
// messageId tell with it where one ends; from others, a tool call or the other
// kind of chunk ends it.
type acpTextBlock struct {
	id        string
	messageID string
	ended     bool
}

// chunkBlockLocked names the block that a chunk belongs to. cur is the block of
// the chunk's kind, and other that of the other kind.
func (s *acpSession) chunkBlockLocked(cur, other *acpTextBlock, update json.RawMessage) string {
	var p struct {
		MessageID string `json:"messageId"`
	}
	_ = json.Unmarshal(update, &p)
	other.ended = true
	starts := cur.id == "" || cur.ended
	if p.MessageID != "" && cur.messageID != "" {
		starts = p.MessageID != cur.messageID
	}
	if starts {
		*cur = acpTextBlock{id: s.nextBlockIDLocked()}
	}
	cur.messageID, cur.ended = cmp.Or(p.MessageID, cur.messageID), false
	return cur.id
}

func (s *acpSession) nextBlockIDLocked() string {
	s.blockSeq++
	return "block_" + strconv.Itoa(s.blockSeq)
}

func (s *acpSession) handleNotification(method string, params json.RawMessage, rawLine []byte) {
	if method != "session/update" {
		return
	}

	var env struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(params, &env); err != nil || len(env.Update) == 0 {
		return
	}

	var head struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	if err := json.Unmarshal(env.Update, &head); err != nil {
		return
	}

	// Capture offered slash commands even during session/load replay.
	if head.SessionUpdate == "available_commands_update" {
		var p struct {
			AvailableCommands []acpAvailableCommand `json:"availableCommands"`
		}
		if json.Unmarshal(env.Update, &p) == nil {
			s.recordAvailableCommands(p.AvailableCommands)
		}
		return
	}

	s.stateMu.Lock()
	loading := s.loadingHistory
	s.stateMu.Unlock()
	if loading {
		// Suppress historical replay notifications emitted during `session/load`.
		return
	}

	s.releaseHeldText()
	switch head.SessionUpdate {
	case "agent_message_chunk":
		text := extractACPChunkText(env.Update)
		if text == "" {
			return
		}
		s.stateMu.Lock()
		msgID := s.activeMessageID
		before := s.textBlock.id
		blockID := s.chunkBlockLocked(&s.textBlock, &s.thoughtBlock, env.Update)
		ev := AgentEvent{
			Kind: EventTextDelta,
			Raw:  append(json.RawMessage(nil), rawLine...),
			TextDelta: &TextDeltaEvent{
				MessageID: msgID,
				BlockID:   blockID,
				Delta:     text,
			},
		}
		held := blockID != before && s.activeTurnID != "" && s.agentCaps.Meta.Antigravity.TurnUsage && s.failure.holdLocked(ev)
		s.stateMu.Unlock()
		if !held {
			s.emit(ev)
		}

	case "agent_thought_chunk":
		text := extractACPChunkText(env.Update)
		if text == "" {
			return
		}
		s.stateMu.Lock()
		msgID := s.activeMessageID
		blockID := s.chunkBlockLocked(&s.thoughtBlock, &s.textBlock, env.Update)
		s.stateMu.Unlock()
		s.emit(AgentEvent{
			Kind: EventReasoningDelta,
			Raw:  append(json.RawMessage(nil), rawLine...),
			ReasoningDelta: &ReasoningDeltaEvent{
				MessageID: msgID,
				BlockID:   blockID,
				Delta:     text,
			},
		})

	case "tool_call", "tool_call_update":
		s.stateMu.Lock()
		s.failure.answered = false
		s.stateMu.Unlock()
		s.handleToolCallUpdate(env.Update, rawLine, head.SessionUpdate == "tool_call")

	case "plan":
		s.handlePlanUpdate(env.Update, rawLine)

	case "usage_update":
		if reportsAgyTurnUsage(env.Update) {
			s.stateMu.Lock()
			s.failure.answered = true
			s.stateMu.Unlock()
		}
		s.handleUsageUpdate(env.Update, rawLine)

	case "config_option_update":
		var p struct {
			ConfigOptions []acpConfigOption `json:"configOptions"`
		}
		if json.Unmarshal(env.Update, &p) == nil && len(p.ConfigOptions) > 0 {
			s.stateMu.Lock()
			s.configOptions = p.ConfigOptions
			if opt, ok := findACPConfigOption(p.ConfigOptions, isACPModelConfigOption); ok && opt.CurrentValue != "" {
				s.currentModel = opt.CurrentValue
			}
			s.stateMu.Unlock()
			if opt, ok := findACPConfigOption(p.ConfigOptions, isACPModeConfigOption); ok && opt.CurrentValue != "" {
				s.observeMode(opt.CurrentValue)
			}
		}

	case "current_mode_update":
		var p struct {
			CurrentModeID string `json:"currentModeId"`
		}
		if json.Unmarshal(env.Update, &p) == nil && p.CurrentModeID != "" {
			s.observeMode(p.CurrentModeID)
		}
	}
}

func extractACPChunkText(raw json.RawMessage) string {
	var p struct {
		Content json.RawMessage `json:"content"`
		Text    string          `json:"text"`
		Delta   string          `json:"delta"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return ""
	}
	if len(p.Content) > 0 {
		if text := extractACPContentText(p.Content); text != "" {
			return text
		}
	}
	if p.Text != "" {
		return p.Text
	}
	return p.Delta
}

func extractACPContentText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
	}
	if trimmed[0] == '[' {
		var blocks []json.RawMessage
		if json.Unmarshal(trimmed, &blocks) == nil {
			var b strings.Builder
			for _, blk := range blocks {
				b.WriteString(extractACPContentText(blk))
			}
			return b.String()
		}
	}
	if trimmed[0] == '{' {
		var obj struct {
			Type    string          `json:"type"`
			Text    string          `json:"text"`
			Content json.RawMessage `json:"content"`
			Path    string          `json:"path"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			if obj.Text != "" {
				return obj.Text
			}
			if len(obj.Content) > 0 {
				return extractACPContentText(obj.Content)
			}
			if obj.Type == "diff" && obj.Path != "" {
				return "Updated " + obj.Path
			}
		}
	}
	return ""
}

func (s *acpSession) handleToolCallUpdate(rawUpdate, rawLine []byte, isInitial bool) {
	var p struct {
		ToolCallID string            `json:"toolCallId"`
		Title      string            `json:"title"`
		Kind       string            `json:"kind"`
		Status     string            `json:"status"`
		RawInput   json.RawMessage   `json:"rawInput"`
		RawOutput  json.RawMessage   `json:"rawOutput"`
		Content    json.RawMessage   `json:"content"`
		Locations  []acpToolLocation `json:"locations"`
		Error      string            `json:"error"`
	}
	if err := json.Unmarshal(rawUpdate, &p); err != nil {
		return
	}
	callID := strings.TrimSpace(p.ToolCallID)
	if callID == "" {
		return
	}

	var inputMap map[string]any
	var inputJSON string
	if len(p.RawInput) > 0 && string(bytes.TrimSpace(p.RawInput)) != "null" {
		inputJSON = strings.TrimSpace(string(p.RawInput))
		_ = json.Unmarshal(p.RawInput, &inputMap)
	}

	paths := collectACPTouchedPaths(p.Locations, inputMap)
	outputPreview := extractACPToolOutput(p.RawOutput, p.Content)

	s.stateMu.Lock()
	existing := s.openItems[callID]
	if existing == nil {
		existing = &acpOpenItem{
			ItemID:    callID,
			StartedAt: time.Now(),
		}
		s.openItems[callID] = existing
		if isInitial {
			s.textBlock.ended, s.thoughtBlock.ended = true, true
		}
	}

	if p.Title != "" {
		existing.Title = p.Title
	}
	if p.Kind != "" || existing.Kind == "" {
		toolName := existing.ToolName
		if p.Title != "" && toolName == "" {
			toolName = p.Title
		}
		if p.Kind != "" {
			if toolName == "" {
				toolName = p.Kind
			}
			existing.Kind = mapACPToolKind(p.Kind, toolName)
		} else if existing.Kind == "" {
			existing.Kind = classifyToolKind(toolName)
		}
		existing.ToolName = toolName
	}
	if existing.ToolName == "" {
		existing.ToolName = existing.Title
	}
	if existing.Title == "" {
		existing.Title = existing.ToolName
	}
	if inputJSON != "" {
		existing.InputJSON = inputJSON
		existing.InputSummary = summarizeToolInput(existing.ToolName, inputMap, inputJSON)
	}
	if len(paths) > 0 {
		existing.TouchedPaths = paths
	}
	if given(p.Content) {
		existing.Content = p.Content
	}

	phase := mapACPToolStatus(p.Status, isInitial)
	existing.Formed = existing.Formed || phase == protocol.TurnPhaseForming
	var durationMs int64
	if phase == protocol.TurnPhaseDone || phase == protocol.TurnPhaseFailed {
		durationMs = time.Since(existing.StartedAt).Milliseconds()
		delete(s.openItems, callID)
	}

	itemSnap := *existing
	midBlock := s.textBlock.id != "" && !s.textBlock.ended
	s.stateMu.Unlock()

	errText := strings.TrimSpace(p.Error)
	if phase == protocol.TurnPhaseFailed && errText == "" {
		if outputPreview != "" {
			errText = strings.TrimSpace(outputPreview)
		} else {
			errText = "tool call " + strings.TrimSpace(p.Status)
		}
	}

	s.emit(AgentEvent{
		Kind:     EventToolCallUpdate,
		Raw:      append(json.RawMessage(nil), rawLine...),
		MidBlock: midBlock,
		ToolCallUpdate: &ToolCallUpdateEvent{
			ItemID:        callID,
			ToolCallID:    callID,
			Kind:          itemSnap.Kind,
			Phase:         phase,
			ToolName:      itemSnap.ToolName,
			Title:         itemSnap.Title,
			InputSummary:  itemSnap.InputSummary,
			InputJSON:     itemSnap.InputJSON,
			OutputPreview: strings.TrimSpace(outputPreview),
			TouchedPaths:  itemSnap.TouchedPaths,
			DurationMs:    durationMs,
			Error:         errText,
			Formed:        itemSnap.Formed,
		},
	})
}

func mapACPToolKind(acpKind, fallbackName string) protocol.TurnItemKind {
	switch strings.ToLower(strings.TrimSpace(acpKind)) {
	case "execute":
		return protocol.TurnItemCommand
	case "edit", "delete", "move":
		return protocol.TurnItemFileEdit
	case "read":
		return protocol.TurnItemFileRead
	case "search":
		return protocol.TurnItemSearch
	case "fetch":
		return protocol.TurnItemWebSearch
	case "mcp":
		return protocol.TurnItemMCPTool
	default:
		return classifyToolKind(fallbackName)
	}
}

func mapACPToolStatus(status string, isInitial bool) protocol.TurnItemPhase {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "pending":
		return protocol.TurnPhaseForming
	case "in_progress", "running":
		return protocol.TurnPhaseRunning
	case "completed", "done", "succeeded":
		return protocol.TurnPhaseDone
	case "failed", "error", "cancelled", "canceled":
		return protocol.TurnPhaseFailed
	default:
		if isInitial {
			return protocol.TurnPhaseRunning
		}
		return protocol.TurnPhaseRunning
	}
}

func extractACPToolOutput(rawOutput, content json.RawMessage) string {
	if len(rawOutput) > 0 {
		trimmed := bytes.TrimSpace(rawOutput)
		if len(trimmed) > 0 && string(trimmed) != "null" {
			if trimmed[0] == '"' {
				var s string
				if json.Unmarshal(trimmed, &s) == nil && s != "" {
					return s
				}
			}
			var obj map[string]any
			if json.Unmarshal(trimmed, &obj) == nil {
				for _, k := range []string{"output", "stdout", "text", "result", "message", "error"} {
					if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
						return s
					}
				}
			}
			return string(trimmed)
		}
	}
	if len(content) > 0 {
		return extractACPContentText(content)
	}
	return ""
}

func extractACPCommand(input map[string]any) string {
	if len(input) == 0 {
		return ""
	}
	for _, key := range []string{"command", "cmd", "CommandLine", "commandLine"} {
		if raw, ok := input[key]; ok {
			if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func collectACPTouchedPaths(locations []acpToolLocation, input map[string]any) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, dup := seen[p]; dup {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	for _, loc := range locations {
		add(loc.Path)
	}
	for _, p := range extractTouchedPaths(input) {
		add(p)
	}
	for _, key := range []string{"TargetFile", "AbsolutePath", "DirectoryPath", "SearchPath", "Path"} {
		if raw, ok := input[key]; ok {
			if s, ok := raw.(string); ok {
				add(s)
			}
		}
	}
	return out
}

func (s *acpSession) handlePlanUpdate(rawUpdate, rawLine []byte) {
	var p struct {
		Entries json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(rawUpdate, &p); err != nil {
		return
	}
	ev, ok := planEvent(p.Entries, rawLine)
	if !ok {
		return
	}
	s.emit(ev)

	var b strings.Builder
	b.WriteString("Plan:\n")
	for _, step := range ev.PlanUpdated.Steps {
		box := "[ ]"
		switch step.Status {
		case "completed":
			box = "[x]"
		case "in_progress":
			box = "[-]"
		}
		fmt.Fprintf(&b, "- %s %s\n", box, step.Title)
	}
	summary := b.String()
	if summary == "Plan:\n" {
		return
	}

	s.stateMu.Lock()
	msgID := s.activeMessageID
	blockID := s.nextBlockIDLocked()
	s.thoughtBlock = acpTextBlock{} // The plan stands between the thoughts.
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind: EventReasoningDelta,
		Raw:  append(json.RawMessage(nil), rawLine...),
		ReasoningDelta: &ReasoningDeltaEvent{
			MessageID: msgID,
			BlockID:   blockID,
			Delta:     summary,
		},
	})
}

type acpUsagePayload struct {
	Used              int64 `json:"used"`
	Size              int64 `json:"size"`
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
	ThoughtTokens     int64 `json:"thoughtTokens"`
	ReasoningTokens   int64 `json:"reasoningTokens"`
	TotalTokens       int64 `json:"totalTokens"`
	Cost              *struct {
		Amount   float64 `json:"amount"`
		Currency string  `json:"currency"`
	} `json:"cost,omitempty"`
}

func (p *acpUsagePayload) toProtocol() (protocol.TokenUsage, *protocol.ContextUsage) {
	reasoning := p.ThoughtTokens
	if reasoning == 0 {
		reasoning = p.ReasoningTokens
	}
	total := p.TotalTokens
	if total == 0 {
		total = p.InputTokens + p.OutputTokens + reasoning
	}
	if total == 0 && p.Used > 0 {
		total = p.Used
	}
	u := protocol.TokenUsage{
		InputTokens:      p.InputTokens,
		OutputTokens:     p.OutputTokens,
		CacheReadTokens:  p.CachedReadTokens,
		CacheWriteTokens: p.CachedWriteTokens,
		ReasoningTokens:  reasoning,
		TotalTokens:      total,
	}
	if p.Cost != nil && (p.Cost.Currency == "" || strings.EqualFold(p.Cost.Currency, "USD")) {
		u.EstimatedCostUSD = p.Cost.Amount
	}

	var cu *protocol.ContextUsage
	if p.Size > 0 {
		used := p.Used
		if used == 0 {
			used = total
		}
		pct := float64(used) / float64(p.Size) * 100
		if pct > 100 {
			pct = 100
		}
		cu = &protocol.ContextUsage{
			UsedTokens:  used,
			LimitTokens: p.Size,
			PercentUsed: pct,
		}
	}
	return u, cu
}

// costOfTurn gives what the turn has cost: ACP tells the session's total, and
// the end of a turn may bring usage without one.
func (s *acpSession) costOfTurn(total float64) float64 {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if total > 0 {
		s.turnCost = s.cost.turn(s.adapter.DriverID(), s.providerSessionID, total)
	}
	return s.turnCost
}

func (s *acpSession) handleUsageUpdate(rawUpdate, rawLine []byte) {
	var p acpUsagePayload
	if err := json.Unmarshal(rawUpdate, &p); err != nil {
		return
	}
	u, cu := p.toProtocol()
	u.EstimatedCostUSD = s.costOfTurn(u.EstimatedCostUSD)
	if u.TotalTokens == 0 && u.InputTokens == 0 && u.OutputTokens == 0 && cu == nil {
		return
	}
	s.emit(AgentEvent{
		Kind: EventUsageUpdate,
		Raw:  append(json.RawMessage(nil), rawLine...),
		UsageUpdate: &UsageUpdateEvent{
			Usage:        u,
			ContextUsage: cu,
		},
	})
}
