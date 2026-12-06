package provider

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	claudeDefaultIdleCompactMinTokens = 200_000
	claudeFloorIdleCompactMinTokens   = 100_000

	// Claude Code auto-compacts at its effective window minus this reserve,
	// and clamps a configured window up to claudeMinAutoCompactWindow
	// (measured on Claude Code 2.1.337).
	claudeAutoCompactReserveTokens = 33_000
	claudeMinAutoCompactWindow     = 100_000
)

// claudeAutoCompactOverride is one configured auto-compact window. set with
// window 0 is "auto": the model's own context window.
type claudeAutoCompactOverride struct {
	set    bool
	window int64
}

type claudeAutoCompactLayer struct {
	defaultWindow int64
	modelWindows  map[string]claudeAutoCompactOverride
}

// claudeAutoCompactPolicy is Claude Code's auto-compact configuration. The
// zero value leaves auto-compact on at the model's context window.
type claudeAutoCompactPolicy struct {
	disabled  bool
	envWindow int64                     // CLAUDE_CODE_AUTO_COMPACT_WINDOW
	argWindow claudeAutoCompactOverride // --autocompact
	layers    []claudeAutoCompactLayer  // settings files from lowest to highest precedence
}

// threshold returns the prompt size at which Claude Code auto-compacts a
// model with context window limit, or 0 when it never does. The env var
// beats --autocompact, which beats settings files from highest to lowest
// precedence (modelSettings beating top-level autoCompactWindow within a file).
func (p *claudeAutoCompactPolicy) threshold(limit int64, model string) int64 {
	if p.disabled || limit <= 0 {
		return 0
	}
	effective := limit
	switch {
	case p.envWindow > 0:
		effective = p.envWindow
	case p.argWindow.set:
		if p.argWindow.window > 0 {
			effective = p.argWindow.window
		}
	default:
		key := canonicalClaudeModel(model)
		for i := len(p.layers) - 1; i >= 0; i-- {
			layer := p.layers[i]
			if o, ok := layer.modelWindows[key]; ok && o.set {
				if o.window > 0 {
					effective = o.window
				}
				break
			}
			if layer.defaultWindow > 0 {
				effective = layer.defaultWindow
				break
			}
		}
	}
	return max(min(effective, limit)-claudeAutoCompactReserveTokens, 0)
}

// parseClaudeAutoCompactWindow parses an autoCompactWindow setting, env value
// or --autocompact argument: "auto", or a token count such as 400000, "400k"
// or "1m", clamped up to claudeMinAutoCompactWindow. ok is false for a value
// Claude Code ignores.
func parseClaudeAutoCompactWindow(raw any) (window int64, isAuto, ok bool) {
	var n float64
	switch v := raw.(type) {
	case float64:
		n = v
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false, false
		}
		n = f
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		if s == "auto" {
			return 0, true, true
		}
		mult := 1.0
		switch {
		case strings.HasSuffix(s, "k"):
			mult, s = 1_000, strings.TrimSuffix(s, "k")
		case strings.HasSuffix(s, "m"):
			mult, s = 1_000_000, strings.TrimSuffix(s, "m")
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false, false
		}
		n = f * mult
	default:
		return 0, false, false
	}
	if !(n > 0) || n > math.MaxInt64/2 {
		return 0, false, false
	}
	return max(claudeMinAutoCompactWindow, int64(n)), false, true
}

// claudeCacheState tracks a Claude Code subprocess's prompt cache lifetime and
// the user's idle compaction settings read from Claude's settings files & env.
type claudeCacheState struct {
	idle    bool          // Claude CLI settings leave idle compaction enabled
	min     int64         // minimum prompt tokens before idle compaction applies
	ttl     time.Duration // active cache TTL from the last request that wrote cache
	limited *atomic.Bool  // shared per-adapter flag when account nears rate limit
	auto    claudeAutoCompactPolicy
}

// compactAt returns the prompt size at which Claude Code auto-compacts, or
// 0 when it never does or the window is unknown.
func (c *claudeCacheState) compactAt(limit int64, model string) int64 {
	if c == nil {
		return (&claudeAutoCompactPolicy{}).threshold(limit, model)
	}
	return c.auto.threshold(limit, model)
}

// applyAutoCompactArgs records a --autocompact <val> or --autocompact=<val>
// CLI argument. A later argument wins, as on Claude Code's command line.
func (c *claudeCacheState) applyAutoCompactArgs(args []string) {
	for i, a := range args {
		var raw string
		switch {
		case a == "--autocompact" && i+1 < len(args):
			raw = args[i+1]
		case strings.HasPrefix(a, "--autocompact="):
			raw = strings.TrimPrefix(a, "--autocompact=")
		default:
			continue
		}
		if w, _, ok := parseClaudeAutoCompactWindow(raw); ok {
			c.auto.argWindow = claudeAutoCompactOverride{set: true, window: w}
		}
	}
}

// compactable returns expires only when the user's settings enable idle compaction,
// the account is not rate-limited, the active prompt cache is a 1-hour cache
// (refusing 5-minute caches), and used prompt tokens meet the threshold.
func (c *claudeCacheState) compactable(used int64, expires time.Time) time.Time {
	if c == nil || !c.idle || (c.limited != nil && c.limited.Load()) || c.ttl != time.Hour || used < c.min {
		return time.Time{}
	}
	return expires
}

