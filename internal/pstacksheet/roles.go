// Package pstacksheet parses, edits, and formats Nova's pstack/models.md
// model sheet. The daemon and the UI share it so both read the sheet the same
// way.
package pstacksheet

import (
	"slices"
	"strings"
)

type RoleKind int

const (
	// RoleSingle runs one target.
	RoleSingle RoleKind = iota
	// RolePanel runs every listed target, such as a review or arena panel.
	RolePanel
)

type RoleSpec struct {
	Key           string
	Label         string
	Description   string
	Kind          RoleKind
	DefaultEffort string
}

// CanonicalRoles lists the pstack roles in the order Format writes them.
var CanonicalRoles = []RoleSpec{
	{Key: "feature, refactoring", Label: "Feature & refactoring", Description: "Code implementation and refactoring subagents", Kind: RoleSingle, DefaultEffort: "xhigh"},
	{Key: "bug-fix", Label: "Bug fix", Description: "Root-cause debugging and fix subagents", Kind: RoleSingle, DefaultEffort: "xhigh"},
	{Key: "perf-issue", Label: "Performance", Description: "Profiling and performance optimization subagents", Kind: RoleSingle, DefaultEffort: "xhigh"},
	{Key: "hillclimb", Label: "Hillclimb", Description: "Iterative evaluation and optimization loops", Kind: RoleSingle, DefaultEffort: "xhigh"},
	{Key: "judgment and prose", Label: "Judgment & prose", Description: "Design calls, specs, and writing tasks", Kind: RoleSingle, DefaultEffort: "xhigh"},
	{Key: "swarm workers", Label: "Swarm workers", Description: "Parallel fan-out and verification workers", Kind: RoleSingle, DefaultEffort: "high"},
	{Key: "arena runners", Label: "Arena runners", Description: "Competing implementations in design bakeoffs", Kind: RolePanel, DefaultEffort: "high"},
	{Key: "arena cross-judge pool", Label: "Arena cross-judge pool", Description: "Cross-vendor judge fallback list in preference order", Kind: RolePanel, DefaultEffort: "high"},
	{Key: "interrogate reviewers", Label: "Interrogate reviewers", Description: "Independent adversarial design and diff reviewers", Kind: RolePanel, DefaultEffort: "high"},
}

// LookupRole finds a canonical role by key, ignoring case and surrounding
// whitespace.
func LookupRole(role string) (RoleSpec, bool) {
	role = strings.TrimSpace(role)
	for _, spec := range CanonicalRoles {
		if strings.EqualFold(spec.Key, role) {
			return spec, true
		}
	}
	return RoleSpec{}, false
}

// canonicalRoleName returns the canonical key for a known role and the trimmed
// name for a custom one.
func canonicalRoleName(role string) string {
	if spec, ok := LookupRole(role); ok {
		return spec.Key
	}
	return strings.TrimSpace(role)
}

type Budget string

const (
	BudgetUnset  Budget = ""
	BudgetLarge  Budget = "large"
	BudgetMedium Budget = "medium"
	BudgetSmall  Budget = "small"
)

// budgetSteps is how many effort levels each budget lowers a role's default.
var budgetSteps = map[Budget]int{
	BudgetLarge:  0,
	BudgetMedium: 1,
	BudgetSmall:  2,
}

// effortLevels orders reasoning levels from lowest to highest.
var effortLevels = []string{"low", "medium", "high", "xhigh"}

func parseBudget(word string) Budget {
	b := Budget(strings.ToLower(word))
	if _, ok := budgetSteps[b]; ok {
		return b
	}
	return BudgetUnset
}

// BudgetHeaderValue is the "# budget:" value for b, naming the level the
// strongest roles run at, such as "medium (high)".
func BudgetHeaderValue(b Budget) string {
	if b == BudgetUnset {
		return ""
	}
	return string(b) + " (" + stepDown("xhigh", budgetSteps[b]) + ")"
}

// TargetEffortForRole is the effort a role runs at under budget b.
func TargetEffortForRole(role string, b Budget) string {
	start := "xhigh"
	if spec, ok := LookupRole(role); ok {
		start = spec.DefaultEffort
	}
	return stepDown(start, budgetSteps[b])
}

func stepDown(level string, steps int) string {
	i := slices.Index(effortLevels, level)
	if i < 0 {
		return level
	}
	return effortLevels[max(i-steps, 0)]
}

// EffortOptionKey is the option ID that sets reasoning effort for a provider in
// Nova's pstack sheet. Nova's validator accepts only effort=<level> because
// every entry maps onto subagent_create's effort parameter.
func EffortOptionKey(_ string) string {
	return "effort"
}

// ModelFamily returns the hyphen-delimited family of modelID's last path
// segment, keeping claude-fable as its own family to match nova-sheet.mjs.
func ModelFamily(modelID string) string {
	id := strings.TrimSpace(modelID)
	if idx := strings.LastIndex(id, "/"); idx >= 0 {
		id = id[idx+1:]
	}
	lower := strings.ToLower(id)
	if lower == "claude-fable" || strings.HasPrefix(lower, "claude-fable-") {
		return "claude-fable"
	}
	if fam, _, ok := strings.Cut(lower, "-"); ok {
		return fam
	}
	return lower
}

// PanelFamilyCount returns the count of distinct concrete model families in
// targets (omitting inherit-parent/auto aliases and raw targets).
func PanelFamilyCount(targets []Target) int {
	seen := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if t.Kind != TargetModel {
			continue
		}
		if fam := ModelFamily(t.Model); fam != "" {
			seen[fam] = struct{}{}
		}
	}
	return len(seen)
}
