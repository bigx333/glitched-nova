package pstacksheet

import "strings"

const defaultDefaultsVersion = "3"

type SessionHookMode int

const (
	SessionHookUnset SessionHookMode = iota
	SessionHookOn
	SessionHookOff
)

type RoleAssignment struct {
	Role    string
	Targets []Target
}

// Sheet is a parsed models.md. Canonical roles keep their CanonicalRoles key.
// Custom roles keep the name the file gave them.
type Sheet struct {
	DefaultsVersion string
	Budget          Budget
	// BudgetRaw is the "# budget:" value as written, such as "medium (high)".
	BudgetRaw      string
	SessionHook    SessionHookMode
	Roles          []RoleAssignment
	HeaderComments []string
}

type lineKind int

const (
	lineBlank lineKind = iota
	lineSessionHook
	lineDefaults
	lineBudget
	lineComment
	lineRole
	// lineOther is plain text with no "role:" shape. Nothing reads it.
	lineOther
)

// sheetLine is one trimmed models.md line. key and value hold the parts
// around the first ":" for role, header, and session hook lines.
type sheetLine struct {
	kind  lineKind
	text  string
	key   string
	value string
}

func sheetLines(content string) []sheetLine {
	var lines []sheetLine
	for raw := range strings.SplitSeq(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		lines = append(lines, classifyLine(strings.TrimSpace(raw)))
	}
	return lines
}

var headerPrefixes = []struct {
	prefix string
	kind   lineKind
}{
	{"# defaults:", lineDefaults},
	{"# budget:", lineBudget},
}

func classifyLine(line string) sheetLine {
	if line == "" {
		return sheetLine{kind: lineBlank}
	}
	directive := strings.TrimSpace(strings.TrimPrefix(line, "#"))
	if key, value, ok := strings.Cut(directive, ":"); ok && strings.EqualFold(strings.TrimSpace(key), "session hook") {
		return sheetLine{kind: lineSessionHook, text: line, value: strings.TrimSpace(value)}
	}
	lower := strings.ToLower(line)
	for _, h := range headerPrefixes {
		if strings.HasPrefix(lower, h.prefix) {
			return sheetLine{kind: h.kind, text: line, value: strings.TrimSpace(line[len(h.prefix):])}
		}
	}
	if strings.HasPrefix(line, "#") {
		return sheetLine{kind: lineComment, text: line}
	}
	if key, value, ok := strings.Cut(line, ":"); ok {
		return sheetLine{kind: lineRole, text: line, key: strings.TrimSpace(key), value: strings.TrimSpace(value)}
	}
	return sheetLine{kind: lineOther, text: line}
}

// ActivePromptLines reports whether models.md turns the session hook off, and
// returns the "# defaults:", "# budget:", and role lines that go into the
// system prompt.
func ActivePromptLines(content string) (hookDisabled bool, activeLines []string) {
	for _, l := range sheetLines(content) {
		switch l.kind {
		case lineSessionHook:
			if strings.EqualFold(l.value, "off") {
				hookDisabled = true
			}
		case lineDefaults, lineBudget, lineRole:
			activeLines = append(activeLines, l.text)
		}
	}
	return hookDisabled, activeLines
}

func Parse(content string) Sheet {
	var s Sheet
	for _, l := range sheetLines(content) {
		switch l.kind {
		case lineSessionHook:
			switch strings.ToLower(l.value) {
			case "on":
				if s.SessionHook != SessionHookOff {
					s.SessionHook = SessionHookOn
				}
			case "off":
				s.SessionHook = SessionHookOff
			}
		case lineDefaults:
			s.DefaultsVersion = l.value
		case lineBudget:
			s.BudgetRaw = l.value
			s.Budget = BudgetUnset
			if fields := strings.Fields(l.value); len(fields) > 0 {
				s.Budget = parseBudget(fields[0])
			}
		case lineComment:
			s.HeaderComments = append(s.HeaderComments, l.text)
		case lineRole:
			if l.key != "" {
				s.SetRoleTargets(l.key, parseTargets(l.value))
			}
		}
	}
	return s
}

func parseTargets(value string) []Target {
	var targets []Target
	for item := range strings.SplitSeq(value, ",") {
		if strings.TrimSpace(item) != "" {
			targets = append(targets, ParseTarget(item))
		}
	}
	return targets
}

