package usage_test

import (
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

func assertReactiveHygiene(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned signal writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}

func renderSummary(t *testing.T, st *state.AppState, rl protocol.ProviderRateLimits) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(func() {
		p := theme.ApplyTheme(true, s.Color{})
		ui.Column().Style(s.Width(280), s.Padding(12), s.Gap(10)).Children(func() {
			usage.ProviderSummary("sum", st, p, rl, now)
		})
	}, 400, 400)
	tt.Frame()
	assertReactiveHygiene(t, tt)
	return tt
}

func hasPrefix(tt *ui.Tester, prefix string) bool {
	for _, txt := range tt.Texts() {
		if strings.HasPrefix(txt, prefix) {
			return true
		}
	}
	return false
}

func TestProviderSummaryNormal(t *testing.T) {
	st := newState(nil)
	// The stream sent no plan: the CLI auth probe's plan shows.
	st.SetProviders([]protocol.ProviderInfo{{ID: "claude", Available: true, PlanLabel: "Claude Max"}})
	tt := renderSummary(t, st, limits("local", "claude", 42, 18))
	for _, want := range []string{"Claude Code usage", "Claude Max", "Session (5h)", "Weekly", "42%", "18%", "Updated 1 min ago"} {
		if !tt.HasText(want) {
			t.Fatalf("missing %q; texts=%q", want, tt.Texts())
		}
	}
	if !hasPrefix(tt, "Resets in 2 hr · ") {
		t.Fatalf("expected 'Resets in 2 hr · <clock>'; texts=%q", tt.Texts())
	}
	if hasPrefix(tt, "Session (5h) limit reached") || tt.HasText("Limit reached") {
		t.Fatal("no limit hit at 42%")
	}
}

func TestProviderSummaryStaleShowsLastSeen(t *testing.T) {
	tt := renderSummary(t, newState(nil), limits("local", "claude", 37, 18, func(rl *protocol.ProviderRateLimits) {
		seen := now.Add(-3 * time.Hour)
		rl.UpdatedAt = &seen
		rl.Stale = true
	}))
	if !tt.HasText("Last seen 3 hr ago — waiting for a turn or refresh") {
		t.Fatalf("expected last seen; texts=%q", tt.Texts())
	}
	if tt.HasText("37%") || tt.HasText("18%") {
		t.Fatal("stale percentage must not be shown as current")
	}
	for _, txt := range tt.Texts() {
		if strings.HasSuffix(txt, "0%") {
			t.Fatalf("unknown values render as —, never 0%%: %q", txt)
		}
	}
}

func TestProviderSummaryFullButAllowedIsNotReached(t *testing.T) {
	tt := renderSummary(t, newState(nil), limits("local", "claude", 100, 30, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusAllowed // extra usage in use
	}))
	if !tt.HasText("100%") || tt.HasText("Limit reached") || hasPrefix(tt, "Session (5h) limit reached") {
		t.Fatalf("100%% while allowed shows the percentage, not a limit hit; texts=%q", tt.Texts())
	}
}

func TestProviderSummaryLimitHitIsAccountWide(t *testing.T) {
	tt := renderSummary(t, newState(nil), limits("local", "claude", 100, 30, func(rl *protocol.ProviderRateLimits) {
		rl.Windows[0].Status = protocol.RateLimitStatusRejected
	}))
	if !hasPrefix(tt, "Session (5h) limit reached · resets in 2 hr (") || !tt.HasText("Limit reached") {
		t.Fatalf("account-wide limit hit: headline and row; texts=%q", tt.Texts())
	}

	// A model-scoped limit marks its row but is not the account's limit hit.
	tt = renderSummary(t, newState(nil), limits("local", "claude", 20, 30, func(rl *protocol.ProviderRateLimits) {
		r := now.Add(3 * 24 * time.Hour)
		rl.Windows = append(rl.Windows, protocol.RateLimitWindow{ID: "opus", Kind: protocol.RateLimitWeekly, Label: "Weekly (Opus)", Scope: "Opus", WindowDurationMins: 10080, UsedPercent: pct(100), ResetsAt: &r, Status: protocol.RateLimitStatusRejected})
	}))
	if hasPrefix(tt, "Weekly (Opus) limit reached") {
		t.Fatalf("model-scoped limit must not be the headline; texts=%q", tt.Texts())
	}
	if !tt.HasText("Weekly (Opus)") || !tt.HasText("Limit reached") {
		t.Fatalf("model-scoped row shows its limit; texts=%q", tt.Texts())
	}
}

