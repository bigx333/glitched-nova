package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"glitched-nova/internal/protocol"
)

// AgentSettings are the user's choices on the hub that also hold for agents on
// its sandboxes. A sandbox asks for them whenever it starts an agent.
//
// They are a closed list of numbers, switches and fixed words. Nothing that can
// hold a secret, a path or a command may be added: no environment, hooks,
// permissions, MCP servers, providers or free text of a settings file. There
// are two exceptions. One is the text of NovaChoices, which the hub checks for
// secrets first. The other is Rules: what the user forbids has to hold on a sandbox
// too, and only the text of a rule says what that is.
//
// A part that is nil could not be read, or is from a hub that doesn't know it.
// The sandbox then keeps what it has.
type AgentSettings struct {
	Claude *ClaudeChoices `json:"claude,omitempty"`
	Codex  *CodexChoices  `json:"codex,omitempty"`
	Nova   *NovaChoices   `json:"nova,omitempty"`
	Rules  *ClaudeRules   `json:"claudeRules,omitempty"`
	// RulesUnknown says that Rules are not all that the user has: the hub couldn't
	// read a file, or this sandbox hasn't heard from it.
	RulesUnknown bool `json:"claudeRulesUnknown,omitempty"`
	// ReadAt is when the hub read them, by its own clock in nanoseconds. No two of
	// its answers have the same.
	ReadAt int64 `json:"readAt,omitempty"`
}

// NovaChoices are preferences of Nova itself, by their names there. One that is
// nil is up to the sandbox.
type NovaChoices struct {
	CompactBeforeExpire  *bool `json:"compactBeforeExpire,omitempty"`
	PromptSuggestions    *bool `json:"promptSuggestions,omitempty"`
	AutoResumeAfterLimit *bool `json:"autoResumeAfterLimit,omitempty"`
	WrittenTitles        *bool `json:"writtenTitles,omitempty"`
	// The user can keep these three on the hub, and it keeps one there that may
	// have a secret in it. A sandbox has them in memory only.
	GlobalInstructions *string `json:"globalInstructions,omitempty"`
	CaptainPrompt      *string `json:"captainPrompt,omitempty"`
	CrewPrompt         *string `json:"crewPrompt,omitempty"`
	// Old is set on a sandbox while its hub is away: the user may have changed these.
	Old bool `json:"-"`
}

// Over returns own with the hub's choices in place of its own.
func (n *NovaChoices) Over(own protocol.AppPreferences) protocol.AppPreferences {
	if n == nil {
		return own
	}
	own.CompactBeforeExpire = cmp.Or(n.CompactBeforeExpire, own.CompactBeforeExpire)
	own.PromptSuggestions = cmp.Or(n.PromptSuggestions, own.PromptSuggestions)
	own.AutoResumeAfterLimit = cmp.Or(n.AutoResumeAfterLimit, own.AutoResumeAfterLimit)
	own.WrittenTitles = cmp.Or(n.WrittenTitles, own.WrittenTitles)
	own.GlobalInstructions = *cmp.Or(n.GlobalInstructions, &own.GlobalInstructions)
	own.CaptainPrompt = *cmp.Or(n.CaptainPrompt, &own.CaptainPrompt)
	own.CrewPrompt = *cmp.Or(n.CrewPrompt, &own.CrewPrompt)
	return own
}

// ClaudeChoices are settings of Claude Code, by their names there.
type ClaudeChoices struct {
	AutoCompactWindow int64            `json:"autoCompactWindow,omitempty"`
	ModelWindows      map[string]int64 `json:"-"` // modelSettings.<model>.autoCompactWindow; 0 is "auto"
	// AskedWindows are those of ModelWindows that a sandbox asked for, in the order
	// of its question. The hub never sends a name that the user wrote.
	AskedWindows                []*int64 `json:"askedWindows,omitempty"`
	AutoCompactEnabled          *bool    `json:"autoCompactEnabled,omitempty"`
	IdleCompaction              *bool    `json:"idleCompaction,omitempty"`
	PrecomputeCompactionEnabled *bool    `json:"precomputeCompactionEnabled,omitempty"`
	AlwaysThinkingEnabled       *bool    `json:"alwaysThinkingEnabled,omitempty"`
	OutputStyle                 string   `json:"outputStyle,omitempty"`
}

