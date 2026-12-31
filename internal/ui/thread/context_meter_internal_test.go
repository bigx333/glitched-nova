package thread

import (
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestContextMeterModelUnknownLimitShowsTokensOnly(t *testing.T) {
	m := buildContextMeterModel(&protocol.ContextUsage{UsedTokens: 32500}, contextTrackWidth)
	if m.LimitKnown || m.HeaderValue != "32.5K" || m.ShortLabel != "32.5K" || len(m.BarSegments) != 0 || len(m.Rows) != 0 {
		t.Fatalf("model = %+v, want tokens only with no bar or rows", m)
	}
}

func TestContextMeterTellsItsNumbersOnHover(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "t1", Title: "A thread", ContextUsage: &protocol.ContextUsage{UsedTokens: 50000, LimitTokens: 200000}}}
	tt := ui.NewTester(func() { renderContextMeter(st, newComposerState(), "t1", nil) }, 400, 300)
	defer tt.Close()
	if err := tt.Hover("Context 50K / 200K (25%)"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(2 * time.Second)
	if n := strings.Count(strings.Join(tt.Texts(), "\n"), "50K / 200K (25%)"); n < 2 {
		t.Errorf("no tip with the numbers: %q", tt.Texts())
	}
}

func TestContextMeterModelKnownLimitWithoutSegments(t *testing.T) {
	m := buildContextMeterModel(&protocol.ContextUsage{UsedTokens: 50000, LimitTokens: 200000}, contextTrackWidth)
	if !m.LimitKnown || m.Pct != 25 || m.HeaderValue != "50K / 200K (25%)" || m.ShortLabel != "25%" {
		t.Fatalf("model = %+v", m)
	}
	want := []contextBreakdownRow{
		{ID: contextUsedID, Label: "Used", Tokens: 50000},
		{ID: contextFreeID, Label: "Free space", Tokens: 150000, IsFree: true},
	}
	if !slices.Equal(m.Rows, want) {
		t.Fatalf("rows = %+v, want %+v", m.Rows, want)
	}
	if len(m.BarSegments) != 2 || m.BarSegments[0].ID != contextUsedID || !m.BarSegments[1].IsFree {
		t.Fatalf("bar = %+v, want one used and one free pill", m.BarSegments)
	}
	assertBarFits(t, m.BarSegments, m.BarGap)
	wantW := 0.25*contextTrackWidth - m.BarGap/2
	if w := m.BarSegments[0].Width; w < wantW-0.01 || w > wantW+0.01 {
		t.Fatalf("used width = %v, want %v", w, wantW)
	}
}

// A reported PercentUsed wins over the ratio computed from the counts.
func TestContextMeterModelPrefersReportedPercent(t *testing.T) {
	m := buildContextMeterModel(&protocol.ContextUsage{UsedTokens: 50000, LimitTokens: 200000, PercentUsed: 40}, contextTrackWidth)
	if m.Pct != 40 || m.HeaderValue != "50K / 200K (40%)" {
		t.Fatalf("model = %+v, want reported 40%%", m)
	}
}

func assertBarFits(t *testing.T, segs []contextBarSegment, gap float32) {
	t.Helper()
	var total float32
	for _, seg := range segs {
		if seg.Width <= 0 {
			t.Fatalf("pill %q width %v must be positive", seg.ID, seg.Width)
		}
		total += seg.Width
	}
	total += gap * float32(len(segs)-1)
	if total < contextTrackWidth-0.05 || total > contextTrackWidth+0.05 {
		t.Fatalf("pills plus gaps = %v, want %v (%+v)", total, contextTrackWidth, segs)
	}
}

var fullContextSegments = []protocol.ContextSegment{
	{ID: "system_prompt", Label: "System prompt", Tokens: 2508},
	{ID: "tools", Label: "Tools", Tokens: 12782},
	{ID: "memory", Label: "Memory files", Tokens: 1947},
	{ID: "skills", Label: "Skills & subagents", Tokens: 6118},
	{ID: "tool_calls", Label: "Tool calls & results", Tokens: 30000},
	{ID: "messages", Label: "Messages", Tokens: 20000},
}

