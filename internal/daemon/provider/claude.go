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
	"maps"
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

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/cliupdate"
	"glitched-nova/internal/protocol"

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
	Now               func() time.Time
}

// ClaudeAdapter drives the local `claude` CLI over `--input-format stream-json`
// and `--output-format stream-json --verbose`.
type ClaudeAdapter struct {
	cfg ClaudeConfig

	rateLimited atomic.Bool

	rateLimits rateLimitTracker[*claudeSession]

	mu           sync.RWMutex
	cachedModels []protocol.ModelInfo
	defaultModel string
	cachedLoaded bool
	// contextWindows holds each model's window, keyed by claudeWindowKey, as
	// last reported by a result's modelUsage. CachedModels publishes them as
	// ModelInfo.ContextWindow so the registry's provider cache persists them
	// across restarts; SeedContextWindows reads them back.
	contextWindows map[string]int64
	// onContextWindow is called when a newly learned window changes
	// contextWindows, so the registry can rewrite its cache.
	onContextWindow func()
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
		DenyReason:      true,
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
			string(protocol.EffortXHigh),
			string(protocol.EffortMax),
		},
		NativePlanMode:    true,
		PromptSuggestions: true,
		SteerAttachments:  true,
	}
}

// CachedModels returns the most recently discovered live Claude models and default model.
func (a *ClaudeAdapter) CachedModels() ([]protocol.ModelInfo, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.cachedModels) == 0 {
		return nil, a.defaultModel
	}
	return a.modelsWithWindowsLocked(), a.defaultModel
}

// modelsWithWindowsLocked copies cachedModels with each learned context
// window filled in. Callers hold a.mu.
func (a *ClaudeAdapter) modelsWithWindowsLocked() []protocol.ModelInfo {
	return a.applyContextWindowsLocked(a.cachedModels)
}

func (a *ClaudeAdapter) applyContextWindowsLocked(models []protocol.ModelInfo) []protocol.ModelInfo {
	out := make([]protocol.ModelInfo, len(models))
	copy(out, models)
	for i := range out {
		if w := a.contextWindows[claudeWindowKey(out[i].ID)]; w > 0 {
			out[i].ContextWindow = w
		}
	}
	return out
}

// ApplyContextWindows returns a copy of models with learned windows set.
func (a *ClaudeAdapter) ApplyContextWindows(models []protocol.ModelInfo) []protocol.ModelInfo {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.applyContextWindowsLocked(models)
}

func (a *ClaudeAdapter) setCachedModels(models []protocol.ModelInfo, defaultModel string) {
	cloned := make([]protocol.ModelInfo, len(models))
	copy(cloned, models)
	a.mu.Lock()
	a.cachedModels = cloned
	a.defaultModel = strings.TrimSpace(defaultModel)
	a.cachedLoaded = true
	a.mu.Unlock()
}

func (a *ClaudeAdapter) mergeDiscoveredModels(models []protocol.ModelInfo, defaultModel string) {
	if len(models) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	byID := make(map[string]int, len(a.cachedModels))
	for i, m := range a.cachedModels {
		byID[m.ID] = i
	}
	for _, m := range models {
		if idx, ok := byID[m.ID]; ok {
			a.cachedModels[idx] = m
		} else {
			byID[m.ID] = len(a.cachedModels)
			a.cachedModels = append(a.cachedModels, m)
		}
	}
	if strings.TrimSpace(defaultModel) != "" {
		a.defaultModel = strings.TrimSpace(defaultModel)
		a.cachedModels = markClaudeDefaultModel(a.cachedModels, a.defaultModel)
	}
	a.cachedLoaded = true
}

func (a *ClaudeAdapter) observeSessionModel(modelID string) {
	modelID = normalizeWireModel(modelID)
	if modelID == "" || isClaudeAlias(modelID) {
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
		ProviderID:     ClaudeDriverID,
		Name:           modelID,
		Family:         claudeModelFamily(modelID),
		SupportsImages: true,
		SupportsEffort: true,
		Speeds:         []protocol.ModelSpeed{protocol.ModelSpeedFast},
		Enabled:        true,
	})
	if a.defaultModel == "" {
		a.defaultModel = modelID
	}
}

// Models returns the cached live Claude Code CLI models, querying the local CLI
// via an `initialize` control_request on demand if not yet cached.
func (a *ClaudeAdapter) Models(ctx context.Context) ([]protocol.ModelInfo, error) {
	a.mu.RLock()
	if a.cachedLoaded {
		out := a.modelsWithWindowsLocked()
		a.mu.RUnlock()
		return out, nil
	}
	a.mu.RUnlock()

	bin, err := resolveBinary(a.cfg.BinaryPath, "claude")
	if err != nil {
		a.setCachedModels(nil, "")
		return nil, nil
	}
	models, defModel := a.discoverModels(ctx, bin)
	a.setCachedModels(models, defModel)
	return a.ApplyContextWindows(models), nil
}

// Probe checks the local Claude Code CLI: resolves the binary, checks
// `--version`, checks `auth status --json`, and when available and
// authenticated queries live supported models via a short-lived `initialize`
// control_request (with hooks & MCP servers disabled).
func (a *ClaudeAdapter) Probe(ctx context.Context) (protocol.ProviderInfo, error) {
	now := time.Now().UTC()
	info := protocol.ProviderInfo{
		ID:           ClaudeDriverID,
		Name:         "Claude Code",
		Capabilities: a.Capabilities(),
		CheckedAt:    &now,
	}

	bin, err := resolveBinary(a.cfg.BinaryPath, "claude")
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

	// 3. Live model catalog discovery via stream-json `initialize` control_request.
	if info.Authenticated {
		models, defModel := a.discoverModels(ctx, bin)
		a.setCachedModels(models, defModel)
		info.Models = a.ApplyContextWindows(models)
		info.DefaultModel = defModel
	} else {
		a.setCachedModels(nil, "")
	}

	return info, nil
}

func (a *ClaudeAdapter) claudeConfigDir() string {
	if dir := strings.TrimSpace(lookupEnvLayer("CLAUDE_CONFIG_DIR", a.cfg.Env)); dir != "" {
		if strings.HasPrefix(dir, "~/") {
			if home := a.userHomeDir(); home != "" {
				return filepath.Join(home, dir[2:])
			}
		}
		return dir
	}
	if home := a.userHomeDir(); home != "" {
		return filepath.Join(home, ".claude")
	}
	return ""
}

func (a *ClaudeAdapter) userHomeDir() string {
	if h := strings.TrimSpace(lookupEnvLayer("HOME", a.cfg.Env)); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func (a *ClaudeAdapter) discoveryTimeout() time.Duration {
	if a.cfg.ProbeTimeout > 0 {
		return a.cfg.ProbeTimeout
	}
	return DefaultModelDiscoveryTimeout
}

// discoverModels queries live supported models from the Claude Code CLI via
// `control_request` `initialize` (with hooks and MCP servers disabled) and
// resolves the configured default from `<CLAUDE_CONFIG_DIR>/settings.json`.
func (a *ClaudeAdapter) discoverModels(ctx context.Context, bin string) ([]protocol.ModelInfo, string) {
	cfgModel, extraIDs := readClaudeSettingsModels(a.claudeConfigDir())

	discCtx, cancel := context.WithTimeout(ctx, a.discoveryTimeout())
	defer cancel()

	models, initDefault, aliasMap, err := a.discoverModelsLive(discCtx, bin, false)
	if err != nil {
		models = nil
		initDefault = ""
		aliasMap = nil
	}

	// Resolve `~/.claude/settings.json` "model" (may be an alias like "fable" or a concrete ID).
	var cfgDefault string
	if cfgModel != "" {
		if resolved, ok := aliasMap[strings.ToLower(cfgModel)]; ok && resolved != "" {
			cfgDefault = resolved
		} else if !isClaudeAlias(cfgModel) {
			cfgDefault = cfgModel
		}
	}

	// Append any concrete non-alias custom/gateway models declared in settings.json.
	addConcrete := func(id string) {
		id = normalizeWireModel(id)
		if id == "" || isClaudeAlias(id) {
			return
		}
		for _, m := range models {
			if m.ID == id {
				return
			}
		}
		models = append(models, protocol.ModelInfo{
			ID:             id,
			ProviderID:     ClaudeDriverID,
			Name:           id,
			Family:         claudeModelFamily(id),
			SupportsImages: true,
			SupportsEffort: true,
			Speeds:         []protocol.ModelSpeed{protocol.ModelSpeedFast},
			Enabled:        true,
		})
	}
	if cfgDefault != "" {
		addConcrete(cfgDefault)
	}
	for _, id := range extraIDs {
		addConcrete(id)
	}

	defModel := cfgDefault
	if defModel == "" {
		defModel = initDefault
	}
	if defModel != "" {
		models = markClaudeDefaultModel(models, defModel)
	}
	return models, defModel
}

type claudeWireModel struct {
	Value                    string   `json:"value"`
	ResolvedModel            string   `json:"resolvedModel"`
	DisplayName              string   `json:"displayName"`
	Description              string   `json:"description"`
	SupportsEffort           *bool    `json:"supportsEffort"`
	SupportedEffortLevels    []string `json:"supportedEffortLevels"`
	SupportsAdaptiveThinking bool     `json:"supportsAdaptiveThinking"`
	SupportsFastMode         bool     `json:"supportsFastMode"`
}

// discoverModelsLive runs the short-lived discovery CLI. When a rate-limit
// store is attached it also asks for usage after initialize; waitUsage holds
// the return until that answer (bounded by claudeUsageProbeGrace), otherwise
// the CLI finishes the usage request in the background.
func (a *ClaudeAdapter) discoverModelsLive(ctx context.Context, bin string, waitUsage bool) ([]protocol.ModelInfo, string, map[string]string, error) {
	args := make([]string, 0, len(a.cfg.ExtraArgs)+12)
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args,
		"--print",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--strict-mcp-config",
		"--mcp-config", `{"mcpServers":{}}`,
		"--settings", `{"disableAllHooks":true}`,
	)

	cmd := exec.Command(bin, args...)
	ConfigureProcessGroup(cmd)
	cmd.Env = buildCommandEnv(a.cfg.Env, map[string]string{
		"CLAUDE_CODE_AUTO_CONNECT_IDE":      "0",
		"CLAUDE_CODE_IDE_SKIP_AUTO_INSTALL": "1",
	})

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", nil, fmt.Errorf("claude discovery stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", nil, fmt.Errorf("claude discovery stdout pipe: %w", err)
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		return nil, "", nil, fmt.Errorf("start claude discovery cli: %w", err)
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

	const probeID = "nova-init-probe"

	type probeRes struct {
		models   []protocol.ModelInfo
		defModel string
		aliases  map[string]string
		err      error
	}
	resCh := make(chan probeRes, 1)
	// usageDone closes once the get_usage asked after initialize is answered
	// (or the CLI exits); nil when no rate-limit store is attached.
	const usageID = "nova-usage-probe"
	var usageDone chan struct{}
	if a.rateLimits.store() != nil && !a.usesLoginToken(nil) {
		usageDone = make(chan struct{})
	}
	usageAsked := false

	go func() {
		defer close(resCh)
		defer func() {
			if usageDone != nil {
				close(usageDone)
			}
		}()
		reqBytes, _ := json.Marshal(map[string]any{
			"type":       "control_request",
			"request_id": probeID,
			"request": map[string]any{
				"subtype": "initialize",
			},
		})
		reqBytes = append(reqBytes, '\n')
		_, _ = stdin.Write(reqBytes)

		reader := bufio.NewReaderSize(stdout, 64*1024)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					var frame struct {
						Type     string `json:"type"`
						Response struct {
							Subtype   string `json:"subtype"`
							RequestID string `json:"request_id"`
							Error     string `json:"error"`
							Response  struct {
								Models []claudeWireModel `json:"models"`
							} `json:"response"`
						} `json:"response"`
					}
					if usageAsked && json.Unmarshal(trimmed, &frame) == nil &&
						frame.Type == "control_response" &&
						frame.Response.RequestID == usageID {
						var body struct {
							Response struct {
								Response json.RawMessage `json:"response"`
							} `json:"response"`
						}
						u := claudeUsageFailed()
						if frame.Response.Subtype != "error" && json.Unmarshal(trimmed, &body) == nil {
							u = parseClaudeUsageResponse(body.Response.Response)
						}
						u.AccountKey = a.loginKey()
						a.rateLimits.apply(u)
						return
					}
					if !usageAsked && json.Unmarshal(trimmed, &frame) == nil &&
						frame.Type == "control_response" &&
						frame.Response.RequestID == probeID {
						if frame.Response.Subtype == "error" {
							msg := strings.TrimSpace(frame.Response.Error)
							if msg == "" {
								msg = "claude initialize control_request failed"
							}
							resCh <- probeRes{err: errors.New(msg)}
							return
						}
						models, defModel, aliases := parseClaudeInitializeModels(frame.Response.Response.Models)
						resCh <- probeRes{models: models, defModel: defModel, aliases: aliases}
						if usageDone == nil {
							return
						}
						// Same process, no extra spawn: ask for subscription usage.
						usageAsked = true
						usageBytes, _ := json.Marshal(claudeUsageRequest(usageID))
						if _, werr := stdin.Write(append(usageBytes, '\n')); werr != nil {
							return
						}
						continue
					}
				}
			}
			if err != nil {
				if !usageAsked {
					resCh <- probeRes{err: err}
				}
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
		cleanup()
		return nil, "", nil, ctx.Err()
	case res := <-resCh:
		if res.err == nil && usageDone != nil {
			wait := func(cancel <-chan struct{}) {
				timer := time.NewTimer(claudeUsageProbeGrace)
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
				return res.models, res.defModel, res.aliases, res.err
			}
			wait(ctx.Done())
			return res.models, res.defModel, res.aliases, res.err
		}
		cleanup()
		return res.models, res.defModel, res.aliases, res.err
	}
}

// claudeUsageProbeGrace bounds how long discovery waits for get_usage after
// the model catalog arrived.
const claudeUsageProbeGrace = 8 * time.Second