// ClaudeRules are what the user's settings for Claude Code forbid, or have it ask
// for first. Rules that allow something stay on the hub.
type ClaudeRules struct {
	Deny         []string `json:"deny,omitempty"`
	Ask          []string `json:"ask,omitempty"`
	NoFullAccess bool     `json:"noFullAccess,omitempty"` // disableBypassPermissionsMode
}

// ruleException matches a rule that takes a path out of the ones before it. Only
// those about files know that: "Bash(! x)" is a command.
var ruleException = regexp.MustCompile(`^(Read|Edit|MultiEdit|Write|NotebookEdit|NotebookRead|Glob|Grep)\(\s*!`)

// and returns what r and more forbid together. An exception, as in "Read(!a.env)",
// would also lift the rules of the other one, so neither keeps its own.
func (r *ClaudeRules) and(more *ClaudeRules) *ClaudeRules {
	if r == nil || more == nil {
		return cmp.Or(r, more)
	}
	both := func(a, b []string) []string {
		if len(a) == 0 || len(b) == 0 {
			return append(slices.Clone(a), b...)
		}
		var out []string
		for _, rule := range slices.Concat(a, b) {
			if !ruleException.MatchString(rule) && !slices.Contains(out, rule) {
				out = append(out, rule)
			}
		}
		return out
	}
	return &ClaudeRules{Deny: both(r.Deny, more.Deny), Ask: both(r.Ask, more.Ask), NoFullAccess: r.NoFullAccess || more.NoFullAccess}
}

// CodexChoices are settings of Codex, by their names there. See codexChoiceOK.
type CodexChoices map[string]any

// Those that come with Claude Code. Any other is a file on the user's machine.
var claudeOutputStyles = []string{"default", "Proactive", "Concise", "Explanatory", "Learning"}

var modelDate = regexp.MustCompile(`-\d{8}$`)

func count(least, most int64) func(any) (any, bool) {
	return func(v any) (any, bool) {
		var n int64
		switch v := v.(type) {
		case int64: // from TOML
			n = v
		case float64: // from JSON
			if v != math.Trunc(v) || math.Abs(v) > 1<<53 {
				return nil, false
			}
			n = int64(v)
		default:
			return nil, false
		}
		return n, n >= least && n <= most
	}
}

func word(words ...string) func(any) (any, bool) {
	return func(v any) (any, bool) {
		s, ok := v.(string)
		return s, ok && slices.Contains(words, s)
	}
}

// codexChoiceOK checks each setting of Codex that is passed on. Codex refuses to
// begin a conversation over a value that it doesn't know.
var codexChoiceOK = map[string]func(any) (any, bool){
	"model_auto_compact_token_limit":            count(1, 1<<40),
	"model_auto_compact_token_limit_scope":      word("total", "body_after_prefix"),
	"model_post_turn_compact_threshold_percent": count(0, 100),
	"model_context_window":                      count(1, 1<<40),
	"model_reasoning_summary":                   word("auto", "concise", "detailed", "none"),
	"model_verbosity":                           word("low", "medium", "high"),
	"tool_output_token_limit":                   count(1, 1<<40),
	"web_search":                                word("disabled", "cached", "indexed", "live"),
}

// checked returns what of a is on the list with a value that the CLIs accept.
// Both sides use it: the hub so that nothing else leaves it, the sandbox because
// one wrong value makes Claude Code drop all settings of a session.
func (a AgentSettings) checked() AgentSettings {
	if a.Claude != nil {
		c := *a.Claude
		if c.AutoCompactWindow < claudeMinAutoCompactWindow {
			c.AutoCompactWindow = 0
		}
		c.ModelWindows = nil
		for model, w := range a.Claude.ModelWindows {
			if w == 0 || w >= claudeMinAutoCompactWindow {
				if c.ModelWindows == nil {
					c.ModelWindows = make(map[string]int64)
				}
				c.ModelWindows[model] = w
			}
		}
		if !slices.Contains(claudeOutputStyles, c.OutputStyle) {
			c.OutputStyle = ""
		}
		a.Claude = &c
	}
	if a.Codex != nil {
		c := make(CodexChoices)
		for key, ok := range codexChoiceOK {
			if v, set := (*a.Codex)[key]; set {
				if v, valid := ok(v); valid {
					c[key] = v
				}
			}
		}
		a.Codex = &c
	}
	return a
}

// aliasWait is how long a start with an alias waits for Claude Code to say which
// models it has, if it never did on this machine. It leaves time to ask the hub.
const aliasWait = time.Second

