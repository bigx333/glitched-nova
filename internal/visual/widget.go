package visual

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// WidgetSpec is a frameless declarative native UI specification rendered by Nova.
type WidgetSpec struct {
	Version int            `json:"version,omitempty"`
	State   map[string]any `json:"state,omitempty"`
	Root    Node           `json:"root"`
}

// NodeType discriminates declarative widget nodes.
type NodeType string

const (
	// Layout
	NodeColumn  NodeType = "column"
	NodeRow     NodeType = "row"
	NodeGrid    NodeType = "grid"
	NodeSection NodeType = "section"
	NodeDivider NodeType = "divider"
	NodeSpacer  NodeType = "spacer"

	// Display
	NodeText     NodeType = "text"
	NodeBadge    NodeType = "badge"
	NodeCallout  NodeType = "callout"
	NodeStat     NodeType = "stat"
	NodeProgress NodeType = "progress"
	NodeCode     NodeType = "code"
	NodeKV       NodeType = "kv"

	// Data
	NodeTable NodeType = "table"
	NodeChart NodeType = "chart"

	// Interactive
	NodeTabs   NodeType = "tabs"
	NodeToggle NodeType = "toggle"
	NodeSlider NodeType = "slider"
	NodeSelect NodeType = "select"
	NodeButton NodeType = "button"
)

// Condition evaluates visibility or inclusion against a widget state key.
type Condition struct {
	StateKey  string   `json:"stateKey"`
	Equals    any      `json:"equals,omitempty"`
	NotEquals any      `json:"notEquals,omitempty"`
	GT        *float64 `json:"gt,omitempty"`
	LT        *float64 `json:"lt,omitempty"`
	Truthy    *bool    `json:"truthy,omitempty"`
}

// ScaleExpr computes a reactive numeric value (`state[StateKey]*Multiply + Add`)
// for stat and progress nodes. A zero Multiply defaults to 1.
type ScaleExpr struct {
	StateKey string  `json:"stateKey"`
	Multiply float64 `json:"multiply,omitempty"`
	Add      float64 `json:"add,omitempty"`
	Decimals int     `json:"decimals,omitempty"`
	Prefix   string  `json:"prefix,omitempty"`
	Suffix   string  `json:"suffix,omitempty"`
}

// ActionType identifies a widget button action.
type ActionType string

const (
	ActionSet        ActionType = "set"
	ActionSendPrompt ActionType = "send_prompt"
	ActionOpenFile   ActionType = "open_file"
	ActionOpenURL    ActionType = "open_url"
	ActionCopy       ActionType = "copy"
)

// Action defines what happens when a user activates a widget button.
type Action struct {
	Type     ActionType `json:"type"`
	StateKey string     `json:"stateKey,omitempty"`
	Value    any        `json:"value,omitempty"`
	Prompt   string     `json:"prompt,omitempty"`
	Path     string     `json:"path,omitempty"`
	Line     int        `json:"line,omitempty"`
	URL      string     `json:"url,omitempty"`
	Text     string     `json:"text,omitempty"`
	Confirm  bool       `json:"confirm,omitempty"`
}

// KVItem is a single key-value entry in a NodeKV display.
type KVItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Tone  string `json:"tone,omitempty"`
	Mono  bool   `json:"mono,omitempty"`
}

// TableColumn defines a column schema for NodeTable.
type TableColumn struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Align    string `json:"align,omitempty"`
	Numeric  bool   `json:"numeric,omitempty"`
	Sortable bool   `json:"sortable,omitempty"`
}

// ChartSeries defines one plotted data series inside a NodeChart.
type ChartSeries struct {
	Name        string     `json:"name"`
	Values      []float64  `json:"values"`
	Tone        string     `json:"tone,omitempty"`
	VisibleWhen *Condition `json:"visibleWhen,omitempty"`
}

