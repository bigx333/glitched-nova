package provider

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/protocol"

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

	rateLimits rateLimitTracker[*codexSession]
	nativePlan atomic.Bool // last app-server that was asked for collaboration modes

	mu           sync.RWMutex
	cachedModels []protocol.ModelInfo
	defaultModel string
	cachedLoaded bool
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
			string(protocol.PermissionPlan),
		},
		EffortLevels: []string{
			string(protocol.EffortMinimal),
			string(protocol.EffortLow),
			string(protocol.EffortMedium),
			string(protocol.EffortHigh),
			string(protocol.EffortXHigh),
			string(protocol.EffortMax),
		},
		NativePlanMode:    a.nativePlan.Load(),
		PromptSuggestions: true,
		SteerAttachments:  true,
	}
}

// CachedModels returns the most recently discovered live Codex models and default model.
func (a *CodexAdapter) CachedModels() ([]protocol.ModelInfo, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.cachedModels) == 0 {
		return nil, a.defaultModel
	}
	out := make([]protocol.ModelInfo, len(a.cachedModels))
	copy(out, a.cachedModels)
	return out, a.defaultModel
}

func (a *CodexAdapter) setCachedModels(models []protocol.ModelInfo, defaultModel string) {
	cloned := make([]protocol.ModelInfo, len(models))
	copy(cloned, models)
	a.mu.Lock()
	a.cachedModels = cloned
	a.defaultModel = strings.TrimSpace(defaultModel)
	a.cachedLoaded = true
	a.mu.Unlock()
}

func (a *CodexAdapter) observeSessionModel(modelID string) {
	modelID = normalizeWireModel(modelID)
	// Codex repeats the model it was asked for, also one it does not have.
	if owner := protocol.ModelOwner(modelID); modelID == "" || (owner != "" && owner != CodexDriverID) {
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
		ProviderID:     CodexDriverID,
		Name:           modelID,
		Family:         codexModelFamily(modelID),
		SupportsImages: true,
		SupportsEffort: true,
		Speeds:         []protocol.ModelSpeed{protocol.ModelSpeedFast},
		Enabled:        true,
	})
	if a.defaultModel == "" {
		a.defaultModel = modelID
	}
}

// Models returns the cached live Codex CLI models, discovering them on demand
// from `codex app-server` (`model/list`) and local Codex cache/config if not yet cached.
func (a *CodexAdapter) Models(ctx context.Context) ([]protocol.ModelInfo, error) {
	a.mu.RLock()
	loaded := a.cachedLoaded
	if loaded {
		out := make([]protocol.ModelInfo, len(a.cachedModels))
		copy(out, a.cachedModels)
		a.mu.RUnlock()
		return out, nil
	}
	a.mu.RUnlock()

	bin, err := resolveBinary(a.cfg.BinaryPath, "codex")
	if err != nil {
		a.setCachedModels(nil, "")
		return nil, nil
	}
	models, defModel := a.discoverModels(ctx, bin)
	a.setCachedModels(models, defModel)
	out := make([]protocol.ModelInfo, len(models))
	copy(out, models)
	return out, nil
}

// Probe checks the local Codex CLI: resolves the binary, runs `codex --version`,
// runs `codex login status`, and when available and authenticated queries live
// models via `codex app-server` `model/list` (with local cache/config enrichment).
func (a *CodexAdapter) Probe(ctx context.Context) (protocol.ProviderInfo, error) {
	now := time.Now().UTC()
	info := protocol.ProviderInfo{
		ID:           CodexDriverID,
		Name:         "Codex",
		Capabilities: a.Capabilities(),
		CheckedAt:    &now,
	}

	bin, err := resolveBinary(a.cfg.BinaryPath, "codex")
	if err != nil {
		a.setCachedModels(nil, "")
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

	if info.Authenticated {
		models, defModel := a.discoverModels(ctx, bin)
		a.setCachedModels(models, defModel)
		info.Models = models
		info.DefaultModel = defModel
	} else {
		a.setCachedModels(nil, "")
	}

	return info, nil
}

// codexHomeDir is Codex's home, in a session with sessionEnv if given.
func (a *CodexAdapter) codexHomeDir(sessionEnv ...map[string]string) string {
	layers := append([]map[string]string{a.cfg.Env}, sessionEnv...)
	if dir := strings.TrimSpace(lookupEnvLayer("CODEX_HOME", layers...)); dir != "" {
		if strings.HasPrefix(dir, "~/") {
			if home := a.userHomeDir(sessionEnv...); home != "" {
				return filepath.Join(home, dir[2:])
			}
		}
		return dir
	}
	if home := a.userHomeDir(sessionEnv...); home != "" {
		return filepath.Join(home, ".codex")
	}
	return ""
}

func (a *CodexAdapter) userHomeDir(sessionEnv ...map[string]string) string {
	layers := append([]map[string]string{a.cfg.Env}, sessionEnv...)
	if h := strings.TrimSpace(lookupEnvLayer("HOME", layers...)); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func (a *CodexAdapter) discoveryTimeout() time.Duration {
	if a.cfg.ProbeTimeout > 0 {
		return a.cfg.ProbeTimeout
	}
	return DefaultModelDiscoveryTimeout
}

// discoverModels queries live models from `codex app-server` (`model/list`),
// enriching context windows from `<CODEX_HOME>/models_cache.json` and resolving
// active default from `isDefault` or `<CODEX_HOME>/config.toml`.
func (a *CodexAdapter) discoverModels(ctx context.Context, bin string) ([]protocol.ModelInfo, string) {
	codexHome := a.codexHomeDir()
	cacheModels, ctxBySlug := readCodexModelsCache(codexHome)
	cfgDefault := readCodexConfigDefaultModel(codexHome)

	discCtx, cancel := context.WithTimeout(ctx, a.discoveryTimeout())
	defer cancel()

	liveModels, liveDefault, err := a.discoverModelsLive(discCtx, bin, false)
	if err == nil && len(liveModels) > 0 {
		for i := range liveModels {
			if liveModels[i].ContextWindow == 0 {
				if cw, ok := ctxBySlug[liveModels[i].ID]; ok && cw > 0 {
					liveModels[i].ContextWindow = cw
				}
			}
		}
		defModel := liveDefault
		if defModel == "" {
			defModel = cfgDefault
		}
		if defModel != "" {
			liveModels = markCodexDefaultModel(liveModels, defModel)
		}
		return liveModels, defModel
	}

	// Offline / app-server fallback: use local CLI cache & configured default
	// without ever fabricating hardcoded stale model IDs.
	models := cacheModels
	if cfgDefault != "" {
		found := false
		for _, m := range models {
			if m.ID == cfgDefault {
				found = true
				break
			}
		}
		if !found {
			models = append([]protocol.ModelInfo{{
				ID:             cfgDefault,
				ProviderID:     CodexDriverID,
				Name:           cfgDefault,
				Family:         codexModelFamily(cfgDefault),
				ContextWindow:  ctxBySlug[cfgDefault],
				SupportsImages: true,
				SupportsEffort: true,
				Speeds:         []protocol.ModelSpeed{protocol.ModelSpeedFast},
				Enabled:        true,
			}}, models...)
		}
		models = markCodexDefaultModel(models, cfgDefault)
	}
	return models, cfgDefault
}

// discoverModelsLive runs the short-lived discovery app-server. When a
// rate-limit store is attached it also reads usage after model/list;
// waitUsage holds the return until that answer (bounded by
// codexUsageProbeGrace), otherwise it finishes in the background.
func (a *CodexAdapter) discoverModelsLive(ctx context.Context, bin string, waitUsage bool) ([]protocol.ModelInfo, string, error) {
	args := make([]string, 0, len(a.cfg.ExtraArgs)+1)
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, "app-server")

	cmd := exec.Command(bin, args...)
	ConfigureProcessGroup(cmd)
	cmd.Env = buildCommandEnv(a.cfg.Env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", fmt.Errorf("codex discovery stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", fmt.Errorf("codex discovery stdout pipe: %w", err)
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		return nil, "", fmt.Errorf("start codex discovery app-server: %w", err)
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

	type rpcResult struct {
		models   []protocol.ModelInfo
		defModel string
		err      error
	}
	resCh := make(chan rpcResult, 1)
	var usageDone chan struct{}
	if a.rateLimits.store() != nil {
		usageDone = make(chan struct{})
	}

	go func() {
		defer close(resCh)
		defer func() {
			if usageDone != nil {
				close(usageDone)
			}
		}()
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
							Result json.RawMessage `json:"result"`
							Error  *codexRPCError  `json:"error"`
						}
						if json.Unmarshal(trimmed, &env) == nil && len(env.ID) > 0 {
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
				if err != nil {
					return nil, err
				}
			}
		}

		if _, err := call("initialize", map[string]any{
			"clientInfo": map[string]any{
				"name":    "nova",
				"title":   "Nova",
				"version": "0.1.0",
			},
			"capabilities": map[string]any{
				"experimentalApi": true,
			},
		}); err != nil {
			resCh <- rpcResult{err: err}
			return
		}
		if err := writeJSON(map[string]any{
			"jsonrpc": "2.0",
			"method":  "initialized",
			"params":  map[string]any{},
		}); err != nil {
			resCh <- rpcResult{err: err}
			return
		}

		var models []protocol.ModelInfo
		seenIDs := make(map[string]struct{})
		seenCursors := make(map[string]struct{})
		var cursor string
		var defaultModel string

		for {
			params := map[string]any{
				"limit":         50,
				"includeHidden": false,
			}
			if cursor != "" {
				params["cursor"] = cursor
			}
			raw, err := call("model/list", params)
			if err != nil {
				resCh <- rpcResult{err: err}
				return
			}
			pageModels, pageDefault, nextCursor, err := parseCodexModelListPage(raw)
			if err != nil {
				resCh <- rpcResult{err: err}
				return
			}
			for _, m := range pageModels {
				if _, dup := seenIDs[m.ID]; dup {
					continue
				}
				seenIDs[m.ID] = struct{}{}
				models = append(models, m)
			}
			if defaultModel == "" && pageDefault != "" {
				defaultModel = pageDefault
			}
			nextCursor = strings.TrimSpace(nextCursor)
			if nextCursor == "" {
				break
			}
			if _, seen := seenCursors[nextCursor]; seen {
				break
			}
			seenCursors[nextCursor] = struct{}{}
			cursor = nextCursor
		}

		if defaultModel != "" {
			models = markCodexDefaultModel(models, defaultModel)
		}
		resCh <- rpcResult{models: models, defModel: defaultModel}
		if usageDone == nil {
			return
		}
		// Same app-server, no extra spawn: read subscription usage.
		u := codexUsageFailed()
		if raw, err := call("account/rateLimits/read", nil); err == nil {
			u = parseCodexRateLimitsRead(raw)
		}
		u.AccountKey = a.loginKey()
		a.rateLimits.apply(u)
	}()

	select {
	case <-ctx.Done():
		cleanup()
		return nil, "", ctx.Err()
	case res := <-resCh:
		if res.err == nil && usageDone != nil {
			wait := func(cancel <-chan struct{}) {
				timer := time.NewTimer(codexUsageProbeGrace)
				defer timer.Stop()
				select {
				case <-usageDone:
				case <-timer.C:
				case <-cancel:
				}
				cleanup()
			}
			if !waitUsage {
				// Usage is best-effort: never hold the model catalog for it.
				go wait(nil)
				return res.models, res.defModel, res.err
			}
			wait(ctx.Done())
			return res.models, res.defModel, res.err
		}
		cleanup()
		return res.models, res.defModel, res.err
	}
}