// claudeIdleSettings reads Claude Code's idle compaction settings and token
// threshold in the same precedence order as Claude Code:
// OS environment + provider/session env overrides, then:
//  1. ~/.claude.json (or $CLAUDE_CONFIG_DIR/.claude.json)
//  2. ~/.claude/settings.json (or $CLAUDE_CONFIG_DIR/settings.json)
//  3. <workspace>/.claude/settings.json
//  4. <workspace>/.claude/settings.local.json
func claudeIdleSettings(workspace string, envLayers ...map[string]string) claudeCacheState {
	env := make(map[string]string)
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok && k != "" {
			env[k] = v
		}
	}
	for _, layer := range envLayers {
		for k, v := range layer {
			if k != "" {
				env[k] = v
			}
		}
	}

	home := strings.TrimSpace(env["HOME"])
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	dir := strings.TrimSpace(env["CLAUDE_CONFIG_DIR"])
	var global string
	if dir != "" {
		if strings.HasPrefix(dir, "~/") && home != "" {
			dir = filepath.Join(home, dir[2:])
		}
		global = filepath.Join(dir, ".claude.json")
	} else {
		dir = filepath.Join(home, ".claude")
		global = filepath.Join(home, ".claude.json")
	}

	paths := []string{
		global,
		filepath.Join(dir, "settings.json"),
	}
	if ws := strings.TrimSpace(workspace); ws != "" {
		paths = append(paths,
			filepath.Join(ws, ".claude", "settings.json"),
			filepath.Join(ws, ".claude", "settings.local.json"),
		)
	}

	idle, auto := true, true
	policy := claudeAutoCompactPolicy{}
	for _, p := range paths {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var s struct {
			IdleCompaction     *bool             `json:"idleCompaction"`
			AutoCompactEnabled *bool             `json:"autoCompactEnabled"`
			Env                map[string]string `json:"env"`
			AutoCompactWindow  any               `json:"autoCompactWindow"`
			ModelSettings      map[string]struct {
				AutoCompactWindow any `json:"autoCompactWindow"`
			} `json:"modelSettings"`
		}
		if json.Unmarshal(b, &s) != nil {
			continue
		}
		var layer claudeAutoCompactLayer
		if w, isAuto, ok := parseClaudeAutoCompactWindow(s.AutoCompactWindow); ok && !isAuto {
			layer.defaultWindow = w
		}
		for model, ms := range s.ModelSettings {
			if w, _, ok := parseClaudeAutoCompactWindow(ms.AutoCompactWindow); ok {
				if layer.modelWindows == nil {
					layer.modelWindows = make(map[string]claudeAutoCompactOverride)
				}
				layer.modelWindows[canonicalClaudeModel(model)] = claudeAutoCompactOverride{set: true, window: w}
			}
		}
		if layer.defaultWindow > 0 || len(layer.modelWindows) > 0 {
			policy.layers = append(policy.layers, layer)
		}
		if s.IdleCompaction != nil {
			idle = *s.IdleCompaction
		}
		if s.AutoCompactEnabled != nil {
			auto = *s.AutoCompactEnabled
		}
		for k, v := range s.Env {
			env[k] = v
		}
	}

	on := func(k string) bool {
		switch strings.ToLower(strings.TrimSpace(env[k])) {
		case "1", "t", "true", "yes", "on":
			return true
		}
		return false
	}

	policy.disabled = !auto || on("DISABLE_AUTO_COMPACT") || on("DISABLE_COMPACT")
	if w, isAuto, ok := parseClaudeAutoCompactWindow(env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]); ok && !isAuto {
		policy.envWindow = w
	}
	st := claudeCacheState{
		idle: idle && !policy.disabled,
		min:  claudeDefaultIdleCompactMinTokens,
		auto: policy,
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(env["CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS"]), 10, 64); err == nil {
		st.min = max(claudeFloorIdleCompactMinTokens, n)
	}
	return st
}

type claudeCacheCreation struct {
	Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
}

func (c *claudeCacheCreation) ttl() time.Duration {
	if c == nil {
		return 0
	}
	switch {
	case c.Ephemeral1h > 0 && c.Ephemeral1h >= c.Ephemeral5m:
		return time.Hour
	case c.Ephemeral5m > 0:
		return 5 * time.Minute
	default:
		return 0
	}
}

type claudeUsageMeta struct {
	Usage        protocol.TokenUsage
	PromptTokens int64
	CacheTTL     time.Duration
}

// parseClaudeUsageMeta parses Claude stream-json usage objects including nested
// cache_creation.{ephemeral_1h_input_tokens, ephemeral_5m_input_tokens}.
func parseClaudeUsageMeta(raw json.RawMessage, costUSD float64) (claudeUsageMeta, bool) {
	if len(raw) == 0 {
		return claudeUsageMeta{}, false
	}
	var u struct {
		InputTokens              int64                `json:"input_tokens"`
		OutputTokens             int64                `json:"output_tokens"`
		CacheReadInputTokens     int64                `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64                `json:"cache_creation_input_tokens"`
		CacheCreation            *claudeCacheCreation `json:"cache_creation"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return claudeUsageMeta{}, false
	}
	prompt := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	total := prompt + u.OutputTokens
	if total == 0 && costUSD == 0 {
		return claudeUsageMeta{}, false
	}
	return claudeUsageMeta{
		Usage: protocol.TokenUsage{
			InputTokens:      u.InputTokens,
			OutputTokens:     u.OutputTokens,
			CacheReadTokens:  u.CacheReadInputTokens,
			CacheWriteTokens: u.CacheCreationInputTokens,
			TotalTokens:      total,
			EstimatedCostUSD: costUSD,
		},
		PromptTokens: prompt,
		CacheTTL:     u.CacheCreation.ttl(),
	}, true
}
