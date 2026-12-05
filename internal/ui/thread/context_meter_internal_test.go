package thread

import (
	"slices"
	"strings"
	"testing"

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
	cs := &composerState{}
	tt := ui.NewTester(func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		renderContextMeter(c, st, cs, "thr_meter", nil)
	}, 400, 400)
	pill = tt.Texts()
	cs.ShowContextPop = true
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