// codexUsageProbeGrace bounds how long discovery waits for
// account/rateLimits/read after the model catalog arrived.
const codexUsageProbeGrace = 8 * time.Second

func parseCodexModelListPage(raw json.RawMessage) ([]protocol.ModelInfo, string, string, error) {
	var payload struct {
		Data       []codexWireModel `json:"data"`
		Models     []codexWireModel `json:"models"`
		NextCursor string           `json:"nextCursor"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, "", "", err
	}
	wire := payload.Data
	if len(wire) == 0 {
		wire = payload.Models
	}
	out := make([]protocol.ModelInfo, 0, len(wire))
	var defaultModel string
	for _, m := range wire {
		if m.Hidden {
			continue
		}
		id := strings.TrimSpace(m.Model)
		if id == "" {
			id = strings.TrimSpace(m.ID)
		}
		if id == "" {
			continue
		}
		name := strings.TrimSpace(m.DisplayName)
		if name == "" {
			name = id
		}
		supportsImages := true
		if len(m.InputModalities) > 0 {
			supportsImages = slices.Contains(m.InputModalities, "image")
		}
		supportsEffort := true
		if m.SupportedReasoningEfforts != nil {
			supportsEffort = len(m.SupportedReasoningEfforts) > 0
		}
		var tags []string
		if m.IsDefault {
			tags = append(tags, "default")
			if defaultModel == "" {
				defaultModel = id
			}
		}
		speeds := parseCodexWireSpeeds(m)
		out = append(out, protocol.ModelInfo{
			ID:             id,
			ProviderID:     CodexDriverID,
			Name:           name,
			Family:         codexModelFamily(id),
			ContextWindow:  m.ContextWindow,
			SupportsImages: supportsImages,
			SupportsEffort: supportsEffort,
			Speeds:         speeds,
			Enabled:        true,
			Tags:           tags,
		})
	}
	return out, defaultModel, payload.NextCursor, nil
}

func parseCodexWireSpeeds(m codexWireModel) []protocol.ModelSpeed {
	hasExplicit := m.ServiceTiers != nil || m.AdditionalSpeedTiers != nil || m.Speeds != nil
	var speeds []protocol.ModelSpeed
	addSpeed := func(raw string) {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "fast", "priority":
			if !slices.Contains(speeds, protocol.ModelSpeedFast) {
				speeds = append(speeds, protocol.ModelSpeedFast)
			}
		case "ultrafast", "superfast":
			if !slices.Contains(speeds, protocol.ModelSpeedUltrafast) {
				speeds = append(speeds, protocol.ModelSpeedUltrafast)
			}
		}
	}
	for _, tier := range m.ServiceTiers {
		addSpeed(tier.ID)
	}
	for _, tier := range m.AdditionalSpeedTiers {
		addSpeed(tier)
	}
	for _, tier := range m.Speeds {
		addSpeed(tier)
	}
	if !hasExplicit {
		return []protocol.ModelSpeed{protocol.ModelSpeedFast}
	}
	return speeds
}

func markCodexDefaultModel(models []protocol.ModelInfo, defaultID string) []protocol.ModelInfo {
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

func codexModelFamily(id string) string {
	lower := strings.ToLower(strings.TrimSpace(id))
	switch {
	case strings.Contains(lower, "codex"):
		return "codex"
	case strings.HasPrefix(lower, "gpt-"):
		parts := strings.Split(lower, "-")
		if len(parts) >= 2 {
			return "gpt-" + parts[1]
		}
		return "gpt"
	case strings.HasPrefix(lower, "o"):
		return "o-series"
	default:
		return "codex"
	}
}

func readCodexModelsCache(codexHome string) ([]protocol.ModelInfo, map[string]int64) {
	ctxBySlug := make(map[string]int64)
	if codexHome == "" {
		return nil, ctxBySlug
	}
	raw, err := os.ReadFile(filepath.Join(codexHome, "models_cache.json"))
	if err != nil {
		return nil, ctxBySlug
	}
	var cache struct {
		Models []struct {
			Slug                     string   `json:"slug"`
			DisplayName              string   `json:"display_name"`
			Visibility               string   `json:"visibility"`
			ContextWindow            int64    `json:"context_window"`
			InputModalities          []string `json:"input_modalities"`
			SupportedReasoningLevels []any    `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &cache); err != nil {
		return nil, ctxBySlug
	}
	var out []protocol.ModelInfo
	seen := make(map[string]struct{}, len(cache.Models))
	for _, m := range cache.Models {
		id := strings.TrimSpace(m.Slug)
		if id == "" {
			continue
		}
		if m.ContextWindow > 0 {
			ctxBySlug[id] = m.ContextWindow
		}
		if strings.EqualFold(strings.TrimSpace(m.Visibility), "hide") {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		name := strings.TrimSpace(m.DisplayName)
		if name == "" {
			name = id
		}
		supportsImages := true
		if len(m.InputModalities) > 0 {
			supportsImages = slices.Contains(m.InputModalities, "image")
		}
		supportsEffort := true
		if m.SupportedReasoningLevels != nil {
			supportsEffort = len(m.SupportedReasoningLevels) > 0
		}
		out = append(out, protocol.ModelInfo{
			ID:             id,
			ProviderID:     CodexDriverID,
			Name:           name,
			Family:         codexModelFamily(id),
			ContextWindow:  m.ContextWindow,
			SupportsImages: supportsImages,
			SupportsEffort: supportsEffort,
			Speeds:         []protocol.ModelSpeed{protocol.ModelSpeedFast},
			Enabled:        true,
		})
	}
	return out, ctxBySlug
}

// readCodexConfigDefaultModel parses the top-level `model = "..."` setting from
// `<codexHome>/config.toml` without touching any credential files.
func readCodexConfigDefaultModel(codexHome string) string {
	if codexHome == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			// Stop at first TOML table header; default `model` is top-level.
			break
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok || strings.TrimSpace(key) != "model" {
			continue
		}
		val = strings.TrimSpace(val)
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') {
			quote := val[0]
			if end := strings.IndexByte(val[1:], quote); end >= 0 {
				return normalizeWireModel(val[1 : 1+end])
			}
		}
		if idx := strings.IndexByte(val, '#'); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		return normalizeWireModel(val)
	}
	return ""
}

func (a *CodexAdapter) runPassiveCmd(ctx context.Context, bin string, args ...string) ([]byte, error) {
	fullArgs := make([]string, 0, len(a.cfg.ExtraArgs)+len(args))
	fullArgs = append(fullArgs, a.cfg.ExtraArgs...)
	fullArgs = append(fullArgs, args...)
	cmd := exec.CommandContext(ctx, bin, fullArgs...)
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
					info.Authenticated, info.SignedOut = b, !b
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
		info.Authenticated, info.SignedOut = false, true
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
	case protocol.PermissionPlan:
		return "on-request", "read-only"
	case protocol.PermissionSupervised:
		return "untrusted", "workspace-write"
	default:
		return "untrusted", "workspace-write"
	}
}

// AnswersQuestions implements QuestionAdapter.
func (a *CodexAdapter) AnswersQuestions() {}

