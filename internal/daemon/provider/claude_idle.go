package provider

import (
	"encoding/json"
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
)

// claudeCacheState tracks a Claude Code subprocess's prompt cache lifetime and
// the user's idle compaction settings read from Claude's settings files & env.
type claudeCacheState struct {
	idle    bool          // Claude CLI settings leave idle compaction enabled
	min     int64         // minimum prompt tokens before idle compaction applies
	ttl     time.Duration // active cache TTL from the last request that wrote cache
	limited *atomic.Bool  // shared per-adapter flag when account nears rate limit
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
//   1. ~/.claude.json (or $CLAUDE_CONFIG_DIR/.claude.json)
//   2. ~/.claude/settings.json (or $CLAUDE_CONFIG_DIR/settings.json)
//   3. <workspace>/.claude/settings.json
//   4. <workspace>/.claude/settings.local.json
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
		}
		if json.Unmarshal(b, &s) != nil {
			continue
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
		raw := strings.TrimSpace(env[k])
		v, _ := strconv.ParseBool(raw)
		return v || raw == "1"
	}

	st := claudeCacheState{
		idle: idle && auto && !on("DISABLE_AUTO_COMPACT") && !on("DISABLE_COMPACT"),
		min:  claudeDefaultIdleCompactMinTokens,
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
