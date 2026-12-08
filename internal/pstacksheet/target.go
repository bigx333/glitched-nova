package pstacksheet

import "strings"

type TargetKind int

const (
	// TargetModel is "<provider>/<model> key=value ...".
	TargetModel TargetKind = iota
	// TargetAlias is "inherit-parent" or "auto".
	TargetAlias
	// TargetRaw is text this package does not understand, kept verbatim.
	TargetRaw
)

type Option struct {
	Key   string
	Value string
}

// Target is one entry on a role line. Alias is set for TargetAlias, Provider,
// Model, and Options for TargetModel, and Raw for TargetRaw.
type Target struct {
	Kind     TargetKind
	Alias    string
	Provider string
	Model    string
	Options  []Option
	Raw      string
}

var targetAliases = []string{"inherit-parent", "auto"}

// effortOptionKeys are the option IDs that carry a reasoning level.
var effortOptionKeys = []string{"effort", "reasoningEffort", "thought_level", "thinking_level"}

// ParseTarget parses one role entry. Input it cannot read fully becomes a
// TargetRaw so that Format writes it back unchanged.
func ParseTarget(raw string) Target {
	s := strings.TrimSpace(raw)
	for _, alias := range targetAliases {
		if strings.EqualFold(s, alias) {
			return Target{Kind: TargetAlias, Alias: alias}
		}
	}
	rawTarget := Target{Kind: TargetRaw, Raw: s}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return rawTarget
	}
	provider, model, ok := strings.Cut(fields[0], "/")
	if !ok || provider == "" || model == "" {
		return rawTarget
	}
	t := Target{Kind: TargetModel, Provider: provider, Model: model}
	for _, field := range fields[1:] {
		key, value, ok := strings.Cut(field, "=")
		if !ok || key == "" || value == "" {
			return rawTarget
		}
		t.Options = append(t.Options, Option{Key: key, Value: value})
	}
	return t
}

func isEffortKey(key string) bool {
	for _, k := range effortOptionKeys {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// Effort returns the target's reasoning level, or "" when it sets none.
func (t Target) Effort() string {
	for _, o := range t.Options {
		if isEffortKey(o.Key) {
			return o.Value
		}
	}
	return ""
}

// SetEffort sets the reasoning level of a TargetModel, keeping the option's
// position. An empty level removes it. Antigravity's legacy thinking_level
// becomes thought_level. Aliases and raw targets are left alone.
func (t *Target) SetEffort(level string) {
	if t.Kind != TargetModel {
		return
	}
	canonical := EffortOptionKey(t.Provider)
	opts := make([]Option, 0, len(t.Options)+1)
	set := false
	for _, o := range t.Options {
		if !isEffortKey(o.Key) {
			opts = append(opts, o)
			continue
		}
		if set || level == "" {
			continue
		}
		key := o.Key
		if canonical == "thought_level" && strings.EqualFold(key, "thinking_level") {
			key = canonical
		}
		opts = append(opts, Option{Key: key, Value: level})
		set = true
	}
	if !set && level != "" {
		opts = append(opts, Option{Key: canonical, Value: level})
	}
	t.Options = opts
}

func (t Target) Format() string {
	switch t.Kind {
	case TargetAlias:
		return t.Alias
	case TargetRaw:
		return t.Raw
	}
	var sb strings.Builder
	sb.WriteString(t.Provider)
	sb.WriteByte('/')
	sb.WriteString(t.Model)
	for _, o := range t.Options {
		sb.WriteByte(' ')
		sb.WriteString(o.Key)
		sb.WriteByte('=')
		sb.WriteString(o.Value)
	}
	return sb.String()
}

func cloneTarget(t Target) Target {
	t.Options = append([]Option(nil), t.Options...)
	return t
}