// StartSession launches `codex app-server` over stdio JSON-RPC 2.0, completes
// the `initialize` / `initialized` handshake, and starts or resumes a thread.
func (a *CodexAdapter) StartSession(ctx context.Context, req SessionRequest, ctrl *TurnControl) (Session, error) {
	if req.DisableTools {
		return nil, fmt.Errorf("%w: codex provider cannot enforce a tool-free read-only review boundary", ErrUnsupported)
	}
	bin, err := resolveBinary(a.cfg.BinaryPath, "codex")
	if err != nil {
		return nil, err
	}
	if ctrl == nil {
		ctrl = NewTurnControl(ctx)
	}

	args := make([]string, 0, len(a.cfg.ExtraArgs)+len(req.CodexMCPArgs)+1+len(req.ExtraArgs))
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, req.CodexMCPArgs...)
	args = append(args, codexSkillArgs(req.Skills.Off)...)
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
		return nil, launchError("start codex app-server", cmd.Dir, err)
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
		adapter:           a,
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
		checkTerminals:    make(chan struct{}, 1),
	}
	s.promptSuggestionsEnabled.Store(req.PromptSuggestions)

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
	a.rateLimits.addSession(s, s.done)
	go s.watchTerminals()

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
	ReqID     string
	RawID     json.RawMessage
	Method    string
	RawParams json.RawMessage
	Request   protocol.RuntimeRequest
}

type codexOpenItem struct {
	ItemID       string
	Kind         protocol.TurnItemKind
	ToolName     string
	Title        string
	InputSummary string
	TouchedPaths []string
	Edits        []FileEdit
	StartedAt    time.Time
}