// ModelsToAskFor are the names under which the hub may have settings for an agent
// that runs model: those of model, and of all models that Claude Code offers here,
// as subagents and aliases use them.
func (r *Registry) ModelsToAskFor(ctx context.Context, driverID, model string) []string {
	if driverID != ClaudeDriverID {
		return nil
	}
	model = canonicalClaudeModel(normalizeWireModel(model))
	known := r.knownModels(driverID)
	if isClaudeAlias(model) && !slices.ContainsFunc(known, func(m protocol.ModelInfo) bool { return claudeModelFamily(m.ID) == model }) {
		found := make(chan []protocol.ModelInfo, 1)
		go func() { // It goes on for the next turn.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
			defer cancel()
			models, _ := r.Models(ctx, driverID)
			found <- models
		}()
		select {
		case known = <-found:
		case <-time.After(aliasWait):
		case <-ctx.Done():
		}
	}
	names := claudeModelKeys(model)
	for _, m := range known {
		names = append(names, claudeModelKeys(m.ID)...)
	}
	return names
}

// knownModels are the models of driverID as far as known, also from before a
// restart. It never asks the CLI.
func (r *Registry) knownModels(driverID string) []protocol.ModelInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	models := r.probes[driverID].Models
	if c, ok := r.adapters[driverID].(cachedModelProvider); ok {
		live, _ := c.CachedModels()
		models = mergeModelsByID(live, models)
	}
	return slices.Clone(models)
}

// Answer is what the hub tells a sandbox that asks for models.
func (a AgentSettings) Answer(models []string) AgentSettings {
	if a.Claude != nil && len(a.Claude.ModelWindows) > 0 {
		c := *a.Claude
		c.AskedWindows = make([]*int64, len(models))
		for i, model := range models {
			if w, ok := c.ModelWindows[model]; ok {
				c.AskedWindows[i] = &w
			}
		}
		a.Claude = &c
	}
	return a
}

// Updated is a after the hub answered with news to a question for models.
func (a AgentSettings) Updated(news AgentSettings, models []string) AgentSettings {
	if news.Claude != nil {
		c := *news.Claude
		c.ModelWindows, c.AskedWindows = make(map[string]int64), nil
		for i, w := range news.Claude.AskedWindows {
			if w != nil && i < len(models) {
				c.ModelWindows[models[i]] = *w
			}
		}
		news.Claude = &c
	}
	news = news.checked()
	if news.Claude != nil {
		a.Claude = news.Claude
	}
	if news.Codex != nil {
		a.Codex = news.Codex
	}
	if n := news.Nova; n != nil {
		if a.Nova != nil && n.PromptSuggestions == nil { // An older hub knows only two of them.
			was := *a.Nova
			was.CompactBeforeExpire = cmp.Or(n.CompactBeforeExpire, was.CompactBeforeExpire)
			was.WrittenTitles = cmp.Or(n.WrittenTitles, was.WrittenTitles)
			n = &was
		}
		a.Nova = n
	}
	switch {
	case news.RulesUnknown: // Nobody knows whether those from before still hold.
		a.RulesUnknown = a.RulesUnknown || a.Rules == nil
		a.Rules = a.Rules.and(news.Rules)
	case news.Rules != nil:
		a.Rules, a.RulesUnknown = news.Rules, false
	case a.Rules == nil: // An older hub, which has none to send.
		a.RulesUnknown = false
	}
	a.ReadAt = news.ReadAt
	return a
}

// Signature tells whether an agent of driverID was started with these settings.
func (a AgentSettings) Signature(driverID string) string {
	var part any
	switch {
	case driverID == ClaudeDriverID && (a.Claude != nil || a.Rules != nil):
		part = a.claudeSettings("")
	case driverID == CodexDriverID && a.Codex != nil:
		part = a.Codex
	default:
		return ""
	}
	raw, _ := json.Marshal(part)
	return string(raw)
}

// ReadAgentSettings reads the user's choices for Claude Code and Codex on this
// machine. A settings file that can't be read makes its part nil.
func ReadAgentSettings(getenv func(string) string) AgentSettings {
	a := AgentSettings{Claude: readClaudeChoices(getenv), Codex: readCodexChoices(getenv)}
	a.Rules, a.RulesUnknown = readClaudeRules(getenv)
	return a.checked()
}

// claudeManagedDir has the settings that whoever manages a computer sets there.
var claudeManagedDir = map[string]string{"linux": "/etc/claude-code", "darwin": "/Library/Application Support/ClaudeCode"}[runtime.GOOS]

