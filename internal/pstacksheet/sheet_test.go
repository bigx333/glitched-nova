package pstacksheet

import (
	"reflect"
	"strings"
	"testing"
)

func lines(ls ...string) string { return strings.Join(ls, "\n") + "\n" }

func TestParseTarget(t *testing.T) {
	cases := []struct {
		in   string
		want Target
	}{
		{"  claudeAgent/claude-opus-5-5 effort=high ", Target{Kind: TargetModel, Provider: "claudeAgent", Model: "claude-opus-5-5", Options: []Option{{"effort", "high"}}}},
		{"opencode/openai/gpt-5", Target{Kind: TargetModel, Provider: "opencode", Model: "openai/gpt-5"}},
		{"Inherit-Parent", Target{Kind: TargetAlias, Alias: "inherit-parent"}},
		{"AUTO", Target{Kind: TargetAlias, Alias: "auto"}},
		{"codex/gpt-6 fast", Target{Kind: TargetRaw, Raw: "codex/gpt-6 fast"}},
		{"codex/gpt-6 effort=", Target{Kind: TargetRaw, Raw: "codex/gpt-6 effort="}},
		{"/gpt-6", Target{Kind: TargetRaw, Raw: "/gpt-6"}},
		{"codex/", Target{Kind: TargetRaw, Raw: "codex/"}},
		{"just-a-word", Target{Kind: TargetRaw, Raw: "just-a-word"}},
	}
	for _, c := range cases {
		got := ParseTarget(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseTarget(%q) = %+v, want %+v", c.in, got, c.want)
		}
		if got.Kind == TargetRaw && got.Format() != strings.TrimSpace(c.in) {
			t.Errorf("raw %q formatted as %q", c.in, got.Format())
		}
	}
}

func TestTargetEffort(t *testing.T) {
	cases := []struct {
		in, level, want string
	}{
		{"claudeAgent/opus effort=high", "low", "claudeAgent/opus effort=low"},
		{"codex/gpt-6 reasoningEffort=high fastMode=true", "medium", "codex/gpt-6 effort=medium fastMode=true"},
		{"codex/gpt-6 fastMode=true", "xhigh", "codex/gpt-6 fastMode=true effort=xhigh"},
		{"Grok/grok-5", "high", "Grok/grok-5 effort=high"},
		{"antigravity/gemini-4 thinking_level=low x=1", "high", "antigravity/gemini-4 effort=high x=1"},
		{"antigravity/gemini-4", "high", "antigravity/gemini-4 effort=high"},
		{"claude/opus", "high", "claude/opus effort=high"},
		{"claudeAgent/opus effort=high x=1", "", "claudeAgent/opus x=1"},
		{"auto", "high", "auto"},
		{"codex/gpt-6 fast", "high", "codex/gpt-6 fast"},
	}
	for _, c := range cases {
		tg := ParseTarget(c.in)
		tg.SetEffort(c.level)
		if got := tg.Format(); got != c.want {
			t.Errorf("SetEffort(%q) on %q = %q, want %q", c.level, c.in, got, c.want)
		}
	}
	if got := ParseTarget("antigravity/g THINKING_LEVEL=low").Effort(); got != "low" {
		t.Errorf("Effort() = %q, want low", got)
	}
	if got := ParseTarget("codex/gpt-6 fastMode=true").Effort(); got != "" {
		t.Errorf("Effort() = %q, want empty", got)
	}
}