type codexSession struct {
	adapter *CodexAdapter
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	ctrl    *TurnControl
	req     SessionRequest

	nextID  atomic.Int64
	writeMu sync.Mutex

	rpcMu      sync.Mutex
	pendingRPC map[int64]chan codexRPCResponse

	promptSuggestionsEnabled atomic.Bool

	stateMu           sync.Mutex
	providerSessionID string
	copiedFrom        string // set before StartSession returns
	activeRunID       string
	activeTurnID      string
	activeMessageID   string
	turnStartedEmit   string
	turnSeq           uint64
	plan              codexPlanMode
	// usageTotal is the last thread-cumulative tokenUsage.total seen;
	// runUsage sums the deltas across every Codex turn in this run.
	usageTotal        *protocol.TokenUsage
	contextTokens     int64 // in the context, as last told
	compacting        bool
	compactingFrom    int64 // contextTokens as a compaction began
	compactedTo       int64 // what Codex counts in the context since then
	compactItems      bool  // Compactions come as items, and then maybe once more in the older way.
	runUsage          protocol.TokenUsage
	sampleCancel      context.CancelFunc
	closed            bool
	granted           bool   // Something was allowed for the session, which only Codex knows.
	tellInstructions  string // goes with the next message, as Codex didn't take it by itself
	untold            bool   // The next turn brings the conversation its instructions.
	serverRequests    map[string]*codexPendingRequest
	openItems         map[string]*codexOpenItem
	streamedTextItems map[string]bool
	openText          atomic.Bool // A message item streams.
	cmdOffsets        map[string]int64
	terminals         map[string]BackgroundWork // by Codex processId, not OS pid
	checkTerminals    chan struct{}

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

func (s *codexSession) CopiedFrom() string { return s.copiedFrom }

// SetPromptSuggestionsEnabled toggles Codex prompt prediction at runtime and
// cancels any in-flight thread/sample call when disabled.
func (s *codexSession) SetPromptSuggestionsEnabled(enabled bool) {
	s.promptSuggestionsEnabled.Store(enabled)
	if !enabled {
		s.cancelInFlightSample()
	}
}

func (s *codexSession) cancelInFlightSample() {
	s.stateMu.Lock()
	cancel := s.sampleCancel
	s.sampleCancel = nil
	s.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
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
	if ev.Kind == EventToolCallUpdate {
		ev.MidBlock = s.openText.Load()
	}

	s.emitMu.RLock()
	defer s.emitMu.RUnlock()
	if s.eventsClosed {
		return
	}
	s.ctrl.emit(s.events, s.done, ev)
}

func (s *codexSession) closeEvents() {
	s.emitMu.Lock()
	if !s.eventsClosed {
		s.eventsClosed = true
		s.ctrl.logLostEvents(s.req.ThreadID)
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

// hubConfig are the user's settings on the hub that hold in this session. They
// would beat the project's own .codex/config.toml, so what that sets is left out,
// also in a project that Codex only comes to trust as the conversation begins. If
// Codex can't say what the project sets, none are passed on.
func (s *codexSession) hubConfig(ctx context.Context) map[string]any {
	if s.req.Hub.Codex == nil || len(*s.req.Hub.Codex) == 0 {
		return nil
	}
	config := maps.Clone(map[string]any(*s.req.Hub.Codex))
	params := map[string]any{"includeLayers": true}
	if s.req.Cwd != "" {
		params["cwd"] = s.req.Cwd
	}
	res, err := s.call(ctx, "config/read", params)
	if err != nil {
		return nil
	}
	var read struct {
		Layers []struct {
			Name struct {
				Type string `json:"type"`
			} `json:"name"`
			Config map[string]any `json:"config"`
		} `json:"layers"`
	}
	if json.Unmarshal(res, &read) != nil || read.Layers == nil {
		return nil
	}
	for _, layer := range read.Layers {
		if layer.Name.Type != "project" {
			continue
		}
		for key, v := range layer.Config {
			if v != nil {
				delete(config, key)
			}
		}
	}
	return config
}

// questionConfig turns off what a question could act with beside the shell, which
// the sandbox holds: the user's MCP servers, apps, plugins, hooks and web search.
func (s *codexSession) questionConfig(ctx context.Context) (map[string]any, error) {
	res, err := s.call(ctx, "config/read", map[string]any{"includeLayers": false, "cwd": s.req.Cwd})
	if err != nil {
		return nil, fmt.Errorf("codex config/read: %w", err)
	}
	var read struct {
		Config *struct {
			Servers map[string]any `json:"mcp_servers"`
		} `json:"config"`
	}
	if err := json.Unmarshal(res, &read); err != nil || read.Config == nil {
		return nil, errors.New("codex config/read: no config")
	}
	servers := make(map[string]any)
	for name := range read.Config.Servers {
		servers[name] = map[string]any{"enabled": false}
	}
	return map[string]any{
		"mcp_servers": servers,
		"features":    map[string]any{"apps": false, "plugins": false, "hooks": false},
		"notify":      []string{},
		"web_search":  "disabled",
	}, nil
}

func (s *codexSession) handshake(ctx context.Context) error {
	_, err := s.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "nova",
			"title":   "Nova",
			"version": "0.1.0",
		},
		"capabilities": map[string]any{
			"experimentalApi": true,
		},
	})
	if err != nil {
		return fmt.Errorf("codex initialize: %w", err)
	}
	if err := s.notify("initialized", map[string]any{}); err != nil {
		return fmt.Errorf("codex initialized notification: %w", err)
	}

	skillsRefused := false
	if root := strings.TrimSpace(s.req.Skills.Root); root != "" {
		skillsDir := filepath.Join(root, "skills")
		if _, err := s.call(ctx, "skills/extraRoots/set", map[string]any{
			"extraRoots": []string{skillsDir},
		}); err != nil {
			var rpcErr *codexRPCError
			if errors.As(err, &rpcErr) {
				skillsRefused = true
			} else {
				return fmt.Errorf("codex skills/extraRoots/set: %w", err)
			}
		}
	}

	approvalPolicy, sandbox := codexApprovalAndSandbox(s.req.PermissionMode)
	model := normalizeWireModel(s.req.Model)

	sp := strings.TrimSpace(s.req.SystemPrompt)
	if skillsRefused {
		if skillBlock := FormatPromptSkillList(s.req.Skills); skillBlock != "" {
			sp = strings.TrimSpace(sp + "\n\n" + skillBlock)
		}
	}

	var res json.RawMessage
	resumed := false
	var config map[string]any
	if s.req.OneQuestion {
		if config, err = s.questionConfig(ctx); err != nil {
			return err
		}
	} else {
		config = s.hubConfig(ctx)
	}
	if sid := strings.TrimSpace(s.req.ProviderSessionID); sid != "" {
		resumed = true
		params := map[string]any{
			"threadId":       sid,
			"approvalPolicy": approvalPolicy,
			"sandbox":        sandbox,
		}
		if s.req.Cwd != "" {
			params["cwd"] = s.req.Cwd
		}
		if model != "" {
			params["model"] = model
		}
		// Codex keeps to those in the conversation, and takes these when it compacts it.
		// Without them it would drop the old ones then and have none.
		if sp != "" {
			params["developerInstructions"] = sp
		}
		if s.pooled() {
			params["modelProvider"] = accountpool.CodexPoolProviderID
		}
		res, err = s.openThread(ctx, "thread/resume", params, config)
		if err != nil {
			if !s.changesSides(ctx, sid, err) {
				return fmt.Errorf("codex thread/resume: %w", err)
			}
			if res, err = s.openThread(ctx, "thread/fork", params, config); err != nil {
				return fmt.Errorf("codex thread/fork: %w", err)
			}
			s.copiedFrom = sid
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
		if s.req.OneQuestion {
			params["baseInstructions"], params["ephemeral"] = sp, true
			params["approvalPolicy"] = "never"
		} else if sp != "" {
			params["developerInstructions"] = sp
		}
		res, err = s.openThread(ctx, "thread/start", params, config)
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

	plan := s.negotiatePlanMode(ctx, resolvedModel, resolvedCwd)
	s.stateMu.Lock()
	s.plan = plan
	s.providerSessionID = sid
	s.stateMu.Unlock()

	if s.adapter != nil && resolvedModel != "" {
		s.adapter.observeSessionModel(resolvedModel)
	}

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
	if s.req.ResumeOnly || s.req.OneQuestion || len(s.req.Instructions) == 0 {
		return nil
	}
	if !resumed {
		s.stateMu.Lock()
		s.untold = true
		s.stateMu.Unlock()
	} else if update := s.req.instructionsUpdate(); update != "" {
		s.updateInstructions(ctx, sid, update)
	}
	return nil
}

// updateInstructions adds update to the conversation as a message of the
// developer, which Codex drops when it compacts and puts in the instructions of
// the resume. If this Codex can't, the update goes with the next message.
func (s *codexSession) updateInstructions(ctx context.Context, sid, update string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := s.call(ctx, "thread/inject_items", map[string]any{
		"threadId": sid,
		"items": []map[string]any{{
			"type": "message", "role": "developer",
			"content": []map[string]any{{"type": "input_text", "text": update}},
		}},
	}); err != nil {
		s.stateMu.Lock()
		s.tellInstructions, s.untold = update, true
		s.stateMu.Unlock()
		return
	}
	s.emit(AgentEvent{Kind: EventInstructionsTold})
}

// ListModels queries the running app-server via paginated `model/list` and
// refreshes the adapter's in-memory model cache. Never falls back to hardcoded models.
func (s *codexSession) ListModels(ctx context.Context) ([]protocol.ModelInfo, error) {
	var models []protocol.ModelInfo
	seenIDs := make(map[string]struct{})
	seenCursors := make(map[string]struct{})
	var cursor string
	var defaultModel string

	for {
		params := map[string]any{
			"limit":         50,
			"includeHidden": false,
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := s.call(ctx, "model/list", params)
		if err != nil {
			return nil, err
		}
		pageModels, pageDefault, nextCursor, err := parseCodexModelListPage(res)
		if err != nil {
			return nil, err
		}
		for _, m := range pageModels {
			if _, dup := seenIDs[m.ID]; dup {
				continue
			}
			seenIDs[m.ID] = struct{}{}
			models = append(models, m)
		}
		if defaultModel == "" && pageDefault != "" {
			defaultModel = pageDefault
		}
		nextCursor = strings.TrimSpace(nextCursor)
		if nextCursor == "" {
			break
		}
		if _, seen := seenCursors[nextCursor]; seen {
			break
		}
		seenCursors[nextCursor] = struct{}{}
		cursor = nextCursor
	}

	if s.adapter != nil {
		codexHome := s.adapter.codexHomeDir()
		_, ctxBySlug := readCodexModelsCache(codexHome)
		for i := range models {
			if models[i].ContextWindow == 0 {
				if cw, ok := ctxBySlug[models[i].ID]; ok && cw > 0 {
					models[i].ContextWindow = cw
				}
			}
		}
		if defaultModel == "" {
			defaultModel = readCodexConfigDefaultModel(codexHome)
		}
	}
	if defaultModel != "" {
		models = markCodexDefaultModel(models, defaultModel)
	}
	if s.adapter != nil && len(models) > 0 {
		s.adapter.setCachedModels(models, defaultModel)
	}
	return models, nil
}

type codexServiceTier struct {
	ID string `json:"id"`
}

type codexWireModel struct {
	ID                        string             `json:"id"`
	Model                     string             `json:"model"`
	DisplayName               string             `json:"displayName"`
	ContextWindow             int64              `json:"contextWindow"`
	Hidden                    bool               `json:"hidden"`
	IsDefault                 bool               `json:"isDefault"`
	InputModalities           []string           `json:"inputModalities"`
	SupportedReasoningEfforts []any              `json:"supportedReasoningEfforts"`
	ServiceTiers              []codexServiceTier `json:"serviceTiers"`
	AdditionalSpeedTiers      []string           `json:"additionalSpeedTiers"`
	Speeds                    []string           `json:"speeds"`
}

func (s *codexSession) SendTurn(ctx context.Context, input TurnInput) error {
	return s.sendTurn(ctx, input, "")
}

func (s *codexSession) sendTurn(ctx context.Context, input TurnInput, after protocol.PermissionMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.cancelInFlightSample()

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
		return explainQuit(ErrSessionClosed, false, s.cmd, s.ctrl, s.done, s.stderrBuf)
	}
	runID := strings.TrimSpace(input.RunID)
	if runID == "" {
		runID = s.req.RunID
	}
	threadID := s.providerSessionID
	if s.plan.waiting != "" && after == "" {
		s.stateMu.Unlock()
		return ErrTurnInProgress
	}
	if after != "" && s.ctrl.StopRequested() {
		s.stateMu.Unlock()
		return ErrTurnStopped
	}
	s.turnSeq++
	seq := s.turnSeq
	s.activeRunID = runID
	s.activeTurnID = turnID
	s.activeMessageID = msgID
	if after == "" {
		s.runUsage = protocol.TokenUsage{}
	}
	s.turnStartedEmit = ""
	s.plan.waiting, s.plan.proposals = "", nil
	planning := s.plan.model != "" && !input.Compact
	if planning {
		s.plan.next = TurnInput{
			RunID: runID, MessageID: msgID,
			Model:  cmp.Or(normalizeWireModel(input.Model), s.plan.model),
			Effort: cmp.Or(input.Effort, s.req.Effort), Speed: input.Speed,
		}
	}
	plan := s.plan
	if after != "" && after != protocol.PermissionPlan {
		s.plan = codexPlanMode{}
	}
	tell, untold := s.tellInstructions, s.untold && !input.Compact
	s.stateMu.Unlock()

	if after == "" {
		s.ctrl.BeginTurn(turnID)
	}

	params := map[string]any{
		"threadId":    threadID,
		"input":       buildCodexUserInputs(input.Text, input.Attachments),
		"serviceTier": nil,
	}
	if model := normalizeWireModel(input.Model); model != "" {
		params["model"] = model
	}
	if input.Effort != "" {
		params["effort"] = string(input.Effort)
	}
	if tell != "" {
		params["input"] = append([]map[string]any{{"type": "text", "text": asInstructions(tell)}}, buildCodexUserInputs(input.Text, input.Attachments)...)
	}
	switch input.Speed {
	case protocol.ModelSpeedFast:
		params["serviceTier"] = string(protocol.ModelSpeedFast)
	case protocol.ModelSpeedUltrafast:
		params["serviceTier"] = string(protocol.ModelSpeedUltrafast)
	}

	var res json.RawMessage
	var err error
	method := "turn/start"
	if input.Compact {
		method, params = "thread/compact/start", map[string]any{"threadId": threadID}
	} else if planning {
		err = s.configurePlan(ctx, plan, params, after)
	}
	if err == nil {
		res, err = s.call(ctx, method, params)
	}
	if planning && after == "" && codexModeRefused(err) {
		s.stateMu.Lock()
		s.plan = codexPlanMode{}
		s.stateMu.Unlock()
		s.adapter.nativePlan.Store(false)
		delete(params, "collaborationMode")
		res, err = s.call(ctx, method, params)
	}
	if err != nil {
		s.stateMu.Lock()
		if after != "" {
			s.plan = plan
		} else {
			s.activeTurnID = ""
			s.ctrl.EndTurn()
		}
		s.stateMu.Unlock()
		return fmt.Errorf("codex %s: %w", method, err)
	}
	if untold {
		s.stateMu.Lock()
		s.tellInstructions, s.untold = "", false
		s.stateMu.Unlock()
		s.emit(AgentEvent{Kind: EventInstructionsTold})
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
	} else if after != "" {
		return errors.New("codex turn/start: no turn id after plan answer")
	}

	shouldEmit := false
	s.stateMu.Lock()
	// A fast provider can emit turn/completed before the turn/start response is
	// processed. Don't resurrect a completed turn or overwrite the turn
	// that an answer to its plan has already started.
	turnAlreadyCompleted := s.activeTurnID == "" || s.turnSeq != seq || s.plan.waiting != ""
	if !turnAlreadyCompleted {
		s.activeTurnID = turnID
		if s.turnStartedEmit != turnID {
			s.turnStartedEmit = turnID
			shouldEmit = true
		}
	}
	s.stateMu.Unlock()

	if turnAlreadyCompleted {
		return nil
	}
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

// buildCodexUserInputs converts a prompt and its attachments into app-server
// UserInput items, shared by turn/start and turn/steer.
func buildCodexUserInputs(text string, attachments []TurnAttachment) []map[string]any {
	text, attachments = inlineAnnotations(text, attachments)
	inputs := make([]map[string]any, 0, 1+len(attachments))
	if text != "" || len(attachments) == 0 {
		inputs = append(inputs, map[string]any{
			"type": "text",
			"text": text,
		})
	}
	for _, att := range attachments {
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
	return inputs
}

func (s *codexSession) Steer(ctx context.Context, steerID, text string, attachments []TurnAttachment) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.stateMu.Lock()
	threadID, turnID := s.providerSessionID, s.activeTurnID
	waiting := s.plan.waiting != ""
	s.stateMu.Unlock()
	if waiting || turnID == "" {
		return ErrTurnStopped
	}
	entry := s.ctrl.RecordSteer(steerID, text, attachments)

	params := map[string]any{
		"threadId":       threadID,
		"input":          buildCodexUserInputs(text, entry.Attachments),
		"expectedTurnId": turnID,
	}

	if _, err := s.call(ctx, "turn/steer", params); err != nil {
		// The rejection can arrive on either side of turn/completed.
		// Leave the ledger entry for the orchestrator to queue exactly once.
		if rpc, ok := errors.AsType[*codexRPCError](err); ok {
			s.stateMu.Lock()
			ended := s.plan.waiting != "" || s.activeTurnID != turnID
			s.stateMu.Unlock()
			if ended || strings.Contains(rpc.Message, "no active turn") {
				return ErrTurnStopped
			}
		}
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
	if s.plan.waiting != "" {
		id := s.plan.waiting
		pending := s.serverRequests[id]
		delete(s.serverRequests, id)
		s.plan.waiting = ""
		s.stateMu.Unlock()
		if pending != nil {
			s.emit(canceledRequestEvent(pending.Request))
			s.finishPlan("interrupted", nil)
		}
		return nil
	}
	s.stateMu.Unlock()
	if turnID == "" {
		return nil
	}
	_, err := s.call(ctx, "turn/interrupt", map[string]any{"threadId": threadID, "turnId": turnID})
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
		if reqID == s.plan.waiting {
			input := s.plan.next
			s.stateMu.Unlock()
			return s.answerPlan(ctx, input, pending.Request, resolution)
		}
	}
	s.stateMu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrRequestNotFound, reqID)
	}

	decision := strings.ToLower(strings.TrimSpace(asString(resolution["decision"])))
	var result map[string]any

	switch pending.Method {
	case "item/tool/requestUserInput":
		if isDenyDecision(decision) {
			result = map[string]any{"answers": map[string]any{}}
		} else {
			result = map[string]any{
				"answers": formatCodexUserInputAnswers(pending.Request.Questions, resolution["answers"]),
			}
		}

	case "item/permissions/requestApproval":
		var p struct {
			Permissions map[string]any `json:"permissions"`
		}
		_ = json.Unmarshal(pending.RawParams, &p)
		switch decision {
		case "allow", "accept", "approve":
			perms := p.Permissions
			if perms == nil {
				perms = map[string]any{}
			}
			result = map[string]any{
				"permissions": perms,
				"scope":       "turn",
			}
		case "always", "acceptforsession", "accept_for_session":
			perms := p.Permissions
			if perms == nil {
				perms = map[string]any{}
			}
			result = map[string]any{
				"permissions": perms,
				"scope":       "session",
			}
		default:
			result = map[string]any{
				"permissions": map[string]any{},
				"scope":       "turn",
			}
		}

	case "execCommandApproval", "applyPatchApproval":
		// Legacy Codex v1 ReviewDecision schema.
		switch decision {
		case "allow", "accept", "approve":
			result = map[string]any{"decision": "approved"}
		case "always", "acceptforsession", "accept_for_session":
			result = map[string]any{"decision": "approved_for_session"}
		case "cancel":
			result = map[string]any{"decision": "abort"}
		default:
			msg := strings.TrimSpace(asString(resolution["note"]))
			if msg == "" {
				msg = protocol.DeniedByUser
			}
			result = map[string]any{
				"decision": map[string]any{
					"denied": map[string]any{"rejection": msg},
				},
			}
		}

	case "mcpServer/elicitation/request":
		switch decision {
		case "cancel":
			result = map[string]any{"action": "cancel"}
		case "deny", "decline", "reject", "later", "dismiss":
			result = map[string]any{"action": "decline"}
		default:
			content := map[string]any{}
			if rawAnswers, exists := resolution["answers"]; exists {
				byQID := normalizeAnswerMap(rawAnswers)
				for _, q := range pending.Request.Questions {
					vals := resolveOptionLabels(q.Options, byQID[q.ID])
					if q.MultiSelect {
						content[q.ID] = vals
					} else if len(vals) > 0 {
						content[q.ID] = vals[0]
					}
				}
			}
			result = map[string]any{
				"action":  "accept",
				"content": content,
			}
		}

	default:
		// Codex v2 CommandExecutionRequestApprovalResponse / FileChangeRequestApprovalResponse.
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
	}

	if result["scope"] == "session" || result["decision"] == "acceptForSession" || result["decision"] == "approved_for_session" {
		s.stateMu.Lock()
		s.granted = true
		s.stateMu.Unlock()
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

// formatCodexUserInputAnswers encodes Nova's questionID -> []optionIDOrText map
// into Codex's ToolRequestUserInputResponse schema: { "<id>": { "answers": [...] } }.
func formatCodexUserInputAnswers(questions []protocol.ClarifyQuestion, rawAnswers any) map[string]any {
	byQID := normalizeAnswerMap(rawAnswers)
	out := make(map[string]any, max(len(questions), len(byQID)))
	if len(questions) == 0 {
		for k, vals := range byQID {
			if vals == nil {
				vals = []string{}
			}
			out[k] = map[string]any{"answers": vals}
		}
		return out
	}
	for _, q := range questions {
		vals := resolveOptionLabels(q.Options, byQID[q.ID])
		if vals == nil {
			vals = []string{}
		}
		out[q.ID] = map[string]any{"answers": vals}
	}
	return out
}

func (s *codexSession) Close() error {
	return s.closeInternal(true)
}

func (s *codexSession) closeInput() {
	s.stateMu.Lock()
	alreadyClosed := s.closed
	s.closed = true
	sampleCancel := s.sampleCancel
	s.sampleCancel = nil
	s.stateMu.Unlock()

	if sampleCancel != nil {
		sampleCancel()
	}

	s.ctrl.limitRoom()
	if !alreadyClosed {
		_ = s.stdin.Close() // Without writeMu: it ends a write to an agent that reads no more.
	}
}

func (s *codexSession) closeInternal(killGroup bool) error {
	s.closeInput()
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
		waitErr := reap(s.cmd, s.ctrl, stderrDone)
		s.ctrl.MarkProcessExited()
		if s.adapter != nil {
			s.adapter.rateLimits.removeSession(s)
		}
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

func codexRequestID(raw json.RawMessage) string {
	return "codex_req_" + strings.Trim(string(bytes.TrimSpace(raw)), `"`)
}

func (s *codexSession) handleServerRequest(rawID json.RawMessage, method string, params json.RawMessage, rawLine []byte) {
	reqID := codexRequestID(rawID)
	var p struct {
		ItemID      string   `json:"itemId"`
		CallID      string   `json:"callId"`
		TurnID      string   `json:"turnId"`
		Command     any      `json:"command"`
		Cwd         string   `json:"cwd"`
		Reason      string   `json:"reason"`
		Description string   `json:"description"`
		Message     string   `json:"message"`
		ServerName  string   `json:"serverName"`
		Mode        string   `json:"mode"`
		URL         string   `json:"url"`
		FilePath    string   `json:"filePath"`
		GrantRoot   string   `json:"grantRoot"`
		Paths       []string `json:"paths"`
		Changes     []struct {
			Path string `json:"path"`
		} `json:"changes"`
		FileChanges map[string]any `json:"fileChanges"`
		Permissions struct {
			Network *struct {
				Enabled *bool `json:"enabled"`
			} `json:"network"`
			FileSystem *struct {
				Read    []string `json:"read"`
				Write   []string `json:"write"`
				Entries []struct {
					Access string `json:"access"`
					Path   struct {
						Path    string `json:"path"`
						Pattern string `json:"pattern"`
					} `json:"path"`
				} `json:"entries"`
			} `json:"fileSystem"`
		} `json:"permissions"`
		RequestedSchema struct {
			Properties map[string]struct {
				Title       string   `json:"title"`
				Description string   `json:"description"`
				Type        string   `json:"type"`
				Enum        []string `json:"enum"`
			} `json:"properties"`
		} `json:"requestedSchema"`
		Questions []json.RawMessage `json:"questions"`
	}
	_ = json.Unmarshal(params, &p)

	kind := protocol.RequestKindPermission
	toolName := "commandExecution"
	title := "Approval required"
	desc := strings.TrimSpace(p.Reason)
	if desc == "" {
		desc = strings.TrimSpace(p.Description)
	}
	var questions []protocol.ClarifyQuestion

	switch method {
	case "item/commandExecution/requestApproval", "execCommandApproval":
		toolName = "commandExecution"
		title = "Allow command execution"

	case "item/fileChange/requestApproval", "applyPatchApproval":
		toolName = "fileChange"
		title = "Allow file changes"

	case "item/permissions/requestApproval":
		toolName = "permissions"
		title = "Allow additional permissions"
		var asks []string
		if p.Permissions.Network != nil && p.Permissions.Network.Enabled != nil && *p.Permissions.Network.Enabled {
			asks = append(asks, "network access")
		}
		if fs := p.Permissions.FileSystem; fs != nil {
			if len(fs.Write) > 0 {
				asks = append(asks, "write access to "+strings.Join(fs.Write, ", "))
			}
			if len(fs.Read) > 0 {
				asks = append(asks, "read access to "+strings.Join(fs.Read, ", "))
			}
			for _, ent := range fs.Entries {
				if ent.Access == "" || ent.Access == "deny" {
					continue
				}
				target := ent.Path.Path
				if target == "" {
					target = ent.Path.Pattern
				}
				if target != "" {
					asks = append(asks, fmt.Sprintf("%s access to %s", ent.Access, target))
				}
			}
		}
		if len(asks) > 0 {
			summary := "Requested: " + strings.Join(asks, "; ")
			if desc != "" {
				desc = summary + " — " + desc
			} else {
				desc = summary
			}
		}

	case "item/tool/requestUserInput":
		kind = protocol.RequestKindClarify
		toolName = "requestUserInput"
		title = "Input requested"
		questions = parseClarifyQuestions(p.Questions)

	case "mcpServer/elicitation/request":
		toolName = "mcpElicitation"
		if strings.TrimSpace(p.ServerName) != "" {
			toolName = "mcp:" + strings.TrimSpace(p.ServerName)
		}
		title = "MCP server input requested"
		if strings.TrimSpace(p.ServerName) != "" {
			title = fmt.Sprintf("%s requests input", strings.TrimSpace(p.ServerName))
		}
		if desc == "" {
			desc = strings.TrimSpace(p.Message)
		}
		if p.URL != "" {
			if desc != "" {
				desc += "\n" + p.URL
			} else {
				desc = p.URL
			}
		}
		if len(p.RequestedSchema.Properties) > 0 {
			kind = protocol.RequestKindClarify
			keys := make([]string, 0, len(p.RequestedSchema.Properties))
			for k := range p.RequestedSchema.Properties {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				prop := p.RequestedSchema.Properties[k]
				prompt := strings.TrimSpace(prop.Title)
				if prompt == "" {
					prompt = k
				}
				if strings.TrimSpace(prop.Description) != "" {
					prompt += " — " + strings.TrimSpace(prop.Description)
				}
				cq := protocol.ClarifyQuestion{
					ID:         k,
					Prompt:     prompt,
					AllowOther: len(prop.Enum) == 0,
				}
				for idx, ev := range prop.Enum {
					cq.Options = append(cq.Options, protocol.ClarifyOption{
						ID:    fmt.Sprintf("opt_%d", idx+1),
						Label: ev,
					})
				}
				questions = append(questions, cq)
			}
		}

	default:
		// Reply with JSON-RPC method-not-found so app-server never stalls on unknown methods.
		_ = s.writeFrame(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   *codexRPCError  `json:"error"`
		}{
			JSONRPC: "2.0",
			ID:      append(json.RawMessage(nil), rawID...),
			Error:   &codexRPCError{Code: -32601, Message: "unsupported method: " + method},
		})
		return
	}

	cmdStr := formatCodexCommand(p.Command)
	targetPath := p.FilePath
	if targetPath == "" && p.GrantRoot != "" {
		targetPath = p.GrantRoot
	}
	if targetPath == "" && len(p.Paths) > 0 {
		targetPath = p.Paths[0]
	}
	if targetPath == "" && len(p.Changes) > 0 {
		paths := make([]string, 0, len(p.Changes))
		for _, ch := range p.Changes {
			if ch.Path != "" {
				paths = append(paths, ch.Path)
			}
		}
		targetPath = strings.Join(paths, ", ")
	}
	if targetPath == "" && len(p.FileChanges) > 0 {
		paths := make([]string, 0, len(p.FileChanges))
		for fp := range p.FileChanges {
			paths = append(paths, fp)
		}
		slices.Sort(paths)
		targetPath = strings.Join(paths, ", ")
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
		Questions:   questions,
		CreatedAt:   time.Now().UTC(),
	}

	edits := codexPatchEdits(p.FileChanges)
	s.stateMu.Lock()
	if item := s.openItems[toolCallID]; item != nil && toolName == "fileChange" && len(edits) == 0 {
		edits = item.Edits
		if rtReq.TargetPath == "" {
			rtReq.TargetPath = strings.Join(item.TouchedPaths, ", ")
		}
	}
	s.serverRequests[reqID] = &codexPendingRequest{
		ReqID:     reqID,
		RawID:     append(json.RawMessage(nil), rawID...),
		Method:    method,
		RawParams: append(json.RawMessage(nil), params...),
		Request:   rtReq,
	}
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind:           EventRuntimeRequest,
		Raw:            append(json.RawMessage(nil), rawLine...),
		RuntimeRequest: &RuntimeRequestEvent{Request: rtReq, Edits: edits},
	})
}

// changesSides reports whether Codex refused to resume the conversation sid because it
// began outside the account pool and goes on in it, or the other way round. Codex ties
// a conversation to its model provider; only a copy can have another.
func (s *codexSession) changesSides(ctx context.Context, sid string, refusal error) bool {
	if _, refused := errors.AsType[*codexRPCError](refusal); !refused || SaysSessionGone(refusal.Error()) {
		return false
	}
	res, err := s.call(ctx, "thread/read", map[string]any{"threadId": sid, "includeTurns": false})
	if err != nil {
		return false
	}
	var read struct {
		Thread struct {
			ModelProvider string `json:"modelProvider"`
		} `json:"thread"`
	}
	_ = json.Unmarshal(res, &read)
	of := read.Thread.ModelProvider
	return of != "" && (of == accountpool.CodexPoolProviderID) != s.pooled()
}

// openThread starts, resumes or copies the conversation with hub, the user's settings
// there, and with Codex's plan tool, which newer versions leave out unless told.
// The keys go here and not on the command line, where Codex exits on a key that it
// doesn't know. A version that refuses them gets the call with one of the two, and
// then without any.
func (s *codexSession) openThread(ctx context.Context, method string, params, hub map[string]any) (json.RawMessage, error) {
	plan := map[string]any{"tools.update_plan.enabled": true}
	configs := []map[string]any{plan, nil}
	if len(hub) > 0 {
		both := maps.Clone(hub)
		maps.Copy(both, plan)
		configs = []map[string]any{both, plan, hub, nil}
	}
	if s.req.OneQuestion {
		configs = []map[string]any{hub} // Not without: it is what keeps tools away.
	}
	var res json.RawMessage
	var err error
	for _, config := range configs {
		if params["config"] = config; config == nil {
			delete(params, "config")
		}
		res, err = s.call(ctx, method, params)
		if _, refused := errors.AsType[*codexRPCError](err); !refused {
			break
		}
	}
	return res, err
}

func (s *codexSession) handleNotification(method string, params json.RawMessage, rawLine []byte) {
	// Codex runs its subagents as further threads over the same connection.
	// What they say and the end of their turns isn't this thread's.
	var about struct {
		ThreadID  string          `json:"threadId"`
		RequestID json.RawMessage `json:"requestId"`
	}
	_ = json.Unmarshal(params, &about)
	s.stateMu.Lock()
	own := s.providerSessionID
	s.stateMu.Unlock()
	if about.ThreadID != "" && own != "" && about.ThreadID != own && method != "serverRequest/resolved" {
		return
	}
	switch method {
	case "serverRequest/resolved":
		// Answered, or taken back: then nobody has answered it here.
		reqID := codexRequestID(about.RequestID)
		s.stateMu.Lock()
		pending, ok := s.serverRequests[reqID]
		delete(s.serverRequests, reqID)
		s.stateMu.Unlock()
		if ok {
			s.emit(canceledRequestEvent(pending.Request))
		}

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
		s.openText.Store(false) // An interrupted message never completes.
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
		s.openText.Store(p.ItemID != "")
		s.stateMu.Unlock()
		s.emit(AgentEvent{
			Kind: EventTextDelta,
			Raw:  append(json.RawMessage(nil), rawLine...),
			TextDelta: &TextDeltaEvent{
				MessageID: msgID,
				BlockID:   p.ItemID,
				Delta:     p.Delta,
			},
		})

	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		var p struct {
			ItemID       string `json:"itemId"`
			SummaryIndex int    `json:"summaryIndex"`
			ContentIndex int    `json:"contentIndex"`
			Delta        string `json:"delta"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Delta == "" {
			return
		}
		// One reasoning item has several parts, each a text of its own.
		var blockID string
		if p.ItemID != "" {
			blockID = fmt.Sprintf("%s/%s/%d/%d", p.ItemID, method, p.SummaryIndex, p.ContentIndex)
		}
		s.stateMu.Lock()
		msgID := s.activeMessageID
		s.stateMu.Unlock()
		s.emit(AgentEvent{
			Kind: EventReasoningDelta,
			Raw:  append(json.RawMessage(nil), rawLine...),
			ReasoningDelta: &ReasoningDeltaEvent{
				MessageID: msgID,
				BlockID:   blockID,
				Delta:     p.Delta,
			},
		})

	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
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

	case "thread/compacted": // What older versions send.
		s.stateMu.Lock()
		told, before := s.compactItems, s.contextTokens
		s.stateMu.Unlock()
		if !told {
			s.emit(AgentEvent{Kind: EventCompacted, Compacted: &CompactedEvent{Before: before}})
		}

	case "item/completed":
		var p struct {
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &p) == nil && p.Item.Type == "contextCompaction" {
			s.stateMu.Lock()
			s.compactItems = true
			how := CompactedEvent{Before: s.compactingFrom}
			if s.compactedTo < how.Before {
				how.After = s.compactedTo
			}
			s.compacting, s.compactingFrom, s.compactedTo = false, 0, 0
			s.stateMu.Unlock()
			s.emit(AgentEvent{Kind: EventCompacted, Compacted: &how})
			return
		}
		s.handleItemCompleted(params, rawLine)

	case "thread/tokenUsage/updated", "turn/usage":
		s.handleUsageNotification(params, rawLine)

	case "account/rateLimits/updated":
		if u, ok := parseCodexRateLimitsUpdated(params); ok && s.adapter != nil {
			u.AccountKey, u.Pooled = s.accountKey(), s.pooled()
			s.adapter.rateLimits.apply(u)
			s.emit(AgentEvent{Kind: EventUsageLimits, UsageLimits: &u})
		}

	case "turn/plan/updated":
		var p struct {
			Plan json.RawMessage `json:"plan"`
		}
		if json.Unmarshal(params, &p) == nil {
			if ev, ok := planEvent(p.Plan, rawLine); ok {
				s.emit(ev)
			}
		}

	case "turn/completed":
		s.handleTurnCompleted(params, rawLine)

	case "error":
		var p struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
			WillRetry bool   `json:"willRetry"`
			Error     struct {
				Message string          `json:"message"`
				Info    json.RawMessage `json:"codexErrorInfo"`
			} `json:"error"`
		}
		_ = json.Unmarshal(params, &p)
		if p.WillRetry {
			s.emit(AgentEvent{Kind: EventProviderRetry, ProviderRetry: codexRetry(p.Error.Message, p.Error.Info)})
			return
		}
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

// codexRetry reads which attempt comes next out of "Reconnecting... 2/5", and what
// the server answered out of {"responseStreamDisconnected":{"httpStatusCode":503}}.
func codexRetry(message string, info json.RawMessage) *protocol.ProviderRetry {
	r := new(protocol.ProviderRetry)
	if i := strings.LastIndexByte(message, ' '); i >= 0 {
		if n, _ := fmt.Sscanf(message[i+1:], "%d/%d", &r.Attempt, &r.Of); n != 2 {
			r.Attempt, r.Of = 0, 0
		}
	}
	var kinds map[string]struct {
		Status int `json:"httpStatusCode"`
	}
	if json.Unmarshal(info, &kinds) == nil {
		for _, k := range kinds {
			r.Status = k.Status
		}
	}
	return r
}

// codexWord is a word that Codex sends as a text or, in newer versions, within
// an object: {"type":"update"}, {"message":"…"}.
type codexWord string

func (w *codexWord) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		*w = codexWord(text)
		return nil
	}
	var obj struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	// Anything else must not cost the whole item.
	_ = json.Unmarshal(raw, &obj)
	*w = codexWord(cmp.Or(obj.Message, obj.Type))
	return nil
}

type codexItemPayload struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	Status           string          `json:"status"`
	Text             string          `json:"text"`
	Command          any             `json:"command"`
	AggregatedOutput string          `json:"aggregatedOutput"`
	ExitCode         *int            `json:"exitCode"`
	DurationMs       int64           `json:"durationMs"`
	Server           string          `json:"server"`
	Tool             string          `json:"tool"`
	Query            string          `json:"query"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Error            codexWord       `json:"error"`
	Changes          []codexChange   `json:"changes"`
}

type codexChange struct {
	Path string          `json:"path"`
	Kind codexChangeKind `json:"kind"`
	Diff string          `json:"diff"`
}

// codexChangeKind is "add", "delete" or "update", as a text or as an object.
type codexChangeKind struct {
	Type     codexWord
	MovePath string
}

func (k *codexChangeKind) UnmarshalJSON(raw []byte) error {
	var obj struct {
		MovePath string `json:"move_path"`
	}
	_ = json.Unmarshal(raw, &obj)
	k.MovePath = obj.MovePath
	return k.Type.UnmarshalJSON(raw)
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
	if it.Type == "contextCompaction" {
		s.stateMu.Lock()
		s.compactItems, s.compacting, s.compactingFrom, s.compactedTo = true, true, s.contextTokens, 0
		s.stateMu.Unlock()
		s.emit(AgentEvent{Kind: EventCompacting})
		return
	}
	if it.Type == "agentMessage" || it.Type == "userMessage" || it.Type == "reasoning" || it.Type == "plan" {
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
		Edits:        codexItemEdits(it.Changes),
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
			InputJSON:    it.input(),
			TouchedPaths: paths,
		},
	})
}

func (s *codexSession) handleItemCompleted(params json.RawMessage, rawLine []byte) {
	var wrapper struct {
		TurnID string           `json:"turnId"`
		Item   codexItemPayload `json:"item"`
	}
	if err := json.Unmarshal(params, &wrapper); err != nil {
		return
	}
	it := wrapper.Item
	if it.ID == "" {
		return
	}

	if it.Type == "plan" {
		// Keep the last finished proposal of each turn. Items can arrive
		// before the turn/start reply or late from an earlier turn.
		text := strings.TrimSpace(it.Text)
		if wrapper.TurnID == "" || text == "" {
			return
		}
		s.stateMu.Lock()
		if p := &s.plan; p.model != "" && p.waiting == "" && s.activeTurnID != "" {
			if p.proposals == nil {
				p.proposals = make(map[string]codexProposal)
			}
			p.proposals[wrapper.TurnID] = codexProposal{itemID: it.ID, text: text}
		}
		s.stateMu.Unlock()
		return
	}

	if it.Type == "agentMessage" {
		s.openText.Store(false)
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
					BlockID:   it.ID,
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
	errText := string(it.Error)
	if errText != "" || strings.EqualFold(it.Status, "failed") || strings.EqualFold(it.Status, "declined") || (it.ExitCode != nil && *it.ExitCode != 0) {
		phase = protocol.TurnPhaseFailed
		if errText == "" && it.ExitCode != nil {
			errText = fmt.Sprintf("exit code %d", *it.ExitCode)
		}
		if errText == "" && strings.EqualFold(it.Status, "declined") {
			errText = protocol.DeniedByUser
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
			InputJSON:     it.input(),
			OutputPreview: strings.TrimSpace(it.output()),
			TouchedPaths:  paths,
			ExitCode:      it.ExitCode,
			DurationMs:    dur,
			Error:         errText,
		},
	})
}

type codexTokenUsageBreakdown struct {
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
	TotalTokens           int64 `json:"totalTokens"`
}

func (b codexTokenUsageBreakdown) usage() protocol.TokenUsage {
	u := protocol.TokenUsage{
		InputTokens:      b.InputTokens,
		OutputTokens:     b.OutputTokens,
		CacheReadTokens:  b.CachedInputTokens,
		CacheWriteTokens: b.CacheWriteInputTokens,
		ReasoningTokens:  b.ReasoningOutputTokens,
		TotalTokens:      b.TotalTokens,
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	return u
}

func addTokenUsage(a, b protocol.TokenUsage) protocol.TokenUsage {
	return protocol.TokenUsage{
		InputTokens:      a.InputTokens + b.InputTokens,
		OutputTokens:     a.OutputTokens + b.OutputTokens,
		CacheReadTokens:  a.CacheReadTokens + b.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens + b.CacheWriteTokens,
		ReasoningTokens:  a.ReasoningTokens + b.ReasoningTokens,
		TotalTokens:      a.TotalTokens + b.TotalTokens,
	}
}

// codexUsageDelta returns what one tokenUsage notification adds. total is
// thread-cumulative, so the delta against the previous total is exact; with
// no usable previous total (first update after a resume, or a reset) fall back
// to last, which covers only the newest model response.
func codexUsageDelta(prev *protocol.TokenUsage, total, last protocol.TokenUsage) protocol.TokenUsage {
	if prev == nil ||
		total.InputTokens < prev.InputTokens ||
		total.OutputTokens < prev.OutputTokens ||
		total.CacheReadTokens < prev.CacheReadTokens ||
		total.CacheWriteTokens < prev.CacheWriteTokens ||
		total.ReasoningTokens < prev.ReasoningTokens ||
		total.TotalTokens < prev.TotalTokens {
		if last.TotalTokens == 0 && total.TotalTokens > 0 && prev == nil {
			return total
		}
		return last
	}
	return protocol.TokenUsage{
		InputTokens:      total.InputTokens - prev.InputTokens,
		OutputTokens:     total.OutputTokens - prev.OutputTokens,
		CacheReadTokens:  total.CacheReadTokens - prev.CacheReadTokens,
		CacheWriteTokens: total.CacheWriteTokens - prev.CacheWriteTokens,
		ReasoningTokens:  total.ReasoningTokens - prev.ReasoningTokens,
		TotalTokens:      total.TotalTokens - prev.TotalTokens,
	}
}

// handleUsageNotification turns thread/tokenUsage/updated into turn-scoped
// usage. Codex sends tokenUsage.total (thread-cumulative) and tokenUsage.last
// (newest model response); the engine stores the latest UsageUpdate as the
// run's usage, so we emit the sum of deltas since the Codex turn started.
// Context use is last.totalTokens: what the newest request put in the window.
// An update outside the turn in progress only moves the baseline: emitting it
// would hand the engine the previous turn's usage again.
func (s *codexSession) handleUsageNotification(params json.RawMessage, rawLine []byte) {
	var p struct {
		TurnID     string `json:"turnId"`
		TokenUsage struct {
			Total              *codexTokenUsageBreakdown `json:"total"`
			Last               *codexTokenUsageBreakdown `json:"last"`
			ModelContextWindow int64                     `json:"modelContextWindow"`
		} `json:"tokenUsage"`
		codexTokenUsageBreakdown
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}

	var runUsage, ctxTokens protocol.TokenUsage
	if p.TokenUsage.Total == nil && p.TokenUsage.Last == nil {
		// Legacy flat turn/usage payload: already scoped to one turn.
		s.stateMu.Lock()
		active := s.activeTurnID != ""
		s.stateMu.Unlock()
		if !active {
			return
		}
		runUsage = p.codexTokenUsageBreakdown.usage()
		ctxTokens = runUsage
	} else {
		var last protocol.TokenUsage
		if p.TokenUsage.Last != nil {
			last = p.TokenUsage.Last.usage()
		}
		s.stateMu.Lock()
		hadBaseline := s.usageTotal != nil
		delta := last
		if p.TokenUsage.Total != nil {
			total := p.TokenUsage.Total.usage()
			delta = codexUsageDelta(s.usageTotal, total, last)
			if s.usageTotal != nil && s.usageTotal.TotalTokens == total.TotalTokens {
				// No response used tokens: Codex has counted the context anew, as
				// it does before it says that a compaction is over.
				s.compactedTo = last.TotalTokens
			}
			s.usageTotal = &total
		}
		// Count only the turn in progress; a late update for a finished
		// turn names that turn's id.
		turnID := s.activeTurnID
		if p.TurnID != "" && p.TurnID != turnID {
			turnID = ""
		}
		if turnID != "" {
			s.runUsage = addTokenUsage(s.runUsage, delta)
		}
		runUsage = s.runUsage
		s.stateMu.Unlock()
		if turnID == "" {
			return
		}
		switch {
		case p.TokenUsage.Last != nil:
			ctxTokens = last
		case hadBaseline:
			// No last: one response's delta is the best stand-in; the
			// total would be the whole thread.
			ctxTokens = delta
		}
	}

	if ctxTokens.TotalTokens > 0 {
		s.stateMu.Lock()
		s.contextTokens = ctxTokens.TotalTokens
		if s.compacting && s.compactingFrom == 0 {
			// A session that was just resumed tells the size only now, first the old one.
			s.compactingFrom = s.contextTokens
		}
		s.stateMu.Unlock()
	}
	var ctxUsage *protocol.ContextUsage
	if p.TokenUsage.ModelContextWindow > 0 && ctxTokens.TotalTokens > 0 {
		ctxUsage = &protocol.ContextUsage{
			UsedTokens:  ctxTokens.TotalTokens,
			LimitTokens: p.TokenUsage.ModelContextWindow,
			PercentUsed: float64(ctxTokens.TotalTokens) / float64(p.TokenUsage.ModelContextWindow) * 100,
		}
	}

	s.emit(AgentEvent{
		Kind: EventUsageUpdate,
		Raw:  append(json.RawMessage(nil), rawLine...),
		UsageUpdate: &UsageUpdateEvent{
			Usage:        runUsage,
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
	nativeThreadID := s.providerSessionID
	runID := s.activeRunID
	turnSeq := s.turnSeq
	if s.plan.waiting != "" || (s.plan.model != "" && s.turnStartedEmit != "" && turnID != s.turnStartedEmit) {
		s.stateMu.Unlock()
		return
	}
	status := cmp.Or(p.Turn.Status, p.Status)
	proposal := s.askPlanLocked(turnID, status)
	if proposal == nil {
		s.activeRunID = ""
		s.activeTurnID = ""
	}
	openItems := s.openItems
	s.openItems = make(map[string]*codexOpenItem)
	s.stateMu.Unlock()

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

	if proposal != nil {
		s.emit(AgentEvent{Kind: EventRuntimeRequest, RunID: runID, RuntimeRequest: &RuntimeRequestEvent{Request: *proposal}})
		return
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
	if s.adapter != nil {
		s.adapter.rateLimits.probeAfterTurn(s)
		s.refreshTerminals()
	}

	if outcome == "settled" && s.promptSuggestionsEnabled.Load() && nativeThreadID != "" && turnID != "" {
		s.launchPromptSuggestionSample(nativeThreadID, turnID, runID, turnSeq)
	}
}

func (s *codexSession) launchPromptSuggestionSample(nativeThreadID, turnID, runID string, expectedSeq uint64) {
	sampleCtx, cancel := context.WithTimeout(s.ctrl.Context(), 8*time.Second)

	s.stateMu.Lock()
	if s.closed || s.activeTurnID != "" || s.turnSeq != expectedSeq {
		s.stateMu.Unlock()
		cancel()
		return
	}
	prevCancel := s.sampleCancel
	s.sampleCancel = cancel
	s.stateMu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}

	prompt := PromptSuggestionUserPrompt
	if s.req.IsCaptain {
		prompt = PromptSuggestionCaptainPrompt
	}

	go func() {
		defer cancel()
		defer func() {
			s.stateMu.Lock()
			if s.turnSeq == expectedSeq {
				s.sampleCancel = nil
			}
			s.stateMu.Unlock()
		}()

		res, err := s.call(sampleCtx, "thread/sample", map[string]any{
			"threadId":       nativeThreadID,
			"expectedTurnId": turnID,
			"prompt":         prompt,
			"effort":         "low",
		})
		if err != nil {
			return
		}
		var out struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(res, &out); err != nil {
			return
		}
		cleaned := SanitizePromptSuggestion(out.Text)
		if cleaned == "" {
			return
		}
		if !s.promptSuggestionsEnabled.Load() || sampleCtx.Err() != nil {
			return
		}
		s.stateMu.Lock()
		stale := s.closed || s.activeTurnID != "" || s.turnSeq != expectedSeq
		s.stateMu.Unlock()
		if stale {
			return
		}
		s.emit(AgentEvent{
			Kind:  EventPromptSuggestion,
			RunID: runID,
			PromptSuggestion: &PromptSuggestionEvent{
				RunID: runID,
				Text:  cleaned,
			},
		})
	}()
}

// output returns what the call printed, or what an MCP tool answered.
func (it codexItemPayload) output() string {
	if it.Type != "mcpToolCall" || it.AggregatedOutput != "" {
		return it.AggregatedOutput
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
	}
	_ = json.Unmarshal(it.Result, &result)
	var texts []string
	for _, c := range result.Content {
		if c.Text != "" {
			texts = append(texts, c.Text)
		}
	}
	text := strings.Join(texts, "\n")
	var structured, same any
	if json.Unmarshal(result.Structured, &structured) != nil || structured == nil {
		return text
	}
	if json.Unmarshal([]byte(text), &same) == nil && reflect.DeepEqual(same, structured) {
		return text // Many tools give their answer in both forms.
	}
	// The data comes first: long texts lose their end.
	return strings.TrimSpace(string(result.Structured) + "\n" + text)
}

// input returns the arguments of the call as a JSON object, or "".
func (it codexItemPayload) input() string {
	switch it.Type {
	case "mcpToolCall":
		if args := bytes.TrimSpace(it.Arguments); bytes.HasPrefix(args, []byte("{")) {
			return string(args)
		}
	case "commandExecution":
		if cmd := formatCodexCommand(it.Command); cmd != "" {
			raw, _ := json.Marshal(map[string]string{"command": cmd})
			return string(raw)
		}
	}
	return ""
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

// SetRateLimitStore implements RateLimitReporter.
func (a *CodexAdapter) SetRateLimitStore(store *RateLimitStore) {
	a.rateLimits.setStore(store)
}

// ProbeRateLimits implements RateLimitProber. It calls
// `account/rateLimits/read` on a live app-server session; with none open and
// spawn set, it runs the short-lived discovery app-server, which reads usage
// after model/list.
func (a *CodexAdapter) ProbeRateLimits(ctx context.Context, spawn bool) error {
	if ok, err := a.rateLimits.probeLive(ctx); ok {
		return err
	}
	if !spawn || a.rateLimits.store() == nil {
		return nil
	}
	bin, err := resolveBinary(a.cfg.BinaryPath, "codex")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, a.discoveryTimeout())
	defer cancel()
	_, _, err = a.discoverModelsLive(ctx, bin, true)
	return err
}

func codexUsageFailed() RateLimitUpdate {
	return RateLimitUpdate{ProviderID: CodexDriverID, Probe: true, Unavailable: "Codex did not report usage."}
}

func (s *codexSession) idleForProbe() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.activeTurnID == ""
}

func (s *codexSession) pooled() bool { return s.req.Env[accountpool.ParentURLEnv] != "" }

func (s *codexSession) answersUsage() bool { return true }

func (s *codexSession) probeRateLimits(ctx context.Context) (RateLimitUpdate, error) {
	raw, err := s.call(ctx, "account/rateLimits/read", nil)
	u := codexUsageFailed()
	var rpcErr *codexRPCError
	if err == nil {
		u = parseCodexRateLimitsRead(raw)
	} else if !errors.As(err, &rpcErr) {
		return RateLimitUpdate{}, err
	}
	// Codex reads usage with its own login, even in a pooled session.
	u.AccountKey = s.adapter.loginAccountKey(s.req.Env)
	return u, nil
}

// loginAccountKey identifies the account the CLI is signed in to.
func (a *CodexAdapter) loginAccountKey(sessionEnv ...map[string]string) string {
	raw, err := os.ReadFile(filepath.Join(a.codexHomeDir(sessionEnv...), "auth.json"))
	if err != nil {
		return ""
	}
	return accountpool.CodexLoginKey(raw)
}

// LoginID implements LoginTeller. An API key names no account, so its file tells it
// from others. That also holds for a login that Codex renews, which is another then.
func (a *CodexAdapter) LoginID(env map[string]string) string {
	if key := a.loginAccountKey(env); key != "" {
		return key
	}
	raw, err := os.ReadFile(filepath.Join(a.codexHomeDir(env), "auth.json"))
	if err != nil || len(raw) == 0 {
		return ""
	}
	return loginHash(string(raw))
}

func (a *CodexAdapter) loginKey() string { return a.loginAccountKey() }

// accountKey identifies the account that answers this session's turns.
func (s *codexSession) accountKey() string {
	if !s.pooled() {
		return s.adapter.loginAccountKey(s.req.Env)
	}
	s.stateMu.Lock()
	id := s.providerSessionID
	s.stateMu.Unlock()
	return s.adapter.rateLimits.store().pooledAccount(CodexDriverID, id)
}

// codexSkillArgs has Codex leave skills out that it finds by itself.
func codexSkillArgs(off []SkillOff) []string {
	if len(off) == 0 {
		return nil
	}
	entries := make([]string, 0, len(off))
	for _, sk := range off {
		path, _ := json.Marshal(sk.Path) // A JSON string is one of TOML too.
		entries = append(entries, "{path="+string(path)+",enabled=false}")
	}
	return []string{"-c", "skills.config=[" + strings.Join(entries, ",") + "]"}
}

// CompactSupport: Codex compacts a thread, and takes no instructions for it.
func (a *CodexAdapter) CompactSupport() CompactSupport { return CompactSupport{} }