func parseClaudeInitializeModels(entries []claudeWireModel) ([]protocol.ModelInfo, string, map[string]string) {
	aliases := make(map[string]string)
	concreteLabels := make(map[string]string)

	for _, e := range entries {
		val := strings.TrimSpace(e.Value)
		resolved := strings.TrimSpace(e.ResolvedModel)
		if val != "" && resolved != "" {
			aliases[strings.ToLower(val)] = resolved
		}
		if val != "" && !isClaudeAlias(val) && (resolved == "" || resolved == val) {
			if dn := strings.TrimSpace(e.DisplayName); dn != "" {
				if _, exists := concreteLabels[val]; !exists {
					concreteLabels[val] = dn
				}
			}
		}
	}

	// An older CLI says it of no model.
	hasEffort := func(e claudeWireModel) bool {
		return e.SupportsEffort != nil && *e.SupportsEffort || len(e.SupportedEffortLevels) > 0
	}
	tellsEffort := slices.ContainsFunc(entries, func(e claudeWireModel) bool { return e.SupportsEffort != nil || hasEffort(e) })

	var out []protocol.ModelInfo
	indexByID := make(map[string]int, len(entries))
	var defaultModel string

	for _, e := range entries {
		val := strings.TrimSpace(e.Value)
		id := strings.TrimSpace(e.ResolvedModel)
		if id == "" {
			id = val
		}
		if id == "" || isClaudeAlias(id) {
			continue
		}
		isDefault := strings.EqualFold(val, "default")
		if isDefault && defaultModel == "" {
			defaultModel = id
		}

		name := deriveClaudeModelDisplayName(id, concreteLabels[id], e.DisplayName, e.Description)
		inCost, outCost := parseClaudePricingFromDescription(e.Description)
		supportsEffort := !tellsEffort || hasEffort(e)

		if idx, exists := indexByID[id]; exists {
			// Prefer a non-default row's richer name/pricing over the "default" alias row.
			if !isDefault && name != "" && name != id {
				out[idx].Name = name
			}
			if out[idx].InputCostPer1M == 0 && inCost > 0 {
				out[idx].InputCostPer1M = inCost
				out[idx].OutputCostPer1M = outCost
			}
			if supportsEffort {
				out[idx].SupportsEffort = true
			}
			if isDefault && !slices.Contains(out[idx].Tags, "default") {
				out[idx].Tags = append(out[idx].Tags, "default")
			}
			continue
		}

		var tags []string
		if isDefault {
			tags = append(tags, "default")
		}
		indexByID[id] = len(out)
		out = append(out, protocol.ModelInfo{
			ID:              id,
			ProviderID:      ClaudeDriverID,
			Name:            name,
			Family:          claudeModelFamily(id),
			SupportsImages:  true,
			SupportsEffort:  supportsEffort,
			Speeds:          []protocol.ModelSpeed{protocol.ModelSpeedFast},
			InputCostPer1M:  inCost,
			OutputCostPer1M: outCost,
			Enabled:         true,
			Tags:            tags,
		})
	}

	if defaultModel != "" {
		out = markClaudeDefaultModel(out, defaultModel)
	}
	return out, defaultModel, aliases
}

func deriveClaudeModelDisplayName(id, concreteLabel, displayName, description string) string {
	if concreteLabel != "" {
		return concreteLabel
	}
	// Claude alias rows often have displayName="Opus" and description="Opus 5.5 · Best for..."
	if desc := strings.TrimSpace(description); desc != "" {
		if head, _, ok := strings.Cut(desc, "·"); ok {
			head = strings.TrimSpace(head)
			lowerHead := strings.ToLower(head)
			if head != "" &&
				!strings.HasPrefix(lowerHead, "use the default") &&
				!strings.HasPrefix(lowerHead, "default") &&
				len(head) <= 48 {
				return head
			}
		}
	}
	dn := strings.TrimSpace(displayName)
	if dn != "" && !strings.HasPrefix(strings.ToLower(dn), "default") {
		return dn
	}
	return id
}

func parseClaudePricingFromDescription(desc string) (inCost, outCost float64) {
	// Matches fragments like "$4/$20 per Mtok" or "$0.10/$0.50 per Mtok".
	idx := strings.IndexByte(desc, '$')
	if idx < 0 {
		return 0, 0
	}
	rest := desc[idx+1:]
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return 0, 0
	}
	inStr := strings.TrimSpace(rest[:slash])
	afterSlash := strings.TrimPrefix(strings.TrimSpace(rest[slash+1:]), "$")
	outField := strings.Fields(afterSlash)
	if len(outField) == 0 {
		return 0, 0
	}
	inVal, err1 := strconv.ParseFloat(inStr, 64)
	outVal, err2 := strconv.ParseFloat(strings.TrimRight(outField[0], ",.)"), 64)
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return inVal, outVal
}

func isClaudeAlias(id string) bool {
	base := strings.ToLower(strings.TrimSpace(id))
	base = strings.TrimSuffix(base, "[1m]")
	switch base {
	case "default", "opus", "sonnet", "haiku", "fable":
		return true
	default:
		return false
	}
}

func claudeModelFamily(id string) string {
	lower := strings.ToLower(strings.TrimSpace(id))
	switch {
	case strings.Contains(lower, "fable"):
		return "fable"
	case strings.Contains(lower, "opus"):
		return "opus"
	case strings.Contains(lower, "sonnet"):
		return "sonnet"
	case strings.Contains(lower, "haiku"):
		return "haiku"
	default:
		return "claude"
	}
}

func markClaudeDefaultModel(models []protocol.ModelInfo, defaultID string) []protocol.ModelInfo {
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

// readClaudeSettingsModels reads only model configuration keys from
// `<configDir>/settings.json` (never credentials or tokens).
func readClaudeSettingsModels(configDir string) (configuredModel string, extraModelIDs []string) {
	if configDir == "" {
		return "", nil
	}
	raw, err := os.ReadFile(filepath.Join(configDir, "settings.json"))
	if err != nil {
		return "", nil
	}
	var settings struct {
		Model string            `json:"model"`
		Env   map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return "", nil
	}
	configuredModel = strings.TrimSpace(settings.Model)
	if strings.EqualFold(configuredModel, "default") {
		configuredModel = ""
	}
	envKeys := []string{
		"ANTHROPIC_MODEL",
		"ANTHROPIC_SMALL_FAST_MODEL",
		"ANTHROPIC_DEFAULT_FABLE_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL",
		"ANTHROPIC_DEFAULT_SONNET_MODEL",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	}
	for _, key := range envKeys {
		if v := strings.TrimSpace(settings.Env[key]); v != "" && !isClaudeAlias(v) {
			extraModelIDs = append(extraModelIDs, v)
		}
	}
	return configuredModel, extraModelIDs
}

func (a *ClaudeAdapter) runPassiveCmd(ctx context.Context, bin string, args ...string) ([]byte, error) {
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
			info.Authenticated, info.SignedOut = b, !b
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

const claudeFullAccess = "bypassPermissions"

func claudePermissionMode(mode protocol.PermissionMode) string {
	switch mode {
	case protocol.PermissionAutoEdit:
		return "acceptEdits"
	case protocol.PermissionFullAccess:
		return claudeFullAccess
	case protocol.PermissionPlan:
		return "plan"
	case protocol.PermissionSupervised, "":
		return "default"
	default:
		return "default"
	}
}

func claudeEffortLevel(e protocol.ReasoningEffort) string {
	switch protocol.ReasoningEffort(strings.ToLower(strings.TrimSpace(string(e)))) {
	case protocol.EffortLow:
		return string(protocol.EffortLow)
	case protocol.EffortMedium:
		return string(protocol.EffortMedium)
	case protocol.EffortHigh:
		return string(protocol.EffortHigh)
	case protocol.EffortXHigh:
		return string(protocol.EffortXHigh)
	case protocol.EffortMax:
		return string(protocol.EffortMax)
	default:
		return ""
	}
}

// AnswersQuestions implements QuestionAdapter.
func (a *ClaudeAdapter) AnswersQuestions() {}

// StartSession launches a persistent Claude Code CLI subprocess speaking
// stream-json NDJSON over stdin/stdout with stdio permission prompts enabled.
func (a *ClaudeAdapter) StartSession(ctx context.Context, req SessionRequest, ctrl *TurnControl) (Session, error) {
	fastMode := req.Speed == protocol.ModelSpeedFast || req.Speed == protocol.ModelSpeedUltrafast
	more := req.Hub.claudeSettings(req.Cwd)
	hubRules := more["permissions"] != nil
	allowTools(more, req.Rights.Allowed)
	sessionSettings := claudeSessionSettings(fastMode, req.Skills.Off, more)
	cacheSt := claudeIdleSettings(req.Cwd, slices.Concat(a.cfg.ExtraArgs, []string{"--settings", sessionSettings}, req.ExtraArgs), a.cfg.Env, req.Env)
	cacheSt.limited = &a.rateLimited

	if req.ResumeOnly {
		if strings.TrimSpace(req.ProviderSessionID) == "" {
			return nil, fmt.Errorf("%w: missing claude session id for resume-only compaction", ErrCompactDeclined)
		}
		if !req.CompactAsked && (!cacheSt.idle || a.rateLimited.Load()) {
			return nil, ErrCompactDeclined
		}
	}

	bin, err := resolveBinary(a.cfg.BinaryPath, "claude")
	if err != nil {
		return nil, err
	}
	if ctrl == nil {
		ctrl = NewTurnControl(ctx)
	}
	if req.Access == nil && req.PermissionMode != "" {
		req.Access = NewSessionAccess(req.PermissionMode, ctrl)
	}

	settingsFile, started := "", false
	if hubRules && !req.OneQuestion {
		// A rule can name what every user of this machine would see in the
		// process list. Without its rules, the session may not start.
		if settingsFile, err = ownerOnlyFile("nova-claude-*.json", sessionSettings); err != nil {
			return nil, fmt.Errorf("write claude settings: %w", err)
		}
		defer func() {
			if !started {
				_ = os.Remove(settingsFile)
			}
		}()
	}

	args := make([]string, 0, len(a.cfg.ExtraArgs)+22+len(req.ExtraArgs))
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args,
		"--print",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--permission-prompt-tool", "stdio",
	)
	if sid := strings.TrimSpace(req.ProviderSessionID); sid != "" {
		args = append(args, "--resume", sid)
	}
	if model := normalizeWireModel(req.Model); model != "" {
		args = append(args, "--model", model)
	}
	if eff := claudeEffortLevel(req.Effort); eff != "" {
		args = append(args, "--effort", eff)
	}
	if req.OneQuestion {
		args = append(args,
			"--settings", `{"alwaysThinkingEnabled":false,"disableAllHooks":true}`,
			"--permission-mode", "dontAsk", // In plan mode, Claude Code runs Haiku as Sonnet.
			"--tools", "",
			"--strict-mcp-config",
			"--setting-sources", "user", // They can have the login.
			"--disable-slash-commands",
			"--no-session-persistence",
			"--system-prompt", req.SystemPrompt,
		)
	} else if args = append(args, "--settings", cmp.Or(settingsFile, sessionSettings)); req.DisableTools {
		args = append(args,
			"--permission-mode", "plan",
			"--tools", "",
			"--strict-mcp-config",
			"--setting-sources", "user",
			"--disable-slash-commands",
		)
	} else {
		if pm := cmp.Or(req.Rights.Mode, claudePermissionMode(req.PermissionMode)); pm != "" {
			args = append(args, "--permission-mode", pm)
		}
		if req.MayHaveFull() {
			args = append(args, "--allow-dangerously-skip-permissions")
		}
		if mcp := strings.TrimSpace(req.MCPConfigPath); mcp != "" {
			args = append(args, "--mcp-config", mcp)
		}
		if root := strings.TrimSpace(req.Skills.Root); root != "" {
			args = append(args, "--plugin-dir", root)
		}
	}
	if sp := strings.TrimSpace(req.SystemPrompt); sp != "" && !req.OneQuestion {
		args = append(args, "--append-system-prompt", sp)
	}
	args = append(args, req.ExtraArgs...)

	cmd := exec.Command(bin, args...)
	ConfigureProcessGroup(cmd)
	if req.Cwd != "" {
		cmd.Dir = req.Cwd
	}
	cmd.Env = buildCommandEnv(claudePlanEnv, a.cfg.Env, req.Env)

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
		return nil, launchError("start claude cli", cmd.Dir, err)
	}
	started = true
	ctrl.TrackProcess(cmd.Process.Pid)

	hbInterval := req.HeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = a.cfg.HeartbeatInterval
	}
	if hbInterval <= 0 {
		hbInterval = DefaultHeartbeatInterval
	}

	var rulesID string
	if r := req.Hub.Rules; !req.OneQuestion && !req.DisableTools && r != nil && (len(r.Deny) > 0 || len(r.Ask) > 0) {
		rulesID = "rules_" + uuid.NewString()
	}
	s := &claudeSession{
		adapter:           a,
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
		allowedTools:      make(map[string]bool),
		streamedTextMsgs:  make(map[string]bool),
		streamedThinkMsgs: make(map[string]bool),
		cache:             &cacheSt,
		cost:              newCostMeter(ClaudeDriverID, req.ProviderSessionID),
		settingsFile:      settingsFile,
		rulesRequestID:    rulesID,
	}
	s.promptSuggestionsEnabled.Store(req.PromptSuggestions)
	s.grantedMode = req.Rights.Mode
	for _, tool := range req.Rights.Allowed {
		s.allowedTools[tool] = true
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
	// Send non-blocking `initialize` control_request to activate the bidirectional
	// stdio control channel (used for `can_use_tool`, interrupts, and live model info).
	initReq := map[string]any{
		"subtype":             "initialize",
		"forwardSubagentText": true, // Else only their calls come.
	}
	if req.PromptSuggestions {
		initReq["promptSuggestions"] = true
	}
	if err := s.writeJSON(map[string]any{
		"type":       "control_request",
		"request_id": "init_" + uuid.NewString(),
		"request":    initReq,
	}); err == nil && rulesID != "" {
		// Ask before the first turn, without waiting for an answer. Writing
		// from the read loop can deadlock with a large first message.
		_ = s.writeJSON(map[string]any{
			"type":       "control_request",
			"request_id": rulesID,
			"request":    map[string]any{"subtype": "list_permission_rules"},
		})
	}
	s.probeContextUsage()
	a.rateLimits.addSession(s, s.done)
	return s, nil
}

