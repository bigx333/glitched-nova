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

	// Claude Code auto-compacts at its effective window minus an output
	// reserve and a buffer, and clamps a configured window up to
	// claudeMinAutoCompactWindow (measured on Claude Code 2.1.337).
	claudeAutoCompactOutputReserveTokens = 20_000
	claudeAutoCompactBufferTokens        = 13_000
	claudeAutoCompactReserveTokens       = claudeAutoCompactOutputReserveTokens + claudeAutoCompactBufferTokens
	claudeMinAutoCompactWindow           = 100_000

	// With telemetry off, Claude Code 2.1.339's "auto" window lowers a
	// long-context model to claudeLowerAutoDefaultWindow.
	claudeLowerAutoDefaultWindow = 400_000
	claudeLongContextMinWindow   = 1_000_000
)

// applyClaudeAutoCompactPct applies CLAUDE_AUTOCOMPACT_PCT_OVERRIDE: pct of
// the window less the output reserve, never above baseThreshold.
func applyClaudeAutoCompactPct(baseThreshold int64, pct float64) int64 {
	if baseThreshold <= 0 || !(pct > 0 && pct <= 100) {
		return baseThreshold
	}
	usable := baseThreshold + claudeAutoCompactBufferTokens
	scaled := int64(math.Floor(float64(usable) * pct / 100.0))
	return max(min(scaled, baseThreshold), 0)
}

// claudeAutoCompactOverride is one configured auto-compact window. set with
// window 0 is "auto".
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
	layers    []claudeAutoCompactLayer  // settings sources from lowest to highest precedence

	pctOverride       float64          // CLAUDE_AUTOCOMPACT_PCT_OVERRIDE, in (0, 100]
	clientDataWindows map[string]int64 // ~/.claude.json autoCompactWindowsCache
	blanketWindows    map[string]int64 // ~/.claude.json tengu_glimmering_blanket.windows
	telemetryDisabled bool             // DISABLE_TELEMETRY
}

// threshold returns the prompt size at which Claude Code auto-compacts a
// model with context window limit, or 0 when it never does.
func (p *claudeAutoCompactPolicy) threshold(limit int64, model string) int64 {
	if p.disabled || limit <= 0 {
		return 0
	}
	base := max(min(p.window(limit, model), limit)-claudeAutoCompactReserveTokens, 0)
	return applyClaudeAutoCompactPct(base, p.pctOverride)
}

// window returns the configured auto-compact window. The env var beats
// --autocompact, which beats settings sources from highest to lowest
// precedence (modelSettings beating top-level autoCompactWindow within one).
func (p *claudeAutoCompactPolicy) window(limit int64, model string) int64 {
	switch {
	case p.envWindow > 0:
		return p.envWindow
	case p.argWindow.set:
		if p.argWindow.window > 0 {
			return p.argWindow.window
		}
		return p.autoDefaultWindow(limit, model)
	}
	for i := len(p.layers) - 1; i >= 0; i-- {
		layer := p.layers[i]
		if o, ok := lookupClaudeModel(layer.modelWindows, model); ok {
			if o.window > 0 {
				return o.window
			}
			return p.autoDefaultWindow(limit, model)
		}
		if layer.defaultWindow > 0 {
			return layer.defaultWindow
		}
	}
	return p.autoDefaultWindow(limit, model)
}

// autoDefaultWindow is the window "auto" resolves to: the CLI's cached
// per-model window, else the feature-flag window (or 400k for a long-context
// model with telemetry off) unless a percentage override is set, else limit.
func (p *claudeAutoCompactPolicy) autoDefaultWindow(limit int64, model string) int64 {
	if w, ok := lookupClaudeModel(p.clientDataWindows, model); ok {
		return w
	}
	if p.pctOverride == 0 {
		if w, ok := lookupClaudeModel(p.blanketWindows, model); ok {
			return w
		}
		if w, ok := p.blanketWindows["default"]; ok {
			return w
		}
		if p.telemetryDisabled && limit >= claudeLongContextMinWindow {
			return claudeLowerAutoDefaultWindow
		}
	}
	return limit
}