func TestContextMeterModelFullBreakdown(t *testing.T) {
	usage := &protocol.ContextUsage{UsedTokens: 75_000, LimitTokens: 1_000_000, CompactAtTokens: 967_000, Segments: fullContextSegments}
	m := buildContextMeterModel(usage, contextTrackWidth)
	var ids []string
	for _, r := range m.Rows {
		ids = append(ids, r.ID)
	}
	// 75000 used against 73355 in segments: the 1645 mid-turn delta lands in Other.
	wantIDs := []string{"system_prompt", "tools", "memory", "skills", "tool_calls", "messages", "other", contextFreeID}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("row IDs = %v, want %v", ids, wantIDs)
	}
	if other := m.Rows[6]; other.Label != "Other" || other.Tokens != 1645 {
		t.Fatalf("other row = %+v, want Other 1645", other)
	}
	if free := m.Rows[7]; free.Tokens != 925_000 {
		t.Fatalf("free row = %+v, want 925000", free)
	}
	if len(m.BarSegments) != 8 || !m.BarSegments[7].IsFree {
		t.Fatalf("bar = %+v, want seven used pills and a free pill", m.BarSegments)
	}
	assertBarFits(t, m.BarSegments, m.BarGap)
	if !m.HasTick || m.CompactAtTokens != 967_000 {
		t.Fatalf("model = %+v, want the compact tick", m)
	}
}

// Small differences between UsedTokens and the segment sum stay out of the
// legend; full windows draw no free pill.
func TestContextMeterModelEdges(t *testing.T) {
	m := buildContextMeterModel(&protocol.ContextUsage{UsedTokens: 73_500, LimitTokens: 1_000_000, Segments: fullContextSegments}, contextTrackWidth)
	if slices.ContainsFunc(m.Rows, func(r contextBreakdownRow) bool { return r.ID == "other" }) {
		t.Fatalf("rows = %+v, want no Other for a 145-token delta", m.Rows)
	}
	full := buildContextMeterModel(&protocol.ContextUsage{UsedTokens: 200_000, LimitTokens: 200_000, Segments: fullContextSegments[:2]}, contextTrackWidth)
	if slices.ContainsFunc(full.BarSegments, func(s contextBarSegment) bool { return s.IsFree }) {
		t.Fatalf("bar = %+v, want no free pill in a full window", full.BarSegments)
	}
	assertBarFits(t, full.BarSegments, full.BarGap)
	legacy := buildContextMeterModel(&protocol.ContextUsage{UsedTokens: 3_000, LimitTokens: 200_000, Segments: []protocol.ContextSegment{
		{Label: "system", Tokens: 1_000}, {Label: "instructions", Tokens: 500}, {Label: "files", Tokens: 500}, {Label: "plugins", Tokens: 1_000},
	}}, contextTrackWidth)
	var got []string
	for _, r := range legacy.Rows {
		got = append(got, r.ID+":"+r.Label)
	}
	want := []string{"system_prompt:System prompt", "memory:Memory files", "other:Files", "other:Plugins", "free_space:Free space"}
	if !slices.Equal(got, want) {
		t.Fatalf("legacy rows = %v, want %v", got, want)
	}

	// Below a low auto-compact threshold, category minimum widths must not
	// push the used fill past the threshold tick.
	lowTick := buildContextMeterModel(&protocol.ContextUsage{
		UsedTokens: 60_000, LimitTokens: 1_000_000, PercentUsed: 6, CompactAtTokens: 67_000,
		Segments: fullContextSegments,
	}, contextTrackWidth)
	assertBarFits(t, lowTick.BarSegments, lowTick.BarGap)
	var usedEdge float32
	var usedPills int
	for _, seg := range lowTick.BarSegments {
		if seg.IsFree {
			continue
		}
		usedEdge += seg.Width
		usedPills++
	}
	usedEdge += lowTick.BarGap * float32(usedPills-1)
	tickX := contextTrackWidth * lowTick.TickFrac
	if usedEdge >= tickX {
		t.Fatalf("used right edge %v crossed uncrossed compact tick at %v", usedEdge, tickX)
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

// renderMeter renders the context meter and returns the painted pill texts,
// then the tester with its popover open.
func renderMeter(t *testing.T, usage *protocol.ContextUsage) (pill []string, tt *ui.Tester) {
	t.Helper()
	st := state.NewAppState(nil)
	st.UpsertThread(protocol.Thread{ID: "thr_meter", ProviderID: "claude", ContextUsage: usage})
	cs := newComposerState()
	tt = ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderContextMeter(st, cs, "thr_meter", nil)
	}, 400, 700)
	t.Cleanup(tt.Close)
	pill = tt.Texts()
	cs.ShowContextPop.Set(true)
	tt.Frame()
	return pill, tt
}

// With no known limit the pill and popover read the token count alone.
func TestContextMeterRendersTokensOnlyWhenLimitUnknown(t *testing.T) {
	pill, tt := renderMeter(t, &protocol.ContextUsage{UsedTokens: 32500})
	if _, bar := tt.AccessByRole(ui.RoleMeter, "Context used"); bar {
		t.Fatal("progress bar rendered with no known limit")
	}
	if !slices.Contains(pill, "32.5K") {
		t.Fatalf("pill texts = %q, want %q", pill, "32.5K")
	}
	popover := tt.Texts()
	if !slices.Contains(popover, "Context") || !slices.Contains(popover, "32.5K") || slices.Contains(popover, "Free space") {
		t.Fatalf("popover texts = %q, want the token count and no free space", popover)
	}
	for _, n := range append(pill, popover...) {
		if strings.Contains(n, "%") || strings.Contains(n, "/ 0") {
			t.Fatalf("texts = %q, want no percent or %q", append(pill, popover...), "/ 0")
		}
	}
}