func TestProviderSummaryRemoteAccount(t *testing.T) {
	st := newState([]protocol.Host{vps})
	// The local and remote CLIs report different plans: the remote one shows.
	st.SetProviders([]protocol.ProviderInfo{{ID: "claude", Available: true, PlanLabel: "Claude Max"}})
	st.HostProviders["vps-1"] = []protocol.ProviderInfo{{ID: "claude", Available: true, PlanLabel: "Claude Team"}}
	tt := renderSummary(t, st, limits("vps-1", "claude", 42, 18))
	if !tt.HasText("Claude Code usage · VPS") {
		t.Fatalf("remote account must name its host; texts=%q", tt.Texts())
	}
	if !tt.HasText("Claude Team") || tt.HasText("Claude Max") {
		t.Fatalf("remote account must show the remote CLI's plan; texts=%q", tt.Texts())
	}
}

func TestProviderSummaryThemeSwitchUpdatesColors(t *testing.T) {
	st := newState(nil)
	rl := limits("local", "claude", 42, 85)
	tt := ui.NewTester(func() {
		p := theme.ApplySystemTheme(theme.Overrides{})
		ui.Column().Style(s.Width(280), s.Padding(12), s.Gap(10), s.Background(func() s.Color { return theme.Current().Panel })).Children(func() {
			usage.ProviderSummary("sum", st, p, rl, now)
		})
	}, 400, 400)
	tt.Frame()
	lightImg := tt.Image()
	before := tt.Stats()

	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	after := tt.Stats()
	assertReactiveHygiene(t, tt)

	if after.Made != before.Made {
		t.Fatalf("theme switch recreated nodes: before=%d after=%d", before.Made, after.Made)
	}
	if lightImg.RGBAAt(20, 20) == darkImg.RGBAAt(20, 20) {
		t.Fatal("expected rendered pixels to update when switching from light to dark theme")
	}
}

func TestWindowRowsBarColours(t *testing.T) {
	hasColor := func(tt *ui.Tester, want s.Color) bool {
		img := tt.Image()
		for y := 0; y < img.Bounds().Dy(); y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				if close(img.RGBAAt(x, y), want) {
					return true
				}
			}
		}
		return false
	}
	for _, dark := range []bool{true, false} {
		for _, tc := range []struct {
			name      string
			window    protocol.RateLimitWindow
			wantBar   func(theme.Palette) s.Color
			wantFable bool
		}{
			{"normal green", session(42), func(p theme.Palette) s.Color { return p.Tone(theme.ToneSuccess).Solid }, false},
			{"warning amber", session(85), func(p theme.Palette) s.Color { return p.Tone(theme.ToneWarning).Solid }, false},
			{"critical red", session(97), func(p theme.Palette) s.Color { return p.Tone(theme.ToneDanger).Solid }, false},
			{"rejected red", session(100, rejected), func(p theme.Palette) s.Color { return p.Tone(theme.ToneDanger).Solid }, false},
			{"fable normal green with violet dot", fable(50), func(p theme.Palette) s.Color { return p.Tone(theme.ToneSuccess).Solid }, true},
			{"fable warning amber with violet dot", fable(85), func(p theme.Palette) s.Color { return p.Tone(theme.ToneWarning).Solid }, true},
			{"fable rejected red with violet dot", fable(100, rejected), func(p theme.Palette) s.Color { return p.Tone(theme.ToneDanger).Solid }, true},
		} {
			var pal theme.Palette
			tt := ui.NewTester(func() {
				pal = theme.ApplyTheme(dark, s.Color{})
				ui.Column().Style(s.Width(240), s.Padding(12), s.Background(pal.Panel)).Children(func() {
					usage.WindowRows("bar", pal, account(tc.window), now)
				})
			}, 260, 100)
			tt.Frame()
			assertReactiveHygiene(t, tt)
			if want := tc.wantBar(pal); !hasColor(tt, want) {
				t.Fatalf("dark=%v %s: bar missing expected colour %v", dark, tc.name, want)
			}
			if got := hasColor(tt, pal.Complete); got != tc.wantFable {
				t.Fatalf("dark=%v %s: violet dot present=%v, want %v", dark, tc.name, got, tc.wantFable)
			}
		}
	}
}