func TestBudgetEfforts(t *testing.T) {
	if got := []string{BudgetHeaderValue(BudgetLarge), BudgetHeaderValue(BudgetMedium), BudgetHeaderValue(BudgetSmall), BudgetHeaderValue(BudgetUnset)}; !reflect.DeepEqual(got, []string{"large (xhigh)", "medium (high)", "small (medium)", ""}) {
		t.Errorf("BudgetHeaderValue = %q", got)
	}
	cases := []struct {
		role string
		b    Budget
		want string
	}{
		{"bug-fix", BudgetLarge, "xhigh"},
		{"bug-fix", BudgetMedium, "high"},
		{"bug-fix", BudgetSmall, "medium"},
		{"Swarm Workers", BudgetLarge, "high"},
		{"swarm workers", BudgetMedium, "medium"},
		{"interrogate reviewers", BudgetSmall, "low"},
		{"my custom role", BudgetMedium, "high"},
	}
	for _, c := range cases {
		if got := TargetEffortForRole(c.role, c.b); got != c.want {
			t.Errorf("TargetEffortForRole(%q, %q) = %q, want %q", c.role, c.b, got, c.want)
		}
	}
	for _, provider := range []string{"codex", "GROK", "Antigravity", "claude", "claudeAgent", "opencode"} {
		if got := EffortOptionKey(provider); got != "effort" {
			t.Errorf("EffortOptionKey(%q) = %q, want effort", provider, got)
		}
	}
	if got := PanelFamilyCount([]Target{
		ParseTarget("claude/claude-opus-5-5 effort=high"),
		ParseTarget("claude/claude-sonnet-5-5 effort=high"),
		ParseTarget("auto"),
	}); got != 1 {
		t.Errorf("PanelFamilyCount(same family + alias) = %d, want 1", got)
	}
	if got := PanelFamilyCount([]Target{
		ParseTarget("claude/claude-opus-5-5 effort=high"),
		ParseTarget("claude/claude-fable-5-2 effort=high"),
		ParseTarget("opencode/openai/gpt-6.2-sol effort=medium"),
	}); got != 3 {
		t.Errorf("PanelFamilyCount(claude, claude-fable, gpt) = %d, want 3", got)
	}
}

func TestParseFormatRoundTrip(t *testing.T) {
	in := lines(
		"# Nova pstack model sheet",
		"# defaults: 3",
		"# budget: medium (high)",
		"swarm workers: claudeAgent/claude-opus-5-5 effort=medium",
		"Feature, Refactoring: claudeAgent/claude-opus-5-5 effort=high",
		"my role: auto",
		"interrogate reviewers: antigravity/gemini-4-neon thought_level=high, codex/gpt-6.2-sol reasoningEffort=medium",
		"bug-fix:",
		"# Session Hook: off",
	)
	s := Parse(strings.ReplaceAll(in, "\n", "\r\n"))
	if s.DefaultsVersion != "3" || s.Budget != BudgetMedium || s.BudgetRaw != "medium (high)" || s.SessionHook != SessionHookOff {
		t.Fatalf("headers = %+v", s)
	}
	if got := s.RoleTargets("FEATURE, refactoring"); len(got) != 1 || got[0].Effort() != "high" {
		t.Fatalf("feature targets = %+v", got)
	}
	if got := s.RoleTargets("bug-fix"); got != nil {
		t.Fatalf("empty role kept: %+v", got)
	}
	want := lines(
		"# Nova pstack model sheet",
		"# defaults: 3",
		"# budget: medium (high)",
		"feature, refactoring: claudeAgent/claude-opus-5-5 effort=high",
		"swarm workers: claudeAgent/claude-opus-5-5 effort=medium",
		"interrogate reviewers: antigravity/gemini-4-neon thought_level=high, codex/gpt-6.2-sol reasoningEffort=medium",
		"my role: auto",
		"session hook: off",
	)
	if got := s.Format(); got != want {
		t.Fatalf("Format:\n%s\nwant:\n%s", got, want)
	}
	if got := Parse(want).Format(); got != want {
		t.Fatalf("Format is not stable:\n%s", got)
	}
}

func TestParseDuplicatesAndEmpty(t *testing.T) {
	s := Parse(lines(
		"zeta: auto",
		"alpha: codex/a",
		"zeta: codex/z reasoningEffort=low",
	))
	custom := s.CustomRoles()
	if len(custom) != 2 || custom[0].Role != "zeta" || custom[0].Targets[0].Format() != "codex/z reasoningEffort=low" || custom[1].Role != "alpha" {
		t.Fatalf("CustomRoles = %+v", custom)
	}
	if got := Parse("").Format(); got != "# defaults: 3\n" {
		t.Fatalf("empty Format = %q", got)
	}
	if got := Parse("session hook: ON\n").Format(); got != "# defaults: 3\nsession hook: on\n" {
		t.Fatalf("hook on Format = %q", got)
	}
}