// claudePlanEnv gives Claude Code its to-do tool, which newer versions leave out
// unless told. Of its two kinds this is TodoWrite, which always has the whole
// list; the other one (TaskCreate, TaskUpdate) tells single changes.
var claudePlanEnv = map[string]string{
	"CLAUDE_CODE_ENABLE_TODO_TOOLS": "1",
	"CLAUDE_CODE_ENABLE_TASKS":      "0",
}

type claudeBlockState struct {
	ID        string // Unique in the session, unlike the block's index.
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
	Command      string          // Bash only.
	Plan         json.RawMessage // The agent's own list, with TodoWrite only.
	ParentID     string          // The call that started the subagent whose call this is.
	StartedAt    time.Time
	OutlivesTurn bool // The turn is over, but the subagent works on in the background.
}

type claudeSuggestion struct {
	Type, Behavior string
	Rules          []struct{ ToolName, RuleContent string }
}

// Always allow approves this tool for this session. Rebuild its rules from
// the fields we support. Suggestions may also change mode, grant other
// tools or write settings that would survive the session.
func (p *claudePendingRequest) toolRules(tool string) []map[string]any {
	rule := func(r map[string]any) map[string]any {
		return map[string]any{"type": "addRules", "rules": []map[string]any{r}, "behavior": "allow", "destination": "session"}
	}
	updates := []map[string]any{rule(map[string]any{"toolName": tool})}
	for _, suggestion := range p.PermissionSuggestions {
		if suggestion.Type == "addRules" && suggestion.Behavior == "allow" {
			for _, r := range suggestion.Rules {
				if r.ToolName == tool && r.RuleContent != "" {
					updates = append(updates, rule(map[string]any{"toolName": tool, "ruleContent": r.RuleContent}))
				}
			}
		}
	}
	return updates
}

type claudePendingRequest struct {
	opened                uint64
	RequestID             string
	Subtype               string
	ToolName              string
	Input                 map[string]any
	PermissionSuggestions []claudeSuggestion
	Request               protocol.RuntimeRequest
}

// claudeLiveAutoCompact is the auto-compact part of a get_context_usage
// answer.
type claudeLiveAutoCompact struct {
	known       bool
	enabled     bool
	threshold   int64 // autoCompactThreshold
	windowAhead int64 // autoWindowAhead: the "auto" window before turn 1 latches it
}

