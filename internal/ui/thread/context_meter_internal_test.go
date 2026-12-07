package thread

import (
	"slices"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestContextMeterLabelUnknownLimitShowsTokensOnly(t *testing.T) {
	label, pct, known := contextMeterLabel(&protocol.ContextUsage{UsedTokens: 32500})
	if known || pct != 0 || label != "32.5k" {
		t.Fatalf("contextMeterLabel = (%q, %v, %v), want (\"32.5k\", 0, false)", label, pct, known)
	}
}

func TestContextMeterLabelKnownLimit(t *testing.T) {
	label, pct, known := contextMeterLabel(&protocol.ContextUsage{UsedTokens: 50000, LimitTokens: 200000})
	if !known || pct != 25 || label != "50.0k / 200.0k (25%)" {
		t.Fatalf("contextMeterLabel = (%q, %v, %v)", label, pct, known)
	}
}

// renderMeterTexts renders the context meter and returns the painted pill
// texts, then the texts with its popover open, and whether the popover's
// progress bar is in the tree.
func renderMeterTexts(t *testing.T, usage *protocol.ContextUsage) (pill, popover []string, bar bool) {
	t.Helper()
	st := state.NewAppState(nil)
	st.UpsertThread(protocol.Thread{ID: "thr_meter", ProviderID: "claude", ContextUsage: usage})
	cs := newComposerState()
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderContextMeter(st, cs, "thr_meter", nil)
	}, 400, 400)
	pill = tt.Texts()
	cs.ShowContextPop.Set(true)
	tt.Frame()
	_, bar = tt.AccessByRole(ui.RoleMeter, "Context used")
	return pill, tt.Texts(), bar
}

// With no known limit the pill and popover read the token count alone.
func TestContextMeterRendersTokensOnlyWhenLimitUnknown(t *testing.T) {
	pill, popover, bar := renderMeterTexts(t, &protocol.ContextUsage{UsedTokens: 32500})
	if bar {
		t.Fatal("progress bar rendered with no known limit")
	}
	if !slices.Contains(pill, "32.5k") {
		t.Fatalf("pill texts = %q, want %q", pill, "32.5k")
	}
	if !slices.Contains(popover, "Context Window") || !slices.Contains(popover, "32.5k") {
		t.Fatalf("popover texts = %q, want the token count", popover)
	}
	for _, n := range append(pill, popover...) {
		if strings.Contains(n, "%") || strings.Contains(n, "/ 0") {
			t.Fatalf("texts = %q, want no percent or %q", append(pill, popover...), "/ 0")
		}
	}
}

func TestContextMeterRendersPercentWhenLimitKnown(t *testing.T) {
	pill, popover, bar := renderMeterTexts(t, &protocol.ContextUsage{UsedTokens: 50000, LimitTokens: 200000, PercentUsed: 25})
	if !bar {
		t.Fatal("progress bar missing with a known limit")
	}
	if !slices.Contains(pill, "25%") {
		t.Fatalf("pill texts = %q, want %q", pill, "25%")
	}
	if !slices.Contains(popover, "50.0k / 200.0k (25%)") {
		t.Fatalf("popover texts = %q, want the full label", popover)
	}
}

// A reported PercentUsed wins over the ratio computed from the counts.
func TestContextMeterLabelPrefersReportedPercent(t *testing.T) {
	label, pct, known := contextMeterLabel(&protocol.ContextUsage{UsedTokens: 50000, LimitTokens: 200000, PercentUsed: 40})
	if !known || pct != 40 || label != "50.0k / 200.0k (40%)" {
		t.Fatalf("contextMeterLabel = (%q, %v, %v), want reported 40%%", label, pct, known)
	}
}