// readClaudeRules reads the user's rules and those of whoever manages this machine.
// unread says that there may be more.
func readClaudeRules(getenv func(string) string) (rules *ClaudeRules, unread bool) {
	rules = &ClaudeRules{}
	_, dir := claudeConfigPaths(getenv)
	files := []string{filepath.Join(dir, "settings.json"), filepath.Join(dir, "settings.local.json")}
	if claudeManagedDir != "" {
		files = append(files, filepath.Join(claudeManagedDir, "managed-settings.json"))
		more := filepath.Join(claudeManagedDir, "managed-settings.d")
		entries, err := os.ReadDir(more)
		unread = err != nil && !errors.Is(err, fs.ErrNotExist)
		for _, f := range entries {
			if name := f.Name(); strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
				files = append(files, filepath.Join(more, name))
			}
		}
	}
	for _, path := range files {
		set, err := readJSONObject(path)
		if err != nil {
			unread = unread || !errors.Is(err, fs.ErrNotExist)
			continue
		}
		permissions, _ := set["permissions"].(map[string]any)
		list := func(key string) (out []string) {
			all, _ := permissions[key].([]any)
			for _, v := range all {
				if rule, ok := v.(string); ok && rule != "" {
					out = append(out, rule)
				}
			}
			return out
		}
		rules = rules.and(&ClaudeRules{Deny: list("deny"), Ask: list("ask"), NoFullAccess: permissions["disableBypassPermissionsMode"] == "disable"})
	}
	return rules, unread
}

func readClaudeChoices(getenv func(string) string) *ClaudeChoices {
	var c ClaudeChoices
	globalPath, dir := claudeConfigPaths(getenv)
	window, off := any(getenv("CLAUDE_CODE_AUTO_COMPACT_WINDOW")), getenv("DISABLE_AUTO_COMPACT")
	for i, path := range []string{globalPath, filepath.Join(dir, "settings.json")} {
		set, err := readJSONObject(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil
		}
		choose(&c.AutoCompactEnabled, set, "autoCompactEnabled")
		choose(&c.IdleCompaction, set, "idleCompaction")
		if i == 0 {
			continue // The rest is only kept in settings.json.
		}
		choose(&c.PrecomputeCompactionEnabled, set, "precomputeCompactionEnabled")
		choose(&c.AlwaysThinkingEnabled, set, "alwaysThinkingEnabled")
		c.OutputStyle, _ = set["outputStyle"].(string)
		c.AutoCompactWindow, c.ModelWindows = claudeWindows(set)
		env, _ := set["env"].(map[string]any)
		if v, ok := env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; ok {
			window = v
		}
		if v, ok := env["DISABLE_AUTO_COMPACT"]; ok {
			off = fmt.Sprint(v)
		}
	}
	// Two variables say the same as a setting. Only what they mean is passed on.
	if w, isAuto, ok := parseClaudeAutoCompactWindow(window); ok && !isAuto {
		c.AutoCompactWindow, c.ModelWindows = w, nil
	}
	if envSwitchOn(off) {
		c.AutoCompactEnabled = new(bool)
	}
	return &c
}

func readJSONObject(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var set map[string]any
	return set, json.Unmarshal(raw, &set)
}

func choose(to **bool, set map[string]any, key string) {
	if v, ok := set[key].(bool); ok {
		*to = &v
	}
}

// claudeWindows are the auto-compact windows that a settings file sets, for all
// models and by model. One of 0 is none and "auto". Like Claude Code, it ignores
// text such as "400k" there, and what is below the least.
func claudeWindows(set map[string]any) (window int64, models map[string]int64) {
	valid := count(claudeMinAutoCompactWindow, 1<<40)
	if w, ok := valid(set["autoCompactWindow"]); ok {
		window = w.(int64)
	}
	byModel, _ := set["modelSettings"].(map[string]any)
	for model, v := range byModel {
		one, _ := v.(map[string]any)
		w, ok := valid(one["autoCompactWindow"])
		if one["autoCompactWindow"] == "auto" {
			w, ok = int64(0), true
		}
		if ok {
			if models == nil {
				models = make(map[string]int64)
			}
			models[canonicalClaudeModel(model)] = w.(int64)
		}
	}
	return window, models
}