func TestSetRoleTargetsCopies(t *testing.T) {
	var s Sheet
	targets := []Target{ParseTarget("codex/gpt-6 reasoningEffort=high")}
	s.SetRoleTargets("Bug-Fix", targets)
	targets[0].SetEffort("low")
	got := s.RoleTargets("bug-fix")
	if got[0].Effort() != "high" || s.Roles[0].Role != "bug-fix" {
		t.Fatalf("sheet aliased caller targets: %+v", s.Roles)
	}
	got[0].SetEffort("low")
	if s.RoleTargets("bug-fix")[0].Effort() != "high" {
		t.Fatal("RoleTargets returned shared options")
	}
	s.SetRoleTargets("bug-fix", nil)
	if len(s.Roles) != 0 {
		t.Fatalf("role not removed: %+v", s.Roles)
	}
}

func TestApplyBudget(t *testing.T) {
	s := Parse(lines(
		"# defaults: 3",
		"bug-fix: claudeAgent/opus effort=high",
		"swarm workers: codex/gpt-6",
		"arena runners: claudeAgent/opus effort=medium, antigravity/gemini thinking_level=low, inherit-parent",
		"custom: codex/x reasoningEffort=low",
	))
	s.ApplyBudget(BudgetSmall)
	want := lines(
		"# defaults: 3",
		"# budget: small (medium)",
		"bug-fix: claudeAgent/opus effort=medium",
		"swarm workers: codex/gpt-6 effort=low",
		"arena runners: claudeAgent/opus effort=low, antigravity/gemini effort=low, inherit-parent",
		"custom: codex/x effort=medium",
	)
	if got := s.Format(); got != want {
		t.Fatalf("ApplyBudget(small):\n%s\nwant:\n%s", got, want)
	}

	s.ApplyBudgetWith(BudgetLarge, func(provider, want string) string {
		if provider == "antigravity" && want == "high" {
			return "medium"
		}
		return want
	})
	if got := s.RoleTargets("arena runners")[1].Format(); got != "antigravity/gemini effort=medium" {
		t.Fatalf("ApplyBudgetWith clamp got %q, want antigravity/gemini effort=medium", got)
	}
}

func TestActivePromptLines(t *testing.T) {
	off, active := ActivePromptLines(lines(
		"# user comment ignored",
		"# Defaults: 3",
		"  # budget: medium (high)  ",
		"",
		"feature, refactoring: claude/claude-opus-5-5 effort=high",
		"not a role line",
		"swarm workers: codex/gpt-6.2-sol reasoningEffort=medium",
		"session hook: on",
	))
	want := []string{
		"# Defaults: 3",
		"# budget: medium (high)",
		"feature, refactoring: claude/claude-opus-5-5 effort=high",
		"swarm workers: codex/gpt-6.2-sol reasoningEffort=medium",
	}
	if off || !reflect.DeepEqual(active, want) {
		t.Fatalf("ActivePromptLines = %v %q, want false %q", off, active, want)
	}
	for _, sheet := range []string{"session hook: off\n", "SESSION HOOK: OFF\n", "# Session Hook: off\r\n"} {
		if off, _ := ActivePromptLines(sheet); !off {
			t.Errorf("hook not disabled by %q", sheet)
		}
	}
	mixed := lines("# session hook: off", "session hook: on")
	if off, _ := ActivePromptLines(mixed); !off {
		t.Fatalf("ActivePromptLines did not keep off precedence for %q", mixed)
	}
	if parsed := Parse(mixed); parsed.SessionHook != SessionHookOff {
		t.Fatalf("Parse SessionHook = %v, want SessionHookOff for %q", parsed.SessionHook, mixed)
	}
}