func TestContextMeterCompactTickFraction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		usage  *protocol.ContextUsage
		want   float32
		wantOK bool
	}{
		{"valid threshold", &protocol.ContextUsage{LimitTokens: 1_000_000, CompactAtTokens: 967_000}, 0.967, true},
		{"threshold at limit", &protocol.ContextUsage{LimitTokens: 200_000, CompactAtTokens: 200_000}, 0, false},
		{"threshold above limit", &protocol.ContextUsage{LimitTokens: 200_000, CompactAtTokens: 300_000}, 0, false},
		{"no threshold", &protocol.ContextUsage{LimitTokens: 200_000}, 0, false},
		{"negative threshold", &protocol.ContextUsage{LimitTokens: 200_000, CompactAtTokens: -1}, 0, false},
		{"unknown limit", &protocol.ContextUsage{CompactAtTokens: 167_000}, 0, false},
		{"nil usage", nil, 0, false},
	} {
		got, ok := contextMeterCompactTickFraction(tc.usage)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("%s: contextMeterCompactTickFraction = (%v, %v), want (%v, %v)", tc.name, got, ok, tc.want, tc.wantOK)
		}
	}
}

// renderMeterTick renders the meter with its popover open and returns the
// popover texts, the meter and the auto-compact tick as assistive
// technology sees them.
func renderMeterTick(t *testing.T, usage *protocol.ContextUsage) (texts []string, meter, tick ui.AccessInfo, hasTick bool) {
	t.Helper()
	st := state.NewAppState(nil)
	st.UpsertThread(protocol.Thread{ID: "thr_meter", ProviderID: "claude", ContextUsage: usage})
	cs := newComposerState()
	cs.ShowContextPop.Set(true)
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderContextMeter(st, cs, "thr_meter", nil)
	}, 400, 400)
	tt.Frame()
	meter, ok := tt.AccessByRole(ui.RoleMeter, "Context used")
	if !ok {
		t.Fatal("progress bar missing with a known limit")
	}
	tick, hasTick = tt.AccessByRole(ui.RoleImage, "Auto-compact threshold")
	return tt.Texts(), meter, tick, hasTick
}

// The tick marks the threshold on a bar still scaled to the full window.
func TestContextMeterRendersCompactTick(t *testing.T) {
	texts, meter, tick, ok := renderMeterTick(t, &protocol.ContextUsage{UsedTokens: 500_000, LimitTokens: 1_000_000, PercentUsed: 50, CompactAtTokens: 967_000})
	if !ok {
		t.Fatal("auto-compact tick missing")
	}
	if meter.Value != "50%" {
		t.Fatalf("meter value = %q, want 50%% of the full window", meter.Value)
	}
	if !slices.Contains(texts, "500.0k / 1.0M (50%)") || !slices.Contains(texts, "Auto-compact at 967.0k") {
		t.Fatalf("popover texts = %q, want the full-window label and the threshold", texts)
	}
	wantX := meter.Bounds.X + meter.Bounds.W*0.967
	if d := tick.Bounds.X - wantX; d < -1.5 || d > 1.5 {
		t.Fatalf("tick x = %v, want about %v (meter %+v)", tick.Bounds.X, wantX, meter.Bounds)
	}
	if tick.Bounds.H <= meter.Bounds.H {
		t.Fatalf("tick height = %v, want taller than the %v track", tick.Bounds.H, meter.Bounds.H)
	}
}

func TestContextMeterOmitsCompactTickOutsideWindow(t *testing.T) {
	for name, compactAt := range map[string]int64{"none": 0, "at limit": 200_000, "above limit": 250_000} {
		t.Run(name, func(t *testing.T) {
			_, meter, _, ok := renderMeterTick(t, &protocol.ContextUsage{UsedTokens: 50_000, LimitTokens: 200_000, PercentUsed: 25, CompactAtTokens: compactAt})
			if ok {
				t.Fatal("auto-compact tick rendered without a threshold inside the window")
			}
			if meter.Value != "25%" {
				t.Fatalf("meter value = %q, want 25%%", meter.Value)
			}
		})
	}
}