func TestContextMeterRendersPercentWhenLimitKnown(t *testing.T) {
	pill, tt := renderMeter(t, &protocol.ContextUsage{UsedTokens: 50000, LimitTokens: 200000, PercentUsed: 25})
	if _, bar := tt.AccessByRole(ui.RoleMeter, "Context used"); !bar {
		t.Fatal("progress bar missing with a known limit")
	}
	if !slices.Contains(pill, "25%") {
		t.Fatalf("pill texts = %q, want %q", pill, "25%")
	}
	for _, want := range []string{"50K / 200K (25%)", "Used", "50K", "Free space", "150K"} {
		if !tt.HasText(want) {
			t.Fatalf("popover texts = %q, want %q", tt.Texts(), want)
		}
	}
}

func TestContextMeterRendersBreakdown(t *testing.T) {
	_, tt := renderMeter(t, &protocol.ContextUsage{UsedTokens: 75_000, LimitTokens: 1_000_000, PercentUsed: 7.5, Segments: fullContextSegments})
	for _, want := range []string{
		"System prompt", "2.5K", "Tools", "12.8K", "Memory files", "1.9K", "Skills & subagents", "6.1K",
		"Tool calls & results", "30K", "Messages", "20K", "Other", "1.6K", "Free space", "925K",
	} {
		if !tt.HasText(want) {
			t.Fatalf("popover texts = %q, want %q", tt.Texts(), want)
		}
	}
}

// Before the agent's first report there is no number, not even an estimate.
func TestContextMeterWithoutUsageShowsNoNumber(t *testing.T) {
	pill, tt := renderMeter(t, nil)
	if !slices.Equal(pill, []string{"Context not reported yet", "–"}) {
		t.Fatalf("pill texts = %q, want a dash", pill)
	}
	if !tt.HasText("not reported yet") {
		t.Fatalf("popover texts = %q", tt.Texts())
	}
	for _, text := range tt.Texts() {
		if strings.Contains(text, "%") || strings.Contains(text, "200K") || text == "Free space" {
			t.Fatalf("made-up value %q", text)
		}
	}
}

// renderMeterTick renders the meter with its popover open and returns the
// popover texts, the meter and the auto-compact tick as assistive
// technology sees them.
func renderMeterTick(t *testing.T, usage *protocol.ContextUsage) (texts []string, meter, tick ui.AccessInfo, hasTick bool) {
	t.Helper()
	_, tt := renderMeter(t, usage)
	meter, ok := tt.AccessByRole(ui.RoleMeter, "Context used")
	if !ok {
		t.Fatal("progress bar missing with a known limit")
	}
	tick, hasTick = tt.AccessByRole(ui.RoleImage, "Auto-compact threshold")
	return tt.Texts(), meter, tick, hasTick
}

// The tick marks the threshold on a bar still scaled to the full window, and
// the Compact at card names the threshold against the window.
func TestContextMeterRendersCompactTick(t *testing.T) {
	texts, meter, tick, ok := renderMeterTick(t, &protocol.ContextUsage{UsedTokens: 500_000, LimitTokens: 1_000_000, PercentUsed: 50, CompactAtTokens: 967_000})
	if !ok {
		t.Fatal("auto-compact tick missing")
	}
	if meter.Value != "50%" {
		t.Fatalf("meter value = %q, want 50%% of the full window", meter.Value)
	}
	for _, want := range []string{"500K / 1M (50%)", "Compact at", "967K", "/ 1M"} {
		if !slices.Contains(texts, want) {
			t.Fatalf("popover texts = %q, want %q", texts, want)
		}
	}
	if meter.Bounds.W < contextTrackWidth-0.5 || meter.Bounds.W > contextTrackWidth+0.5 {
		t.Fatalf("meter width = %v, want %v", meter.Bounds.W, contextTrackWidth)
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
			texts, meter, _, ok := renderMeterTick(t, &protocol.ContextUsage{UsedTokens: 50_000, LimitTokens: 200_000, PercentUsed: 25, CompactAtTokens: compactAt})
			if ok {
				t.Fatal("auto-compact tick rendered without a threshold inside the window")
			}
			if meter.Value != "25%" {
				t.Fatalf("meter value = %q, want 25%%", meter.Value)
			}
			if hasCard := slices.Contains(texts, "Compact at"); hasCard != (compactAt > 0) {
				t.Fatalf("Compact at card shown = %v, want %v", hasCard, compactAt > 0)
			}
		})
	}
}