func (s Sheet) roleIndex(role string) int {
	name := canonicalRoleName(role)
	for i, a := range s.Roles {
		if strings.EqualFold(a.Role, name) {
			return i
		}
	}
	return -1
}

// RoleTargets returns a copy of the targets assigned to role.
func (s Sheet) RoleTargets(role string) []Target {
	i := s.roleIndex(role)
	if i < 0 {
		return nil
	}
	return cloneTargets(s.Roles[i].Targets)
}

// SetRoleTargets assigns targets to role in place, or appends a new
// assignment. Empty targets remove the role.
func (s *Sheet) SetRoleTargets(role string, targets []Target) {
	i := s.roleIndex(role)
	switch {
	case len(targets) == 0 && i >= 0:
		s.Roles = append(s.Roles[:i:i], s.Roles[i+1:]...)
	case len(targets) == 0:
	case i >= 0:
		s.Roles[i].Targets = cloneTargets(targets)
	default:
		s.Roles = append(s.Roles, RoleAssignment{Role: canonicalRoleName(role), Targets: cloneTargets(targets)})
	}
}

// CustomRoles returns copies of the assignments whose role is not canonical,
// in sheet order.
func (s *Sheet) CustomRoles() []RoleAssignment {
	var custom []RoleAssignment
	for _, a := range s.Roles {
		if _, ok := LookupRole(a.Role); !ok {
			custom = append(custom, RoleAssignment{Role: a.Role, Targets: cloneTargets(a.Targets)})
		}
	}
	return custom
}

// ApplyBudget records b in the header and sets every model target's effort to
// its role's level under b.
func (s *Sheet) ApplyBudget(b Budget) {
	s.ApplyBudgetWith(b, nil)
}

// ApplyBudgetWith records b in the header and sets every model target's effort
// to its role's level under b, passing each (provider, want) through clamp when
// non-nil so callers can fit each provider's supported effort levels.
func (s *Sheet) ApplyBudgetWith(b Budget, clamp func(provider, want string) string) {
	s.Budget = b
	s.BudgetRaw = BudgetHeaderValue(b)
	for i := range s.Roles {
		want := TargetEffortForRole(s.Roles[i].Role, b)
		for j := range s.Roles[i].Targets {
			t := &s.Roles[i].Targets[j]
			if t.Kind != TargetModel {
				continue
			}
			effort := want
			if clamp != nil {
				effort = clamp(t.Provider, want)
			}
			t.SetEffort(effort)
		}
	}
}

// Format writes the sheet as models.md: comments, headers, canonical roles in
// registry order, custom roles in sheet order, then the session hook.
func (s Sheet) Format() string {
	var sb strings.Builder
	line := func(parts ...string) {
		for _, p := range parts {
			sb.WriteString(p)
		}
		sb.WriteByte('\n')
	}
	for _, c := range s.HeaderComments {
		line(c)
	}
	defaults := s.DefaultsVersion
	if defaults == "" {
		defaults = defaultDefaultsVersion
	}
	line("# defaults: ", defaults)
	if budget := s.BudgetRaw; budget != "" || s.Budget != BudgetUnset {
		if budget == "" {
			budget = BudgetHeaderValue(s.Budget)
		}
		line("# budget: ", budget)
	}
	writeRole := func(a RoleAssignment) {
		if len(a.Targets) == 0 {
			return
		}
		formatted := make([]string, len(a.Targets))
		for i, t := range a.Targets {
			formatted[i] = t.Format()
		}
		line(a.Role, ": ", strings.Join(formatted, ", "))
	}
	for _, spec := range CanonicalRoles {
		if i := s.roleIndex(spec.Key); i >= 0 {
			writeRole(s.Roles[i])
		}
	}
	for _, a := range s.CustomRoles() {
		writeRole(a)
	}
	switch s.SessionHook {
	case SessionHookOn:
		line("session hook: on")
	case SessionHookOff:
		line("session hook: off")
	}
	return sb.String()
}

func cloneTargets(targets []Target) []Target {
	if targets == nil {
		return nil
	}
	out := make([]Target, len(targets))
	for i, t := range targets {
		out[i] = cloneTarget(t)
	}
	return out
}