type claudeSession struct {
	adapter *ClaudeAdapter
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	ctrl    *TurnControl
	req     SessionRequest

	settingsFile   string // Removed as the process ends; "" if the settings are in its arguments.
	began          bool   // It has said so. Only for the read loop.
	rulesRequestID string // Set before the read loop starts and cleared by it on the first reply.
	managedOnly    bool   // The answer can come before the first init.

	writeMu sync.Mutex
	cards   permissionCards

	promptSuggestionsEnabled atomic.Bool

	stateMu            sync.Mutex
	providerSessionID  string
	activeRunID        string
	activeTurnID       string
	activeMessageID    string
	turnActive         bool
	retries            bool // The API didn't answer, and is asked again.
	lastSettledRunID   string
	lastSettledOutcome string
	closed             bool
	openTools          map[string]*claudeOpenTool
	pendingRequests    map[string]*claudePendingRequest
	allowedTools       map[string]bool
	wantsFull          bool // It was told to go to full access, and hasn't said yet where it went.
	// What ending the process would lose, see Rest.
	tasks             map[string]BackgroundWork // by ID
	canStopTask       bool                      // set by the read loop from system/init
	crons             int
	wakesUntil        time.Time
	grantedMode       string // The mode an answer led to.
	blocks            map[int]*claudeBlockState
	blockSeq          int
	streamedTextMsgs  map[string]bool
	streamedThinkMsgs map[string]bool
	steerCommands     map[string]string // CLI command uuid -> steer ID
	// queuedCommands are command uuids the CLI reported "queued" and not yet
	// started, dropped or reported by a result. Only these count as queued at
	// a result: a CLI that emits no command_lifecycle frames never makes a
	// steer look queued, and one that never ends a queued command holds only
	// the next result.
	queuedCommands map[string]bool
	// turnCommand is the CLI command of the turn sent last, until the CLI
	// reports it started or dropped. A result before that is of another turn,
	// one the CLI began by itself or was still stopping.
	turnCommand string
	// resultSkipped is set once a result has come before turnCommand started.
	resultSkipped bool
	// turnsReported is set once the CLI has reported a turn's command. One
	// that doesn't, as older ones, has all its results taken as the turn's.
	turnsReported bool
	// controlWaiters receive the matching reply to a session control_request.
	controlWaiters    map[string]claudeControlWaiter
	lastUsage         protocol.TokenUsage // of the turn in progress
	usageDone         bool                // lastUsage is of a turn that has ended
	cost              costMeter
	cache             *claudeCacheState
	lastPromptTokens  int64
	knownPromptTokens int64
	cacheExpires      time.Time
	// model is the session's main model as reported by system/init.
	model string
	// contextWindow is the main model's window from a result's modelUsage;
	// 0 until the first result reports it.
	contextWindow int64
	// liveAutoCompact is Claude Code's own auto-compact state from the last
	// get_context_usage answer; it replaces the settings-based estimate.
	liveAutoCompact claudeLiveAutoCompact
	// lastEmittedCompactAt is the CompactAtTokens of the last ContextUsage
	// with a known window, so a live answer emits only on a change.
	hasEmittedCompactAt  bool
	lastEmittedCompactAt int64
	// liveSegments is the category breakdown from the last get_context_usage
	// answer; lastEmittedSegments is what the last ContextUsage carried.
	liveSegments        []protocol.ContextSegment
	lastEmittedSegments []protocol.ContextSegment

	blockMu   sync.Mutex
	openBlock bool // A block of the agent's own text streams.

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

// SetPromptSuggestionsEnabled toggles Claude Code's live prompt prediction
// channel without restarting the subprocess.
func (s *claudeSession) SetPromptSuggestionsEnabled(enabled bool) {
	s.promptSuggestionsEnabled.Store(enabled)
	_ = s.writeJSON(map[string]any{
		"type":       "control_request",
		"request_id": "ps_" + uuid.NewString(),
		"request": map[string]any{
			"subtype": "set_prompt_suggestions_paused",
			"paused":  !enabled,
		},
	})
}

// setOpenBlock notes whether a block of the agent's own text streams. Calls of
// subagents in the background can come in the middle of it.
func (s *claudeSession) setOpenBlock(open bool) {
	s.blockMu.Lock()
	s.openBlock = open
	s.blockMu.Unlock()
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
	if ev.Kind == EventTurnCompleted {
		s.setOpenBlock(false) // An interrupted block never stops.
	}
	s.blockMu.Lock()
	ev.MidBlock = ev.MidBlock || s.openBlock && ev.Kind == EventToolCallUpdate
	s.blockMu.Unlock()

	s.emitMu.RLock()
	defer s.emitMu.RUnlock()
	if s.eventsClosed {
		return
	}
	s.ctrl.emit(s.events, s.done, ev)
}

func (s *claudeSession) closeEvents() {
	s.emitMu.Lock()
	if !s.eventsClosed {
		s.eventsClosed = true
		s.ctrl.logLostEvents(s.req.ThreadID)
		close(s.events)
	}
	s.emitMu.Unlock()
}

func (s *claudeSession) writeJSON(v any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.writeJSONLocked(v)
}

func (s *claudeSession) writeJSONLocked(v any) error {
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

func (s *claudeSession) SendTurn(ctx context.Context, input TurnInput) error {
	if input.Compact {
		input.Text = strings.TrimSpace("/compact " + input.Text)
	}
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
		return explainQuit(ErrSessionClosed, false, s.cmd, s.ctrl, s.done, s.stderrBuf)
	}
	runID := strings.TrimSpace(input.RunID)
	if runID == "" {
		runID = s.req.RunID
	}
	s.activeRunID = runID
	s.activeTurnID = turnID
	s.activeMessageID = msgID
	s.turnActive = true
	commandID := uuid.NewString()
	s.turnCommand, s.resultSkipped = commandID, false
	s.blocks = make(map[int]*claudeBlockState)
	s.lastPromptTokens = 0
	s.cacheExpires = time.Time{}
	s.lastUsage, s.usageDone = protocol.TokenUsage{}, false
	s.cost.next()
	s.stateMu.Unlock()
	s.setOpenBlock(false)

	s.ctrl.BeginTurn(turnID)

	content := buildClaudeUserContent(input)

	payload := map[string]any{
		"type": "user",
		"uuid": commandID,
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
	if err := s.writeJSON(payload); err != nil {
		s.stateMu.Lock()
		s.turnCommand = ""
		s.activeRunID = ""
		s.activeTurnID = ""
		s.turnActive = false
		s.stateMu.Unlock()
		s.ctrl.EndTurn()
		return fmt.Errorf("claude send turn: %w", explainQuit(err, false, s.cmd, s.ctrl, s.done, s.stderrBuf))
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
	input.Text, input.Attachments = inlineAnnotations(input.Text, input.Attachments)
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

func (s *claudeSession) Steer(ctx context.Context, steerID, text string, attachments []TurnAttachment) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	content := buildClaudeUserContent(TurnInput{Text: text, Attachments: attachments}) // Reads files, so not in the lock.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	// The CLI would begin a turn with a steer that comes after the interrupt,
	// which is written only once the stop shows here.
	if s.ctrl.StopRequested() {
		return ErrTurnStopped
	}
	// Record in at-least-once steer ledger BEFORE writing to subprocess stdin.
	entry := s.ctrl.RecordSteer(steerID, text, attachments)

	// The CLI ignores steer_id but echoes a client-supplied uuid back as
	// command_lifecycle.command_uuid; it must be a UUID, so map it to the steer.
	commandID := entry.ID
	if uuid.Validate(commandID) != nil {
		commandID = uuid.NewString()
	}
	s.stateMu.Lock()
	if s.steerCommands == nil {
		s.steerCommands = make(map[string]string)
	}
	s.steerCommands[commandID] = entry.ID
	s.stateMu.Unlock()

	payload := map[string]any{
		"type":     "user",
		"uuid":     commandID,
		"steer_id": entry.ID,
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
	if err := s.writeJSONLocked(payload); err != nil {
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

// sendInterrupt also cancels queued steers (cancel_queued) so they do not run
// as an orphan turn after the stopped turn's result; each gets a "cancelled"
// command_lifecycle frame and is re-dispatched by the orchestrator.
func (s *claudeSession) sendInterrupt() error {
	payload := map[string]any{
		"type":       "control_request",
		"request_id": "int_" + uuid.NewString(),
		"request": map[string]any{
			"subtype":       "interrupt",
			"cancel_queued": true,
		},
	}
	if err := s.writeJSON(payload); err != nil {
		return fmt.Errorf("claude interrupt: %w", err)
	}
	return nil
}

func (s *claudeSession) RespondRequest(ctx context.Context, reqID string, resolution map[string]any) error {
	s.cards.wire.Lock()
	defer s.cards.wire.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.stateMu.Lock()
	pending, ok := s.pendingRequests[reqID]
	canGrant := ok && s.cards.canGrant(s.req.Access, pending.opened, pending.Request)
	if ok {
		delete(s.pendingRequests, reqID)
	}
	s.stateMu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrRequestNotFound, reqID)
	}

	decision := strings.ToLower(strings.TrimSpace(asString(resolution["decision"])))
	respBody := map[string]any{}
	switchMode := false // The answer must follow a confirmed mode change.

	switch pending.Request.Kind {
	case protocol.RequestKindClarify:
		if isDenyDecision(decision) {
			respBody["behavior"] = "deny"
			msg := strings.TrimSpace(asString(resolution["note"]))
			if msg == "" {
				msg = "The user dismissed the questions without answering."
			}
			respBody["message"] = msg
		} else {
			respBody["behavior"] = "allow"
			updatedInput := make(map[string]any, len(pending.Input)+1)
			for k, v := range pending.Input {
				updatedInput[k] = v
			}
			if rawAnswers, exists := resolution["answers"]; exists {
				formatted := formatClaudeClarifyAnswers(pending.Request.Questions, rawAnswers)
				updatedInput["answers"] = formatted
			}
			respBody["updatedInput"] = updatedInput
		}
	default:
		plan := strings.EqualFold(pending.ToolName, protocol.ToolExitPlan)
		after := protocol.PermissionMode(cmp.Or(asString(resolution["afterPlan"]), string(protocol.PermissionPlan))).OrPlan()
		if yes := protocol.Allows(decision) || !plan && (decision == "accept" || decision == "approve"); !yes && (pending.Request.Kind == protocol.RequestKindPermission || isDenyDecision(decision)) {
			respBody["behavior"] = "deny"
			msg := strings.TrimSpace(asString(resolution["note"]))
			if msg == "" {
				if decision == "later" || decision == "dismiss" {
					msg = "Deferred by user"
				} else {
					msg = protocol.DeniedByUser
				}
			}
			if note := strings.TrimSpace(asString(resolution["note"])); note != "" {
				// The agent takes a bare note for the error of a tool.
				if msg = deniedText + note; plan {
					msg = planChangesText + note
				}
			}
			respBody["message"] = msg
		} else if plan && after == protocol.PermissionPlan {
			respBody["behavior"] = "deny"
			respBody["message"] = planReadOnlyText
		} else {
			respBody["behavior"] = "allow"
			if updated, exists := resolution["updatedInput"]; exists {
				respBody["updatedInput"] = updated
			} else if pending.Input != nil {
				respBody["updatedInput"] = pending.Input
			} else {
				respBody["updatedInput"] = map[string]any{}
			}

			if plan {
				mode := claudePermissionMode(after)
				full := after == protocol.PermissionFullAccess
				from := s.req.Access.State().current
				picked := asString(resolution["access"]) != ""
				switchMode = picked || from != "" && from != after
				if full && !s.req.MayHaveFull() && !picked {
					if switchMode {
						return ErrPlanAccess
					}
					// Access was raised while it planned. It asks until it is
					// started again, for the next turn.
					full, mode = false, claudePermissionMode(protocol.PermissionAutoEdit)
				}
				s.stateMu.Lock()
				s.wantsFull = full
				s.grantedMode = "" // The mode is the thread's own, not one more right.
				s.stateMu.Unlock()
				if switchMode {
					// While the plan still waits, so that it can't begin with another access.
					if err := s.setMode(ctx, after); err != nil {
						return err
					}
				}
				respBody["updatedPermissions"] = []map[string]any{
					{
						"type":        "setMode",
						"mode":        mode,
						"destination": "session",
					},
				}
			} else if decision == "always" && canGrant {
				if tool := strings.TrimSpace(pending.ToolName); tool != "" {
					s.stateMu.Lock()
					s.allowedTools[tool] = true
					s.stateMu.Unlock()
					respBody["updatedPermissions"] = pending.toolRules(tool)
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
	if switchMode {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	if err := s.req.Access.write(ctx, s.stdin, func() error { return s.writeJSON(frame) }); err != nil {
		if switchMode {
			return ErrPlanAccess // Its mode has changed already.
		}
		return fmt.Errorf("claude respond request: %w", err)
	}
	return nil
}

const (
	deniedText      = protocol.DeniedWithReason + "\n\n"
	planChangesText = "The user has read the plan and wants it changed before it is carried out. Change the plan and hand it in again. The user's own words:\n\n"
	// planReadOnlyText answers an agent that has to stay in plan mode.
	planReadOnlyText = "You may only read here, so this plan isn't carried out by you. Give the whole plan as your final report."
)

func isDenyDecision(decision string) bool {
	switch strings.ToLower(strings.TrimSpace(decision)) {
	case "deny", "reject", "decline", "cancel", "later", "dismiss":
		return true
	default:
		return false
	}
}

// formatClaudeClarifyAnswers maps Nova's questionID -> []optionIDOrText answers
// into Claude Code's AskUserQuestion wire format: question text -> string
// (single-select) or []string (multi-select) using option labels.
func formatClaudeClarifyAnswers(questions []protocol.ClarifyQuestion, rawAnswers any) map[string]any {
	byQID := normalizeAnswerMap(rawAnswers)
	if len(questions) == 0 {
		out := make(map[string]any, len(byQID))
		for k, vals := range byQID {
			if len(vals) == 1 {
				out[k] = vals[0]
			} else {
				out[k] = vals
			}
		}
		return out
	}

	out := make(map[string]any, len(questions))
	for _, q := range questions {
		vals := byQID[q.ID]
		if len(vals) == 0 && q.Prompt != "" {
			vals = byQID[q.Prompt]
		}
		labels := resolveOptionLabels(q.Options, vals)
		key := q.Prompt
		if key == "" {
			key = q.ID
		}
		if q.MultiSelect {
			if labels == nil {
				labels = []string{}
			}
			out[key] = labels
		} else {
			if len(labels) > 0 {
				out[key] = labels[0]
			} else {
				out[key] = ""
			}
		}
	}
	return out
}

func normalizeAnswerMap(raw any) map[string][]string {
	out := make(map[string][]string)
	switch m := raw.(type) {
	case map[string][]string:
		for k, v := range m {
			out[k] = slices.Clone(v)
		}
	case map[string]any:
		for k, v := range m {
			switch tv := v.(type) {
			case string:
				if tv != "" {
					out[k] = []string{tv}
				}
			case []string:
				out[k] = slices.Clone(tv)
			case []any:
				arr := make([]string, 0, len(tv))
				for _, item := range tv {
					if s := asString(item); s != "" {
						arr = append(arr, s)
					}
				}
				out[k] = arr
			case map[string]any:
				if inner, ok := tv["answers"]; ok {
					nested := normalizeAnswerMap(map[string]any{"v": inner})
					out[k] = nested["v"]
				}
			}
		}
	}
	return out
}

func resolveOptionLabels(options []protocol.ClarifyOption, chosen []string) []string {
	if len(chosen) == 0 {
		return nil
	}
	labelByID := make(map[string]string, len(options))
	for _, o := range options {
		if o.ID != "" && o.Label != "" {
			labelByID[o.ID] = o.Label
		}
	}
	res := make([]string, 0, len(chosen))
	for _, v := range chosen {
		if lbl, ok := labelByID[v]; ok {
			res = append(res, lbl)
		} else {
			res = append(res, v)
		}
	}
	return res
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
		_ = s.stdin.Close() // Without writeMu: it ends a write to an agent that reads no more.
	}

	s.ctrl.limitRoom()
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
		waitErr := reap(s.cmd, s.ctrl, stderrDone)
		s.ctrl.MarkProcessExited()
		if s.settingsFile != "" {
			_ = os.Remove(s.settingsFile)
		}
		if s.adapter != nil {
			s.adapter.rateLimits.removeSession(s)
		}
		s.failControlWaiters()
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
			s.setOpenBlock(false) // Before an error settles the run.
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
	s.activeRunID = ""
	s.activeTurnID = ""
	s.turnActive = false
	s.lastSettledOutcome = ""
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
				ParentID:   t.ParentID,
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

func (s *claudeSession) handleLine(line []byte) {
	var env struct {
		Type      string          `json:"type"`
		Version   string          `json:"claude_code_version"`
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
		Errors    []string        `json:"errors"`
		CostUSD   float64         `json:"total_cost_usd"`
		Usage     json.RawMessage `json:"usage"`
		// ParentToolUseID is set on frames from a subagent's conversation.
		ParentToolUseID string `json:"parent_tool_use_id"`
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
		if env.Subtype == "init" {
			// The stream-json stop_task handler first shipped in 2.1.41.
			// A missing or unrecognized version keeps the original group Stop.
			older, known := cliupdate.Newer(env.Version, "2.1.41")
			s.canStopTask = known && !older
		}
		s.handleSystem(env.Subtype, env.SessionID, env.Model, env.Cwd, env.Tools, env.SteerID, env.Text, line)
	case "stream_event":
		s.handleStreamEvent(env.Event, env.ParentToolUseID, line)
	case "assistant":
		s.handleAssistant(env.Message, env.ParentToolUseID, line)
	case "user":
		s.handleUser(env.Message, env.SteerID, env.ParentToolUseID, line)
	case "control_request":
		s.handleControlRequest(env.RequestID, env.Request, line)
	case "control_cancel_request":
		s.handleControlCancel(env.RequestID)
	case "control_response":
		s.handleControlResponse(line)
	case "rate_limit_event":
		s.handleRateLimitEvent(line)
	case "prompt_suggestion":
		s.handlePromptSuggestion(line)
	case "command_lifecycle":
		s.handleCommandLifecycle(line)
	case "result":
		s.handleResult(env.Subtype, env.IsError, env.Result, cmp.Or(env.Error, strings.TrimSpace(strings.Join(env.Errors, "\n"))), env.CostUSD, env.Usage, line)
	}
}

// handleCommandLifecycle notes when the turn's own CLI command leaves the
// CLI's queue (see turnCommand) and follows a steer's. "started" (dequeued
// into the conversation) acks it; "queued" only means the CLI read stdin and
// holds it, which a result then reports in QueuedSteerIDs. A
// "cancelled", "discarded" or "refused" while the steer is still unacked means
// it was never delivered, so it leaves the ledger as EventSteerDropped for
// re-dispatch. A cancel after "started" finds it already acked: it belongs to
// the aborted turn that consumed it and is not re-sent.
func (s *claudeSession) handleCommandLifecycle(rawLine []byte) {
	var frame struct {
		CommandID string `json:"command_uuid"`
		State     string `json:"state"`
	}
	if err := json.Unmarshal(rawLine, &frame); err != nil {
		return
	}
	s.stateMu.Lock()
	ofTurn := frame.CommandID != "" && frame.CommandID == s.turnCommand
	dropped := false
	if ofTurn {
		s.turnsReported = true
		if frame.State != "queued" {
			s.turnCommand = ""
			dropped = frame.State != "started" && frame.State != "completed"
		}
	}
	skipped := s.resultSkipped
	s.stateMu.Unlock()
	if ofTurn {
		// Without a skipped result, that of the turn before is still to come
		// and ends this one.
		if dropped && skipped {
			s.endDroppedTurn(rawLine)
		}
		return
	}
	delivered := false
	switch frame.State {
	case "queued":
		s.stateMu.Lock()
		if _, ok := s.steerCommands[frame.CommandID]; ok {
			if s.queuedCommands == nil {
				s.queuedCommands = make(map[string]bool)
			}
			s.queuedCommands[frame.CommandID] = true
		}
		s.stateMu.Unlock()
		return
	case "started", "completed":
		delivered = true
	case "cancelled", "discarded", "refused":
	default:
		return
	}
	s.stateMu.Lock()
	steerID, ok := s.steerCommands[frame.CommandID]
	delete(s.steerCommands, frame.CommandID)
	delete(s.queuedCommands, frame.CommandID)
	s.stateMu.Unlock()
	if !ok {
		return
	}
	steer, ok := s.ctrl.AckSteer(steerID)
	if !ok {
		return
	}
	if delivered {
		s.emit(AgentEvent{
			Kind: EventSteered,
			Raw:  append(json.RawMessage(nil), rawLine...),
			Steered: &SteeredEvent{
				SteerID: steer.ID,
				Text:    steer.Text,
				TurnID:  s.ctrl.ActiveTurnID(),
			},
		})
		return
	}
	s.emit(AgentEvent{
		Kind:         EventSteerDropped,
		Raw:          append(json.RawMessage(nil), rawLine...),
		SteerDropped: &SteerDroppedEvent{Steer: steer, State: frame.State},
	})
}

// endDroppedTurn ends a turn that the CLI dropped before it began, and for
// which no result comes.
func (s *claudeSession) endDroppedTurn(rawLine []byte) {
	s.stateMu.Lock()
	turnID, msgID := s.activeTurnID, s.activeMessageID
	s.activeRunID = ""
	s.activeTurnID = ""
	s.turnActive = false
	s.lastSettledOutcome, s.lastSettledRunID = "interrupted", ""
	s.openTools = make(map[string]*claudeOpenTool) // The engine settles them.
	s.stateMu.Unlock()
	s.emit(AgentEvent{
		Kind:          EventTurnCompleted,
		Raw:           append(json.RawMessage(nil), rawLine...),
		TurnCompleted: &TurnCompletedEvent{TurnID: turnID, MessageID: msgID, Outcome: "interrupted"},
	})
	s.ctrl.EndTurn()
}

func (s *claudeSession) handlePromptSuggestion(line []byte) {
	if !s.promptSuggestionsEnabled.Load() {
		return
	}
	var frame struct {
		Suggestion string `json:"suggestion"`
	}
	if err := json.Unmarshal(line, &frame); err != nil {
		return
	}
	cleaned := SanitizePromptSuggestion(frame.Suggestion)
	if cleaned == "" {
		return
	}

	s.stateMu.Lock()
	active := s.turnActive
	outcome := s.lastSettledOutcome
	settledRunID := s.lastSettledRunID
	s.stateMu.Unlock()
	if active || outcome != "settled" {
		return
	}

	s.emit(AgentEvent{
		Kind:  EventPromptSuggestion,
		RunID: settledRunID,
		Raw:   append(json.RawMessage(nil), line...),
		PromptSuggestion: &PromptSuggestionEvent{
			RunID: settledRunID,
			Text:  cleaned,
		},
	})
}

func (s *claudeSession) handleRateLimitEvent(line []byte) {
	if s.adapter == nil {
		return
	}
	var frame struct {
		Status        string `json:"status"`
		RateLimitInfo struct {
			Status string `json:"status"`
		} `json:"rate_limit_info"`
	}
	if err := json.Unmarshal(line, &frame); err != nil {
		return
	}
	status := strings.ToLower(strings.TrimSpace(frame.RateLimitInfo.Status))
	if status == "" {
		status = strings.ToLower(strings.TrimSpace(frame.Status))
	}
	switch status {
	case "allowed":
		s.adapter.rateLimited.Store(false)
	case "allowed_warning", "rejected", "rate_limited", "limited":
		s.adapter.rateLimited.Store(true)
	}
	if u, _, ok := parseClaudeRateLimitEvent(line); ok {
		u.AccountKey, u.Pooled = s.accountKey(), s.pooled()
		s.adapter.rateLimits.apply(u)
		s.emit(AgentEvent{Kind: EventUsageLimits, UsageLimits: &u})
	}
}

type claudeControlWaiter struct {
	ch    chan claudeControlReply
	check func(claudeControlReply) error
}

type claudeControlReply struct {
	err       error
	Subtype   string          `json:"subtype"`
	RequestID string          `json:"request_id"`
	Response  json.RawMessage `json:"response"`
	Error     string          `json:"error"`
}

func (s *claudeSession) handleControlResponse(line []byte) {
	var envelope struct {
		Response claudeControlReply `json:"response"`
	}
	parsed := json.Unmarshal(line, &envelope) == nil
	if parsed && s.rulesRequestID != "" && envelope.Response.RequestID == s.rulesRequestID {
		s.rulesRequestID = ""
		// The Agent SDK documents allowManagedPermissionRulesOnly as managedOnly
		// in SDKControlPermissionRulesState. The policy may not be on disk here.
		var reply struct {
			State struct {
				ManagedOnly bool `json:"managedOnly"`
			} `json:"state"`
		}
		if envelope.Response.Subtype == "success" && json.Unmarshal(envelope.Response.Response, &reply) == nil && reply.State.ManagedOnly {
			s.managedOnly = true
			s.noticeHubRulesOff()
		}
		return
	}
	if parsed && strings.HasPrefix(envelope.Response.RequestID, "ctx_") {
		if envelope.Response.Subtype != "error" {
			s.applyContextUsageResponse(envelope.Response.Response)
		}
		return
	}
	if parsed && envelope.Response.RequestID != "" {
		s.stateMu.Lock()
		waiter, ok := s.controlWaiters[envelope.Response.RequestID]
		delete(s.controlWaiters, envelope.Response.RequestID)
		s.stateMu.Unlock()
		if ok {
			if waiter.check != nil {
				envelope.Response.err = waiter.check(envelope.Response)
				if envelope.Response.err != nil {
					s.req.Access.stop()
				}
			}
			waiter.ch <- envelope.Response
			return
		}
	}
	if s.adapter == nil {
		return
	}
	var frame struct {
		Response struct {
			Subtype  string `json:"subtype"`
			Response struct {
				Models []claudeWireModel `json:"models"`
			} `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(line, &frame); err != nil {
		return
	}
	if frame.Response.Subtype == "error" || len(frame.Response.Response.Models) == 0 {
		return
	}
	models, defModel, _ := parseClaudeInitializeModels(frame.Response.Response.Models)
	s.adapter.mergeDiscoveredModels(models, defModel)
}

// The read loop sees the first init and the rules reply once each, in either order.
func (s *claudeSession) noticeHubRulesOff() {
	if s.began && s.managedOnly {
		s.emit(AgentEvent{Kind: EventNotice, Notice: HubRulesOff})
	}
}

// noticeAtStart tells the user what doesn't hold in this session as they may
// think. Claude Code gives no error if it doesn't take full access.
func (s *claudeSession) noticeAtStart(raw []byte) {
	if s.began || s.req.OneQuestion || s.req.DisableTools {
		return
	}
	s.began = true
	if s.req.Hub.RulesUnknown {
		s.emit(AgentEvent{Kind: EventNotice, Notice: HubRulesUnknown})
	}
	s.noticeHubRulesOff()
	if cmp.Or(s.req.Rights.Mode, claudePermissionMode(s.req.PermissionMode)) == claudeFullAccess {
		s.noticeFullAccess(raw)
	}
}

// noticeFullAccess is for a frame that tells the mode of a session that was to have
// full access.
func (s *claudeSession) noticeFullAccess(raw []byte) (told bool) {
	var got struct {
		Mode string `json:"permissionMode"`
	}
	if json.Unmarshal(raw, &got) != nil || got.Mode == "" || got.Mode == "plan" { // It hasn't gone there yet.
		return false
	}
	if got.Mode != claudeFullAccess {
		s.emit(AgentEvent{Kind: EventNotice, Notice: FullAccessOff})
	}
	return true
}

// A status may refer to a temporary plan and cannot confirm a reduction.
// A wider mode, however, means the process is no longer within its limit.
func (s *claudeSession) checkReportedMode(id string) {
	mode := protocol.PermissionFullAccess
	switch id {
	case "plan":
		return
	case "default", "manual":
		mode = protocol.PermissionSupervised
	case "acceptEdits":
		mode = protocol.PermissionAutoEdit
	}
	state := s.req.Access.State()
	if !state.Stopping && state.current.AllowsLess(mode) && mode != state.Upper && s.req.Access.Report(mode).Stopping {
		s.emit(AgentEvent{Kind: EventPermissionMode, PermissionMode: mode})
	}
}

// PlanAccessProblem implements PlanAccessSession.
func (s *claudeSession) PlanAccessProblem(access protocol.PermissionMode) string {
	if access == protocol.PermissionFullAccess && !s.req.MayHaveFull() {
		return "Claude Code was started without it. It can have it from your next message on."
	}
	return ""
}

func (s *claudeSession) handleSystem(subtype, sessionID, model, cwd string, tools []string, steerID, text string, raw []byte) {
	switch subtype {
	case "init", "":
		if s.adapter != nil {
			var extra struct {
				Models []claudeWireModel `json:"models"`
			}
			if json.Unmarshal(raw, &extra) == nil && len(extra.Models) > 0 {
				models, defModel, _ := parseClaudeInitializeModels(extra.Models)
				s.adapter.mergeDiscoveredModels(models, defModel)
			}
			if model != "" {
				s.adapter.observeSessionModel(model)
			}
		}
		if model != "" {
			s.stateMu.Lock()
			// Raw IDs: X and X[1m] have different windows.
			modelSwitched := false
			if model != s.model {
				s.contextWindow = 0
				// The live threshold is the old model's; the startup
				// answer, given before the first init, is this one's.
				if s.model != "" {
					s.liveAutoCompact = claudeLiveAutoCompact{}
					s.liveSegments = nil
					modelSwitched = true
				}
			}
			s.model = model
			s.stateMu.Unlock()
			if modelSwitched {
				s.probeContextUsage()
			}
		}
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
		s.noticeAtStart(raw)
	case "background_tasks_changed", "task_started", "task_notification", "task_updated":
		s.followTask(raw)
	case "api_retry":
		var frame struct {
			ParentToolUseID string `json:"parent_tool_use_id"`
			Attempt         int    `json:"attempt"`
			MaxRetries      int    `json:"max_retries"`
			ErrorStatus     int    `json:"error_status"`
		}
		if json.Unmarshal(raw, &frame) != nil || frame.ParentToolUseID != "" {
			return
		}
		s.stateMu.Lock()
		s.retries = true
		s.stateMu.Unlock()
		s.emit(AgentEvent{Kind: EventProviderRetry, ProviderRetry: &protocol.ProviderRetry{Attempt: frame.Attempt, Of: frame.MaxRetries, Status: frame.ErrorStatus}})
	case "compact_boundary":
		s.handleCompactBoundary(raw)
	case "status":
		// The turn of a compaction that failed may still end as a success.
		var frame struct {
			ParentToolUseID string `json:"parent_tool_use_id"`
			Status          string `json:"status"`
			Mode            string `json:"permissionMode"`
			Result          string `json:"compact_result"`
			Error           string `json:"compact_error"`
		}
		if json.Unmarshal(raw, &frame) != nil || frame.ParentToolUseID != "" {
			return
		}
		if frame.Mode != "" && s.req.Access != nil {
			s.checkReportedMode(frame.Mode)
		}
		s.stateMu.Lock()
		wantsFull := s.wantsFull
		s.stateMu.Unlock()
		if wantsFull && s.noticeFullAccess(raw) {
			s.stateMu.Lock()
			s.wantsFull = false
			s.stateMu.Unlock()
		}
		if frame.Status == "compacting" {
			s.emit(AgentEvent{Kind: EventCompacting})
		}
		if frame.Result == "failed" {
			s.emit(AgentEvent{Kind: EventCompacted, Compacted: &CompactedEvent{Error: claudeCompactProblem(frame.Error)}})
		}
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

func (s *claudeSession) nextBlockIDLocked() string {
	s.blockSeq++
	return "block_" + strconv.Itoa(s.blockSeq)
}

// streamedBlockIDLocked names the block that a delta belongs to by its start.
func (s *claudeSession) streamedBlockIDLocked(msgID string, index int) string {
	if blk := s.blocks[index]; blk != nil {
		return blk.ID
	}
	return msgID + "#" + strconv.Itoa(index)
}

// handleStreamEvent shows a piece of a message. Of a subagent, whose messages
// follow as a whole, it only takes the usage.
func (s *claudeSession) handleStreamEvent(rawEvent json.RawMessage, parentID string, rawLine []byte) {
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

	if parentID != "" {
		usage := ev.Usage
		if ev.Type == "message_start" {
			usage = ev.Message.Usage
		}
		if meta, ok := parseClaudeUsageMeta(usage, 0); ok {
			s.mergeAndEmitUsageMeta(subagentUsage(meta))
		}
		return
	}

	s.stateMu.Lock()
	msgID := s.activeMessageID
	s.stateMu.Unlock()

	switch ev.Type {
	case "message_start":
		s.setOpenBlock(false) // An interrupted block never stops.
		s.stateMu.Lock()
		retried := s.retries
		s.retries = false
		s.stateMu.Unlock()
		if retried {
			s.emit(AgentEvent{Kind: EventProviderRetry}) // It answers.
		}
		if ev.Message.ID != "" {
			s.stateMu.Lock()
			s.activeMessageID = ev.Message.ID
			msgID = ev.Message.ID
			s.stateMu.Unlock()
		}
		if len(ev.Message.Usage) > 0 {
			if meta, ok := parseClaudeUsageMeta(ev.Message.Usage, 0); ok {
				s.mergeAndEmitUsageMeta(meta)
			}
		}
	case "content_block_start":
		blk := &claudeBlockState{
			BlockType: ev.ContentBlock.Type,
			ToolID:    ev.ContentBlock.ID,
			ToolName:  ev.ContentBlock.Name,
		}
		s.stateMu.Lock()
		blk.ID = s.nextBlockIDLocked()
		s.blocks[ev.Index] = blk
		s.stateMu.Unlock()
		if blk.BlockType == "text" || blk.BlockType == "thinking" {
			s.setOpenBlock(true)
		}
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
					MessageID:  msgID,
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
				blockID := s.streamedBlockIDLocked(msgID, ev.Index)
				s.stateMu.Unlock()
				s.emit(AgentEvent{
					Kind: EventTextDelta,
					Raw:  append(json.RawMessage(nil), rawLine...),
					TextDelta: &TextDeltaEvent{
						MessageID: msgID,
						BlockID:   blockID,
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
				blockID := s.streamedBlockIDLocked(msgID, ev.Index)
				s.stateMu.Unlock()
				s.emit(AgentEvent{
					Kind: EventReasoningDelta,
					Raw:  append(json.RawMessage(nil), rawLine...),
					ReasoningDelta: &ReasoningDeltaEvent{
						MessageID: msgID,
						BlockID:   blockID,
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
		s.setOpenBlock(false)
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
			if meta, ok := parseClaudeUsageMeta(ev.Usage, 0); ok {
				s.mergeAndEmitUsageMeta(meta)
			}
		}
	}
}

func (s *claudeSession) handleAssistant(rawMsg json.RawMessage, parentID string, rawLine []byte) {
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
	if msg.ID != "" && parentID == "" {
		s.activeMessageID = msg.ID
	}
	msgID := s.activeMessageID
	if parentID != "" {
		msgID = "" // It is no message of the agent, which could answer a steer.
	}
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
		if parentID != "" && s.emitSubagentText(parentID, blk.Text, blk.Thinking) {
			continue
		}
		switch blk.Type {
		case "text":
			if !alreadyStreamedText && blk.Text != "" {
				// The CLI sends each block in a frame of its own, so the
				// index is no name for it.
				s.stateMu.Lock()
				blockID := s.nextBlockIDLocked()
				s.stateMu.Unlock()
				s.emit(AgentEvent{
					Kind: EventTextDelta,
					Raw:  append(json.RawMessage(nil), rawLine...),
					TextDelta: &TextDeltaEvent{
						MessageID: msgID,
						BlockID:   blockID,
						Index:     idx,
						Delta:     blk.Text,
						Done:      true,
					},
				})
			}
		case "thinking":
			if !alreadyStreamedThink && blk.Thinking != "" {
				// The CLI sends each block in a frame of its own, so the
				// index is no name for it.
				s.stateMu.Lock()
				blockID := s.nextBlockIDLocked()
				s.stateMu.Unlock()
				s.emit(AgentEvent{
					Kind: EventReasoningDelta,
					Raw:  append(json.RawMessage(nil), rawLine...),
					ReasoningDelta: &ReasoningDeltaEvent{
						MessageID: msgID,
						BlockID:   blockID,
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
			s.followTimerLocked(blk.Name)
			var command string
			if blk.Name == "Bash" {
				command, _ = parsed["command"].(string)
			}
			var plan json.RawMessage
			if blk.Name == "TodoWrite" && parentID == "" {
				var in struct {
					Todos json.RawMessage `json:"todos"`
				}
				_ = json.Unmarshal(blk.Input, &in)
				plan = in.Todos
			}
			if existing, ok := s.openTools[blk.ID]; ok {
				existing.InputSummary = summary
				existing.TouchedPaths = paths
				existing.Command = command
				existing.Plan = plan
			} else {
				s.openTools[blk.ID] = &claudeOpenTool{
					ItemID:       blk.ID,
					ToolCallID:   blk.ID,
					ToolName:     blk.Name,
					Kind:         kind,
					InputSummary: summary,
					TouchedPaths: paths,
					Command:      command,
					Plan:         plan,
					ParentID:     parentID,
					StartedAt:    time.Now(),
					OutlivesTurn: parentID != "" && !s.turnActive,
				}
			}
			s.stateMu.Unlock()

			s.emit(AgentEvent{
				Kind: EventToolCallUpdate,
				Raw:  append(json.RawMessage(nil), rawLine...),
				ToolCallUpdate: &ToolCallUpdateEvent{
					MessageID:    msgID,
					ItemID:       blk.ID,
					ToolCallID:   blk.ID,
					Kind:         kind,
					Phase:        protocol.TurnPhaseRunning,
					ToolName:     blk.Name,
					Title:        blk.Name,
					InputSummary: summary,
					InputJSON:    inputJSON,
					TouchedPaths: paths,
					ParentID:     parentID,
				},
			})
		}
	}

	if len(msg.Usage) > 0 {
		if meta, ok := parseClaudeUsageMeta(msg.Usage, 0); ok {
			if parentID != "" {
				meta = subagentUsage(meta)
			}
			s.mergeAndEmitUsageMeta(meta)
		}
	}
}

// settleTool ends a call for which no result comes.
func (s *claudeSession) settleTool(t *claudeOpenTool, phase protocol.TurnItemPhase) {
	s.emit(AgentEvent{
		Kind: EventToolCallUpdate,
		ToolCallUpdate: &ToolCallUpdateEvent{
			ItemID:     t.ItemID,
			ToolCallID: t.ToolCallID,
			Kind:       t.Kind,
			Phase:      phase,
			ToolName:   t.ToolName,
			Title:      t.ToolName,
			ParentID:   t.ParentID,
			DurationMs: time.Since(t.StartedAt).Milliseconds(),
		},
	})
}

// emitSubagentText tells what a subagent wrote or thought, if anything, as a
// step of the call that started it.
func (s *claudeSession) emitSubagentText(parentID, text, thinking string) bool {
	kind := protocol.TurnItemSubagentText
	if text == "" {
		kind, text = protocol.TurnItemSubagentThought, thinking
	}
	if strings.TrimSpace(text) == "" {
		return false
	}
	s.emit(AgentEvent{Kind: EventToolCallUpdate, ToolCallUpdate: &ToolCallUpdateEvent{
		ItemID:        "subtext_" + uuid.NewString(),
		ParentID:      parentID,
		Kind:          kind,
		Phase:         protocol.TurnPhaseDone,
		OutputPreview: strings.TrimSpace(text),
	}})
	return true
}

func (s *claudeSession) handleUser(rawMsg json.RawMessage, steerID, parentID string, rawLine []byte) {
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
			parentID = ot.ParentID
			if !blk.IsError {
				if ev, ok := planEvent(ot.Plan, nil); ok {
					s.emit(ev)
				}
			}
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
			errText = strings.TrimSpace(outputText)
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
				OutputPreview: strings.TrimSpace(outputText),
				TouchedPaths:  paths,
				DurationMs:    durationMs,
				Error:         errText,
				ParentID:      parentID,
			},
		})
	}
}

// claudeAsksUser is Nova's own tool that asks the user a question: to ask them first
// whether it may ask is one question too many. The config that Nova passes has
// its server under this name, and goes before the user's and the project's.
const claudeAsksUser = "mcp__nova__clarify_questions"

// handleControlCancel closes a question that the agent no longer waits for.
func (s *claudeSession) handleControlCancel(reqID string) {
	s.stateMu.Lock()
	pending, ok := s.pendingRequests[reqID]
	delete(s.pendingRequests, reqID)
	s.stateMu.Unlock()
	if ok {
		s.emit(canceledRequestEvent(pending.Request))
	}
}

func (s *claudeSession) handleControlRequest(reqID string, rawReq json.RawMessage, rawLine []byte) {
	if reqID == "" {
		reqID = "req_" + uuid.NewString()
	}
	var cr struct {
		Subtype               string             `json:"subtype"`
		ToolName              string             `json:"tool_name"`
		DisplayName           string             `json:"display_name"`
		ToolUseID             string             `json:"tool_use_id"`
		Input                 map[string]any     `json:"input"`
		Description           string             `json:"description"`
		Title                 string             `json:"title"`
		PermissionSuggestions []claudeSuggestion `json:"permission_suggestions"`
		Questions             []json.RawMessage  `json:"questions"`
		DecisionReason        string             `json:"decision_reason"`
		DecisionReasonType    string             `json:"decision_reason_type"`
		// Set for a check that also asks in bypassPermissions mode.
		SuppressAlwaysAllow bool `json:"suppress_always_allow_rule"`
	}
	_ = json.Unmarshal(rawReq, &cr)

	// Claude CLI blocks awaiting a control_response for every control_request.
	// Return an explicit error for unknown control subtypes so the session never stalls.
	switch cr.Subtype {
	case "", "can_use_tool", "ask_user_question", "clarify", "env_request":
	default:
		_ = s.writeJSON(map[string]any{
			"type": "control_response",
			"response": map[string]any{
				"subtype":    "error",
				"request_id": reqID,
				"error":      fmt.Sprintf("unsupported control request subtype: %s", cr.Subtype),
			},
		})
		return
	}

	// Nova answers for no other tool, not even one that the user always allows.
	// Claude Code knows of that itself, see allowTools. What it still asks then, it
	// asks because of a rule or a safety check, and doesn't always say so.
	if (cr.Subtype == "can_use_tool" || cr.Subtype == "") && !cr.SuppressAlwaysAllow {
		if cr.ToolName == claudeAsksUser && s.req.MCPConfigPath != "" {
			inp := cr.Input
			if inp == nil {
				inp = map[string]any{}
			}
			_ = s.writeJSON(map[string]any{
				"type": "control_response",
				"response": map[string]any{
					"subtype":    "success",
					"request_id": reqID,
					"response": map[string]any{
						"behavior":     "allow",
						"updatedInput": inp,
					},
				},
			})
			return
		}
	}

	kind := protocol.RequestKindPermission
	if cr.Subtype == "ask_user_question" || cr.Subtype == "clarify" || strings.EqualFold(cr.ToolName, protocol.ToolAskUser) {
		kind = protocol.RequestKindClarify
	} else if cr.Subtype == "env_request" {
		kind = protocol.RequestKindEnvRequest
	}

	displayName := strings.TrimSpace(cr.DisplayName)
	if displayName == "" {
		displayName = strings.TrimSpace(cr.ToolName)
	}

	title := strings.TrimSpace(cr.Title)
	desc := strings.TrimSpace(cr.Description)
	// What the call itself said can be an older plan than this one.
	planText := ""
	if strings.EqualFold(cr.ToolName, protocol.ToolExitPlan) {
		if planText = strings.TrimSpace(asString(cr.Input["plan"])); planText != "" {
			title, desc = "", planText
		}
		title = cmp.Or(title, "Approve plan")
		desc = cmp.Or(desc, "Claude wants to exit plan mode and start implementing.")
	} else if kind == protocol.RequestKindClarify {
		if title == "" {
			title = "Claude has a question"
		}
	} else if title == "" {
		if displayName != "" {
			title = fmt.Sprintf("Allow %s", displayName)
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
		Description: desc,
		ToolName:    cr.ToolName,
		Reason:      strings.TrimSpace(cr.DecisionReason),
		OnceOnly:    cr.SuppressAlwaysAllow || cr.DecisionReasonType == "rule" || planText != "", // The rule asks again anyway.
		RawInput:    planText != "",
		CreatedAt:   time.Now().UTC(),
	}

	rawQuestions := cr.Questions
	if cr.Input != nil {
		if cmdStr := asString(cr.Input["command"]); cmdStr != "" {
			rtReq.Command = cmdStr
		}
		if pathStr := asString(cr.Input["file_path"]); pathStr != "" {
			rtReq.TargetPath = pathStr
		} else if pathStr := asString(cr.Input["path"]); pathStr != "" {
			rtReq.TargetPath = pathStr
		} else if pathStr := asString(cr.Input["notebook_path"]); pathStr != "" {
			rtReq.TargetPath = pathStr
		}
		if rtReq.Description == "" {
			if d := strings.TrimSpace(asString(cr.Input["description"])); d != "" {
				rtReq.Description = d
			} else if kind == protocol.RequestKindPermission {
				summary := strings.TrimSpace(summarizeToolInput(cr.ToolName, cr.Input, ""))
				if summary != "" && summary != rtReq.Command && summary != rtReq.TargetPath {
					rtReq.Description = summary
				}
			}
		}
		// Extract AskUserQuestion questions when nested inside tool input.
		if len(rawQuestions) == 0 {
			if rawQs, ok := cr.Input["questions"]; ok {
				if qBytes, err := json.Marshal(rawQs); err == nil {
					_ = json.Unmarshal(qBytes, &rawQuestions)
				}
			}
		}
	}

	rtReq.Questions = parseClarifyQuestions(rawQuestions)
	if kind == protocol.RequestKindClarify && cr.Title == "" && len(rawQuestions) > 0 {
		var hdr struct {
			Header string `json:"header"`
			Title  string `json:"title"`
		}
		if json.Unmarshal(rawQuestions[0], &hdr) == nil {
			if h := strings.TrimSpace(hdr.Header); h != "" {
				rtReq.Title = h
			} else if t := strings.TrimSpace(hdr.Title); t != "" {
				rtReq.Title = t
			}
		}
	}

	s.stateMu.Lock()
	s.pendingRequests[reqID] = &claudePendingRequest{
		opened:                s.cards.revision,
		RequestID:             reqID,
		Subtype:               cr.Subtype,
		ToolName:              cr.ToolName,
		Input:                 cr.Input,
		PermissionSuggestions: cr.PermissionSuggestions,
		Request:               rtReq,
	}
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind:           EventRuntimeRequest,
		Raw:            append(json.RawMessage(nil), rawLine...),
		RuntimeRequest: &RuntimeRequestEvent{Request: rtReq, Edits: claudeFileEdits(cr.ToolName, cr.Input, s.req.Cwd)},
	})
}

func parseClarifyQuestions(rawQuestions []json.RawMessage) []protocol.ClarifyQuestion {
	if len(rawQuestions) == 0 {
		return nil
	}
	out := make([]protocol.ClarifyQuestion, 0, len(rawQuestions))
	for i, rawQ := range rawQuestions {
		var q struct {
			ID          string            `json:"id"`
			QuestionID  string            `json:"questionId"`
			Question    string            `json:"question"`
			Prompt      string            `json:"prompt"`
			Text        string            `json:"text"`
			Header      string            `json:"header"`
			MultiSelect bool              `json:"multiSelect"`
			MultiSnake  bool              `json:"multi_select"`
			IsOther     *bool             `json:"isOther"`
			IsSecret    bool              `json:"isSecret"`
			Options     []json.RawMessage `json:"options"`
		}
		if err := json.Unmarshal(rawQ, &q); err != nil {
			continue
		}
		qid := strings.TrimSpace(q.ID)
		if qid == "" {
			qid = strings.TrimSpace(q.QuestionID)
		}
		if qid == "" {
			qid = fmt.Sprintf("q_%d", i+1)
		}
		prompt := strings.TrimSpace(q.Prompt)
		if prompt == "" {
			prompt = strings.TrimSpace(q.Question)
		}
		if prompt == "" {
			prompt = strings.TrimSpace(q.Text)
		}
		allowOther := true
		if q.IsOther != nil {
			allowOther = *q.IsOther
		}
		cq := protocol.ClarifyQuestion{
			ID:          qid,
			Prompt:      prompt,
			MultiSelect: q.MultiSelect || q.MultiSnake,
			AllowOther:  allowOther,
			Secret:      q.IsSecret,
		}
		for j, rawOpt := range q.Options {
			var strOpt string
			if err := json.Unmarshal(rawOpt, &strOpt); err == nil {
				cq.Options = append(cq.Options, protocol.ClarifyOption{
					ID:    fmt.Sprintf("opt_%d", j+1),
					Label: strOpt,
				})
				continue
			}
			var objOpt struct {
				ID          string `json:"id"`
				Label       string `json:"label"`
				Value       string `json:"value"`
				Description string `json:"description"`
			}
			if err := json.Unmarshal(rawOpt, &objOpt); err != nil {
				continue
			}
			oid := strings.TrimSpace(objOpt.ID)
			if oid == "" {
				oid = fmt.Sprintf("opt_%d", j+1)
			}
			lbl := strings.TrimSpace(objOpt.Label)
			if lbl == "" {
				lbl = strings.TrimSpace(objOpt.Value)
			}
			cq.Options = append(cq.Options, protocol.ClarifyOption{
				ID:          oid,
				Label:       lbl,
				Description: strings.TrimSpace(objOpt.Description),
			})
		}
		out = append(out, cq)
	}
	return out
}

func (s *claudeSession) handleResult(subtype string, isError bool, resultText, errField string, costUSD float64, rawUsage json.RawMessage, rawLine []byte) {
	s.observeModelUsage(rawLine)
	// The CLI tells what the whole session has cost so far.
	s.stateMu.Lock()
	costUSD = s.cost.turn(ClaudeDriverID, s.providerSessionID, costUSD)
	s.stateMu.Unlock()
	defer func() {
		s.stateMu.Lock()
		s.usageDone = true
		s.cost.next()
		s.stateMu.Unlock()
	}()
	var finalUsage *protocol.TokenUsage
	if meta, ok := parseClaudeUsageMeta(rawUsage, costUSD); ok {
		if meta.PromptTokens > 0 {
			meta.PromptTokens = s.resultPromptTokens(rawUsage)
		}
		merged := s.mergeAndEmitUsageMeta(meta)
		finalUsage = &merged
	} else if costUSD > 0 {
		s.stateMu.Lock()
		s.beginUsageLocked()
		s.lastUsage.EstimatedCostUSD = costUSD
		u := s.lastUsage
		s.stateMu.Unlock()
		finalUsage = &u
		s.emit(AgentEvent{
			Kind:        EventUsageUpdate,
			UsageUpdate: &UsageUpdateEvent{Usage: u},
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

	s.stateMu.Lock()
	if s.turnCommand != "" && s.turnsReported {
		s.resultSkipped = true
		s.stateMu.Unlock()
		s.setOpenBlock(false)
		return // Of another turn; ours has not started.
	}
	runID := s.activeRunID
	turnID := s.activeTurnID
	msgID := s.activeMessageID
	s.activeRunID = ""
	s.activeTurnID = ""
	s.turnActive = false
	s.lastSettledOutcome = outcome
	if outcome == "settled" {
		s.lastSettledRunID = runID
	} else {
		s.lastSettledRunID = ""
	}
	openTools := s.openTools
	s.openTools = make(map[string]*claudeOpenTool)
	if outcome == "settled" && len(s.tasks) > 0 {
		for id, t := range openTools {
			if t.ParentID != "" {
				t.OutlivesTurn = true
				s.openTools[id] = t
				delete(openTools, id)
			}
		}
	}
	commands := make(map[string]bool, len(s.queuedCommands))
	for cmdID := range s.queuedCommands {
		commands[s.steerCommands[cmdID]] = true
		delete(s.queuedCommands, cmdID)
	}
	s.stateMu.Unlock()

	// Steers the CLI reported "queued" but not yet "started" (and still
	// unacked) run after this result as the CLI's next turn.
	var queuedSteers []string
	if len(commands) > 0 {
		for _, st := range s.ctrl.PendingSteers() {
			if commands[st.ID] {
				queuedSteers = append(queuedSteers, st.ID)
			}
		}
	}

	// Settle any remaining open tool calls at turn boundary.
	phase := protocol.TurnPhaseDone
	if isError || subtype == "interrupted" {
		phase = protocol.TurnPhaseFailed
	}
	for _, t := range openTools {
		s.settleTool(t, phase)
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

			QueuedSteerIDs: queuedSteers,
		},
	})
	s.ctrl.EndTurn()
	// The turn may have latched the "auto" window or run /autocompact,
	// which reports no prompt tokens.
	s.probeContextUsage()
	if s.adapter != nil {
		s.adapter.rateLimits.probeAfterTurn(s)
	}
}

func (s *claudeSession) clock() time.Time {
	if s.adapter != nil && s.adapter.cfg.Now != nil {
		return s.adapter.cfg.Now()
	}
	return time.Now()
}

// canonicalClaudeModel folds a model ID for comparison, dropping the [1m]
// context suffix the CLI accepts on --model but omits from modelUsage keys.
func canonicalClaudeModel(id string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(id)), "[1m]")
}

// observeModelUsage records the main model's context window from a result's
// modelUsage map. The map also lists subagent models, so only the entry
// matching the session's model counts; a lone entry is the main model when
// the session's model is unknown or an alias.
func (s *claudeSession) observeModelUsage(rawLine []byte) {
	var frame struct {
		ModelUsage map[string]struct {
			ContextWindow int64 `json:"contextWindow"`
		} `json:"modelUsage"`
	}
	if json.Unmarshal(rawLine, &frame) != nil || len(frame.ModelUsage) == 0 {
		return
	}
	s.stateMu.Lock()
	model := s.model
	if model == "" {
		model = s.req.Model
	}
	model = normalizeWireModel(model)
	want := canonicalClaudeModel(model)
	mainKey := ""
	if want != "" && !isClaudeAlias(want) {
		if _, ok := frame.ModelUsage[model]; ok {
			mainKey = model
		} else {
			ids := make([]string, 0, len(frame.ModelUsage))
			for id := range frame.ModelUsage {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				if canonicalClaudeModel(id) == want {
					mainKey = id
					break
				}
			}
		}
	} else if len(frame.ModelUsage) == 1 {
		for id := range frame.ModelUsage {
			mainKey = id
		}
	}
	window := frame.ModelUsage[mainKey].ContextWindow
	if mainKey == "" || window <= 0 {
		s.stateMu.Unlock()
		return
	}
	s.contextWindow = window
	s.stateMu.Unlock()

	if s.adapter == nil {
		return
	}
	// Only the main model's window is kept: a subagent's modelUsage key
	// drops [1m] and may not match the ID it was launched with. Key drops
	// [1m] too, so file it under the session's own ID.
	key := mainKey
	if model != "" && !isClaudeAlias(model) {
		key = model
	}
	s.adapter.recordContextWindows(map[string]int64{key: window})
}

// resultPromptTokens returns the context size at the end of a turn. A
// result's top-level usage sums every API call in the turn, so it is far
// larger than the context; the last entry of usage.iterations is the final
// call's prompt. Without iterations the last assistant message's prompt
// tokens stand.
func (s *claudeSession) resultPromptTokens(rawUsage json.RawMessage) int64 {
	var u struct {
		Iterations []json.RawMessage `json:"iterations"`
	}
	if json.Unmarshal(rawUsage, &u) == nil && len(u.Iterations) > 0 {
		if meta, ok := parseClaudeUsageMeta(u.Iterations[len(u.Iterations)-1], 0); ok && meta.PromptTokens > 0 {
			return meta.PromptTokens
		}
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.lastPromptTokens
}

// subagentUsage drops the context size from a subagent's usage: its prompt
// is the subagent's own conversation, not this session's context.
func subagentUsage(meta claudeUsageMeta) claudeUsageMeta {
	meta.PromptTokens = 0
	return meta
}

// claudeWindowKey keys a model's context window. Unlike canonicalClaudeModel
// it keeps the [1m] suffix: a 1M variant and the plain model differ.
func claudeWindowKey(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}

// recordContextWindows stores learned windows and reports a change through
// onContextWindow.
func (a *ClaudeAdapter) recordContextWindows(windows map[string]int64) {
	a.mu.Lock()
	changed := a.storeContextWindowsLocked(windows)
	hook := a.onContextWindow
	a.mu.Unlock()
	if changed && hook != nil {
		hook()
	}
}

func (a *ClaudeAdapter) storeContextWindowsLocked(windows map[string]int64) bool {
	changed := false
	for id, w := range windows {
		key := claudeWindowKey(id)
		if key == "" || w <= 0 || a.contextWindows[key] == w {
			continue
		}
		if a.contextWindows == nil {
			a.contextWindows = make(map[string]int64)
		}
		a.contextWindows[key] = w
		changed = true
	}
	return changed
}

// SeedContextWindows restores windows persisted as ModelInfo.ContextWindow in
// the provider cache.
func (a *ClaudeAdapter) SeedContextWindows(models []protocol.ModelInfo) {
	windows := make(map[string]int64, len(models))
	for _, m := range models {
		windows[m.ID] = m.ContextWindow
	}
	a.mu.Lock()
	a.storeContextWindowsLocked(windows)
	a.mu.Unlock()
}

// SetContextWindowHook registers fn to run when a learned window changes.
func (a *ClaudeAdapter) SetContextWindowHook(fn func()) {
	a.mu.Lock()
	a.onContextWindow = fn
	a.mu.Unlock()
}

// knownContextWindow returns the window learned for modelID, else the
// discovered ModelInfo window, else 0.
func (a *ClaudeAdapter) knownContextWindow(modelID string) int64 {
	key := claudeWindowKey(modelID)
	if key == "" {
		return 0
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if w := a.contextWindows[key]; w > 0 {
		return w
	}
	for _, m := range a.cachedModels {
		if claudeWindowKey(m.ID) == key && m.ContextWindow > 0 {
			return m.ContextWindow
		}
	}
	return 0
}

// contextLimit returns the main model's context window: the one the CLI
// reported this session, else 1M for a [1m] model, else the adapter's known
// window. It returns 0 when the window is unknown rather than guess one.
func (s *claudeSession) contextLimit() int64 {
	s.stateMu.Lock()
	window := s.contextWindow
	model := s.model
	s.stateMu.Unlock()
	if window > 0 {
		return window
	}
	if model == "" {
		model = s.req.Model
	}
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(model)), "[1m]") {
		return 1_000_000
	}
	if s.adapter != nil {
		return s.adapter.knownContextWindow(model)
	}
	return 0
}

// beginUsageLocked starts a turn's usage at zero, also for one that the CLI
// begins by itself: a figure that is zero must not keep the turn before's.
func (s *claudeSession) beginUsageLocked() {
	if s.usageDone {
		s.lastUsage, s.usageDone = protocol.TokenUsage{}, false
	}
}

func (s *claudeSession) mergeAndEmitUsageMeta(meta claudeUsageMeta) protocol.TokenUsage {
	u := meta.Usage
	limit := s.contextLimit()
	s.stateMu.Lock()
	s.beginUsageLocked()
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

	var compactExpires time.Time
	var ctxUsage *protocol.ContextUsage
	if meta.PromptTokens > 0 {
		ttl := meta.CacheTTL
		if s.cache != nil {
			switch {
			case ttl > 0:
				s.cache.ttl = ttl
			case u.CacheReadTokens > 0:
				ttl = s.cache.ttl
			default:
				s.cache.ttl = 0
			}
		}
		if meta.PromptTokens != s.lastPromptTokens || (ttl > 0 && s.cacheExpires.IsZero()) {
			s.lastPromptTokens = meta.PromptTokens
			s.knownPromptTokens = meta.PromptTokens
			s.cacheExpires = time.Time{}
			if ttl > 0 {
				s.cacheExpires = s.clock().UTC().Round(0).Add(ttl)
			}
		}
		if s.cache != nil {
			compactExpires = s.cache.compactable(s.lastPromptTokens, s.cacheExpires)
		}
		ctxUsage = s.contextUsageLocked(limit)
	}
	s.stateMu.Unlock()

	s.emit(AgentEvent{
		Kind: EventUsageUpdate,
		UsageUpdate: &UsageUpdateEvent{
			Usage:        merged,
			ContextUsage: ctxUsage,
			CacheExpires: compactExpires,
		},
	})
	return merged
}

// contextUsageLocked reports lastPromptTokens against the context window
// limit and Claude Code's auto-compact threshold for the session's model.
// Callers hold stateMu.
func (s *claudeSession) contextUsageLocked(limit int64) *protocol.ContextUsage {
	return s.contextUsageForPromptLocked(s.lastPromptTokens, limit)
}

func (s *claudeSession) contextUsageForPromptLocked(prompt, limit int64) *protocol.ContextUsage {
	cu := &protocol.ContextUsage{UsedTokens: prompt}
	if limit > 0 {
		model := s.model
		if model == "" {
			model = s.req.Model
		}
		cu.LimitTokens = limit
		cu.PercentUsed = min(float64(prompt)/float64(limit)*100, 100)
		cu.CompactAtTokens = s.effectiveCompactAtLocked(limit, model)
		s.hasEmittedCompactAt, s.lastEmittedCompactAt = true, cu.CompactAtTokens
	}
	if len(s.liveSegments) > 0 {
		cu.Segments = slices.Clone(s.liveSegments)
	}
	s.lastEmittedSegments = slices.Clone(cu.Segments)
	return cu
}

// claudeCompactProblem says why Claude Code didn't compact. Of a compaction that it
// began by itself it only gives a code.
func claudeCompactProblem(why string) string {
	switch why = strings.TrimSpace(why); why {
	case "":
		return "Claude Code gives no reason"
	case "too_few_groups":
		return "The conversation has too few messages"
	}
	return why
}

// handleCompactBoundary drops the context size to the compacted prompt as
// soon as Claude Code reports a compaction, instead of at the next turn.
func (s *claudeSession) handleCompactBoundary(raw []byte) {
	var frame struct {
		ParentToolUseID string `json:"parent_tool_use_id"`
		Meta            struct {
			PreTokens  int64 `json:"pre_tokens"`
			PostTokens int64 `json:"post_tokens"`
		} `json:"compact_metadata"`
	}
	if json.Unmarshal(raw, &frame) != nil || frame.ParentToolUseID != "" {
		return
	}
	defer s.emit(AgentEvent{Kind: EventCompacted, Compacted: &CompactedEvent{Before: frame.Meta.PreTokens, After: frame.Meta.PostTokens}})
	if frame.Meta.PostTokens <= 0 {
		s.stateMu.Lock()
		s.liveSegments = nil
		s.stateMu.Unlock()
		s.probeContextUsage()
		return
	}
	limit := s.contextLimit()
	s.stateMu.Lock()
	s.lastPromptTokens = frame.Meta.PostTokens
	s.knownPromptTokens = frame.Meta.PostTokens
	// The breakdown describes the pre-compaction context; the probe below
	// fetches the new one.
	s.liveSegments = nil
	ctxUsage := s.contextUsageLocked(limit)
	compactExpires := s.cache.compactable(s.lastPromptTokens, s.cacheExpires)
	usage := s.lastUsage
	s.stateMu.Unlock()
	s.emit(AgentEvent{
		Kind: EventUsageUpdate,
		UsageUpdate: &UsageUpdateEvent{
			Usage:        usage,
			ContextUsage: ctxUsage,
			CacheExpires: compactExpires,
		},
	})
	s.probeContextUsage()
}

// probeContextUsage asks Claude Code for its live auto-compact state without
// waiting; handleControlResponse applies the answer.
func (s *claudeSession) probeContextUsage() {
	s.stateMu.Lock()
	closed := s.closed
	s.stateMu.Unlock()
	if s.stdin == nil || closed {
		return
	}
	_ = s.writeJSON(map[string]any{
		"type":       "control_request",
		"request_id": "ctx_" + uuid.NewString(),
		"request":    map[string]any{"subtype": "get_context_usage", "detail": "summary"},
	})
}

// applyContextUsageResponse records a get_context_usage answer and emits a
// ContextUsage when it moves the auto-compact threshold or the category
// breakdown. An answer without isAutoCompactEnabled (an older CLI) leaves the
// settings estimate in place.
func (s *claudeSession) applyContextUsageResponse(body json.RawMessage) {
	var r struct {
		IsAutoCompactEnabled *bool                   `json:"isAutoCompactEnabled"`
		AutoCompactThreshold int64                   `json:"autoCompactThreshold"`
		AutoWindowAhead      int64                   `json:"autoWindowAhead"`
		TotalTokens          int64                   `json:"totalTokens"`
		Categories           []claudeContextCategory `json:"categories"`
		MessageBreakdown     *claudeMessageBreakdown `json:"messageBreakdown"`
		APIUsage             *struct {
			InputTokens              int64 `json:"input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		} `json:"apiUsage"`
	}
	if json.Unmarshal(body, &r) != nil || r.IsAutoCompactEnabled == nil {
		return
	}
	limit := s.contextLimit()
	s.stateMu.Lock()
	s.liveAutoCompact = claudeLiveAutoCompact{
		known:       true,
		enabled:     *r.IsAutoCompactEnabled,
		threshold:   r.AutoCompactThreshold,
		windowAhead: r.AutoWindowAhead,
	}
	if len(r.Categories) > 0 {
		s.liveSegments = parseClaudeContextSegments(r.Categories, r.MessageBreakdown)
	}
	// A resumed session knows no prompt size until its first turn, and
	// SendTurn clears lastPromptTokens before a zero-token command such as
	// /autocompact. Fall back to the answer's apiUsage or the session's last
	// known prompt size. Its maxTokens is the compaction window, not the
	// model's context window, so it is not read.
	if r.APIUsage != nil {
		if n := r.APIUsage.InputTokens + r.APIUsage.CacheCreationInputTokens + r.APIUsage.CacheReadInputTokens; n > 0 {
			s.knownPromptTokens = n
			if s.lastPromptTokens == 0 {
				s.lastPromptTokens = n
			}
		}
	}
	prompt := s.lastPromptTokens
	if prompt <= 0 {
		prompt = s.knownPromptTokens
	}
	if prompt <= 0 && r.TotalTokens > 0 && len(r.Categories) > 0 {
		prompt = r.TotalTokens
	}
	prevHas, prev, prevSegments := s.hasEmittedCompactAt, s.lastEmittedCompactAt, s.lastEmittedSegments
	if prompt <= 0 || limit <= 0 {
		s.stateMu.Unlock()
		return
	}
	cu := s.contextUsageForPromptLocked(prompt, limit)
	if prevHas && cu.CompactAtTokens == prev && slices.Equal(prevSegments, cu.Segments) {
		s.stateMu.Unlock()
		return
	}
	usage := s.lastUsage
	compactExpires := s.cache.compactable(s.lastPromptTokens, s.cacheExpires)
	s.stateMu.Unlock()
	s.emit(AgentEvent{
		Kind: EventUsageUpdate,
		UsageUpdate: &UsageUpdateEvent{
			Usage:        usage,
			ContextUsage: cu,
			CacheExpires: compactExpires,
		},
	})
}

// claudeContextCategory is one entry of a get_context_usage answer's
// categories.
type claudeContextCategory struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Tokens     int64  `json:"tokens"`
	Kind       string `json:"kind"` // "used" | "deferred" | "buffer" | "free"; empty on older CLIs
	IsDeferred bool   `json:"isDeferred"`
}

// claudeMessageBreakdown splits a get_context_usage answer's messages
// category.
type claudeMessageBreakdown struct {
	ToolCallTokens   int64 `json:"toolCallTokens"`
	ToolResultTokens int64 `json:"toolResultTokens"`
}

// claudeContextBuckets maps Claude Code category IDs and names to the
// display bucket they count toward.
var claudeContextBuckets = map[string]string{
	"system_prompt": "system_prompt", "System prompt": "system_prompt",
	"system_tools": "tools", "System tools": "tools",
	"mcp_tools": "tools", "MCP tools": "tools",
	"mcp_instructions": "tools", "MCP server instructions": "tools",
	"memory_files": "memory", "Memory files": "memory",
	"skills": "skills", "Skills": "skills",
	"custom_agents": "skills", "Custom agents": "skills",
	"messages": "messages", "Messages": "messages",
}

// parseClaudeContextSegments folds get_context_usage categories into the
// fixed display buckets, splitting tool calls and results out of messages.
// Deferred, buffer and free categories take no context and are dropped.
func parseClaudeContextSegments(categories []claudeContextCategory, mb *claudeMessageBreakdown) []protocol.ContextSegment {
	sums := map[string]int64{}
	var agents int64
	for _, c := range categories {
		if c.Tokens <= 0 || c.IsDeferred || !claudeCategoryUsed(c) {
			continue
		}
		bucket, ok := claudeContextBuckets[c.ID]
		if !ok {
			bucket, ok = claudeContextBuckets[c.Name]
		}
		if !ok {
			bucket = "other"
		}
		if c.ID == "custom_agents" || c.Name == "Custom agents" {
			agents += c.Tokens
		}
		sums[bucket] += c.Tokens
	}
	if mb != nil {
		calls := min(max(mb.ToolCallTokens+mb.ToolResultTokens, 0), sums["messages"])
		sums["tool_calls"] = calls
		sums["messages"] -= calls
	}
	skills := "Skills"
	if agents > 0 {
		skills = "Skills & subagents"
	}
	var out []protocol.ContextSegment
	for _, b := range []protocol.ContextSegment{
		{ID: "system_prompt", Label: "System prompt"},
		{ID: "tools", Label: "Tools"},
		{ID: "memory", Label: "Memory files"},
		{ID: "skills", Label: skills},
		{ID: "tool_calls", Label: "Tool calls & results"},
		{ID: "messages", Label: "Messages"},
		{ID: "other", Label: "Other"},
	} {
		if b.Tokens = sums[b.ID]; b.Tokens > 0 {
			out = append(out, b)
		}
	}
	return out
}

// claudeCategoryUsed reports whether a category occupies the context. Older
// CLIs send no kind, so their free, buffer and deferred entries are known by
// ID or name.
func claudeCategoryUsed(c claudeContextCategory) bool {
	switch c.Kind {
	case "used":
		return true
	case "":
		switch {
		case c.ID == "free_space", c.Name == "Free space",
			c.ID == "autocompact_buffer", c.Name == "Autocompact buffer",
			strings.HasSuffix(c.ID, "_deferred"), strings.HasSuffix(c.Name, "(deferred)"):
			return false
		}
		return true
	}
	return false
}

// effectiveCompactAtLocked returns Claude Code's live auto-compact threshold
// when a get_context_usage answer is known, else the settings estimate.
// Callers hold stateMu.
func (s *claudeSession) effectiveCompactAtLocked(limit int64, model string) int64 {
	live := s.liveAutoCompact
	if !live.known {
		return s.cache.compactAt(limit, model)
	}
	if !live.enabled {
		return 0
	}
	pct := 0.0
	if s.cache != nil {
		pct = s.cache.auto.pctOverride
	}
	t := live.threshold
	// Before turn 1 latches the "auto" window, the threshold still reflects
	// the full window; autoWindowAhead is the window the turn will latch.
	if live.windowAhead > 0 && pct == 0 {
		w := live.windowAhead
		if limit > 0 && w > limit {
			w = limit
		}
		ahead := max(w-claudeAutoCompactReserveTokens, 0)
		if t <= 0 || ahead < t {
			t = ahead
		}
	}
	if t <= 0 {
		return 0
	}
	if limit > 0 && t >= limit {
		t = max(limit-claudeAutoCompactReserveTokens, 0)
	}
	return applyClaudeAutoCompactPct(t, pct)
}

func (s *claudeSession) mergeAndEmitUsage(u protocol.TokenUsage) protocol.TokenUsage {
	return s.mergeAndEmitUsageMeta(claudeUsageMeta{Usage: u})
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

// SetRateLimitStore implements RateLimitReporter.
func (a *ClaudeAdapter) SetRateLimitStore(store *RateLimitStore) {
	a.rateLimits.setStore(store)
}

// ProbeRateLimits implements RateLimitProber. It sends `get_usage` over a
// live session's control channel; with none open and spawn set, it runs the
// short-lived discovery CLI, which asks for usage after `initialize`.
func (a *ClaudeAdapter) ProbeRateLimits(ctx context.Context, spawn bool) error {
	if ok, err := a.rateLimits.probeLive(ctx); ok {
		return err
	}
	if !spawn || a.rateLimits.store() == nil || a.usesLoginToken(nil) {
		return nil
	}
	bin, err := resolveBinary(a.cfg.BinaryPath, "claude")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, a.discoveryTimeout())
	defer cancel()
	_, _, _, err = a.discoverModelsLive(ctx, bin, true)
	return err
}

func claudeUsageRequest(requestID string) map[string]any {
	return map[string]any{
		"type":       "control_request",
		"request_id": requestID,
		"request": map[string]any{
			"subtype":        "get_usage",
			"skip_behaviors": true,
		},
	}
}

func claudeUsageFailed() RateLimitUpdate {
	return RateLimitUpdate{ProviderID: ClaudeDriverID, Probe: true, Unavailable: "Claude did not report usage."}
}

func (s *claudeSession) idleForProbe() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return !s.turnActive
}

func (s *claudeSession) pooled() bool { return s.req.Env[accountpool.ParentURLEnv] != "" }

// answersUsage: behind the account pool or with a login token, Claude Code says
// that the account has no limits, as it doesn't know better.
func (s *claudeSession) answersUsage() bool {
	return !s.pooled() && !s.adapter.usesLoginToken(s.req.Env)
}

// usesLoginToken reports whether the CLI's login is a token in the environment.
// Its usage comes only with the turns.
func (a *ClaudeAdapter) usesLoginToken(sessionEnv map[string]string) bool {
	set := func(key string) bool { return strings.TrimSpace(lookupEnvLayer(key, a.cfg.Env, sessionEnv)) != "" }
	return set("CLAUDE_CODE_OAUTH_TOKEN") && !set("ANTHROPIC_AUTH_TOKEN") && !set("ANTHROPIC_API_KEY")
}

// probeRateLimits sends `get_usage` on this session's control channel and
// waits for the matching control_response.
func (s *claudeSession) probeRateLimits(ctx context.Context) (RateLimitUpdate, error) {
	id := "usage_" + uuid.NewString()
	reply, err := s.controlRequest(ctx, id, claudeUsageRequest(id), nil)
	if err != nil {
		return RateLimitUpdate{}, err
	}
	u := claudeUsageFailed()
	if reply.Subtype == "success" && reply.Response != nil {
		u = parseClaudeUsageResponse(reply.Response)
	}
	u.AccountKey = s.accountKey()
	return u, nil
}

func (s *claudeSession) LowerPermission(ctx context.Context, mode protocol.PermissionMode) error {
	s.cards.wire.Lock()
	defer s.cards.wire.Unlock()
	if err := s.setMode(ctx, mode); err != nil {
		return ErrUnsupported
	}
	return nil
}

// setMode runs with cards.wire held, also when answering a plan. Check the
// matching reply on the reader before another status or tool request arrives.
func (s *claudeSession) setMode(ctx context.Context, access protocol.PermissionMode) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id := "mode_" + uuid.NewString()
	mode := claudePermissionMode(access)
	_, err := s.controlRequest(ctx, id, map[string]any{
		"type": "control_request", "request_id": id,
		"request": map[string]any{"subtype": "set_permission_mode", "mode": mode},
	}, func(reply claudeControlReply) error {
		s.stateMu.Lock()
		defer s.stateMu.Unlock()
		s.cards.revision++
		if ctx.Err() != nil {
			return ErrPlanAccess
		}
		// The switch can't revoke already granted session rules.
		if len(s.allowedTools) > 0 && mode != claudeFullAccess {
			return ErrPlanAccess
		}
		var got struct{ Mode string }
		if reply.Subtype != "success" || reply.Error != "" || json.Unmarshal(reply.Response, &got) != nil || got.Mode != mode && !(mode == "default" && got.Mode == "manual") {
			return ErrPlanAccess
		}
		if s.req.Access != nil && s.req.Access.Confirm(access).Stopping {
			return ErrPlanAccess
		}
		s.grantedMode, s.wantsFull = "", false
		return nil
	})
	if err != nil {
		s.req.Access.stop()
		return ErrPlanAccess
	}
	return nil
}

func (s *claudeSession) StopBackground(ctx context.Context, stopID string) error {
	s.stateMu.Lock()
	task := taskID(s.tasks, stopID)
	s.stateMu.Unlock()
	if task == "" {
		return nil
	}
	id := "stop_" + uuid.NewString()
	reply, err := s.controlRequest(ctx, id, map[string]any{
		"type": "control_request", "request_id": id,
		"request": map[string]string{"subtype": "stop_task", "task_id": task},
	}, nil)
	if err != nil {
		return err
	}
	if reply.Subtype != "success" {
		s.stateMu.Lock()
		ended := taskID(s.tasks, stopID) == ""
		s.stateMu.Unlock()
		if !ended {
			return fmt.Errorf("claude stop_task: %s", cmp.Or(reply.Error, "request failed"))
		}
	}
	return nil
}

func (s *claudeSession) controlRequest(ctx context.Context, id string, request any, check func(claudeControlReply) error) (claudeControlReply, error) {
	if err := ctx.Err(); err != nil {
		return claudeControlReply{}, err
	}
	ch := make(chan claudeControlReply, 1)
	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		return claudeControlReply{}, ErrSessionClosed
	}
	if s.controlWaiters == nil {
		s.controlWaiters = make(map[string]claudeControlWaiter)
	}
	s.controlWaiters[id] = claudeControlWaiter{ch: ch, check: check}
	s.stateMu.Unlock()
	defer func() {
		s.stateMu.Lock()
		delete(s.controlWaiters, id)
		s.stateMu.Unlock()
	}()
	if err := s.req.Access.write(ctx, s.stdin, func() error { return s.writeJSON(request) }); err != nil {
		return claudeControlReply{}, err
	}
	select {
	case reply, ok := <-ch:
		if !ok {
			return claudeControlReply{}, ErrSessionClosed
		}
		return reply, reply.err
	case <-ctx.Done():
		return claudeControlReply{}, ctx.Err()
	case <-s.done:
		return claudeControlReply{}, ErrSessionClosed
	}
}

// claudeLoginEnv are the variables that give Claude Code a login.
var claudeLoginEnv = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"}

// loginAccountKey identifies the account the CLI is signed in to. It is
// unknown when the environment supplies other credentials.
func (a *ClaudeAdapter) loginAccountKey(sessionEnv map[string]string) string {
	for _, key := range claudeLoginEnv {
		if strings.TrimSpace(lookupEnvLayer(key, a.cfg.Env, sessionEnv)) != "" {
			return ""
		}
	}
	path, _ := claudeConfigPaths(func(key string) string { return lookupEnvLayer(key, a.cfg.Env, sessionEnv) })
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return accountpool.ClaudeLoginKey(raw)
}

// LoginID implements LoginTeller.
func (a *ClaudeAdapter) LoginID(env map[string]string) string {
	if key := a.loginAccountKey(env); key != "" {
		return key
	}
	parts, given := []string{lookupEnvLayer("ANTHROPIC_BASE_URL", a.cfg.Env, env)}, false
	for _, key := range claudeLoginEnv {
		v := strings.TrimSpace(lookupEnvLayer(key, a.cfg.Env, env))
		parts, given = append(parts, v), given || v != ""
	}
	if !given {
		return ""
	}
	return loginHash(parts...)
}

func (a *ClaudeAdapter) loginKey() string { return a.loginAccountKey(nil) }

// accountKey identifies the account that answers this session's turns.
func (s *claudeSession) accountKey() string {
	if !s.pooled() {
		return s.adapter.loginAccountKey(s.req.Env)
	}
	s.stateMu.Lock()
	id := s.providerSessionID
	s.stateMu.Unlock()
	return s.adapter.rateLimits.store().pooledAccount(ClaudeDriverID, id)
}

func (s *claudeSession) failControlWaiters() {
	s.stateMu.Lock()
	waiters := s.controlWaiters
	s.controlWaiters = nil
	s.stateMu.Unlock()
	for _, waiter := range waiters {
		close(waiter.ch)
	}
}

// claudeSessionSettings are the settings of one session. Claude Code knows a
// skill to leave out by the name of its folder. more are other settings.
func claudeSessionSettings(fastMode bool, off []SkillOff, more map[string]any) string {
	settings := map[string]any{"fastMode": fastMode}
	maps.Copy(settings, more)
	if len(off) > 0 {
		skills := make(map[string]string, len(off))
		for _, sk := range off {
			skills[sk.Folder] = "off"
		}
		settings["skillOverrides"] = skills
	}
	raw, _ := json.Marshal(settings)
	return string(raw)
}

// allowTools adds to settings what the user always allows in this session. A rule
// that denies or asks beats that.
func allowTools(settings map[string]any, tools []string) {
	if len(tools) == 0 {
		return
	}
	rules, _ := settings["permissions"].(map[string]any)
	rules = maps.Clone(rules)
	if rules == nil {
		rules = make(map[string]any)
	}
	rules["allow"] = tools
	settings["permissions"] = rules
}

func ownerOnlyFile(pattern, text string) (path string, err error) {
	f, err := os.CreateTemp("", pattern) // For its owner only.
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// CompactSupport: Claude Code takes /compact with instructions.
func (a *ClaudeAdapter) CompactSupport() CompactSupport { return CompactSupport{Instructions: true} }