// claudeModelKeys lists the keys a per-model setting may use for model, most
// specific first: the canonical ID, the ID without a -YYYYMMDD suffix, and
// the family alias.
func claudeModelKeys(model string) []string {
	id := canonicalClaudeModel(model)
	if id == "" {
		return nil
	}
	keys := []string{id}
	if i := strings.LastIndexByte(id, '-'); i > 0 && len(id)-i-1 == 8 {
		if _, err := strconv.ParseUint(id[i+1:], 10, 64); err == nil {
			id = id[:i]
			keys = append(keys, id)
		}
	}
	for _, family := range []string{"opus", "sonnet", "haiku", "fable"} {
		if strings.HasPrefix(id, "claude-"+family+"-") {
			keys = append(keys, family)
			break
		}
	}
	return keys
}

func lookupClaudeModel[V any](m map[string]V, model string) (V, bool) {
	for _, k := range claudeModelKeys(model) {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	var zero V
	return zero, false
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

// parseClaudeModelWindows keeps the entries of a model -> window map that
// are token counts of at least claudeMinAutoCompactWindow, keyed by
// canonical model ID.
func parseClaudeModelWindows(raw any) map[string]int64 {
	m, _ := raw.(map[string]any)
	var out map[string]int64
	for model, v := range m {
		n, ok := v.(float64)
		if !ok || n < claudeMinAutoCompactWindow || n > math.MaxInt64/2 {
			continue
		}
		if out == nil {
			out = make(map[string]int64)
		}
		out[canonicalClaudeModel(model)] = int64(n)
	}
	return out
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

// compactable returns expires only when the user's settings enable idle compaction,
// the account is not rate-limited, the active prompt cache is a 1-hour cache
// (refusing 5-minute caches), and used prompt tokens meet the threshold.
func (c *claudeCacheState) compactable(used int64, expires time.Time) time.Time {
	if c == nil || !c.idle || (c.limited != nil && c.limited.Load()) || c.ttl != time.Hour || used < c.min {
		return time.Time{}
	}
	return expires
}

type claudeBlanketFlag struct {
	Blanket *struct {
		Windows any `json:"windows"`
	} `json:"tengu_glimmering_blanket"`
}

// claudeSettings is the subset of a Claude Code settings source read here.
type claudeSettings struct {
	IdleCompaction     *bool             `json:"idleCompaction"`
	AutoCompactEnabled *bool             `json:"autoCompactEnabled"`
	Env                map[string]string `json:"env"`
	AutoCompactWindow  any               `json:"autoCompactWindow"`
	ModelSettings      map[string]struct {
		AutoCompactWindow any `json:"autoCompactWindow"`
	} `json:"modelSettings"`

	// ~/.claude.json only.
	AutoCompactWindowsCache  any               `json:"autoCompactWindowsCache"`
	CachedFeatureFlags       claudeBlanketFlag `json:"cachedFeatureFlags"`
	CachedGrowthBookFeatures claudeBlanketFlag `json:"cachedGrowthBookFeatures"`
}

func (s *claudeSettings) layer() (claudeAutoCompactLayer, bool) {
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
	return layer, layer.defaultWindow > 0 || len(layer.modelWindows) > 0
}

func readClaudeSettings(path string) (claudeSettings, bool) {
	var s claudeSettings
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &s) != nil {
		return claudeSettings{}, false
	}
	return s, true
}

// claudeFlagSettings returns the --settings <json|path> sources in args, in
// order. A relative path resolves against workspace, the CLI's cwd.
func claudeFlagSettings(workspace string, args []string) []claudeSettings {
	var out []claudeSettings
	for i, a := range args {
		var raw string
		switch {
		case a == "--settings" && i+1 < len(args):
			raw = args[i+1]
		case strings.HasPrefix(a, "--settings="):
			raw = strings.TrimPrefix(a, "--settings=")
		default:
			continue
		}
		raw = strings.TrimSpace(raw)
		if strings.HasPrefix(raw, "{") {
			var s claudeSettings
			if json.Unmarshal([]byte(raw), &s) == nil {
				out = append(out, s)
			}
			continue
		}
		if raw != "" && !filepath.IsAbs(raw) && workspace != "" {
			raw = filepath.Join(workspace, raw)
		}
		if s, ok := readClaudeSettings(raw); ok {
			out = append(out, s)
		}
	}
	return out
}

// claudeConfigPaths returns Claude Code's global .claude.json and its
// configuration directory for an environment.
func claudeConfigPaths(getenv func(string) string) (global, dir string) {
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	dir = strings.TrimSpace(getenv("CLAUDE_CONFIG_DIR"))
	if dir == "" {
		return filepath.Join(home, ".claude.json"), filepath.Join(home, ".claude")
	}
	if strings.HasPrefix(dir, "~/") && home != "" {
		dir = filepath.Join(home, dir[2:])
	}
	return filepath.Join(dir, ".claude.json"), dir
}

// claudeIdleSettings reads Claude Code's idle and auto-compaction settings
// in the same precedence order as Claude Code: OS environment + provider and
// session env overrides, then:
//  1. ~/.claude.json (or $CLAUDE_CONFIG_DIR/.claude.json), which holds no
//     autoCompactWindow but does hold the CLI's cached per-model windows
//  2. ~/.claude/settings.json (or $CLAUDE_CONFIG_DIR/settings.json)
//  3. <workspace>/.claude/settings.json
//  4. <workspace>/.claude/settings.local.json
//  5. --settings <json|path> in args
//
// and --autocompact <val> in args. A later argument wins, as on Claude
// Code's command line.
func claudeIdleSettings(workspace string, args []string, envLayers ...map[string]string) claudeCacheState {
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

	globalPath, dir := claudeConfigPaths(func(key string) string { return env[key] })

	idle, auto := true, true
	policy := claudeAutoCompactPolicy{}
	apply := func(s claudeSettings) {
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

	if global, ok := readClaudeSettings(globalPath); ok {
		apply(global)
		policy.clientDataWindows = parseClaudeModelWindows(global.AutoCompactWindowsCache)
		for _, f := range []claudeBlanketFlag{global.CachedFeatureFlags, global.CachedGrowthBookFeatures} {
			if f.Blanket != nil {
				if w := parseClaudeModelWindows(f.Blanket.Windows); len(w) > 0 {
					policy.blanketWindows = w
					break
				}
			}
		}
	}

	sources := []claudeSettings{}
	paths := []string{filepath.Join(dir, "settings.json")}
	if ws := strings.TrimSpace(workspace); ws != "" {
		paths = append(paths,
			filepath.Join(ws, ".claude", "settings.json"),
			filepath.Join(ws, ".claude", "settings.local.json"),
		)
	}
	for _, p := range paths {
		if s, ok := readClaudeSettings(p); ok {
			sources = append(sources, s)
		}
	}
	sources = append(sources, claudeFlagSettings(strings.TrimSpace(workspace), args)...)
	for _, s := range sources {
		if layer, ok := s.layer(); ok {
			policy.layers = append(policy.layers, layer)
		}
		apply(s)
	}

	on := func(k string) bool {
		switch strings.ToLower(strings.TrimSpace(env[k])) {
		case "1", "t", "true", "yes", "on":
			return true
		}
		return false
	}

	policy.disabled = !auto || on("DISABLE_AUTO_COMPACT") || on("DISABLE_COMPACT")
	policy.telemetryDisabled = on("DISABLE_TELEMETRY")
	if w, isAuto, ok := parseClaudeAutoCompactWindow(env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]); ok && !isAuto {
		policy.envWindow = w
	}
	if pct, err := strconv.ParseFloat(strings.TrimSpace(env["CLAUDE_AUTOCOMPACT_PCT_OVERRIDE"]), 64); err == nil && pct > 0 && pct <= 100 {
		policy.pctOverride = pct
	}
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
			policy.argWindow = claudeAutoCompactOverride{set: true, window: w}
		}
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