// Option is a labeled selectable choice for NodeTabs and NodeSelect.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Node is one element in a declarative WidgetSpec tree.
type Node struct {
	// Common
	Type    NodeType   `json:"type"`
	Key     string     `json:"key,omitempty"`
	When    *Condition `json:"when,omitempty"`
	Tone    string     `json:"tone,omitempty"`
	Gap     int        `json:"gap,omitempty"`
	Grow    int        `json:"grow,omitempty"`
	Align   string     `json:"align,omitempty"`
	Justify string     `json:"justify,omitempty"`
	Wrap    bool       `json:"wrap,omitempty"`

	// Layout
	Columns  int    `json:"columns,omitempty"`
	Title    string `json:"title,omitempty"`
	Subtitle string `json:"subtitle,omitempty"`
	Children []Node `json:"children,omitempty"`

	// Text / Badge / Callout / Code
	Text     string `json:"text,omitempty"`
	Size     string `json:"size,omitempty"`
	Weight   string `json:"weight,omitempty"`
	Mono     bool   `json:"mono,omitempty"`
	Language string `json:"language,omitempty"`

	// Stat & Progress
	Label     string     `json:"label,omitempty"`
	Value     string     `json:"value,omitempty"`
	Delta     string     `json:"delta,omitempty"`
	DeltaTone string     `json:"deltaTone,omitempty"`
	Expr      *ScaleExpr `json:"expr,omitempty"`
	Sparkline []float64  `json:"sparkline,omitempty"`
	Percent   float64    `json:"percent,omitempty"`
	Max       float64    `json:"max,omitempty"`

	// KV
	Items []KVItem `json:"items,omitempty"`

	// Table
	TableColumns   []TableColumn    `json:"tableColumns,omitempty"`
	Rows           []map[string]any `json:"rows,omitempty"`
	FilterStateKey string           `json:"filterStateKey,omitempty"`
	SortStateKey   string           `json:"sortStateKey,omitempty"`

	// Chart
	ChartKind  string        `json:"chartKind,omitempty"`
	Categories []string      `json:"categories,omitempty"`
	Series     []ChartSeries `json:"series,omitempty"`
	Unit       string        `json:"unit,omitempty"`
	Prefix     string        `json:"prefix,omitempty"`
	Decimals   int           `json:"decimals,omitempty"`
	ShowLegend *bool         `json:"showLegend,omitempty"`
	Height     int           `json:"height,omitempty"`

	// Controls
	StateKey string   `json:"stateKey,omitempty"`
	Options  []Option `json:"options,omitempty"`
	Min      float64  `json:"min,omitempty"`
	Step     float64  `json:"step,omitempty"`
	Action   *Action  `json:"action,omitempty"`
	Icon     string   `json:"icon,omitempty"`
}

// EvalCondition evaluates cond against state. A nil condition always evaluates
// to true. When multiple predicates are set on cond, all must hold.
func EvalCondition(cond *Condition, state map[string]any) bool {
	if cond == nil {
		return true
	}
	val, exists := state[cond.StateKey]
	hasPred := cond.Equals != nil || cond.NotEquals != nil || cond.GT != nil || cond.LT != nil || cond.Truthy != nil
	if !hasPred {
		return exists && isTruthy(val)
	}
	if cond.Equals != nil {
		if !exists || !stateValuesEqual(val, cond.Equals) {
			return false
		}
	}
	if cond.NotEquals != nil {
		if exists && stateValuesEqual(val, cond.NotEquals) {
			return false
		}
	}
	if cond.GT != nil {
		n, ok := toFiniteFloat(val)
		if !exists || !ok || !(n > *cond.GT) {
			return false
		}
	}
	if cond.LT != nil {
		n, ok := toFiniteFloat(val)
		if !exists || !ok || !(n < *cond.LT) {
			return false
		}
	}
	if cond.Truthy != nil {
		if isTruthy(val) != *cond.Truthy {
			return false
		}
	}
	return true
}