func readCodexChoices(getenv func(string) string) *CodexChoices {
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	dir := strings.TrimSpace(getenv("CODEX_HOME"))
	if dir == "" {
		dir = filepath.Join(home, ".codex")
	} else if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(home, rest)
	}
	c := make(CodexChoices)
	raw, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if errors.Is(err, fs.ErrNotExist) {
		return &c
	}
	if err != nil || toml.Unmarshal(raw, &c) != nil {
		return nil
	}
	return &c
}

// claudeProjectFiles are the settings files that Claude Code reads for a session
// in workspace, from lowest to highest precedence. In a worktree, the user's own
// one is that of the main checkout.
func claudeProjectFiles(workspace string) []string {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return nil
	}
	const local = "settings.local.json"
	files := []string{filepath.Join(workspace, ".claude", "settings.json"), filepath.Join(workspace, ".claude", local)}
	home, _ := os.UserHomeDir()
	if root := mainCheckout(workspace); root != "" && root != home && root != filepath.Clean(workspace) {
		files = append(files, filepath.Join(root, ".claude", local))
	}
	return files
}

func mainCheckout(dir string) string {
	for dir = filepath.Clean(dir); ; dir = filepath.Dir(dir) {
		at := filepath.Join(dir, ".git")
		if info, err := os.Stat(at); err == nil {
			if info.IsDir() {
				return dir
			}
			raw, _ := os.ReadFile(at)
			gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
			if ok && filepath.Base(filepath.Dir(gitDir)) == "worktrees" {
				if !filepath.IsAbs(gitDir) {
					gitDir = filepath.Join(dir, gitDir)
				}
				if common := filepath.Dir(filepath.Dir(gitDir)); filepath.Base(common) == ".git" {
					return filepath.Dir(common)
				}
			}
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// claudeSettings are the --settings that make a hold in workspace. Claude Code adds
// the rules to those in its files, where nothing lifts them.
func (a AgentSettings) claudeSettings(workspace string) map[string]any {
	out := claudeHubSettings(a.Claude, workspace)
	rules := make(map[string]any)
	if r := a.Rules; r != nil {
		if len(r.Deny) > 0 {
			rules["deny"] = r.Deny
		}
		if len(r.Ask) > 0 {
			rules["ask"] = r.Ask
		}
		if r.NoFullAccess {
			rules["disableBypassPermissionsMode"] = "disable"
		}
	}
	if len(rules) > 0 {
		out["permissions"] = rules
	}
	return out
}

// claudeHubSettings are the --settings that make c hold in workspace. Those beat
// a project's own files, so what the project sets is left out.
func claudeHubSettings(c *ClaudeChoices, workspace string) map[string]any {
	out := make(map[string]any)
	if c == nil {
		return out
	}
	for key, v := range map[string]*bool{
		"autoCompactEnabled": c.AutoCompactEnabled, "idleCompaction": c.IdleCompaction,
		"precomputeCompactionEnabled": c.PrecomputeCompactionEnabled, "alwaysThinkingEnabled": c.AlwaysThinkingEnabled,
	} {
		if v != nil {
			out[key] = *v
		}
	}
	if c.OutputStyle != "" {
		out["outputStyle"] = c.OutputStyle
	}
	window, models := c.AutoCompactWindow, maps.Clone(c.ModelWindows)
	for _, path := range claudeProjectFiles(workspace) {
		set, err := readJSONObject(path)
		if err != nil {
			continue
		}
		for key := range out {
			if set[key] != nil {
				delete(out, key)
			}
		}
		projectWindow, projectModels := claudeWindows(set)
		if projectWindow > 0 { // It is for every model.
			window, models = 0, nil
		}
		for model, w := range projectModels {
			project := map[string]bool{model: true}
			maps.DeleteFunc(models, func(m string, _ int64) bool {
				// "opus" is one of them, and only Claude Code knows which.
				if _, same := lookupClaudeModel(project, m); same {
					return true
				}
				return modelDate.ReplaceAllString(m, "") == modelDate.ReplaceAllString(model, "")
			})
			if window > 0 || len(models) > 0 { // Those would beat the project's.
				if models == nil {
					models = make(map[string]int64)
				}
				models[model] = w
			}
		}
	}
	if window > 0 {
		out["autoCompactWindow"] = window
	}
	if len(models) > 0 {
		byModel := make(map[string]any, len(models))
		for model, w := range models {
			if w > 0 {
				byModel[model] = map[string]any{"autoCompactWindow": w}
			} else {
				byModel[model] = map[string]any{"autoCompactWindow": "auto"}
			}
		}
		out["modelSettings"] = byModel
	}
	return out
}