// EvalScaleExpr evaluates expr against a numeric state entry. A zero Multiply
// acts as 1 so callers can format a state value without repeating multiply: 1.
func EvalScaleExpr(expr *ScaleExpr, state map[string]any) (float64, string, bool) {
	if expr == nil || expr.StateKey == "" {
		return 0, "", false
	}
	raw, exists := state[expr.StateKey]
	if !exists {
		return 0, "", false
	}
	base, ok := toFiniteFloat(raw)
	if !ok {
		return 0, "", false
	}
	mult := expr.Multiply
	if mult == 0 {
		mult = 1
	}
	res := base*mult + expr.Add
	if math.IsNaN(res) || math.IsInf(res, 0) {
		return 0, "", false
	}
	if res == 0 {
		res = 0
	}
	decimals := expr.Decimals
	if decimals < 0 {
		decimals = 0
	}
	if decimals > 6 {
		decimals = 6
	}
	formatted := expr.Prefix + strconv.FormatFloat(res, 'f', decimals, 64) + expr.Suffix
	return res, formatted, true
}

// InterpolateText replaces {{key}} placeholders with formatted values from state
// in a single linear pass without recursive expansion.
func InterpolateText(tmpl string, state map[string]any) string {
	if !strings.Contains(tmpl, "{{") || len(state) == 0 {
		return tmpl
	}
	var out strings.Builder
	out.Grow(len(tmpl))
	scanTemplateTokens(tmpl, func(literal string) {
		out.WriteString(literal)
	}, func(rawToken, key string) {
		if val, ok := state[key]; ok {
			out.WriteString(formatStateValue(val))
		} else {
			out.WriteString(rawToken)
		}
	})
	return out.String()
}

func scanTemplateTokens(s string, onLiteral func(string), onKey func(rawToken, key string)) {
	i := 0
	n := len(s)
	for i < n {
		relOpen := strings.Index(s[i:], "{{")
		if relOpen < 0 {
			onLiteral(s[i:])
			return
		}
		open := i + relOpen
		if open > i {
			onLiteral(s[i:open])
		}
		rest := s[open+2:]
		relClose := strings.Index(rest, "}}")
		if relClose < 0 {
			onLiteral(s[open:])
			return
		}
		inner := rest[:relClose]
		if nested := strings.Index(inner, "{{"); nested >= 0 {
			onLiteral(s[open : open+2+nested])
			i = open + 2 + nested
			continue
		}
		if strings.ContainsAny(inner, "\r\n") {
			onLiteral(s[open : open+2])
			i = open + 2
			continue
		}
		key := strings.TrimSpace(inner)
		tokenEnd := open + 2 + relClose + 2
		if key == "" {
			onLiteral(s[open:tokenEnd])
		} else {
			onKey(s[open:tokenEnd], key)
		}
		i = tokenEnd
	}
}

func extractTemplateKeys(s string) []string {
	if !strings.Contains(s, "{{") {
		return nil
	}
	var keys []string
	scanTemplateTokens(s, func(string) {}, func(_, key string) {
		keys = append(keys, key)
	})
	return keys
}

func toFiniteFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return n, true
	case float32:
		f := float64(n)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	default:
		return 0, false
	}
}

func isTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	default:
		if n, ok := toFiniteFloat(v); ok {
			return n != 0
		}
		return false
	}
}

func stateValuesEqual(a, b any) bool {
	if na, okA := toFiniteFloat(a); okA {
		if nb, okB := toFiniteFloat(b); okB {
			return na == nb
		}
		return false
	}
	switch va := a.(type) {
	case string:
		vb, ok := b.(string)
		return ok && va == vb
	case bool:
		vb, ok := b.(bool)
		return ok && va == vb
	default:
		return false
	}
}

func formatStateValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	default:
		if n, ok := toFiniteFloat(v); ok {
			if n == 0 {
				return "0"
			}
			if math.Trunc(n) == n && math.Abs(n) < 1e15 {
				return strconv.FormatInt(int64(n), 10)
			}
			return strconv.FormatFloat(n, 'f', -1, 64)
		}
		return fmt.Sprint(v)
	}
}
